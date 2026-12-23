package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/treefp"
)

// detachRecorder captures what a dispatch would have done to the host, so
// "started and returned" is asserted without an ssh anywhere.
type detachRecorder struct {
	scripts  []string
	syncs    []string
	spawnErr error
	syncErr  error
	probeErr error
	missing  []string
	probed   []string
	// targets records the Target each spawn received, so the holder stamped
	// onto it can be asserted against the run the dispatch recorded.
	targets []remote.Target
	// order records the sequence of operations by name, which is what makes
	// "pushed before started" an assertion rather than an assumption.
	order []string
	// measureErr makes the tree capture fail; onSync runs during the push,
	// standing in for an edit that races the tree crossing.
	measureErr error
	onSync     func()
	// onStep runs at the start of every step, with the name order gives it.
	onStep func(step string)
	// prepared are the scripts that made the runs' trees, prepOut what the host
	// says to them, and trees where each push went.
	prepared []string
	prepOut  string
	prepErr  error
	seedErr  error
	trees    []string
	// cancels are the scripts a failed dispatch sent to undo itself, and cancelOut
	// the host's answer to them: by default, that the job was stopped.
	cancels   []hostCall
	cancelOut string
	cancelErr error
	// cleanups are the other cleanup scripts: what a replaced run leaves behind.
	cleanups   []hostCall
	cleanupErr error
	// status answers for a run that is recorded already, alive unless set, and
	// asked is where that was read.
	status func() (remote.RunStatus, error)
	asked  []string
}

func (r *detachRecorder) step(name string) {
	r.order = append(r.order, name)
	if r.onStep != nil {
		r.onStep(name)
	}
}

func (r *detachRecorder) install(t *testing.T) {
	t.Helper()
	origSpawn, origSync, origProbe, origCapture := detachSpawn, detachSync, remoteProbeFn, captureTreeFn
	origTree, origCleanup, origStatus := detachTreeScript, cleanupScript, detachStatus
	t.Cleanup(func() {
		detachSpawn, detachSync, remoteProbeFn, captureTreeFn = origSpawn, origSync, origProbe, origCapture
		detachTreeScript, cleanupScript, detachStatus = origTree, origCleanup, origStatus
	})
	detachStatus = func(tg remote.Target, runDir string) (remote.RunStatus, error) {
		r.asked = append(r.asked, tg.Host+":"+tg.Workdir+"/"+runDir)
		if r.status != nil {
			return r.status()
		}
		return remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive}, nil
	}
	detachTreeScript = func(tg remote.Target, script string) (string, error) {
		if !strings.Contains(script, "printf 'prepare: ") {
			r.step("seed")
			return "", r.seedErr
		}
		r.prepared = append(r.prepared, script)
		r.step("prepare")
		return r.prepOut, r.prepErr
	}
	// A dispatch that fails cancels itself.
	cleanupScript = func(tg remote.Target, script string) (string, error) {
		if !strings.Contains(script, "printf 'cancel: ") {
			r.cleanups = append(r.cleanups, hostCall{tg, script})
			r.step("cleanup")
			return "", r.cleanupErr
		}
		r.cancels = append(r.cancels, hostCall{tg, script})
		r.step("cancel")
		if r.cancelErr != nil {
			return "", r.cancelErr
		}
		return cmp.Or(r.cancelOut, "cancel: killed\n"), nil
	}
	// The capture is wrapped, not replaced: it is logged in order, and it
	// fails on request, but otherwise takes the real tree — a fixture that is
	// a git repository records a real one.
	captureTreeFn = func(dir string) (treefp.Measured, error) {
		r.step("measure")
		if r.measureErr != nil {
			return treefp.Measured{}, r.measureErr
		}
		return origCapture(dir)
	}
	// The lock-tool probe precedes the push. A healthy host by default; a
	// test that wants a flock-less one sets missing.
	remoteProbeFn = func(tg remote.Target, tools []string) (remote.Readiness, error) {
		r.probed = append(r.probed, tools...)
		r.step("probe")
		return remote.Readiness{Cores: 8, Missing: r.missing}, r.probeErr
	}
	detachSpawn = func(tg remote.Target, script string) (string, error) {
		r.scripts = append(r.scripts, script)
		r.targets = append(r.targets, tg)
		r.step("spawn")
		return "", r.spawnErr
	}
	detachSync = func(tg remote.Target, localRoot string) error {
		r.syncs = append(r.syncs, tg.Host)
		r.trees = append(r.trees, tg.Workdir)
		r.step("sync")
		if r.onSync != nil {
			r.onSync()
		}
		return r.syncErr
	}
}

func detachTarget() *remote.Target {
	return &remote.Target{Host: "helicon", Workdir: "/var/lib/buildcache/src/dross"}
}

func detachStepsFixture() []mutation.PackageStep {
	return []mutation.PackageStep{
		{Package: "./internal/cmd", ReportRel: "reports/gremlins/internal_cmd.json",
			ExitRel: "reports/gremlins/internal_cmd.exit",
			Argv:    []string{"gremlins", "unleash", "--output", "reports/gremlins/internal_cmd.json", "./internal/cmd"}},
		{Package: "./internal/remote", ReportRel: "reports/gremlins/internal_remote.json",
			ExitRel: "reports/gremlins/internal_remote.exit",
			Argv:    []string{"gremlins", "unleash", "--output", "reports/gremlins/internal_remote.json", "./internal/remote"}},
	}
}

// TestDispatchReturnsWithoutWaiting is c-1 at the command level: exactly one
// remote start, and the call returns while the tool is still running.
//
// The seam records rather than executes, so a dispatch that blocked on the run
// would never return here at all — the assertion is that the function comes
// back having spawned once, not that it came back quickly.
func TestDispatchReturnsWithoutWaiting(t *testing.T) {
	root := chdirDross(t)
	rec := &detachRecorder{}
	rec.install(t)

	if err := dispatchDetached(root, "dross", "remote-run-detach", detachStepsFixture(), detachTarget(), time.Time{}); err != nil {
		t.Fatalf("dispatchDetached: %v", err)
	}
	if len(rec.scripts) != 1 {
		t.Fatalf("want exactly 1 remote start, got %d", len(rec.scripts))
	}
	// Every package's work must be in the ONE script: a dispatch that started
	// one run per package would leave N detached jobs and one record.
	for _, s := range detachStepsFixture() {
		if !strings.Contains(rec.scripts[0], s.Package) {
			t.Errorf("the dispatched script omits package %s:\n%s", s.Package, rec.scripts[0])
		}
	}
}

// dispatchOrder is every step of a dispatch that works.
const dispatchOrder = "probe measure prepare sync seed spawn"

// TestDispatchPushesBeforeItStarts pins the order. A run started against an
// unsynced tree measures whatever the host had left from the last dispatch and
// reports it under this phase's name — a wrong answer that looks exactly like a
// right one, discovered only if someone compares it to an attached run.
func TestDispatchPushesBeforeItStarts(t *testing.T) {
	root := chdirDross(t)
	rec := &detachRecorder{}
	rec.install(t)

	if err := dispatchDetached(root, "dross", "remote-run-detach", detachStepsFixture(), detachTarget(), time.Time{}); err != nil {
		t.Fatalf("dispatchDetached: %v", err)
	}
	// The lock-tool probe precedes the push: a flock-less host is refused
	// before the tree crosses.
	// The tree is measured after the probe and before the push, so the record
	// names what the host will measure. The run's own tree is made before the push
	// into it, and kept for the next leg before the tool can write in it.
	if got := strings.Join(rec.order, " "); got != dispatchOrder {
		t.Errorf("dispatch order = %v, want %s", rec.order, dispatchOrder)
	}
}

// TestDispatchRecordsTheHostItDispatchedTo is c-5's dispatch half. The record
// is what a later fetch reads the report from, so a record naming a different
// host than the one that was started would collect from a machine that measured
// nothing — or worse, one holding a stale report from another run.
func TestDispatchRecordsTheHostItDispatchedTo(t *testing.T) {
	root := chdirDross(t)
	repoDir := filepath.Dir(root)
	rec := &detachRecorder{}
	rec.install(t)
	target := detachTarget()

	if err := dispatchDetached(root, "dross", "remote-run-detach", detachStepsFixture(), target, time.Time{}); err != nil {
		t.Fatalf("dispatchDetached: %v", err)
	}
	got, err := findDetachedRun(root, repoDir, "remote-run-detach")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("the dispatch recorded no run")
	}
	if got.Host != target.Host {
		t.Errorf("recorded host %q, dispatched to %q", got.Host, target.Host)
	}
	if got.Workdir != target.Workdir {
		t.Errorf("recorded workdir %q, dispatched to %q", got.Workdir, target.Workdir)
	}
	// The log is read by the recorded id, so it has to be marked with that one.
	if want := "dross-log/1 " + got.RunID + " start"; len(rec.scripts) != 1 || !strings.Contains(rec.scripts[0], want) {
		t.Errorf("the job does not mark its log with %q:\n%s", want, rec.scripts)
	}
	// The granted workdir, so that a suite about to sync there still finds the run
	// it will compete with.
	if w := inFlightRunWarning([]localstore.DetachedRun{*got}, *target, time.Minute, func(localstore.DetachedRun) (remote.RunStatus, error) {
		return remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive}, nil
	}); !strings.Contains(w, got.RunID) {
		t.Errorf("a suite syncing to %s is not told of run %s: %q", target.Workdir, got.RunID, w)
	}
	// The sources are beside it, and that is where they were sent.
	tree := "/var/lib/buildcache/src/.dross-cache/dross.runs/" + got.RunID + "/tree"
	if got.TreeDir != tree || len(rec.trees) != 1 || rec.trees[0] != tree {
		t.Errorf("recorded tree %q and pushed to %q, want %q for both", got.TreeDir, rec.trees, tree)
	}
	// Scheduled, not running: the job takes the host lock before it starts,
	// so an immediate dispatch is still "not yet started" until the host
	// says otherwise.
	if got.State != "scheduled" {
		t.Errorf("an immediate dispatch recorded state %q, want scheduled", got.State)
	}
	if !strings.Contains(rec.scripts[0], got.RunDir) {
		t.Errorf("the recorded run dir %q is not the one the script uses:\n%s", got.RunDir, rec.scripts[0])
	}
}

// TestSecondDispatchIsRefusedByName is the in-flight guard at the command
// level, and it must refuse BEFORE the push: rsyncing a tree to a host for a
// run that is then refused is minutes of transfer spent on nothing.
func TestSecondDispatchIsRefusedByName(t *testing.T) {
	root := chdirDross(t)
	rec := &detachRecorder{}
	rec.install(t)

	if err := dispatchDetached(root, "dross", "remote-run-detach", detachStepsFixture(), detachTarget(), time.Time{}); err != nil {
		t.Fatalf("first dispatch: %v", err)
	}
	syncsAfterFirst := len(rec.syncs)

	err := dispatchDetached(root, "dross", "remote-run-detach", detachStepsFixture(), detachTarget(), time.Time{})
	if err == nil {
		t.Fatal("a second dispatch for a phase with a run in flight was accepted")
	}
	if !strings.Contains(err.Error(), "helicon") || !strings.Contains(err.Error(), "remote-run-detach") {
		t.Errorf("the refusal does not name the run in flight: %v", err)
	}
	if len(rec.syncs) != syncsAfterFirst {
		t.Errorf("the refused dispatch pushed the tree anyway (%d syncs, want %d)", len(rec.syncs), syncsAfterFirst)
	}
	if len(rec.scripts) != 1 {
		t.Errorf("the refused dispatch started a run: %d scripts", len(rec.scripts))
	}
}

// TestAFailedStartRecordsNothing is why the record is written last. A record
// written before the host accepted the script would name a run that never
// started — and the one-run-per-phase guard would then refuse the retry that
// would have fixed it, stranding the phase until someone cancelled by hand.
func TestAFailedStartRecordsNothing(t *testing.T) {
	root := chdirDross(t)
	repoDir := filepath.Dir(root)
	rec := &detachRecorder{spawnErr: errors.New("ssh: connect to host helicon port 22: No route to host")}
	rec.install(t)

	if err := dispatchDetached(root, "dross", "remote-run-detach", detachStepsFixture(), detachTarget(), time.Time{}); err == nil {
		t.Fatal("a dispatch whose start failed reported success")
	}
	got, err := findDetachedRun(root, repoDir, "remote-run-detach")
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Errorf("a failed dispatch left a record behind: %+v", got)
	}
}

// TestFailedDispatchIsForgottenOnlyWhenItIsOver: the connection drops at each
// step that reaches the host. Whatever was going on there may outlast a cancel
// that found nothing to go by, and the note is then all that names its tree.
func TestFailedDispatchIsForgottenOnlyWhenItIsOver(t *testing.T) {
	for _, step := range []struct {
		name string
		fail func(r *detachRecorder)
	}{
		{"prepare", func(r *detachRecorder) { r.prepErr = errUnreachable }},
		{"push", func(r *detachRecorder) { r.syncErr = errUnreachable }},
		{"spawn", func(r *detachRecorder) { r.spawnErr = errUnreachable }},
	} {
		for _, answer := range []struct {
			outcome remote.CancelOutcome
			over    bool
		}{
			{remote.CancelUnconfirmed, false},
			{remote.CancelKilled, true},
			{remote.CancelNothing, true},
			{remote.CancelNotOurs, true},
		} {
			t.Run(fmt.Sprintf("%s/%s", step.name, answer.outcome), func(t *testing.T) {
				root := chdirDross(t)
				rec := &detachRecorder{cancelOut: "cancel: " + string(answer.outcome) + "\n"}
				step.fail(rec)
				rec.install(t)
				var err error
				errOut := captureStderr(t, func() {
					err = dispatchDetached(root, "dross", "p", detachStepsFixture(), detachTarget(), time.Time{})
				})
				if !errors.Is(err, remote.ErrTransport) {
					t.Errorf("dispatch = %v, want the lost connection", err)
				}
				if len(rec.cancels) != 1 {
					t.Fatalf("%d cancels were sent, want one", len(rec.cancels))
				}
				if answer.over {
					wantLeftovers(t, root)
				} else if free, err := localstore.SweepableLeftovers(root, filepath.Dir(root)); err != nil || len(free) != 1 ||
					!strings.Contains(rec.cancels[0].script, free[0].RunID) {
					t.Errorf("the next sweep may have %+v (%v), want the abandoned run", free, err)
				}
				// Only a spawn can have left a job running.
				if warned := strings.Contains(errOut, "may still be running on helicon"); warned != (step.name == "spawn" && !answer.over) {
					t.Errorf("stderr: %q", errOut)
				}
				assertRunCleared(t, root, "p")
			})
		}
	}
}

// TestTreeMadeAfterTheCancelIsSwept, with the real scripts: the connection is gone
// at once, the cancel finds nothing, and only then does the host make the tree.
func TestTreeMadeAfterTheCancelIsSwept(t *testing.T) {
	f := newFakeRuns(t)
	root := chdirDross(t)
	makeTree, spawn := detachTreeScript, detachSpawn
	t.Cleanup(func() { detachTreeScript, detachSpawn = makeTree, spawn })
	detachSpawn = func(remote.Target, string) (string, error) { return "", nil }
	var late func()
	detachTreeScript = func(tg remote.Target, script string) (string, error) {
		late = func() {
			if out, err := makeTree(tg, script); err != nil {
				t.Fatalf("the host's own prepare: %v\n%s", err, out)
			}
		}
		return "", errUnreachable
	}
	tgt := f.tgt
	if err := dispatchDetached(root, "x", "p", detachStepsFixture(), &tgt, time.Time{}); !errors.Is(err, remote.ErrTransport) {
		t.Fatalf("dispatch = %v, want the lost connection", err)
	}
	left := leftoversIn(t, root)
	if len(left) != 1 {
		t.Fatalf("noted: %+v, want the abandoned run", left)
	}
	late()
	f.wantThere(f.leg(left[0].RunID), f.runDir(left[0].RunID))

	detachTreeScript = makeTree
	if err := dispatchDetached(root, "x", "p", detachStepsFixture(), &tgt, time.Time{}); err != nil {
		t.Fatal(err)
	}
	f.wantGone(f.leg(left[0].RunID), f.runDir(left[0].RunID))
	wantLeftovers(t, root)
}

// TestScheduledDispatchRecordsItsStartTime is c-4's record half: `verify
// status` must be able to say "scheduled for 02:00" without asking the host,
// or a user checking at midnight cannot tell a waiting run from a running one.
func TestScheduledDispatchRecordsItsStartTime(t *testing.T) {
	root := chdirDross(t)
	repoDir := filepath.Dir(root)
	rec := &detachRecorder{}
	rec.install(t)
	at := time.Now().Add(3 * time.Hour).Truncate(time.Second)

	if err := dispatchDetached(root, "dross", "remote-run-detach", detachStepsFixture(), detachTarget(), at); err != nil {
		t.Fatalf("dispatchDetached: %v", err)
	}
	got, err := findDetachedRun(root, repoDir, "remote-run-detach")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("no record")
	}
	if !got.Scheduled() || !got.ScheduledFor.Equal(at) {
		t.Errorf("scheduled_for = %v, want %v", got.ScheduledFor, at)
	}
	if got.State != "scheduled" {
		t.Errorf("state = %q, want scheduled", got.State)
	}
}

// TestDetachRefusesWithoutAReachableHost is the no-fallback rule.
//
// Everywhere else in verify, falling back to this machine is right — the
// numbers still get measured. With --detach the user has said the one thing
// they will not accept is holding the session for the leg, and a local run does
// exactly that while reporting success.
func TestDetachRefusesWithoutAReachableHost(t *testing.T) {
	if err := detachRequiresAHost(mutationTuning{}); err == nil {
		t.Error("--detach was accepted with no granted host")
	} else if !strings.Contains(err.Error(), "dross remote grant") {
		t.Errorf("the refusal does not name the fix: %v", err)
	}

	unreachable := mutationTuning{FellBackFrom: "helicon", FallbackWhy: "helicon unreachable: ssh exit 255"}
	err := detachRequiresAHost(unreachable)
	if err == nil {
		t.Fatal("--detach was accepted against a host that could not be reached")
	}
	if !strings.Contains(err.Error(), "helicon") {
		t.Errorf("the refusal does not name the host that failed: %v", err)
	}

	if err := detachRequiresAHost(mutationTuning{Target: detachTarget()}); err != nil {
		t.Errorf("--detach was refused with a reachable host: %v", err)
	}
}

// TestDetachSequenceClearsEachReportBeforeItsPackage pins the per-package
// shape. A report left by a previous dispatch that is not removed first is
// collected as this run's — the remote half of the guarantee the attached loop
// gets from os.Remove, and it cannot be skipped because rsync --delete will not
// clear it (reports/ is gitignored, and the sync filter protects ignored paths).
func TestDetachSequenceClearsEachReportBeforeItsPackage(t *testing.T) {
	seq := detachSequence("r-1", "/tree", "/packages", detachStepsFixture())
	for _, s := range detachStepsFixture() {
		rm := "rm -f '" + s.ReportRel + "'"
		if !strings.Contains(seq, rm) {
			t.Errorf("the sequence does not clear %s before running it:\n%s", s.ReportRel, seq)
		}
		if strings.Index(seq, rm) > strings.Index(seq, "'"+s.Package+"'") {
			t.Errorf("%s is cleared AFTER its package runs:\n%s", s.ReportRel, seq)
		}
	}
	if !strings.HasPrefix(seq, "cd '/tree' || exit 1; mkdir -p reports/gremlins; ") {
		t.Errorf("the sequence does not create the report directory first, in the tree:\n%s", seq)
	}
}

// TestDetachSequenceSurvivesAFailingPackage: joined with `;` rather than `&&`,
// mirroring the attached loop. A package whose run fails must not truncate the
// packages after it — `&&` would report the remainder as unmeasured when they
// were simply never attempted.
func TestDetachSequenceSurvivesAFailingPackage(t *testing.T) {
	seq := detachSequence("r-1", "/tree", "/packages", detachStepsFixture())
	if strings.Contains(seq, "&&") {
		t.Errorf("the sequence short-circuits on the first failing package:\n%s", seq)
	}
}

// TestDetachSequenceRecordsEachPackagesOwnExitCode is what makes a failed
// package distinguishable from an empty one at collect time.
//
// The run as a whole records ONE code, and because the steps are joined with
// `;` (see the test above, which is deliberate and must stay), that code says
// only that the sequence got to its end. A package that failed is therefore
// invisible in it by construction — its absent report reads as "no covered
// mutants", which is the false-green ReportlessExit exists to refuse. The
// refusal needs a per-package code to refuse on, and this line is where it
// comes from.
func TestDetachSequenceRecordsEachPackagesOwnExitCode(t *testing.T) {
	steps := detachStepsFixture()
	seq := detachSequence("r-1", "/tree", "/packages", steps)

	for _, s := range steps {
		record := `'` + s.Package + `'; __c=$?; printf '%s\n' "$__c" > '` + s.ExitRel + `'`
		// `$?` is whatever ran last, so it is taken immediately after this
		// package's own argv, which ends with the package. A log mark between
		// them would hand every package the mark's own 0.
		if !strings.Contains(seq, record) {
			t.Errorf("the sequence does not record %s's exit code:\n%s", s.Package, seq)
		}
	}

	// Cleared with the report and for the same reason: a code left by a
	// previous dispatch would be read as this run's, and this one decides
	// whether an absent report is benign.
	for _, s := range steps {
		rm := "rm -f '" + s.ExitRel + "'"
		if !strings.Contains(seq, rm) {
			t.Errorf("the sequence does not clear %s's stale exit code:\n%s", s.ExitRel, seq)
		}
		if strings.Index(seq, rm) > strings.Index(seq, "'"+s.Package+"'") {
			t.Errorf("%s is cleared AFTER its package runs:\n%s", s.ExitRel, seq)
		}
	}

	// Two packages must not record into one file, or the second silently
	// answers for the first.
	if steps[0].ExitRel == steps[1].ExitRel {
		t.Fatal("fixture is degenerate: both steps share an exit path")
	}
}

// TestDetachSequenceQuotesEveryWord is the injection assertion for the layer
// that composes the sequence: these words are joined into a string that is then
// quoted twice on its way to the host, and a word that escaped here escapes
// everywhere downstream.
func TestDetachSequenceQuotesEveryWord(t *testing.T) {
	seq := detachSequence("r-1", "/a 'tree", "/a b/packages", []mutation.PackageStep{{
		Package:   "./a b;c",
		ReportRel: "reports/gremlins/a b;c.json",
		Argv:      []string{"gremlins", "unleash", "./a b;c"},
	}})
	if !strings.Contains(seq, `'./a b;c'`) {
		t.Errorf("the package is not quoted as one word:\n%s", seq)
	}
	if !strings.Contains(seq, `'reports/gremlins/a b;c.json'`) {
		t.Errorf("the report path is not quoted as one word:\n%s", seq)
	}
	for _, want := range []string{`cd '/a '\''tree' ||`, `'./a b;c' >> '/a b/packages'`} {
		if !strings.Contains(seq, want) {
			t.Errorf("the sequence does not hold %s:\n%s", want, seq)
		}
	}
}

// TestDetachSequenceCarriesAScopedStep runs the sequence of a file-scoped step
// and reads back what gremlins was given. Its --exclude-files pattern is built
// from file names, so it can hold any character a shell gives a meaning to.
func TestDetachSequenceCarriesAScopedStep(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not on PATH")
	}
	root, bin := t.TempDir(), t.TempDir()
	for _, name := range []string{"x.go", "it's.go", `"q".go`, "$(id) `id`.go", "c,d.go", "x+(1).go", ";&|.go"} {
		mustWrite(t, filepath.Join(root, "a", name), "package a\n")
	}
	steps, err := (&mutation.Gremlins{ProjectRoot: root, FileScoped: true}).DetachSteps([]string{"a/x.go"})
	if err != nil || len(steps) != 1 {
		t.Fatalf("DetachSteps = %+v, %v; want one step", steps, err)
	}
	if !slices.Contains(steps[0].Argv, "--exclude-files") {
		t.Fatalf("the step is not file-scoped: %q", steps[0].Argv)
	}
	argv := filepath.Join(bin, "argv")
	if err := os.WriteFile(filepath.Join(bin, "gremlins"),
		[]byte("#!/bin/sh\nprintf '%s\\0' gremlins \"$@\" > '"+argv+"'\necho '{}' > \"$3\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	packages := filepath.Join(bin, "packages")
	cmd := exec.Command(bash, "-c", detachSequence("r-1", root, packages, steps))
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the sequence failed: %v\n%s", err, out)
	}
	if got := strings.Split(strings.TrimSuffix(mustRead(t, argv), "\x00"), "\x00"); !slices.Equal(got, steps[0].Argv) {
		t.Errorf("gremlins read\n%q\nwant\n%q", got, steps[0].Argv)
	}
	if got := mustRead(t, packages); got != "0 yes ./a\n" {
		t.Errorf("packages = %q, want the scoped report found", got)
	}
}

// TestParseDetachAtResolvesToTheNextOccurrence is the only reading of a bare
// HH:MM that is ever useful. Typing 02:00 at 23:00 means tomorrow morning; a
// parse that resolved it to today would schedule a run 21 hours in the past,
// and the host-side comparison would start it immediately — the exact opposite
// of what was asked, silently.
func TestParseDetachAtResolvesToTheNextOccurrence(t *testing.T) {
	now := time.Date(2026, 8, 30, 23, 0, 0, 0, time.UTC)
	got, err := parseDetachAt("02:00", now)
	if err != nil {
		t.Fatalf("parseDetachAt: %v", err)
	}
	if !got.After(now) {
		t.Errorf("02:00 typed at 23:00 resolved to %v, which is not after now", got)
	}
	if got.Day() != 31 || got.Hour() != 2 {
		t.Errorf("02:00 typed at 23:00 resolved to %v, want the 31st at 02:00", got)
	}

	// Later today stays today rather than jumping a day.
	morning := time.Date(2026, 8, 30, 1, 0, 0, 0, time.UTC)
	got, err = parseDetachAt("02:00", morning)
	if err != nil {
		t.Fatal(err)
	}
	if got.Day() != 30 || got.Hour() != 2 {
		t.Errorf("02:00 typed at 01:00 resolved to %v, want the same day", got)
	}
}

// TestParseDetachAtAcceptsAnInstantAndRefusesNonsense: an explicit RFC3339 is
// the unambiguous form, and anything else must be refused rather than silently
// treated as "now" — a misparse that dispatched immediately would spend the
// host's night on a run the user asked to defer.
func TestParseDetachAtAcceptsAnInstantAndRefusesNonsense(t *testing.T) {
	want := time.Date(2026, 8, 31, 2, 0, 0, 0, time.UTC)
	got, err := parseDetachAt("2026-08-31T02:00:00Z", time.Now())
	if err != nil {
		t.Fatalf("parseDetachAt: %v", err)
	}
	if !got.Equal(want) {
		t.Errorf("parseDetachAt = %v, want %v", got, want)
	}

	for _, bad := range []string{"tonight", "2am", "25:00", "-1"} {
		if _, err := parseDetachAt(bad, time.Now()); err == nil {
			t.Errorf("parseDetachAt accepted %q", bad)
		}
	}

	// Empty is not an error — it is the absence of a schedule.
	zero, err := parseDetachAt("", time.Now())
	if err != nil || !zero.IsZero() {
		t.Errorf("an empty --at should mean no schedule, got %v / %v", zero, err)
	}
}

// TestGremlinsAdapterNamesTheGapRatherThanDispatchingHalfARun: a phase whose
// changes are half TypeScript would otherwise get a detached run measuring only
// its Go half, collected later as though it were the whole thing.
func TestGremlinsAdapterNamesTheGapRatherThanDispatchingHalfARun(t *testing.T) {
	if _, err := gremlinsAdapter(nil); err == nil {
		t.Fatal("a detached dispatch with no gremlins leg was accepted")
	} else if !strings.Contains(err.Error(), "gremlins") {
		t.Errorf("the refusal does not say which leg is supported: %v", err)
	}

	g := &mutation.Gremlins{}
	got, err := gremlinsAdapter([]mutation.Adapter{g})
	if err != nil {
		t.Fatalf("gremlinsAdapter: %v", err)
	}
	if got != g {
		t.Error("gremlinsAdapter returned a different adapter than the one configured")
	}
}

// detachCmdRepo is the fixture the command-level tests need: a real repo with
// a phase, a recorded change set, and a stubbed adapter list whose tuning the
// caller chooses. Returns the repo dir.
func detachCmdRepo(t *testing.T, phaseID string, tuning mutationTuning) string {
	t.Helper()
	dir := scopedVerifyRepo(t, phaseID)
	phaseSpec(t, phaseID)
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 1 > 0 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits a.go")
	if err := runCmd(t, Changes(), "record", phaseID, "t-1", "--files", "a.go"); err != nil {
		t.Fatal(err)
	}
	mustSetBase(t, phaseID, "base")

	prev := configuredAdaptersFn
	configuredAdaptersFn = func(_ *project.Project, _ string, _ bool, _ string, _ remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
		return []mutation.Adapter{&mutation.Gremlins{ProjectRoot: dir}}, tuning, nil
	}
	t.Cleanup(func() { configuredAdaptersFn = prev })
	return dir
}

// TestVerifyDetachRefusesWithNoHostThroughTheCommand drives Verify's own RunE
// rather than dispatchDetached, which is what every other dispatch test does.
//
// The wiring between the flag and the guards had no test at all — 12 in-hunk
// survivors sat in that branch — so a refactor that dropped the
// detachRequiresAHost call would have gone unnoticed while the helper's own
// test kept passing.
func TestVerifyDetachRefusesWithNoHostThroughTheCommand(t *testing.T) {
	detachCmdRepo(t, "detachcmd", mutationTuning{}) // no Target: nothing granted
	rec := &detachRecorder{}
	rec.install(t)

	err := runCmd(t, Verify(), "detachcmd", "--detach")
	if err == nil {
		t.Fatal("--detach was accepted with no granted host")
	}
	if !strings.Contains(err.Error(), "dross remote grant") {
		t.Errorf("the refusal does not name the fix: %v", err)
	}
	if len(rec.scripts) != 0 || len(rec.syncs) != 0 {
		t.Errorf("a refused --detach still touched the host: %d syncs, %d spawns",
			len(rec.syncs), len(rec.scripts))
	}
}

// TestVerifyDetachRejectsABadAtThroughTheCommand pins the --at call site. A
// misparse that fell through to an immediate dispatch would spend the host's
// night on a run the user asked to defer, and say nothing.
func TestVerifyDetachRejectsABadAtThroughTheCommand(t *testing.T) {
	detachCmdRepo(t, "detachcmd", mutationTuning{Target: detachTarget()})
	rec := &detachRecorder{}
	rec.install(t)

	err := runCmd(t, Verify(), "detachcmd", "--detach", "--at", "tonight")
	if err == nil {
		t.Fatal("--at tonight was accepted")
	}
	if !strings.Contains(err.Error(), "--at") {
		t.Errorf("the refusal does not name the flag: %v", err)
	}
	if len(rec.scripts) != 0 {
		t.Error("a bad --at still started a run")
	}
}

// TestVerifyDetachDispatchesThroughTheCommand is the positive half: the flag
// reaches dispatchDetached with a schedule parsed and an adapter resolved.
func TestVerifyDetachDispatchesThroughTheCommand(t *testing.T) {
	dir := detachCmdRepo(t, "detachcmd", mutationTuning{Target: detachTarget()})
	rec := &detachRecorder{}
	rec.install(t)
	want, err := treefp.MeasuredTree(dir)
	if err != nil {
		t.Fatal(err)
	}

	if err := runCmd(t, Verify(), "detachcmd", "--detach", "--at", "02:00"); err != nil {
		t.Fatalf("dross verify --detach: %v", err)
	}
	if len(rec.scripts) != 1 {
		t.Fatalf("want exactly one dispatch, got %d", len(rec.scripts))
	}
	got, err := findDetachedRun(filepath.Join(dir, RootDirName), dir, "detachcmd")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("the command dispatched but recorded nothing")
	}
	if !got.Scheduled() {
		t.Error("--at reached the command but no schedule was recorded")
	}
	if got.State != "scheduled" {
		t.Errorf("state = %q, want scheduled", got.State)
	}
	// The real capture is wired into the command: the record carries the
	// tree the dispatch pushed.
	if got.MeasuredTree != want.Tree || got.MeasuredCommit != want.Commit {
		t.Errorf("record carries %s@%s, want the dispatched tree %s@%s", got.MeasuredTree, got.MeasuredCommit, want.Tree, want.Commit)
	}
}

// TestVerifyStatusAndCancelThroughTheCommand covers verifyStatus's own RunE,
// including the --cancel branch that chooses between listing and tearing down.
func TestVerifyStatusAndCancelThroughTheCommand(t *testing.T) {
	dir := detachCmdRepo(t, "detachcmd", mutationTuning{Target: detachTarget()})
	root := filepath.Join(dir, RootDirName)
	if err := recordDetachedRun(root, dir, detachedRun{
		Phase: "detachcmd", RunID: "r-1", Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-1", DispatchedAt: time.Now().UTC(), State: "running",
	}); err != nil {
		t.Fatal(err)
	}
	stubStatus(t, remote.RunStatus{DirExists: true, State: "running"}, nil)

	var out string
	if err := runCmdCapturing(t, &out, Verify(), "status"); err != nil {
		t.Fatalf("verify status: %v", err)
	}
	if !strings.Contains(out, "detachcmd") || !strings.Contains(out, "helicon") {
		t.Errorf("status did not list the run:\n%s", out)
	}

	calls := stubCancel(t, nil)
	if err := runCmdCapturing(t, &out, Verify(), "status", "--cancel", "detachcmd"); err != nil {
		t.Fatalf("verify status --cancel: %v", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("--cancel did not reach the host: %d calls", len(*calls))
	}
	got, err := findDetachedRun(root, dir, "detachcmd")
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Error("--cancel through the command left the record behind")
	}
}

// --- the host lock's holder ---------------------------------------------------

// TestDispatchStampsTheHolder is c-3 for the detached leg: the identity the
// host sees is the identity `verify status` looks the run up by. A holder
// stamped with any other run id would make "waiting on me" and "waiting on
// another run" indistinguishable.
func TestDispatchStampsTheHolder(t *testing.T) {
	root := chdirDross(t)
	rec := &detachRecorder{}
	rec.install(t)

	if err := dispatchDetached(root, "dross", "remote-run-detach", detachStepsFixture(), detachTarget(), time.Time{}); err != nil {
		t.Fatalf("dispatchDetached: %v", err)
	}
	got, err := findDetachedRun(root, filepath.Dir(root), "remote-run-detach")
	if err != nil || got == nil {
		t.Fatalf("no run recorded: %v", err)
	}
	if len(rec.targets) != 1 {
		t.Fatalf("want one spawn, got %d", len(rec.targets))
	}
	h := rec.targets[0].Lock.Holder
	if h.RunID != got.RunID {
		t.Errorf("holder run id %q != recorded run id %q", h.RunID, got.RunID)
	}
	if h.Project != "dross" || h.Phase != "remote-run-detach" {
		t.Errorf("holder = %+v, want project dross / phase remote-run-detach", h)
	}
	if !rec.targets[0].Lock.Wait.Forever {
		t.Error("a detached run does not wait forever for the host")
	}
	// Inside the quoted job the record's words carry the '\'' escape.
	for _, want := range []string{`project='\''dross'\''`, `phase='\''remote-run-detach'\''`, `run='\''` + got.RunID + `'\''`} {
		if !strings.Contains(rec.scripts[0], want) {
			t.Errorf("the dispatched script lacks %s:\n%s", want, rec.scripts[0])
		}
	}
	// The record starts as scheduled whether or not there is an --at.
	if got.State != "scheduled" {
		t.Errorf("recorded state = %q, want scheduled", got.State)
	}
}

// TestDispatchRefusesAFlocklessHost: the probe goes through the same seam
// doctor uses, BEFORE the push, so the user learns on the laptop — with the
// doctor wording — rather than from a host log after the tree crossed.
func TestDispatchRefusesAFlocklessHost(t *testing.T) {
	root := chdirDross(t)
	rec := &detachRecorder{missing: []string{"flock"}}
	rec.install(t)

	err := dispatchDetached(root, "dross", "remote-run-detach", detachStepsFixture(), detachTarget(), time.Time{})
	if err == nil {
		t.Fatal("a flock-less host was dispatched to")
	}
	for _, want := range []string{"flock is not installed on helicon", "dross doctor"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q: %v", want, err)
		}
	}
	if len(rec.syncs) != 0 || len(rec.scripts) != 0 {
		t.Errorf("a refused dispatch still touched the host: %v", rec.order)
	}
	if got, _ := findDetachedRun(root, filepath.Dir(root), "remote-run-detach"); got != nil {
		t.Error("a refused dispatch recorded a run")
	}

	// A healthy probe proceeds, probe first.
	rec2 := &detachRecorder{}
	rec2.install(t)
	if err := dispatchDetached(root, "dross", "remote-run-detach", detachStepsFixture(), detachTarget(), time.Time{}); err != nil {
		t.Fatalf("dispatchDetached: %v", err)
	}
	if strings.Join(rec2.order, " ") != dispatchOrder {
		t.Errorf("order = %v, want %s", rec2.order, dispatchOrder)
	}
	if strings.Join(rec2.probed, ",") != "flock" {
		t.Errorf("probed for %v, want [flock]", rec2.probed)
	}
}
