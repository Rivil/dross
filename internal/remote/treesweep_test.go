package remote

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The sweep runs here against runs the test laid out, a /proc it built, and a
// flock that answers as told. Nothing needs a real process: the sweep never
// signals one, and what it asks about them is liveness_test.go's subject.

type sweepHost struct {
	*fakeHost
	tgt    Target
	root   string
	stderr string // what the last script complained about
}

func newSweepHost(t *testing.T) *sweepHost {
	t.Helper()
	h := newFakeHost(t)
	// One level down, so the runs root is in the temp dir too.
	h.work = filepath.Join(h.work, "dross")
	h.mkdir(h.work)
	s := &sweepHost{fakeHost: h, tgt: Target{Host: host, Workdir: h.work}}
	root, err := RunsRoot(s.tgt)
	if err != nil {
		t.Fatal(err)
	}
	s.root = root
	h.member(7, "S", 7) // a host always has some other process
	s.lock("exit 0", "")
	// The copies of a prepare are runtree_test.go's. This one reports a host lock
	// still open in the process that starts it.
	h.put(filepath.Join(h.path, "rsync"), "#!"+h.bash+"\nif { : <&9; } 2>/dev/null; then echo 'host lock still open'; fi\n")
	return s
}

// lock sets the host lock's record and what flock says of the host lock, on fd
// 9. The runs root's own lock is always there for the taking.
func (s *sweepHost) lock(answer, record string) {
	s.t.Helper()
	s.put(HostLockPath, record)
	s.put(filepath.Join(s.path, "flock"), "#!"+s.bash+"\nfor fd; do :; done\n[ \"$fd\" = 9 ] || exit 0\n"+answer+"\n")
}

// heldBy makes a live process the holder of the host lock.
func (s *sweepHost) heldBy(run string) {
	s.t.Helper()
	s.mkdir(filepath.Join(s.proc, "77"))
	s.lock("exit 75", "project=dross\nphase=p\nrun="+run+"\npid=77\nuser=u\n")
}

func (s *sweepHost) leg(id string) string    { return filepath.Join(s.root, id) }
func (s *sweepHost) runDir(id string) string { return filepath.Join(s.work, RunsDirName, id) }

// add lays out a run directory, and a tree unless tree is false.
func (s *sweepHost) add(id string, tree bool, files map[string]string) {
	s.t.Helper()
	s.mkdir(s.runDir(id))
	for name, body := range files {
		s.put(filepath.Join(s.runDir(id), name), body)
	}
	if tree {
		putFile(s.t, filepath.Join(s.leg(id), "tree", "a.txt"))
	}
}

func (s *sweepHost) attached(id, owner string) {
	s.t.Helper()
	s.add(id, true, map[string]string{ownerFile: "attached " + owner + "\n"})
}

// detached is a run that recorded this pid and reached this state.
func (s *sweepHost) detached(id, state string, pid int) {
	s.t.Helper()
	s.add(id, true, map[string]string{ownerFile: "detached " + id + "\n", "state": state,
		"pid": strconv.Itoa(pid) + "\n", selfFile: strconv.Itoa(pid) + "\n", bootFile: bootNow + "\n"})
}

// alive puts a run's own job in /proc.
func (s *sweepHost) alive(id string, pid int) {
	s.t.Helper()
	s.process(pid, "S (sleeping)", "bash", "-c", "printf x > '"+RunsDirName+"/"+id+"/self'")
}

// finish records an exit code, as a run does last.
func (s *sweepHost) finish(id string) {
	s.t.Helper()
	s.put(filepath.Join(s.runDir(id), "exit"), "0\n")
	s.put(filepath.Join(s.runDir(id), "state"), "finished")
}

// report puts a package report in a run's tree. No code is a report whose tool
// had not finished.
func (s *sweepHost) report(id, name, body, code string) {
	s.t.Helper()
	dir := filepath.Join(s.leg(id), "tree", "reports", "gremlins")
	s.mkdir(dir)
	if body != "" {
		s.put(filepath.Join(dir, name+".json"), body)
	}
	if code != "" {
		s.put(filepath.Join(dir, name+".exit"), code)
	}
}

func (s *sweepHost) play(script string, err error) (string, error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatalf("no script: %v", err)
	}
	if strings.Contains(script, "kill") {
		s.t.Errorf("the script can signal a process:\n%s", script)
	}
	cmd := exec.Command(s.bash, "-s")
	cmd.Dir = s.path // not the workdir: ssh starts in the home directory
	// ssh hands a script no descriptor of its caller's, but a mutation leg runs
	// these tests with the host lock open on 9. So 9 is always handed over here,
	// and closed before the script proper begins.
	nine, err := os.Open(os.DevNull)
	if err != nil {
		s.t.Fatal(err)
	}
	defer nine.Close()
	cmd.ExtraFiles = make([]*os.File, 9-2) // the first is descriptor 3
	cmd.ExtraFiles[9-3] = nine
	cmd.Stdin = strings.NewReader("exec 9<&-\n" + script)
	cmd.Env = s.env()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	s.stderr = stderr.String()
	return string(out), err
}

// sweep runs SweepScript and returns what it finished with and its notes.
func (s *sweepHost) sweep(writtenOff ...string) (finished, notes []string) {
	s.t.Helper()
	out, err := s.play(SweepScript(s.tgt, writtenOff))
	if err != nil {
		s.t.Fatalf("sweep: %v\n%s%s", err, out, s.stderr)
	}
	return ParseSweep(out)
}

// TestSweepSaysWhenItCannotAskForTheLock, once however many trees that keeps.
func TestSweepSaysWhenItCannotAskForTheLock(t *testing.T) {
	for name, answer := range map[string]string{"flock fails": "exit 1", "free": "exit 0"} {
		t.Run(name, func(t *testing.T) {
			s := newSweepHost(t)
			ids := []string{"r-1", "r-2"}
			for _, id := range ids {
				s.attached(id, id)
			}
			s.lock(answer, "")
			_, notes := s.sweep()
			if answer == "exit 0" {
				s.want("trees", s.leg, ids)
				if notes != nil {
					t.Errorf("the sweep said %q of a free lock", notes)
				}
				return
			}
			s.want("trees", s.leg, ids, ids...)
			if len(notes) != 1 || !strings.Contains(notes[0], "host lock") {
				t.Errorf("the sweep said %q, want one line about the host lock", notes)
			}
		})
	}
}

// clean is a sweep that had nothing to complain about.
func (s *sweepHost) clean(writtenOff ...string) []string {
	s.t.Helper()
	finished, notes := s.sweep(writtenOff...)
	if len(notes) > 0 || s.stderr != "" {
		s.t.Errorf("the sweep said %q\n%s", notes, s.stderr)
	}
	return finished
}

// want fails unless exactly these of ids still have the thing at says where.
func (s *sweepHost) want(what string, at func(string) string, ids []string, left ...string) {
	s.t.Helper()
	var got []string
	for _, id := range ids {
		if _, err := os.Lstat(at(id)); err == nil {
			got = append(got, id)
		} else if !errors.Is(err, os.ErrNotExist) {
			s.t.Fatal(err)
		}
	}
	if !slices.Equal(got, left) {
		s.t.Errorf("%s left: %q, want %q", what, got, left)
	}
}

func (s *sweepHost) wantFile(p, body string) {
	s.t.Helper()
	b, err := os.ReadFile(p)
	if body == "" {
		if !errors.Is(err, os.ErrNotExist) {
			s.t.Errorf("%s exists: %v", p, err)
		}
		return
	}
	if err != nil || string(b) != body {
		s.t.Errorf("%s = %q, %v; want %q", p, b, err, body)
	}
}

// --- detached runs --------------------------------------------------------------

// TestSweepRemovesOnlyWhatIsOver: one host, a run of every kind.
func TestSweepRemovesOnlyWhatIsOver(t *testing.T) {
	s := newSweepHost(t)
	s.detached("r-1", "scheduled", 101)
	s.alive("r-1", 101)
	s.detached("r-2", "running", 102)
	s.alive("r-2", 102)
	s.detached("r-3", "running", 103)
	s.finish("r-3") // not collected
	s.detached("r-4", "running", 104)
	s.detached("r-5", "scheduled", 105)
	s.put(filepath.Join(s.runDir("r-5"), bootFile), bootOld+"\n")
	s.detached("r-6", "running", 106)
	s.finish("r-6") // written off
	s.detached("r-7", "running", 107)
	s.process(107, "S", "sleep", "300")
	if err := os.Remove(filepath.Join(s.runDir("r-7"), selfFile)); err != nil {
		t.Fatal(err)
	}
	s.detached("r-10", "running", 110) // dead, and its name begins as r-1's does
	const body = "{\"a\":\t1}\r\n\n"
	s.report("r-4", "internal_cmd", body, "0\n")

	ids := []string{"r-1", "r-10", "r-2", "r-3", "r-4", "r-5", "r-6", "r-7"}
	for range 2 { // the second finds a dead run already swept
		if got := s.clean("r-6"); !slices.Equal(got, []string{"r-6"}) {
			t.Errorf("finished with %q, want r-6", got)
		}
		s.want("trees", s.leg, ids, "r-1", "r-2", "r-3", "r-7")
		s.want("run directories", s.runDir, ids, "r-1", "r-10", "r-2", "r-3", "r-4", "r-5", "r-7")
		s.wantFile(filepath.Join(s.runDir("r-4"), "reports/gremlins/internal_cmd.json"), body)
		s.wantFile(filepath.Join(s.runDir("r-4"), "reports/gremlins/internal_cmd.exit"), "0\n")
		s.wantFile(filepath.Join(s.runDir("r-4"), "state"), "running")
	}
}

// TestSweepSparesARunThatFinishesWhileItLooks: the process is gone by the time
// it is looked for, and the exit code arrived just before that.
func TestSweepSparesARunThatFinishesWhileItLooks(t *testing.T) {
	s := newSweepHost(t)
	s.detached("r-1", "running", 101)
	// The state still says running: the code is written ahead of it.
	s.hook("boot_id", "no-such-file", "echo 0 > "+shellQuote(filepath.Join(s.runDir("r-1"), "exit")))
	s.clean()
	s.fired()
	s.want("trees", s.leg, []string{"r-1"}, "r-1")
}

// TestSweepKeepsOnlyFinishedReports of a dead run.
func TestSweepKeepsOnlyFinishedReports(t *testing.T) {
	s := newSweepHost(t)
	s.detached("r-1", "running", 101)
	s.report("r-1", "done", "done\n", "0\n")
	s.report("r-1", "half", "ha", "")
	s.report("r-1", "blank", "bl", "")
	s.put(filepath.Join(s.leg("r-1"), "tree/reports/gremlins/blank.exit"), "")
	s.report("r-1", "none", "", "3\n")
	s.clean()
	kept, err := os.ReadDir(filepath.Join(s.runDir("r-1"), "reports/gremlins"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range kept {
		names = append(names, e.Name())
	}
	if want := []string{"done.exit", "done.json", "none.exit"}; !slices.Equal(names, want) {
		t.Errorf("kept %q, want %q", names, want)
	}
	s.want("trees", s.leg, []string{"r-1"})
}

// TestSweepKeepsTheTreeWhoseReportsItCannotMove, and says so.
func TestSweepKeepsTheTreeWhoseReportsItCannotMove(t *testing.T) {
	s := newSweepHost(t)
	s.detached("r-1", "running", 101)
	s.report("r-1", "done", "done\n", "0\n")
	s.put(filepath.Join(s.runDir("r-1"), "reports"), "in the way")
	if _, notes := s.sweep(); len(notes) != 1 || !strings.Contains(notes[0], "r-1") {
		t.Errorf("the sweep said %q, want one line about r-1", notes)
	}
	s.wantFile(filepath.Join(s.leg("r-1"), "tree/reports/gremlins/done.json"), "done\n")
}

// TestSweepOfAWrittenOffRun: dross has given up on it, and it still goes only
// when nothing can be running.
func TestSweepOfAWrittenOffRun(t *testing.T) {
	owner := map[string]string{ownerFile: "detached r-1\n"}
	for _, tc := range []struct {
		name   string
		lay    func(s *sweepHost)
		off    bool // goes when written off
		unless bool // goes even when not
	}{
		{"pushed, never started", func(s *sweepHost) { s.add("r-1", true, owner) }, true, false},
		{"its run directory is gone", func(s *sweepHost) { putFile(t, filepath.Join(s.leg("r-1"), "tree/a.txt")) }, true, false},
		{"alive", func(s *sweepHost) { s.detached("r-1", "running", 101); s.alive("r-1", 101) }, false, false},
		{"alive, its exit code just written", func(s *sweepHost) {
			s.detached("r-1", "running", 101)
			s.alive("r-1", 101)
			s.finish("r-1")
		}, false, false},
		{"perhaps still starting", func(s *sweepHost) {
			s.add("r-1", true, map[string]string{ownerFile: "detached r-1\n", "state": "scheduled", "pid": "101\n"})
			s.process(101, "S", "bash", "-s")
		}, false, false},
		{"started, its pid not recorded", func(s *sweepHost) {
			s.add("r-1", true, map[string]string{ownerFile: "detached r-1\n", selfFile: "101\n"})
			s.alive("r-1", 101)
		}, false, false},
		{"started, its pid not recorded, processes hidden", func(s *sweepHost) {
			s.add("r-1", true, map[string]string{ownerFile: "detached r-1\n", selfFile: "101\n"})
			s.remove(filepath.Join(s.proc, "1"))
		}, false, false},
		{"started, its pid not recorded, gone", func(s *sweepHost) {
			s.add("r-1", true, map[string]string{ownerFile: "detached r-1\n", selfFile: "101\n"})
		}, true, false},
		{"dead, its tool still running", func(s *sweepHost) {
			s.detached("r-1", "running", 101)
			s.member(102, "R", 101)
		}, false, false},
		{"a zombie, its tool still running", func(s *sweepHost) {
			s.detached("r-1", "running", 101)
			s.process(101, "Z (zombie)")
			s.member(101, "Z", 101)
			s.member(102, "R", 101)
		}, false, false},
		{"a zombie, nothing else left", func(s *sweepHost) {
			s.detached("r-1", "running", 101)
			s.process(101, "Z (zombie)")
			s.member(101, "Z", 101)
		}, true, true},
		{"dead, no process can be looked at", func(s *sweepHost) {
			s.detached("r-1", "running", 101)
			s.remove(filepath.Join(s.proc, "7"))
		}, false, false},
		{"dead, its pid now leads another group", func(s *sweepHost) {
			s.detached("r-1", "running", 101)
			s.process(101, "S", "sleep", "300")
			s.member(101, "S", 101)
		}, true, true},
		{"rebooted, its number now a group's", func(s *sweepHost) {
			s.detached("r-1", "running", 101)
			s.put(filepath.Join(s.runDir("r-1"), bootFile), bootOld+"\n")
			s.member(102, "R", 101)
		}, true, true},
		{"finished, its pid reused", func(s *sweepHost) {
			s.detached("r-1", "running", 101)
			s.process(101, "S", "sleep", "300")
			s.finish("r-1")
		}, true, false},
		{"earlier dross, finished, pid reused", func(s *sweepHost) {
			s.add("r-1", false, map[string]string{"state": "finished", "exit": "0\n", "pid": "101\n"})
			s.process(101, "S", "sleep", "300")
		}, true, false},
		{"earlier dross, dead", func(s *sweepHost) {
			s.add("r-1", false, map[string]string{"state": "running", "pid": "101\n"})
		}, true, false},
		{"dead, no state", func(s *sweepHost) { s.detached("r-1", "", 101) }, true, false},
		{"dead", func(s *sweepHost) { s.detached("r-1", "running", 101) }, true, true},
		{"nothing there", func(s *sweepHost) {}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSweepHost(t)
			tc.lay(s)
			_, err := os.Lstat(s.leg("r-1"))
			hadTree := err == nil
			s.clean()
			if _, err := os.Lstat(s.leg("r-1")); (err == nil) != (hadTree && !tc.unless) {
				t.Errorf("after a sweep that was not told of it, the tree: %v", err)
			}
			finished := s.clean("r-1")
			if (len(finished) == 1) != tc.off {
				t.Errorf("finished with %q once written off, want r-1: %v", finished, tc.off)
			}
			if tc.off {
				s.want("trees", s.leg, []string{"r-1"})
				s.want("run directories", s.runDir, []string{"r-1"})
			} else {
				s.want("trees", s.leg, []string{"r-1"}, "r-1")
				s.want("run directories", s.runDir, []string{"r-1"}, "r-1")
			}
		})
	}
}

// TestSweepTouchesOnlyRuns: an earlier dross's run directories, and everything
// in the runs root that is not a run.
func TestSweepTouchesOnlyRuns(t *testing.T) {
	s := newSweepHost(t)
	s.add("r-1", false, map[string]string{"state": "running", "pid": "101\n"})                 // dead
	s.add("r-2", false, map[string]string{"state": "finished", "exit": "0\n", "pid": "102\n"}) // over
	outside := filepath.Join(s.path, "outside")
	putFile(t, filepath.Join(outside, "tree/a.txt"))
	if err := os.Symlink(outside, func() string { s.mkdir(s.root); return s.leg("r-3") }()); err != nil {
		t.Fatal(err)
	}
	// Dead runs to go by their files, under names that are no run's.
	odd := []string{"seed", "deps", "*", "r-x", "r-1 x", "r-1'x", "x-r-1"}
	for _, id := range odd {
		s.detached(id, "running", 104)
	}
	s.heldBy("r-9")
	if got := s.clean("r-3"); got != nil {
		t.Errorf("finished with %q through a link", got)
	}
	s.want("odd names", s.leg, odd, odd...)
	s.want("odd run directories", s.runDir, odd, odd...)
	s.want("an earlier dross's", s.runDir, []string{"r-1", "r-2"}, "r-1", "r-2")
	s.want("links", s.leg, []string{"r-3"}, "r-3")
	s.wantFile(filepath.Join(outside, "tree/a.txt"), "x\n")
}

// TestSweepRemovesAReadOnlyDirectory, which is what a module cache is made of.
func TestSweepRemovesAReadOnlyDirectory(t *testing.T) {
	s := newSweepHost(t)
	s.detached("r-1", "running", 101)
	dir := filepath.Join(s.leg("r-1"), "tree/mod")
	putFile(t, filepath.Join(dir, "go.mod"))
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	s.clean()
	s.want("trees", s.leg, []string{"r-1"})
}

// TestSweepSaysWhatItCouldNotRemove, and does not call the run finished with.
func TestSweepSaysWhatItCouldNotRemove(t *testing.T) {
	s := newSweepHost(t)
	s.detached("r-1", "running", 101)
	s.detached("r-2", "running", 102)
	s.put(filepath.Join(s.path, "rm"), "#!"+s.bash+"\nexit 1\n")
	finished, notes := s.sweep("r-2")
	if finished != nil || len(notes) != 2 || !strings.Contains(notes[0], "r-1") || !strings.Contains(notes[1], "r-2") {
		t.Errorf("finished with %q and said %q, want only a line about each", finished, notes)
	}
	s.want("run directories", s.runDir, []string{"r-1", "r-2"}, "r-1", "r-2")
}

// --- attached legs --------------------------------------------------------------

// TestSweepOfAnAttachedLeg: its owner is the run holding the host lock, or it is
// over.
func TestSweepOfAnAttachedLeg(t *testing.T) {
	for _, tc := range []struct {
		name string
		host func(s *sweepHost)
		gone bool
	}{
		{"lock free", func(s *sweepHost) {}, true},
		{"lock free, its record left behind", func(s *sweepHost) { s.heldBy("r-1"); s.lock("exit 0", record("77")) }, true},
		{"another run holds it", func(s *sweepHost) { s.heldBy("r-2") }, true},
		{"a suite run holds it", func(s *sweepHost) { s.heldBy("t-20261216-120000") }, true},
		{"its owner holds it", func(s *sweepHost) { s.heldBy("r-1") }, false},
		{"no record yet", func(s *sweepHost) { s.lock("exit 75", "") }, false},
		{"a stale record", func(s *sweepHost) { s.lock("exit 75", "project=d\nrun=r-2\npid=77\n") }, false},
		{"a record with no run", func(s *sweepHost) { s.heldBy("") }, false},
		{"a record with two runs", func(s *sweepHost) { s.heldBy("r-2\nrun=r-1") }, false},
		{"a record with no pid", func(s *sweepHost) { s.lock("exit 75", "project=d\nrun=r-2\n") }, false},
		{"processes hidden", func(s *sweepHost) { s.heldBy("r-2"); s.remove(filepath.Join(s.proc, "1")) }, false},
		{"the sweep is its owner's", func(s *sweepHost) { s.tgt.Lock.Holder.RunID = "r-1" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSweepHost(t)
			s.attached("r-1-gremlins", "r-1")
			tc.host(s)
			ids := []string{"r-1-gremlins"}
			left := ids
			if tc.gone {
				left = nil
			}
			s.clean()
			s.want("trees", s.leg, ids, left...)
			s.want("run directories", s.runDir, ids, left...)
			// Being written off proves nothing about who has the lock.
			if got := s.clean(ids...); (got != nil) != tc.gone {
				t.Errorf("finished with %q once written off", got)
			}
			s.want("trees", s.leg, ids, left...)
		})
	}
}

// TestSweepFinishesACutOffDrop: an attached leg's run directory, its tree gone.
func TestSweepFinishesACutOffDrop(t *testing.T) {
	s := newSweepHost(t)
	s.add("r-1", false, map[string]string{ownerFile: "attached r-1\n"})
	s.clean()
	s.want("run directories", s.runDir, []string{"r-1"})
}

// TestPrepareSweepsFirst: the tree of a killed leg goes, and the one of the same
// run's other tool stays. The host lock is not still held for the copies.
func TestPrepareSweepsFirst(t *testing.T) {
	s := newSweepHost(t)
	s.attached("r-1", "r-1")
	s.attached("r-2-gremlins", "r-2")
	s.detached("r-3", "running", 103)
	s.finish("r-3")
	s.heldBy("r-2")
	s.tgt.Lock.Holder.RunID = "r-2"
	out, err := s.play(PrepareTreeScript(s.tgt, "r-2-stryker", AttachedLeg, "r-3"))
	if err != nil || s.stderr != "" {
		t.Fatalf("prepare: %v\n%s%s", err, out, s.stderr)
	}
	if want := sweepPrefix + sweepDone + "r-3\n"; out != want {
		t.Errorf("prepare said %q, want %q", out, want)
	}
	ids := []string{"r-1", "r-2-gremlins", "r-2-stryker", "r-3"}
	s.want("trees", s.leg, ids, "r-2-gremlins", "r-2-stryker")
	s.want("run directories", s.runDir, ids, "r-2-gremlins", "r-2-stryker")
}

// TestPrepareDoesNotSweepItsOwnId out of the way: an id that is taken is refused.
func TestPrepareDoesNotSweepItsOwnId(t *testing.T) {
	s := newSweepHost(t)
	s.attached("r-1", "r-1")
	s.tgt.Lock.Holder.RunID = "r-2"
	if out, err := s.play(PrepareTreeScript(s.tgt, "r-1", AttachedLeg, "r-1")); err == nil || !strings.Contains(out, "already exists") {
		t.Errorf("prepare for a taken id = %q, %v; want a refusal", out, err)
	}
	s.wantFile(filepath.Join(s.leg("r-1"), "tree/a.txt"), "x\n")
	s.wantFile(filepath.Join(s.runDir("r-1"), ownerFile), "attached r-1\n")
}

// --- keeping one ended run --------------------------------------------------------

// keep runs KeepScript for r-1 and returns what it said and whether it exited 0.
func (s *sweepHost) keep() (said string, ok bool) {
	s.t.Helper()
	out, err := s.play(KeepScript(s.tgt, "r-1"))
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		s.t.Fatal(err)
	}
	return out, err == nil
}

// failed is a run that got to its end with one package measured and one that
// failed before it wrote a report.
func (s *sweepHost) failed() {
	s.t.Helper()
	s.detached("r-1", "running", 101)
	s.finish("r-1")
	s.put(filepath.Join(s.runDir("r-1"), packagesFile), "0 yes ./a\n2 no ./b\n")
	s.put(filepath.Join(s.runDir("r-1"), "log"), "the log\n")
	s.report("r-1", "a", "report a\n", "0\n")
	s.report("r-1", "b", "", "2\n")
}

// TestKeepAFailedRun, twice: the second finds nothing left to do.
func TestKeepAFailedRun(t *testing.T) {
	s := newSweepHost(t)
	s.failed()
	s.report("r-1", "cut", "{\"half", "") // its tool never got to its end
	s.detached("r-2", "running", 102)     // dead too, and not the one named
	for range 2 {
		if said, ok := s.keep(); !ok || said != "notification stopped\n" || s.stderr != "" {
			t.Fatalf("keep said %q, ok %v\n%s", said, ok, s.stderr)
		}
		s.want("trees", s.leg, []string{"r-1", "r-2"}, "r-2")
		kept := filepath.Join(s.runDir("r-1"), "reports/gremlins")
		s.wantFile(filepath.Join(kept, "a.json"), "report a\n")
		s.wantFile(filepath.Join(kept, "a.exit"), "0\n")
		s.wantFile(filepath.Join(kept, "b.exit"), "2\n")
		s.wantFile(filepath.Join(kept, "b.json"), "")
		s.wantFile(filepath.Join(kept, "cut.json"), "")
		s.wantFile(filepath.Join(s.runDir("r-1"), "log"), "the log\n")
		s.wantFile(filepath.Join(s.runDir("r-1"), packagesFile), "0 yes ./a\n2 no ./b\n")
		s.wantFile(filepath.Join(s.runDir("r-1"), "exit"), "0\n")
	}
}

// TestKeepFinishesWhatWasCutOff: one report was moved, and its code was not.
func TestKeepFinishesWhatWasCutOff(t *testing.T) {
	s := newSweepHost(t)
	s.failed()
	kept := filepath.Join(s.runDir("r-1"), "reports/gremlins")
	s.mkdir(kept)
	if err := os.Rename(filepath.Join(s.leg("r-1"), "tree/reports/gremlins/a.json"), filepath.Join(kept, "a.json")); err != nil {
		t.Fatal(err)
	}
	if said, ok := s.keep(); !ok {
		t.Fatalf("keep failed: %q\n%s", said, s.stderr)
	}
	s.wantFile(filepath.Join(kept, "a.json"), "report a\n")
	s.wantFile(filepath.Join(kept, "a.exit"), "0\n")
	s.want("trees", s.leg, []string{"r-1"})
}

// TestKeepRefuses: it changes nothing, exits non-zero and says why.
func TestKeepRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, says string
		lay        func(s *sweepHost)
	}{
		{"alive, its exit code just written", "still running", func(s *sweepHost) { s.alive("r-1", 101) }},
		{"over, its tool still running", "may still be running", func(s *sweepHost) { s.member(102, "R", 101) }},
		{"over, no process can be looked at", "may still be running", func(s *sweepHost) { s.remove(filepath.Join(s.proc, "7")) }},
		{"perhaps still starting", "could not tell", func(s *sweepHost) {
			s.remove(filepath.Join(s.runDir("r-1"), "exit"))
			s.remove(filepath.Join(s.runDir("r-1"), selfFile))
			s.process(101, "S", "bash", "-s")
		}},
		{"its run directory is gone", "could not tell", func(s *sweepHost) { s.remove(s.runDir("r-1")) }},
		{"another run is copying", "could not lock", func(s *sweepHost) {
			s.put(filepath.Join(s.path, "flock"), "#!"+s.bash+"\nexit 1\n")
		}},
		{"its reports cannot be moved", "could not keep the reports", func(s *sweepHost) {
			s.put(filepath.Join(s.runDir("r-1"), "reports"), "in the way")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSweepHost(t)
			s.failed()
			tc.lay(s)
			said, ok := s.keep()
			if why, stopped := strings.CutPrefix(said, "notification stopped\nkeep: "); ok || !stopped || !strings.Contains(why, tc.says) {
				t.Errorf("keep said %q, ok %v; want the push stopped and a refusal with %q", said, ok, tc.says)
			}
			reports := filepath.Join(s.leg("r-1"), "tree/reports/gremlins")
			s.wantFile(filepath.Join(reports, "a.json"), "report a\n")
			s.wantFile(filepath.Join(reports, "a.exit"), "0\n")
			s.wantFile(filepath.Join(reports, "b.exit"), "2\n")
			if _, err := os.Stat(filepath.Join(s.runDir("r-1"), "reports/gremlins/a.json")); err == nil {
				t.Error("a report was moved")
			}
		})
	}
}

// TestKeepSaysWhenTheTreeStays although its reports were moved.
func TestKeepSaysWhenTheTreeStays(t *testing.T) {
	s := newSweepHost(t)
	s.failed()
	s.put(filepath.Join(s.path, "rm"), "#!"+s.bash+"\nexit 1\n")
	if said, ok := s.keep(); ok || !strings.Contains(said, "could not remove the tree of run r-1") {
		t.Errorf("keep said %q, ok %v", said, ok)
	}
	s.wantFile(filepath.Join(s.runDir("r-1"), "reports/gremlins/a.json"), "report a\n")
}

// TestKeepOfAnyRunThatIsOver, with an exit code or without.
func TestKeepOfAnyRunThatIsOver(t *testing.T) {
	exit := func(s *sweepHost) string { return filepath.Join(s.runDir("r-1"), "exit") }
	for name, lay := range map[string]func(s *sweepHost){
		"dead": func(s *sweepHost) { s.remove(exit(s)) },
		"rebooted, its number now a group's": func(s *sweepHost) {
			s.remove(exit(s))
			s.put(filepath.Join(s.runDir("r-1"), bootFile), bootOld+"\n")
			s.member(102, "R", 101)
		},
		"finished, its pid reused":  func(s *sweepHost) { s.process(101, "S", "sleep", "300") },
		"finished, no pid recorded": func(s *sweepHost) { s.remove(filepath.Join(s.runDir("r-1"), "pid")) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newSweepHost(t)
			s.failed()
			lay(s)
			if said, ok := s.keep(); !ok {
				t.Fatalf("keep refused: %q\n%s", said, s.stderr)
			}
			s.wantFile(filepath.Join(s.runDir("r-1"), "reports/gremlins/a.json"), "report a\n")
			s.want("trees", s.leg, []string{"r-1"})
		})
	}
}

// TestKeepLeavesALinkAlone, and what it points at.
func TestKeepLeavesALinkAlone(t *testing.T) {
	for _, at := range []func(s *sweepHost) string{
		func(s *sweepHost) string { return s.leg("r-1") },
		func(s *sweepHost) string { return s.runDir("r-1") },
	} {
		s := newSweepHost(t)
		s.failed()
		link := at(s)
		if err := os.Rename(link, link+".real"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(link+".real", link); err != nil {
			t.Fatal(err)
		}
		if said, ok := s.keep(); ok || !strings.Contains(said, "is a link") {
			t.Errorf("keep said %q, ok %v; want a refusal", said, ok)
		}
		s.wantFile(filepath.Join(s.leg("r-1"), "tree/reports/gremlins/a.json"), "report a\n")
	}
}

func TestKeepRefusesAnIdThatIsNotARuns(t *testing.T) {
	tgt := Target{Host: host, Workdir: "/srv/dross"}
	for _, id := range []string{"", ".", "..", "../r-1", "r-1/..", "r-1/x", "/r-1", "r-1 x", "r-1'", "r-1\nr-2", "*"} {
		if out, err := KeepScript(tgt, id); !errors.Is(err, ErrUnsafeTarget) || out != "" {
			t.Errorf("KeepScript for %q = %q, %v; want a refusal", id, out, err)
		}
	}
}

// --- the script and its report --------------------------------------------------

func TestSweepRefusesAnIdThatIsNotARuns(t *testing.T) {
	tgt := Target{Host: host, Workdir: "/srv/dross", Lock: LockSpec{Holder: Holder{RunID: "r-1"}}}
	for _, id := range []string{"", "seed", "*", "r-x", "r-1/..", "r-1 r-2", "r-1'", "r-1\nr-2"} {
		if out, err := SweepScript(tgt, []string{"r-5", id}); !errors.Is(err, ErrUnsafeTarget) || out != "" {
			t.Errorf("SweepScript for %q = %q, %v; want a refusal", id, out, err)
		}
		if out, err := PrepareTreeScript(tgt, "r-1", DetachedLeg, id); !errors.Is(err, ErrUnsafeTarget) || out != "" {
			t.Errorf("PrepareTreeScript for %q = %q, %v; want a refusal", id, out, err)
		}
	}
	if out, err := SweepScript(Target{Host: host, Workdir: "/"}, nil); err == nil || out != "" {
		t.Errorf("SweepScript for / = %q, %v", out, err)
	}
}

func TestParseSweepReadsOnlyTheSweepsLines(t *testing.T) {
	finished, notes := ParseSweep("welcome\nprepare: the seed was not copied\nsweep: finished with r-1\n" +
		"sweep: could not do it\nfinished with r-2\nsweep: finished with nothing\nsweep: finished with r-3\n")
	if !slices.Equal(finished, []string{"r-1", "r-3"}) || !slices.Equal(notes, []string{"could not do it", "finished with nothing"}) {
		t.Errorf("ParseSweep = %q, %q", finished, notes)
	}
}
