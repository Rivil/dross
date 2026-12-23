package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// stubCancel answers every teardown with a killed run, or with err and nothing
// said when err is set, and records what was sent where.
func stubCancel(t *testing.T, err error) *[]hostCall {
	t.Helper()
	return stubCleanup(t, func(hostCall) (string, error) {
		if err != nil {
			return "", err
		}
		return "cancel: killed\n", nil
	})
}

// TestStatusNamesEveryDispatchedRun is c-3's read half: a run is never lost by
// forgetting an id, because the phase is the identity and status prints it.
func TestStatusNamesEveryDispatchedRun(t *testing.T) {
	root := chdirDross(t)
	repoDir := filepath.Dir(root)
	for _, r := range []detachedRun{
		{Phase: "remote-run-detach", RunID: "r-1", Host: "helicon", Workdir: "/srv/x",
			RunDir: ".dross-runs/r-1", DispatchedAt: time.Now().UTC(), State: "running"},
		{Phase: "lane-host-affinity", RunID: "r-2", Host: "anachryon", Workdir: "/srv/y",
			RunDir: ".dross-runs/r-2", DispatchedAt: time.Now().UTC(), State: "running"},
	} {
		if err := recordDetachedRun(root, repoDir, r); err != nil {
			t.Fatal(err)
		}
	}
	stubStatus(t, remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive}, nil)

	out := captureStdout(t, func() {
		if err := printDetachedStatus(); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
	for _, want := range []string{"remote-run-detach", "r-1", "helicon", "lane-host-affinity", "r-2", "anachryon"} {
		if !strings.Contains(out, want) {
			t.Errorf("status does not name %q:\n%s", want, out)
		}
	}
}

// TestStatusSaysWhenThereAreNone: an empty listing must say so rather than
// printing nothing, which is indistinguishable from the command failing.
func TestStatusSaysWhenThereAreNone(t *testing.T) {
	chdirDross(t)
	out := captureStdout(t, func() {
		if err := printDetachedStatus(); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
	if !strings.Contains(out, "no detached runs") {
		t.Errorf("an empty listing printed nothing useful:\n%s", out)
	}
}

// TestStatusLabelsARecordedStateAsRecorded is the honesty rule.
//
// When the host does not answer, the recorded state is a dispatch-time guess,
// not an observation. Printing it unqualified would tell a user their run is
// "running" on the strength of a value written before it started — which is
// exactly the case where they most need to know nobody has checked.
func TestStatusLabelsARecordedStateAsRecorded(t *testing.T) {
	root := chdirDross(t)
	if err := recordDetachedRun(root, filepath.Dir(root), detachedRun{
		Phase: "remote-run-detach", RunID: "r-1", Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-1", DispatchedAt: time.Now().UTC(), State: "running",
	}); err != nil {
		t.Fatal(err)
	}
	stubStatus(t, remote.RunStatus{}, errors.New("no route to host"))

	out := captureStdout(t, func() {
		if err := printDetachedStatus(); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
	if !strings.Contains(out, "recorded") || !strings.Contains(out, "did not answer") {
		t.Errorf("an unverified state was printed as though it were observed:\n%s", out)
	}
}

// TestStatusPointsAFinishedRunAtTheCollectVerb: a finished run that nobody
// collects is a leg already paid for and thrown away.
func TestStatusPointsAFinishedRunAtTheCollectVerb(t *testing.T) {
	root := chdirDross(t)
	if err := recordDetachedRun(root, filepath.Dir(root), detachedRun{
		Phase: "remote-run-detach", RunID: "r-1", Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-1", DispatchedAt: time.Now().UTC(), State: "running",
	}); err != nil {
		t.Fatal(err)
	}
	stubStatus(t, remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 0}, nil)

	out := captureStdout(t, func() {
		if err := printDetachedStatus(); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
	if !strings.Contains(out, "finished") {
		t.Errorf("a finished run is not reported as finished:\n%s", out)
	}
	if !strings.Contains(out, "dross verify results remote-run-detach") {
		t.Errorf("status does not say how to collect it:\n%s", out)
	}
}

// TestCancelClearsTheRecord is what unblocks a re-dispatch. A cancel that tore
// the run down on the host but left the record would leave the phase refusing
// every future --detach, with nothing running to justify it.
func TestCancelClearsTheRecord(t *testing.T) {
	root := chdirDross(t)
	repoDir := filepath.Dir(root)
	if err := recordDetachedRun(root, repoDir, detachedRun{
		Phase: "remote-run-detach", RunID: "r-1", Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-1", DispatchedAt: time.Now().UTC(), State: "running",
	}); err != nil {
		t.Fatal(err)
	}
	stubCancel(t, nil)

	if err := cancelDetached("remote-run-detach"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	got, err := findDetachedRun(root, repoDir, "remote-run-detach")
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Errorf("the record survived the cancel: %+v", got)
	}
}

// TestCancelReachesTheHostThatHoldsTheRun: cancelling on whichever host is
// preferred today would report a run stopped while the real one kept running.
func TestCancelReachesTheHostThatHoldsTheRun(t *testing.T) {
	root := chdirDross(t)
	if err := recordDetachedRun(root, filepath.Dir(root), detachedRun{
		Phase: "remote-run-detach", RunID: "r-1", Host: "anachryon", Workdir: "/srv/y",
		RunDir: ".dross-runs/r-1", DispatchedAt: time.Now().UTC(), State: "running",
	}); err != nil {
		t.Fatal(err)
	}
	l, err := loadLocal(localPath(root))
	if err != nil {
		t.Fatal(err)
	}
	l.RemoteHost, l.RemoteWorkdir = "helicon", "/srv/x"
	if err := l.save(localPath(root)); err != nil {
		t.Fatal(err)
	}
	calls := stubCancel(t, nil)

	if err := cancelDetached("remote-run-detach"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("want exactly one teardown, got %d", len(*calls))
	}
	if c := (*calls)[0].target; c.Host != "anachryon" || c.Workdir != "/srv/y" {
		t.Errorf("cancelled on %s:%s, but the run is on anachryon:/srv/y", c.Host, c.Workdir)
	}
}

// TestCancelOfAnUnknownPhaseIsAnError: a mistyped phase id must not report a
// cancellation that never happened while the real run keeps burning the host's
// night.
func TestCancelOfAnUnknownPhaseIsAnError(t *testing.T) {
	chdirDross(t)
	calls := stubCancel(t, nil)

	err := cancelDetached("no-such-phase")
	if err == nil {
		t.Fatal("cancelling a phase with no run reported success")
	}
	if !strings.Contains(err.Error(), "no-such-phase") {
		t.Errorf("the error does not name the phase: %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("an unknown phase still reached a host: %+v", *calls)
	}
}

// TestCancelAgainstAnUnreachableHostStillClearsButSaysSo is the honest middle
// case. Keeping the record would block a re-dispatch over a host that may
// simply be down; dropping it silently would hide that something may still be
// running there. Both facts are reported.
func TestCancelAgainstAnUnreachableHostStillClearsButSaysSo(t *testing.T) {
	root := chdirDross(t)
	repoDir := filepath.Dir(root)
	if err := recordDetachedRun(root, repoDir, detachedRun{
		Phase: "remote-run-detach", RunID: "r-1", Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-1", DispatchedAt: time.Now().UTC(), State: "running",
	}); err != nil {
		t.Fatal(err)
	}
	stubCancel(t, errors.New("no route to host"))

	err := cancelDetached("remote-run-detach")
	if err == nil {
		t.Fatal("an unreachable teardown reported clean success")
	}
	if !strings.Contains(err.Error(), "may still be running") {
		t.Errorf("the warning does not say the run may survive: %v", err)
	}
	got, ferr := findDetachedRun(root, repoDir, "remote-run-detach")
	if ferr != nil {
		t.Fatal(ferr)
	}
	if got != nil {
		t.Error("the record was kept, which blocks a re-dispatch over a host that is merely down")
	}
}

// TestCancelSendsTheCancelLineToTheHost: what reaches the host is the script
// that checks whose process it is about to signal, built from the record's own
// run directory and tree.
func TestCancelSendsTheCancelLineToTheHost(t *testing.T) {
	const tree = "/srv/.dross-cache/x.runs/r-1/tree"
	for name, treeDir := range map[string]string{"own tree": tree, "shared workdir": ""} {
		t.Run(name, func(t *testing.T) {
			root := chdirDross(t)
			if err := recordDetachedRun(root, filepath.Dir(root), detachedRun{
				Phase: "p", RunID: "r-1", Host: "helicon", Workdir: "/srv/x", RunDir: ".dross-runs/r-1",
				TreeDir: treeDir, DispatchedAt: time.Now().UTC(), State: "running",
			}); err != nil {
				t.Fatal(err)
			}
			calls := stubCancel(t, nil)
			captureStdout(t, func() {
				if err := cancelDetached("p"); err != nil {
					t.Fatalf("cancel: %v", err)
				}
			})
			want, err := remote.CancelScript(remote.Target{Host: "helicon", Workdir: "/srv/x"}, ".dross-runs/r-1", treeDir)
			if err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 || (*calls)[0].script != want {
				t.Errorf("sent %d scripts, want exactly CancelScript's: %+v", len(*calls), *calls)
			}
		})
	}
}

// --- what a scheduled run waits on (c-3, detached) ----------------------------

// statusFixture records one run and returns the root. at is the --at
// instant, zero for none.
func statusFixture(t *testing.T, at time.Time) string {
	t.Helper()
	root := chdirDross(t)
	if err := recordDetachedRun(root, filepath.Dir(root), detachedRun{
		Phase: "detachcmd", RunID: "r-mine", Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-mine", DispatchedAt: time.Now().UTC(),
		ScheduledFor: at, State: "scheduled",
	}); err != nil {
		t.Fatal(err)
	}
	return root
}

func otherHolder() remote.Holder {
	return remote.Holder{Project: "proj-b", Phase: "phase-x", RunID: "r-other", PID: 99, User: "u",
		Since: time.Date(2026, 9, 21, 9, 0, 0, 0, time.UTC)}
}

func statusOut(t *testing.T) string {
	t.Helper()
	return captureStdout(t, func() {
		if err := printDetachedStatus(); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
}

// TestStatusNamesWhatAScheduledRunWaitsOn: a run that reads as scheduled
// with no --at is waiting on the host, and the listing says on whom.
func TestStatusNamesWhatAScheduledRunWaitsOn(t *testing.T) {
	statusFixture(t, time.Time{})
	stubStatus(t, remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive, HasLock: true,
		Lock: remote.LockStatus{Held: true, Holder: otherHolder()}}, nil)
	out := statusOut(t)
	if !strings.Contains(out, "state    scheduled\n  waiting on proj-b/phase-x run r-other (pid 99) since 2026-09-21T09:00:00Z") {
		t.Errorf("status does not name the holder after the state:\n%s", out)
	}
}

// TestScheduledByOwnRunIDIsNotWaiting: the lock held by this run is the job
// racing its own state write, not a wait.
func TestScheduledByOwnRunIDIsNotWaiting(t *testing.T) {
	statusFixture(t, time.Time{})
	mine := otherHolder()
	mine.RunID = "r-mine"
	stubStatus(t, remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive, HasLock: true,
		Lock: remote.LockStatus{Held: true, Holder: mine}}, nil)
	out := statusOut(t)
	if strings.Contains(out, "waiting on") {
		t.Errorf("a run holding its own lock reads as waiting:\n%s", out)
	}
	if !strings.Contains(out, "state    scheduled") {
		t.Errorf("state line missing:\n%s", out)
	}
}

// TestAtScheduledRunKeepsItsReason: a future --at is the reason, and the
// existing line says it — one reason per line, no holder beside it.
func TestAtScheduledRunKeepsItsReason(t *testing.T) {
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	statusFixture(t, at)
	stubStatus(t, remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive, HasLock: true,
		Lock: remote.LockStatus{Held: true, Holder: otherHolder()}}, nil)
	out := statusOut(t)
	if !strings.Contains(out, "scheduled for "+at.Format(time.RFC3339)+" (host clock)") {
		t.Errorf("the --at line is gone:\n%s", out)
	}
	if strings.Contains(out, "waiting on") {
		t.Errorf("a run waiting for its --at also names a holder:\n%s", out)
	}
}

// TestRunningRunPrintsNoHolder: state wins — a running run holds the lock
// itself, and lock lines beside it are not a reason.
func TestRunningRunPrintsNoHolder(t *testing.T) {
	statusFixture(t, time.Time{})
	stubStatus(t, remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive, HasLock: true,
		Lock: remote.LockStatus{Held: true, Holder: otherHolder()}}, nil)
	out := statusOut(t)
	if strings.Contains(out, "waiting on") || strings.Contains(out, "r-other") {
		t.Errorf("a running run printed a holder:\n%s", out)
	}
	if !strings.Contains(out, "state    running") {
		t.Errorf("state line missing:\n%s", out)
	}
}

// TestScheduledWithFreeLockSaysNotStarted: nothing holds the host and the job
// has not moved yet — say so, rather than nothing.
func TestScheduledWithFreeLockSaysNotStarted(t *testing.T) {
	statusFixture(t, time.Time{})
	stubStatus(t, remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive, HasLock: true,
		Lock: remote.LockStatus{Held: false}}, nil)
	out := statusOut(t)
	if !strings.Contains(out, "state    scheduled\n  not started yet") {
		t.Errorf("a scheduled run with a free lock does not say not started yet:\n%s", out)
	}
}

// TestEmptyRecordIsNamedAsSuch: held, holder not yet written — a fact, not a
// blank.
func TestEmptyRecordIsNamedAsSuch(t *testing.T) {
	statusFixture(t, time.Time{})
	stubStatus(t, remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive, HasLock: true,
		Lock: remote.LockStatus{Held: true}}, nil)
	out := statusOut(t)
	if !strings.Contains(out, "waiting on the host lock (holder not yet recorded)") {
		t.Errorf("an empty record is not named as such:\n%s", out)
	}
}

// TestLockReadErrorKeepsStatusUseful: lock lines absent from the probe
// (ParseStatus tolerates it) leaves the state readable and the reason
// honestly unknown, rather than failing the listing.
func TestLockReadErrorKeepsStatusUseful(t *testing.T) {
	statusFixture(t, time.Time{})
	stubStatus(t, remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive}, nil)
	out := statusOut(t)
	if !strings.Contains(out, "state    scheduled") || !strings.Contains(out, "(could not read the host lock)") {
		t.Errorf("an unreadable lock did not keep the listing useful:\n%s", out)
	}
}

// --- elapsed beside the ETA stated at dispatch (c-7) ---------------------------

// etaBasis is the basis a fixture's record carries, distinct enough that
// finding it in the output proves it came from the record.
const etaBasis = "helicon, per-package history, 3 prior runs"

// stubStatusNow pins the laptop clock status reads.
func stubStatusNow(t *testing.T, now time.Time) {
	t.Helper()
	orig := statusNow
	t.Cleanup(func() { statusNow = orig })
	statusNow = func() time.Time { return now }
}

// etaFixture records one run dispatched at dispatched, stating an ETA of
// etaMinutes with basis (zero / "" for none), and returns the root.
func etaFixture(t *testing.T, dispatched time.Time, etaMinutes int, basis string) string {
	t.Helper()
	root := chdirDross(t)
	if err := recordDetachedRun(root, filepath.Dir(root), detachedRun{
		Phase: "verify-eta", RunID: "r-eta", Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-eta", DispatchedAt: dispatched, State: "scheduled",
		ETAMinutes: etaMinutes, ETABasis: basis, Workers: 4,
	}); err != nil {
		t.Fatal(err)
	}
	return root
}

// TestVerifyStatusETAElapsedIsHostClockOnly: elapsed is host now − host
// started. The dispatch two hours ago is not in it (the run queued for the
// lock), and nor is the laptop's clock, which here disagrees with the host's
// by days — any mix of the two would print something other than 47m.
func TestVerifyStatusETAElapsedIsHostClockOnly(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	etaFixture(t, laptop.Add(-2*time.Hour), 100, etaBasis)
	host := time.Date(2026, 11, 20, 3, 0, 0, 0, time.UTC)
	stubStatus(t, remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive,
		Started: host.Add(-47 * time.Minute), Now: host}, nil)

	out := statusOut(t)
	want := "state    running\n  elapsed 47m of ETA ~1h40m (" + etaBasis + ", stated at dispatch)\n"
	if !strings.Contains(out, want) {
		t.Errorf("status does not set host elapsed beside the stated ETA; want %q in:\n%s", want, out)
	}
	if strings.Contains(out, "past ETA") || strings.Contains(out, "since dispatch") {
		t.Errorf("a run inside its ETA, with a host stamp, read as late or fell back:\n%s", out)
	}
}

// TestVerifyStatusETAPastIsSaid: a run beyond its stated figure says so,
// rather than printing "2h of ~1h40m" for the reader to subtract.
func TestVerifyStatusETAPastIsSaid(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	etaFixture(t, laptop.Add(-3*time.Hour), 100, etaBasis)
	host := time.Date(2026, 11, 27, 12, 0, 30, 0, time.UTC)
	stubStatus(t, remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive,
		Started: host.Add(-2 * time.Hour), Now: host}, nil)

	out := statusOut(t)
	if !strings.Contains(out, "elapsed 2h, past ETA ~1h40m ("+etaBasis+", stated at dispatch)") {
		t.Errorf("a run beyond its ETA does not say it is past it:\n%s", out)
	}
	if strings.Contains(out, " of ETA") {
		t.Errorf("a late run also reads as inside its ETA:\n%s", out)
	}
}

// TestVerifyStatusETAScheduledHasNoElapsed: a run still waiting — on the lock
// or an --at — has not started, so it has no elapsed time however long ago it
// was dispatched, and cannot be past its ETA.
func TestVerifyStatusETAScheduledHasNoElapsed(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	etaFixture(t, laptop.Add(-10*time.Hour), 100, etaBasis)
	stubStatus(t, remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive, HasLock: true,
		Lock: remote.LockStatus{Held: true, Holder: otherHolder()}, Now: laptop}, nil)

	out := statusOut(t)
	if !strings.Contains(out, "  ETA ~1h40m ("+etaBasis+", stated at dispatch)\n") {
		t.Errorf("a scheduled run does not carry its stated ETA:\n%s", out)
	}
	if strings.Contains(out, "elapsed") || strings.Contains(out, "past ETA") {
		t.Errorf("a run that has not started printed elapsed time:\n%s", out)
	}
}

// TestVerifyStatusETAFallsBackToDispatch: a run whose host wrote no started
// stamp (a job from before it existed) is timed from the dispatch on this
// machine's clock and labelled so. That figure includes any lock wait, so it
// is never called past the ETA.
func TestVerifyStatusETAFallsBackToDispatch(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	etaFixture(t, laptop.Add(-47*time.Minute), 100, etaBasis)
	stubStatus(t, remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive}, nil)

	out := statusOut(t)
	if !strings.Contains(out, "  elapsed 47m since dispatch, ETA ~1h40m ("+etaBasis+", stated at dispatch)\n") {
		t.Errorf("a run with no host stamp is not timed from dispatch:\n%s", out)
	}

	etaFixture(t, laptop.Add(-2*time.Hour), 100, etaBasis)
	out = statusOut(t)
	if !strings.Contains(out, "elapsed 2h since dispatch") {
		t.Errorf("the fallback did not track the dispatch time:\n%s", out)
	}
	if strings.Contains(out, "past ETA") {
		t.Errorf("a dispatch-timed figure, which includes the lock wait, was judged late:\n%s", out)
	}
}

// TestVerifyStatusETAUnreachableHostKeepsTheRecordedETA: the ETA is the
// record's, so it is printed with the host down; elapsed needs the host's
// clock, so it is not.
func TestVerifyStatusETAUnreachableHostKeepsTheRecordedETA(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	etaFixture(t, laptop.Add(-47*time.Minute), 100, etaBasis)
	stubStatus(t, remote.RunStatus{}, errors.New("no route to host"))

	out := statusOut(t)
	want := "(recorded — helicon did not answer)\n  ETA ~1h40m (" + etaBasis + ", stated at dispatch)\n"
	if !strings.Contains(out, want) {
		t.Errorf("an unreachable host lost the recorded ETA; want %q in:\n%s", want, out)
	}
	if strings.Contains(out, "elapsed") {
		t.Errorf("elapsed was printed without the host's clock:\n%s", out)
	}
}

// TestVerifyStatusETAPrePhaseRecord: a record written before the estimate
// existed has no eta keys at all. It lists without panicking and says no ETA
// was stated — not "first run", which would claim a reason nobody recorded.
func TestVerifyStatusETAPrePhaseRecord(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	root := chdirDross(t)
	if err := os.WriteFile(filepath.Join(root, LocalFile), []byte(`[[detached_run]]
  phase = "remote-run-detach"
  run_id = "r-20260830-2201"
  host = "helicon"
  workdir = "/srv/x"
  run_dir = ".dross-runs/r-20260830-2201"
  dispatched_at = 2026-11-27T11:13:00Z
  state = "scheduled"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	stubStatus(t, remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive}, nil)

	out := statusOut(t)
	if !strings.Contains(out, "  elapsed 47m since dispatch; no ETA was stated at dispatch\n") {
		t.Errorf("a pre-estimate record does not say no ETA was stated:\n%s", out)
	}
	if strings.Contains(out, "first run") || strings.Contains(out, "ETA ~") {
		t.Errorf("a pre-estimate record invented an estimate or a reason:\n%s", out)
	}
}

// TestVerifyStatusETAFirstRunNamesItsReason: a dispatch that stated no ETA
// because the host had no history kept the reason, and status repeats it.
func TestVerifyStatusETAFirstRunNamesItsReason(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	etaFixture(t, laptop.Add(-time.Hour), 0, "first run on helicon")
	stubStatus(t, remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive, HasLock: true,
		Lock: remote.LockStatus{Held: false}}, nil)

	out := statusOut(t)
	if !strings.Contains(out, "  no ETA (first run on helicon)\n") {
		t.Errorf("a first-run record does not name why it has no ETA:\n%s", out)
	}
	if strings.Contains(out, "ETA ~") {
		t.Errorf("a first-run record printed a figure:\n%s", out)
	}
}

// TestVerifyStatusETAFinishedRunHasNone: once the run has an exit code there
// is nothing left to plan around; the line is the collect hint alone.
func TestVerifyStatusETAFinishedRunHasNone(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	etaFixture(t, laptop.Add(-3*time.Hour), 100, etaBasis)
	stubStatus(t, remote.RunStatus{DirExists: true, State: "finished", HasExit: true,
		Started: laptop.Add(-2 * time.Hour), Now: laptop}, nil)

	out := statusOut(t)
	if !strings.Contains(out, "dross verify results verify-eta") {
		t.Fatalf("the finished run was not listed:\n%s", out)
	}
	if strings.Contains(out, "ETA") || strings.Contains(out, "elapsed") {
		t.Errorf("a finished run printed an ETA line:\n%s", out)
	}
}

// TestVerifyStatusETAOnlyRunningOrScheduledStatesIt: a state that is neither
// running nor scheduled, with no exit code beside it — a run directory read
// while it was being removed — is not a run anyone plans around, so it prints
// no stated ETA, and nothing confirms what became of it. A scheduled run, the
// one still waiting to start, keeps it.
func TestVerifyStatusETAOnlyRunningOrScheduledStatesIt(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	for _, state := range []string{"finished", ""} {
		etaFixture(t, laptop.Add(-time.Hour), 100, etaBasis)
		stubStatus(t, remote.RunStatus{DirExists: true, State: state, Now: laptop}, nil)

		out := statusOut(t)
		if !strings.Contains(out, "state    can't be confirmed") {
			t.Fatalf("state %q was not listed as unconfirmed:\n%s", state, out)
		}
		if strings.Contains(out, "ETA") || strings.Contains(out, "elapsed") {
			t.Errorf("state %q printed the dispatch ETA:\n%s", state, out)
		}
	}

	etaFixture(t, laptop.Add(-time.Hour), 100, etaBasis)
	stubStatus(t, remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive, Now: laptop}, nil)
	out := statusOut(t)
	if !strings.Contains(out, "  ETA ~1h40m ("+etaBasis+", stated at dispatch)\n") {
		t.Errorf("a scheduled run lost its stated ETA:\n%s", out)
	}
}

// --- what the run has come to (c-3, c-7, c-10, c-11) ---------------------------

// threePackages is a run that went through three packages, the last two of
// which failed before writing a report.
func threePackages() []remote.PackageResult {
	return []remote.PackageResult{
		{Code: 0, Reported: true, Name: "./internal/verify"},
		{Code: 1, Reported: false, Name: "./internal/cmd"},
		{Code: 2, Reported: false, Name: "./internal/remote"},
	}
}

// TestJudgeRunTable walks the decision itself, one row per answer a host can
// give.
func TestJudgeRunTable(t *testing.T) {
	const (
		unknown  = remote.LivenessUnknown
		alive    = remote.LivenessAlive
		dead     = remote.LivenessDead
		rebooted = remote.LivenessRebooted
	)
	reportless := []remote.PackageResult{{Code: 0, Name: "./internal/cmd"}}
	for _, tc := range []struct {
		name string
		st   remote.RunStatus
		want runOutcome
	}{
		{"no directory", remote.RunStatus{State: "running", Liveness: alive}, outcomeGone},
		{"no directory, exit code", remote.RunStatus{HasExit: true, State: "finished"}, outcomeGone},

		{"scheduled, alive", remote.RunStatus{DirExists: true, State: "scheduled", Liveness: alive}, outcomeScheduled},
		{"scheduled, dead", remote.RunStatus{DirExists: true, State: "scheduled", Liveness: dead}, outcomeDead},
		{"scheduled, rebooted", remote.RunStatus{DirExists: true, State: "scheduled", Liveness: rebooted}, outcomeDead},
		{"scheduled, unknown", remote.RunStatus{DirExists: true, State: "scheduled", Liveness: unknown}, outcomeUnconfirmed},
		{"running, alive", remote.RunStatus{DirExists: true, State: "running", Liveness: alive}, outcomeRunning},
		{"running, dead", remote.RunStatus{DirExists: true, State: "running", Liveness: dead}, outcomeDead},
		{"running, rebooted", remote.RunStatus{DirExists: true, State: "running", Liveness: rebooted}, outcomeDead},
		{"running, unknown", remote.RunStatus{DirExists: true, State: "running", Liveness: unknown}, outcomeUnconfirmed},
		{"finished, no exit code", remote.RunStatus{DirExists: true, State: "finished"}, outcomeUnconfirmed},
		{"no state", remote.RunStatus{DirExists: true}, outcomeUnconfirmed},

		{"exit 0, dead", remote.RunStatus{DirExists: true, State: "running", HasExit: true, Liveness: dead}, outcomeFinished},
		{"exit 0, rebooted", remote.RunStatus{DirExists: true, State: "running", HasExit: true, Liveness: rebooted}, outcomeFinished},
		{"exit 0, still scheduled", remote.RunStatus{DirExists: true, State: "scheduled", HasExit: true, Liveness: alive}, outcomeFinished},

		{"a package failed unreported", remote.RunStatus{DirExists: true, State: "finished", HasExit: true, HasPackages: true, Packages: threePackages()}, outcomeFailedPackage},
		{"the same, run still going", remote.RunStatus{DirExists: true, State: "running", Liveness: alive, HasPackages: true, Packages: threePackages()}, outcomeRunning},
		{"exit 0, no report", remote.RunStatus{DirExists: true, State: "finished", HasExit: true, HasPackages: true, Packages: reportless}, outcomeFinished},
		{"exit 0, no packages", remote.RunStatus{DirExists: true, State: "finished", HasExit: true, HasPackages: true}, outcomeFinished},
		{"exit 3, reported", remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 3, HasPackages: true,
			Packages: []remote.PackageResult{{Code: 3, Reported: true, Name: "./internal/cmd"}}}, outcomeFailedEarly},
		{"exit 3, one of two reported", remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 3, HasPackages: true,
			Packages: []remote.PackageResult{{Code: 3, Reported: true, Name: "./internal/cmd"}, {Name: "./internal/remote"}}}, outcomeFailedEarly},
		{"exit 127, no packages", remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 127, HasPackages: true}, outcomeFailedEarly},
		{"exit 3, no report", remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 3, HasPackages: true, Packages: reportless}, outcomeFailedEarly},
		{"exit 137, a package failed unreported", remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 137, HasPackages: true, Packages: threePackages()}, outcomeFailedPackage},
		{"exit 127, earlier dross", remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 127}, outcomeFinished},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := judgeRun(detachedRun{RunID: "r-1", Host: "helicon"}, tc.st)
			if got.outcome != tc.want {
				t.Errorf("outcome = %d (%q), want %d", got.outcome, got.why, tc.want)
			}
		})
	}
}

// TestStatusReportsADeadRunAsFailed: a run whose process is gone will never
// finish. It is failed, with the reason, however far it got, and the ETA of a
// run that will never end is not printed.
func TestStatusReportsADeadRunAsFailed(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	for _, state := range []string{"scheduled", "running"} {
		for _, tc := range []struct {
			live remote.Liveness
			why  string
		}{
			{remote.LivenessDead, "process gone"},
			{remote.LivenessRebooted, "host rebooted since it started"},
		} {
			t.Run(state+" "+tc.live.String(), func(t *testing.T) {
				etaFixture(t, laptop.Add(-time.Hour), 100, etaBasis)
				stubStatus(t, remote.RunStatus{DirExists: true, State: state, Liveness: tc.live, HasPackages: true,
					Started: laptop.Add(-time.Hour), Now: laptop, HasLock: true}, nil)

				out := statusOut(t)
				if !strings.Contains(out, "state    failed — "+tc.why) {
					t.Errorf("a dead run is not failed with its reason:\n%s", out)
				}
				for _, not := range []string{"ETA", "elapsed", "state    " + state, "not started yet"} {
					if strings.Contains(out, not) {
						t.Errorf("a dead run still printed %q:\n%s", not, out)
					}
				}
			})
		}
	}
}

// TestStatusNamesPackagesThatFailedUnreported: the run's own exit code is its
// last command's, so exit 0 beside two failed packages is what a broken run
// looks like. Each is named with its code.
func TestStatusNamesPackagesThatFailedUnreported(t *testing.T) {
	statusFixture(t, time.Time{})
	stubStatus(t, remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 0,
		HasPackages: true, Packages: threePackages()}, nil)

	out := statusOut(t)
	if !strings.Contains(out, "state    failed — no report from ./internal/cmd (exit 1), ./internal/remote (exit 2)\n") {
		t.Errorf("status does not name both failed packages with their codes:\n%s", out)
	}
	if strings.Contains(out, "finished (exit 0)") {
		t.Errorf("a run with failed packages read as finished:\n%s", out)
	}
	if strings.Contains(out, "./internal/verify") {
		t.Errorf("a package that reported is named as failed:\n%s", out)
	}
}

// TestStatusPackagesThatLeaveARunFinished: a tool that exits non-zero having
// written its report measured the package, and one that exits 0 without a
// report found nothing to mutate. Neither is a failure.
func TestStatusPackagesThatLeaveARunFinished(t *testing.T) {
	statusFixture(t, time.Time{})
	stubStatus(t, remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 0, HasPackages: true,
		Packages: []remote.PackageResult{
			{Code: 1, Reported: true, Name: "./internal/cmd"},
			{Code: 0, Reported: false, Name: "./internal/remote"},
		}}, nil)

	out := statusOut(t)
	if !strings.Contains(out, "state    finished (exit 0) — collect with `dross verify results detachcmd`\n") {
		t.Errorf("a collectable run is not reported finished:\n%s", out)
	}
}

// TestStatusKeepsALiveRunRunningPastAFailedPackage: the packages after a
// failed one still run, so it is not the run's outcome until the run ends.
func TestStatusKeepsALiveRunRunningPastAFailedPackage(t *testing.T) {
	statusFixture(t, time.Time{})
	stubStatus(t, remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive,
		HasPackages: true, Packages: threePackages()}, nil)

	out := statusOut(t)
	if !strings.Contains(out, "state    running\n") || strings.Contains(out, "failed") {
		t.Errorf("a run still in progress was judged by one package:\n%s", out)
	}
}

// TestStatusReportsARunThatMeasuredNothingAsFailed: a job refused by the host
// lock runs no package and exits non-zero. There is nothing to collect, so
// status must not offer it.
func TestStatusReportsARunThatMeasuredNothingAsFailed(t *testing.T) {
	statusFixture(t, time.Time{})
	stubStatus(t, remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 127, HasPackages: true}, nil)

	out := statusOut(t)
	if !strings.Contains(out, "state    failed — exited 127 and no package wrote a report\n") {
		t.Errorf("a run that measured nothing is not failed with its exit code:\n%s", out)
	}
	if strings.Contains(out, "collect with") {
		t.Errorf("status offers to collect a run with no report:\n%s", out)
	}
}

// TestStatusOfADeadRunWhoseToolLivesOn: the run will still never finish, so it
// reads as any dead run does.
func TestStatusOfADeadRunWhoseToolLivesOn(t *testing.T) {
	statusFixture(t, time.Time{})
	stubStatus(t, remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessDead, GroupLeft: true}, nil)
	if out := statusOut(t); !strings.Contains(out, "state    failed — process gone, and it recorded no exit code\n") {
		t.Errorf("a dead run with something left running is not failed with its reason:\n%s", out)
	}
}

// cutShort is a run whose package sequence was killed during its second package:
// the first has its line and its report, and the second has neither.
func cutShort() remote.RunStatus {
	return remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 137, HasPackages: true,
		Packages: []remote.PackageResult{{Code: 0, Reported: true, Name: "./internal/cmd"}}}
}

const cutShortReason = "exited 137 before all its packages had run (1 had)"

// TestStatusReportsARunCutShortAsFailed: nothing names the package it was killed
// in, so the reason is how far it got. Offering to collect it would offer a score
// over one package as the run's.
func TestStatusReportsARunCutShortAsFailed(t *testing.T) {
	statusFixture(t, time.Time{})
	stubStatus(t, cutShort(), nil)

	out := statusOut(t)
	if !strings.Contains(out, "state    failed — "+cutShortReason+"\n") {
		t.Errorf("a run cut short is not failed with how far it got:\n%s", out)
	}
	for _, not := range []string{"finished", "collect with"} {
		if strings.Contains(out, not) {
			t.Errorf("a run cut short still printed %q:\n%s", not, out)
		}
	}
}

// TestStatusExitCodeWinsOverADeadProcess: every finished run's process is gone.
func TestStatusExitCodeWinsOverADeadProcess(t *testing.T) {
	statusFixture(t, time.Time{})
	for _, live := range []remote.Liveness{remote.LivenessDead, remote.LivenessRebooted} {
		stubStatus(t, remote.RunStatus{DirExists: true, State: "running", HasExit: true, ExitCode: 0, Liveness: live}, nil)
		out := statusOut(t)
		if !strings.Contains(out, "state    finished (exit 0)") || strings.Contains(out, "failed") {
			t.Errorf("%s: a run with an exit code was judged by its process:\n%s", live, out)
		}
	}
}

// TestStatusSaysWhenARunCantBeConfirmed: not enough on the host to tell is
// neither a live run nor a failed one.
func TestStatusSaysWhenARunCantBeConfirmed(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	for _, state := range []string{"scheduled", "running"} {
		etaFixture(t, laptop.Add(-time.Hour), 100, etaBasis)
		stubStatus(t, remote.RunStatus{DirExists: true, State: state, Liveness: remote.LivenessUnknown, Now: laptop}, nil)

		out := statusOut(t)
		if !strings.Contains(out, "state    can't be confirmed — last recorded as "+state) {
			t.Errorf("status does not say the state can't be confirmed, or what it last was:\n%s", out)
		}
		if strings.Contains(out, "failed") {
			t.Errorf("a run nobody can judge was called failed:\n%s", out)
		}
		if strings.Contains(out, "ETA") || strings.Contains(out, "elapsed") {
			t.Errorf("a run nobody can judge printed an ETA:\n%s", out)
		}
	}
}

// TestStatusOfAnEarlierDrossRunIsUnchanged pins the lines a run without a
// package list has always had: finished with its code, zero or not, running
// with its ETA, and the recorded state when the host does not answer.
func TestStatusOfAnEarlierDrossRunIsUnchanged(t *testing.T) {
	laptop := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	stubStatusNow(t, laptop)
	for _, tc := range []struct {
		name string
		st   remote.RunStatus
		err  error
		want string
	}{
		{"finished 0", remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 0}, nil,
			"  state    finished (exit 0) — collect with `dross verify results verify-eta`\n"},
		{"finished 2", remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 2}, nil,
			"  state    finished (exit 2) — collect with `dross verify results verify-eta`\n"},
		{"live", remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive,
			Started: laptop.Add(-47 * time.Minute), Now: laptop}, nil,
			"  state    running\n  elapsed 47m of ETA ~1h40m (" + etaBasis + ", stated at dispatch)\n"},
		{"unreachable", remote.RunStatus{}, errors.New("no route to host"),
			"  state    scheduled (recorded — helicon did not answer)\n  ETA ~1h40m (" + etaBasis + ", stated at dispatch)\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			etaFixture(t, laptop.Add(-time.Hour), 100, etaBasis)
			stubStatus(t, tc.st, tc.err)
			want := "verify-eta  r-eta on helicon  dispatched 2026-11-27T11:00:00Z\n" + tc.want
			if out := statusOut(t); out != want {
				t.Errorf("status changed:\n%s\nwant:\n%s", out, want)
			}
		})
	}
}

// TestStatusWaitingBehindAStaleHolder: the record in the lock file outlived its
// process, so it is not who the run waits on. That holds for a record with the
// run's own id too, which a live one would make the job starting up.
func TestStatusWaitingBehindAStaleHolder(t *testing.T) {
	statusFixture(t, time.Time{})
	for _, id := range []string{"r-other", "r-mine"} {
		h := otherHolder()
		h.RunID, h.Stale = id, true
		stubStatus(t, remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive, HasLock: true,
			Lock: remote.LockStatus{Held: true, Holder: h}}, nil)

		out := statusOut(t)
		if !strings.Contains(out, "state    scheduled\n  "+remote.WaitLine(h)+"\n") || !strings.Contains(out, "stale record") {
			t.Errorf("%s: a stale holder is not named as stale:\n%s", id, out)
		}
		if strings.Contains(out, "starting (holds the host lock)") || strings.Contains(out, "waiting on proj-b") {
			t.Errorf("%s: a stale record reads as the current holder:\n%s", id, out)
		}
	}
}

// --- how much of a dead or failed run a resume can use (c-8) -------------------

// bothSay runs `verify status` and `verify results` with e behind the recorded run,
// each from the record as it is now, and returns what they say. results must exit
// with code. Neither may write the phase's files or the run's plan, or anything on
// its record but state. e.logs has the reads of the run's log.
func (l *twoLegs) bothSay(e *earlierRun, code int, state string) (status, results string) {
	l.t.Helper()
	stubStatus(l.t, e.st, e.stErr)
	stubHostLog(l.t)
	stubCleanup(l.t, func(c hostCall) (string, error) {
		if !strings.Contains(c.script, "runlog=") {
			l.t.Errorf("%s was sent a script that does not read the log:\n%s", c.target.Host, c.script)
		}
		e.logs = append(e.logs, c.target.Host)
		return e.log, e.logErr
	})
	files := func() (out [2]string) {
		tests, toml := verify.FilePaths(l.root(), l.id)
		for i, path := range []string{tests, toml} {
			b, err := os.ReadFile(path)
			if err != nil && !os.IsNotExist(err) {
				l.t.Fatal(err)
			}
			out[i] = string(b)
		}
		return out
	}
	was, before := *l.record(), files()
	want := was
	want.State = state
	run := func(args ...string) (string, error) {
		rerecord(l.t, l.root(), was)
		var out string
		err := runCmdCapturing(l.t, &out, Verify(), args...)
		if files() != before {
			l.t.Errorf("verify %s wrote the phase's files", args[0])
		}
		if got := l.record(); got == nil || !reflect.DeepEqual(*got, want) {
			l.t.Errorf("verify %s left the run's record as %+v, want %+v", args[0], got, want)
		}
		return out, err
	}
	status, err := run("status")
	if err != nil {
		l.t.Fatalf("verify status: %v", err)
	}
	if _, err = run("results", l.id); exitCodeOf(err) != code {
		l.t.Fatalf("verify results exits %d, want %d: %v", exitCodeOf(err), code, err)
	}
	return status, err.Error()
}

// partlyReused is a run over five files that was told to reuse two of them, d.go
// and e.go, which tests.json has.
func partlyReused(t *testing.T, id string) (*twoLegs, *localstore.DetachedRun) {
	t.Helper()
	l := twoLegsRepo(t, id, nil, "pkg/a.go", "pkg/b.go", "pkg/c.go", "pkg/d.go", "pkg/e.go")
	l.attached()
	for _, f := range []string{"pkg/a.go", "pkg/b.go", "pkg/c.go"} {
		l.edit(f, "2 > 1")
	}
	l.dispatched()
	return l, l.wantPlan([]string{"pkg/a.go", "pkg/b.go", "pkg/c.go"}, []string{"pkg/d.go", "pkg/e.go"})
}

// TestBothSayHowFarARunGot, however it ended, with the command that goes on from
// there.
func TestBothSayHowFarARunGot(t *testing.T) {
	for name, state := range map[string]string{"dead": stateDead, "failed package": stateFailed, "cut short": stateFailed} {
		t.Run(name, func(t *testing.T) {
			l, run := partlyReused(t, "howfar")
			e := l.endings(run.RunID, "pkg/a.go")[name]
			status, results := l.bothSay(e, exitResultsFailed, state)
			const line = "finished 3 of 5 in-scope files; `dross verify howfar --detach` resumes it"
			if !strings.Contains(status, "state    failed — ") || !strings.HasSuffix(status, "\n  "+line+"\n") {
				t.Errorf("status does not end with %q:\n%s", line, status)
			}
			if !strings.Contains(results, "\nIt "+line+".\n") || strings.Contains(results, "which replaces it") {
				t.Errorf("results does not say %q alone:\n%s", line, results)
			}
			if !strings.Contains(results, "`dross verify status --cancel howfar`") {
				t.Errorf("results does not say how to give the run up:\n%s", results)
			}
			if !slices.Equal(e.logs, []string{"helicon", "helicon"}) {
				t.Errorf("the log was read from %v, want once by each", e.logs)
			}
		})
	}
}

// warningsOf is the warnings fn prints on stderr.
func warningsOf(t *testing.T, fn func()) (warnings []string) {
	t.Helper()
	for line := range strings.Lines(captureStderr(t, fn)) {
		if strings.HasPrefix(line, "warning: ") {
			warnings = append(warnings, line)
		}
	}
	return warnings
}

// bothWarn is what `verify status` and `verify results` each warn of, with what
// bothSay put behind the recorded run still there.
func (l *twoLegs) bothWarn() (status, results []string) {
	l.t.Helper()
	status = warningsOf(l.t, func() { statusOut(l.t) })
	results = warningsOf(l.t, func() {
		var out string
		if err := runCmdCapturing(l.t, &out, Verify(), "results", l.id); exitCodeOf(err) != exitResultsFailed {
			l.t.Errorf("verify results exits %d, want %d: %v", exitCodeOf(err), exitResultsFailed, err)
		}
	})
	return status, results
}

// TestBothWarnOfARecordTheyCannotRead, as the verify after them does, and still say
// how far the run got.
func TestBothWarnOfARecordTheyCannotRead(t *testing.T) {
	for i, name := range []string{verify.TestsFile, verify.VerifyFile} {
		t.Run(name, func(t *testing.T) {
			l, run := partlyReused(t, "unreadable")
			tests, toml := verify.FilePaths(l.root(), l.id)
			mustWrite(t, []string{tests, toml}[i], "{ not a record")
			e := l.diedAfter(run.RunID, "pkg/a.go")

			status, results := l.bothSay(e, exitResultsFailed, stateDead)
			const said = "finished 3 of 5 in-scope files; `dross verify unreadable --detach` resumes it"
			for _, out := range []string{status, results} {
				if !strings.Contains(out, said) || strings.Contains(out, "warning: ") {
					t.Errorf("want %q, and no warning but on stderr:\n%s", said, out)
				}
			}

			byStatus, byResults := l.bothWarn()
			byVerify := warningsOf(t, func() { l.resumed(e, "--detach") })
			if len(byVerify) != 1 || !strings.Contains(byVerify[0], name) {
				t.Fatalf("fixture: verify warns %q, want one warning that names %s", byVerify, name)
			}
			if !slices.Equal(byStatus, byVerify) || !slices.Equal(byResults, byVerify) {
				t.Errorf("status warns %q and results %q, want %q of both", byStatus, byResults, byVerify)
			}
		})
	}
}

// TestNoWarningWithoutARecord: a phase that was never verified has nothing to read.
func TestNoWarningWithoutARecord(t *testing.T) {
	l := twoLegsRepo(t, "norecord", nil, "pkg/a.go", "pkg/b.go")
	_, run := l.dispatched()
	status, _ := l.bothSay(l.diedAfter(run.RunID, "pkg/a.go"), exitResultsFailed, stateDead)
	if !strings.Contains(status, "finished 1 of 2 in-scope files; ") {
		t.Fatalf("fixture: the phase's record was not looked for:\n%s", status)
	}
	if byStatus, byResults := l.bothWarn(); len(byStatus)+len(byResults) != 0 {
		t.Errorf("status warns %q and results %q, want nothing", byStatus, byResults)
	}
}

// TestStatusWarnsWhenThePhasesCannotBeListed, and goes on as if nothing was on
// record.
func TestStatusWarnsWhenThePhasesCannotBeListed(t *testing.T) {
	l, run := partlyReused(t, "nolist")
	l.bothSay(l.diedAfter(run.RunID, "pkg/a.go"), exitResultsFailed, stateDead)
	phases := filepath.Join(l.root(), "phases")
	if err := os.RemoveAll(phases); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, phases, "")

	var status string
	warnings := warningsOf(t, func() { status = statusOut(t) })
	if len(warnings) != 1 || !strings.Contains(warnings[0], "could not list the phases") || !strings.Contains(warnings[0], l.id) {
		t.Errorf("status warns %q, want one warning that the phases cannot be listed, for %s", warnings, l.id)
	}
	if want := "finished 3 of 5 in-scope files; `dross verify nolist --detach` resumes it\n"; !strings.Contains(status, want) {
		t.Errorf("status does not say %q:\n%s", want, status)
	}
}

// TestNoResumeIsPromisedWithoutResults, and the reason is given instead.
func TestNoResumeIsPromisedWithoutResults(t *testing.T) {
	const again = "Ask again once helicon answers, or clear it"
	for _, tc := range []struct {
		name string
		e    earlierRun
		said string
		next string // what results says to do
	}{
		{"log missing", earlierRun{st: died(), log: "\nrunlog=missing\n"}, "can't be resumed: its log is missing from helicon", "`dross verify nothing --detach`, which replaces it"},
		{"log empty", earlierRun{st: died(), log: framedLog("")}, "can't be resumed: its log is empty", "`dross verify nothing --detach`, which replaces it"},
		{"connection lost", earlierRun{st: died(), logErr: errUnreachable}, "can't be resumed: the connection to helicon failed before its log could be read", again},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := twoLegsRepo(t, "nothing", nil, "pkg/a.go", "pkg/b.go")
			l.dispatched()
			status, results := l.bothSay(&tc.e, exitResultsFailed, stateDead)
			if !strings.Contains(status, "\n  "+tc.said) || !strings.Contains(results, "\nIt "+tc.said) {
				t.Errorf("want both to say %q:\n%s\n%s", tc.said, status, results)
			}
			for _, out := range []string{status, results} {
				if strings.Contains(out, "resumes it") || strings.Contains(out, "in-scope files") {
					t.Errorf("a resume is promised:\n%s", out)
				}
			}
			if !strings.Contains(results, tc.next) {
				t.Errorf("results does not say %q:\n%s", tc.next, results)
			}
		})
	}
}

// TestNoResumeIsPromisedForWhatIsOnRecord: the run died before it measured any file,
// and tests.json has the two it was told to reuse. The verify after it agrees.
func TestNoResumeIsPromisedForWhatIsOnRecord(t *testing.T) {
	l, run := partlyReused(t, "onrecord")
	status, results := l.bothSay(&earlierRun{st: died(), log: framedLog("")}, exitResultsFailed, stateDead)
	const said = "finished 2 of 5 in-scope files, all of them on record already, so there is nothing to resume (run "
	for _, out := range []string{status, results} {
		if !strings.Contains(out, said) || !strings.Contains(out, "its log is empty") || strings.Contains(out, "resumes it") {
			t.Errorf("want %q, with the reason:\n%s", said, out)
		}
	}
	out := l.resumed(&earlierRun{st: died(), log: framedLog("")}, "--detach")
	wantNotResumed(t, out, run.RunID, "its log is empty")
}

// TestNoResumeIsPromisedWhileItsToolRuns: --detach refuses until that has ended.
func TestNoResumeIsPromisedWhileItsToolRuns(t *testing.T) {
	l, run := partlyReused(t, "toolruns")
	e := l.diedAfter(run.RunID, "pkg/a.go")
	e.st.GroupLeft = true
	status, results := l.bothSay(e, exitResultsFailed, run.State)
	const said = "can't be resumed: something it started is still running on helicon"
	for _, out := range []string{status, results} {
		if !strings.Contains(out, said) || strings.Contains(out, "--detach") {
			t.Errorf("want %q and no dispatch offered:\n%s", said, out)
		}
	}
	if !strings.Contains(results, "Dispatch again once that has ended") {
		t.Errorf("results does not say what to wait for:\n%s", results)
	}
	if _, err := l.over(e, "--detach"); err == nil {
		t.Error("fixture: --detach goes ahead")
	}
}

// TestBothSayWhenEverythingWasFinished.
func TestBothSayWhenEverythingWasFinished(t *testing.T) {
	l, run := partlyReused(t, "allofit")
	e := l.diedAfter(run.RunID, "pkg/a.go", "pkg/b.go", "pkg/c.go")
	status, results := l.bothSay(e, exitResultsFailed, stateDead)
	const said = "finished all 5 in-scope files, so nothing is left to measure; `dross verify allofit --detach` writes the record from them"
	for _, out := range []string{status, results} {
		if !strings.Contains(out, said) {
			t.Errorf("want %q:\n%s", said, out)
		}
	}
}

// TestStatusOfAnOverRunOnAHostThatIsOff: an earlier command saw that it had ended,
// so there is no ETA to wait for. What it was told to reuse is all that can be
// counted, and the host is not asked again.
func TestStatusOfAnOverRunOnAHostThatIsOff(t *testing.T) {
	for _, state := range []string{stateDead, stateFailed} {
		l, run := partlyReused(t, "hostoff")
		run.State = state
		rerecord(t, l.root(), *run)
		e := &earlierRun{stErr: errUnreachable}
		status, _ := l.bothSay(e, exitResultsUnreachable, state)
		if want := "  state    " + state + " (recorded — helicon did not answer)\n  finished at least 2 of 5 in-scope files: "; !strings.Contains(status, want) {
			t.Errorf("status does not say %q:\n%s", want, status)
		}
		if strings.Contains(status, "ETA") || strings.Contains(status, "--detach") || len(e.logs) != 0 {
			t.Errorf("%d log reads, and status still plans on the run:\n%s", len(e.logs), status)
		}
	}
}

// TestStatusGoesOnPastAnUnreadableLog to the next run.
func TestStatusGoesOnPastAnUnreadableLog(t *testing.T) {
	l, run := partlyReused(t, "tworuns")
	other := *run
	other.Phase, other.RunID, other.RunDir = "zother", "r-other", ".dross-runs/r-other"
	other.Host = "anachryon"
	if err := recordDetachedRun(l.root(), l.dir, other); err != nil {
		t.Fatal(err)
	}
	good := framedLog(l.logThatFinished(other.RunID, "pkg/a.go").String())
	stubStatus(t, died(), nil)
	stubCleanup(t, func(c hostCall) (string, error) {
		if c.target.Host == run.Host {
			return "runlog=begin\n\nrunlog=unreadable\n", nil
		}
		return good, nil
	})
	out := statusOut(t)
	if n := strings.Count(out, "state    failed — process gone"); n != 2 {
		t.Errorf("%d states are printed, want both:\n%s", n, out)
	}
	for _, want := range []string{"could not read the run's log", "finished 3 of 5 in-scope files; `dross verify zother --detach` resumes it\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("status does not say %q:\n%s", want, out)
		}
	}
}
