package cmd

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/remote"
)

// oldRun is phase p's recorded run, on a host that is not the one a test then
// dispatches to.
func oldRun() detachedRun {
	return detachedRun{
		Phase: "p", RunID: "r-1", Host: "anachryon", Workdir: "/srv/old", RunDir: ".dross-runs/r-1",
		TreeDir: "/srv/.dross-cache/old.runs/r-1/tree", DispatchedAt: time.Now().UTC().Truncate(time.Second), State: "running",
	}
}

// The states of a host that let a run be replaced.
func deadStatus() (remote.RunStatus, error) {
	return remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessDead}, nil
}

func failedStatus() (remote.RunStatus, error) {
	return remote.RunStatus{DirExists: true, State: "finished", HasExit: true, HasPackages: true, Packages: threePackages()}, nil
}

func finishedStatus() (remote.RunStatus, error) {
	return remote.RunStatus{DirExists: true, State: "finished", HasExit: true}, nil
}

func unreadStatus() (remote.RunStatus, error) { return remote.RunStatus{}, errUnreachable }

// leftRunning is a status with a process of the run's group still there.
func leftRunning(status func() (remote.RunStatus, error)) remote.RunStatus {
	st, _ := status()
	st.GroupLeft = true
	return st
}

// redispatch dispatches phase p to helicon.
func redispatch(root string) error {
	return dispatchDetached(root, "dross", "p", detachStepsFixture(), detachTarget(), time.Time{})
}

func recordOf(t *testing.T, root, phaseID string) detachedRun {
	t.Helper()
	rec, err := findDetachedRun(root, filepath.Dir(root), phaseID)
	if err != nil || rec == nil {
		t.Fatalf("%s has no record: %v", phaseID, err)
	}
	return *rec
}

// TestDetachOverARecordedRun: one row per thing the recorded run can have come to.
// The host asked is the record's, though the dispatch is to another.
func TestDetachOverARecordedRun(t *testing.T) {
	const collect, cancel = "`dross verify results p`", "`dross verify status --cancel p`"
	st := func(s remote.RunStatus) func() (remote.RunStatus, error) {
		s.DirExists = true
		return func() (remote.RunStatus, error) { return s, nil }
	}
	for _, tc := range []struct {
		name   string
		state  string
		status func() (remote.RunStatus, error)
		// reason is on stdout when the run is replaced, and in the error when not.
		reason string
		// ways are the commands a refusal names. A replacement has none.
		ways []string
	}{
		{"dead", "running", deadStatus, "process gone", nil},
		{"died while scheduled", "scheduled", st(remote.RunStatus{State: "scheduled", Liveness: remote.LivenessDead}), "process gone", nil},
		{"rebooted", "running", st(remote.RunStatus{State: "running", Liveness: remote.LivenessRebooted}), "host rebooted", nil},
		{"failed package", "running", failedStatus, "no report from ./internal/cmd (exit 1), ./internal/remote (exit 2)", nil},
		{"failed, empty", "running", st(remote.RunStatus{State: "finished", HasExit: true, ExitCode: 127, HasPackages: true}), "no package wrote a report", nil},
		{"cut short", "running", st(cutShort()), cutShortReason, nil},
		{"uncollectable", stateUncollectable, finishedStatus, "a collect found its reports missing or empty", nil},
		{"seen dead, unreachable", stateDead, unreadStatus, "already recorded as dead; its state could not be read now", nil},
		{"seen failed, unreachable", stateFailed, unreadStatus, "already recorded as failed; its state could not be read now", nil},

		{"scheduled", "scheduled", st(remote.RunStatus{State: "scheduled", Liveness: remote.LivenessAlive}), "has not started yet", []string{collect, cancel}},
		{"running", "running", st(remote.RunStatus{State: "running", Liveness: remote.LivenessAlive}), "still running", []string{collect, cancel}},
		{"finished, uncollected", "running", finishedStatus, "has not been collected", []string{collect, cancel}},
		{"dead, its tool still running", "running", st(leftRunning(deadStatus)), "still running there, though it failed — process gone", []string{cancel}},
		{"failed package, its tool still running", "running", st(leftRunning(failedStatus)), "still running there, though it failed — no report from", []string{cancel}},
		{"cut short, its tool still running", "running", st(leftRunning(st(cutShort()))), "still running there, though it failed — " + cutShortReason, []string{cancel}},
		{"uncollectable, its tool still running", stateUncollectable, st(leftRunning(finishedStatus)), "still running there, though it finished", []string{cancel}},
		{"unconfirmed", "running", st(remote.RunStatus{State: "running"}), "can't be confirmed", []string{cancel}},
		{"directory gone", "running", func() (remote.RunStatus, error) { return remote.RunStatus{}, nil }, "no longer there", []string{cancel}},
		{"unreachable", "running", unreadStatus, "could not be read", []string{cancel}},
		// This stamp is about a run that finished. It settles nothing on its own.
		{"uncollectable, unreachable", stateUncollectable, unreadStatus, "could not be read", []string{cancel}},
		{"uncollectable, directory gone", stateUncollectable, func() (remote.RunStatus, error) { return remote.RunStatus{}, nil }, "no longer there", []string{cancel}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := chdirDross(t)
			old := oldRun()
			old.State = tc.state
			rerecord(t, root, old)
			before := mustRead(t, localPath(root))
			rec := &detachRecorder{status: tc.status}
			rec.install(t)

			var err error
			out := captureStdout(t, func() { err = redispatch(root) })
			if want := []string{"anachryon:/srv/old/.dross-runs/r-1"}; !reflect.DeepEqual(rec.asked, want) {
				t.Errorf("the state was read from %v, want %v", rec.asked, want)
			}
			said := out
			if tc.ways == nil {
				if err != nil {
					t.Fatalf("dispatch = %v, want the run replaced", err)
				}
				if got := recordOf(t, root, "p"); got.RunID == "r-1" || got.Host != "helicon" || len(rec.scripts) != 1 {
					t.Errorf("after %d starts the record is %+v, want the new run's", len(rec.scripts), got)
				}
			} else {
				if err == nil {
					t.Fatal("the run was replaced")
				}
				said = err.Error()
				if len(rec.order) != 0 {
					t.Errorf("a refused dispatch went on to %v", rec.order)
				}
				if after := mustRead(t, localPath(root)); after != before {
					t.Errorf("a refused dispatch changed local.toml:\n%s", after)
				}
				for _, way := range []string{collect, cancel} {
					if named := strings.Contains(said, way); named != strings.Contains(strings.Join(tc.ways, " "), way) {
						t.Errorf("names %s: %v, want the ways out to be %v\n%s", way, named, tc.ways, said)
					}
				}
			}
			for _, want := range []string{"r-1 on anachryon", tc.reason} {
				if !strings.Contains(said, want) {
					t.Errorf("the dispatch does not say %q:\n%s", want, said)
				}
			}
			wantLeftovers(t, root)
		})
	}
}

// TestWhatAReplacedRunLeaves: which reports the new record names, and what is
// removed from which host. The new run's record is in place before any of that.
func TestWhatAReplacedRunLeaves(t *testing.T) {
	kept := &localstore.RetainedRun{Host: "third", Workdir: "/srv/k", RunDir: ".dross-runs/r-0"}
	mine := &localstore.RetainedRun{Host: "anachryon", Workdir: "/srv/old", RunDir: ".dross-runs/r-1"}
	here := &localstore.RetainedRun{Host: "helicon", Workdir: detachTarget().Workdir, RunDir: ".dross-runs/r-1"}
	dropKept := hostCall{remote.Target{Host: "third", Workdir: "/srv/k"}, dropScriptOf(t, "third", "/srv/k", "r-0")}
	dropOld := hostCall{remote.Target{Host: "anachryon", Workdir: "/srv/old"}, dropScriptOf(t, "anachryon", "/srv/old", "r-1")}
	keepOf := func(tg remote.Target) hostCall {
		script, err := remote.KeepScript(tg, "r-1")
		if err != nil {
			t.Fatal(err)
		}
		return hostCall{tg, script}
	}
	keepOld := keepOf(dropOld.target)
	keptDirs := localstore.HostLeftover{Host: "third", Workdir: "/srv/k", RunDir: ".dross-runs/r-0", RunID: "r-0"}
	oldDirs := localstore.HostLeftover{Host: "anachryon", Workdir: "/srv/old", RunDir: ".dross-runs/r-1",
		TreeDir: oldRun().TreeDir, RunID: "r-1"}
	none := func(*detachedRun) {}
	keeps := func(r *detachedRun) { r.Retained = kept }
	isHere := func(r *detachedRun) {
		r.Host, r.Workdir, r.TreeDir = here.Host, here.Workdir, "/var/lib/buildcache/src/.dross-cache/dross.runs/r-1/tree"
	}

	for _, tc := range []struct {
		name   string
		status func() (remote.RunStatus, error)
		old    func(*detachedRun)
		keeps  *localstore.RetainedRun
		calls  []hostCall
		owed   []localstore.HostLeftover
	}{
		{"dead", deadStatus, none, mine, []hostCall{keepOld}, nil},
		{"dead, with an earlier one's reports", deadStatus, keeps, mine, []hostCall{dropKept, keepOld}, []localstore.HostLeftover{keptDirs}},
		// The new run's prepare has swept this one.
		{"dead, on the host dispatched to", deadStatus, isHere, here, nil, nil},
		{"dead, dispatched by an earlier dross", deadStatus, func(r *detachedRun) { r.TreeDir = "" }, mine, nil, nil},
		{"seen dead, unreachable", unreadStatus, func(r *detachedRun) { r.State = stateDead }, mine, []hostCall{keepOld}, nil},
		{"failed", failedStatus, none, mine, []hostCall{keepOld}, nil},
		{"failed, with a dead one's reports", failedStatus, keeps, mine, []hostCall{dropKept, keepOld}, []localstore.HostLeftover{keptDirs}},
		// No sweep takes this one's tree, because it has an exit code.
		{"failed, on the host dispatched to", failedStatus, isHere, here,
			[]hostCall{keepOf(remote.Target{Host: here.Host, Workdir: here.Workdir})}, nil},
		{"seen failed, unreachable", unreadStatus, func(r *detachedRun) { r.State = stateFailed }, mine, []hostCall{keepOld}, nil},
		{"uncollectable", finishedStatus, func(r *detachedRun) { r.State = stateUncollectable }, nil, []hostCall{dropOld}, []localstore.HostLeftover{oldDirs}},
		{"uncollectable, with a dead one's reports", finishedStatus, func(r *detachedRun) { r.State, r.Retained = stateUncollectable, kept },
			kept, []hostCall{dropOld}, []localstore.HostLeftover{oldDirs}},
	} {
		for _, reachable := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s reachable=%v", tc.name, reachable), func(t *testing.T) {
				root := chdirDross(t)
				old := oldRun()
				tc.old(&old)
				rerecord(t, root, old)
				rec := &detachRecorder{status: tc.status}
				if !reachable {
					rec.cleanupErr = errUnreachable
				}
				rec.onStep = func(step string) {
					if got := recordOf(t, root, "p").RunID; (got != "r-1") != (step == "cleanup") {
						t.Errorf("at the %s, the record is %s's", step, got)
					}
				}
				rec.install(t)
				var err error
				errOut := captureStderr(t, func() { err = redispatch(root) })
				if err != nil {
					t.Fatalf("dispatch: %v", err)
				}
				if got := recordOf(t, root, "p").Retained; !reflect.DeepEqual(got, tc.keeps) {
					t.Errorf("the new record keeps %+v, want %+v", got, tc.keeps)
				}
				if !reflect.DeepEqual(rec.cleanups, tc.calls) {
					t.Errorf("cleaned up with\n%+v\nwant\n%+v", rec.cleanups, tc.calls)
				}
				if reachable {
					wantLeftovers(t, root)
					return
				}
				wantLeftovers(t, root, tc.owed...)
				if got := strings.Count(errOut, "may still be on"); got != len(tc.calls) {
					t.Errorf("%d warnings for %d hosts that did not answer:\n%s", got, len(tc.calls), errOut)
				}
				if len(tc.calls) > 0 && !strings.Contains(errOut, "run r-1") {
					t.Errorf("no warning names r-1:\n%s", errOut)
				}
			})
		}
	}
}

// TestFailedReplacementLeavesTheOldRun: until the new run has started there is
// nothing to take the old one's place.
func TestFailedReplacementLeavesTheOldRun(t *testing.T) {
	for name, fail := range map[string]func(r *detachRecorder){
		"prepare": func(r *detachRecorder) { r.prepErr = errUnreachable },
		"push":    func(r *detachRecorder) { r.syncErr = errUnreachable },
		"spawn":   func(r *detachRecorder) { r.spawnErr = errUnreachable },
	} {
		for came, status := range map[string]func() (remote.RunStatus, error){"dead": deadStatus, "failed": failedStatus} {
			t.Run(name+"/"+came, func(t *testing.T) {
				root := chdirDross(t)
				old := oldRun()
				old.Retained = &localstore.RetainedRun{Host: "third", Workdir: "/srv/k", RunDir: ".dross-runs/r-0"}
				rerecord(t, root, old)
				rec := &detachRecorder{status: status}
				fail(rec)
				rec.install(t)
				if err := redispatch(root); !errors.Is(err, remote.ErrTransport) {
					t.Fatalf("dispatch = %v, want the lost connection", err)
				}
				if got := recordOf(t, root, "p"); !reflect.DeepEqual(got, old) {
					t.Errorf("the record is now %+v, want %+v", got, old)
				}
				if len(rec.cleanups) != 0 {
					t.Errorf("something was removed all the same: %+v", rec.cleanups)
				}
				wantLeftovers(t, root)
			})
		}
	}
}

// TestNoteRunOver: only a run that died or failed with nothing left running is
// stamped, and only then does a host that no longer answers let it be replaced.
func TestNoteRunOver(t *testing.T) {
	read := func(status func() (remote.RunStatus, error)) remote.RunStatus {
		st, err := status()
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	for _, tc := range []struct {
		name, state string
		st          remote.RunStatus
		want        string
	}{
		{"dead", "running", read(deadStatus), "dead"},
		{"died while scheduled", "scheduled", remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessDead}, "dead"},
		{"rebooted", "running", remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessRebooted}, "dead"},
		{"failed package", "running", read(failedStatus), "failed"},
		{"cut short", "running", cutShort(), "failed"},
		{"seen dead before", "dead", read(deadStatus), "dead"},

		{"dead, its tool still running", "running", leftRunning(deadStatus), "running"},
		{"failed package, its tool still running", "running", leftRunning(failedStatus), "running"},
		{"scheduled", "scheduled", remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive}, "scheduled"},
		{"running", "running", remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive}, "running"},
		{"finished", "running", read(finishedStatus), "running"},
		{"uncollectable", stateUncollectable, read(finishedStatus), stateUncollectable},
		{"unconfirmed", "running", remote.RunStatus{DirExists: true, State: "running"}, "running"},
		{"directory gone", "running", remote.RunStatus{}, "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := chdirDross(t)
			old := oldRun()
			old.State = tc.state
			rerecord(t, root, old)
			if said := captureStderr(t, func() { noteRunOver(root, old, tc.st) }); said != "" {
				t.Errorf("stderr: %q", said)
			}
			noted := old
			noted.State = tc.want
			if got := recordOf(t, root, "p"); !reflect.DeepEqual(got, noted) {
				t.Errorf("the record is %+v, want %+v", got, noted)
			}

			rec := &detachRecorder{status: unreadStatus}
			rec.install(t)
			var err error
			captureStdout(t, func() { err = redispatch(root) })
			if over := tc.want == "dead" || tc.want == "failed"; over != (err == nil) {
				t.Errorf("dispatch = %v, want the run replaced: %v", err, over)
			}
		})
	}
}

// TestNoteRunOverLeavesTheReplacement: r-2 took over while r-1's status was read.
func TestNoteRunOverLeavesTheReplacement(t *testing.T) {
	root := chdirDross(t)
	old := oldRun()
	rerecord(t, root, old)
	next := replaceMeanwhile(t, root, "p")
	st, _ := deadStatus()
	said := captureStderr(t, func() { noteRunOver(root, old, st) })
	if !strings.Contains(said, "could not record that run r-1 is over") {
		t.Errorf("stderr: %q", said)
	}
	if got := recordOf(t, root, "p"); !reflect.DeepEqual(got, next) {
		t.Errorf("the record is %+v, want the replacement's %+v", got, next)
	}
}

// TestTwoReplacementsOfOneRun: a second dispatch judges the same dead run and gets
// its own recorded while the first is starting its job.
func TestTwoReplacementsOfOneRun(t *testing.T) {
	for _, reachable := range []bool{true, false} {
		t.Run(fmt.Sprintf("reachable=%v", reachable), func(t *testing.T) {
			root := chdirDross(t)
			rerecord(t, root, oldRun())
			rec := &detachRecorder{status: deadStatus}
			if !reachable {
				rec.cancelErr = errUnreachable
			}
			nested := false
			rec.onStep = func(step string) {
				if step == "spawn" && !nested {
					nested = true
					if err := redispatch(root); err != nil {
						t.Errorf("the dispatch that got there first: %v", err)
					}
				}
			}
			rec.install(t)
			err := redispatch(root)

			if len(rec.targets) != 2 {
				t.Fatalf("%d runs were started, want two", len(rec.targets))
			}
			// The first to start is the last to record.
			loser, winner := rec.targets[0].Lock.Holder.RunID, rec.targets[1].Lock.Holder.RunID
			if err == nil || !strings.Contains(err.Error(), winner+" on helicon") {
				t.Errorf("the second dispatch to record = %v, want an error naming %s", err, winner)
			}
			got := recordOf(t, root, "p")
			if got.RunID != winner || got.Retained == nil || got.Retained.RunDir != ".dross-runs/r-1" {
				t.Errorf("the record is %+v, want %s's, keeping r-1's reports", got, winner)
			}
			if len(rec.cancels) != 1 || !strings.Contains(rec.cancels[0].script, loser) || strings.Contains(rec.cancels[0].script, winner) {
				t.Errorf("want one cancel, of %s: %+v", loser, rec.cancels)
			}
			left := leftoversIn(t, root)
			if reachable && len(left) != 0 || !reachable && (len(left) != 1 || left[0].RunID != loser) {
				t.Errorf("noted: %+v", left)
			}
		})
	}
}

// --- what finishes after the replacement ---------------------------------------

// replaceMeanwhile puts run r-2 in the place of phaseID's run, as a --detach in
// another terminal would. It takes over the reports kept so far.
func replaceMeanwhile(t *testing.T, root, phaseID string) detachedRun {
	t.Helper()
	old := recordOf(t, root, phaseID)
	next := old
	next.RunID, next.RunDir, next.TreeDir, next.State = "r-2", ".dross-runs/r-2", "", "scheduled"
	if err := localstore.ReplaceDetachedRun(root, filepath.Dir(root), old.RunID, next); err != nil {
		t.Fatal(err)
	}
	return next
}

// wantReplacementKept fails unless next's record is as it was, and a sweep may have
// the runs in free and not the reports next keeps.
func wantReplacementKept(t *testing.T, root string, next detachedRun, free ...string) {
	t.Helper()
	if got := recordOf(t, root, next.Phase); !reflect.DeepEqual(got, next) {
		t.Errorf("the record is %+v, want the replacement's %+v", got, next)
	}
	left, err := localstore.SweepableLeftovers(root, filepath.Dir(root))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range left {
		ids = append(ids, l.RunID)
	}
	if !slices.Equal(ids, free) {
		t.Errorf("a sweep may have %v, want %v", ids, free)
	}
}

func TestLateCancelLeavesTheReplacement(t *testing.T) {
	for _, tc := range []struct {
		name string
		out  string
		err  error
		said string
		free []string
	}{
		{"already ended", "cancel: nothing to kill\n", nil, "nothing to kill", nil},
		{"unreachable", "", errUnreachable, "the host gave no answer", []string{"r-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := chdirDross(t)
			old := oldRun()
			old.Retained = &localstore.RetainedRun{Host: "third", Workdir: "/srv/k", RunDir: ".dross-runs/r-0"}
			rerecord(t, root, old)
			var next detachedRun
			calls := stubCleanup(t, func(hostCall) (string, error) {
				next = replaceMeanwhile(t, root, "p")
				return tc.out, tc.err
			})
			var err error
			errOut := captureStderr(t, func() { err = cancelDetached("p") })
			for _, want := range []string{"r-1 on anachryon", tc.said, "r-2 on anachryon", "left alone"} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("cancel = %v, want it to say %q", err, want)
				}
			}
			if warned := strings.Contains(errOut, "may still be on anachryon"); warned != (tc.err != nil) {
				t.Errorf("stderr: %q", errOut)
			}
			if len(*calls) != 1 {
				t.Errorf("%d scripts were sent, want r-1's cancel alone", len(*calls))
			}
			wantReplacementKept(t, root, next, tc.free...)
		})
	}
}

func TestLateCollectLeavesTheReplacement(t *testing.T) {
	const id = "collect"
	dir := collectRepo(t, id)
	root := filepath.Join(dir, RootDirName)
	old := oldRun()
	old.Phase, old.Retained = id, &localstore.RetainedRun{Host: "third", Workdir: "/srv/k", RunDir: ".dross-runs/r-0"}
	rerecord(t, root, old)
	var next detachedRun
	fetch := detachFetchReports // collectRepo restores it
	detachFetchReports = func(tg remote.Target, localRoot string, steps []mutation.PackageStep) error {
		next = replaceMeanwhile(t, root, id)
		return fetch(tg, localRoot, steps)
	}
	calls := stubCleanup(t, nil)
	errOut := captureStderr(t, func() { collectCapturing(t, id) })

	assertCollectArtefacts(t, dir, id)
	if !strings.Contains(errOut, "now has detached run r-2 on anachryon") {
		t.Errorf("the collect does not say that r-2 has taken over: %q", errOut)
	}
	if len(*calls) != 1 || (*calls)[0].script != dropScriptOf(t, "anachryon", "/srv/old", "r-1") {
		t.Errorf("want r-1's drop alone, got %+v", *calls)
	}
	wantReplacementKept(t, root, next)
}

// TestCollectReportsBothFailures: the board refuses, and a kept run with no host
// cannot be noted. The record has to stay, which takes an error of its own, but the
// exit code is still the one that says the verdict was written.
func TestCollectReportsBothFailures(t *testing.T) {
	const id = "collect"
	dir := collectRepo(t, id)
	root := filepath.Join(dir, RootDirName)
	old := oldRun()
	old.Phase, old.Retained = id, &localstore.RetainedRun{RunDir: ".dross-runs/r-0"}
	rerecord(t, root, old)
	countingBoard(t, failingBoard)
	var err error
	captureStdout(t, func() { err = collectDetached(id) })
	if ExitCode(err) != exitVerifyBoardFailed {
		t.Errorf("collect = %v, exit code %d, want %d", err, ExitCode(err), exitVerifyBoardFailed)
	}
	for _, want := range []string{"board", "note run r-0"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("collect = %v, want it to say %q", err, want)
		}
	}
	assertCollectArtefacts(t, dir, id)
	assertRecordKept(t, root, id)
}

// --- against a fake host, with the real scripts ----------------------------------

// hostDirs is where run id of a workdir on the fake host has its tree and its state.
func hostDirs(workdir, id string) (leg, runDir string) {
	return filepath.Join(filepath.Dir(workdir), ".dross-cache", filepath.Base(workdir)+".runs", id),
		filepath.Join(workdir, ".dross-runs", id)
}

// keptReport is where a replaced run's finished report is kept.
func keptReport(workdir, id string) string {
	_, runDir := hostDirs(workdir, id)
	return filepath.Join(runDir, "reports", "gremlins", "a.json")
}

// jobs makes the jobs dispatched from now on come to an end at once. A job that
// dies has one finished report and one cut short; another finishes with
// collectPayload. dead says which, when the job is started.
func (f *fakeRuns) jobs(dead *bool) {
	f.t.Helper()
	spawn := detachSpawn
	f.t.Cleanup(func() { detachSpawn = spawn })
	detachSpawn = func(tg remote.Target, _ string) (string, error) {
		id := tg.Lock.Holder.RunID
		leg, runDir := hostDirs(tg.Workdir, id)
		tree := filepath.Join(leg, "tree")
		files := finishedFiles
		if *dead {
			// A shell that has ended by the time its pid is read.
			pid, err := remote.ExecScript(f.tgt, "echo $$\n")
			if err != nil {
				f.t.Fatal(err)
			}
			files = map[string]string{"state": "running", "pid": pid, "self": pid, "packages": "0 yes ./a\n"}
			reports := filepath.Join(tree, "reports", "gremlins")
			mustWrite(f.t, filepath.Join(reports, "a.json"), "the report of "+id)
			mustWrite(f.t, filepath.Join(reports, "a.exit"), "0\n")
			mustWrite(f.t, filepath.Join(reports, "b.json"), "cut sh")
		} else {
			mustWrite(f.t, mutation.GremlinsReportPath(tree, "."), collectPayload)
		}
		for name, body := range files {
			mustWrite(f.t, filepath.Join(runDir, name), body)
		}
		return "", nil
	}
}

func (f *fakeRuns) redispatch(root, phaseID, workdir string) detachedRun {
	f.t.Helper()
	tgt := remote.Target{Host: f.tgt.Host, Workdir: workdir}
	if err := dispatchDetached(root, "x", phaseID, detachStepsFixture(), &tgt, time.Time{}); err != nil {
		f.t.Fatalf("dispatch: %v", err)
	}
	return recordOf(f.t, root, phaseID)
}

func needProc(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/proc/1"); err != nil {
		t.Skip("no /proc on this machine, so no process can be judged")
	}
}

// TestOnlyTheLastDeadRunsReportsAreKept: two runs die one after the other, and a
// third replaces the second, in the same workdir or in another, which stands for
// another host. Nobody but the third's record knows of the reports then.
func TestOnlyTheLastDeadRunsReportsAreKept(t *testing.T) {
	needProc(t)
	const id = "collect"
	for _, other := range []bool{false, true} {
		for _, verb := range []string{"collect", "cancel"} {
			t.Run(fmt.Sprintf("other workdir=%v/%s", other, verb), func(t *testing.T) {
				f := newFakeRuns(t)
				root := collectRepoOnHost(t, id)
				if _, err := localstore.ClearDetachedRun(root, filepath.Dir(root), id); err != nil {
					t.Fatal(err)
				}
				dead := true
				f.jobs(&dead)
				home, third := f.tgt.Workdir, f.tgt.Workdir
				if other {
					third = filepath.Join(filepath.Dir(home), "elsewhere")
					mustWrite(t, filepath.Join(third, "a.go"), "package shared\n")
				}

				one := f.redispatch(root, id, home)
				two := f.redispatch(root, id, home)
				oneLeg, oneDir := hostDirs(home, one.RunID)
				twoLeg, twoDir := hostDirs(home, two.RunID)
				if got := mustRead(t, keptReport(home, one.RunID)); got != "the report of "+one.RunID {
					t.Errorf("the first run's report is kept as %q", got)
				}
				f.wantGone(oneLeg, filepath.Join(oneDir, "reports", "gremlins", "b.json"))
				// A note for the first run, as a dispatch killed after recording it
				// leaves. Its tree went without it, and no sweep is offered the rest.
				if err := noteLeftovers(root, hostDirsOf(one)); err != nil {
					t.Fatal(err)
				}
				if free, err := localstore.SweepableLeftovers(root, filepath.Dir(root)); err != nil || len(free) != 0 {
					t.Errorf("a sweep may have %+v (%v), whose reports are kept", free, err)
				}

				dead = false
				three := f.redispatch(root, id, third)
				if want := (&localstore.RetainedRun{Host: f.tgt.Host, Workdir: home, RunDir: two.RunDir}); !reflect.DeepEqual(three.Retained, want) {
					t.Errorf("the third run's record keeps %+v, want %+v", three.Retained, want)
				}
				if got := mustRead(t, keptReport(home, two.RunID)); got != "the report of "+two.RunID {
					t.Errorf("the second run's report is kept as %q", got)
				}
				f.wantGone(oneLeg, oneDir, twoLeg)
				threeLeg, threeDir := hostDirs(third, three.RunID)
				f.wantThere(threeLeg, threeDir)
				wantLeftovers(t, root)

				if verb == "collect" {
					collectCapturing(t, id)
				} else if err := cancelDetached(id); err != nil {
					t.Fatal(err)
				}
				f.wantGone(twoDir, threeLeg, threeDir)
				f.wantThere(filepath.Join(home, "a.go"))
				assertRunCleared(t, root, id)
				wantLeftovers(t, root)
			})
		}
	}
}

// TestDeadRunsReportsOutliveAFailedReplacement: the failed dispatch's prepare has
// swept the dead run's tree by then, which moves its reports and loses none.
func TestDeadRunsReportsOutliveAFailedReplacement(t *testing.T) {
	needProc(t)
	f := newFakeRuns(t)
	root := chdirDross(t)
	dead := true
	f.jobs(&dead)
	f.redispatch(root, "p", f.tgt.Workdir)
	two := f.redispatch(root, "p", f.tgt.Workdir)
	push := detachSync
	t.Cleanup(func() { detachSync = push })
	detachSync = func(remote.Target, string) error { return errUnreachable }
	tgt := f.tgt
	if err := dispatchDetached(root, "x", "p", detachStepsFixture(), &tgt, time.Time{}); !errors.Is(err, remote.ErrTransport) {
		t.Fatalf("dispatch = %v, want the lost connection", err)
	}
	if got := recordOf(t, root, "p"); !reflect.DeepEqual(got, two) {
		t.Errorf("the record is %+v, want the second run's %+v", got, two)
	}
	for _, id := range []string{two.RunID, filepath.Base(two.Retained.RunDir)} {
		if got := mustRead(t, keptReport(f.tgt.Workdir, id)); got != "the report of "+id {
			t.Errorf("the report of %s reads %q", id, got)
		}
	}
}

// failed puts phase id's run r-1 on the host as one that ended with these exit code
// and package lines. Its tree holds package a's report and an exit code for b
// alone. It keeps the reports of r-0, which died before it.
func (f *fakeRuns) failed(root, id, exit, packages string) detachedRun {
	f.t.Helper()
	rec := f.run(id, "r-1", true, map[string]string{"state": "finished", "exit": exit, "packages": packages, "log": "the log of r-1\n"})
	reports := filepath.Join(rec.TreeDir, "reports", "gremlins")
	mustWrite(f.t, filepath.Join(reports, "a.json"), "the report of r-1")
	mustWrite(f.t, filepath.Join(reports, "a.exit"), "0\n")
	mustWrite(f.t, filepath.Join(reports, "b.exit"), "2\n")
	rec.Retained = &localstore.RetainedRun{Host: f.tgt.Host, Workdir: f.tgt.Workdir, RunDir: ".dross-runs/r-0"}
	mustWrite(f.t, keptReport(f.tgt.Workdir, "r-0"), "the report of r-0")
	rerecord(f.t, root, rec)
	return rec
}

// TestAFailedRunsResultsAreKept until the phase collects or cancels the run that
// replaced it. Another phase's dispatch to the same workdir sweeps in between.
func TestAFailedRunsResultsAreKept(t *testing.T) {
	const id = "collect"
	for _, tc := range []struct {
		name, exit, packages string
	}{
		{"failed package", "0\n", "0 yes ./a\n2 no ./b\n"},
		{"failed, empty", "1\n", ""},
		{"cut short", "137\n", "0 yes ./a\n"},
	} {
		for _, verb := range []string{"collect", "cancel"} {
			t.Run(tc.name+"/"+verb, func(t *testing.T) {
				f := newFakeRuns(t)
				root := collectRepoOnHost(t, id)
				old := f.failed(root, id, tc.exit, tc.packages)
				dead := false
				f.jobs(&dead)

				next := f.redispatch(root, id, f.tgt.Workdir)
				if want := (&localstore.RetainedRun{Host: old.Host, Workdir: old.Workdir, RunDir: old.RunDir}); !reflect.DeepEqual(next.Retained, want) {
					t.Errorf("the new record keeps %+v, want %+v", next.Retained, want)
				}
				f.wantGone(f.leg("r-1"), f.runDir("r-0"))
				wantLeftovers(t, root)

				// A note for r-1, as a dispatch killed after recording it leaves.
				if err := noteLeftovers(root, hostDirsOf(old)[:1]); err != nil {
					t.Fatal(err)
				}
				f.redispatch(root, "other", f.tgt.Workdir)
				if got := mustRead(t, keptReport(f.tgt.Workdir, "r-1")); got != "the report of r-1" {
					t.Errorf("r-1's report is kept as %q", got)
				}
				if got := mustRead(t, filepath.Join(f.runDir("r-1"), "log")); got != "the log of r-1\n" {
					t.Errorf("r-1's log is kept as %q", got)
				}

				if verb == "collect" {
					collectCapturing(t, id)
				} else if err := cancelDetached(id); err != nil {
					t.Fatal(err)
				}
				f.wantGone(f.runDir("r-1"), f.runDir(next.RunID), f.leg(next.RunID))
				assertRunCleared(t, root, id)
				wantLeftovers(t, root)
			})
		}
	}
}

// TestAFailedRunThatCannotBeKept: its reports have nowhere to go. The dispatch
// stands, and the run is on record for its tree to go with it later.
func TestAFailedRunThatCannotBeKept(t *testing.T) {
	f := newFakeRuns(t)
	root := chdirDross(t)
	old := f.failed(root, "p", "0\n", "0 yes ./a\n2 no ./b\n")
	mustWrite(t, filepath.Join(f.runDir("r-1"), "reports"), "in the way")
	dead := false
	f.jobs(&dead)

	var next detachedRun
	errOut := captureStderr(t, func() { next = f.redispatch(root, "p", f.tgt.Workdir) })
	for _, want := range []string{"warning: the sources of run r-1", "could not keep the reports of run r-1"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr does not say %q:\n%s", want, errOut)
		}
	}
	if next.Retained == nil || next.Retained.RunDir != old.RunDir {
		t.Errorf("the new record keeps %+v, want r-1", next.Retained)
	}
	f.wantThere(filepath.Join(old.TreeDir, "reports", "gremlins", "a.json"))
	if err := cancelDetached("p"); err != nil {
		t.Fatal(err)
	}
	f.wantGone(f.leg("r-1"), f.runDir("r-1"))
}

// TestAFailedRunOutlivesAFailedReplacement, with the prepare's real sweep having
// passed over it.
func TestAFailedRunOutlivesAFailedReplacement(t *testing.T) {
	f := newFakeRuns(t)
	root := chdirDross(t)
	f.failed(root, "p", "0\n", "0 yes ./a\n2 no ./b\n")
	old := recordOf(t, root, "p")
	push := detachSync
	t.Cleanup(func() { detachSync = push })
	detachSync = func(remote.Target, string) error { return errUnreachable }
	tgt := f.tgt
	if err := dispatchDetached(root, "x", "p", detachStepsFixture(), &tgt, time.Time{}); !errors.Is(err, remote.ErrTransport) {
		t.Fatalf("dispatch = %v, want the lost connection", err)
	}
	if got := recordOf(t, root, "p"); !reflect.DeepEqual(got, old) {
		t.Errorf("the record is %+v, want %+v", got, old)
	}
	reports := filepath.Join(old.TreeDir, "reports", "gremlins")
	f.wantThere(filepath.Join(old.TreeDir, "a.go"), filepath.Join(reports, "a.json"), filepath.Join(reports, "b.exit"),
		filepath.Join(f.runDir("r-1"), "log"), keptReport(f.tgt.Workdir, "r-0"))
	f.wantGone(filepath.Join(f.runDir("r-1"), "reports"))
	// The run that never started may be noted. r-1 and r-0 are still on record.
	for _, l := range leftoversIn(t, root) {
		if l.RunID == "r-1" || l.RunID == "r-0" {
			t.Errorf("%s is noted for cleanup: %+v", l.RunID, l)
		}
	}
}

// TestReplacingAnEndedRunSparesKeptReports: a run that a collect refused leaves
// nothing, and the run before it is still the phase's most recent with results.
func TestReplacingAnEndedRunSparesKeptReports(t *testing.T) {
	f := newFakeRuns(t)
	root := chdirDross(t)
	old := f.failed(root, "p", "0\n", "0 no ./a\n")
	old.State = stateUncollectable
	rerecord(t, root, old)
	dead := false
	f.jobs(&dead)

	next := f.redispatch(root, "p", f.tgt.Workdir)
	f.wantGone(f.leg("r-1"), f.runDir("r-1"))
	f.wantThere(f.leg(next.RunID), f.runDir(next.RunID))
	if got := mustRead(t, keptReport(f.tgt.Workdir, "r-0")); got != "the report of r-0" || !reflect.DeepEqual(next.Retained, old.Retained) {
		t.Errorf("the kept report reads %q, and the record names %+v", got, next.Retained)
	}
	wantLeftovers(t, root)
}

// --- the source ------------------------------------------------------------------

// TestCleanupCommentsSayWhatHolds: both were wrong once, and each is what a reader
// goes by: what a run's exit code proves, and who removes a leftover.
func TestCleanupCommentsSayWhatHolds(t *testing.T) {
	dir := filepath.Join(repoRootFromTest(t), "internal", "cmd")
	parse := func(name string) *ast.File {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	want := func(where, text string, phrases ...string) {
		text = strings.Join(strings.Fields(text), " ")
		for _, p := range phrases {
			if !strings.Contains(text, p) {
				t.Errorf("%s does not say %q:\n%s", where, p, text)
			}
		}
	}
	var judge string
	for _, d := range parse("verify_outcome.go").Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "judgeEnded" {
			judge = fn.Doc.Text()
		}
	}
	want("judgeEnded's comment", judge, "not the last package's", "the sequence reached its end")
	cleanup := parse("verify_cleanup.go")
	var header string
	for _, c := range cleanup.Comments {
		if c.End() < cleanup.Decls[0].Pos() {
			header += c.Text()
		}
	}
	want("verify_cleanup.go's header", header, "the next leg on that host", "a detached dispatch")
}
