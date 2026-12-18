package remote

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Two kinds of proof live here. The ones on a fakeHost run the real scripts
// under bash against a /proc the test built, so they say the same thing on a
// laptop without one. The ones on a realHost dispatch a real job and kill it,
// which needs setsid, flock and /proc; they skip on macOS, and the remote gate
// is what runs them.

const (
	livePID = 4242
	bootNow = "11111111-aaaa-bbbb-cccc-000000000001"
	bootOld = "22222222-aaaa-bbbb-cccc-000000000002"
)

// fakeHost is a workdir holding one run directory, and a /proc tree.
type fakeHost struct {
	t    *testing.T
	bash string
	work string
	run  string // the run directory, relative to work
	proc string
	// path holds stand-ins for host programs, searched before the real ones.
	path string
}

// tempWorkdir is a temp dir a Target accepts. t.TempDir carries the subtest's
// name, whose punctuation Validate refuses in a workdir.
func tempWorkdir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dross-liveness-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash on PATH")
	}
	useTempLock(t)
	h := &fakeHost{t: t, bash: bash, work: tempWorkdir(t), run: ".dross-runs/r1", proc: t.TempDir(), path: t.TempDir()}
	old := procRoot
	procRoot = h.proc
	t.Cleanup(func() { procRoot = old })
	h.mkdir(filepath.Join(h.work, h.run))
	h.mkdir(filepath.Join(h.proc, "1"))
	h.mkdir(filepath.Join(h.proc, "self"))
	h.mkdir(filepath.Join(h.proc, "sys/kernel/random"))
	h.put(filepath.Join(h.proc, "sys/kernel/random/boot_id"), bootNow+"\n")
	return h
}

func (h *fakeHost) mkdir(dir string) {
	h.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
}

func (h *fakeHost) put(file, body string) {
	h.t.Helper()
	if err := os.WriteFile(file, []byte(body), 0o755); err != nil {
		h.t.Fatal(err)
	}
}

// files writes the run directory's own files.
func (h *fakeHost) files(m map[string]string) {
	h.t.Helper()
	for name, body := range m {
		h.put(filepath.Join(h.work, h.run, name), body)
	}
}

// process puts a process in the fake /proc.
func (h *fakeHost) process(pid int, state string, argv ...string) {
	h.t.Helper()
	dir := filepath.Join(h.proc, strconv.Itoa(pid))
	h.mkdir(dir)
	h.put(filepath.Join(dir, "status"), "Name:\tbash\nUmask:\t0022\nState:\t"+state+"\nTgid:\t1\n")
	var cmd string
	if len(argv) > 0 {
		cmd = strings.Join(argv, "\x00") + "\x00"
	}
	h.put(filepath.Join(dir, "cmdline"), cmd)
}

// jobArgv is the command line a detached job really has: what DetachScript
// hands to bash, unquoted by bash.
func jobArgv(t *testing.T) []string {
	t.Helper()
	script, err := DetachScript(lockedTarget(), ".dross-runs/r1", []string{"gremlins", "unleash"}, time.Time{})
	if err != nil {
		t.Fatalf("DetachScript = %v", err)
	}
	return []string{"bash", "-c", detachInner(t, script)}
}

// hook makes body run once, in the middle of a status read: just before the
// first read of a file called before, or just after the first read of one
// called after, whichever the script reaches first. Naming both sides is what
// lets one test catch the reads being swapped.
func (h *fakeHost) hook(before, after, body string) {
	h.t.Helper()
	once := filepath.Join(h.path, "once")
	for _, tool := range []string{"cat", "awk"} {
		bin, err := exec.LookPath(tool)
		if err != nil {
			h.t.Skipf("no %s on PATH", tool)
		}
		h.put(filepath.Join(h.path, tool), "#!"+h.bash+"\n"+
			"fire() { if mkdir "+shellQuote(once)+" 2>/dev/null; then\n"+body+"\nfi; }\n"+
			"for last; do :; done\n"+
			"case \"$last\" in */"+before+") fire ;; esac\n"+
			shellQuote(bin)+" \"$@\"; rc=$?\n"+
			"case \"$last\" in */"+after+") fire ;; esac\n"+
			"exit $rc\n")
	}
}

// fired fails the test when the hook never ran: the race was not staged, and
// whatever the status said proves nothing.
func (h *fakeHost) fired() {
	h.t.Helper()
	if _, err := os.Stat(filepath.Join(h.path, "once")); err != nil {
		h.t.Fatalf("the hook never ran: %v", err)
	}
}

// status runs the real StatusScript and parses what it printed.
func (h *fakeHost) status() RunStatus {
	h.t.Helper()
	return statusOf(h.t, h.bash, h.work, h.run, h.path)
}

func statusOf(t *testing.T, bash, work, run, path string) RunStatus {
	t.Helper()
	script, err := StatusScript(Target{Host: host, Workdir: work}, run)
	if err != nil {
		t.Fatalf("StatusScript = %v", err)
	}
	cmd := exec.Command(bash, "-s")
	cmd.Stdin = strings.NewReader(script)
	cmd.Env = append(os.Environ(), "PATH="+path+string(os.PathListSeparator)+os.Getenv("PATH"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("status script: %v\n%s\n%s", err, stderr.String(), script)
	}
	if stderr.Len() > 0 {
		t.Errorf("the status script wrote to stderr:\n%s", stderr.String())
	}
	st, err := ParseStatus(string(out))
	if err != nil {
		t.Fatalf("ParseStatus = %v\n%s", err, out)
	}
	return st
}

func TestRunLivenessVerdicts(t *testing.T) {
	const pid = "4242\n"
	ours := jobArgv(t)
	foreign := []string{"sleep", "300"}
	type files = map[string]string
	for _, tc := range []struct {
		name  string
		files files
		// state and argv describe process 4242; an empty state leaves it out.
		state string
		argv  []string
		want  Liveness
	}{
		// A run that ended without an exit code.
		{"gone while scheduled", files{"state": "scheduled", "pid": pid, "self": pid, "boot": bootNow}, "", nil, LivenessDead},
		{"gone while running", files{"state": "running", "pid": pid, "self": pid, "boot": bootNow}, "", nil, LivenessDead},
		{"gone before it wrote self", files{"state": "scheduled", "pid": pid, "boot": bootNow}, "", nil, LivenessDead},
		{"rebooted while scheduled", files{"state": "scheduled", "pid": pid, "self": pid, "boot": bootOld}, "S (sleeping)", foreign, LivenessRebooted},
		{"rebooted while running", files{"state": "running", "pid": pid, "self": pid, "boot": bootOld}, "S (sleeping)", foreign, LivenessRebooted},
		{"rebooted, pid free", files{"state": "running", "pid": pid, "self": pid, "boot": bootOld}, "", nil, LivenessRebooted},
		{"rebooted before the pid was recorded", files{"state": "scheduled", "boot": bootOld}, "", nil, LivenessRebooted},

		// A live process.
		{"alive", files{"state": "running", "pid": pid, "self": pid, "boot": bootNow}, "S (sleeping)", ours, LivenessAlive},
		{"alive before it wrote self", files{"state": "scheduled", "pid": pid, "boot": bootNow}, "R (running)", ours, LivenessAlive},
		{"exit file still empty", files{"state": "running", "pid": pid, "self": pid, "boot": bootNow, "exit": ""}, "S (sleeping)", ours, LivenessAlive},
		{"just forked, still the dispatching shell", files{"state": "scheduled", "pid": pid, "boot": bootNow}, "R (running)", []string{"bash", "-s"}, LivenessUnknown},
		{"pid reused", files{"state": "running", "pid": pid, "self": pid, "boot": bootNow}, "S (sleeping)", foreign, LivenessDead},
		{"pid reused by a run whose id starts the same", files{"state": "running", "pid": pid, "self": pid, "boot": bootNow}, "S (sleeping)",
			[]string{"bash", "-c", "printf x > '.dross-runs/r10/state'"}, LivenessDead},

		// A zombie has nothing left to run, whoever it belonged to.
		{"zombie", files{"state": "running", "pid": pid, "self": pid, "boot": bootNow}, "Z (zombie)", nil, LivenessDead},
		{"zombie before it wrote self", files{"state": "scheduled", "pid": pid, "boot": bootNow}, "Z (zombie)", nil, LivenessDead},

		// A run directory an earlier dross left: state, pid and started only.
		{"earlier dross, no pid file", files{"state": "scheduled"}, "", nil, LivenessUnknown},
		{"earlier dross, gone", files{"state": "running", "pid": pid, "started": "1700000000\n"}, "", nil, LivenessDead},
		{"earlier dross, alive", files{"state": "running", "pid": pid, "started": "1700000000\n"}, "S (sleeping)",
			[]string{"bash", "-c", "printf '%s' running > '.dross-runs/r1/state'; 'gremlins'"}, LivenessAlive},
		{"earlier dross, foreign command line", files{"state": "running", "pid": pid}, "S (sleeping)", foreign, LivenessUnknown},

		// finished is only written after an exit code, so without one the
		// directory is on its way out.
		{"exit file already removed", files{"state": "finished", "pid": pid, "self": pid, "boot": bootNow}, "", nil, LivenessUnknown},
		{"exit and state already removed", files{"pid": pid, "self": pid, "boot": bootNow}, "", nil, LivenessUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost(t)
			h.files(tc.files)
			if tc.state != "" {
				h.process(livePID, tc.state, tc.argv...)
			}
			st := h.status()
			if st.Liveness != tc.want {
				t.Errorf("Liveness = %v, want %v (%+v)", st.Liveness, tc.want, st)
			}
			if !st.DirExists || st.HasExit || st.State != tc.files["state"] {
				t.Errorf("the run's own fields are off: %+v", st)
			}
			wantPID := 0
			if tc.files["pid"] != "" {
				wantPID = livePID
			}
			if st.PID != wantPID {
				t.Errorf("PID = %d, want %d", st.PID, wantPID)
			}
		})
	}
}

// TestRunLivenessRefusesAPidThatIsNotOne: every one of these directories has a
// self file, so a value that got as far as a /proc path would come back dead —
// either the path is missing or what is there is not this run.
func TestRunLivenessRefusesAPidThatIsNotOne(t *testing.T) {
	for _, pid := range []string{"", "\n", "0", "-1", "-4242", "+4242", "4242x", "42 42", "self", "../outside", "007",
		"99999999999999999999", "$(touch pwned)", "4242; touch pwned", "*"} {
		t.Run(fmt.Sprintf("%q", pid), func(t *testing.T) {
			h := newFakeHost(t)
			h.files(map[string]string{"state": "running", "pid": pid, "self": "4242\n", "boot": bootNow})
			h.process(livePID, "S (sleeping)", "sleep", "300")
			st := h.status()
			if st.Liveness != LivenessUnknown || st.PID != 0 {
				t.Errorf("pid file %q read as %v with PID %d, want unknown and none", pid, st.Liveness, st.PID)
			}
			if _, err := os.Stat(filepath.Join(h.work, "pwned")); err == nil {
				t.Errorf("pid file %q ran a command", pid)
			}
		})
	}
	script, err := StatusScript(target(), ".dross-runs/r1")
	if err != nil {
		t.Fatalf("StatusScript = %v", err)
	}
	if strings.Contains(script, "kill") {
		t.Errorf("the status script signals something; kill -0 also reads another user's process as missing:\n%s", script)
	}
}

// TestRunLivenessClaimsNothingItCannotSee: no /proc, a /proc that hides other
// users' processes, and an entry that cannot be read.
func TestRunLivenessClaimsNothingItCannotSee(t *testing.T) {
	dead := map[string]string{"state": "running", "pid": "4242\n", "self": "4242\n", "boot": bootNow}
	remove := func(t *testing.T, p string) {
		t.Helper()
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("no /proc", func(t *testing.T) {
		h := newFakeHost(t)
		h.files(dead)
		remove(t, h.proc)
		if st := h.status(); st.Liveness != LivenessUnknown {
			t.Errorf("Liveness = %v on a host with no /proc, want unknown", st.Liveness)
		}
	})
	t.Run("hidden processes, our own run", func(t *testing.T) {
		h := newFakeHost(t)
		h.files(dead)
		remove(t, filepath.Join(h.proc, "1"))
		if st := h.status(); st.Liveness != LivenessDead {
			t.Errorf("Liveness = %v, want dead: our own process would have been visible", st.Liveness)
		}
	})
	t.Run("hidden processes, another user's run", func(t *testing.T) {
		h := newFakeHost(t)
		h.files(dead)
		remove(t, filepath.Join(h.proc, "1"))
		h.put(filepath.Join(h.path, "id"), "#!"+h.bash+"\necho 987654\n")
		if st := h.status(); st.Liveness != LivenessUnknown {
			t.Errorf("Liveness = %v, want unknown: that user's processes are hidden from us", st.Liveness)
		}
	})
	t.Run("unreadable command line", func(t *testing.T) {
		h := newFakeHost(t)
		h.files(dead)
		h.mkdir(filepath.Join(h.proc, strconv.Itoa(livePID)))
		if st := h.status(); st.Liveness != LivenessUnknown {
			t.Errorf("Liveness = %v for a process that is there but unreadable, want unknown", st.Liveness)
		}
	})
	t.Run("no boot id on the host", func(t *testing.T) {
		h := newFakeHost(t)
		h.files(dead)
		remove(t, filepath.Join(h.proc, "sys"))
		h.process(livePID, "S (sleeping)", jobArgv(t)...)
		if st := h.status(); st.Liveness != LivenessAlive {
			t.Errorf("Liveness = %v, want alive: a boot id nobody can read is not a reboot", st.Liveness)
		}
	})
}

// TestRunLivenessMatchesAQuotedRunDir: the job's command line spells the
// directory the way the shell quotes it, so a name holding a quote is not
// there byte for byte.
func TestRunLivenessMatchesAQuotedRunDir(t *testing.T) {
	h := newFakeHost(t)
	h.run = ".dross-runs/it's a run"
	h.mkdir(filepath.Join(h.work, h.run))
	h.files(map[string]string{"state": "running", "pid": "4242\n", "self": "4242\n", "boot": bootNow})
	h.process(livePID, "S (sleeping)", "bash", "-c", writeWhole("printf x", h.run+"/self"))
	if st := h.status(); st.Liveness != LivenessAlive {
		t.Errorf("Liveness = %v for a live run in %q, want alive", st.Liveness, h.run)
	}
}

// --- a run that moves while it is being read ----------------------------------

// finish is a run writing its exit code and leaving.
func (h *fakeHost) finish() string {
	dir := filepath.Join(h.work, h.run)
	return "echo 3 > " + shellQuote(filepath.Join(dir, "exit")) +
		"; printf finished > " + shellQuote(filepath.Join(dir, "state")) +
		"; rm -r " + shellQuote(filepath.Join(h.proc, strconv.Itoa(livePID)))
}

// TestStatusOfARunFinishingMidRead: the run is alive when the process is asked
// about and gone when its exit code is. With the exit read moved ahead of the
// process probe, the hook fires after that read instead, the code is missed
// and the probe then finds nobody: a run that finished, reported dead.
func TestStatusOfARunFinishingMidRead(t *testing.T) {
	for _, state := range []string{"scheduled", "running"} {
		t.Run(state, func(t *testing.T) {
			h := newFakeHost(t)
			h.files(map[string]string{"state": state, "pid": "4242\n", "self": "4242\n", "boot": bootNow, "packages": ""})
			h.process(livePID, "S (sleeping)", jobArgv(t)...)
			h.hook("state", "exit", h.finish())
			st := h.status()
			h.fired()
			if !st.HasExit || st.ExitCode != 3 {
				t.Errorf("the exit code written mid-read was missed: %+v", st)
			}
			if st.Liveness == LivenessDead || st.Liveness == LivenessRebooted {
				t.Errorf("a finished run reads as %v", st.Liveness)
			}
		})
	}
}

func TestStatusOfARunStartingMidRead(t *testing.T) {
	h := newFakeHost(t)
	h.files(map[string]string{"state": "scheduled", "pid": "4242\n", "self": "4242\n", "boot": bootNow, "packages": ""})
	h.process(livePID, "S (sleeping)", jobArgv(t)...)
	h.hook("exit", "state", "printf running > "+shellQuote(filepath.Join(h.work, h.run, "state")))
	st := h.status()
	h.fired()
	if st.Liveness != LivenessAlive || st.HasExit {
		t.Errorf("a run that started mid-read = %+v, want alive with no exit code", st)
	}
}

// TestStatusWithAnExitCodeHasEveryPackage: the last package fails and the run
// ends between the two reads. Reading packages first would report the exit
// code without the failure written before it.
func TestStatusWithAnExitCodeHasEveryPackage(t *testing.T) {
	h := newFakeHost(t)
	h.files(map[string]string{"state": "running", "pid": "4242\n", "self": "4242\n", "boot": bootNow,
		"packages": "0 yes ./internal/a\n"})
	h.process(livePID, "S (sleeping)", jobArgv(t)...)
	h.hook("exit", "packages", "echo '2 no ./internal/with space' >> "+
		shellQuote(filepath.Join(h.work, h.run, "packages"))+"; "+h.finish())
	st := h.status()
	h.fired()
	want := []PackageResult{{0, true, "./internal/a"}, {2, false, "./internal/with space"}}
	if !st.HasExit || !st.HasPackages || !reflect.DeepEqual(st.Packages, want) {
		t.Errorf("status = %+v, want an exit code and packages %+v", st, want)
	}
}

// TestStatusOfARunRemovedMidRead: a collect elsewhere removes a finished run
// between the process probe and the exit read.
func TestStatusOfARunRemovedMidRead(t *testing.T) {
	h := newFakeHost(t)
	h.files(map[string]string{"state": "finished", "exit": "0\n", "pid": "4242\n", "self": "4242\n", "boot": bootNow})
	h.hook("state", "exit", "rm -r "+shellQuote(filepath.Join(h.work, h.run)))
	st := h.status()
	h.fired()
	if st.DirExists {
		t.Errorf("a run directory removed mid-read parsed as present: %+v", st)
	}
	if st.Liveness != LivenessUnknown {
		t.Errorf("a removed run reads as %v, want no verdict", st.Liveness)
	}
}

func TestStatusOfAnEarlierFinishedRun(t *testing.T) {
	h := newFakeHost(t)
	h.files(map[string]string{"state": "finished", "exit": "1\n", "pid": "4242\n", "started": "1700000000\n"})
	st := h.status()
	if !st.HasExit || st.ExitCode != 1 || st.State != "finished" || !st.Started.Equal(time.Unix(1700000000, 0)) {
		t.Errorf("status = %+v, want finished with exit 1", st)
	}
	if st.HasPackages || st.Packages != nil {
		t.Errorf("a run with no packages file claims a package list: %+v", st)
	}
	if st.Liveness != LivenessUnknown {
		t.Errorf("Liveness = %v for a run with an exit code, want no verdict", st.Liveness)
	}
}

// TestStatusScriptChangesNothing runs the read against a run directory and
// compares it before and after. TestStatusScriptReadsWithoutDisturbing checks
// the text; this catches a write spelled some other way.
func TestStatusScriptChangesNothing(t *testing.T) {
	h := newFakeHost(t)
	h.files(map[string]string{"state": "running", "pid": "4242\n", "self": "4242\n", "boot": bootNow, "packages": "1 no ./a\n"})
	h.process(livePID, "S (sleeping)", jobArgv(t)...)
	snapshot := func() map[string]string {
		got := map[string]string{}
		err := filepath.Walk(h.work, func(p string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			body := ""
			if !info.IsDir() {
				b, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				body = string(b)
			}
			got[p] = info.ModTime().String() + body
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := snapshot()
	h.status()
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Errorf("a status read changed the workdir:\nbefore %q\nafter  %q", before, after)
	}
}

// --- parsing ------------------------------------------------------------------

func TestParseStatusReadsLiveness(t *testing.T) {
	for line, want := range map[string]Liveness{
		"live=alive\n": LivenessAlive, "live=dead\n": LivenessDead, "live=rebooted\n": LivenessRebooted,
		"live=unknown\n": LivenessUnknown, "live=\n": LivenessUnknown, "live=DEAD\n": LivenessUnknown, "": LivenessUnknown,
	} {
		st, err := ParseStatus(line + "state=running\nexit=\npid=7\ndir=yes\n")
		if err != nil {
			t.Fatalf("ParseStatus(%q) = %v", line, err)
		}
		if st.Liveness != want {
			t.Errorf("%q parsed as %v, want %v", line, st.Liveness, want)
		}
	}
	if s := LivenessUnknown.String(); s != "unknown" {
		t.Errorf("LivenessUnknown = %q", s)
	}
}

func TestParseStatusRefusesAMalformedPackageLine(t *testing.T) {
	old := diagStderr
	diagStderr = &strings.Builder{}
	defer func() { diagStderr = old }()
	for _, bad := range []string{"", "1", "1 no", "1 no ", "x no ./a", "1 maybe ./a", "1 no ./a\x01b"} {
		st, err := ParseStatus("dir=yes\nstate=running\npackages=yes\npackage=" + bad + "\n")
		if err == nil || !strings.Contains(err.Error(), "package") {
			t.Errorf("package line %q parsed as %+v, %v; want a refusal naming it", bad, st.Packages, err)
		}
	}
}

// --- a real job on a real /proc -----------------------------------------------

type realHost struct {
	t    *testing.T
	bash string
	work string
}

func newRealHost(t *testing.T) *realHost {
	t.Helper()
	bash := needFlock(t)
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not on PATH")
	}
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("no /proc")
	}
	useTempLock(t)
	return &realHost{t: t, bash: bash, work: tempWorkdir(t)}
}

const realRun = ".dross-runs/r1"

func (h *realHost) status() RunStatus {
	h.t.Helper()
	return statusOf(h.t, h.bash, h.work, realRun, h.work)
}

func (h *realHost) path(name string) string { return filepath.Join(h.work, realRun, name) }

// dispatch runs the real DetachScript and returns the job's pid.
func (h *realHost) dispatch(argv []string, at time.Time) int {
	h.t.Helper()
	tgt := lockedTarget()
	tgt.Workdir = h.work
	script, err := DetachScript(tgt, realRun, argv, at)
	if err != nil {
		h.t.Fatalf("DetachScript = %v", err)
	}
	cmd := exec.Command(h.bash, "-s")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("dispatch: %v\n%s", err, out)
	}
	pid := h.status().PID
	if pid <= 1 {
		h.t.Fatalf("the dispatch recorded pid %d", pid)
	}
	h.t.Cleanup(func() { killGroup(pid) })
	return pid
}

func killGroup(pid int) { _ = exec.Command("kill", "-KILL", "--", fmt.Sprintf("-%d", pid)).Run() }

// until reads the status until ok accepts it.
func (h *realHost) until(what string, ok func(RunStatus) bool) RunStatus {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		st := h.status()
		if ok(st) {
			return st
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(h.path("log"))
			h.t.Fatalf("never saw %s; last status %+v\nlog:\n%s", what, st, log)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestRealKilledRunReadsDead kills a real job in each of the places it can
// spend its life. The first verdict after alive has to be dead: an unknown on
// the way there means self was not written before the job settled in to wait.
func TestRealKilledRunReadsDead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  string
		at     time.Duration
		queued bool
	}{
		{"during its at sleep", "scheduled", time.Hour, false},
		{"queued for the lock", "scheduled", 0, true},
		{"running its tool", "running", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRealHost(t)
			if tc.queued {
				startLockChild(t, h.bash, prelude(t, Forever)).expect(t, "lock=acquired", 5*time.Second)
			}
			var at time.Time
			if tc.at > 0 {
				at = time.Now().Add(tc.at)
			}
			pid := h.dispatch([]string{"sleep", "300"}, at)
			h.until("a live "+tc.state+" run", func(st RunStatus) bool {
				if tc.queued {
					if log, _ := os.ReadFile(h.path("log")); !strings.Contains(string(log), "lock=waiting") {
						return false
					}
				}
				_, err := os.Stat(h.path(selfFile))
				return err == nil && st.Liveness == LivenessAlive && st.State == tc.state
			})
			killGroup(pid)
			st := h.until("the run leave", func(st RunStatus) bool { return st.Liveness != LivenessAlive })
			if st.Liveness != LivenessDead || st.State != tc.state || st.HasExit {
				t.Errorf("a killed run = %+v, want dead, %s and no exit code", st, tc.state)
			}

			// The same directory after a reboot, its pid now somebody else's.
			for file, body := range map[string]string{bootFile: bootOld, "pid": strconv.Itoa(os.Getpid()) + "\n"} {
				if err := os.WriteFile(h.path(file), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if st := h.status(); st.Liveness != LivenessRebooted {
				t.Errorf("Liveness = %v with another boot id, want rebooted", st.Liveness)
			}
		})
	}
}

// TestStatusSaysWhatADeadRunLeftRunning: only a process that can still run, in the
// group of a job that is gone, counts.
func TestStatusSaysWhatADeadRunLeftRunning(t *testing.T) {
	const pid = 101
	tool := func(h *fakeHost) { h.member(pid+1, "R", pid) }
	for _, tc := range []struct {
		name string
		host func(h *fakeHost)
		live Liveness
		left bool
	}{
		{"its tool", tool, LivenessDead, true},
		{"its tool, beside its own zombie", func(h *fakeHost) {
			h.process(pid, "Z (zombie)")
			h.member(pid, "Z", pid)
			tool(h)
		}, LivenessDead, true},
		{"its tool, after an exit code", func(h *fakeHost) {
			h.files(map[string]string{"state": "finished", "exit": "137\n"})
			tool(h)
		}, LivenessUnknown, true},
		{"nothing", func(h *fakeHost) {}, LivenessDead, false},
		{"a zombie", func(h *fakeHost) { h.member(pid+1, "Z", pid) }, LivenessDead, false},
		{"another group's process", func(h *fakeHost) { h.member(pid+1, "R", pid+1) }, LivenessDead, false},
		{"its pid in use again", func(h *fakeHost) {
			h.process(pid, "S (sleeping)", "somebody", "else")
			h.member(pid, "S", pid)
			tool(h)
		}, LivenessDead, false},
		{"a reboot", func(h *fakeHost) { h.files(map[string]string{bootFile: bootOld + "\n"}); tool(h) }, LivenessRebooted, false},
		{"still alive", func(h *fakeHost) { h.liveRun(pid); tool(h) }, LivenessAlive, false},
		{"an earlier dross, its pid in use", func(h *fakeHost) {
			for _, f := range []string{selfFile, bootFile} {
				if err := os.Remove(filepath.Join(h.work, h.run, f)); err != nil {
					h.t.Fatal(err)
				}
			}
			h.process(pid, "S (sleeping)", "somebody", "else")
			h.member(pid, "S", pid)
		}, LivenessUnknown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost(t)
			h.files(map[string]string{"pid": strconv.Itoa(pid) + "\n", "state": "running", selfFile: "x", bootFile: bootNow + "\n"})
			h.member(7, "S", 7) // a host always has some other process
			tc.host(h)
			if st := h.status(); st.Liveness != tc.live || st.GroupLeft != tc.left {
				t.Errorf("Liveness = %v, GroupLeft = %v; want %v, %v", st.Liveness, st.GroupLeft, tc.live, tc.left)
			}
		})
	}
}

// TestRealToolOutlivesItsRun kills only the job's own process.
func TestRealToolOutlivesItsRun(t *testing.T) {
	h := newRealHost(t)
	pid := h.dispatch([]string{"sleep", "300"}, time.Time{})
	h.until("a live tool", func(st RunStatus) bool {
		out, _ := exec.Command("pgrep", "-g", strconv.Itoa(pid), "-x", "sleep").Output()
		return st.Liveness == LivenessAlive && st.State == "running" && len(out) > 0
	})
	if err := exec.Command("kill", "-KILL", strconv.Itoa(pid)).Run(); err != nil {
		t.Fatal(err)
	}
	if st := h.until("the job leave", func(st RunStatus) bool { return st.Liveness != LivenessAlive }); st.Liveness != LivenessDead || !st.GroupLeft {
		t.Errorf("with its tool still running the run = %+v, want dead with something left", st)
	}
	killGroup(pid)
	h.until("the tool leave", func(st RunStatus) bool { return st.Liveness == LivenessDead && !st.GroupLeft })
}

// TestRealFinishedRunLeavesWholeFiles follows a job to its end: never dead on
// the way, its exit code at the end, and no half-written file left beside it.
func TestRealFinishedRunLeavesWholeFiles(t *testing.T) {
	h := newRealHost(t)
	pid := h.dispatch([]string{"bash", "-c", "sleep 0.3; exit 7"}, time.Time{})
	h.until("an exit code", func(st RunStatus) bool {
		if st.Liveness == LivenessDead || st.Liveness == LivenessRebooted {
			t.Fatalf("a run on its way to finishing read as %v: %+v", st.Liveness, st)
		}
		return st.HasExit
	})
	st := h.until("finished", func(st RunStatus) bool { return st.State == "finished" })
	if st.ExitCode != 7 || !st.HasPackages || len(st.Packages) != 0 || st.PID != pid || st.Started.IsZero() {
		t.Errorf("finished run = %+v, want exit 7, an empty package list, pid %d and a start time", st, pid)
	}
	if self, err := os.ReadFile(h.path(selfFile)); err != nil || string(self) != strconv.Itoa(pid)+"\n" {
		t.Errorf("self = %q, %v; want the recorded pid %d", self, err, pid)
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(h.path(bootFile)); err != nil || string(got) != string(boot) {
		t.Errorf("boot = %q, %v; want the host's %q", got, err, boot)
	}
	if left, _ := filepath.Glob(h.path("*.tmp")); len(left) > 0 {
		t.Errorf("temp files left in the run directory: %v", left)
	}
}

// TestRealProcessesThatAreNotTheRun: pid 1 belongs to root, so a probe by
// signal would be refused and read that as gone; and a child nobody has
// waited for is a zombie with a /proc entry but nothing left to run.
func TestRealProcessesThatAreNotTheRun(t *testing.T) {
	h := newRealHost(t)
	if err := os.MkdirAll(h.path(""), 0o755); err != nil {
		t.Fatal(err)
	}
	set := func(pid int) {
		t.Helper()
		for file, body := range map[string]string{"state": "running", "pid": strconv.Itoa(pid) + "\n"} {
			if err := os.WriteFile(h.path(file), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	set(1)
	if st := h.status(); st.Liveness != LivenessUnknown {
		t.Errorf("pid 1 with no self file reads %v, want unknown", st.Liveness)
	}

	child := exec.Command("true")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	set(child.Process.Pid)
	h.until("the zombie read dead", func(st RunStatus) bool { return st.Liveness == LivenessDead })
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", child.Process.Pid)); err != nil {
		t.Errorf("the child was already reaped, so no zombie was read: %v", err)
	}
}
