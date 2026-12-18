package remote

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// As in liveness_test.go: the fakeHost tests run the script against a /proc the
// test built, with a stand-in for kill, and say the same on every machine. The
// realHost ones signal real processes and need setsid, flock and /proc.

// cancelOn runs CancelScript on a workdir, with pre ahead of it in the same
// shell, and returns the outcome it reported.
func cancelOn(t *testing.T, bash, work, runDir, treeDir, pre string) CancelOutcome {
	t.Helper()
	script, err := CancelScript(Target{Host: host, Workdir: work}, runDir, treeDir)
	if err != nil {
		t.Fatalf("CancelScript = %v", err)
	}
	cmd := exec.Command(bash, "-s")
	cmd.Stdin = strings.NewReader(pre + script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cancel: %v\n%s\n%s", err, out, script)
	}
	outcome, err := ParseCancel(string(out))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return outcome
}

func (h *fakeHost) kills() string { return filepath.Join(h.path, "kills") }

// cancel runs the script with a kill that records its arguments, then runs body.
// A function is found ahead of the builtin, so no signal can leave the test.
func (h *fakeHost) cancel(body string) CancelOutcome {
	h.t.Helper()
	return cancelOn(h.t, h.bash, h.work, h.run, "",
		"sleep() { :; }\nkill() { printf '%s\\n' \"$*\" >> "+shellQuote(h.kills())+"\n"+body+"\n:; }\n")
}

// signalled is each kill the script made, in order.
func (h *fakeHost) signalled() []string {
	h.t.Helper()
	b, err := os.ReadFile(h.kills())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// member gives a process in the fake /proc a stat line. The command name is the
// worst one the format allows.
func (h *fakeHost) member(pid int, state string, group int) {
	h.t.Helper()
	dir := filepath.Join(h.proc, strconv.Itoa(pid))
	h.mkdir(dir)
	h.put(filepath.Join(dir, "stat"), fmt.Sprintf("%d (a) b (c) %s 1 %d %d 0 -1\n", pid, state, group, group))
}

// liveRun is a run whose job is alive and leads its group.
func (h *fakeHost) liveRun(pid int) {
	h.t.Helper()
	h.files(map[string]string{"pid": strconv.Itoa(pid) + "\n", "state": "running", selfFile: "x", bootFile: bootNow + "\n"})
	h.process(pid, "S (sleeping)", jobArgv(h.t)...)
	h.member(pid, "S", pid)
	h.member(7, "S", 7) // a host always has some other process
}

func (h *fakeHost) wantGone() {
	h.t.Helper()
	if _, err := os.Lstat(filepath.Join(h.work, h.run)); !os.IsNotExist(err) {
		h.t.Errorf("the run directory is still there: %v", err)
	}
}

// TestCancelSignalsTheGroupOfALiveRun, with TERM first and KILL only when that
// was not enough.
func TestCancelSignalsTheGroupOfALiveRun(t *testing.T) {
	group := fmt.Sprintf("-- -%d", livePID)
	t.Run("ends at once", func(t *testing.T) {
		h := newFakeHost(t)
		h.liveRun(livePID)
		if got := h.cancel("rm -rf " + shellQuote(filepath.Join(h.proc, strconv.Itoa(livePID)))); got != CancelKilled {
			t.Errorf("cancel = %q, want killed", got)
		}
		if got := h.signalled(); len(got) != 1 || got[0] != "-TERM "+group {
			t.Errorf("signalled %q, want one TERM to the group", got)
		}
		h.wantGone()
	})
	t.Run("a child ignores TERM", func(t *testing.T) {
		h := newFakeHost(t)
		h.liveRun(livePID)
		h.member(livePID+1, "R", livePID)
		h.member(livePID+2, "R", livePID+2) // somebody else's
		if got := h.cancel("rm -rf " + shellQuote(filepath.Join(h.proc, strconv.Itoa(livePID))) +
			"\n[ \"$1\" = -KILL ] && rm -rf " + shellQuote(filepath.Join(h.proc, strconv.Itoa(livePID+1)))); got != CancelKilled {
			t.Errorf("cancel = %q, want killed", got)
		}
		got := h.signalled()
		if len(got) != cancelWaitTries+1 || got[0] != "-TERM "+group || got[len(got)-1] != "-KILL "+group {
			t.Errorf("signalled %q, want TERMs and then one KILL", got)
		}
		h.wantGone()
	})
	t.Run("only a zombie is left", func(t *testing.T) {
		h := newFakeHost(t)
		h.liveRun(livePID)
		h.member(livePID, "Z", livePID)
		if got := h.cancel(""); got != CancelKilled || len(h.signalled()) != 1 {
			t.Errorf("cancel = %q after %q, want killed after one signal", got, h.signalled())
		}
	})
	t.Run("nothing ends it", func(t *testing.T) {
		h := newFakeHost(t)
		h.liveRun(livePID)
		if got := h.cancel(""); got != CancelUnconfirmed {
			t.Errorf("cancel = %q for a run that outlived KILL, want could not confirm", got)
		}
		h.wantGone()
	})
	t.Run("the process list cannot be read", func(t *testing.T) {
		h := newFakeHost(t)
		h.liveRun(livePID)
		if got := h.cancel("rm -rf " + shellQuote(h.proc) + "/[0-9]*/stat"); got != CancelUnconfirmed {
			t.Errorf("cancel = %q with no process to be seen, want could not confirm", got)
		}
		if got := h.signalled(); got[len(got)-1] != "-KILL "+group {
			t.Errorf("signalled %q, want it to go on to KILL", got)
		}
		h.wantGone()
	})
	t.Run("not leading its group yet", func(t *testing.T) {
		h := newFakeHost(t)
		h.liveRun(livePID)
		h.member(livePID, "S", 99)
		// The first signal finds no group. By the second the job leads one.
		if got := h.cancel("[ \"$(wc -l < " + shellQuote(h.kills()) + ")\" -ge 2 ] && rm -rf " +
			shellQuote(filepath.Join(h.proc, strconv.Itoa(livePID)))); got != CancelKilled || len(h.signalled()) != 2 {
			t.Errorf("cancel = %q after %q, want killed by the second TERM", got, h.signalled())
		}
	})
}

// TestCancelRemovesTheTreeAfterTheKill: the tool is still reading its sources
// when the signal goes out.
func TestCancelRemovesTheTreeAfterTheKill(t *testing.T) {
	h := newFakeHost(t)
	h.work = filepath.Join(h.work, "dross")
	h.run = path1("r-1")
	h.mkdir(filepath.Join(h.work, h.run))
	h.liveRun(livePID)
	h.process(livePID, "S", "bash", "-c", "printf x > '"+h.run+"/self'")
	tree := legTree(t, h.work, "r-1")
	seen := filepath.Join(h.path, "seen")
	got := cancelOn(t, h.bash, h.work, h.run, tree, "sleep() { :; }\nkill() { ls "+
		shellQuote(tree)+" "+shellQuote(h.run)+" > "+shellQuote(seen)+" 2>&1; rm -rf "+
		shellQuote(filepath.Join(h.proc, strconv.Itoa(livePID)))+"; }\n")
	if got != CancelKilled {
		t.Errorf("cancel = %q, want killed", got)
	}
	if b, err := os.ReadFile(seen); err != nil || !strings.Contains(string(b), "a.txt") || !strings.Contains(string(b), "state") {
		t.Errorf("at the kill the tree and run directory held %q, %v", b, err)
	}
	if _, err := os.Lstat(filepath.Dir(tree)); !os.IsNotExist(err) {
		t.Errorf("the tree survived: %v", err)
	}
	h.wantGone()
}

// TestCancelSignalsNothingItCannotTie to the run. The directory goes all the
// same.
func TestCancelSignalsNothingItCannotTie(t *testing.T) {
	foreign := []string{"sleep", "300"}
	ended := func(h *fakeHost) {
		h.files(map[string]string{"pid": "4242\n", "state": "running", selfFile: "x", bootFile: bootNow})
		h.member(7, "S", 7)
	}
	for _, tc := range []struct {
		name  string
		setup func(h *fakeHost)
		want  CancelOutcome
	}{
		{"process gone", ended, CancelNothing},
		{"process gone, its own zombie left", func(h *fakeHost) {
			ended(h)
			h.process(livePID, "Z (zombie)")
			h.member(livePID, "Z", livePID)
		}, CancelNothing},
		{"job gone, its child running", func(h *fakeHost) {
			ended(h)
			h.member(livePID+1, "R", livePID)
		}, CancelUnconfirmed},
		{"job a zombie, its child running", func(h *fakeHost) {
			ended(h)
			h.process(livePID, "Z (zombie)")
			h.member(livePID, "Z", livePID)
			h.member(livePID+1, "R", livePID)
		}, CancelUnconfirmed},
		{"rebooted, the number now a group's", func(h *fakeHost) {
			ended(h)
			h.files(map[string]string{bootFile: bootOld})
			h.member(livePID+1, "R", livePID)
		}, CancelNothing},
		{"pid reused", func(h *fakeHost) {
			h.files(map[string]string{"pid": "4242\n", "state": "running", selfFile: "x", bootFile: bootNow})
			h.process(livePID, "S", foreign...)
		}, CancelNotOurs},
		{"pid reused after a reboot", func(h *fakeHost) {
			h.files(map[string]string{"pid": "4242\n", "state": "running", selfFile: "x", bootFile: bootOld})
			h.process(livePID, "S", foreign...)
		}, CancelNotOurs},
		{"rebooted, pid free", func(h *fakeHost) {
			h.files(map[string]string{"pid": "4242\n", "state": "scheduled", bootFile: bootOld})
		}, CancelNothing},
		{"earlier dross, finished, pid reused", func(h *fakeHost) {
			h.files(map[string]string{"pid": "4242\n", "state": "finished", "exit": "0\n"})
			h.process(livePID, "S", foreign...)
		}, CancelNotOurs},
		{"earlier dross, pid reused", func(h *fakeHost) {
			h.files(map[string]string{"pid": "4242\n", "state": "running"})
			h.process(livePID, "S", foreign...)
		}, CancelUnconfirmed},
		{"no pid file", func(h *fakeHost) { h.files(map[string]string{"state": "scheduled"}) }, CancelUnconfirmed},
		{"run directory gone", func(h *fakeHost) {
			if err := os.RemoveAll(filepath.Join(h.work, h.run)); err != nil {
				h.t.Fatal(err)
			}
		}, CancelUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost(t)
			tc.setup(h)
			if got := h.cancel(""); got != tc.want {
				t.Errorf("cancel = %q, want %q", got, tc.want)
			}
			if got := h.signalled(); got != nil {
				t.Errorf("signalled %q", got)
			}
			h.wantGone()
		})
	}
}

// earlierJob is the command line of a job as dross dispatched it before 1.10.5,
// with its wait for the host lock left out. What ties it to its run is the paths
// it writes to.
func earlierJob(runDir, tool string) []string {
	at := func(name string) string { return shellQuote(runDir + "/" + name) }
	return []string{"bash", "-c", "date +%s > " + at("started") + "; printf '%s' running > " + at("state") + "; " + tool +
		"; __c=$?; printf '%s\\n' \"$__c\" > " + at("exit") + "; printf '%s' finished > " + at("state")}
}

// TestCancelSignalsAnEarlierDrossRun. It left no self, boot or packages file, and
// its command line alone says the process is the run.
func TestCancelSignalsAnEarlierDrossRun(t *testing.T) {
	for _, state := range []string{"scheduled", "running"} {
		t.Run(state, func(t *testing.T) {
			h := newFakeHost(t)
			h.files(map[string]string{"pid": strconv.Itoa(livePID) + "\n", "state": state})
			h.process(livePID, "S (sleeping)", earlierJob(h.run, "gremlins unleash")...)
			h.member(livePID, "S", livePID)
			h.member(7, "S", 7)
			if got := h.cancel("rm -rf " + shellQuote(filepath.Join(h.proc, strconv.Itoa(livePID)))); got != CancelKilled {
				t.Errorf("cancel = %q, want killed", got)
			}
			if got, want := h.signalled(), fmt.Sprintf("-TERM -- -%d", livePID); len(got) != 1 || got[0] != want {
				t.Errorf("signalled %q, want %q once", got, want)
			}
			h.wantGone()
		})
	}
}

// TestCancelNeverSignalsAnUnsafePid. `kill -- -1` is every process the user
// has, so pid 1 is refused even where the probe says it is this run.
func TestCancelNeverSignalsAnUnsafePid(t *testing.T) {
	for _, pid := range []string{"", "\n", "0", "1", "-1", "-4242", "4242x", "x", "1 4242", "$(id -u)", "* "} {
		t.Run(strconv.Quote(pid), func(t *testing.T) {
			h := newFakeHost(t)
			h.files(map[string]string{"pid": pid, "state": "running", selfFile: "x", bootFile: bootNow})
			h.process(1, "S", jobArgv(t)...)
			h.member(1, "S", 1)
			h.process(livePID, "S", jobArgv(t)...)
			h.member(livePID, "S", livePID)
			if got := h.cancel(""); got != CancelUnconfirmed {
				t.Errorf("cancel = %q, want could not confirm", got)
			}
			if got := h.signalled(); got != nil {
				t.Errorf("signalled %q for pid %q", got, pid)
			}
		})
	}
}

// legTree makes a leg's tree on a workdir and returns the path a record keeps.
func legTree(t *testing.T, work, id string) string {
	t.Helper()
	tree, err := RunTree(Target{Host: host, Workdir: work}, id)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(tree.Workdir, "a.txt"))
	return tree.Workdir
}

func putFile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestCancelRemovesOneRunExactly, beside neighbours whose names begin the same.
func TestCancelRemovesOneRunExactly(t *testing.T) {
	h := newFakeHost(t)
	// One level down, so the runs root is inside the temp dir too.
	h.work = filepath.Join(h.work, "dross")
	runs := filepath.Join(h.work, RunsDirName)
	root, err := RunsRoot(Target{Host: host, Workdir: h.work})
	if err != nil {
		t.Fatal(err)
	}
	const odd = "it's r-1"
	for _, id := range []string{odd, "it", "s", "r-1", "r-10"} {
		putFile(t, filepath.Join(runs, id, "state"))
	}
	legTree(t, h.work, "r-10")
	tree := legTree(t, h.work, "r-1")
	putFile(t, filepath.Join(root, "seed", "a.txt"))
	putFile(t, filepath.Join(root, "deps", "k", "a.txt"))

	stays := []string{filepath.Join(runs, "it", "state"), filepath.Join(runs, "s", "state"),
		filepath.Join(runs, "r-10", "state"), filepath.Join(root, "r-10", "tree", "a.txt"),
		filepath.Join(root, "seed", "a.txt"), filepath.Join(root, "deps", "k", "a.txt")}
	check := func(gone, stay []string) {
		t.Helper()
		for _, p := range gone {
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("%s survived: %v", p, err)
			}
		}
		for _, p := range stay {
			if _, err := os.Lstat(p); err != nil {
				t.Errorf("%s is gone: %v", p, err)
			}
		}
	}
	cancelOn(t, h.bash, h.work, path1(odd), "", "")
	check([]string{filepath.Join(runs, odd)}, append(stays, filepath.Join(runs, "r-1", "state"), tree))
	cancelOn(t, h.bash, h.work, path1("r-1"), tree, "")
	check([]string{filepath.Join(runs, "r-1"), filepath.Dir(tree)}, stays)
}

// The next three read the script itself. They are what the one-line cancel that
// came before CancelScript was held to, and hold for whatever replaces it.

// cancelText is the script for one run with a tree.
func cancelText(t *testing.T) string {
	t.Helper()
	s, err := CancelScript(Target{Host: host, Workdir: "/srv/dross"}, path1("r-1"), "/srv/.dross-cache/dross.runs/r-1/tree")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestCancelLineKillsTheProcessGroup: setsid made the job a group leader, so a
// signal to the bare pid would leave gremlins and its `go test` children
// running for an hour after the user was told the run was cancelled.
func TestCancelLineKillsTheProcessGroup(t *testing.T) {
	kills := 0
	for _, line := range strings.Split(cancelText(t), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "kill ") {
			continue
		}
		kills++
		if !strings.HasPrefix(strings.TrimSpace(line), `kill -"$1" -- "-$__pid"`) {
			t.Errorf("a kill does not signal the process group: %s", line)
		}
	}
	if kills == 0 {
		t.Error("the cancel signals nothing")
	}
}

// TestCancelLineRemovesTheRunDirectory, after the kill, and whatever came of it:
// a run directory left on the host is one a later look could still take for a
// run.
func TestCancelLineRemovesTheRunDirectory(t *testing.T) {
	s := cancelText(t)
	const rm = "__dross_remove '/srv/dross/.dross-runs/r-1'"
	end, gone := strings.Index(s, "__dross_end TERM"), strings.LastIndex(s, rm)
	if end < 0 || gone < end {
		t.Errorf("the run directory is not removed after the kill:\n%s", s)
	}
	if !strings.Contains(s, "\nesac\n__dross_remove ") {
		t.Errorf("the removal hangs on what the kill did:\n%s", s)
	}
}

// TestCancelLineQuotesItsPaths: an unquoted path under rm -rf is the worst place
// there is for a word split. A workdir with a space or a quote is refused, so
// the run id is the part that can hold one.
func TestCancelLineQuotesItsPaths(t *testing.T) {
	s, err := CancelScript(Target{Host: host, Workdir: "/srv/dross"}, path1("it's r-1"), "")
	if err != nil {
		t.Fatal(err)
	}
	const quoted = `'/srv/dross/.dross-runs/it'\''s r-1'`
	if !strings.Contains(s, "__dross_remove "+quoted+"\n") {
		t.Errorf("the run directory is not quoted as %s:\n%s", quoted, s)
	}
	if strings.Contains(strings.ReplaceAll(s, `it'\''s r-1`, ""), "it's r-1") {
		t.Errorf("the run directory also appears unquoted:\n%s", s)
	}
}

func path1(id string) string { return RunsDirName + "/" + id }

// TestCancelRemovesTheTreeWithNoWorkdir: nobody's process can be read, and the
// script must not go on in whatever directory the session started in.
func TestCancelRemovesTheTreeWithNoWorkdir(t *testing.T) {
	h := newFakeHost(t)
	work := filepath.Join(h.work, "gone")
	tree := legTree(t, work, "r-1")
	// The same relative run directory, where the shell starts.
	bystander := t.TempDir()
	putFile(t, filepath.Join(bystander, RunsDirName, "r-1", "state"))
	if got := cancelOn(t, h.bash, work, path1("r-1"), tree, "cd "+shellQuote(bystander)+"\n"); got != CancelUnconfirmed {
		t.Errorf("cancel = %q with no workdir, want could not confirm", got)
	}
	if _, err := os.Lstat(filepath.Dir(tree)); !os.IsNotExist(err) {
		t.Errorf("the tree survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bystander, RunsDirName, "r-1", "state")); err != nil {
		t.Errorf("the cancel reached outside the workdir: %v", err)
	}
}

// TestCancelRefusesAPathThatIsNotTheRuns: both paths come from a file a person
// can edit, and both end up under rm -rf.
func TestCancelRefusesAPathThatIsNotTheRuns(t *testing.T) {
	tgt := Target{Host: host, Workdir: "/srv/dross"}
	const root = "/srv/.dross-cache/dross.runs"
	for _, tree := range []string{"", root + "/r-1", root + "/r-1/tree"} {
		if _, err := CancelScript(tgt, ".dross-runs/r-1", tree); err != nil {
			t.Errorf("CancelScript refused tree %q: %v", tree, err)
		}
	}
	for _, tc := range []struct{ runDir, tree string }{
		{".dross-runs/r-1", root + "/r-2/tree"}, {".dross-runs/r-1", root},
		{".dross-runs/r-1", root + "/seed"}, {".dross-runs/seed", root + "/seed"},
		{".dross-runs/r-1", root + "/r-1/../seed"}, {".dross-runs/r-1", "/srv/.dross-cache/other.runs/r-1/tree"},
		{".dross-runs/r-1", "/srv/dross"}, {".dross-runs/r-1", "/"}, {".dross-runs/r-1", "r-1/tree"},
		{"", ""}, {".dross-runs", ""}, {".dross-runs/", ""}, {".dross-runs/..", ""}, {".dross-runs/.", ""},
		{"..", ""}, {"/srv/dross/.dross-runs/r-1", ""}, {"src/r-1", ""}, {".dross-runs/a/r-1", ""},
	} {
		if s, err := CancelScript(tgt, tc.runDir, tc.tree); !errors.Is(err, ErrUnsafeTarget) || s != "" {
			t.Errorf("CancelScript(%q, %q) = %q, %v; want a refusal", tc.runDir, tc.tree, s, err)
		}
	}
	if s, err := CancelScript(Target{Host: "-x", Workdir: "/srv/dross"}, ".dross-runs/r-1", ""); err == nil || s != "" {
		t.Errorf("an unsafe host got %q, %v", s, err)
	}
}

func TestParseCancelReadsTheOutcome(t *testing.T) {
	for _, o := range []CancelOutcome{CancelKilled, CancelNothing, CancelNotOurs, CancelUnconfirmed} {
		if got, err := ParseCancel("welcome to the host\ncancel: " + string(o) + "\n"); err != nil || got != o {
			t.Errorf("ParseCancel = %q, %v; want %q", got, err, o)
		}
	}
	for _, out := range []string{"", "killed\n", "cancel: \n", "cancel: killed it\n"} {
		if got, err := ParseCancel(out); err == nil {
			t.Errorf("ParseCancel(%q) = %q, want an error", out, got)
		}
	}
}

// --- real processes -------------------------------------------------------------

func (h *realHost) cancel(treeDir string) CancelOutcome {
	h.t.Helper()
	return cancelOn(h.t, h.bash, h.work, realRun, treeDir, "")
}

// groupRunning reports whether any process of the group can still run.
func groupRunning(t *testing.T, group int) bool {
	t.Helper()
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil || len(stats) == 0 {
		t.Fatalf("no processes to look at: %v", err)
	}
	for _, p := range stats {
		b, err := os.ReadFile(p)
		if err != nil {
			continue // it ended since the listing
		}
		f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
		if len(f) > 2 && f[2] == strconv.Itoa(group) && f[0] != "Z" && f[0] != "X" {
			return true
		}
	}
	return false
}

// TestRealCancelSparesAStranger: the pid file names a live process that leads a
// group of its own, which is just what a group signal would hit.
func TestRealCancelSparesAStranger(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  CancelOutcome
	}{
		{"earlier dross", nil, CancelUnconfirmed},
		{"previous boot", map[string]string{bootFile: bootOld + "\n", selfFile: "1\n", packagesFile: ""}, CancelNotOurs},
		{"pid reused", map[string]string{selfFile: "1\n", packagesFile: ""}, CancelNotOurs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRealHost(t)
			stranger := exec.Command("setsid", "sleep", "300")
			if err := stranger.Start(); err != nil {
				t.Fatal(err)
			}
			pid := stranger.Process.Pid
			t.Cleanup(func() { killGroup(pid); _ = stranger.Wait() }) // ends by that signal, always an error
			for deadline := time.Now().Add(10 * time.Second); !groupRunning(t, pid); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the stranger never led a group")
				}
			}
			putFile(t, h.path("state"))
			files := map[string]string{"state": "running", "pid": strconv.Itoa(pid) + "\n"}
			for k, v := range tc.files {
				files[k] = v
			}
			for name, body := range files {
				if err := os.WriteFile(h.path(name), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if got := h.cancel(""); got != tc.want {
				t.Errorf("cancel = %q, want %q", got, tc.want)
			}
			if !groupRunning(t, pid) {
				t.Error("the cancel ended a process the run did not start")
			}
			if _, err := os.Lstat(h.path("")); !os.IsNotExist(err) {
				t.Errorf("the run directory survived: %v", err)
			}
		})
	}
}

// TestRealCancelStopsAnEarlierDrossRun: the job and the tool it started both end.
func TestRealCancelStopsAnEarlierDrossRun(t *testing.T) {
	h := newRealHost(t)
	putFile(t, h.path("state"))
	cmd := exec.Command("setsid", append([]string{"nohup"}, earlierJob(realRun, "sleep 300")...)...)
	cmd.Dir = h.work
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }() // ends by a signal, always an error
	t.Cleanup(func() { killGroup(pid); <-ended })
	if err := os.WriteFile(h.path("pid"), []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.until("the job running", func(st RunStatus) bool { return st.State == "running" && st.Liveness == LivenessAlive })

	if got := h.cancel(""); got != CancelKilled {
		t.Errorf("cancel = %q, want killed", got)
	}
	if groupRunning(t, pid) {
		t.Error("a process of the run survived the cancel")
	}
	if _, err := os.Lstat(h.path("")); !os.IsNotExist(err) {
		t.Errorf("the run directory survived: %v", err)
	}
}

// TestRealCancelOutlastsAStubbornChild: it ignores TERM and keeps writing into
// the run directory, making it again if it has to. Removing before waiting
// leaves a directory behind.
func TestRealCancelOutlastsAStubbornChild(t *testing.T) {
	h := newRealHost(t)
	dir := h.path("")
	pid := h.dispatch([]string{h.bash, "-c",
		`trap '' TERM; while :; do mkdir -p "$0"; echo x >> "$0/noise"; sleep 0.01; done`, dir}, time.Time{})
	h.until("the child writing", func(st RunStatus) bool {
		_, err := os.Stat(h.path("noise"))
		return err == nil && st.Liveness == LivenessAlive
	})
	if got := h.cancel(""); got != CancelKilled {
		t.Errorf("cancel = %q, want killed", got)
	}
	if groupRunning(t, pid) {
		t.Error("a process of the run survived the cancel")
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("the run directory is there after the cancel: %v", err)
	}
}

// TestRealCancelBeforeTheToolStarts: in its --at sleep, or queued for the host
// lock. The tool leaves a mark if it ever runs.
func TestRealCancelBeforeTheToolStarts(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued=%v", queued), func(t *testing.T) {
			h := newRealHost(t)
			mark := filepath.Join(t.TempDir(), "ran")
			// DetachScript drops the fraction of a second. On a loaded host
			// everything up to the cancel has to fit before this instant, or
			// the run starts and there is nothing left to prove.
			at := time.Now().Add(12 * time.Second)
			var holder *exec.Cmd
			if queued {
				at = time.Time{}
				// Killed below: its lock is what the job would get next.
				holder = exec.Command(h.bash, "-c", `exec 9< "$0"; flock 9; echo; exec sleep 300`, HostLockPath)
				if err := os.WriteFile(HostLockPath, nil, 0o666); err != nil {
					t.Fatal(err)
				}
				out, err := holder.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := holder.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					// Ended below when the test got that far.
					if err := holder.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
						t.Errorf("the lock holder may still be running: %v", err)
					}
				})
				if _, err := out.Read(make([]byte, 1)); err != nil {
					t.Fatalf("the lock was not taken: %v", err)
				}
			}
			pid := h.dispatch([]string{"touch", mark}, at)
			h.until("a live scheduled run", func(st RunStatus) bool {
				if queued {
					// Not there yet reads as not waiting yet; until tries again.
					if log, err := os.ReadFile(h.path("log")); err != nil || !strings.Contains(string(log), "lock=waiting") {
						return false
					}
				}
				_, err := os.Stat(h.path(selfFile))
				return err == nil && st.Liveness == LivenessAlive && st.State == "scheduled"
			})
			if got := h.cancel(""); got != CancelKilled {
				t.Errorf("cancel = %q, want killed", got)
			}
			if groupRunning(t, pid) {
				t.Error("the job survived the cancel")
			}
			if queued {
				if err := holder.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				_ = holder.Wait() // ended by that signal, always an error
				time.Sleep(500 * time.Millisecond)
			} else {
				time.Sleep(time.Until(at) + 500*time.Millisecond)
			}
			if _, err := os.Stat(mark); !os.IsNotExist(err) {
				t.Errorf("the tool started after the cancel: %v", err)
			}
		})
	}
}
