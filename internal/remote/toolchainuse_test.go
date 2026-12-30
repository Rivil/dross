package remote_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/remote"
)

// as is the granted target under another run's name.
func (l *legs) as(id string) remote.Target {
	t := l.tgt
	t.Lock = remote.LockSpec{Holder: remote.Holder{Project: "dross", RunID: id}, Wait: remote.WaitPolicy{Max: time.Second}}
	return t
}

func (l *legs) useFile(id string) string {
	return filepath.Join(l.tgt.Workdir, remote.RunsDirName, ".use", id)
}

// newUse is a host with a workdir. Nothing excludes anything without a real flock.
func newUse(t *testing.T) *legs {
	t.Helper()
	l := newLegs(t)
	l.host.NeedFlock(t)
	if err := os.MkdirAll(l.tgt.Workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	return l
}

// needProc skips where nothing tells which process has a file open.
func needProc(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("no /proc")
	}
}

func needSetsid(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("no setsid")
	}
}

// TestNothingHereIsSkippedOnLinux: most of these tests skip where a tool is
// missing, and a run that skipped them all is as green as one that passed them.
func TestNothingHereIsSkippedOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("flock, setsid and /proc are Linux's")
	}
	for _, tool := range []string{"git", "bash", "rsync", "setsid", remote.LockTool} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Errorf("the tests that need %s are skipped: %v", tool, err)
		}
	}
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Errorf("the tests that need /proc are skipped: %v", err)
	}
}

func setToolchainWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := remote.ToolchainWait
	remote.ToolchainWait = d
	t.Cleanup(func() { remote.ToolchainWait = old })
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never saw %s", what)
		}
	}
}

// change runs a toolchain change and reports whether its body ran.
func (l *legs) change() (out string, ran bool, err error) {
	l.t.Helper()
	marker := filepath.Join(l.host.Root, "changed")
	if err := os.RemoveAll(marker); err != nil {
		l.t.Fatal(err)
	}
	out, err = l.try(remote.ExclusiveScript(l.tgt, "echo > '"+marker+"'"))
	return out, l.exists(marker), err
}

// refused wants a change to be refused in exactly these lines.
func (l *legs) refused(want ...string) {
	l.t.Helper()
	out, ran, err := l.change()
	if !errors.Is(err, remote.ErrRemoteCommand) || ran {
		l.t.Errorf("the change ended with %v, body run: %t; want a refusal", err, ran)
	}
	for i, line := range want {
		want[i] = "toolchain: " + line + "\n"
	}
	if out != strings.Join(want, "") {
		l.t.Errorf("the refusal is\n%swant\n%s", out, strings.Join(want, ""))
	}
}

func (l *legs) allowed() {
	l.t.Helper()
	if out, ran, err := l.change(); err != nil || !ran {
		l.t.Errorf("the change ended with %v, body run: %t\n%s", err, ran, out)
	}
}

func inProgress(id string) string { return "run " + id + " is in progress on this host" }

func leftBehind(id string, pid int) string {
	return fmt.Sprintf("run %s is over, but left a process on this host that may still use the toolchain (pid %d); end it first", id, pid)
}

func (l *legs) acquire(tgt remote.Target) *remote.Hold {
	l.t.Helper()
	h, err := remote.Acquire(tgt, remote.HoldEvents{})
	if err != nil {
		l.t.Fatalf("Acquire = %v", err)
	}
	l.t.Cleanup(func() { _ = h.Release() })
	return h
}

func (l *legs) release(h *remote.Hold) {
	l.t.Helper()
	if err := h.Release(); err != nil {
		l.t.Fatal(err)
	}
}

// detach dispatches argv as run id and returns the job's pid.
func (l *legs) detach(id string, argv []string, at time.Time) int {
	l.t.Helper()
	needSetsid(l.t)
	l.do(remote.DetachScript(l.as(id), remote.RunsDirName+"/"+id, argv, at))
	pid := readPid(l.t, filepath.Join(l.run(id), "pid"))
	l.t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	return pid
}

// readPid waits for a file that holds a pid.
func readPid(t *testing.T, file string) int {
	t.Helper()
	pid := 0
	eventually(t, "a pid in "+file, func() bool {
		b, _ := os.ReadFile(file)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		return pid > 1
	})
	return pid
}

// kill ends pid and waits until it has let go of fd.
func kill(t *testing.T, pid, fd int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the killed process gone", func() bool {
		_, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", pid, fd))
		return err != nil
	})
}

func TestExclusiveScriptRefusesWhileARunIsRegistered(t *testing.T) {
	t.Run("a detached job in its at sleep", func(t *testing.T) {
		l := newUse(t)
		l.detach("r-2", []string{"true"}, time.Now().Add(time.Hour))
		l.refused(inProgress("r-2"))
	})
	t.Run("a suite alongside, once the host lock is free", func(t *testing.T) {
		l := newUse(t)
		first := l.acquire(l.as("r-2"))
		suite := l.acquire(l.as("t-3"))
		if first.Outcome != remote.Held || suite.Outcome != remote.Alongside {
			t.Fatalf("outcomes %v and %v, want held and alongside", first.Outcome, suite.Outcome)
		}
		l.refused(inProgress("r-2"), inProgress("t-3"))
		l.release(first)
		l.refused(inProgress("t-3"))
		l.release(suite)
		l.allowed()
	})
	t.Run("a suite between two lanes", func(t *testing.T) {
		l := newUse(t)
		h := l.acquire(l.as("t-3"))
		execOn(t, l.as("t-3"), "true")
		l.refused(inProgress("t-3"))
		execOn(t, l.as("t-3"), "true")
		l.release(h)
		l.allowed()
	})
	t.Run("a job whose shell died but whose child lives", func(t *testing.T) {
		needProc(t)
		l := newUse(t)
		childFile := filepath.Join(l.host.Root, "child")
		job := l.detach("r-2", []string{"bash", "-c", "echo $$ > '" + childFile + "'; exec sleep 300"}, time.Time{})
		child := readPid(t, childFile)
		l.refused(inProgress("r-2"))
		kill(t, job, 7)
		l.refused(leftBehind("r-2", child))
		kill(t, child, 7)
		l.allowed()
	})
}

// TestALeftoverOfASuiteIsNotTheSuite: the same for a line of a suite, whose
// command ended and left something running.
func TestALeftoverOfASuiteIsNotTheSuite(t *testing.T) {
	needProc(t)
	l := newUse(t)
	childFile := filepath.Join(l.host.Root, "child")
	h := l.acquire(l.as("t-3"))
	execOn(t, l.as("t-3"), "bash", "-c", "sleep 300 > /dev/null 2>&1 < /dev/null & echo $! > '"+childFile+"'")
	child := readPid(t, childFile)
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	l.refused(inProgress("t-3"))
	l.release(h)
	l.refused(leftBehind("t-3", child))
}

// changing is a change that is under way until end is called.
type changing struct {
	l    *legs
	file string
	done chan error
}

// untilThere is shell text that waits for a file, but not for ever, so a test that
// fails leaves nothing running.
func untilThere(file string) string {
	return "n=0; while [ ! -e '" + file + "' ] && [ $n -lt 600 ]; do n=$((n + 1)); sleep 0.05; done\n"
}

// startChange starts a change in the workdir and returns once its body runs. then
// is the last thing the body does.
func (l *legs) startChange(name, then string) *changing {
	l.t.Helper()
	c := &changing{l: l, file: filepath.Join(l.host.Root, name), done: make(chan error, 1)}
	script, err := remote.ExclusiveScript(l.tgt, "echo > '"+c.file+".on'\n"+untilThere(c.file+".end")+then)
	if err != nil {
		l.t.Fatal(err)
	}
	go func() { _, err := remote.ExecScript(l.tgt, script); c.done <- err }()
	eventually(l.t, "the change under way", func() bool { return l.exists(c.file + ".on") })
	return c
}

func (c *changing) end() {
	c.l.t.Helper()
	if err := os.WriteFile(c.file+".end", nil, 0o644); err != nil {
		c.l.t.Fatal(err)
	}
	if err := <-c.done; err != nil {
		c.l.t.Errorf("the change failed: %v", err)
	}
}

// syncBuffer is a bytes.Buffer that can be read while another goroutine logs.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestARunWaitsForAChangeAndSeesItsResult(t *testing.T) {
	needSetsid(t)
	l := newToolchainHost(t)
	l.host.NeedFlock(t)
	l.shared()
	l.runtime("go", "1.27.4")
	l.program("go/1.27.5/bin/go", stubRuntime("1.27.5"))
	saw := filepath.Join(l.host.Root, "saw")
	detach, err := remote.DetachScript(l.as("r-4"), remote.RunsDirName+"/r-4", []string{"sh", "-c", "go > '" + saw + "'"}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(l.toolchain(), "go", "current")
	c := l.startChange("change", "rm '"+current+"' && ln -s 1.27.5 '"+current+"'")

	type answer struct {
		who, out string
		err      error
	}
	answers := make(chan answer, 3)
	go func() { out, err := remote.Exec(l.as("t-3"), []string{"go"}); answers <- answer{"a line", out, err} }()
	go func() { out, err := remote.ExecScript(l.tgt, detach); answers <- answer{"a dispatch", out, err} }()
	var log syncBuffer
	go func() {
		h, err := remote.Acquire(l.as("t-5"), remote.HoldEvents{Log: &log})
		if err == nil {
			err = h.Release()
		}
		answers <- answer{"a hold", "", err}
	}()
	select {
	case a := <-answers:
		t.Fatalf("%s did not wait for the change: %q, %v", a.who, a.out, a.err)
	case <-time.After(time.Second):
	}
	if want := "waiting on a toolchain change on " + l.tgt.Host + "\n"; log.String() != want {
		t.Errorf("the hold says %q, want %q", log.String(), want)
	}
	c.end()
	for range 3 {
		a := <-answers
		if a.err != nil {
			t.Errorf("%s failed: %v", a.who, a.err)
		}
		if a.who == "a line" && !strings.HasPrefix(a.out, "1.27.5 ") {
			t.Errorf("the line ran go %q, want 1.27.5", a.out)
		}
	}
	eventually(t, "the job's go 1.27.5", func() bool {
		b, _ := os.ReadFile(saw)
		return strings.HasPrefix(string(b), "1.27.5 ")
	})
}

// session runs a script as a caller with a terminal does, with stderr apart.
func (l *legs) session(script string, err error) (stdout, stderr string, code int) {
	l.t.Helper()
	if err != nil {
		l.t.Fatal(err)
	}
	argv, err := remote.SSHArgs(l.tgt)
	if err != nil {
		l.t.Fatal(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader(script)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	var ee *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &ee) {
		l.t.Fatal(err)
	}
	return o.String(), e.String(), cmd.ProcessState.ExitCode()
}

// sessions is every way to open one.
var sessions = map[string]func(remote.Target, remote.HoldEvents) (*remote.Hold, error){
	"Acquire": remote.Acquire, "Register": remote.Register,
}

func TestARunGivesUpOnAChangeAndStartsNothing(t *testing.T) {
	l := newUse(t)
	c := l.startChange("change", "")
	setToolchainWait(t, time.Second)
	marker := filepath.Join(l.host.Root, "started")

	const want = "dross: waiting for a toolchain change on this host to end\n" +
		"dross: the toolchain on this host was still being changed after 1s, so the command did not run\n"
	// 255, because any other code could be the command's own: a red suite, or a
	// mutation tool that found survivors.
	if out, said, code := l.session(remote.Script(l.as("t-3"), []string{"touch", marker})); out != "" || said != want || code != 255 {
		t.Errorf("a line: exit %d, stdout %q, stderr\n%swant exit 255 and\n%s", code, out, said, want)
	}
	if out, said, code := l.session(remote.DetachScript(l.as("r-4"), remote.RunsDirName+"/r-4", []string{"touch", marker}, time.Time{})); out != "" || said != want || code != 255 {
		t.Errorf("a dispatch: exit %d, stdout %q, stderr\n%swant exit 255 and\n%s", code, out, said, want)
	}
	if l.exists(l.run("r-4")) {
		t.Error("the dispatch that gave up made its run directory")
	}
	for name, open := range sessions {
		if _, err := open(l.as("t-5"), remote.HoldEvents{}); !errors.Is(err, remote.ErrToolchainChanging) || !strings.Contains(err.Error(), "after 1s") {
			t.Errorf("%s = %v, want ErrToolchainChanging after 1s", name, err)
		}
	}
	if out, ran, err := l.change(); err == nil || ran || out != "toolchain: another toolchain change on this host was not done after 1s\n" {
		t.Errorf("a second change: %q, %v, body run: %t", out, err, ran)
	}
	c.end()
	if l.exists(marker) {
		t.Error("a command started during the change")
	}
}

func TestTwoChangesNeverOverlap(t *testing.T) {
	l := newUse(t)
	on := filepath.Join(l.host.Root, "first.on")
	first := l.startChange("first", "rm '"+on+"'")
	second := filepath.Join(l.host.Root, "second")
	script, err := remote.ExclusiveScript(l.tgt, "if [ -e '"+on+"' ]; then exit 9; fi; echo > '"+second+"'")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := remote.ExecScript(l.tgt, script); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("the second change did not wait: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	first.end()
	if err := <-done; err != nil || !l.exists(second) {
		t.Errorf("the second change ended with %v, body run: %t", err, l.exists(second))
	}
}

func TestAKilledRunStopsCounting(t *testing.T) {
	l := newUse(t)
	l.write(filepath.Dir(l.useFile("r-0")), "r-0", "1\n")
	h := l.acquire(l.as("r-2"))
	l.refused(inProgress("r-2"))
	if err := syscall.Kill(readPid(t, l.useFile("r-2")), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the session gone", h.Lost)
	if !l.exists(l.useFile("r-2")) {
		t.Error("the killed run's file is gone, which nothing should have seen to")
	}
	l.allowed()
	// Under the gate a file nobody has locked belongs to nobody.
	if left, err := os.ReadDir(filepath.Dir(l.useFile("r-2"))); err != nil || len(left) != 0 {
		t.Errorf("the change left %v, %v", left, err)
	}
}

// TestAReplacedWorkdirIsNoticed: the workdir was replaced while a run waited for a
// change, and by the time that is over another change has the new one. A run that
// went by the directory it opened would start in the middle of it.
func TestAReplacedWorkdirIsNoticed(t *testing.T) {
	l := newUse(t)
	first := l.startChange("first", "")
	type held struct {
		h   *remote.Hold
		err error
	}
	got := make(chan held, 1)
	var log syncBuffer
	go func() {
		h, err := remote.Acquire(l.as("t-3"), remote.HoldEvents{Log: &log})
		got <- held{h, err}
	}()
	eventually(t, "the run waiting", func() bool { return log.String() != "" })
	if err := os.Rename(l.tgt.Workdir, l.tgt.Workdir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(l.tgt.Workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	second := l.startChange("second", "")
	first.end()
	select {
	case r := <-got:
		t.Fatalf("the run started during the second change: %+v, %v", r.h, r.err)
	case <-time.After(time.Second):
	}
	second.end()
	r := <-got
	if r.err != nil {
		t.Fatal(r.err)
	}
	l.refused(inProgress("t-3"))
	l.release(r.h)
}

// TestAWorkdirThatKeepsBeingReplaced is given up on: what was locked is never the
// workdir any more by the time the lock is there.
func TestAWorkdirThatKeepsBeingReplaced(t *testing.T) {
	l := newLegs(t)
	l.shared()
	calls := filepath.Join(l.host.Root, "calls")
	l.host.Tool(t, remote.LockTool, "#!/bin/sh\necho >> '"+calls+"'\nmv '"+l.tgt.Workdir+"' '"+l.host.Root+"/old.'$$\nmkdir '"+l.tgt.Workdir+"'\n")
	fourTimes := func(who string) {
		t.Helper()
		if b, err := os.ReadFile(calls); err != nil || len(b) != 4 {
			t.Errorf("%s locked %d times (%v), want once and 3 retries", who, len(b), err)
		}
		if err := os.RemoveAll(calls); err != nil {
			t.Fatal(err)
		}
	}
	if out, said, code := l.session(remote.Script(l.as("t-3"), []string{"echo", "ran"})); out != "" || code != 255 || !strings.Contains(said, "could not be registered") {
		t.Errorf("a line: %q, %q, exit %d; want it not to run", out, said, code)
	}
	fourTimes("the line")
	l.refused("could not lock " + l.tgt.Workdir)
	fourTimes("the change")
}

// TestAReplacedRegistrationIsNoticed: the file was replaced between being opened
// and being locked, so the lock is on one that no change looks at.
func TestAReplacedRegistrationIsNoticed(t *testing.T) {
	for _, c := range []struct {
		name     string
		replaced int // how many times
		locks    int
		runs     bool
	}{
		{"once", 1, 2, true},
		{"every time", 99, 4, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLegs(t)
			l.shared()
			file, calls := l.useFile("t-3"), filepath.Join(l.host.Root, "calls")
			// The gate is fd 6 and always free.
			l.host.Tool(t, remote.LockTool, fmt.Sprintf(`#!/bin/sh
for fd; do :; done
[ "$fd" = 7 ] || exit 0
echo >> '%[1]s'
if [ "$(wc -l < '%[1]s')" -le %[2]d ]; then mv '%[3]s' '%[3]s.old'; : > '%[3]s'; fi
`, calls, c.replaced, file))
			out, said, code := l.session(remote.Script(l.as("t-3"), []string{"echo", "ran"}))
			if c.runs && (out != "ran\n" || code != 0) {
				t.Errorf("%q, %q, exit %d; want the line to run", out, said, code)
			}
			if !c.runs && (out != "" || code != 255 || !strings.Contains(said, "could not be registered")) {
				t.Errorf("%q, %q, exit %d; want the line not to run", out, said, code)
			}
			if b, err := os.ReadFile(calls); err != nil || len(b) != c.locks {
				t.Errorf("the registration was locked %d times (%v), want %d", len(b), err, c.locks)
			}
			// The run is in the file that is there now, not only in the one that went.
			if b, err := os.ReadFile(file); c.runs && (err != nil || len(b) == 0) {
				t.Errorf("the registration reads %q, %v; want the run's pid", b, err)
			}
		})
	}
}

// TestDetachedJobInheritsTheRegistration, and the ssh that started it still
// returns while it runs. The host lock stays on fd 9; 8 is the runs root's and 6
// the gate's, and a job has neither.
func TestDetachedJobInheritsTheRegistration(t *testing.T) {
	needProc(t)
	l := newUse(t)
	childFile := filepath.Join(l.host.Root, "child")
	begun := time.Now()
	job := l.detach("r-2", []string{"bash", "-c", "echo $$ > '" + childFile + "'; exec sleep 300"}, time.Time{})
	if took := time.Since(begun); took > 60*time.Second {
		t.Errorf("the dispatch took %s", took)
	}
	for who, pid := range map[string]int{"the job": job, "its tool": readPid(t, childFile)} {
		for fd, want := range map[int]string{6: "", 7: l.useFile("r-2"), 8: "", 9: remote.HostLockPath} {
			if got, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", pid, fd)); got != want {
				t.Errorf("fd %d of %s is %q (%v), want %q", fd, who, got, err, want)
			}
		}
	}
}

// TestSessionsMakeNoWorkdir: a first run is held before anything is synced.
func TestSessionsMakeNoWorkdir(t *testing.T) {
	l := newLegs(t)
	for name, open := range sessions {
		h, err := open(l.as("t-3"), remote.HoldEvents{})
		if err != nil {
			t.Fatalf("%s = %v", name, err)
		}
		if l.exists(l.tgt.Workdir) {
			t.Errorf("%s made the workdir", name)
		}
		l.release(h)
	}
}

func TestRegisterTakesNoHostLock(t *testing.T) {
	l := newUse(t)
	r, err := remote.Register(l.as("t-3"), remote.HoldEvents{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Outcome != remote.Registered {
		t.Errorf("Outcome = %v, want registered", r.Outcome)
	}
	l.refused(inProgress("t-3"))
	other := l.acquire(l.as("r-2"))
	if other.Outcome != remote.Held || !other.Other.IsZero() {
		t.Errorf("another run is %v beside %+v, want the lock at once", other.Outcome, other.Other)
	}
	l.release(other)
	l.release(r)
	l.allowed()

	for name, tgt := range map[string]remote.Target{"no run": l.host.Target("dross"), "a change": remote.ForToolchainChange(l.as("t-3"))} {
		if s, err := remote.Register(tgt, remote.HoldEvents{}); !errors.Is(err, remote.ErrUnsafeTarget) {
			t.Errorf("%s: Register = %v, %v, want a refusal", name, s, err)
		}
	}
}

// TestARefusedHoldRegistersNothing: under the zero policy a busy host ends the
// session, and a change may be who has the host.
func TestARefusedHoldRegistersNothing(t *testing.T) {
	l := newUse(t)
	l.acquire(remote.ForToolchainChange(l.as("b-1")))
	tgt := l.as("t-3")
	tgt.Lock.Wait = remote.WaitPolicy{}
	if _, err := remote.Acquire(tgt, remote.HoldEvents{}); !errors.Is(err, remote.ErrHostBusy) {
		t.Errorf("Acquire = %v, want ErrHostBusy", err)
	}
	if l.exists(l.useFile("t-3")) {
		t.Error("the refused run registered")
	}
}

func TestAChangeIsNotRefusedByItsOwnHold(t *testing.T) {
	l := newUse(t)
	own := remote.ForToolchainChange(l.as("b-1"))
	h := l.acquire(own)
	if h.Outcome != remote.Held {
		t.Fatalf("Outcome = %v, want held", h.Outcome)
	}
	execOn(t, own, "true")
	l.allowed()
	l.release(h)
	// The same hold without the exemption is a run like any other.
	l.acquire(l.as("b-1"))
	l.refused(inProgress("b-1"))
}

// withoutFlock leaves the host every program but flock.
func (l *legs) withoutFlock() {
	l.t.Helper()
	bin := l.t.TempDir()
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		programs, err := os.ReadDir(dir)
		if err != nil {
			continue // a PATH may name a directory that is not there
		}
		for _, p := range programs {
			if p.Name() == remote.LockTool {
				continue
			}
			// The first directory that has a program is the one that counts.
			if err := os.Symlink(filepath.Join(dir, p.Name()), filepath.Join(bin, p.Name())); err != nil && !os.IsExist(err) {
				l.t.Fatal(err)
			}
		}
	}
	l.t.Setenv("PATH", bin)
}

func TestWithoutFlock(t *testing.T) {
	l := newLegs(t)
	l.shared()
	l.withoutFlock()
	if out, said, code := l.session(remote.Script(l.as("t-3"), []string{"echo", "ran"})); out != "ran\n" || said != "" || code != 0 {
		t.Errorf("a line: %q, %q, exit %d; want it to run and nothing said", out, said, code)
	}
	for name, open := range sessions {
		if _, err := open(l.as("t-3"), remote.HoldEvents{}); !errors.Is(err, remote.ErrLockTool) {
			t.Errorf("%s = %v, want ErrLockTool", name, err)
		}
	}
	l.refused("flock is not installed on this host, so there is no telling whether a run is using the toolchain; run dross doctor")
}

// TestAFlockThatFailsOnTheGate is as good as none: a line runs, a change does not.
// One that fails during the wait for a change is not, since the change goes on.
func TestAFlockThatFailsOnTheGate(t *testing.T) {
	l := newLegs(t)
	l.shared()
	line, err := remote.Script(l.as("t-3"), []string{"echo", "ran"})
	if err != nil {
		t.Fatal(err)
	}
	l.host.Tool(t, remote.LockTool, "#!/bin/sh\nexit 1\n")
	if out, said, code := l.session(line, nil); out != "ran\n" || code != 0 {
		t.Errorf("a line: %q, %q, exit %d; want it to run", out, said, code)
	}
	l.refused("could not lock " + l.tgt.Workdir)

	l.host.Tool(t, remote.LockTool, "#!/bin/sh\ncase \"$2\" in -n) exit 75 ;; esac\nexit 1\n")
	if out, said, code := l.session(line, nil); out != "" || code != 255 || !strings.Contains(said, "could not be registered") {
		t.Errorf("a line whose wait failed: %q, %q, exit %d; want it not to run", out, said, code)
	}
}

// TestEveryRootRegistersUnderTheGrant: a leg's lines run in a tree of its own, and
// that is not where a change looks.
func TestEveryRootRegistersUnderTheGrant(t *testing.T) {
	l := newLegs(t)
	l.host.NeedFlock(t)
	for name, tgt := range l.roots() {
		tgt.Lock.Holder.RunID = "r-7"
		on, end := filepath.Join(l.host.Root, "on"), filepath.Join(l.host.Root, "end")
		for _, f := range []string{on, end} {
			if err := os.RemoveAll(f); err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan error, 1)
		go func() {
			_, err := remote.Exec(tgt, []string{"sh", "-c", "echo > '" + on + "'; " + untilThere(end)})
			done <- err
		}()
		eventually(t, name+" running a line", func() bool { return l.exists(on) })
		l.refused(inProgress("r-7"))
		if err := os.WriteFile(end, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Errorf("%s: %v", name, err)
		}
		l.allowed()
		if tgt.Workdir != l.tgt.Workdir && l.exists(filepath.Join(tgt.Workdir, remote.RunsDirName)) {
			t.Errorf("%s has registrations of its own", name)
		}
		if t.Failed() {
			t.Fatalf("that was %s", name)
		}
	}
}

// TestOnlyRunsRegister: a target that names no run has nobody to register, and a
// status read or a probe for one that does must not wait for a change.
func TestOnlyRunsRegister(t *testing.T) {
	l := newLegs(t)
	l.shared()
	execOn(t, l.host.Target("dross"), "true")
	l.do(remote.StatusScript(l.as("r-2"), remote.RunsDirName+"/r-2"))
	if _, err := remote.Probe(l.as("r-2"), []string{"sh"}); err != nil {
		t.Error(err)
	}
	if l.exists(filepath.Dir(l.useFile("r-2"))) {
		t.Error("something registered")
	}
	execOn(t, l.as("r-2"), "true")
	if !l.exists(l.useFile("r-2")) {
		t.Error("a run's line did not register")
	}

	for _, id := range []string{"../r-1", "a/b", ".r-1"} {
		tgt := l.as(id)
		for name, build := range map[string]func() (string, error){
			"Script":     func() (string, error) { return remote.Script(tgt, []string{"true"}) },
			"HoldScript": func() (string, error) { return remote.HoldScript(tgt) },
			"DetachScript": func() (string, error) {
				return remote.DetachScript(tgt, remote.RunsDirName+"/r-1", []string{"true"}, time.Time{})
			},
		} {
			if script, err := build(); !errors.Is(err, remote.ErrUnsafeTarget) || script != "" {
				t.Errorf("%s of run %q = %q, %v, want a refusal", name, id, script, err)
			}
		}
	}
}

// TestAnUnregisteredRunDoesNotStart: something else is where the registrations
// belong, so a change could not see the run.
func TestAnUnregisteredRunDoesNotStart(t *testing.T) {
	l := newLegs(t)
	l.shared()
	l.write(filepath.Join(l.tgt.Workdir, remote.RunsDirName), ".use", "a file\n")
	marker := filepath.Join(l.host.Root, "started")
	_, said, code := l.session(remote.Script(l.as("t-3"), []string{"touch", marker}))
	if code != 255 || !strings.Contains(said, "dross: run t-3 could not be registered in ") || l.exists(marker) {
		t.Errorf("exit %d, command run: %t, stderr\n%s", code, l.exists(marker), said)
	}
	for name, open := range sessions {
		if _, err := open(l.as("t-3"), remote.HoldEvents{}); !errors.Is(err, remote.ErrRemoteCommand) || !strings.Contains(err.Error(), "could not be registered") {
			t.Errorf("%s = %v, want an error about the registration", name, err)
		}
	}
}

func TestExclusiveScriptRunsItsBody(t *testing.T) {
	l := newLegs(t)
	// No workdir yet: installing a runtime may come before the first sync. A cat
	// that had the script's stdin would swallow what follows it.
	out, err := l.try(remote.ExclusiveScript(l.tgt, "cat; echo body; exit 7"))
	var ee *remote.ExitError
	if !errors.As(err, &ee) || ee.Code != 7 || out != "body\n" {
		t.Errorf("the body's exit 7 came back as %v, with %q", err, out)
	}
	if left, err := os.ReadDir(l.tgt.Workdir); err != nil || len(left) != 0 {
		t.Errorf("the change left %v in the workdir (%v)", left, err)
	}

	// Cut off on the way, nothing of the body runs.
	marker := filepath.Join(l.host.Root, "started")
	script, err := remote.ExclusiveScript(l.tgt, "touch '"+marker+"'\necho second")
	if err != nil {
		t.Fatal(err)
	}
	cut, _, ok := strings.Cut(script, "echo second")
	if _, err := l.try(cut, nil); !ok || err == nil || l.exists(marker) {
		t.Errorf("a script cut off in its body: %v, body run: %t", err, l.exists(marker))
	}

	root := l.tgt
	root.Workdir = "/"
	for name, build := range map[string]func() (string, error){
		"nothing to run":        func() (string, error) { return remote.ExclusiveScript(l.tgt, " \n") },
		"no toolchain possible": func() (string, error) { return remote.ExclusiveScript(root, "true") },
	} {
		if script, err := build(); err == nil || script != "" {
			t.Errorf("%s: %q, %v, want a refusal", name, script, err)
		}
	}
}

// TestAKilledChangeStillExcludes: the body goes on when only the shell around it
// is killed, and no run may start until it has ended.
func TestAKilledChangeStillExcludes(t *testing.T) {
	needProc(t)
	l := newUse(t)
	setToolchainWait(t, time.Second)
	shell, end := filepath.Join(l.host.Root, "shell"), filepath.Join(l.host.Root, "end")
	// In a subshell $$ is still the shell around it.
	script, err := remote.ExclusiveScript(l.tgt, "echo $$ > '"+shell+"'\n"+untilThere(end))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = remote.ExecScript(l.tgt, script) }()
	kill(t, readPid(t, shell), 6)
	if _, err := remote.Exec(l.as("t-3"), []string{"true"}); !errors.Is(err, remote.ErrTransport) {
		t.Errorf("a run started during the body: %v", err)
	}
	if err := os.WriteFile(end, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a run let in", func() bool {
		_, err := remote.Exec(l.as("t-3"), []string{"true"})
		return err == nil
	})
}
