package remote

import (
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// HostLockPath is the one file every dross on a host locks before it measures
// there. It is a system-wide path on purpose — not under any workdir — so a
// leg dispatched from repo A waits on a leg in flight from repo B, and a leg
// started by user A waits on one held by user B.
//
// /tmp is the only directory that is sticky and world-writable on every host
// dross reaches (/run/lock is root:lock on Fedora), which is what the cross-
// user requirement needs. The tmpfiles sweep that keeps run directories OUT of
// /tmp does not apply here: a lock file carries no result, and a swept lock is
// simply recreated by the next leg.
//
// A var rather than a const so the real-flock tests can point it at a temp
// file. The suite itself runs under the production lock on the remote gate,
// so a test that locked the production path would deadlock against the leg
// that is running it.
var HostLockPath = "/tmp/dross-host.lock"

// LockTool is the host program the lock needs. It is probed like any other
// host tool: a host without it is reported by doctor, and a mutation leg
// refuses to measure there rather than measuring unlocked.
const LockTool = "flock"

// lockBusyCode is what flock is told to exit with when the lock is held by
// someone else. 75 is EX_TEMPFAIL — chosen because it is not a code flock
// produces on its own (a usage error is 1, a missing file 1), so "busy" is
// never confused with "flock did not understand its arguments".
const lockBusyCode = 75

// unnamedRetries is how often an attempt that does not wait tries again, 0.2s
// apart, while the lock is held and its record names no live run.
const unnamedRetries = 10

// Holder is who holds — or is waiting on — the host lock. The holder writes
// it into the lock file once the lock is held; waiters, `verify status` and
// doctor read it from there. One file is both the exclusion and the
// explanation, which is the locked holder_record decision.
type Holder struct {
	// Project is the project.toml name of the repo the leg was dispatched from.
	Project string
	// Phase is the phase under verification. Empty for a suite run or a
	// survivor drain, which have no phase.
	Phase string
	// RunID names the run: a detached run's id, or the id minted for an
	// attached leg. It is the one field a holder must have — a lock held by
	// nobody nameable is one a waiter cannot explain.
	RunID string
	// PID is the holding process on the host, as the host reported it.
	PID int
	// User is the unix user on the host that took the lock.
	User string
	// Since is when the lock was taken, on the host's clock.
	Since time.Time
	// Stale means the process that wrote the record no longer exists, although
	// the lock is held: a child it left behind still has the lock open, or the
	// run that took the lock next could not write its own record. It is the
	// host's finding about the record, never a field of it.
	Stale bool
}

// IsZero reports whether the holder carries no identity at all — the record
// was absent or empty. Distinguished from a filled holder so a busy lock whose
// holder has not yet written its record reads as "held, not yet named" rather
// than as held by a blank.
func (h Holder) IsZero() bool {
	return h.Project == "" && h.Phase == "" && h.RunID == "" && h.PID == 0 && h.User == "" && h.Since.IsZero()
}

// Name renders the holder the way every message names it:
// `<project>/<phase> run <run> (pid N)`, with the phase omitted when there is
// none. One renderer so a waiter's line, doctor's line and the status line
// agree on what a holder is called.
//
// A stale holder is rendered as the leftover record it is. The name is put
// straight after "held by" and "waiting on", so it may not open with a run
// that is holding nothing.
func (h Holder) Name() string {
	who := h.Project
	if h.Phase != "" {
		who += "/" + h.Phase
	}
	if who == "" {
		who = "(unnamed)"
	}
	if h.Stale {
		return fmt.Sprintf("an unrecorded process (stale record: %s run %s, pid %d is gone)", who, h.RunID, h.PID)
	}
	return fmt.Sprintf("%s run %s (pid %d)", who, h.RunID, h.PID)
}

// validate refuses a holder whose identity would break the record's line
// protocol. The record is one field per line; a newline inside a value would
// end the line early and start a forged one, so it is refused before any
// text is built rather than quoted and hoped for.
func (h Holder) validate() error {
	for _, f := range []struct{ name, v string }{
		{"project", h.Project}, {"phase", h.Phase}, {"run id", h.RunID},
	} {
		if strings.ContainsAny(f.v, "\r\n") {
			return fmt.Errorf("lock holder %s contains a newline: %w", f.name, ErrUnsafeTarget)
		}
	}
	return nil
}

// WaitPolicy is how long an acquisition waits for a held lock.
//
// The zero value does not wait for a run to end (`flock -n`): the lock is taken if
// free and reported busy otherwise. Only while the record names no live run does it
// try again, for about two seconds, so that the refusal can say who has the lock.
// Forever blocks until the holder releases — the policy of an attached mutation
// leg, per the locked attached_busy_policy.
// Max bounds the wait — the policy of a suite run, which waits a little for
// a leg about to finish and then runs alongside rather than holding a task
// gate for the length of a mutation leg.
type WaitPolicy struct {
	Forever bool
	Max     time.Duration
}

// Forever is the unbounded policy, named so a call site reads as what it
// means.
var Forever = WaitPolicy{Forever: true}

// LockSpec is everything the lock prelude needs: who is taking the lock and
// how long they will wait for it.
type LockSpec struct {
	Holder Holder
	Wait   WaitPolicy
}

// lockPath is the quoted lock path as every script spells it.
func lockPath() string { return shellQuote(HostLockPath) }

// LockPrelude renders the shell fragment that takes the host lock. It is the
// ONLY text that ever opens, creates, chmods or writes the lock path; every
// caller composes it rather than spelling any part of it again.
//
// The fragment speaks a small line protocol on stdout, which the hold session
// and the detached job's log both read:
//
//	lock=noflock            flock is not on the host; nothing was taken
//	lock=waiting            the lock is held; holder.<k>=<v> lines follow
//	lock=acquired           the lock is held by THIS shell on fd 9
//	lock=busy               a bounded or zero wait expired; holder lines follow
//	lock=error <why>        the lock could not be taken
//	stale=yes               the process named by the holder lines that follow
//	                        is gone; printed only when it is
//
// and leaves the outcome in the shell variable `__lock` for the caller's text
// to branch on. It never exits the shell itself: after `lock=busy` the
// caller's text runs with nothing held — that is the suite's run-alongside
// path, and a prelude that exited would turn it into a lost session.
//
// Why each line is shaped the way it is — every one of these is a property
// the cross-user requirement or the crash-safe release depends on:
//
//   - The create is guarded by `[ -e ]` and followed by `chmod 0666` on the
//     same line. The first leg on a host creates the file world-writable;
//     every later leg finds it and never tries.
//   - The lock is taken on a READ-ONLY open, `exec 9<PATH`. Linux's
//     fs.protected_regular refuses an O_CREAT open of another user's file in
//     a sticky world-writable directory, so any `>`-shaped open of the path
//     would fail for user B with EACCES. A read-only open is not O_CREAT and
//     succeeds for anyone; flock(2) does not care about the open mode.
//   - After acquisition the path is checked against fd 9 (stillOpenFunc). If
//     the file was removed and recreated between the open and the lock, the
//     lock is on a dead inode and excludes nobody; the open is retried a
//     bounded number of times and then refused.
//   - The holder record is written through `dd conv=nocreat` fed by a pipe —
//     never a `>` redirection (O_CREAT again) and never a dd reading stdin,
//     which in the hold session is the keepalive stream and in the detached
//     job is /dev/null. A failed write is ignored: the exclusion is the flock
//     on fd 9, and it holds whether or not the record landed.
//   - Nothing releases by hand. There is no `flock -u`, no close of fd 9, no
//     rm. The lock lives exactly as long as the fd, which is exactly as long
//     as the process — a holder that dies releases the host with no cleanup
//     step and no stale state for anyone to clear.
func LockPrelude(spec LockSpec) (string, error) {
	if err := spec.Holder.validate(); err != nil {
		return "", err
	}
	if spec.Wait.Max < 0 {
		return "", fmt.Errorf("lock wait %v is negative: %w", spec.Wait.Max, ErrUnsafeTarget)
	}
	p := lockPath()
	h := spec.Holder

	var b strings.Builder
	b.WriteString("__lock=\n")
	b.WriteString("if ! command -v " + LockTool + " >/dev/null 2>&1; then __lock=noflock; printf 'lock=noflock\\n'; else\n")
	b.WriteString(holderFunc())
	b.WriteString(stillOpenFunc())
	// Create guard and chmod on ONE line, so a reader can see they travel
	// together. The stderr redirect covers the race where two first legs both
	// pass the guard: the second's `: >` fails under protected_regular, and
	// its `&&` skips the chmod.
	b.WriteString("[ -e " + p + " ] || { : > " + p + " && chmod 0666 " + p + "; } 2>/dev/null\n")
	b.WriteString("__w=0; __i=0; __n=0\n")
	b.WriteString("while [ -z \"$__lock\" ]; do\n")
	// A failed exec-redirection returns 1 without exiting a non-posix bash;
	// the guard makes that explicit rather than relying on it.
	b.WriteString("if ! exec 9<" + p + "; then __lock=error; printf 'lock=error open\\n'; break; fi\n")
	b.WriteString("flock -n -E 75 9; __r=$?\n")
	b.WriteString("if [ \"$__r\" -eq 75 ]; then\n")
	switch {
	case spec.Wait.Forever:
		b.WriteString(waitingLines(p))
		b.WriteString("flock -x -E 75 9; __r=$?\n")
		b.WriteString("if [ \"$__r\" -ne 0 ]; then __lock=error; printf 'lock=error flock %s\\n' \"$__r\"; break; fi\n")
	case spec.Wait.Max > 0:
		b.WriteString(waitingLines(p))
		secs := int64(spec.Wait.Max / time.Second)
		if secs < 1 {
			secs = 1
		}
		b.WriteString("flock -w " + strconv.FormatInt(secs, 10) + " -E 75 9; __r=$?\n")
		b.WriteString("if [ \"$__r\" -eq 75 ]; then " + busyLines(p) + "; break; fi\n")
		b.WriteString("if [ \"$__r\" -ne 0 ]; then __lock=error; printf 'lock=error flock %s\\n' \"$__r\"; break; fi\n")
	default:
		// A run that has just taken the lock may not have written its record
		// yet, and what is there may be an earlier run's. Look again before
		// refusing without a name.
		b.WriteString("__dross_holder " + p + "\n")
		b.WriteString("case \"$__held\" in ''|" + staleLine + "*) if [ \"$__n\" -lt " + strconv.Itoa(unnamedRetries) +
			" ]; then __n=$((__n + 1)); sleep 0.2; continue; fi ;; esac\n")
		b.WriteString("__lock=busy; " + printHeld("busy") + "; break\n")
	}
	b.WriteString("elif [ \"$__r\" -ne 0 ]; then __lock=error; printf 'lock=error flock %s\\n' \"$__r\"; break; fi\n")
	// Held. Make sure it is the file at the path that is held, not an inode
	// someone unlinked out from under the open.
	b.WriteString("if __dross_still_open " + p + " 9; then __lock=acquired; " +
		"elif [ \"$__i\" -lt 3 ]; then __i=$((__i + 1)); " +
		"else __lock=error; printf 'lock=error replaced\\n'; break; fi\n")
	b.WriteString("done\n")
	b.WriteString("if [ \"$__lock\" = acquired ]; then\n")
	b.WriteString("printf '%s\\n' project=" + shellQuote(h.Project) +
		" phase=" + shellQuote(h.Phase) +
		" run=" + shellQuote(h.RunID) +
		" pid=$$ user=\"$(id -un)\" since=\"$(date +%s)\"" +
		" | dd of=" + p + " conv=nocreat status=none 2>/dev/null\n")
	b.WriteString("printf 'lock=acquired\\n'\n")
	b.WriteString("fi\n")
	b.WriteString("fi\n")
	return b.String(), nil
}

// stillOpenFunc defines `__dross_still_open <path> <fd>`: whether the path still
// leads to the file or directory this shell has open on fd. A lock on anything else
// excludes nobody. What cannot be read is a no.
//
// Where there is a /proc, its fd links lead to the open file itself, and -ef
// compares device and inode. macOS has only /dev/fd, whose entries have the open
// file's inode number under a device number of their own, so -ef never holds there
// and the inode numbers alone decide. That is why /proc goes first: the top
// directories of two btrfs subvolumes have the same inode number, and only the
// device tells them apart.
//
// ls is what prints an inode number with the same flags on GNU, BusyBox and BSD;
// stat's differ. It is only asked about what is there, so that it says nothing on
// stderr, which is the caller's.
func stillOpenFunc() string {
	return `__dross_still_open() {
local fds=` + shellQuote(path.Join(procRoot, "self/fd")) + ` want got
if [ -d "$fds" ]; then [ "$1" -ef "$fds/$2" ]; return; fi
[ -e "$1" ] && [ -e "/dev/fd/$2" ] || return 1
want=$(ls -Ldi "$1" | awk 'NR == 1 && $1 ~ /^[0-9]+$/ { print $1 }')
got=$(ls -Ldi "/dev/fd/$2" | awk 'NR == 1 && $1 ~ /^[0-9]+$/ { print $1 }')
[ -n "$want" ] && [ "$want" = "$got" ]
}
`
}

// waitingLines announces the wait once — a re-open after an inode check
// must not announce it again — and names the holder.
func waitingLines(p string) string {
	return "if [ \"$__w\" -eq 0 ]; then __w=1; " + heldLines("waiting", p) + "; fi\n"
}

// busyLines is the expired-wait report: the caller's text runs next with
// nothing held.
func busyLines(p string) string {
	return "__lock=busy; " + heldLines("busy", p)
}

// heldLines reports a held lock: `lock=<state>`, then the record as
// `holder.<k>=<v>` lines, with `stale=yes` ahead of them when the process it
// names is gone. The script must carry holderFunc.
//
// It belongs after the flock that failed, so the record is not one read while
// an earlier holder still had the lock. The record is read and judged BEFORE
// anything is printed, and all of it goes out in one printf: the hold session
// waits only holderLull for the record once it has seen the lock line, and the
// processes the judging starts can take longer than that on a loaded host.
func heldLines(state, p string) string {
	return "__dross_holder " + p + "; " + printHeld(state)
}

// printHeld prints the lock line and the record that __dross_holder left.
func printHeld(state string) string {
	return "printf 'lock=" + state + "\\n%s' \"$__held\""
}

// holderFunc renders the definition of the shell function behind heldLines:
// `__dross_holder <lock file>`, which leaves the lines that follow the lock
// line in __held. It is empty when there is no record: nobody has written one
// yet, or the file has gone or cannot be read, and all three are reported as a
// holder not yet recorded.
//
// What each step rests on:
//
//   - The record is read once and judged from that copy. Read again for the
//     lines, it could by then be the next holder's, printed under a verdict
//     about the last one.
//   - Every line of the record goes out prefixed, so nothing written into the
//     world-writable file can be the unprefixed `stale=yes`. Only its first 16
//     lines go out at all.
//   - stale=yes comes before the record. holder.since= completes a record for
//     the hold session (assembleLockEvents), and anything after it is too late.
//   - pid and since are checked to be plain numbers before they become a /proc
//     path and an operand of shell arithmetic, which expands what it is given.
//   - Existence is the /proc directory, never a signal, which reports another
//     user's live process the way it reports a missing one. Where /proc/1 is
//     hidden, other users' processes are hidden too, and nothing is judged.
//   - stat is read before the directory is looked for, so a process that exits
//     in between is seen to be gone.
//   - The command name in stat may itself hold spaces and parentheses, so the
//     fields are counted from its last ") ": the state, then 19 further on the
//     start time, in clock ticks since boot.
//   - The holder started before it took the lock, so a process that started
//     after since is another one with the same pid. One second of that is
//     allowed for: boot time, start time and since are each rounded to seconds.
//     A clock step is NOT allowed for. The start time is boot time plus ticks,
//     and the kernel's boot time moves with the wall clock while the recorded
//     since does not, so stepping the clock forward by more than that second
//     makes a live holder look like a reused pid until it lets go.
//   - Anything missing from that comparison — since from the record, the start
//     ticks, btime or the tick rate from the host — leaves the record not
//     stale. The pid is in use, which is what a live holder looks like, and
//     being unable to read when it started is no evidence that it is another
//     process. The cost is that a reused pid on such a host is named as the
//     holder; guessing the other way would call every live holder there gone.
//     The same goes for a pid that is no plain number: there is no process to
//     ask about.
func holderFunc() string {
	return `__dross_holder() {
local proc=` + shellQuote(procRoot) + ` rec pid since stat ticks btime hz stale=
__held=
local -a f
{ rec=$(awk 'NR <= 16 { print "holder." $0 }' "$1"); } 2>/dev/null
pid=$(printf '%s\n' "$rec" | sed -n 's/^holder\.pid=//p' | tail -n 1)
since=$(printf '%s\n' "$rec" | sed -n 's/^holder\.since=//p' | tail -n 1)
case "$pid" in ''|0*|*[!0-9]*|???????????*) pid= ;; esac
case "$since" in 0*|*[!0-9]*|???????????*) since= ;; esac
if [ -n "$pid" ] && [ -d "$proc/1" ]; then
stat=$(cat "$proc/$pid/stat" 2>/dev/null)
if [ ! -d "$proc/$pid" ]; then stale=yes; fi
stat=${stat##*\) }
f=($stat)
case "${f[0]}" in Z|X) stale=yes ;; esac
ticks=${f[19]}
btime=$(awk '$1 == "btime" { print $2 }' "$proc/stat" 2>/dev/null)
hz=$(getconf CLK_TCK 2>/dev/null)
case "$since:$ticks:$btime:$hz" in
# One of them could not be read. A pid that is gone was settled above; one that
# is in use, with nothing to say by another process, is left as the holder.
:*|*::*|*:|*:0|*[!0-9:]*) ;;
*) if [ "$((btime + ticks / hz))" -gt "$((since + 1))" ]; then stale=yes; fi ;;
esac
fi
if [ -n "$rec" ]; then __held="${stale:+` + staleLine + `
}$rec
"; fi
}
`
}

// LockStatusScript renders the fragment that reports the lock's state without
// taking it for longer than a probe: tool presence, then `lock=free` or
// `lock=busy` with the holder's record.
//
// It PROBES with `flock -n` rather than reading the record and trusting it.
// A record is stale the moment its writer dies — that is the whole design —
// so a status derived from the record alone would report a crashed run as
// still holding the host. The probe asks the kernel, which is the only thing
// that knows. The probe cannot say WHO holds it, though, so a record whose
// process is gone is marked as such (see holderFunc).
//
// An absent file — a host no leg has ever run on — is free, and is said to be
// before any open is attempted. The probe never creates the file: creation is
// the prelude's job, and a status read that left a file behind would be
// creating it with whatever mode the probing user's umask gave it.
func LockStatusScript() string {
	p := lockPath()
	var b strings.Builder
	b.WriteString("if ! command -v " + LockTool + " >/dev/null 2>&1; then printf 'tool=no\\n'; else\n")
	b.WriteString("printf 'tool=yes\\n'\n")
	b.WriteString(holderFunc())
	b.WriteString("if [ -e " + p + " ]; then\n")
	b.WriteString("if exec 9<" + p + "; then\n")
	b.WriteString("flock -n -E 75 9; __r=$?\n")
	b.WriteString("if [ \"$__r\" -eq 0 ]; then printf 'lock=free\\n'; " +
		"elif [ \"$__r\" -eq 75 ]; then " + heldLines("busy", p) + "; " +
		"else printf 'lock=error flock %s\\n' \"$__r\"; fi\n")
	b.WriteString("else printf 'lock=error open\\n'; fi\n")
	b.WriteString("else printf 'lock=free\\n'; fi\n")
	b.WriteString("fi\n")
	return b.String()
}

// staleLine is what holderFunc prints ahead of a record whose process is gone.
const staleLine = "stale=yes"

// LockStatus is what LockStatusScript reported.
type LockStatus struct {
	// ToolMissing means flock is not on the host. Nothing else is known: a
	// host that cannot lock cannot be asked whether it is locked.
	ToolMissing bool
	// Held is the kernel's answer: something holds the lock right now.
	Held bool
	// Holder is the record found beside a held lock. It may be zero when the
	// lock is held but the holder has not written its record yet; it is
	// ALWAYS zero when the lock is free, whatever stale record the file holds.
	Holder Holder
}

// ParseLockStatus reads LockStatusScript's output, or the tail of a
// StatusScript's output where the same lines appear.
//
// Unknown lines are ignored, as ParseStatus ignores them: a login shell's
// banner is not an error. Output with neither a tool= nor a lock= line IS an
// error — it means the probe never ran, and reporting that as "free" would
// be reporting the absence of an answer as an answer.
func ParseLockStatus(out string) (LockStatus, error) {
	var s LockStatus
	seen, stale := false, false
	var record []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch {
		case k == "tool":
			seen = true
			if v == "no" {
				s.ToolMissing = true
			}
		case k == "lock":
			seen = true
			switch {
			case v == "free":
				s.Held = false
			case v == "busy":
				s.Held = true
			case v == "noflock":
				s.ToolMissing = true
			case strings.HasPrefix(v, "error"):
				fmt.Fprintf(diagStderr, "remote: host lock probe said: %s\n", v)
				return LockStatus{}, fmt.Errorf("remote: host lock probe failed (its report is printed above): %w", ErrRemoteCommand)
			}
		case line == staleLine:
			stale = true
		case strings.HasPrefix(k, "holder."):
			record = append(record, line)
		}
	}
	if !seen {
		return LockStatus{}, fmt.Errorf("remote: no lock status lines in output")
	}
	if s.ToolMissing {
		return LockStatus{ToolMissing: true}, nil
	}
	if s.Held {
		h, ok, err := ParseHolder(strings.Join(record, "\n"))
		if err != nil {
			return LockStatus{}, err
		}
		// With no record there is nobody for the verdict to be about.
		h.Stale = ok && stale
		s.Holder = h
	}
	return s, nil
}

// diagStderr is where a lock or status record dross cannot use is printed:
// this process's stderr. Tests swap it to capture what a user would see.
var diagStderr io.Writer = os.Stderr

// maxProtocolToken bounds a record field. A dross-written name — a project, a
// phase, a run id, a user, a state word — is short; anything longer is not a
// record this package wrote.
const maxProtocolToken = 200

// protocolToken admits one field of a holder or status record: the lines a
// dross script writes on the host, read back through the transport. The lock
// file is world-writable, so a field is only taken when it has the shape of a
// dross-written name — single line, printable, bounded — and is refused
// otherwise, the raw value printed to stderr and the error fixed prose.
func protocolToken(field, v string) (string, error) {
	if v == "" {
		return "", nil
	}
	if len(v) > maxProtocolToken || strings.IndexFunc(v, notPrintable) >= 0 {
		return "", unreadableField(field, v)
	}
	//dross:taint-cleared a record field that passed the protocol-token shape check is a dross-written name — a project, phase, run id, user or state word — not the transport's own output
	return strings.Clone(v), nil
}

// notPrintable is the rune a dross-written name never holds: a control
// character, or anything else unicode does not class as printable.
func notPrintable(r rune) bool { return !unicode.IsPrint(r) }

// unreadableField reports a record field that is not what a dross script
// writes: the raw value goes to stderr, the error names the field only.
func unreadableField(field, v string) error {
	fmt.Fprintf(diagStderr, "remote: unreadable %s in a lock or status record: %q\n", field, v)
	return fmt.Errorf("remote: unreadable %s in a lock or status record (printed above): %w", field, ErrRemoteCommand)
}

// ParseHolder reads a holder record: the lock file's own `k=v` lines, or the
// same lines carrying the `holder.` prefix the scripts add on the wire. ok is
// false for an empty record — a lock file that exists but has never been
// written, or a busy lock whose holder has not recorded itself yet.
//
// A non-empty record that names no run, or whose pid or since is not an
// integer, is an error rather than a partial holder: the file is world-
// writable, and a waiter that printed half a forged record as its reason
// would be repeating whatever was put there.
func ParseHolder(record string) (Holder, bool, error) {
	var h Holder
	seen := false
	for _, line := range strings.Split(record, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		line = strings.TrimPrefix(line, "holder.")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		seen = true
		var err error
		switch k {
		case "project":
			h.Project, err = protocolToken("holder project", v)
		case "phase":
			h.Phase, err = protocolToken("holder phase", v)
		case "run":
			h.RunID, err = protocolToken("holder run", v)
		case "user":
			h.User, err = protocolToken("holder user", v)
		case "pid":
			n, perr := strconv.Atoi(v)
			if perr != nil {
				return Holder{}, false, unreadableField("holder pid", v)
			}
			h.PID = n
		case "since":
			n, perr := strconv.ParseInt(v, 10, 64)
			if perr != nil {
				return Holder{}, false, unreadableField("holder since", v)
			}
			h.Since = time.Unix(n, 0)
		}
		if err != nil {
			return Holder{}, false, err
		}
	}
	if !seen {
		return Holder{}, false, nil
	}
	if h.RunID == "" {
		return Holder{}, false, fmt.Errorf("remote: holder record names no run")
	}
	return h, true, nil
}
