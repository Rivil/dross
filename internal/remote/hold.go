package remote

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	// ErrHostBusy is the lock being held by another run when the policy was
	// not to wait for it. The error carries the holder (see BusyError) so
	// the refusal can name who has the host.
	ErrHostBusy = errors.New("remote host is busy")
	// ErrLockTool is the host lacking flock. Nothing was locked and nothing
	// should be measured there until it is installed.
	ErrLockTool = errors.New("remote host lacks the lock tool")
)

// BusyError is ErrHostBusy with the holder attached.
type BusyError struct {
	Host   string
	Holder Holder
}

func (e *BusyError) Error() string {
	if e.Holder.IsZero() {
		return fmt.Sprintf("host %s is busy: the host lock is held (holder not yet recorded): %v", e.Host, ErrHostBusy)
	}
	if e.Holder.Stale {
		return fmt.Sprintf("host %s is busy: held by %s: %v", e.Host, e.Holder.Name(), ErrHostBusy)
	}
	return fmt.Sprintf("host %s is busy: held by %s since %s: %v",
		e.Host, e.Holder.Name(), e.Holder.Since.UTC().Format(time.RFC3339), ErrHostBusy)
}

func (e *BusyError) Unwrap() error { return ErrHostBusy }

// HoldOutcome is what an Acquire ended with.
type HoldOutcome int

const (
	// Held: the lock is ours, on fd 9 of the session's shell, until Release.
	Held HoldOutcome = iota + 1
	// Alongside: a bounded wait expired and the caller runs beside the
	// holder with nothing held. The session is kept so Release is uniform.
	Alongside
	// Registered: the session never asked for the lock. See Register.
	Registered
)

// HoldEvents is where an Acquire reports what it is waiting on.
type HoldEvents struct {
	// Log receives the one "waiting on" line and the heartbeats. nil
	// discards them.
	Log io.Writer
	// HeartbeatEvery is the interval between "still waiting" lines while the
	// lock is held by someone else. Zero means no heartbeats.
	HeartbeatEvery time.Duration
}

// holdCommandFn builds the local process a hold session runs in. It is the
// package's one exec seam, reused rather than duplicated: the argv is
// SSHArgs(t) and the audit entry that accepts buildCommand covers this use.
// Swapped in tests for a stand-in that speaks the lock protocol.
var holdCommandFn = func(argv []string) *exec.Cmd { return buildCommand(argv, "") }

// lockProbeFn asks the host who holds its lock now, by running script
// (LockStatusScript) in a session of its own: the hold session is blocked in
// flock and can answer nothing until its wait is over. Swapped in tests.
var lockProbeFn = func(t Target, script string) (LockStatus, error) {
	out, err := ExecScript(t, script)
	if err != nil {
		return LockStatus{}, err
	}
	return ParseLockStatus(out)
}

// beforeScriptFn runs between starting the session and writing its script.
// A no-op in production; tests hold the write until the session has ended,
// the ordering a fast ssh refusal produces.
var beforeScriptFn = func(*Hold) {}

// holdKeepalive is how often the local side writes a newline into the hold
// session's stdin. The host-side loop reads with a timeout (see HoldScript)
// of a few of these, so a laptop that vanishes — lid closed, network gone —
// frees the host within that lease rather than after TCP's own ~2h
// keepalive gives up. A var so a test can shrink the lease.
var holdKeepalive = 30 * time.Second

// holdLease is the host-side read timeout, in seconds. Four keepalives
// deep: one missed write is a hiccup, four is a laptop that is gone.
const holdLease = 120

// holderLull is how long Acquire waits for a holder record to finish
// arriving after a `lock=waiting` or `lock=busy` line. The record was read
// before the line was printed and goes out in the same printf (heldLines), so
// the lines arrive together however loaded the host is; the lull only bounds
// the empty-record case, where there is nothing to wait for.
var holderLull = 300 * time.Millisecond

// HoldScript renders what the hold session's shell runs: the lock prelude, the
// run's registration, then a loop that holds the shell — and with it fds 9 and
// 7 — open for as long as its stdin delivers a byte every couple of minutes.
//
// The registration comes after the lock, so a run that is still waiting for a
// toolchain change to let go of the host does not stop that change half-way. It
// is made with or without the lock, but not after a refusal: under the zero
// policy a busy host ends the session.
//
// No preamble, no cd: the lock is taken before the workdir is synced and may
// be taken for a workdir that does not exist yet. No setsid, no nohup: the
// session is MEANT to die with the ssh connection — that is how a holder
// that dies releases the host with no cleanup (c-4).
func HoldScript(t Target) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	lock, err := LockPrelude(t.Lock)
	if err != nil {
		return "", err
	}
	settle, err := settleText(t)
	if err != nil {
		return "", err
	}
	goesOn := "acquired|busy"
	if t.Lock.Wait == (WaitPolicy{}) {
		goesOn = "acquired"
	}
	return lock + "case \"$__lock\" in " + goesOn + ")\n" + settle + ";;\nesac\n" + leaseLoop(), nil
}

// leaseLoop ends every session's script.
func leaseLoop() string { return fmt.Sprintf("while read -t %d -r _; do :; done\n", holdLease) }

// WaitLine renders the one line a waiter prints about who it waits on. A
// stale holder's since is left out: it says when a run that is over began.
func WaitLine(h Holder) string {
	if h.Stale {
		return "waiting on " + h.Name()
	}
	return fmt.Sprintf("waiting on %s since %s", h.Name(), h.Since.UTC().Format(time.RFC3339))
}

// Hold is a live hold session: an ssh whose remote shell holds fd 9.
type Hold struct {
	// Outcome is Held or Alongside, and Registered for a session Register opened.
	Outcome HoldOutcome
	// Other is the holder recorded when this session began to wait (Held
	// after a wait), or the one it is running beside (Alongside). Zero when
	// the lock was free at once, or when no record could be read.
	Other Holder

	host     string
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stderr   *boundedBuffer
	events   chan lockEvent
	done     chan struct{}
	waitErr  error
	stopKA   chan struct{}
	kaOnce   sync.Once
	released atomic.Bool
}

// Acquire opens a hold session on t and drives the lock protocol to an
// outcome. On Held or Alongside the session stays open and the caller MUST
// Release it; on any error no process is left behind.
//
// The script goes over stdin, never argv: the holder record names a project
// and a phase, and the argv of every process on the host is readable by
// every user on it. Stdin is then KEPT open — the session's lifetime is the
// lock's lifetime, and a local process that dies takes the lock with it.
func Acquire(t Target, ev HoldEvents) (*Hold, error) {
	script, err := HoldScript(t)
	if err != nil {
		return nil, err
	}
	return openSession(t, ev, script)
}

// openSession runs script, which HoldScript or RegisterScript built for t, in a
// session of its own and returns it once it is settled.
func openSession(t Target, ev HoldEvents, script string) (*Hold, error) {
	argv, err := SSHArgs(t)
	if err != nil {
		return nil, err
	}
	cmd := holdCommandFn(argv)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("hold session on %s: %w: %v", t.Host, ErrTransport, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("hold session on %s: %w: %v", t.Host, ErrTransport, err)
	}
	h := &Hold{
		host:   t.Host,
		cmd:    cmd,
		stdin:  stdin,
		stderr: &boundedBuffer{limit: 4096},
		events: make(chan lockEvent, 16),
		done:   make(chan struct{}),
		stopKA: make(chan struct{}),
	}
	cmd.Stderr = h.stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("hold session on %s: %w: %v", t.Host, ErrTransport, err)
	}
	// One goroutine owns the pipe: it reads to EOF and only then Waits,
	// which is the order os/exec requires for a StdoutPipe. A second turns
	// the raw lines into protocol events, so drive never sees a half-read
	// holder record.
	raw := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			raw <- sc.Text()
		}
		close(raw)
		h.waitErr = cmd.Wait()
		close(h.done)
	}()
	go assembleLockEvents(raw, h.events)
	beforeScriptFn(h)
	if _, err := io.WriteString(stdin, script); err != nil {
		h.teardown()
		// A session that ended before reading its script — ssh refusing the
		// connection outright, or a shell that exited 0 having said nothing —
		// breaks the pipe. teardown has reaped it, so how it ended is the
		// answer, with ssh's own words on stderr; the broken pipe is only the
		// symptom.
		return nil, h.endedEarly()
	}
	go h.keepalive(holdKeepalive)

	if err := h.drive(t, ev); err != nil {
		h.teardown()
		return nil, err
	}
	return h, nil
}

// lockEvent is one protocol line, with the holder record that followed it
// (for waiting and busy) already collected.
type lockEvent struct {
	State  string // noflock, waiting, acquired, busy, error…
	Holder Holder
}

// assembleLockEvents turns the session's raw stdout lines into events. A
// waiting or busy line is held back until its holder record has arrived: the
// record goes out in the same printf as the line (heldLines), so the lines
// arrive together, and the lull only bounds the empty-record case, where there
// is nothing to wait for. Any other line
// — a login banner, the tool's own chatter — is ignored.
func assembleLockEvents(raw <-chan string, out chan<- lockEvent) {
	defer close(out)
	var pending *lockEvent
	var rec []string
	var stale bool
	var lull <-chan time.Time
	flush := func() {
		if pending == nil {
			return
		}
		pending.Holder = parseHolderLines(rec)
		// With no usable record there is nobody for the verdict to be about.
		pending.Holder.Stale = stale && !pending.Holder.IsZero()
		out <- *pending
		pending, rec, stale, lull = nil, nil, false, nil
	}
	for {
		select {
		case line, ok := <-raw:
			if !ok {
				flush()
				return
			}
			line = strings.TrimSpace(line)
			if pending != nil && strings.HasPrefix(line, "holder.") {
				rec = append(rec, line)
				if strings.HasPrefix(line, "holder.since=") {
					// since= is the record's last key (LockPrelude pins the
					// order), so the record is complete: report it now
					// rather than after the lull.
					flush()
				}
				continue
			}
			if pending != nil && line == staleLine {
				stale = true
				continue
			}
			k, v, isKV := strings.Cut(line, "=")
			if !isKV || k != "lock" {
				continue
			}
			flush()
			switch v {
			case "waiting", "busy":
				pending = &lockEvent{State: v}
				lull = time.After(holderLull)
			default:
				out <- lockEvent{State: v}
			}
		case <-lull:
			flush()
		}
	}
}

// parseHolderLines reads a collected record. A garbled one is not a reason
// to fail the hold; the waiter just cannot name who it waits on.
func parseHolderLines(rec []string) Holder {
	h, _, err := ParseHolder(strings.Join(rec, "\n"))
	if err != nil {
		return Holder{}
	}
	return h
}

// askHolder probes the lock on t and delivers what a heartbeat says is being
// waited for (see awaited). The answer arrives on a channel so a slow host
// cannot keep the session's own outcome waiting.
func askHolder(t Target) <-chan string {
	answer := make(chan string, 1)
	// Read here rather than in the goroutine, which can outlive the Acquire.
	probe, script := lockProbeFn, LockStatusScript()
	go func() {
		st, err := probe(t, script)
		answer <- awaited(st, err, t.Lock.Holder)
	}()
	return answer
}

// awaited names what own is waiting for, going by one probe of the lock. Only
// a holder the probe found is named. Why there is none is said where it would
// otherwise pass for a free lock.
func awaited(st LockStatus, err error, own Holder) string {
	h := st.Holder
	switch {
	case err != nil:
		return fmt.Sprintf("the host lock (its holder could not be read: %v)", err)
	case st.ToolMissing:
		return "the host lock (its holder could not be read: the probe found no " + LockTool + ")"
	case !st.Held:
		// Free, so this session is about to be given it.
		return "the host lock"
	case h.IsZero():
		return "the host lock (holder not yet recorded)"
	case h.Project == own.Project && h.Phase == own.Phase && h.RunID == own.RunID:
		// The wait ended after the probe was sent, and the record is already
		// this session's own.
		return "the host lock"
	}
	return h.Name()
}

// drive reads protocol events until the session has an outcome and has settled.
// Only then is the run registered, which the caller relies on from here on.
//
// The holder can change while the session waits, so every heartbeat asks the
// host again and names whoever holds the lock then, or nobody. The holder
// read when the wait began is never repeated.
func (h *Hold) drive(t Target, ev HoldEvents) error {
	logf := func(format string, args ...any) {
		if ev.Log != nil {
			fmt.Fprintf(ev.Log, format+"\n", args...)
		}
	}
	var waitingSince time.Time
	var hb <-chan time.Time
	var answer <-chan string // non-nil while a heartbeat's probe is out
	beat := func(who string) {
		logf("still waiting on %s for %s — %s elapsed", h.host, who,
			time.Since(waitingSince).Round(time.Second))
	}
	for {
		select {
		case e, ok := <-h.events:
			if !ok {
				return h.endedEarly()
			}
			switch {
			case e.State == "noflock":
				return fmt.Errorf("%s is not installed on %s — the host lock needs it; run dross doctor: %w",
					LockTool, h.host, ErrLockTool)
			case e.State == "acquired":
				h.Outcome = Held
				hb, answer = nil, nil
			case e.State == "waiting":
				h.Other = e.Holder
				if h.Other.IsZero() {
					logf("waiting on the host lock on %s (holder not yet recorded)", h.host)
				} else {
					logf("%s", WaitLine(h.Other))
				}
				waitingSince = time.Now()
				if ev.HeartbeatEvery > 0 {
					tk := time.NewTicker(ev.HeartbeatEvery)
					defer tk.Stop()
					hb = tk.C
				}
			case e.State == "busy":
				// The record read as the wait ended, even when it names
				// nobody: whoever was there when it began may have left.
				h.Other = e.Holder
				if !t.Lock.Wait.Forever && t.Lock.Wait.Max == 0 {
					return &BusyError{Host: h.host, Holder: h.Other}
				}
				h.Outcome = Alongside
				hb, answer = nil, nil
			case e.State == stateChanging:
				logf("waiting on a toolchain change on %s", h.host)
			case e.State == stateSettled:
				if h.Outcome == 0 {
					h.Outcome = Registered
				}
				return nil
			case e.State == stateExpired:
				return fmt.Errorf("gave up on %s after %s: %w", h.host, ToolchainWait, ErrToolchainChanging)
			case e.State == stateUnregistered:
				return fmt.Errorf("the run could not be registered in %s on %s: %w", t.useRoot(), h.host, ErrRemoteCommand)
			case strings.HasPrefix(e.State, "error"):
				return fmt.Errorf("host lock on %s: %s: %w", h.host, e.State, ErrRemoteCommand)
			}
		case <-hb:
			if answer != nil {
				// The last probe is still out. Say the wait goes on, and
				// do not stack a second session on a host that is slow.
				beat("the host lock (the host has not said who holds it)")
				continue
			}
			answer = askHolder(t)
		case who := <-answer:
			answer = nil
			beat(who)
		}
	}
}

// endedEarly classifies a session that exited before reporting an outcome.
func (h *Hold) endedEarly() error {
	<-h.done
	if h.waitErr == nil {
		return fmt.Errorf("hold session on %s exited without answering: %w", h.host, ErrRemoteCommand)
	}
	var ee *exec.ExitError
	if errors.As(h.waitErr, &ee) {
		err := Classify("ssh", h.host, ee.ExitCode())
		h.printStderr()
		return err
	}
	return fmt.Errorf("hold session on %s: %w: %v", h.host, ErrTransport, h.waitErr)
}

// keepalive writes a newline into the session every holdKeepalive until
// stopped. A failed write means the session is gone; Lost reports that.
func (h *Hold) keepalive(every time.Duration) {
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		select {
		case <-h.stopKA:
			return
		case <-h.done:
			return
		case <-tk.C:
			if _, err := io.WriteString(h.stdin, "\n"); err != nil {
				return
			}
		}
	}
}

func (h *Hold) stopKeepalive() { h.kaOnce.Do(func() { close(h.stopKA) }) }

// Lost reports whether the session ended for any reason other than Release.
// A caller holding a measurement must check it before recording: a lock
// that was lost mid-run means another leg may have been sharing the host.
func (h *Hold) Lost() bool {
	select {
	case <-h.done:
		return !h.released.Load()
	default:
		return false
	}
}

// Release ends the session: the keepalive stops, stdin closes, the host's
// read loop sees EOF and the shell exits — closing fd 9, which is the
// release. Then the local process is reaped. Idempotent.
//
// The order matters: closing stdin BEFORE Wait is what lets the shell end;
// a Wait first would block on a loop that is waiting for the very EOF this
// call has not yet delivered.
func (h *Hold) Release() error {
	if h.released.Swap(true) {
		return nil
	}
	lostBefore := false
	select {
	case <-h.done:
		lostBefore = true
	default:
	}
	h.stopKeepalive()
	h.stdin.Close()
	<-h.done
	if lostBefore {
		return fmt.Errorf("hold session on %s ended before release: %v", h.host, h.exitReason())
	}
	if h.waitErr != nil {
		return fmt.Errorf("hold session on %s: %v", h.host, h.exitReason())
	}
	return nil
}

func (h *Hold) exitReason() string {
	if h.waitErr == nil {
		return "exited 0"
	}
	h.printStderr()
	return h.waitErr.Error()
}

// printStderr puts what the session's ssh wrote to stderr where the user is
// looking. It is the transport's own output: it goes to the terminal, never
// into an error that can outlive the run.
func (h *Hold) printStderr() {
	if msg := strings.TrimSpace(h.stderr.String()); msg != "" {
		fmt.Fprintf(diagStderr, "hold session on %s: ssh said:\n%s\n", h.host, msg)
	}
}

// teardown ends a session that never became a Hold: stdin is closed so a
// shell sitting in the read loop exits, and one that does not is killed.
func (h *Hold) teardown() {
	h.released.Store(true)
	h.stopKeepalive()
	h.stdin.Close()
	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		h.cmd.Process.Kill()
		<-h.done
	}
}

// boundedBuffer keeps the first limit bytes written to it — enough of an
// ssh error to name the cause, never an unbounded capture of a chatty host.
type boundedBuffer struct {
	mu    sync.Mutex
	b     bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if room := b.limit - b.b.Len(); room > 0 {
		if len(p) > room {
			b.b.Write(p[:room])
		} else {
			b.b.Write(p)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}
