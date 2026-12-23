package cmd

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// gremlinsLog writes the log of a detached run as its host has it: gremlins'
// lines, and the marks between them (see mutation.LogMarks).
type gremlinsLog struct {
	strings.Builder
	runID string
}

func (g *gremlinsLog) mark(at int, kind, rest string) {
	fmt.Fprintf(g, "dross-log/1 %s %s %d%s\n", g.runID, kind, at, rest)
}
func (g *gremlinsLog) start(at int, pkg string) { g.mark(at, "start", " "+strconv.Quote(pkg)) }
func (g *gremlinsLog) beat(at int)              { g.mark(at, "beat", "") }
func (g *gremlinsLog) end(at int, pkg string, code int, reported string) {
	g.mark(at, "end", fmt.Sprintf(" %d %s %s", code, reported, strconv.Quote(pkg)))
}

// sitesOf is the mutants of file as it stands in the checkout, named as gremlins
// names them in its package. Every source of a twoLegs has two.
func (l *twoLegs) sitesOf(file string) []mutation.Site {
	l.t.Helper()
	sites, err := mutation.SourceSites(filepath.Base(file), []byte(mustRead(l.t, filepath.Join(l.dir, file))))
	if err != nil || len(sites) != 2 {
		l.t.Fatalf("fixture: %s has the sites %v (%v), want two", file, sites, err)
	}
	return sites
}

// results writes a line for each of the first sites, one per status.
func (g *gremlinsLog) results(sites []mutation.Site, statuses ...string) {
	for i, status := range statuses {
		s := sites[i]
		fmt.Fprintf(g, "%12s %s at %s:%d:%d\n", status, s.Op, s.File, s.Line, s.Column)
	}
}

// framedLog is log as the script that reads it prints it.
func framedLog(log string) string {
	return "Welcome to the host\n\nrunlog=begin\n" + base64.StdEncoding.EncodeToString([]byte(log)) + "\n\nrunlog=end\n"
}

// hostSays has the host answer the log read with out and err, and nothing else.
// It returns the reads there were.
func (l *twoLegs) hostSays(out string, err error) *[]hostCall {
	l.t.Helper()
	fetchReports, fetchLog := detachFetchReports, detachFetchLog
	l.t.Cleanup(func() { detachFetchReports, detachFetchLog = fetchReports, fetchLog })
	detachFetchReports = func(remote.Target, string, []mutation.PackageStep) error {
		l.t.Error("the run's reports were fetched")
		return errors.New("they are gone")
	}
	detachFetchLog = func(remote.Target, string, string) error {
		l.t.Error("the log was fetched as a file")
		return errors.New("not this way")
	}
	return stubCleanup(l.t, func(hostCall) (string, error) { return out, err })
}

// salvage is salvageRun, which must leave this machine as it was.
func (l *twoLegs) salvage(rec localstore.DetachedRun, st remote.RunStatus, statusErr error) salvagedRun {
	l.t.Helper()
	state := func() string {
		return mustRead(l.t, filepath.Join(l.root(), LocalFile)) + mustGit(l.t, l.dir, "status", "--porcelain", "--ignored")
	}
	before := state()
	got := salvageRun(l.dir, rec, st, statusErr)
	if state() != before {
		l.t.Error("reading a run's results changed something here")
	}
	if strings.Contains(got.reason, "\n") {
		l.t.Errorf("the reason takes more than a line: %q", got.reason)
	}
	return got
}

func (l *twoLegs) wantFinished(got salvagedRun, files ...string) {
	l.t.Helper()
	if !slices.Equal(got.finished, files) {
		l.t.Errorf("finished %q, want %q (reason: %q)", got.finished, files, got.reason)
	}
}

func died() remote.RunStatus { st, _ := deadStatus(); return st }

// packageFailed is a run that got to its end, and one of its packages did not.
func packageFailed() remote.RunStatus {
	return remote.RunStatus{DirExists: true, State: "finished", HasExit: true, HasPackages: true, Packages: []remote.PackageResult{
		{Code: 0, Reported: true, Name: "./other"}, {Code: 1, Name: "./pkg"}}}
}

// changedPlan is run's plan after edit.
func changedPlan(t *testing.T, run localstore.DetachedRun, edit func(*detachPlan)) string {
	t.Helper()
	var p detachPlan
	if err := json.Unmarshal([]byte(run.Plan), &p); err != nil {
		t.Fatal(err)
	}
	edit(&p)
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestSalvageFindsTheFinishedFiles, however the run ended, and by its log alone:
// its reports are not asked for. Everything goes by the record. The host granted
// here is another one by now.
func TestSalvageFindsTheFinishedFiles(t *testing.T) {
	l := twoLegsRepo(t, "salvaged", nil, "pkg/a.go", "pkg/b.go", "other/e.go")
	_, run := l.dispatched()
	rec := *run
	rec.Host, rec.Workdir = "anachryon", "/srv/x"
	log := gremlinsLog{runID: rec.RunID}
	log.start(1000, "./other")
	log.results(l.sitesOf("other/e.go"), "KILLED", "KILLED")
	log.end(1010, "./other", 0, "yes")
	log.start(1010, "./pkg")
	log.results(l.sitesOf("pkg/a.go"), "KILLED", "LIVED")
	log.beat(1020)
	log.results(l.sitesOf("pkg/b.go"), "KILLED") // it has another
	log.beat(1200)

	failed := log.String()
	log.end(1210, "./pkg", 1, "no")
	for _, tc := range []struct {
		name string
		st   remote.RunStatus
		log  string
	}{
		{"dead", died(), failed},
		{"failed early", cutShort(), failed},
		{"failed package", packageFailed(), log.String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l.during(t)
			asked := l.hostSays(framedLog(tc.log), nil)
			got := l.salvage(rec, tc.st, nil)
			l.wantFinished(got, "other/e.go", "pkg/a.go")
			if got.reason != "" || got.connectionLost {
				t.Errorf("reason %q (connection lost: %v) beside results", got.reason, got.connectionLost)
			}

			target := remote.Target{Host: "anachryon", Workdir: "/srv/x"}
			script, err := remote.RunLogScript(target, rec.RunDir)
			if err != nil {
				t.Fatal(err)
			}
			if want := []hostCall{{target, script}}; !reflect.DeepEqual(*asked, want) {
				t.Errorf("the host was sent %+v, want one read of the log, %+v", *asked, want)
			}

			if len(got.legs) != 1 {
				t.Fatalf("legs = %+v, want one", got.legs)
			}
			want := verify.FileResult{Killed: 1, Survived: 1, Tree: rec.MeasuredTree, Commit: rec.MeasuredCommit, MeasuredAt: rec.DispatchedAt, MeasuredOn: "anachryon"}
			if row := got.legs[0].FileResults["pkg/a.go"]; row != want || want.Tree == "" || want.MeasuredAt.IsZero() {
				t.Errorf("a.go = %+v, want %+v", row, want)
			}
			if _, ok := got.legs[0].FileResults["pkg/b.go"]; ok || got.legs[0].MeasuredOn != "anachryon" {
				t.Errorf("leg = %+v, want b.go in no row and the record's host", got.legs[0])
			}
		})
	}
}

// TestSalvageOfAFailedPackageInARunCutShort: the failed package decides what the
// run is called, and whatever stopped the run after it can still have spoiled the
// other packages' last results.
func TestSalvageOfAFailedPackageInARunCutShort(t *testing.T) {
	l := twoLegsRepo(t, "bothfailed", nil, "pkg/a.go", "other/e.go")
	_, run := l.dispatched()
	log := gremlinsLog{runID: run.RunID}
	log.start(1000, "./pkg")
	log.end(1010, "./pkg", 1, "no")
	log.start(1010, "./other")
	log.results(l.sitesOf("other/e.go"), "KILLED", "KILLED")
	log.end(1020, "./other", 0, "yes")
	l.hostSays(framedLog(log.String()), nil)

	st := packageFailed()
	l.wantFinished(l.salvage(*run, st, nil), "other/e.go")
	st.ExitCode = 137
	l.wantFinished(l.salvage(*run, st, nil))
}

// TestSalvageExpectsTheMutantsOfTheMeasuredTree: neither an edit that adds some nor
// the loss of the file changes what the run was done with.
func TestSalvageExpectsTheMutantsOfTheMeasuredTree(t *testing.T) {
	l := twoLegsRepo(t, "measuredtree", nil, "pkg/a.go")
	_, run := l.dispatched()
	log := gremlinsLog{runID: run.RunID}
	log.start(1000, "./pkg")
	log.results(l.sitesOf("pkg/a.go"), "KILLED", "KILLED")
	log.beat(1010)
	log.beat(1200)
	l.hostSays(framedLog(log.String()), nil)

	writeScopeFile(t, l.dir, "pkg/a.go", "package x\n\nfunc A(n int) bool { n++; return n > 0 && n < 9 }\n")
	l.wantFinished(l.salvage(*run, died(), nil), "pkg/a.go")
	if err := os.RemoveAll(filepath.Join(l.dir, "pkg")); err != nil {
		t.Fatal(err)
	}
	l.wantFinished(l.salvage(*run, died(), nil), "pkg/a.go")
}

// TestSalvageSaysWhyThereIsNothing: one row per cause, each with a reason of its
// own, and whether asking the host again could change it.
func TestSalvageSaysWhyThereIsNothing(t *testing.T) {
	l := twoLegsRepo(t, "nothing", nil, "pkg/a.go")
	_, run := l.dispatched()
	log := func(write func(*gremlinsLog)) string {
		g := &gremlinsLog{runID: run.RunID}
		write(g)
		return framedLog(g.String())
	}
	whole := log(func(g *gremlinsLog) {
		g.start(1000, "./pkg")
		g.results(l.sitesOf("pkg/a.go"), "KILLED", "KILLED")
		g.beat(1010)
		g.beat(1200)
	})
	l.hostSays(whole, nil)
	l.wantFinished(l.salvage(*run, died(), nil), "pkg/a.go") // what each row takes something from

	with := func(edit func(*localstore.DetachedRun)) localstore.DetachedRun {
		rec := *run
		edit(&rec)
		return rec
	}
	waiting := died()
	waiting.State = "scheduled"
	for _, tc := range []struct {
		name      string
		rec       localstore.DetachedRun
		st        remote.RunStatus
		statusErr error
		out       string
		outErr    error
		want      string
		lost      bool
		noFetch   bool
	}{
		{name: "log missing", out: "\nrunlog=missing\n", want: "its log is missing from helicon"},
		{name: "log empty", out: framedLog(""), want: "its log is empty"},
		{name: "log without marks", out: framedLog("      KILLED CONDITIONALS_BOUNDARY at a.go:3:26\n"), want: "dispatched by an earlier dross"},
		{name: "log unreadable there", out: "runlog=begin\n\nrunlog=unreadable\n", want: "the host could not read the run's log"},
		{name: "plan missing", rec: with(func(r *localstore.DetachedRun) { r.Plan = "" }),
			want: "its record does not say what it was to measure", noFetch: true},
		{name: "plan invalid", rec: with(func(r *localstore.DetachedRun) { r.Plan = "{ broken" }),
			want: "its plan can't be used: invalid character", noFetch: true},
		{name: "plan names a path outside", rec: with(func(r *localstore.DetachedRun) {
			r.Plan = changedPlan(t, *r, func(p *detachPlan) { p.Files = []string{"../outside.go"} })
		}), want: `its plan can't be used: it names "../outside.go"`, noFetch: true},
		{name: "output cut short", out: whole[:len(whole)/2], want: "cut off on the way"},
		{name: "the script failed", outErr: remote.Classify("ssh", "helicon", 127), want: "its log could not be read on helicon"},
		{name: "connection lost after a good status", outErr: errUnreachable,
			want: "the connection to helicon failed before its log could be read", lost: true},
		{name: "host unreachable", statusErr: errUnreachable,
			want: "the connection to helicon failed before its state could be read", lost: true, noFetch: true},
		{name: "host unreachable, seen dead before", rec: with(func(r *localstore.DetachedRun) { r.State = stateDead }), statusErr: errUnreachable,
			want: "the connection to helicon failed before its state could be read", lost: true, noFetch: true},
		{name: "measured tree gone", rec: with(func(r *localstore.DetachedRun) {
			r.MeasuredTree, r.MeasuredCommit = strings.Repeat("1", 40), ""
		}), want: "the tree it measured is gone from this clone", noFetch: true},
		{name: "no measured tree", rec: with(func(r *localstore.DetachedRun) { r.MeasuredTree = "" }),
			want: "its record names no measured tree", noFetch: true},
		{name: "died while it waited", st: waiting, want: "it ended before its first package started", noFetch: true},
		{name: "died before any package", out: log(func(g *gremlinsLog) { g.beat(1000) }), want: "it ended before its first package started"},
		{name: "no file finished", out: log(func(g *gremlinsLog) {
			g.start(1000, "./pkg")
			g.results(l.sitesOf("pkg/a.go"), "KILLED")
			g.beat(1010)
			g.beat(1200)
		}), want: "it finished none of its 1 file(s) — pkg/a.go: 1 of its 2 mutants have no result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l.during(t)
			if tc.rec.RunID == "" {
				tc.rec = *run
			}
			if !tc.st.DirExists && tc.statusErr == nil {
				tc.st = died()
			}
			asked := l.hostSays(tc.out, tc.outErr)
			got := l.salvage(tc.rec, tc.st, tc.statusErr)
			if len(got.legs) != 0 || len(got.finished) != 0 {
				t.Errorf("got %d legs over %v, want nothing", len(got.legs), got.finished)
			}
			if !strings.Contains(got.reason, tc.want) || got.connectionLost != tc.lost {
				t.Errorf("reason %q (connection lost: %v), want %q (%v)", got.reason, got.connectionLost, tc.want, tc.lost)
			}
			if fetched := len(*asked) > 0; fetched == tc.noFetch {
				t.Errorf("the log was fetched %d times", len(*asked))
			}
		})
	}
}

// TestSalvageTakesNothingFromARunThatIsNotOver, or that has a result to collect:
// not even what it was told to reuse.
func TestSalvageTakesNothingFromARunThatIsNotOver(t *testing.T) {
	l := twoLegsRepo(t, "notover", nil, "pkg/a.go", "pkg/b.go")
	l.attached()
	l.edit("pkg/a.go", "2 > 1")
	_, run := l.dispatched()
	finished, _ := finishedStatus()
	left := func(st remote.RunStatus) remote.RunStatus {
		return leftRunning(func() (remote.RunStatus, error) { return st, nil })
	}
	for _, tc := range []struct {
		name, state string
		st          remote.RunStatus
		statusErr   error
		want        string
	}{
		{name: "running", st: remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive}, want: "it is still running"},
		{name: "scheduled", st: remote.RunStatus{DirExists: true, State: "scheduled", Liveness: remote.LivenessAlive}, want: "it has not started yet"},
		{name: "finished", st: finished, want: "it finished, and has not been collected"},
		{name: "uncollectable", state: stateUncollectable, st: finished, want: "a collect found its reports missing or empty"},
		{name: "unconfirmed", st: remote.RunStatus{DirExists: true, State: "running"}, want: "its state can't be confirmed: last recorded as running"},
		{name: "gone", state: stateDead, want: "its directory is gone from helicon"},
		{name: "dead, its tool still running", st: left(died()), want: "something it started is still running on helicon"},
		{name: "failed package, its tool still running", st: left(packageFailed()), want: "something it started is still running on helicon"},
		{name: "cut short, its tool still running", st: left(cutShort()), want: "something it started is still running on helicon"},
		{name: "unreachable, never seen over", statusErr: errUnreachable, want: "the connection to helicon failed"},
		{name: "unreachable, uncollectable", state: stateUncollectable, statusErr: errUnreachable, want: "the connection to helicon failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l.during(t)
			rec := *run
			if tc.state != "" {
				rec.State = tc.state
			}
			asked := l.hostSays(framedLog(""), nil)
			got := l.salvage(rec, tc.st, tc.statusErr)
			if len(got.legs) != 0 || len(got.finished) != 0 || !strings.HasPrefix(got.reason, tc.want) {
				t.Errorf("got %+v, want nothing because %q", got, tc.want)
			}
			if got.connectionLost != (tc.statusErr != nil) {
				t.Errorf("connection lost: %v", got.connectionLost)
			}
			if len(*asked) != 0 {
				t.Errorf("the host was asked for its log: %+v", *asked)
			}
		})
	}
}

// TestSalvageKeepsWhatTheRunWasToldToReuse, whatever became of the run itself:
// b.go and c.ts with the tree, time and host they were first measured at, and
// d.ts, which its tool leaves out.
func TestSalvageKeepsWhatTheRunWasToldToReuse(t *testing.T) {
	l := twoLegsRepo(t, "reused", map[string]string{"pkg/b.go": "LIVED"}, "pkg/a.go", "pkg/b.go", "web/c.ts", "web/d.ts")
	l.ts.excluded = map[string]bool{"web/d.ts": true}
	l.attached()
	first, _ := carryRecord(t, l.dir, l.id)
	l.edit("pkg/a.go", "2 > 1")
	_, run := l.dispatched()
	if run.MeasuredTree == first.MeasuredTree {
		t.Fatal("fixture: both runs measured one tree")
	}
	seenDead := *run
	seenDead.State = stateDead
	log := gremlinsLog{runID: run.RunID}
	log.start(1000, "./pkg")
	log.results(l.sitesOf("pkg/a.go"), "KILLED", "KILLED")
	log.beat(1010)
	log.beat(1200)

	reused := []string{"pkg/b.go", "web/c.ts", "web/d.ts"}
	for _, tc := range []struct {
		name      string
		rec       localstore.DetachedRun
		statusErr error
		out       string
		outErr    error
		finished  []string
		reason    string
		lost      bool
	}{
		{name: "died at once", rec: *run, out: framedLog(""), finished: reused, reason: "its log is empty"},
		{name: "log unreadable", rec: *run, out: "\nrunlog=missing\n", finished: reused, reason: "its log is missing"},
		{name: "connection lost", rec: *run, outErr: errUnreachable, finished: reused, reason: "before its log could be read", lost: true},
		{name: "seen dead, host off", rec: seenDead, statusErr: errUnreachable, finished: reused, reason: "before its state could be read", lost: true},
		{name: "a file of its own", rec: *run, out: framedLog(log.String()), finished: append([]string{"pkg/a.go"}, reused...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l.during(t)
			l.hostSays(tc.out, tc.outErr)
			st := died()
			if tc.statusErr != nil {
				st = remote.RunStatus{}
			}
			got := l.salvage(tc.rec, st, tc.statusErr)
			l.wantFinished(got, tc.finished...)
			if tc.reason == "" && got.reason != "" || !strings.Contains(got.reason, tc.reason) || got.connectionLost != tc.lost {
				t.Errorf("reason %q (connection lost: %v), want %q (%v)", got.reason, got.connectionLost, tc.reason, tc.lost)
			}
			if tc.reason != "" && !strings.Contains(got.reason, run.RunID) {
				t.Errorf("reason %q does not name the run it is about", got.reason)
			}
			tests := &verify.Tests{Languages: got.legs}
			for _, f := range []string{"pkg/b.go", "web/c.ts"} {
				want := rowOf(first, f)
				want.Carried = true
				if row := rowOf(tests, f); row != want || row.Tree != first.MeasuredTree || row.MeasuredOn != "local" {
					t.Errorf("%s = %+v, want the first measurement, %+v", f, row, want)
				}
			}
			if s := got.legs[0].Mutation.Surviving; len(s) != 1 || s[0].File != "pkg/b.go" {
				t.Errorf("survivors %+v, want b.go's", s)
			}
			if a := rowOf(tests, "pkg/a.go"); tc.reason == "" && (a.Tree != run.MeasuredTree || a.MeasuredOn != "helicon" || a.Carried) {
				t.Errorf("a.go = %+v, want this run's measurement", a)
			}
		})
	}
}

// TestSalvageCountsAFileOnce: a run over whole packages logs the files beside the
// ones it is for, and those it was told to reuse keep their earlier result. Even a
// plan that lists one as both names it once.
func TestSalvageCountsAFileOnce(t *testing.T) {
	l := twoLegsRepo(t, "once", nil, "pkg/a.go", "pkg/b.go")
	l.attached()
	first, _ := carryRecord(t, l.dir, l.id)
	l.edit("pkg/a.go", "2 > 1")
	_, run := l.dispatched()
	rec := *run
	rec.FileScoped = false
	log := gremlinsLog{runID: rec.RunID}
	log.start(1000, "./pkg")
	log.results(l.sitesOf("pkg/a.go"), "KILLED", "KILLED")
	log.results(l.sitesOf("pkg/b.go"), "LIVED", "LIVED")
	log.beat(1010)
	log.beat(1200)
	l.hostSays(framedLog(log.String()), nil)

	got := l.salvage(rec, died(), nil)
	l.wantFinished(got, "pkg/a.go", "pkg/b.go")
	var rows []verify.FileResult
	for _, leg := range got.legs {
		if row, ok := leg.FileResults["pkg/b.go"]; ok {
			rows = append(rows, row)
		}
	}
	if want := rowOf(first, "pkg/b.go"); len(rows) != 1 || rows[0].Tree != want.Tree || rows[0].Survived != 0 {
		t.Errorf("b.go = %+v, want its first result alone, %+v", rows, want)
	}

	rec.Plan = changedPlan(t, rec, func(p *detachPlan) { p.Files = append(p.Files, "pkg/b.go") })
	l.wantFinished(l.salvage(rec, died(), nil), "pkg/a.go", "pkg/b.go")
}

// TestSalvagedLegIsTheCollectedOne: the same results, read from the log of a dead
// run and collected as the reports of one that ended well.
func TestSalvagedLegIsTheCollectedOne(t *testing.T) {
	l := twoLegsRepo(t, "sameleg", nil, "pkg/a.go", "pkg/b.go", "other/e.go")
	statuses := map[string][]string{
		"pkg/a.go": {"KILLED", "LIVED"}, "pkg/b.go": {"NOT COVERED", "TIMED OUT"}, "other/e.go": {"NOT VIABLE", "KILLED"},
	}
	for file, st := range statuses {
		var mutants []string
		for i, s := range l.sitesOf(file) {
			mutants = append(mutants, mutantAtJSON(s.Line, s.Column, s.Op, st[i]))
		}
		mustWrite(t, filepath.Join(l.rows, file), `{"file_name":"`+filepath.Base(file)+`","mutations":[`+strings.Join(mutants, ",")+`]}`)
	}
	_, run := l.dispatched()
	log := gremlinsLog{runID: run.RunID}
	log.start(1000, "./other")
	log.results(l.sitesOf("other/e.go"), statuses["other/e.go"]...)
	log.end(1010, "./other", 0, "yes")
	log.start(1010, "./pkg")
	log.results(l.sitesOf("pkg/a.go"), statuses["pkg/a.go"]...)
	log.results(l.sitesOf("pkg/b.go"), statuses["pkg/b.go"]...)
	log.beat(1020)
	log.beat(1200)
	l.hostSays(framedLog(log.String()), nil)
	salvaged := l.salvage(*run, died(), nil)
	if len(salvaged.legs) != 1 {
		t.Fatalf("salvaged %+v, want one leg", salvaged)
	}

	l.hostFinished(l.rec.scripts[0])
	collectCapturing(t, l.id)
	_, collected := recordedLeg(t, l.dir, l.id)
	if len(collected.WholeFile) != 3 || collected.Settings == "" || len(collected.Mutation.Surviving) != 2 {
		t.Fatalf("fixture: want reasons, settings and two survivors to compare, got %+v", collected)
	}
	// What finishing a verify writes on a survivor is no part of building the leg.
	asJSON := func(leg verify.LanguageRun) string {
		for i := range leg.Mutation.Surviving {
			m := &leg.Mutation.Surviving[i]
			m.Key, m.Lifecycle, m.Note, m.Placement = "", "", "", mutation.Unplaced
		}
		b, err := json.MarshalIndent(leg, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got, want := asJSON(salvaged.legs[0]), asJSON(collected); got != want {
		t.Errorf("salvaged\n%s\nwant the collected\n%s", got, want)
	}
}
