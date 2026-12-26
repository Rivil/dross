package cmd

import (
	"bufio"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/remotetest"
	"github.com/Rivil/dross/internal/verify"
)

// A detached run measures a tree of its own. The end-to-end tests here dispatch
// real jobs to a fake host, with the real scripts and pushes. A job needs
// setsid, flock and /proc, so those skip on macOS.

// isoHost is a fake host whose mutation tool reports whatever payload.json holds
// in the directory it was started in, so a report says which sources it measured.
type isoHost struct {
	*fakeRuns
	h *remotetest.FakeHost
}

func newIsoHost(t *testing.T) *isoHost {
	t.Helper()
	t.Setenv(mutation.ScratchMinFreeEnv, "0")
	h := remotetest.New(t)
	f := &isoHost{fakeRuns: &fakeRuns{t: t, tgt: h.Target("dross")}, h: h}
	if err := os.MkdirAll(f.tgt.Workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Where it ran, and that it has started, before it waits at its gate: the
	// sources are read only after that.
	h.Tool(t, "gremlins", `#!/bin/sh
here=$(pwd)
id=$(basename "$(dirname "$here")")
while [ $# -gt 0 ]; do
if [ "$1" = --output ]; then out=$2; fi
shift
done
echo "$here" >> '`+f.file("ran-in")+`'
: > '`+f.file("started-")+`'"$id"
n=0
while [ -e '`+f.file("hold-")+`'"$id" ]; do
n=$((n+1)); if [ $n -gt 1200 ]; then exit 9; fi
sleep 0.05
done
cp payload.json "$out"
exit "$(cat exitcode)"
`)
	return f
}

// needJobs skips the test where no detached job can run or be judged.
func (f *isoHost) needJobs() {
	f.t.Helper()
	f.h.NeedFlock(f.t)
	if _, err := exec.LookPath("setsid"); err != nil {
		f.t.Skip("no setsid on this machine")
	}
	if _, err := os.Stat("/proc/1"); err != nil {
		f.t.Skip("no /proc on this machine, so no process can be judged")
	}
}

// file is a path the fake tool and the test talk through.
func (f *isoHost) file(name string) string { return filepath.Join(f.h.Root, name) }

func (f *isoHost) runsRoot() string { return filepath.Dir(f.leg("x")) }

func (f *isoHost) exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// waitFor polls until ok, and gives up after a minute.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting for %s", what)
		}
	}
}

// holdLock takes the lock file p from another process until release is called.
func holdLock(t *testing.T, p string) (release func()) {
	t.Helper()
	flock, err := exec.LookPath(remote.LockTool)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	held, let := filepath.Join(dir, "held"), filepath.Join(dir, "let")
	cmd := exec.Command(flock, p, "sh", "-c", `: > "$1"; while [ ! -e "$2" ]; do sleep 0.02; done`, "sh", held, let)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := false
	release = func() {
		if done {
			return
		}
		done = true
		if err := os.WriteFile(let, nil, 0o644); err != nil {
			t.Error(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Errorf("the lock holder: %v", err)
		}
	}
	t.Cleanup(release)
	waitFor(t, "the lock on "+p, func() bool { _, err := os.Stat(held); return err == nil })
	return release
}

func (f *isoHost) status(rec detachedRun) remote.RunStatus {
	f.t.Helper()
	st, err := detachStatus(f.tgt, rec.RunDir)
	if err != nil {
		f.t.Fatalf("status of %s: %v", rec.RunID, err)
	}
	return st
}

// finished waits for a run to end and returns its last status.
func (f *isoHost) finished(rec detachedRun) (st remote.RunStatus) {
	f.t.Helper()
	waitFor(f.t, "run "+rec.RunID+" to end", func() bool { st = f.status(rec); return st.HasExit })
	return st
}

// isoPayload is a report of kills mutants, the fake tool's answer for one version of
// the sources.
func isoPayload(kills int) string { return timingPayload(1, kills, "KILLED") }

// editSources makes dir's sources the version whose report has kills mutants, from a
// tool that exits with code.
func editSources(t *testing.T, dir string, kills, code int) {
	t.Helper()
	mustWrite(t, filepath.Join(dir, "payload.json"), isoPayload(kills))
	mustWrite(t, filepath.Join(dir, "exitcode"), fmt.Sprintln(code))
}

func rootSteps(t *testing.T, dir string) []mutation.PackageStep {
	t.Helper()
	steps, err := (&mutation.Gremlins{ProjectRoot: dir}).DetachSteps([]string{"a.go"})
	if err != nil || len(steps) != 1 {
		t.Fatalf("DetachSteps = %+v, %v", steps, err)
	}
	return steps
}

// dispatch starts a run for phaseID from the checkout at root, now.
func (f *isoHost) dispatch(root, phaseID string) detachedRun {
	f.t.Helper()
	tgt := f.tgt
	if err := dispatchDetached(root, "x", phaseID, rootSteps(f.t, filepath.Dir(root)), &tgt, time.Time{}); err != nil {
		f.t.Fatalf("dispatch %s: %v", phaseID, err)
	}
	rec, err := findDetachedRun(root, filepath.Dir(root), phaseID)
	if err != nil || rec == nil {
		f.t.Fatalf("%s's dispatch recorded nothing: %v", phaseID, err)
	}
	return *rec
}

// close ends a run nobody collects.
func (f *isoHost) close(root, phaseID string) {
	f.t.Helper()
	if err := cancelDetached(phaseID); err != nil {
		f.t.Errorf("cancel %s: %v", phaseID, err)
	}
	assertRunCleared(f.t, root, phaseID)
}

// attached is a target for a leg that holds the host itself.
func (f *isoHost) attached(phaseID string) *remote.Target {
	tgt := f.tgt
	tgt.Lock = remote.LockSpec{
		Holder: remote.Holder{Project: "x", Phase: phaseID, RunID: newRunID(time.Now())},
		Wait:   remote.Forever,
	}
	return &tgt
}

// report is what run id has at its tree's root package report.
func (f *isoHost) report(id string) string {
	f.t.Helper()
	return mustRead(f.t, mutation.GremlinsReportPath(filepath.Join(f.leg(id), "tree"), "."))
}

// wantNoRuns fails unless the host holds nothing of any run but the directory runs
// are registered in, which stays.
func (f *isoHost) wantNoRuns(root string) {
	f.t.Helper()
	runs := filepath.Join(f.tgt.Workdir, remote.RunsDirName)
	for _, dir := range []string{f.runsRoot(), runs} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			f.t.Fatal(err)
		}
		for _, e := range entries {
			if dir == runs && e.Name() == ".use" && e.IsDir() {
				continue
			}
			if shared := e.Name() == "seed" || e.Name() == "deps"; !shared || dir != f.runsRoot() {
				f.t.Errorf("%s is left in %s", e.Name(), dir)
			}
		}
	}
	wantLeftovers(f.t, root)
}

// wantOnlyTrees fails if the tool was ever started outside a leg's own tree.
func (f *isoHost) wantOnlyTrees() {
	f.t.Helper()
	for _, dir := range strings.Fields(mustRead(f.t, f.file("ran-in"))) {
		if !strings.HasPrefix(dir, f.runsRoot()+"/r-") || filepath.Base(dir) != "tree" {
			f.t.Errorf("the tool was started in %s", dir)
		}
	}
}

// wantOneCopy fails if the shared workdir holds a file of dir's somewhere dir
// does not have it: a repo-wide test run there would walk it.
func (f *isoHost) wantOneCopy(dir string) {
	f.t.Helper()
	files := func(root string, do func(rel, name string)) {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			if !d.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			do(rel, d.Name())
			return nil
		})
		if err != nil {
			f.t.Fatal(err)
		}
	}
	sources, names := map[string]bool{}, map[string]bool{}
	files(dir, func(rel, name string) { sources[rel], names[name] = true, true })
	seen := 0
	files(f.tgt.Workdir, func(rel, name string) {
		if sources[rel] {
			seen++
		} else if names[name] {
			f.t.Errorf("the shared workdir has a second copy of a source file at %s", rel)
		}
	})
	if seen == 0 {
		f.t.Error("the walk found no source file at all")
	}
}

// --- c-1: what else syncs to the host --------------------------------------------

// TestDetachedRunMeasuresWhatItDispatched: run A carries a report of 3. While it
// waits for the host, and again while its tool is held before reading anything,
// something else from the same checkout syncs other sources. A is then let go and
// collected.
//
// Each case also checks where that other sync went. A suite and a red-proof push
// to the shared workdir; a leg or a dispatch that did would be back to measuring
// what the next one leaves there.
func TestDetachedRunMeasuresWhatItDispatched(t *testing.T) {
	const id = "isolated"
	others := []struct {
		name string
		do   func(f *isoHost, root string)
		// shared is the version the shared workdir holds afterwards. It starts
		// at 9; 7 is what HEAD has.
		shared int
	}{
		{"a suite", func(f *isoHost, root string) {
			dir := filepath.Dir(root)
			if err := syncTreeTo(openTestRun(dir), f.tgt, dir); err != nil {
				f.t.Fatalf("syncTreeTo: %v", err)
			}
		}, 5},
		{"a red-proof", func(f *isoHost, root string) {
			dir := filepath.Dir(root)
			mustWrite(f.t, filepath.Join(dir, "a_test.go"), "package x\n")
			tree, err := buildRedProofTree(dir, []string{"a_test.go"})
			if err != nil {
				f.t.Fatal(err)
			}
			defer tree.close()
			if err := tree.runTree().sync(openTestRun(dir), f.tgt); err != nil {
				f.t.Fatalf("red-proof push: %v", err)
			}
		}, 7},
		{"an attached leg", func(f *isoHost, root string) {
			// The host lock is A's, or somebody's, so in life this leg would
			// wait. It is given another one, for a host whose lock is not
			// honoured: the trees alone have to keep the two apart.
			lock := remote.HostLockPath
			remote.HostLockPath = f.file("other.lock")
			defer func() { remote.HostLockPath = lock }()
			g := &mutation.Gremlins{ProjectRoot: filepath.Dir(root), Remote: f.attached("attached")}
			rep, err := g.Run([]string{"a.go"})
			if err != nil || rep.Killed != 5 {
				f.t.Errorf("the attached leg measured %+v (%v), want its own 5", rep, err)
			}
		}, 9},
		{"a second phase's dispatch", func(f *isoHost, root string) { f.dispatch(root, "second") }, 9},
	}
	for _, stage := range []string{"scheduled", "running"} {
		for _, other := range others {
			t.Run(stage+"/"+other.name, func(t *testing.T) {
				f := newIsoHost(t)
				f.needJobs()
				tgt := f.tgt
				dir := detachCmdRepo(t, id, mutationTuning{Target: &tgt})
				root := filepath.Join(dir, RootDirName)
				writeScopeFile(t, dir, ".gitignore", "/reports/\n")
				editSources(t, dir, 7, 0)
				mustGit(t, dir, "add", ".gitignore", "payload.json", "exitcode")
				mustGit(t, dir, "commit", "-qm", "payload")
				editSources(t, dir, 9, 0)
				if err := syncTreeTo(openTestRun(dir), f.tgt, dir); err != nil {
					t.Fatal(err)
				}

				mustWrite(t, remote.HostLockPath, "")
				free := holdLock(t, remote.HostLockPath)
				editSources(t, dir, 3, 3)
				rec := *dispatchAndRecord(t, dir, id)
				gate := f.file("hold-" + rec.RunID)
				mustWrite(t, gate, "")
				if stage == "running" {
					free()
					waitFor(t, "the tool to start in the run's own tree", func() bool { return f.exists(f.file("started-" + rec.RunID)) })
				}
				waitFor(t, "a live "+stage+" run", func() bool {
					st := f.status(rec)
					return st.State == stage && st.Liveness == remote.LivenessAlive
				})
				pid := mustRead(t, filepath.Join(f.runDir(rec.RunID), "pid"))

				editSources(t, dir, 5, 0)
				other.do(f, root)

				if got := mustRead(t, filepath.Join(f.runDir(rec.RunID), "state")); got != stage {
					t.Errorf("the run's state is now %q, want %q", got, stage)
				}
				if got := mustRead(t, filepath.Join(f.runDir(rec.RunID), "pid")); got != pid {
					t.Errorf("the run's pid is now %q, was %q", got, pid)
				}
				if st := f.status(rec); st.HasExit || st.Liveness != remote.LivenessAlive {
					t.Errorf("the run is no longer going: %+v", st)
				}
				if got := mustRead(t, filepath.Join(f.tgt.Workdir, "payload.json")); got != isoPayload(other.shared) {
					t.Errorf("the shared workdir does not hold version %d:\n%s", other.shared, got)
				}
				f.wantThere(filepath.Join(f.runsRoot(), "seed", "payload.json"))
				f.wantOneCopy(dir)

				free()
				if err := os.Remove(gate); err != nil {
					t.Fatal(err)
				}
				st := f.finished(rec)
				if want := []remote.PackageResult{{Code: 3, Reported: true, Name: "."}}; st.ExitCode != 0 || !reflect.DeepEqual(st.Packages, want) {
					t.Errorf("the run ended with exit %d and packages %+v, want 0 and %+v", st.ExitCode, st.Packages, want)
				}
				if got := mustRead(t, filepath.Join(f.runDir(rec.RunID), "exit")); got != "0\n" {
					t.Errorf("the run's exit file holds %q", got)
				}
				collectCapturing(t, id)
				testsPath, _ := verify.FilePaths(root, id)
				got, err := verify.LoadTests(testsPath)
				if err != nil {
					t.Fatal(err)
				}
				if k := got.Languages[0].Mutation.Killed; k != 3 {
					t.Errorf("the verdict has %d kills, want the dispatched 3", k)
				}

				if second, err := findDetachedRun(root, dir, "second"); err != nil {
					t.Fatal(err)
				} else if second != nil {
					f.finished(*second)
					if f.report(second.RunID) != isoPayload(5) {
						t.Errorf("the second dispatch did not measure its own sources")
					}
					f.close(root, "second")
				}
				f.wantOnlyTrees()
				f.wantNoRuns(root)
			})
		}
	}
}

// --- a dispatch in progress -------------------------------------------------------

// pauseDispatch runs do once, when the next dispatch is about to take the named
// step, with that dispatch's run id.
func pauseDispatch(t *testing.T, step string, do func(id string)) {
	t.Helper()
	push, spawn := detachSync, detachSpawn
	t.Cleanup(func() { detachSync, detachSpawn = push, spawn })
	paused := false
	at := func(here string, tg remote.Target) {
		if here == step && !paused {
			paused = true
			do(tg.Lock.Holder.RunID)
		}
	}
	detachSync = func(tg remote.Target, root string) error {
		at("push", tg)
		return push(tg, root)
	}
	detachSpawn = func(tg remote.Target, script string) (string, error) {
		at("spawn", tg)
		return spawn(tg, script)
	}
}

// TestDispatchInProgressIsNotSwept: each of the others sweeps the host for runs
// this checkout has written off. One really is, and goes. The dispatch is noted
// the same way, has no process yet, and stays.
func TestDispatchInProgressIsNotSwept(t *testing.T) {
	const phaseID = "isolated"
	verifyRepo := func(t *testing.T, f *isoHost) string {
		dir := detachCmdRepo(t, phaseID, mutationTuning{})
		editSources(t, dir, 3, 0)
		return filepath.Join(dir, RootDirName)
	}
	others := []struct {
		name string
		repo func(t *testing.T, f *isoHost) string
		do   func(t *testing.T, f *isoHost, root string)
	}{
		{"a second phase's dispatch", verifyRepo, func(t *testing.T, f *isoHost, root string) { f.dispatch(root, "second") }},
		{"an attached verify", verifyRepo, func(t *testing.T, f *isoHost, root string) {
			tgt := f.attached(phaseID)
			etaUseAdapters(t, mutationTuning{Target: tgt}, &mutation.Gremlins{ProjectRoot: filepath.Dir(root), Remote: tgt})
			if _, errOut, err := runVerify(t, phaseID); err != nil {
				t.Errorf("verify: %v\n%s", err, errOut)
			}
		}},
		{"a drain", func(t *testing.T, f *isoHost) string {
			dir := drainFixture(t, []string{"./internal"})
			root := filepath.Join(dir, RootDirName)
			l, err := loadLocal(localPath(root))
			if err != nil {
				t.Fatal(err)
			}
			l.RemoteHost, l.RemoteWorkdir = f.tgt.Host, f.tgt.Workdir
			if err := l.save(localPath(root)); err != nil {
				t.Fatal(err)
			}
			editSources(t, dir, 3, 0)
			return root
		}, func(t *testing.T, f *isoHost, root string) {
			withDrainTTY(t, false)
			out, errOut, err := runDrain(t)
			if !strings.Contains(mustRead(t, f.file("ran-in")), "-gremlins/tree") {
				t.Errorf("the drain never ran its tool: %v\n%s\n%s", err, out, errOut)
			}
		}},
	}
	for _, step := range []string{"push", "spawn"} {
		for _, other := range others {
			t.Run("before the "+step+"/"+other.name, func(t *testing.T) {
				f := newIsoHost(t)
				f.needJobs()
				root := other.repo(t, f)
				var mine string
				pauseDispatch(t, step, func(id string) {
					mine = id
					f.run("gone", "r-9", true, finishedFiles)
					if err := localstore.AddLeftover(root, filepath.Dir(root), localstore.HostLeftover{
						Host: f.tgt.Host, Workdir: f.tgt.Workdir, RunDir: ".dross-runs/r-9", RunID: "r-9"}); err != nil {
						t.Fatal(err)
					}
					other.do(t, f, root)
					f.wantGone(f.leg("r-9"), f.runDir("r-9"))
					f.wantThere(filepath.Join(f.leg(id), "tree"), f.runDir(id))
				})

				rec := f.dispatch(root, "paused")
				if rec.RunID != mine {
					t.Fatalf("paused %q, but %q was recorded", mine, rec.RunID)
				}
				st := f.finished(rec)
				if len(st.Packages) != 1 || !st.Packages[0].Reported || f.report(rec.RunID) != isoPayload(3) {
					t.Errorf("the run's report is not complete: %+v", st)
				}
				f.close(root, "paused")
				if second, err := findDetachedRun(root, filepath.Dir(root), "second"); err != nil {
					t.Fatal(err)
				} else if second != nil {
					f.finished(*second)
					f.close(root, "second")
				}
				f.wantOnlyTrees()
				f.wantNoRuns(root)
			})
		}
	}
}

// killedDispatchEnv tells TestKilledDispatchHelper which step to stop at.
const killedDispatchEnv = "DROSS_TEST_KILLED_DISPATCH"

// TestKilledDispatchHelper is not a test. It is the process that
// TestKilledDispatchIsSweptByTheNext kills: a dispatch that says its run id at
// the step it was told, and goes no further.
func TestKilledDispatchHelper(t *testing.T) {
	step := os.Getenv(killedDispatchEnv)
	if step == "" {
		t.Skip("only runs as another test's process")
	}
	remote.HostLockPath = os.Getenv(killedDispatchEnv + "_LOCK")
	root := os.Getenv(killedDispatchEnv + "_ROOT")
	pauseDispatch(t, step, func(id string) {
		fmt.Println("paused " + id)
		time.Sleep(10 * time.Minute)
	})
	tgt := remote.Target{Host: remotetest.HostName, Workdir: os.Getenv(killedDispatchEnv + "_WORKDIR")}
	t.Fatal(dispatchDetached(root, "x", "killed", rootSteps(t, filepath.Dir(root)), &tgt, time.Time{}))
}

// TestKilledDispatchIsSweptByTheNext: nothing in the killed process gets to clean
// up. Its lock goes with it, and the note it had left says what to remove.
func TestKilledDispatchIsSweptByTheNext(t *testing.T) {
	for _, step := range []string{"push", "spawn"} {
		t.Run("before the "+step, func(t *testing.T) {
			f := newIsoHost(t)
			root := filepath.Join(detachCmdRepo(t, "isolated", mutationTuning{}), RootDirName)
			editSources(t, filepath.Dir(root), 3, 0)
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(self, "-test.run=^TestKilledDispatchHelper$")
			cmd.Env = append(os.Environ(), killedDispatchEnv+"="+step, killedDispatchEnv+"_LOCK="+remote.HostLockPath,
				killedDispatchEnv+"_ROOT="+root, killedDispatchEnv+"_WORKDIR="+f.tgt.Workdir,
				// Its own temp files are left behind too.
				"TMPDIR="+t.TempDir())
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			kill := func() {
				// Both fail once it has been killed, or when it ended by itself,
				// and neither says anything about the dispatch.
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
			t.Cleanup(kill)
			var id string
			for lines := bufio.NewScanner(out); id == "" && lines.Scan(); {
				id, _ = strings.CutPrefix(lines.Text(), "paused ")
				if id == lines.Text() {
					id = ""
				}
			}
			if id == "" {
				t.Fatal("the dispatch never got to its pause")
			}
			f.wantThere(filepath.Join(f.leg(id), "tree"), f.runDir(id))
			kill()
			if got := leftoversIn(t, root); len(got) != 1 || got[0].RunID != id {
				t.Fatalf("the killed dispatch left %+v noted, want run %s", got, id)
			}

			next := f.dispatch(root, "next")
			f.wantGone(f.leg(id), f.runDir(id))
			f.wantThere(filepath.Join(f.leg(next.RunID), "tree"))
			wantLeftovers(t, root)
			assertRunCleared(t, root, "killed")
			f.close(root, "next")
			f.wantNoRuns(root)
		})
	}
}

// TestDispatchLockCoversTheWholeDispatch: from the prepare on, the dispatch is
// noted as a leftover and no sweep may have it. The collector runs at every step,
// because a lock whose release nobody keeps goes with its file.
//
// Then the run is recorded while this test holds the store: the dispatch has to
// wait there, and must still have its lock.
func TestDispatchLockCoversTheWholeDispatch(t *testing.T) {
	root := chdirDross(t)
	repoDir := filepath.Dir(root)
	recording := make(chan error, 1)
	rec := &detachRecorder{}
	rec.onStep = func(step string) {
		if step == "probe" || step == "measure" {
			wantLeftovers(t, root)
			return
		}
		runtime.GC()
		runtime.GC()
		time.Sleep(20 * time.Millisecond) // an unreachable file is closed a moment later
		if left := leftoversIn(t, root); len(left) != 1 {
			t.Errorf("at the %s, %d runs are noted, want the dispatch's", step, len(left))
		}
		if free, err := localstore.SweepableLeftovers(root, repoDir); err != nil || len(free) != 0 {
			t.Errorf("at the %s, a sweep may have %+v (%v)", step, free, err)
		}
		if step != "spawn" {
			return
		}
		stored := make(chan struct{})
		go func() {
			recording <- gatestate.WithLocalStore(repoDir, func() error {
				close(stored)
				for range 20 {
					time.Sleep(15 * time.Millisecond)
					if held, err := gatestate.DispatchHolders(repoDir); err != nil || len(held) != 1 {
						return fmt.Errorf("with the run not recorded yet, the dispatch locks held are %v (%v)", held, err)
					}
				}
				return nil
			})
		}()
		<-stored
	}
	rec.install(t)
	if err := dispatchDetached(root, "dross", "p", detachStepsFixture(), detachTarget(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := <-recording; err != nil {
		t.Error(err)
	}
	if got := strings.Join(rec.order, " "); got != dispatchOrder {
		t.Errorf("steps = %s, want %s", got, dispatchOrder)
	}
	assertRecordKept(t, root, "p")
	wantLeftovers(t, root)
	if held, err := gatestate.DispatchHolders(repoDir); err != nil || len(held) != 0 {
		t.Errorf("after the dispatch, %v are still held (%v)", held, err)
	}
}

// TestDispatchThatCannotLockNotesNothing: a note written ahead of the lock would
// for that moment be anybody's to sweep.
func TestDispatchThatCannotLockNotesNothing(t *testing.T) {
	root := chdirDross(t)
	mustWrite(t, filepath.Join(filepath.Dir(root), filepath.FromSlash(gatestate.Dir), gatestate.DispatchDir), "not a directory")
	rec := &detachRecorder{}
	rec.install(t)
	if err := dispatchDetached(root, "dross", "p", detachStepsFixture(), detachTarget(), time.Time{}); err == nil {
		t.Fatal("a dispatch that could not be locked went ahead")
	}
	if got := strings.Join(rec.order, " "); got != "probe measure" {
		t.Errorf("steps = %s, want nothing on the host", got)
	}
	wantLeftovers(t, root)
}

// --- a dispatch that fails --------------------------------------------------------

// TestFailedDispatchIsCancelled: a connection lost at any step says nothing about
// what the host got done, so the run is cancelled there and not just forgotten.
//
// A host that can be reached confirms here that the run is over, which is what a
// real one answers about a job that had started (TestDroppedSpawnIsStopped). One
// that could not confirm it is TestFailedDispatchIsForgottenOnlyWhenItIsOver's.
func TestFailedDispatchIsCancelled(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fail  func(r *detachRecorder)
		order string
		// mayRun is whether a job may have been started.
		mayRun bool
	}{
		{"prepare", func(r *detachRecorder) { r.prepErr = errUnreachable }, "probe measure prepare cancel", false},
		{"push", func(r *detachRecorder) { r.syncErr = errUnreachable }, "probe measure prepare sync cancel", false},
		{"spawn", func(r *detachRecorder) { r.spawnErr = errUnreachable }, dispatchOrder + " cancel", true},
	} {
		for _, reachable := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s reachable=%v", tc.name, reachable), func(t *testing.T) {
				root := chdirDross(t)
				rec := &detachRecorder{cancelOut: "cancel: " + string(remote.CancelKilled) + "\n"}
				tc.fail(rec)
				if !reachable {
					rec.cancelErr = errUnreachable
				}
				rec.install(t)
				var noted []localstore.HostLeftover
				rec.onStep = func(step string) {
					if step == "cancel" {
						noted = leftoversIn(t, root)
					}
				}
				var err error
				errOut := captureStderr(t, func() {
					err = dispatchDetached(root, "dross", "p", detachStepsFixture(), detachTarget(), time.Time{})
				})
				if !errors.Is(err, remote.ErrTransport) {
					t.Errorf("dispatch = %v, want the lost connection", err)
				}
				if got := strings.Join(rec.order, " "); got != tc.order {
					t.Errorf("steps = %s, want %s", got, tc.order)
				}
				assertRunCleared(t, root, "p")
				if len(noted) != 1 {
					t.Fatalf("at the cancel, %+v is noted, want the one run", noted)
				}
				run := noted[0]
				if run.Host != "helicon" || run.Workdir != detachTarget().Workdir || run.TreeDir == "" || run.RunDir != ".dross-runs/"+run.RunID {
					t.Errorf("the run is noted as %+v", run)
				}
				want, err := remote.CancelScript(*detachTarget(), run.RunDir, run.TreeDir)
				if err != nil {
					t.Fatal(err)
				}
				if len(rec.cancels) != 1 || rec.cancels[0].script != want {
					t.Errorf("%d cancels were sent, or not the run's own", len(rec.cancels))
				}
				if reachable {
					wantLeftovers(t, root)
				} else {
					wantLeftovers(t, root, run)
					if free, err := localstore.SweepableLeftovers(root, filepath.Dir(root)); err != nil || len(free) != 1 {
						t.Errorf("the next sweep may have %+v (%v), want the run", free, err)
					}
				}
				// A host that confirmed the end leaves nothing to warn of.
				if warned := strings.Contains(errOut, "may still be running on helicon"); warned != (tc.mayRun && !reachable) {
					t.Errorf("stderr: %q", errOut)
				}
			})
		}
	}
}

// TestRefusedPrepareCancelsNothing: the script ends with 1 when the run's
// directory is there already. It is then somebody else's run.
func TestRefusedPrepareCancelsNothing(t *testing.T) {
	root := chdirDross(t)
	rec := &detachRecorder{prepErr: remote.Classify("ssh", "helicon", 1), prepOut: "prepare: run r-1 already exists\n"}
	rec.install(t)
	var err error
	errOut := captureStderr(t, func() {
		err = dispatchDetached(root, "dross", "p", detachStepsFixture(), detachTarget(), time.Time{})
	})
	if !errors.Is(err, remote.ErrRemoteCommand) {
		t.Errorf("dispatch = %v, want the host's refusal", err)
	}
	if !strings.Contains(errOut, "already exists") {
		t.Errorf("the host's reason did not reach the terminal: %q", errOut)
	}
	if got := strings.Join(rec.order, " "); got != "probe measure prepare" {
		t.Errorf("steps = %s, want none after the refusal", got)
	}
	assertRunCleared(t, root, "p")
	wantLeftovers(t, root)
}

// TestUnrecordedRunIsCancelled: a dispatch of the same phase got there first. Two
// runs cannot both be the phase's, and one with no record is nobody's to stop.
func TestUnrecordedRunIsCancelled(t *testing.T) {
	root := chdirDross(t)
	rec := &detachRecorder{}
	rec.onStep = func(step string) {
		if step == "spawn" {
			rerecord(t, root, detachedRun{Phase: "p", RunID: "r-1", Host: "helicon", Workdir: "/srv/x", RunDir: ".dross-runs/r-1", State: "running"})
		}
	}
	rec.install(t)
	err := dispatchDetached(root, "dross", "p", detachStepsFixture(), detachTarget(), time.Time{})
	if err == nil || !strings.Contains(err.Error(), "r-1 on helicon") {
		t.Errorf("dispatch = %v, want a refusal naming the run that is recorded", err)
	}
	if got := strings.Join(rec.order, " "); got != dispatchOrder+" cancel" {
		t.Errorf("steps = %s, want a cancel after the rest", got)
	}
	if len(rec.cancels) == 1 && strings.Contains(rec.cancels[0].script, ".dross-runs/r-1'") {
		t.Error("the other dispatch's run was cancelled")
	}
	if got, err := findDetachedRun(root, filepath.Dir(root), "p"); err != nil || got == nil || got.RunID != "r-1" {
		t.Errorf("the record is %+v (%v), want r-1's", got, err)
	}
	wantLeftovers(t, root)
}

// cancelOutcomes collects what the host answers to the cancels sent from now on.
func cancelOutcomes(t *testing.T) *[]remote.CancelOutcome {
	t.Helper()
	var got []remote.CancelOutcome
	send := cleanupScript
	t.Cleanup(func() { cleanupScript = send })
	cleanupScript = func(tg remote.Target, script string) (string, error) {
		out, err := send(tg, script)
		if strings.Contains(script, "printf 'cancel: ") {
			outcome, perr := remote.ParseCancel(out)
			if perr != nil {
				t.Errorf("the cancel's answer: %v", perr)
			}
			got = append(got, outcome)
		}
		return out, err
	}
	return &got
}

// TestSpawnThatNeverArrivedStaysNoted: the connection is gone before the host sees
// the job. The run's directories are there with no process recorded, which looks
// the same as a job that is about to start, so the host cannot confirm anything.
func TestSpawnThatNeverArrivedStaysNoted(t *testing.T) {
	f := newIsoHost(t)
	root := filepath.Join(detachCmdRepo(t, "isolated", mutationTuning{}), RootDirName)
	editSources(t, filepath.Dir(root), 3, 0)
	outcomes := cancelOutcomes(t)
	spawn := detachSpawn
	t.Cleanup(func() { detachSpawn = spawn })
	var id string
	detachSpawn = func(tg remote.Target, _ string) (string, error) {
		id = tg.Lock.Holder.RunID
		return "", errUnreachable
	}
	tgt := f.tgt
	var err error
	errOut := captureStderr(t, func() {
		err = dispatchDetached(root, "x", "p", rootSteps(t, filepath.Dir(root)), &tgt, time.Time{})
	})
	if !errors.Is(err, remote.ErrTransport) {
		t.Errorf("dispatch = %v, want the lost connection", err)
	}
	if want := []remote.CancelOutcome{remote.CancelUnconfirmed}; !slices.Equal(*outcomes, want) {
		t.Errorf("the host answered %q, want %q", *outcomes, want)
	}
	if !strings.Contains(errOut, "run "+id+" may still be running on "+f.tgt.Host) {
		t.Errorf("stderr: %q", errOut)
	}
	if got := leftoversIn(t, root); len(got) != 1 || got[0].RunID != id {
		t.Errorf("noted: %+v, want run %s", got, id)
	}
	assertRunCleared(t, root, "p")

	sweepOwed(root, &tgt)
	f.wantNoRuns(root)
}

// TestDroppedSpawnIsStopped: the job starts, and the connection is gone before the
// host can say so.
func TestDroppedSpawnIsStopped(t *testing.T) {
	f := newIsoHost(t)
	f.needJobs()
	root := filepath.Join(detachCmdRepo(t, "isolated", mutationTuning{}), RootDirName)
	editSources(t, filepath.Dir(root), 3, 0)
	spawn := detachSpawn
	t.Cleanup(func() { detachSpawn = spawn })
	var id, proc string
	detachSpawn = func(tg remote.Target, script string) (string, error) {
		id = tg.Lock.Holder.RunID
		mustWrite(t, f.file("hold-"+id), "")
		if _, err := spawn(tg, script); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the tool to start", func() bool { return f.exists(f.file("started-" + id)) })
		proc = "/proc/" + strings.TrimSpace(mustRead(t, filepath.Join(f.runDir(id), "pid")))
		f.wantThere(proc)
		return "", errUnreachable
	}
	outcomes := cancelOutcomes(t)
	tgt := f.tgt
	var err error
	errOut := captureStderr(t, func() {
		err = dispatchDetached(root, "x", "p", rootSteps(t, filepath.Dir(root)), &tgt, time.Time{})
	})
	if !errors.Is(err, remote.ErrTransport) {
		t.Errorf("dispatch = %v, want the lost connection", err)
	}
	if want := []remote.CancelOutcome{remote.CancelKilled}; !slices.Equal(*outcomes, want) {
		t.Errorf("the host answered %q, want %q", *outcomes, want)
	}
	if strings.Contains(errOut, "may still be") {
		t.Errorf("a run the host saw end is warned about: %q", errOut)
	}
	f.wantGone(f.leg(id), f.runDir(id))
	// What is left of it is a zombie at most, until its parent looks.
	if stat, err := os.ReadFile(proc + "/status"); err == nil && !strings.Contains(string(stat), "State:\tZ") {
		t.Errorf("the job is still running:\n%s", stat)
	}
	assertRunCleared(t, root, "p")
	f.wantNoRuns(root)
}

// --- what a dispatch hands the host ---------------------------------------------

// TestDispatchSweepsOnlyItsOwnWorkdir: the prepare goes by run id alone, so it is
// given the ids of this host's workdir and no others.
func TestDispatchSweepsOnlyItsOwnWorkdir(t *testing.T) {
	root := chdirDross(t)
	here := localstore.HostLeftover{Host: "helicon", Workdir: detachTarget().Workdir, RunDir: ".dross-runs/r-5", RunID: "r-5"}
	elsewhere, otherHost := here, here
	elsewhere.Workdir, elsewhere.RunID = "/srv/y", "r-6"
	otherHost.Host, otherHost.RunID = "anachryon", "r-7"
	if err := noteLeftovers(root, []localstore.HostLeftover{elsewhere, here, otherHost}); err != nil {
		t.Fatal(err)
	}
	rec := &detachRecorder{prepOut: "sweep: finished with r-5\n"}
	rec.install(t)
	if err := dispatchDetached(root, "dross", "p", detachStepsFixture(), detachTarget(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	want, err := remote.PrepareTreeScript(rec.targets[0], rec.targets[0].Lock.Holder.RunID, remote.DetachedLeg, "r-5")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.prepared) != 1 || rec.prepared[0] != want {
		t.Errorf("the prepare is not one that sweeps r-5 alone:\n%s", strings.Join(rec.prepared, "\n"))
	}
	wantLeftovers(t, root, elsewhere, otherHost)
}

// TestFailedSeedDoesNotFailTheDispatch: the run's own sources have arrived.
func TestFailedSeedDoesNotFailTheDispatch(t *testing.T) {
	root := chdirDross(t)
	rec := &detachRecorder{seedErr: errUnreachable}
	rec.install(t)
	errOut := captureStderr(t, func() {
		if err := dispatchDetached(root, "dross", "p", detachStepsFixture(), detachTarget(), time.Time{}); err != nil {
			t.Errorf("dispatch: %v", err)
		}
	})
	if !strings.Contains(errOut, "could not keep this run's sources on helicon") {
		t.Errorf("stderr: %q", errOut)
	}
	assertRecordKept(t, root, "p")
}

// TestDispatchSendsOnlyWhatChanged: a run's tree starts from what the last one was
// sent, so a dispatch sends the files that differ from it and no others.
func TestDispatchSendsOnlyWhatChanged(t *testing.T) {
	f := newIsoHost(t)
	dir := detachCmdRepo(t, "p1", mutationTuning{})
	root := filepath.Join(dir, RootDirName)
	mustWrite(t, filepath.Join(dir, "a.go"), "package a\n")
	mustWrite(t, filepath.Join(dir, "b.go"), "package a // b\n")
	spawn, push := detachSpawn, runDetachArgv
	t.Cleanup(func() { detachSpawn, runDetachArgv = spawn, push })
	detachSpawn = func(remote.Target, string) (string, error) { return "", nil }
	var sent []string
	runDetachArgv = func(argv []string) error {
		out, err := exec.Command(argv[0], append([]string{"--itemize-changes"}, argv[1:]...)...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %w\n%s", argv, err, out)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if what, name, ok := strings.Cut(line, " "); ok && (strings.HasPrefix(what, "<f") || strings.HasPrefix(what, ">f")) {
				sent = append(sent, strings.TrimSpace(name))
			}
		}
		return nil
	}
	dispatch := func(phaseID string) []string {
		t.Helper()
		sent = nil
		f.dispatch(root, phaseID)
		return sent
	}
	if got := dispatch("p1"); !slices.Contains(got, "a.go") || !slices.Contains(got, "b.go") {
		t.Fatalf("the first dispatch lists %v as sent, so the next ones listing less proves nothing", got)
	}
	if got := dispatch("p2"); len(got) != 0 {
		t.Errorf("a dispatch with nothing changed sent %v", got)
	}
	mustWrite(t, filepath.Join(dir, "a.go"), "package a // edited\n")
	// The dispatch notes the tree it measures as git objects, so an edit makes new
	// ones, and those are sent too.
	got := slices.DeleteFunc(dispatch("p3"), func(name string) bool { return strings.HasPrefix(name, ".git/objects/") })
	if !slices.Equal(got, []string{"a.go"}) {
		t.Errorf("a dispatch after an edit to a.go sent %v", got)
	}
}

// TestWorktreeDispatchIsAtItsOwnCommit: git works in the run's tree, at the
// worktree's HEAD. The staged .git cannot be removed afterwards, which is said,
// because it can hold credentials, and fails nothing.
func TestWorktreeDispatchIsAtItsOwnCommit(t *testing.T) {
	f := newIsoHost(t)
	dir := linkedWorktreeFixture(t)
	root := filepath.Join(dir, RootDirName)
	mustGit(t, dir, "commit", "-q", "--allow-empty", "-m", "ahead")
	head := mustGit(t, dir, "rev-parse", "HEAD")
	spawn, push := detachSpawn, runDetachArgv
	t.Cleanup(func() { detachSpawn, runDetachArgv = spawn, push })
	detachSpawn = func(remote.Target, string) (string, error) { return "", nil }
	tmp := filepath.Join(t.TempDir(), "tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(tmp, 0o700); err != nil {
			t.Error(err)
		}
	})
	var first []string
	runDetachArgv = func(argv []string) error {
		if first == nil {
			first = argv
		}
		if err := os.Chmod(tmp, 0o500); err != nil {
			t.Error(err)
		}
		return push(argv)
	}
	t.Setenv("TMPDIR", tmp)

	tgt := f.tgt
	var err error
	errOut := captureStderr(t, func() {
		err = dispatchDetached(root, "x", "p", detachStepsFixture(), &tgt, time.Time{})
	})
	if err != nil {
		t.Fatalf("a dispatch whose push went through failed: %v\n%s", err, errOut)
	}
	rec, err := findDetachedRun(root, dir, "p")
	if err != nil || rec == nil {
		t.Fatalf("no record: %v", err)
	}
	if got := mustGit(t, rec.TreeDir, "rev-parse", "HEAD"); got != head {
		t.Errorf("HEAD in the run's tree is %s, want the worktree's %s", got, head)
	}
	if !slices.Contains(first, "--checksum") {
		t.Errorf("the push into a seeded tree does not compare by content: %v", first)
	}
	if os.Geteuid() != 0 && !strings.Contains(errOut, "could not remove the staged .git at "+tmp) {
		t.Errorf("stderr does not name the staging directory left behind:\n%s", errOut)
	}
}

// --- the sequence, under a real bash -----------------------------------------------

// seqRun is what a sequence left behind.
type seqRun struct {
	packages string // its packages file
	log      string // stdout and stderr, as the job has them
	shared   string // the workdir it was started in
	err      error
}

// sections is the log as the reader of run r-1 has it.
func (r seqRun) sections() []mutation.LogSection {
	return mutation.ParseGremlinsLog([]byte(r.log), "r-1").Sections
}

// runSequence runs the sequence of run r-1 as the job does, from the shared
// workdir. The tool finds the log it writes to in $SEQ_LOG.
func runSequence(t *testing.T, tree string, steps []mutation.PackageStep) seqRun {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not on PATH")
	}
	r := seqRun{shared: t.TempDir()}
	packages, logPath := filepath.Join(r.shared, "the packages"), filepath.Join(t.TempDir(), "log")
	mustWrite(t, packages, "")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	cmd := exec.Command(bash, "-c", detachSequence("r-1", tree, packages, steps))
	cmd.Dir = r.shared
	cmd.Env = append(os.Environ(), "SEQ_LOG="+logPath)
	cmd.Stdout, cmd.Stderr = log, log
	r.err = cmd.Run()
	r.packages, r.log = mustRead(t, packages), mustRead(t, logPath)
	t.Logf("%s", r.log)
	return r
}

// seqStep is one package whose tool finds one mutant in <stem>.go, and exits with
// code, having reported or not.
func seqStep(pkg, stem string, report bool, code int, ran string) mutation.PackageStep {
	s := mutation.PackageStep{Package: pkg,
		ReportRel: "reports/gremlins/" + stem + ".json", ExitRel: "reports/gremlins/" + stem + ".exit"}
	body := `echo "$1" >> "$2"; echo "      KILLED ARITHMETIC_BASE at ` + stem + `.go:3:4"; `
	if report {
		body += `echo '{}' > "$3"; `
	}
	s.Argv = []string{"sh", "-c", body + fmt.Sprintf("exit %d", code), "sh", pkg, ran, s.ReportRel}
	return s
}

// wantSection fails unless s is pkg's own, closed with code and reported, and holds
// the one result its tool printed.
func wantSection(t *testing.T, s mutation.LogSection, pkg, stem string, code int, reported bool) {
	t.Helper()
	if s.Package != pkg || !s.Closed || s.ExitCode != code || s.Reported != reported {
		t.Errorf("section = %+v, want %s closed with exit %d, reported %v", s, pkg, code, reported)
	}
	if len(s.Entries) != 1 || s.Entries[0].Result == nil || s.Entries[0].Result.File != stem+".go" {
		t.Errorf("%s's section holds %+v, want the result in %s.go", pkg, s.Entries, stem)
	}
}

// TestSequenceRecordsEveryPackage: the second of three fails and reports nothing,
// where an earlier run had left a report.
func TestSequenceRecordsEveryPackage(t *testing.T) {
	tree, ran := t.TempDir(), filepath.Join(t.TempDir(), "ran")
	steps := []mutation.PackageStep{
		seqStep("./a", "a", true, 0, ran), seqStep("./b it's", "b", false, 2, ran), seqStep("./c", "c", true, 10, ran),
	}
	mustWrite(t, filepath.Join(tree, steps[1].ReportRel), "stale")
	mustWrite(t, filepath.Join(tree, steps[2].ExitRel), "stale")
	r := runSequence(t, tree, steps)
	if r.err != nil {
		t.Errorf("the sequence ended with %v", r.err)
	}
	if want := "0 yes ./a\n2 no ./b it's\n10 yes ./c\n"; r.packages != want {
		t.Errorf("packages = %q, want %q", r.packages, want)
	}
	if got := mustRead(t, ran); got != "./a\n./b it's\n./c\n" {
		t.Errorf("the packages that ran are %q", got)
	}
	for i, want := range []string{"0\n", "2\n", "10\n"} {
		if got := mustRead(t, filepath.Join(tree, steps[i].ExitRel)); got != want {
			t.Errorf("%s's exit file holds %q, want %q", steps[i].Package, got, want)
		}
	}
	got := r.sections()
	if len(got) != 3 {
		t.Fatalf("the log has %d sections, want one per package: %+v", len(got), got)
	}
	wantSection(t, got[0], "./a", "a", 0, true)
	wantSection(t, got[1], "./b it's", "b", 2, false)
	wantSection(t, got[2], "./c", "c", 10, true)
}

// TestSequenceGoesOnAfterAFailingFirstPackage, whose section has its own code and
// not the next one's.
func TestSequenceGoesOnAfterAFailingFirstPackage(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	r := runSequence(t, t.TempDir(), []mutation.PackageStep{
		seqStep("./a", "a", false, 3, ran), seqStep("./b", "b", true, 0, ran)})
	if want := "3 no ./a\n0 yes ./b\n"; r.packages != want {
		t.Errorf("packages = %q, want %q", r.packages, want)
	}
	got := r.sections()
	if len(got) != 2 {
		t.Fatalf("the log has %d sections, want 2: %+v", len(got), got)
	}
	wantSection(t, got[0], "./a", "a", 3, false)
	wantSection(t, got[1], "./b", "b", 0, true)
}

// TestSequenceBeatsWhileAPackageRuns: the tool of both packages ends only once a
// beat has come since the sequence began. The beats end with the sequence.
func TestSequenceBeatsWhileAPackageRuns(t *testing.T) {
	step := func(pkg string) mutation.PackageStep {
		return mutation.PackageStep{Package: pkg, ReportRel: "reports/gremlins/x.json", Argv: []string{"sh", "-c",
			`i=0; until grep -q '^dross-log/1 r-1 beat ' "$SEQ_LOG"; do i=$((i+1)); [ $i -lt 200 ] || exit 3; sleep 0.05; done`}}
	}
	steps := []mutation.PackageStep{step("./a"), step("./b")}
	if r := runSequence(t, t.TempDir(), steps); r.packages != "0 no ./a\n0 no ./b\n" {
		t.Errorf("packages = %q, want both to have seen a beat", r.packages)
	}

	marks, seq := mutation.LogMarks{RunID: "r-1"}, detachSequence("r-1", "/tree", "/packages", steps)
	if n := strings.Count(seq, marks.Begin()); n != 1 || strings.Index(seq, marks.Begin()) > strings.Index(seq, marks.Start("./a")) {
		t.Errorf("the beats are started %d times, want once, ahead of the packages:\n%s", n, seq)
	}
	if !strings.HasSuffix(seq, "; "+marks.Finish()) {
		t.Errorf("the sequence does not end by stopping the beats:\n%s", seq)
	}
}

// TestSequenceFailsWhenAPackageIsNotRecorded: the run's exit code is the last
// packages line's, and 0 would say that nothing is missing from the file.
func TestSequenceFailsWhenAPackageIsNotRecorded(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not on PATH")
	}
	packages := filepath.Join(t.TempDir(), "gone", "packages")
	step := seqStep("./a", "a", true, 0, filepath.Join(t.TempDir(), "ran"))
	out, err := exec.Command(bash, "-c", detachSequence("r-1", t.TempDir(), packages, []mutation.PackageStep{step})).CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Errorf("the sequence ended with %v, want a non-zero exit\n%s", err, out)
	}
}

// TestSequenceWithoutItsTreeRunsNothing: the job starts in the shared workdir, and
// must not go on there.
func TestSequenceWithoutItsTreeRunsNothing(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	r := runSequence(t, filepath.Join(t.TempDir(), "gone"),
		[]mutation.PackageStep{seqStep("./a", "a", true, 0, ran), seqStep("./b", "b", true, 0, ran)})
	var ee *exec.ExitError
	if !errors.As(r.err, &ee) || ee.ExitCode() != 1 {
		t.Errorf("the sequence ended with %v, want exit 1", r.err)
	}
	// A beat may not have come yet even where the loop was started, so what
	// comes ahead of the loop is checked as well.
	if strings.Contains(r.log, "dross-log/1") {
		t.Errorf("the log is marked, with nothing to mark:\n%s", r.log)
	}
	if seq := detachSequence("r-1", "/tree", "/packages", nil); !strings.HasPrefix(seq, "cd '/tree' || exit 1; ") {
		t.Errorf("something comes before the cd:\n%s", seq)
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Errorf("a tool was started: %v", err)
	}
	if r.packages != "" {
		t.Errorf("packages = %q, want nothing", r.packages)
	}
	if _, err := os.Stat(filepath.Join(r.shared, "reports")); !os.IsNotExist(err) {
		t.Errorf("the sequence wrote in the shared workdir: %v", err)
	}
}

// TestAnyPackageNameIsReadBack through the real status script. One line the parser
// refuses would cost the whole run its status.
func TestAnyPackageNameIsReadBack(t *testing.T) {
	// Cut to length, this one would lose half of a character.
	long := "./" + strings.Repeat("é", 150) + "/lasts"
	fits := "./" + strings.Repeat("x", 198)
	for _, tc := range []struct {
		name, pkg string
		ok        func(got string) bool
	}{
		{"too long", long, func(got string) bool {
			return strings.HasPrefix(got, "...é") && strings.HasSuffix(got, "é/lasts") && strings.HasSuffix(long, got[3:])
		}},
		{"as long as can be", fits, func(got string) bool { return got == fits }},
		{"unprintable", "./a\tb", func(got string) bool { return got == "./a?b" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeRuns(t)
			rec := f.run("p", "r-1", false, finishedFiles)
			r := runSequence(t, t.TempDir(),
				[]mutation.PackageStep{seqStep(tc.pkg, "x", false, 2, filepath.Join(t.TempDir(), "ran"))})
			if r.err != nil {
				t.Fatal(r.err)
			}
			// The log has the name whole, since a step is found in it by name.
			if got := r.sections(); len(got) != 1 {
				t.Errorf("the log has %d sections, want 1: %+v", len(got), got)
			} else {
				wantSection(t, got[0], tc.pkg, "x", 2, false)
			}
			mustWrite(t, filepath.Join(f.runDir("r-1"), "packages"), r.packages)
			st, err := detachStatus(f.tgt, rec.RunDir)
			if err != nil {
				t.Fatalf("the status can't be read: %v", err)
			}
			if len(st.Packages) != 1 || st.Packages[0].Code != 2 || !tc.ok(st.Packages[0].Name) {
				t.Errorf("packages = %+v, want the one that failed with 2", st.Packages)
			}
			if v := judgeRun(rec, st); v.outcome != outcomeFailedPackage {
				t.Errorf("the run is judged %+v, want a failed package", v)
			}
		})
	}
}

// --- the runs root's lock --------------------------------------------------------

// TestSweepWaitsForTheRunsRoot: another leg is at work under the runs root. A sweep,
// on its own or ahead of a prepare, removes nothing until that one is done.
func TestSweepWaitsForTheRunsRoot(t *testing.T) {
	for name, build := range map[string]func(remote.Target) (string, error){
		"a sweep": func(tgt remote.Target) (string, error) { return remote.SweepScript(tgt, []string{"r-9"}) },
		"a prepare": func(tgt remote.Target) (string, error) {
			return remote.PrepareTreeScript(tgt, "r-10", remote.DetachedLeg, "r-9")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newIsoHost(t)
			f.h.NeedFlock(t)
			f.run("gone", "r-9", true, finishedFiles)
			tgt := f.tgt
			tgt.Lock.Holder.RunID = "r-10"
			script, err := build(tgt)
			if err != nil {
				t.Fatal(err)
			}
			flock, err := exec.LookPath(remote.LockTool)
			if err != nil {
				t.Fatal(err)
			}
			release := holdLock(t, f.runsRoot())
			// Says when a script gets to this lock, which it takes on fd 8.
			f.h.Tool(t, remote.LockTool, `#!/bin/sh
for fd; do :; done
if [ "$fd" = 8 ]; then : > '`+f.file("waiting")+`'; fi
exec '`+flock+`' "$@"
`)
			type result struct {
				out string
				err error
			}
			done := make(chan result, 1)
			go func() {
				out, err := remote.ExecScript(f.tgt, script)
				done <- result{out, err}
			}()
			early := false
			waitFor(t, "the script to ask for the lock", func() bool {
				early = len(done) == 1
				return early || f.exists(f.file("waiting"))
			})
			time.Sleep(200 * time.Millisecond)
			if early || len(done) == 1 {
				t.Error("the script did not wait for the lock")
			}
			f.wantThere(filepath.Join(f.leg("r-9"), "tree"), f.runDir("r-9"))
			release()
			r := <-done
			if finished, _ := remote.ParseSweep(r.out); r.err != nil || !slices.Equal(finished, []string{"r-9"}) {
				t.Errorf("once let go, the script finished with %v (%v)\n%s", finished, r.err, r.out)
			}
			f.wantGone(f.leg("r-9"), f.runDir("r-9"))
		})
	}
}

// --- the source ------------------------------------------------------------------

// TestOnlyRemoteBuildsATreePush: SyncArgs' argv alone leaves a linked worktree's
// .git dangling on the host. SyncSteps is what knows the rest, so nothing outside
// its package names the other.
func TestOnlyRemoteBuildsATreePush(t *testing.T) {
	root := repoRootFromTest(t)
	seen, steps := 0, 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); p != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules") ||
				p == filepath.Join(root, "internal", "remote") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		seen++
		// By the import's own name, so renaming it hides nothing.
		name := ""
		for _, im := range file.Imports {
			if im.Path.Value == `"github.com/Rivil/dross/internal/remote"` {
				name = "remote"
				if im.Name != nil {
					name = im.Name.Name
				}
			}
		}
		if name == "" {
			return nil
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == name {
				switch sel.Sel.Name {
				case "SyncArgs":
					t.Errorf("%s uses remote.SyncArgs; a push goes through remote.SyncSteps", p)
				case "SyncSteps":
					steps++
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 50 || steps == 0 {
		t.Errorf("the walk read %d files and found %d uses of SyncSteps, so it proves nothing", seen, steps)
	}
}
