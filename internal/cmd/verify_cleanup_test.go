package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/remotetest"
	"github.com/Rivil/dross/internal/verify"
)

// hostCall is one cleanup script and the host it was sent to.
type hostCall struct {
	target remote.Target
	script string
}

// stubCleanup answers every cleanup script with answer, or with silence when it
// is nil, and records them.
func stubCleanup(t *testing.T, answer func(hostCall) (string, error)) *[]hostCall {
	t.Helper()
	var calls []hostCall
	orig := cleanupScript
	t.Cleanup(func() { cleanupScript = orig })
	cleanupScript = func(tg remote.Target, script string) (string, error) {
		c := hostCall{tg, script}
		calls = append(calls, c)
		if answer == nil {
			return "", nil
		}
		return answer(c)
	}
	return &calls
}

// errUnreachable is what a host that does not answer comes back as.
var errUnreachable = remote.Classify("ssh", "helicon", 255)

func leftoversIn(t *testing.T, root string) []localstore.HostLeftover {
	t.Helper()
	got, err := localstore.ReadLeftovers(root, filepath.Dir(root))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func wantLeftovers(t *testing.T, root string, want ...localstore.HostLeftover) {
	t.Helper()
	if got := leftoversIn(t, root); len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
		t.Errorf("leftovers = %+v, want %+v", got, want)
	}
}

func assertRunCleared(t *testing.T, root, phaseID string) {
	t.Helper()
	if got, err := findDetachedRun(root, filepath.Dir(root), phaseID); err != nil || got != nil {
		t.Errorf("the record is still there: %+v, %v", got, err)
	}
}

// rerecord makes rec its phase's run in place of the one a fixture recorded.
func rerecord(t *testing.T, root string, rec detachedRun) {
	t.Helper()
	if _, err := localstore.ClearDetachedRun(root, filepath.Dir(root), rec.Phase); err != nil {
		t.Fatal(err)
	}
	if err := recordDetachedRun(root, filepath.Dir(root), rec); err != nil {
		t.Fatal(err)
	}
}

func dropScriptOf(t *testing.T, host, workdir, id string) string {
	t.Helper()
	s, err := remote.DropScript(remote.Target{Host: host, Workdir: workdir}, id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// --- against a fake host, with the real scripts and fetches ----------------------

// fakeRuns is a fake host with a granted workdir that has sources of its own.
type fakeRuns struct {
	t   *testing.T
	tgt remote.Target
}

func newFakeRuns(t *testing.T) *fakeRuns {
	t.Helper()
	f := &fakeRuns{t: t, tgt: remotetest.New(t).Target("dross")}
	mustWrite(t, filepath.Join(f.tgt.Workdir, "a.go"), "package shared\n")
	return f
}

// runDir and leg are where a run's directories are, spelled out rather than
// asked of the code under test.
func (f *fakeRuns) runDir(id string) string {
	return filepath.Join(f.tgt.Workdir, ".dross-runs", id)
}

func (f *fakeRuns) leg(id string) string {
	return filepath.Join(filepath.Dir(f.tgt.Workdir), ".dross-cache", "dross.runs", id)
}

// run puts a run on the host with the given state files, and a tree when asked,
// and returns the record a dispatch would have kept.
func (f *fakeRuns) run(phaseID, id string, tree bool, files map[string]string) detachedRun {
	f.t.Helper()
	for name, body := range files {
		mustWrite(f.t, filepath.Join(f.runDir(id), name), body)
	}
	rec := detachedRun{
		Phase: phaseID, RunID: id, Host: f.tgt.Host, Workdir: f.tgt.Workdir,
		RunDir: ".dross-runs/" + id, DispatchedAt: time.Now().UTC(), State: "running",
	}
	if tree {
		rec.TreeDir = filepath.Join(f.leg(id), "tree")
		mustWrite(f.t, filepath.Join(rec.TreeDir, "a.go"), "package own\n")
	}
	return rec
}

func (f *fakeRuns) wantGone(paths ...string) {
	f.t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			f.t.Errorf("%s is still on the host: %v", p, err)
		}
	}
}

func (f *fakeRuns) wantThere(paths ...string) {
	f.t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); err != nil {
			f.t.Errorf("%s is gone from the host: %v", p, err)
		}
	}
}

var finishedFiles = map[string]string{"state": "finished", "exit": "0\n", "log": "x\n"}

// collectRepoOnHost is collectRepo with the host seams it stubs put back.
func collectRepoOnHost(t *testing.T, phaseID string) string {
	t.Helper()
	status, fetch, log, cleanup := detachStatus, detachFetchReports, detachFetchLog, cleanupScript
	dir := collectRepo(t, phaseID)
	// collectRepo's own cleanups restore these same values.
	detachStatus, detachFetchReports, detachFetchLog, cleanupScript = status, fetch, log, cleanup
	return filepath.Join(dir, RootDirName)
}

// TestCollectScoresTheRunsOwnTree: the tree's report has 3 kills and the shared
// workdir's has 5, so the score says which one was fetched. What the collect then
// removes is the run's and nothing else.
func TestCollectScoresTheRunsOwnTree(t *testing.T) {
	const id = "collect"
	for _, tc := range []struct {
		name string
		tree bool
		want int
	}{{"own tree", true, 3}, {"earlier dross, shared workdir", false, 5}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeRuns(t)
			root := collectRepoOnHost(t, id)
			rec := f.run(id, "r-1", tc.tree, finishedFiles)
			rerecord(t, root, rec)
			shared := mutation.GremlinsReportPath(f.tgt.Workdir, ".")
			mustWrite(t, shared, timingPayload(1, 5, "KILLED"))
			if tc.tree {
				mustWrite(t, mutation.GremlinsReportPath(rec.TreeDir, "."), timingPayload(1, 3, "KILLED"))
			}
			mustWrite(t, filepath.Join(f.runDir("r-10"), "state"), "running")
			mustWrite(t, filepath.Join(f.leg("r-10"), "tree", "a.go"), "package other\n")

			collectCapturing(t, id)

			testsPath, _ := verify.FilePaths(root, id)
			got, err := verify.LoadTests(testsPath)
			if err != nil {
				t.Fatal(err)
			}
			if k := got.Languages[0].Mutation.Killed; k != tc.want {
				t.Errorf("the verdict has %d kills, want the %d of the run's own report", k, tc.want)
			}
			f.wantGone(f.runDir("r-1"), f.leg("r-1"))
			f.wantThere(filepath.Join(f.tgt.Workdir, "a.go"), shared, f.runDir("r-10"), f.leg("r-10"))
			assertRunCleared(t, root, id)
			wantLeftovers(t, root)
		})
	}
}

// TestCollectLeavesAnotherPhasesKeptReports: both phases' runs and both kept
// runs are on one host, and only this phase's go.
func TestCollectLeavesAnotherPhasesKeptReports(t *testing.T) {
	const id = "collect"
	f := newFakeRuns(t)
	root := collectRepoOnHost(t, id)
	kept := func(id string) *localstore.RetainedRun {
		mustWrite(t, filepath.Join(f.runDir(id), "reports", "gremlins", "x.json"), "{}")
		return &localstore.RetainedRun{Host: f.tgt.Host, Workdir: f.tgt.Workdir, RunDir: ".dross-runs/" + id}
	}
	mine := f.run(id, "r-1", true, finishedFiles)
	mine.Retained = kept("r-0")
	rerecord(t, root, mine)
	mustWrite(t, mutation.GremlinsReportPath(mine.TreeDir, "."), collectPayload)
	other := f.run("other", "r-3", true, finishedFiles)
	other.Retained = kept("r-2")
	rerecord(t, root, other)

	collectCapturing(t, id)

	f.wantGone(f.runDir("r-1"), f.leg("r-1"), f.runDir("r-0"))
	f.wantThere(filepath.Join(f.runDir("r-2"), "reports", "gremlins", "x.json"), f.runDir("r-3"), f.leg("r-3"))
	assertRecordKept(t, root, "other")
	wantLeftovers(t, root)
}

// TestCancelOnAHost runs the real cancel against what a host can hold. That it
// spares a live stranger is proved on real processes in internal/remote; this is
// about what the user is told, and what is left.
func TestCancelOnAHost(t *testing.T) {
	_, err := os.Stat("/proc/1")
	hasProc := err == nil
	const nothing, unsure = "nothing was killed", "may still be running"
	for _, tc := range []struct {
		name     string
		tree     bool
		needProc bool
		files    func(f *fakeRuns) map[string]string
		want     string
	}{
		{"earlier dross, finished", false, false, func(*fakeRuns) map[string]string { return finishedFiles }, nothing},
		{"died", true, true, func(f *fakeRuns) map[string]string {
			// A shell that has ended by the time its pid is read.
			out, err := remote.ExecScript(f.tgt, "echo $$\n")
			if err != nil {
				f.t.Fatal(err)
			}
			return map[string]string{"state": "running", "pid": out, "self": out, "packages": ""}
		}, nothing},
		{"pid reused", true, true, func(*fakeRuns) map[string]string {
			// This test's own process: alive, and not the run.
			return map[string]string{"state": "running", "pid": strconv.Itoa(os.Getpid()) + "\n", "self": "1\n"}
		}, nothing},
		{"earlier dross, unconfirmed", false, false, func(*fakeRuns) map[string]string {
			return map[string]string{"state": "running"}
		}, unsure},
		{"unconfirmed", true, false, func(*fakeRuns) map[string]string {
			return map[string]string{"state": "scheduled", "packages": ""}
		}, unsure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.needProc && !hasProc {
				t.Skip("no /proc on this machine, so no process can be judged")
			}
			f := newFakeRuns(t)
			root := chdirDross(t)
			rerecord(t, root, f.run("p", "r-1", tc.tree, tc.files(f)))
			shared := mutation.GremlinsReportPath(f.tgt.Workdir, ".")
			mustWrite(t, shared, "{}")

			var err error
			out := captureStdout(t, func() { err = cancelDetached("p") })
			if err != nil {
				t.Fatalf("cancel: %v", err)
			}
			if !strings.Contains(out, tc.want) || strings.Contains(out, "cancelled") {
				t.Errorf("the cancel said %q, want %q and nothing about having cancelled", out, tc.want)
			}
			f.wantGone(f.runDir("r-1"), f.leg("r-1"))
			f.wantThere(filepath.Join(f.tgt.Workdir, "a.go"), shared)
			assertRunCleared(t, root, "p")
			wantLeftovers(t, root)
		})
	}
}

// TestDrainSweepsBeforeItsRun is a whole drain on a fake host. The tool itself
// looks whether the written-off run is still there. The leg's own prepare does
// not remove it: it is handed no ids.
func TestDrainSweepsBeforeItsRun(t *testing.T) {
	for _, owed := range []bool{true, false} {
		t.Run(fmt.Sprintf("owed=%v", owed), func(t *testing.T) {
			t.Setenv(mutation.ScratchMinFreeEnv, "0")
			h := remotetest.New(t)
			f := &fakeRuns{t: t, tgt: h.Target("dross")}
			root := filepath.Join(drainFixture(t, []string{"./internal"}), RootDirName)
			l, err := loadLocal(localPath(root))
			if err != nil {
				t.Fatal(err)
			}
			l.RemoteHost, l.RemoteWorkdir = f.tgt.Host, f.tgt.Workdir
			if err := l.save(localPath(root)); err != nil {
				t.Fatal(err)
			}
			f.run("gone", "r-9", true, finishedFiles)
			if owed {
				if err := localstore.AddLeftover(root, filepath.Dir(root), localstore.HostLeftover{
					Host: f.tgt.Host, Workdir: f.tgt.Workdir, RunDir: ".dross-runs/r-9", RunID: "r-9"}); err != nil {
					t.Fatal(err)
				}
			}
			saw := filepath.Join(h.Root, "saw")
			h.Tool(t, "gremlins", `#!/bin/sh
while [ $# -gt 0 ]; do
if [ "$1" = --output ]; then out=$2; fi
shift
done
if [ -e '`+f.leg("r-9")+`' ]; then echo there; else echo gone; fi >> '`+saw+`'
printf '%s' '`+gremlinsReportWith("y.go", mutantJSON(4, "CONDITIONALS_NEGATION", "LIVED"))+`' > "$out"
`)
			// Counted, and still run for real.
			prod := cleanupScript
			calls := stubCleanup(t, func(c hostCall) (string, error) { return prod(c.target, c.script) })

			withDrainTTY(t, false)
			out, errOut, err := runDrain(t)
			want, sweeps := "there\n", 0
			if owed {
				want, sweeps = "gone\n", 1
			}
			if b, rerr := os.ReadFile(saw); rerr != nil || string(b) != want {
				t.Fatalf("the tool found the written-off run %q (%v), want %q\n%v\n%s\n%s", b, rerr, want, err, out, errOut)
			}
			if len(*calls) != sweeps {
				t.Errorf("the drain contacted the host %d times to clean up, want %d", len(*calls), sweeps)
			}
			wantLeftovers(t, root)
		})
	}
}

// --- collect ------------------------------------------------------------------

// TestCollectDropsOnlyAfterTheVerdict: when the host is asked to delete its
// copy, both artefacts are on disk. By then the directory is noted and the record
// gone, so a dross killed right here leaves something to clean up by.
func TestCollectDropsOnlyAfterTheVerdict(t *testing.T) {
	const id = "collect"
	for _, board := range []bool{true, false} {
		t.Run(fmt.Sprintf("board=%v", board), func(t *testing.T) {
			dir := collectRepo(t, id)
			root := filepath.Join(dir, RootDirName)
			if !board {
				countingBoard(t, failingBoard)
			}
			calls := stubCleanup(t, func(hostCall) (string, error) {
				assertCollectArtefacts(t, dir, id)
				assertRunCleared(t, root, id)
				wantLeftovers(t, root, localstore.HostLeftover{
					Host: "anachryon", Workdir: "/srv/x", RunDir: ".dross-runs/r-1", RunID: "r-1"})
				return "", nil
			})
			var err error
			captureStdout(t, func() { err = collectDetached(id) })
			if want := map[bool]int{true: -1, false: exitVerifyBoardFailed}[board]; exitCodeOf(err) != want || (err == nil) != board {
				t.Fatalf("collect = %v, want exit code %d", err, want)
			}
			if len(*calls) != 1 || (*calls)[0].target.Host != "anachryon" ||
				(*calls)[0].script != dropScriptOf(t, "anachryon", "/srv/x", "r-1") {
				t.Errorf("want one drop of r-1 on anachryon, got %+v", *calls)
			}
			wantLeftovers(t, root)
		})
	}
}

// TestRefusedCollectRemovesNothing, and stamps the record only where the run is
// known to have died or failed, or where the reports themselves were the reason.
func TestRefusedCollectRemovesNothing(t *testing.T) {
	const id = "collect"
	finished := remote.RunStatus{DirExists: true, State: "finished", HasExit: true}
	failed := finished
	failed.ExitCode = 2
	packageFailed := finished
	packageFailed.HasPackages, packageFailed.Packages = true, threePackages()
	noReports := func(remote.Target, string, []mutation.PackageStep) error { return nil }
	for _, tc := range []struct {
		name  string
		st    remote.RunStatus
		stErr error
		fetch func(remote.Target, string, []mutation.PackageStep) error
		state string
	}{
		{"host unreachable", remote.RunStatus{}, errUnreachable, nil, "running"},
		{"running", remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive}, nil, nil, "running"},
		{"dead", remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessDead}, nil, nil, stateDead},
		{"unconfirmed", remote.RunStatus{DirExists: true, State: "running"}, nil, nil, "running"},
		{"directory gone", remote.RunStatus{}, nil, nil, "running"},
		{"a package failed", packageFailed, nil, nil, stateFailed},
		{"connection lost while fetching", failed, nil, func(remote.Target, string, []mutation.PackageStep) error {
			return errUnreachable
		}, "running"},
		{"nothing measurable", failed, nil, noReports, stateUncollectable},
		{"a package failed, learned from its exit file", finished, nil,
			func(_ remote.Target, localRoot string, steps []mutation.PackageStep) error {
				mustWrite(t, filepath.Join(localRoot, steps[0].ExitRel), "1\n")
				return nil
			}, stateUncollectable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := collectRepo(t, id)
			root := filepath.Join(dir, RootDirName)
			calls := stubCleanup(t, nil)
			stubStatus(t, tc.st, tc.stErr)
			if tc.fetch != nil {
				detachFetchReports = tc.fetch // collectRepo restores it
			}
			var err error
			captureStdout(t, func() { err = collectDetached(id) })
			if err == nil {
				t.Fatal("the collect was not refused")
			}
			if len(*calls) != 0 {
				t.Errorf("a refused collect removed something: %+v", *calls)
			}
			wantLeftovers(t, root)
			rec, ferr := findDetachedRun(root, dir, id)
			if ferr != nil || rec == nil {
				t.Fatalf("the record is gone: %v", ferr)
			}
			if rec.State != tc.state {
				t.Errorf("the record's state is %q, want %q", rec.State, tc.state)
			}
		})
	}
}

// TestCollectWhoseDropFailsStillSucceeds: the verdict is written, so what the
// host still holds is only something to clean up later.
func TestCollectWhoseDropFailsStillSucceeds(t *testing.T) {
	const id = "collect"
	const tree = "/srv/.dross-cache/x.runs/r-1/tree"
	dir := collectRepo(t, id)
	root := filepath.Join(dir, RootDirName)
	rerecord(t, root, detachedRun{Phase: id, RunID: "r-1", Host: "anachryon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-1", TreeDir: tree, State: "running"})
	stubCleanup(t, func(hostCall) (string, error) { return "", errUnreachable })

	var err error
	var out string
	errOut := captureStderr(t, func() { out = captureStdout(t, func() { err = collectDetached(id) }) })
	if err != nil {
		t.Fatalf("a drop that failed failed the collect: %v", err)
	}
	assertCollectArtefacts(t, dir, id)
	assertRunCleared(t, root, id)
	wantLeftovers(t, root, localstore.HostLeftover{
		Host: "anachryon", Workdir: "/srv/x", RunDir: ".dross-runs/r-1", TreeDir: tree, RunID: "r-1"})
	if !strings.Contains(out, "collected run r-1") || !strings.Contains(errOut, "may still be on anachryon") {
		t.Errorf("the output does not say both what worked and what did not:\n%s\n%s", out, errOut)
	}
}

// TestKeptReportsGoFromTheirOwnHost: the run is on helicon and the dead run
// whose reports it keeps is on anachryon.
func TestKeptReportsGoFromTheirOwnHost(t *testing.T) {
	const id = "collect"
	for _, verb := range []string{"collect", "cancel"} {
		for _, reachable := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s reachable=%v", verb, reachable), func(t *testing.T) {
				root := filepath.Join(collectRepo(t, id), RootDirName)
				rerecord(t, root, detachedRun{Phase: id, RunID: "r-1", Host: "helicon", Workdir: "/srv/x",
					RunDir: ".dross-runs/r-1", State: "running",
					Retained: &localstore.RetainedRun{Host: "anachryon", Workdir: "/srv/a", RunDir: ".dross-runs/r-0"}})
				calls := stubCleanup(t, func(c hostCall) (string, error) {
					if c.target.Host == "anachryon" && !reachable {
						return "", errUnreachable
					}
					return "cancel: killed\n", nil
				})
				var err error
				captureStderr(t, func() {
					captureStdout(t, func() {
						if verb == "collect" {
							err = collectDetached(id)
						} else {
							err = cancelDetached(id)
						}
					})
				})
				if err != nil {
					t.Fatalf("%s: %v", verb, err)
				}
				var onA, onB int
				for _, c := range *calls {
					switch c.target.Host {
					case "anachryon":
						onA++
						if c.target.Workdir != "/srv/a" || c.script != dropScriptOf(t, "anachryon", "/srv/a", "r-0") {
							t.Errorf("anachryon was sent something else than the drop of r-0: %+v", c)
						}
					case "helicon":
						onB++
						if strings.Contains(c.script, "r-0") || !strings.Contains(c.script, "/srv/x/.dross-runs/r-1") {
							t.Errorf("helicon was sent the wrong cleanup:\n%s", c.script)
						}
					}
				}
				if onA != 1 || onB != 1 {
					t.Errorf("%d scripts to anachryon and %d to helicon, want one each", onA, onB)
				}
				assertRunCleared(t, root, id)
				if reachable {
					wantLeftovers(t, root)
				} else {
					wantLeftovers(t, root, localstore.HostLeftover{
						Host: "anachryon", Workdir: "/srv/a", RunDir: ".dross-runs/r-0", RunID: "r-0"})
				}
			})
		}
	}
}

// --- a verify that reused the run -------------------------------------------------

// reusable is a phase whose run died once it was done with finished. owed is what the
// host has of the run.
func reusable(t *testing.T, finished ...string) (l *twoLegs, run *localstore.DetachedRun, e *earlierRun, owed localstore.HostLeftover) {
	t.Helper()
	l = twoLegsRepo(t, "reusable", nil, "pkg/a.go", "pkg/b.go")
	_, run = l.dispatched()
	return l, run, l.diedAfter(run.RunID, finished...), hostDirsOf(*run)[0]
}

// wantKept: the run is on record as run was but for what it came to, and nothing was
// asked of its host or is owed to it.
func (l *twoLegs) wantKept(run *localstore.DetachedRun, state string) {
	l.t.Helper()
	want := *run
	want.State = state
	if got := recordOf(l.t, l.root(), l.id); !reflect.DeepEqual(got, want) {
		l.t.Errorf("the run's record is %+v, want %+v", got, want)
	}
	if len(l.rec.cleanups) != 0 {
		l.t.Errorf("something was removed from the host: %+v", l.rec.cleanups)
	}
	wantLeftovers(l.t, l.root())
}

// wantDropped: the host was sent the drop of each of these and nothing else.
func (l *twoLegs) wantDropped(dirs ...localstore.HostLeftover) {
	l.t.Helper()
	var want []hostCall
	for _, d := range dirs {
		want = append(want, hostCall{remote.Target{Host: d.Host, Workdir: d.Workdir}, dropScriptOf(l.t, d.Host, d.Workdir, d.RunID)})
	}
	if !reflect.DeepEqual(l.rec.cleanups, want) {
		l.t.Errorf("the hosts were sent %+v, want the drops %+v", l.rec.cleanups, want)
	}
}

// wantOnlyRetired: the hosts were asked to remove what run has there, and for nothing
// else: no push, no tree and no start.
func (l *twoLegs) wantOnlyRetired(run *localstore.DetachedRun) {
	l.t.Helper()
	if slices.ContainsFunc(l.rec.order, func(step string) bool { return step != "cleanup" }) {
		l.t.Errorf("the host saw %v, want cleanups alone", l.rec.order)
	}
	l.wantDropped(hostDirsOf(*run)...)
}

// TestVerifyRetiresTheRunItReused, on a fake host that gets the real scripts, and with
// the reports that run kept from one before it.
func TestVerifyRetiresTheRunItReused(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		finished []string
	}{
		{"attached", nil, []string{"pkg/a.go"}},
		{"nothing to dispatch", []string{"--detach"}, []string{"pkg/a.go", "pkg/b.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, run, e, _ := reusable(t, tc.finished...)
			f := newFakeRuns(t)
			onHost := f.run(l.id, run.RunID, true, map[string]string{"state": "running", "log": "x\n"})
			run.Host, run.Workdir, run.RunDir, run.TreeDir = onHost.Host, onHost.Workdir, onHost.RunDir, onHost.TreeDir
			run.Retained = &localstore.RetainedRun{Host: f.tgt.Host, Workdir: f.tgt.Workdir, RunDir: ".dross-runs/r-0"}
			mustWrite(t, filepath.Join(f.runDir("r-0"), "log"), "x\n")
			mustWrite(t, filepath.Join(f.runDir("r-9"), "log"), "x\n")
			rerecord(t, l.root(), *run)
			e.onStep = func(step string) {
				if step != "cleanup" {
					return
				}
				// The verdict is on disk, and the run is off the record but noted.
				tests, _ := carryRecord(t, l.dir, l.id)
				if row := rowOf(tests, "pkg/a.go"); !row.Carried || row.Killed != 2 {
					t.Errorf("a.go = %+v when the host is asked to delete, want the run's result", row)
				}
				assertRunCleared(t, l.root(), l.id)
				c := l.rec.cleanups[len(l.rec.cleanups)-1]
				if left := leftoversIn(t, l.root()); !slices.ContainsFunc(left, func(h localstore.HostLeftover) bool {
					return c.script == dropScriptOf(t, h.Host, h.Workdir, h.RunID)
				}) {
					t.Errorf("what is about to be removed is not noted: %+v", left)
				}
				if _, err := remote.ExecScript(c.target, c.script); err != nil {
					t.Errorf("the drop failed on the host: %v", err)
				}
			}
			out := l.resumed(e, tc.args...)

			if !strings.Contains(out, "recorded the results of run "+run.RunID+" on "+f.tgt.Host+"\n") {
				t.Errorf("the output does not say what became of the run:\n%s", out)
			}
			assertRunCleared(t, l.root(), l.id)
			wantLeftovers(t, l.root())
			f.wantGone(f.runDir(run.RunID), f.leg(run.RunID), f.runDir("r-0"))
			f.wantThere(f.runDir("r-9"), filepath.Join(f.tgt.Workdir, "a.go"))

			again := &earlierRun{}
			out = l.resumed(again)
			if strings.Contains(out, "resuming run") || len(l.rec.asked) != 0 || len(again.logs) != 0 {
				t.Errorf("the next verify still looks at the run (state read from %v, log from %v):\n%s", l.rec.asked, again.logs, out)
			}
			l.wantDropped()
			if tests, _ := carryRecord(t, l.dir, l.id); rowOf(tests, "pkg/a.go").Killed != 2 {
				t.Errorf("a.go = %+v, want it carried on", rowOf(tests, "pkg/a.go"))
			}
		})
	}
}

// TestRunOutlivesAVerifyThatRecordedNothing: a file that cannot be written, or a host
// that is held under --no-wait. The next verify reuses the run then.
func TestRunOutlivesAVerifyThatRecordedNothing(t *testing.T) {
	t.Run("the write fails", func(t *testing.T) {
		l, run, e, _ := reusable(t, "pkg/a.go")
		// A directory that is not empty cannot be written over.
		tests, _ := verify.FilePaths(l.root(), l.id)
		mustWrite(t, filepath.Join(tests, "x"), "")
		var err error
		captureStderr(t, func() { _, err = l.over(e) })
		if err == nil {
			t.Fatal("the verify wrote its record")
		}
		l.wantKept(run, stateDead)
		if err := os.RemoveAll(tests); err != nil {
			t.Fatal(err)
		}
		if out := l.resumed(e); !strings.Contains(out, "resuming run "+run.RunID+" on helicon: reusing 1 file(s), measuring 1\n") {
			t.Errorf("the run is not reused again:\n%s", out)
		}
	})
	t.Run("only tests.json is written", func(t *testing.T) {
		l, run, e, _ := reusable(t, "pkg/a.go")
		_, toml := verify.FilePaths(l.root(), l.id)
		mustWrite(t, filepath.Join(toml, "x"), "")
		var err error
		captureStderr(t, func() { _, err = l.over(e) })
		if err == nil {
			t.Fatal("the verify wrote its record")
		}
		l.wantKept(run, stateDead)
		if err := os.RemoveAll(toml); err != nil {
			t.Fatal(err)
		}
		if p := readProgress(l.root(), *run, died(), nil); !p.resumes {
			t.Errorf("status says %q, want a resume", p.said)
		}
		if out := l.resumed(e); !strings.Contains(out, "resuming run "+run.RunID+" on helicon: reusing 1 file(s), measuring 1\n") {
			t.Errorf("the run is not reused again:\n%s", out)
		}
		assertRunCleared(t, l.root(), l.id)
	})
	t.Run("the host is held", func(t *testing.T) {
		l, run, e, _ := reusable(t, "pkg/a.go")
		free := configuredAdaptersFn
		useCarryLegs(t, &busyAdapter{})
		if _, err := l.over(e, "--no-wait"); exitCodeOf(err) != exitVerifyHostBusy {
			t.Fatalf("err = %v, want the busy refusal", err)
		}
		l.wantKept(run, stateDead)
		configuredAdaptersFn = free
		if out := l.resumed(e); !strings.Contains(out, "resuming run "+run.RunID+" on helicon: reusing 1 file(s), measuring 1\n") {
			t.Errorf("the run is not reused again:\n%s", out)
		}
	})
}

// TestBoardFailureStillRetiresTheRun, and its exit code comes back.
func TestBoardFailureStillRetiresTheRun(t *testing.T) {
	l := twoLegsRepo(t, "reusable", nil, "pkg/a.go", "pkg/b.go")
	countingBoard(t, failingBoard)
	_, run := l.dispatched()
	if _, err := l.over(l.diedAfter(run.RunID, "pkg/a.go")); exitCodeOf(err) != exitVerifyBoardFailed {
		t.Fatalf("err = %v, want exit code %d", err, exitVerifyBoardFailed)
	}
	assertRunCleared(t, l.root(), l.id)
	l.wantDropped(hostDirsOf(*run)...)
	wantLeftovers(t, l.root())
}

// TestHostDownAfterTheVerdict costs a note, and not the verify.
func TestHostDownAfterTheVerdict(t *testing.T) {
	l, run, e, owed := reusable(t, "pkg/a.go")
	e.down = "helicon" // its log is still read
	errOut := captureStderr(t, func() { l.resumed(e) })
	if !strings.Contains(errOut, "run "+run.RunID+"'s directories may still be on helicon") {
		t.Errorf("stderr: %q", errOut)
	}
	assertRunCleared(t, l.root(), l.id)
	l.wantDropped(owed)
	wantLeftovers(t, l.root(), owed)
}

// TestVerifyLeavesTheReplacement of the run it reused, which another terminal
// dispatched while this one was measuring. A run that keeps the reused one's reports
// needs them. One that does not leaves them to this verify.
func TestVerifyLeavesTheReplacement(t *testing.T) {
	for _, keeps := range []bool{true, false} {
		t.Run(fmt.Sprintf("keeps=%v", keeps), func(t *testing.T) {
			l, run, e, owed := reusable(t, "pkg/a.go")
			run.Retained = &localstore.RetainedRun{Host: "third", Workdir: "/srv/k", RunDir: ".dross-runs/r-0"}
			rerecord(t, l.root(), *run)
			var next detachedRun
			choose := configuredAdaptersFn
			configuredAdaptersFn = func(p *project.Project, root string, skip bool, id string, w remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
				if keeps {
					rec := *run
					rec.RunID, rec.RunDir, rec.TreeDir = "r-2", ".dross-runs/r-2", ""
					if _, err := recordDispatch(root, rec, &replacedRun{rec: *run, state: stateDead}); err != nil {
						t.Fatal(err)
					}
					next = recordOf(t, root, id)
				} else {
					next = replaceMeanwhile(t, root, id)
				}
				return choose(p, root, skip, id, w)
			}
			errOut := captureStderr(t, func() { l.resumed(e) })
			if !strings.Contains(errOut, "now has detached run r-2 on helicon") {
				t.Errorf("the verify does not say that r-2 has taken over: %q", errOut)
			}
			if keeps {
				if next.Retained == nil || next.Retained.RunDir != run.RunDir {
					t.Fatalf("fixture: r-2 keeps %+v, want the reports of %s", next.Retained, run.RunID)
				}
				l.wantDropped()
				wantReplacementKept(t, l.root(), next, "r-0") // which that dispatch owes
				return
			}
			l.wantDropped(owed)
			wantReplacementKept(t, l.root(), next)
		})
	}
}

// TestVerifyThatReusedNothingLeavesTheRun, though it writes its record.
func TestVerifyThatReusedNothingLeavesTheRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		stErr error
		edit  bool
		state string
	}{
		{"--full", []string{"--full"}, nil, false, "scheduled"},
		{"--skip-mutation", []string{"--skip-mutation"}, nil, false, "scheduled"},
		{"host unreachable", nil, errUnreachable, false, "scheduled"},
		{"what it finished has changed", nil, nil, true, stateDead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, run, e, _ := reusable(t, "pkg/a.go")
			e.stErr = tc.stErr
			if tc.edit {
				l.edit("pkg/a.go", "2 > 1")
			}
			l.resumed(e, tc.args...)
			carryRecord(t, l.dir, l.id)
			l.wantKept(run, tc.state)
		})
	}
}

// TestFailedLegKeepsWhatWasReused: the results are in last_measured by the time the
// run goes, and the next verify carries them.
func TestFailedLegKeepsWhatWasReused(t *testing.T) {
	l, run, e, owed := reusable(t, "pkg/a.go")
	leg := goLeg()
	leg.err = errors.New("the tool broke")
	useCarryLegs(t, leg, l.ts)
	checked := false
	e.onStep = func(step string) {
		if step != "cleanup" {
			return
		}
		checked = true
		tests, _ := carryRecord(t, l.dir, l.id)
		if len(tests.LastMeasured) != 1 || tests.LastMeasured[0].FileResults["pkg/a.go"].Killed != 2 {
			t.Errorf("last_measured is %+v when the run goes, want a.go's result", tests.LastMeasured)
		}
	}
	l.resumed(e)
	if !checked {
		t.Error("the run was not removed")
	}
	assertRunCleared(t, l.root(), l.id)
	l.wantDropped(owed)

	leg.err, leg.runs = nil, nil
	l.resumed(&earlierRun{})
	wantFiles(t, "the next verify", leg.last(t), "pkg/b.go")
	tests, _ := carryRecord(t, l.dir, l.id)
	if a := rowOf(tests, "pkg/a.go"); !a.Carried || a.Killed != 2 || a.Tree != run.MeasuredTree || a.MeasuredOn != "helicon" {
		t.Errorf("a.go = %+v, want the dead run's result", a)
	}
}

// TestUnreadResultsOutliveAFailedLeg: b.go comes from the plan kept here, and the
// connection went before the log that has a.go's result was read. With a.go measured
// after all, the run has nothing more to give. Otherwise it has, and stays.
func TestUnreadResultsOutliveAFailedLeg(t *testing.T) {
	for _, fails := range []bool{true, false} {
		t.Run(fmt.Sprintf("fails=%v", fails), func(t *testing.T) {
			l := twoLegsRepo(t, "unread", nil, "pkg/a.go", "pkg/b.go")
			l.attached()
			l.edit("pkg/a.go", "2 > 1")
			_, run := l.dispatched()
			tests, toml := verify.FilePaths(l.root(), l.id)
			for _, p := range []string{tests, toml} {
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
			}
			leg := goLeg()
			if fails {
				leg.err = errors.New("the tool broke")
			}
			useCarryLegs(t, leg, l.ts)
			out := l.resumed(&earlierRun{st: died(), logErr: errUnreachable})
			if !strings.Contains(out, "resuming run "+run.RunID+" on helicon: reusing 1 file(s), measuring 1\n") {
				t.Fatalf("fixture: b.go is not reused from the plan:\n%s", out)
			}
			if fails {
				l.wantKept(run, stateDead)
				return
			}
			assertRunCleared(t, l.root(), l.id)
			l.wantDropped(hostDirsOf(*run)...)
		})
	}
}

// --- cancel -------------------------------------------------------------------

// cancelFixture records phase p's run r-1 on helicon.
func cancelFixture(t *testing.T) string {
	t.Helper()
	root := chdirDross(t)
	if err := recordDetachedRun(root, filepath.Dir(root), detachedRun{
		Phase: "p", RunID: "r-1", Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-1", DispatchedAt: time.Now().UTC(), State: "running",
	}); err != nil {
		t.Fatal(err)
	}
	return root
}

// TestCancelSaysWhatItDid: only a run that was killed is reported cancelled.
func TestCancelSaysWhatItDid(t *testing.T) {
	owed := localstore.HostLeftover{Host: "helicon", Workdir: "/srv/x", RunDir: ".dross-runs/r-1", RunID: "r-1"}
	notRemoved := remote.Classify("ssh", "helicon", 1)
	for _, tc := range []struct {
		name    string
		out     string
		err     error
		want    string // on stdout, or in the error
		refused bool
		kept    []localstore.HostLeftover
	}{
		{name: "killed", out: "cancel: killed\n", want: "cancelled p (r-1 on helicon)"},
		{name: "already ended", out: "cancel: nothing to kill\n", want: "nothing was killed"},
		{name: "pid reused", out: "cancel: not ours\n", want: "nothing was killed"},
		{name: "unconfirmed", out: "cancel: could not confirm\n", want: "may still be running"},
		{name: "killed, directories not removed", out: "cancel: killed\n", err: notRemoved,
			want: "cancelled p", kept: []localstore.HostLeftover{owed}},
		{name: "unreachable", err: errUnreachable, refused: true,
			want: "could not reach helicon to stop run r-1", kept: []localstore.HostLeftover{owed}},
		{name: "the script failed", err: notRemoved, refused: true,
			want: "could not stop run r-1 on helicon", kept: []localstore.HostLeftover{owed}},
		{name: "the host said nothing", refused: true,
			want: "could not stop run r-1 on helicon", kept: []localstore.HostLeftover{owed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := cancelFixture(t)
			stubCleanup(t, func(hostCall) (string, error) {
				// Until the host has answered, the record is what finds the run.
				assertRecordKept(t, root, "p")
				wantLeftovers(t, root, owed)
				return tc.out, tc.err
			})
			var err error
			var out string
			errOut := captureStderr(t, func() { out = captureStdout(t, func() { err = cancelDetached("p") }) })
			if (err != nil) != tc.refused {
				t.Fatalf("cancel = %v, want an error: %v", err, tc.refused)
			}
			said := out
			if tc.refused {
				said = err.Error()
				if !strings.Contains(said, "may still be running there") {
					t.Errorf("the error does not say the run may survive: %v", err)
				}
			}
			if !strings.Contains(said, tc.want) {
				t.Errorf("the cancel said %q, want %q", said, tc.want)
			}
			if !strings.HasPrefix(tc.want, "cancelled") && strings.Contains(said, "cancelled") {
				t.Errorf("a run that was not killed is reported cancelled: %q", said)
			}
			if warned := strings.Contains(errOut, "may still be on helicon"); warned != (tc.kept != nil && !tc.refused) {
				t.Errorf("stderr: %q", errOut)
			}
			assertRunCleared(t, root, "p")
			wantLeftovers(t, root, tc.kept...)
		})
	}
}

// TestCancelThatCannotNoteItsRunTouchesNothing: with no note and the record
// about to go, nothing would be left to find the directories by.
func TestCancelThatCannotNoteItsRunTouchesNothing(t *testing.T) {
	root := chdirDross(t)
	rerecord(t, root, detachedRun{Phase: "p", RunID: "r-1", Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-1", State: "running", Retained: &localstore.RetainedRun{RunDir: ".dross-runs/r-0"}})
	calls := stubCancel(t, nil)
	if err := cancelDetached("p"); err == nil || !strings.Contains(err.Error(), "r-1 was not cancelled") {
		t.Errorf("cancel = %v, want a refusal", err)
	}
	if len(*calls) != 0 {
		t.Errorf("the host was contacted all the same: %+v", *calls)
	}
	assertRecordKept(t, root, "p")
}

// --- the sweep ahead of an attached leg -------------------------------------------

// orderedAdapter notes when the leg runs.
type orderedAdapter struct {
	stubMutationAdapter
	order *[]string
}

func (a *orderedAdapter) Run(files []string) (*mutation.Report, error) {
	*a.order = append(*a.order, "leg")
	return a.stubMutationAdapter.Run(files)
}

// TestVerifySweepsWhatItsHostIsOwed, once and before the leg. A run with nothing
// owed to its host, or on this machine, contacts nobody.
func TestVerifySweepsWhatItsHostIsOwed(t *testing.T) {
	const id = "01-sweep"
	here := &remote.Target{Host: "helicon", Workdir: "/srv/x",
		Lock: remote.LockSpec{Holder: remote.Holder{RunID: "r-20261216-120000"}}}
	mine := localstore.HostLeftover{Host: "helicon", Workdir: "/srv/x", RunDir: ".dross-runs/r-9", RunID: "r-9"}
	other := mine
	other.Host = "anachryon"
	for _, tc := range []struct {
		name   string
		tuning mutationTuning
		owed   *localstore.HostLeftover
		err    error
		order  []string
		kept   bool
	}{
		{"owed", mutationTuning{Target: here}, &mine, nil, []string{"sweep", "leg"}, false},
		{"nothing owed", mutationTuning{Target: here}, nil, nil, []string{"leg"}, false},
		{"owed to another host", mutationTuning{Target: here}, &other, nil, []string{"leg"}, true},
		{"a local run", mutationTuning{}, &mine, nil, []string{"leg"}, true},
		{"fell back to this machine", mutationTuning{FellBackFrom: "helicon", FallbackWhy: "down"}, &mine, nil, []string{"leg"}, true},
		{"the sweep fails", mutationTuning{Target: here}, &mine, errUnreachable, []string{"sweep", "leg"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(lockVerifyRepo(t, id), RootDirName)
			var kept []localstore.HostLeftover
			if tc.owed != nil {
				if err := localstore.AddLeftover(root, filepath.Dir(root), *tc.owed); err != nil {
					t.Fatal(err)
				}
				if tc.kept {
					kept = append(kept, *tc.owed)
				}
			}
			var order []string
			a := &orderedAdapter{order: &order, stubMutationAdapter: stubMutationAdapter{name: "gremlins", exts: []string{".go"},
				report: goReport(map[string]mutation.FileStat{"a.go": {Killed: 1}})}}
			prev := configuredAdaptersFn
			t.Cleanup(func() { configuredAdaptersFn = prev })
			configuredAdaptersFn = func(*project.Project, string, bool, string, remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
				return []mutation.Adapter{a}, tc.tuning, nil
			}
			calls := stubCleanup(t, func(hostCall) (string, error) {
				order = append(order, "sweep")
				if tc.err != nil {
					return "", tc.err
				}
				return "sweep: finished with r-9\n", nil
			})
			_, errOut, err := runVerify(t, id)
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			if !reflect.DeepEqual(order, tc.order) {
				t.Errorf("order = %v, want %v", order, tc.order)
			}
			if len(*calls) == 1 {
				want, err := remote.SweepScript(*here, []string{"r-9"})
				if err != nil {
					t.Fatal(err)
				}
				if c := (*calls)[0]; c.target.Host != "helicon" || c.script != want {
					t.Errorf("the sweep sent to %s is not one of r-9", c.target.Host)
				}
			}
			if warned := strings.Contains(errOut, "could not clean up after earlier runs on helicon"); warned != (tc.err != nil) {
				t.Errorf("stderr: %q", errOut)
			}
			wantLeftovers(t, root, kept...)
		})
	}
}

// TestSweepIsForItsOwnHostAndWorkdir: run r-5 is written off on three workdirs
// and kept by a record on a fourth. The script goes by id alone, so passing the
// id on to that one would delete the reports it keeps.
func TestSweepIsForItsOwnHostAndWorkdir(t *testing.T) {
	root := chdirDross(t)
	left := func(host, workdir, id string) localstore.HostLeftover {
		return localstore.HostLeftover{Host: host, Workdir: workdir, RunDir: ".dross-runs/" + id, RunID: id}
	}
	rerecord(t, root, detachedRun{Phase: "p", RunID: "r-7", Host: "b", Workdir: "/srv/x", RunDir: ".dross-runs/r-7",
		State: "running", Retained: &localstore.RetainedRun{Host: "b", Workdir: "/srv/x", RunDir: ".dross-runs/r-5"}})
	for _, h := range []localstore.HostLeftover{
		left("a", "/srv/x", "r-5"), left("a", "/srv/x", "r-6"), left("b", "/srv/x", "r-5"), left("b", "/srv/y", "r-5"),
	} {
		if err := localstore.AddLeftover(root, filepath.Dir(root), h); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		host, workdir string
		want          []string
		kept          []localstore.HostLeftover
	}{
		{"b", "/srv/x", nil, []localstore.HostLeftover{
			left("a", "/srv/x", "r-5"), left("a", "/srv/x", "r-6"), left("b", "/srv/x", "r-5"), left("b", "/srv/y", "r-5")}},
		{"a", "/srv/y", nil, []localstore.HostLeftover{
			left("a", "/srv/x", "r-5"), left("a", "/srv/x", "r-6"), left("b", "/srv/x", "r-5"), left("b", "/srv/y", "r-5")}},
		{"b", "/srv/y", []string{"r-5"}, []localstore.HostLeftover{
			left("a", "/srv/x", "r-5"), left("a", "/srv/x", "r-6"), left("b", "/srv/x", "r-5")}},
		{"a", "/srv/x", []string{"r-5", "r-6"}, []localstore.HostLeftover{left("b", "/srv/x", "r-5")}},
	} {
		tgt := remote.Target{Host: tc.host, Workdir: tc.workdir}
		calls := stubCleanup(t, func(hostCall) (string, error) {
			return "sweep: finished with " + strings.Join(tc.want, "\nsweep: finished with ") + "\n", nil
		})
		sweepOwed(root, &tgt)
		if len(tc.want) == 0 {
			if len(*calls) != 0 {
				t.Errorf("%s:%s was sent a sweep with nothing to sweep there", tc.host, tc.workdir)
			}
		} else {
			want, err := remote.SweepScript(tgt, tc.want)
			if err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 || (*calls)[0].target.Host != tc.host || (*calls)[0].script != want {
				t.Errorf("%s:%s was not sent exactly a sweep of %v: %+v", tc.host, tc.workdir, tc.want, *calls)
			}
		}
		wantLeftovers(t, root, tc.kept...)
	}
}

// TestSweepCutShortForgetsWhatItFinished and repeats what the host said about
// the rest.
func TestSweepCutShortForgetsWhatItFinished(t *testing.T) {
	root := chdirDross(t)
	r5 := localstore.HostLeftover{Host: "a", Workdir: "/srv/x", RunID: "r-5"}
	r6 := r5
	r6.RunID = "r-6"
	for _, h := range []localstore.HostLeftover{r5, r6} {
		if err := localstore.AddLeftover(root, filepath.Dir(root), h); err != nil {
			t.Fatal(err)
		}
	}
	stubCleanup(t, func(hostCall) (string, error) {
		return "sweep: finished with r-5\nsweep: could not remove everything run r-6 left\n", errors.New("connection lost")
	})
	errOut := captureStderr(t, func() { sweepOwed(root, &remote.Target{Host: "a", Workdir: "/srv/x"}) })
	for _, want := range []string{"could not remove everything run r-6 left", "connection lost"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr does not say %q:\n%s", want, errOut)
		}
	}
	wantLeftovers(t, root, r6)
}
