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
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationtiming"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// earlierRun is what the host of the phase's recorded run answers about it.
type earlierRun struct {
	st     remote.RunStatus
	stErr  error
	log    string // as the script that reads it prints it
	logErr error
	// down is a host that answers no script at all.
	down string
	// onStep is detachRecorder's.
	onStep func(step string)
	// logs is the hosts a log was read from.
	logs []string
}

// over is a verify with e behind the recorded run. l.rec is what else it did on a
// host.
func (l *twoLegs) over(e *earlierRun, args ...string) (string, error) {
	l.t.Helper()
	l.host = slices.Contains(args, "--detach")
	l.rec = &detachRecorder{status: func() (remote.RunStatus, error) { return e.st, e.stErr }, onStep: e.onStep}
	l.rec.install(l.t)
	other := cleanupScript
	cleanupScript = func(tg remote.Target, script string) (string, error) {
		if strings.Contains(script, "runlog=") {
			e.logs = append(e.logs, tg.Host)
			return e.log, e.logErr
		}
		out, err := other(tg, script)
		if tg.Host == e.down {
			return "", errUnreachable
		}
		return out, err
	}
	var out string
	err := runCmdCapturing(l.t, &out, Verify(), append([]string{l.id}, args...)...)
	return out, err
}

// resumed is over, which must work.
func (l *twoLegs) resumed(e *earlierRun, args ...string) string {
	l.t.Helper()
	out, err := l.over(e, args...)
	if err != nil {
		l.t.Fatalf("verify %v: %v\n%s", args, err, out)
	}
	return out
}

// logThatFinished is the log of a run that was done with files, all of them in
// pkg, well before it ended.
func (l *twoLegs) logThatFinished(runID string, files ...string) *gremlinsLog {
	l.t.Helper()
	g := &gremlinsLog{runID: runID}
	g.start(1000, "./pkg")
	for _, f := range files {
		g.results(l.sitesOf(f), "KILLED", "KILLED")
	}
	g.beat(1010)
	g.beat(1200)
	return g
}

// diedAfter is a run that died once it was done with files.
func (l *twoLegs) diedAfter(runID string, files ...string) *earlierRun {
	l.t.Helper()
	return &earlierRun{st: died(), log: framedLog(l.logThatFinished(runID, files...).String())}
}

// endings is the ways a run can end short of its results, each after files.
func (l *twoLegs) endings(runID string, files ...string) map[string]*earlierRun {
	l.t.Helper()
	failed := l.logThatFinished(runID, files...)
	// The last thing a failed package says is when it counts as having ended.
	failed.WriteString("the tool gave up\n")
	failed.end(1210, "./pkg", 1, "no")
	short := l.diedAfter(runID, files...)
	short.st = cutShort()
	return map[string]*earlierRun{
		"dead":           l.diedAfter(runID, files...),
		"failed package": {st: packageFailed(), log: framedLog(failed.String())},
		"cut short":      short,
	}
}

// wantPlan checks which files the recorded run was sent to measure and to carry.
func (l *twoLegs) wantPlan(measure, carry []string) *localstore.DetachedRun {
	l.t.Helper()
	run := l.record()
	if run == nil {
		l.t.Fatal("no run is recorded")
	}
	plan, err := openDetachPlan(l.dir, *run, "")
	if err != nil {
		l.t.Fatal(err)
	}
	if !slices.Equal(plan.Files, measure) || !slices.Equal(plan.Carry, carry) {
		l.t.Errorf("the plan measures %q and carries %q, want %q and %q", plan.Files, plan.Carry, measure, carry)
	}
	return run
}

// wantNotResumed: out says once why runID is not resumed, and nothing else of it.
func wantNotResumed(t *testing.T, out, runID, why string) {
	t.Helper()
	if strings.Count(out, "resuming run ") != 1 || !strings.Contains(out, "not resuming run "+runID+": ") || !strings.Contains(out, why) {
		t.Errorf("want one line that %s is not resumed because %q:\n%s", runID, why, out)
	}
}

func (l *twoLegs) wantUntouchedHost() {
	l.t.Helper()
	if len(l.rec.order) != 0 {
		l.t.Errorf("the host saw %v, want nothing", l.rec.order)
	}
}

// TestDetachMeasuresOnlyWhatTheRunHadNotFinished, with no flag, however the run
// ended, and the collect then has both.
func TestDetachMeasuresOnlyWhatTheRunHadNotFinished(t *testing.T) {
	for _, name := range []string{"dead", "failed package", "cut short"} {
		t.Run(name, func(t *testing.T) {
			l := twoLegsRepo(t, "resume", nil, "pkg/a.go", "pkg/b.go")
			_, first := l.dispatched()
			// Half an hour a mutant. Both files have two.
			if note := mutationtiming.RecordPackages(l.dir, "helicon", map[string]mutationtiming.Sample{
				"./pkg": {Run: "r-seed", At: time.Now().UTC(), ElapsedSec: 3600, Mutants: 2, Workers: 3},
			}); note != "" {
				t.Fatal(note)
			}
			e := l.endings(first.RunID, "pkg/a.go")[name]
			out := l.resumed(e, "--detach")

			if len(l.rec.scripts) != 1 {
				t.Fatalf("%d runs were started, want one", len(l.rec.scripts))
			}
			if script := l.rec.scripts[0]; !strings.Contains(script, `a\.go`) || strings.Contains(script, `b\.go`) {
				t.Errorf("the host was not given b.go alone:\n%s", script)
			}
			next := l.wantPlan([]string{"pkg/b.go"}, []string{"pkg/a.go"})
			if next.RunID == first.RunID || next.Retained == nil || next.Retained.RunDir != first.RunDir {
				t.Errorf("the record is %+v, want a new run that keeps the first one's log", next)
			}
			if want := "resuming run " + first.RunID + " on helicon: reusing 1 file(s), measuring 1\n"; strings.Count(out, "resuming run") != 1 || !strings.Contains(out, want) {
				t.Errorf("want one line %q:\n%s", want, out)
			}
			if !strings.Contains(out, "total 2 sites\n") || next.ETAMinutes != 60 {
				t.Errorf("the estimate is %d minutes, want b.go's 60 alone:\n%s", next.ETAMinutes, out)
			}
			if len(l.rec.asked) != 1 || !slices.Equal(e.logs, []string{"helicon"}) {
				t.Errorf("the state was read %d times and the log from %v, want each once", len(l.rec.asked), e.logs)
			}

			l.hostFinished(l.rec.scripts[0])
			collectCapturing(t, l.id)
			tests, _ := carryRecord(t, l.dir, l.id)
			a, b := rowOf(tests, "pkg/a.go"), rowOf(tests, "pkg/b.go")
			if !a.Carried || a.Killed != 2 || a.Tree != first.MeasuredTree || !a.MeasuredAt.Equal(first.DispatchedAt) || a.MeasuredOn != "helicon" {
				t.Errorf("a.go = %+v, want the first run's result", a)
			}
			if b.Carried || b.Killed != 1 || !b.MeasuredAt.Equal(next.DispatchedAt) {
				t.Errorf("b.go = %+v, want the second run's result", b)
			}
			if n := len(timingLoad(t, l.dir)["helicon"].Packages["./pkg"]); n != 1 {
				t.Errorf("the package has %d rates, want the seeded one: it was measured in part", n)
			}
		})
	}
}

// TestAttachedResumesAsDetachDoes: one dead run, given to both.
func TestAttachedResumesAsDetachDoes(t *testing.T) {
	l := twoLegsRepo(t, "bothresume", nil, "pkg/a.go", "pkg/b.go")
	_, first := l.dispatched()
	localToml := filepath.Join(l.root(), LocalFile)
	before := mustRead(t, localToml)

	detached := l.resumed(l.diedAfter(first.RunID, "pkg/a.go"), "--detach")
	l.wantPlan([]string{"pkg/b.go"}, []string{"pkg/a.go"})

	mustWrite(t, localToml, before)
	leg := goLeg()
	useCarryLegs(t, leg, l.ts)
	attached := l.resumed(l.diedAfter(first.RunID, "pkg/a.go"))
	wantFiles(t, "attached", leg.last(t), "pkg/b.go")
	l.wantOnlyRetired(first)
	if d, a := planBlock(t, detached), planBlock(t, attached); !slices.Equal(d, a) {
		t.Errorf("--detach plans %q, and an attached verify %q", d, a)
	}
	if !strings.Contains(attached, "resuming run "+first.RunID+" on helicon: reusing 1 file(s), measuring 1\n") {
		t.Errorf("the attached verify does not say what it resumes:\n%s", attached)
	}
	tests, _ := carryRecord(t, l.dir, l.id)
	if a, b := rowOf(tests, "pkg/a.go"), rowOf(tests, "pkg/b.go"); !a.Carried || a.Tree != first.MeasuredTree || a.MeasuredOn != "helicon" || b.Carried || b.Killed != 1 {
		t.Errorf("a.go = %+v, b.go = %+v; want the dead run's and this one's", a, b)
	}
}

// TestAttachedResumeRecordsNoRate: a real gremlins leg over one file of two.
func TestAttachedResumeRecordsNoRate(t *testing.T) {
	l := twoLegsRepo(t, "resumerate", nil, "pkg/a.go", "pkg/b.go")
	_, first := l.dispatched()
	l.resumed(l.diedAfter(first.RunID, "pkg/a.go"))
	if h, _ := mutationtiming.Load(l.dir); len(h["local"].Packages["./pkg"]) != 0 {
		t.Errorf("a part of the package was recorded as its rate: %+v", h["local"])
	}
	l.resumed(&earlierRun{}, "--full")
	if n := len(timingLoad(t, l.dir)["local"].Packages["./pkg"]); n != 1 {
		t.Errorf("fixture: the whole package left %d rates, want 1", n)
	}
}

// TestResumeMeasuresWhatChangedSince the run was dispatched, finished or not.
func TestResumeMeasuresWhatChangedSince(t *testing.T) {
	l := twoLegsRepo(t, "resumeedit", nil, "pkg/a.go", "pkg/b.go")
	_, first := l.dispatched()
	e := l.diedAfter(first.RunID, "pkg/a.go")
	l.edit("pkg/a.go", "2 > 1")
	out := l.resumed(e, "--detach")
	l.wantPlan([]string{"pkg/a.go", "pkg/b.go"}, nil)
	want := []string{"2 file(s), carrying 0", "  re-measuring pkg/a.go: it changed since it was measured", "  re-measuring pkg/b.go: no earlier run is recorded"}
	if got := planBlock(t, out); !slices.Equal(got, want) {
		t.Errorf("the plan was printed as %q, want %q", got, want)
	}
	wantNotResumed(t, out, first.RunID, "no result of the files it finished can be carried")
}

// TestDetachWithEverythingFinishedStaysHere: the record is written from the log, and
// no host is asked for.
func TestDetachWithEverythingFinishedStaysHere(t *testing.T) {
	for _, name := range []string{"dead", "failed package"} {
		t.Run(name, func(t *testing.T) {
			l := twoLegsRepo(t, "allfinished", nil, "pkg/a.go", "pkg/b.go")
			_, first := l.dispatched()
			e := l.endings(first.RunID, "pkg/a.go", "pkg/b.go")[name]
			asked := l.asked
			l.hostErr = errors.New("no host answers")
			out := l.resumed(e, "--detach")
			l.wantOnlyRetired(first)
			if l.asked != asked {
				t.Error("a host was asked for")
			}
			for _, want := range []string{"reusing 2 file(s), measuring 0\n", "nothing is dispatched"} {
				if !strings.Contains(out, want) {
					t.Errorf("the output does not say %q:\n%s", want, out)
				}
			}
			tests, v := carryRecord(t, l.dir, l.id)
			for _, f := range []string{"pkg/a.go", "pkg/b.go"} {
				if row := rowOf(tests, f); !row.Carried || row.Killed != 2 || row.Tree != first.MeasuredTree {
					t.Errorf("%s = %+v, want what the run measured", f, row)
				}
			}
			if v.Summary.MutantsKilled != 4 || v.Summary.MeasuredOn != "helicon" {
				t.Errorf("summary %+v, want four kills, measured on helicon", v.Summary)
			}
		})
	}
}

// TestThirdRunHasWhatBothBeforeItFinished, though the first one's host is off. The
// second finished one file, or nothing at all.
func TestThirdRunHasWhatBothBeforeItFinished(t *testing.T) {
	const a, b, c = "pkg/a.go", "pkg/b.go", "pkg/c.go"
	setup := func(t *testing.T) (l *twoLegs, one, two *localstore.DetachedRun) {
		l = twoLegsRepo(t, "threeruns", nil, a, b, c)
		_, one = l.dispatched()
		one.Host, one.Workdir, one.TreeDir = "anachryon", "/srv/x", ""
		rerecord(t, l.root(), *one)
		l.resumed(l.diedAfter(one.RunID, a), "--detach")
		return l, one, l.wantPlan([]string{b, c}, []string{a})
	}
	t.Run("one file", func(t *testing.T) {
		l, one, two := setup(t)
		e := l.diedAfter(two.RunID, b)
		e.down = "anachryon"
		var out string
		captureStderr(t, func() { out = l.resumed(e, "--detach") })
		l.wantPlan([]string{c}, []string{a, b})
		if len(l.rec.asked) != 1 || !strings.HasPrefix(l.rec.asked[0], "helicon:") || !slices.Equal(e.logs, []string{"helicon"}) {
			t.Errorf("the state was read from %v and the log from %v, want helicon's alone", l.rec.asked, e.logs)
		}
		if !strings.Contains(out, "resuming run "+two.RunID+" on helicon: reusing 2 file(s), measuring 1\n") {
			t.Errorf("the output does not count both files:\n%s", out)
		}
		l.hostFinished(l.rec.scripts[0])
		collectCapturing(t, l.id)
		tests, _ := carryRecord(t, l.dir, l.id)
		if row := rowOf(tests, a); !row.MeasuredAt.Equal(one.DispatchedAt) || row.MeasuredOn != "anachryon" {
			t.Errorf("a.go = %+v, want the first run's", row)
		}
		if row := rowOf(tests, b); !row.MeasuredAt.Equal(two.DispatchedAt) || row.MeasuredOn != "helicon" {
			t.Errorf("b.go = %+v, want the second run's", row)
		}
	})
	t.Run("nothing", func(t *testing.T) {
		l, _, two := setup(t)
		out := l.resumed(&earlierRun{st: died(), log: "\nrunlog=missing\n"}, "--detach")
		l.wantPlan([]string{b, c}, []string{a})
		for _, want := range []string{"resuming run " + two.RunID + " on helicon: reusing 1 file(s), measuring 2\n", "  run " + two.RunID + " added nothing", "its log is missing"} {
			if !strings.Contains(out, want) {
				t.Errorf("the output does not say %q:\n%s", want, out)
			}
		}
	})
}

// TestResumeCountsNothingTheRecordHas: the run was told to reuse b.go, which
// tests.json has as well, and a.go has a newer result there or none in the run.
func TestResumeCountsNothingTheRecordHas(t *testing.T) {
	setup := func(t *testing.T) (*twoLegs, *localstore.DetachedRun) {
		l := twoLegsRepo(t, "recordhas", nil, "pkg/a.go", "pkg/b.go")
		l.attached()
		l.edit("pkg/a.go", "2 > 1")
		_, run := l.dispatched()
		return l, run
	}
	t.Run("the run added nothing", func(t *testing.T) {
		l, run := setup(t)
		out := l.resumed(&earlierRun{st: died(), log: "\nrunlog=missing\n"}, "--detach")
		wantNotResumed(t, out, run.RunID, "its log is missing from helicon")
		l.wantPlan([]string{"pkg/a.go"}, []string{"pkg/b.go"})
	})
	t.Run("the record is newer", func(t *testing.T) {
		l, run := setup(t)
		l.attached("--full")
		newer, _ := carryRecord(t, l.dir, l.id)
		e := l.diedAfter(run.RunID, "pkg/a.go")
		l.edit("pkg/b.go", "2 > 1")
		out := l.resumed(e, "--detach")
		wantNotResumed(t, out, run.RunID, "or each has one as new on record")
		next := l.wantPlan([]string{"pkg/b.go"}, []string{"pkg/a.go"})
		plan, err := openDetachPlan(l.dir, *next, "")
		if err != nil {
			t.Fatal(err)
		}
		if got, want := rowOf(plan.Prior, "pkg/a.go"), rowOf(newer, "pkg/a.go"); !got.MeasuredAt.Equal(want.MeasuredAt) || got.Killed != 1 {
			t.Errorf("the plan holds %+v for a.go, want the newer %+v", got, want)
		}
	})
	t.Run("the run added a file", func(t *testing.T) {
		l, run := setup(t)
		out := l.resumed(l.diedAfter(run.RunID, "pkg/a.go"), "--detach")
		l.wantOnlyRetired(run)
		if !strings.Contains(out, "reusing 2 file(s), measuring 0\n") {
			t.Errorf("the count is not of what the run holds:\n%s", out)
		}
	})
}

// TestVerifyFallsBackToTheNormalPlan and says why, once.
func TestVerifyFallsBackToTheNormalPlan(t *testing.T) {
	alive := remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive}
	unmarked := framedLog("      KILLED CONDITIONALS_BOUNDARY at a.go:3:26\n")
	for _, tc := range []struct {
		name  string
		state string // recorded by an earlier command
		e     earlierRun
		args  []string
		why   string
		// after is the run's state once an attached verify has left it on record.
		after string
	}{
		{"detach, log missing", "", earlierRun{st: died(), log: "\nrunlog=missing\n"}, []string{"--detach"}, "its log is missing", ""},
		{"detach, no marks", "", earlierRun{st: died(), log: unmarked}, []string{"--detach"}, "dispatched by an earlier dross", ""},
		{"detach, unreachable, seen dead", stateDead, earlierRun{stErr: errUnreachable}, []string{"--detach"}, "before its state could be read", ""},
		{"detach, unreachable, seen failed", stateFailed, earlierRun{stErr: errUnreachable}, []string{"--detach"}, "before its state could be read", ""},
		{"attached, unreachable", "", earlierRun{stErr: errUnreachable}, nil, "before its state could be read", "scheduled"},
		{"attached, alive", "", earlierRun{st: alive}, nil, "it is still running", "scheduled"},
		{"attached, connection lost", "", earlierRun{st: died(), logErr: errUnreachable}, nil, "before its log could be read", stateDead},
		{"attached, log unreadable", "", earlierRun{st: died(), log: "runlog=begin\n\nrunlog=unreadable\n"}, nil, "could not read the run's log", stateDead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := twoLegsRepo(t, "fallback", nil, "pkg/a.go", "pkg/b.go")
			_, first := l.dispatched()
			if tc.state != "" {
				if err := localstore.SetDetachedRunState(l.root(), l.dir, l.id, first.RunID, tc.state); err != nil {
					t.Fatal(err)
				}
			}
			out := l.resumed(&tc.e, tc.args...)
			wantNotResumed(t, out, first.RunID, tc.why)
			if want := []string{"2 file(s), carrying 0", "  re-measuring pkg/a.go, pkg/b.go: no earlier run is recorded"}; !slices.Equal(planBlock(t, out), want) {
				t.Errorf("the plan was printed as %q, want %q", planBlock(t, out), want)
			}
			if tc.args != nil {
				if next := l.wantPlan([]string{"pkg/a.go", "pkg/b.go"}, nil); next.RunID == first.RunID {
					t.Error("the run was not replaced")
				}
				return
			}
			l.wantUntouchedHost()
			want := *first
			want.State = tc.after
			if got := l.record(); !reflect.DeepEqual(*got, want) {
				t.Errorf("the run's record is %+v, want %+v", got, want)
			}
		})
	}
}

// TestFullAndSkipReuseNothing, so the host has nothing to say to them. A --detach
// has to know all the same whether the run may be replaced.
func TestFullAndSkipReuseNothing(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		status int
	}{
		{[]string{"--full"}, 0},
		{[]string{"--skip-mutation"}, 0},
		{[]string{"--skip-mutation", "--full"}, 0},
		{[]string{"--full", "--detach"}, 1},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			l := twoLegsRepo(t, "fullskip", nil, "pkg/a.go", "pkg/b.go")
			_, first := l.dispatched()
			e := l.diedAfter(first.RunID, "pkg/a.go")
			out := l.resumed(e, tc.args...)
			if len(l.rec.asked) != tc.status || len(e.logs) != 0 {
				t.Errorf("the state was read %d times and the log %d, want %d and 0", len(l.rec.asked), len(e.logs), tc.status)
			}
			if slices.Contains(tc.args, "--skip-mutation") {
				if strings.Contains(out, "resuming") {
					t.Errorf("a run that measures nothing speaks of resuming:\n%s", out)
				}
				return
			}
			wantNotResumed(t, out, first.RunID, "--full was passed")
			if got := planBlock(t, out)[0]; got != "2 file(s), carrying 0" {
				t.Errorf("the plan is %q", got)
			}
			if replaced := l.record().RunID != first.RunID; replaced != (tc.status == 1) {
				t.Errorf("the run was replaced: %v", replaced)
			}
		})
	}
}

// TestUnreadableRecordSparesTheRunsResults: only a file with no other result is
// measured because of it.
func TestUnreadableRecordSparesTheRunsResults(t *testing.T) {
	for _, broken := range []string{verify.TestsFile, verify.VerifyFile} {
		t.Run(broken, func(t *testing.T) {
			l := twoLegsRepo(t, "unreadable", nil, "pkg/a.go", "pkg/b.go")
			l.attached()
			_, first := l.dispatched("--full")
			tests, toml := verify.FilePaths(l.root(), l.id)
			path := map[string]string{verify.TestsFile: tests, verify.VerifyFile: toml}[broken]
			mustWrite(t, path, "{ broken")

			var out string
			captureStderr(t, func() { out = l.resumed(l.diedAfter(first.RunID, "pkg/a.go"), "--detach") })
			l.wantPlan([]string{"pkg/b.go"}, []string{"pkg/a.go"})
			want := []string{"1 file(s), carrying 1", "  re-measuring pkg/b.go: the earlier run's " + broken + " could not be read"}
			if got := planBlock(t, out); !slices.Equal(got, want) {
				t.Errorf("the plan was printed as %q, want %q", got, want)
			}
		})
	}
}

// TestDispatchReplacesOnlyTheRunItPlannedFrom: what happens to the record while the
// plan is made refuses it before anything is sent.
func TestDispatchReplacesOnlyTheRunItPlannedFrom(t *testing.T) {
	// between runs do once the plan is made, when the host is chosen.
	between := func(t *testing.T, do func()) {
		choose := configuredAdaptersFn
		t.Cleanup(func() { configuredAdaptersFn = choose })
		configuredAdaptersFn = func(p *project.Project, root string, skip bool, id string, w remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
			do()
			return choose(p, root, skip, id, w)
		}
	}
	clearRun := func(t *testing.T, l *twoLegs) {
		if _, err := localstore.ClearDetachedRun(l.root(), l.dir, l.id); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		had  bool // a run is on record when the plan is made
		do   func(t *testing.T, l *twoLegs, first localstore.DetachedRun)
		left string // the run on record then
	}{
		{"replaced", true, func(t *testing.T, l *twoLegs, _ localstore.DetachedRun) { replaceMeanwhile(t, l.root(), l.id) }, "r-2"},
		{"cleared", true, func(t *testing.T, l *twoLegs, _ localstore.DetachedRun) { clearRun(t, l) }, ""},
		{"recorded", false, func(t *testing.T, l *twoLegs, first localstore.DetachedRun) { rerecord(t, l.root(), first) }, "r-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := twoLegsRepo(t, "meanwhile", nil, "pkg/a.go", "pkg/b.go")
			_, first := l.dispatched()
			e := l.diedAfter(first.RunID, "pkg/a.go")
			var names []string
			if tc.had {
				names = append(names, first.RunID)
			} else {
				clearRun(t, l)
				first.RunID = "r-2"
			}
			if tc.left != "" {
				names = append(names, tc.left)
			}
			between(t, func() { tc.do(t, l, *first) })
			out, err := l.over(e, "--detach")
			if err == nil {
				t.Fatalf("the run was dispatched:\n%s", out)
			}
			for _, want := range append(names, "Nothing was dispatched") {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to say %q", err, want)
				}
			}
			l.wantUntouchedHost()
			if got := l.record(); (got == nil) != (tc.left == "") || got != nil && got.RunID != tc.left {
				t.Errorf("the record is %+v, want %q's", got, tc.left)
			}
		})
	}

	t.Run("replaced after the start", func(t *testing.T) {
		l := twoLegsRepo(t, "meanwhile", nil, "pkg/a.go", "pkg/b.go")
		_, first := l.dispatched()
		e := l.diedAfter(first.RunID, "pkg/a.go")
		var next detachedRun
		e.onStep = func(step string) {
			if step == "spawn" {
				next = replaceMeanwhile(t, l.root(), l.id)
			}
		}
		_, err := l.over(e, "--detach")
		if err == nil || !strings.Contains(err.Error(), "r-2") {
			t.Errorf("err = %v, want it to name the run that got there first", err)
		}
		if len(l.rec.cancels) != 1 || len(l.rec.targets) != 1 || !strings.Contains(l.rec.cancels[0].script, l.rec.targets[0].Lock.Holder.RunID) {
			t.Errorf("want one cancel, of the run just started: %+v", l.rec.cancels)
		}
		if got := l.record(); got == nil || !reflect.DeepEqual(*got, next) {
			t.Errorf("the record is %+v, want the other's, %+v", got, next)
		}
	})
}

// TestDetachWaitsForResultsItCannotRead: the run is known to be over, and the
// connection went before its log came. Dispatching would throw the results away.
func TestDetachWaitsForResultsItCannotRead(t *testing.T) {
	l := twoLegsRepo(t, "lostlog", nil, "pkg/a.go", "pkg/b.go")
	_, first := l.dispatched()
	asked := l.asked
	out, err := l.over(&earlierRun{st: died(), logErr: errUnreachable}, "--detach")
	if err == nil {
		t.Fatalf("the run was dispatched:\n%s", out)
	}
	for _, want := range []string{"the results of run " + first.RunID + " could not be read", "`dross verify lostlog --detach` again", "`--full`"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to say %q", err, want)
		}
	}
	l.wantUntouchedHost()
	if l.asked != asked {
		t.Error("a host was asked for")
	}
	kept := *first
	kept.State = stateDead // which this command saw, and does not act on
	if got := l.record(); !reflect.DeepEqual(*got, kept) {
		t.Errorf("the run's record is %+v, want %+v", got, kept)
	}
	tests, _ := verify.FilePaths(l.root(), l.id)
	if _, err := os.Stat(tests); !os.IsNotExist(err) {
		t.Errorf("tests.json was written: %v", err)
	}

	out = l.resumed(l.diedAfter(first.RunID, "pkg/a.go"), "--detach")
	l.wantPlan([]string{"pkg/b.go"}, []string{"pkg/a.go"})
	if !strings.Contains(out, "reusing 1 file(s), measuring 1\n") {
		t.Errorf("the same command does not resume the run:\n%s", out)
	}
}

// TestDetachRefusesAHostThatNeverAnswered, and one whose run may be alive, before
// any host is chosen.
func TestDetachRefusesAHostThatNeverAnswered(t *testing.T) {
	l := twoLegsRepo(t, "neverseen", nil, "pkg/a.go")
	_, first := l.dispatched()
	asked := l.asked
	for name, e := range map[string]*earlierRun{
		"unreachable": {stErr: errUnreachable},
		"alive":       {st: remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive}},
	} {
		_, err := l.over(e, "--detach")
		if err == nil || !strings.Contains(err.Error(), first.RunID) || !strings.Contains(err.Error(), "`dross verify status --cancel neverseen`") {
			t.Errorf("%s: err = %v, want a refusal that names the run and how to give it up", name, err)
		}
		l.wantUntouchedHost()
		if got := l.record(); !reflect.DeepEqual(got, first) || l.asked != asked {
			t.Errorf("%s: the record is %+v and a host was asked for %d times, want no change", name, got, l.asked-asked)
		}
	}
}
