package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationtiming"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// carryLeg is a leg that writes down what each run was handed. It kills one
// mutant in every file, and finds those in survivors, uncovered, for the rest.
type carryLeg struct {
	name, ext string
	survivors map[string]bool
	excluded  map[string]bool // left out by the tool's own config
	err       error
	wall      time.Duration
	output    func() string // read when a run starts, nil for never

	runs   [][]string
	before string
}

func (l *carryLeg) Name() string                   { return l.name }
func (l *carryLeg) Supports(file string) bool      { return strings.HasSuffix(file, l.ext) }
func (l *carryLeg) LegWall() (time.Duration, bool) { return l.wall, l.wall > 0 }
func (l *carryLeg) Run(files []string) (*mutation.Report, error) {
	l.runs = append(l.runs, slices.Clone(files))
	if l.output != nil {
		l.before = l.output()
	}
	if l.err != nil {
		return nil, l.err
	}
	rep := &mutation.Report{Tool: l.name, Files: map[string]mutation.FileStat{}}
	for _, f := range files {
		if l.excluded[f] {
			rep.Excluded = append(rep.Excluded, mutation.Exclusion{File: f, Reason: mutation.ExcludedByStrykerConfig})
			continue
		}
		st := mutation.FileStat{Killed: 1}
		if l.survivors[f] {
			st.Survived, st.NotCovered = 1, 1
			rep.Surviving = append(rep.Surviving, mutation.Mutant{File: f, Line: 3, Op: "CONDITIONALS_BOUNDARY", NotCovered: true})
		}
		rep.Files[f] = st
		rep.Killed += st.Killed
		rep.Survived += st.Survived
		rep.NotCovered += st.NotCovered
	}
	return rep, nil
}

// last is what the newest run was handed, and forgets every run.
func (l *carryLeg) last(t *testing.T) []string {
	t.Helper()
	if len(l.runs) != 1 {
		t.Fatalf("%s was launched %d times (%v), want once", l.name, len(l.runs), l.runs)
	}
	got := l.runs[0]
	l.runs = nil
	slices.Sort(got)
	return got
}

// carrySource is a file of a carryRepo holding expr on line 3.
func carrySource(file, expr string) string {
	name := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	if filepath.Ext(file) == ".go" {
		return "package x\n\nfunc " + strings.ToUpper(name) + "() bool { return " + expr + " }\n"
	}
	return "//\n//\nexport const " + name + " = " + expr + ";\n"
}

// carryRepo is a phase, also named id, that committed files.
func carryRepo(t *testing.T, id string, files ...string) string {
	t.Helper()
	dir := scopedVerifyRepo(t, id)
	phaseSpec(t, id)
	for _, f := range files {
		writeScopeFile(t, dir, f, carrySource(f, "1 > 0"))
	}
	mustGit(t, dir, "add", "-A", "--", ".", ":!.dross")
	mustGit(t, dir, "commit", "-qm", "the phase's files")
	mustSetBase(t, id, "base")
	stubNotCoveredProfile(t, nil)
	return dir
}

func goLeg(survivors ...string) *carryLeg {
	l := &carryLeg{name: "gremlins", ext: ".go", survivors: map[string]bool{}}
	for _, f := range survivors {
		l.survivors[f] = true
	}
	return l
}

func tsLeg() *carryLeg { return &carryLeg{name: "stryker", ext: ".ts"} }

// carryHost stands in for adapter resolution. Every call that is not for a
// skipped run asks for a host, as the real one does.
type carryHost struct {
	asked int
	err   error
}

func useCarryLegs(t *testing.T, legs ...mutation.Adapter) *carryHost {
	t.Helper()
	h := &carryHost{}
	prev := configuredAdaptersFn
	t.Cleanup(func() { configuredAdaptersFn = prev })
	configuredAdaptersFn = func(_ *project.Project, _ string, skip bool, _ string, _ remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
		if skip {
			return nil, mutationTuning{}, nil
		}
		h.asked++
		return legs, mutationTuning{}, h.err
	}
	return h
}

func carryVerify(t *testing.T, args ...string) string {
	t.Helper()
	var out string
	if err := runCmdCapturing(t, &out, Verify(), args...); err != nil {
		t.Fatalf("verify %v: %v\n%s", args, err, out)
	}
	return out
}

// carryRecord is the phase's two files as they stand.
func carryRecord(t *testing.T, dir, id string) (*verify.Tests, *verify.Verify) {
	t.Helper()
	testsPath, _ := verify.FilePaths(filepath.Join(dir, RootDirName), id)
	tests, err := verify.LoadTests(testsPath)
	if err != nil || tests == nil {
		t.Fatalf("tests.json: %+v, %v", tests, err)
	}
	return tests, loadVerifyToml(t, dir, id)
}

// rewriteTests changes the recorded tests.json by hand.
func rewriteTests(t *testing.T, dir, id string, edit func(*verify.Tests)) {
	t.Helper()
	tests, _ := carryRecord(t, dir, id)
	edit(tests)
	testsPath, _ := verify.FilePaths(filepath.Join(dir, RootDirName), id)
	if err := tests.Save(testsPath); err != nil {
		t.Fatal(err)
	}
}

func rowOf(tests *verify.Tests, file string) verify.FileResult {
	return verify.PriorResults(tests)[file].Row
}

func wantFiles(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: the adapter got %v, want %v", what, got, want)
	}
}

// TestReverifyWithNoEditLaunchesNothing: the second run needs no host, and its
// record is a new one that says the same.
func TestReverifyWithNoEditLaunchesNothing(t *testing.T) {
	const id = "noedit"
	dir := carryRepo(t, id, "a.go", "b.go")
	leg := goLeg("a.go")
	host := useCarryLegs(t, leg)
	// A profile that places a.go's survivor: one left unplaced is asked about again.
	profiles := stubNotCoveredProfile(t, notCoveredFixtureProfile(t))
	carryVerify(t, id)
	if len(*profiles) != 1 || host.asked != 1 {
		t.Fatalf("fixture: the first run built %d profiles and asked for %d hosts, want one each", len(*profiles), host.asked)
	}
	wantFiles(t, "first run", leg.last(t), "a.go", "b.go")
	first, firstToml := carryRecord(t, dir, id)

	host.err = errors.New("no host answers")
	carryVerify(t, id)
	if len(leg.runs) != 0 || len(*profiles) != 1 || host.asked != 1 {
		t.Errorf("the second run launched %v, built %d more profiles and asked for %d more hosts, want nothing", leg.runs, len(*profiles)-1, host.asked-1)
	}
	tests, v := carryRecord(t, dir, id)
	if !tests.GeneratedAt.After(first.GeneratedAt) || !v.Verify.GeneratedAt.Equal(tests.GeneratedAt) {
		t.Errorf("generated_at %v and %v, want one new time after %v", tests.GeneratedAt, v.Verify.GeneratedAt, first.GeneratedAt)
	}
	if v.Summary.MutantsKilled != 2 || v.Summary.MutantsSurvived != 1 || v.Summary.MutationScore != firstToml.Summary.MutationScore ||
		v.Summary.UnclassifiedInScope != 1 || v.Summary.MutationStatus != verify.MutationMeasured {
		t.Errorf("summary = %+v\nwant the first run's %+v", v.Summary, firstToml.Summary)
	}
}

// TestDocsOnlyEditLaunchesNothing: the record moves to the new tree, so ship
// reads it as fresh, and says what it did not look at.
func TestDocsOnlyEditLaunchesNothing(t *testing.T) {
	const id = "docsonly"
	dir := carryRepo(t, id, "a.go")
	leg := goLeg()
	useCarryLegs(t, leg)
	carryVerify(t, id)
	leg.last(t)
	first, _ := carryRecord(t, dir, id)

	writeScopeFile(t, dir, "docs/a.md", "# a\n")
	root := filepath.Join(dir, RootDirName)
	if r, err := verdictFreshness(root, dir, id); err != nil || r.State != verify.Stale {
		t.Fatalf("fixture: freshness after the edit = %+v, %v, want stale", r, err)
	}
	out := carryVerify(t, id)
	if len(leg.runs) != 0 {
		t.Errorf("a docs edit launched the tool over %v", leg.runs)
	}
	if r, err := verdictFreshness(root, dir, id); err != nil || r.State != verify.Fresh {
		t.Errorf("freshness = %+v, %v, want fresh", r, err)
	}
	tests, v := carryRecord(t, dir, id)
	if tests.MeasuredTree == first.MeasuredTree || v.Verify.MeasuredTree != tests.MeasuredTree {
		t.Errorf("measured trees %s and %s, want one new one", tests.MeasuredTree, v.Verify.MeasuredTree)
	}
	if row := rowOf(tests, "a.go"); row.Tree != first.MeasuredTree || !row.Carried {
		t.Errorf("a.go = %+v, want it carried from %s", row, first.MeasuredTree)
	}
	if !slices.Equal(tests.NotRemeasured, []string{"docs/a.md"}) || !strings.Contains(out, "not re-measured: docs/a.md\n") {
		t.Errorf("not_remeasured = %v, want docs/a.md there and printed:\n%s", tests.NotRemeasured, out)
	}
}

// TestReverifyMeasuresOnlyWhatChanged, whatever the verdict was, and however
// often it is done: a.go's result stays the first run's.
func TestReverifyMeasuresOnlyWhatChanged(t *testing.T) {
	const id = "changed"
	dir := carryRepo(t, id, "a.go", "b.go")
	leg := goLeg("a.go", "b.go")
	useCarryLegs(t, leg)
	carryVerify(t, id)
	leg.last(t)
	first, _ := carryRecord(t, dir, id)

	for i, verdict := range []string{"pending", "pass", "partial", "fail"} {
		setUnfinalizedVerdict(t, dir, id, verdict)
		writeScopeFile(t, dir, "b.go", carrySource("b.go", fmt.Sprintf("%d > 1", i+2)))
		carryVerify(t, id)
		wantFiles(t, "after "+verdict, leg.last(t), "b.go")

		tests, v := carryRecord(t, dir, id)
		if a := rowOf(tests, "a.go"); a.Tree != first.MeasuredTree || !a.MeasuredAt.Equal(first.GeneratedAt) || !a.Carried {
			t.Errorf("after %s: a.go = %+v, want the first run's, carried", verdict, a)
		}
		if b := rowOf(tests, "b.go"); b.Tree != tests.MeasuredTree || b.Tree == first.MeasuredTree || b.Carried {
			t.Errorf("after %s: b.go = %+v, want it measured at this run's tree %s", verdict, b, tests.MeasuredTree)
		}
		if v.Summary.MutantsKilled != 2 || v.Summary.MutantsSurvived != 2 || len(tests.LastMeasured) != 0 {
			t.Errorf("after %s: %d killed, %d survived, %d legs left over; want both files counted once", verdict,
				v.Summary.MutantsKilled, v.Summary.MutantsSurvived, len(tests.LastMeasured))
		}
		l := v.Summary.Legs[0]
		if !slices.Equal(l.Measured, []string{"b.go — " + tests.MeasuredTree}) || !slices.Equal(l.Carried, []string{"a.go — " + first.MeasuredTree}) {
			t.Errorf("after %s: verify.toml measured %v, carried %v", verdict, l.Measured, l.Carried)
		}
	}
}

// TestNewTestRemeasuresTheSurvivorsItMayKill: the one file of its package that
// has a survivor, and neither its clean neighbour nor another package's.
func TestNewTestRemeasuresTheSurvivorsItMayKill(t *testing.T) {
	const id = "newtest"
	dir := carryRepo(t, id, "pkg/a.go", "pkg/b.go", "other/c.go")
	leg := goLeg("pkg/b.go", "other/c.go")
	useCarryLegs(t, leg)
	carryVerify(t, id)
	leg.last(t)

	writeScopeFile(t, dir, "pkg/new_test.go", "package x\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n")
	mustGit(t, dir, "add", "pkg/new_test.go")
	mustGit(t, dir, "commit", "-qm", "a new test")
	carryVerify(t, id)
	wantFiles(t, "a new test", leg.last(t), "pkg/b.go")
}

// TestRunsThatMeasureNothingKeepTheResults: whatever came between, the next
// verify measures b.go alone and a.go's result is the first run's.
func TestRunsThatMeasureNothingKeepTheResults(t *testing.T) {
	skip := func(t *testing.T, id string, _ *carryLeg) { carryVerify(t, id, "--skip-mutation") }
	fail := func(t *testing.T, id string, leg *carryLeg) {
		leg.err = errors.New("the tool broke")
		carryVerify(t, id)
		leg.err, leg.runs = nil, nil
	}
	for _, tc := range []struct {
		name          string
		before, after []func(*testing.T, string, *carryLeg) // around the edit to b.go
	}{
		{name: "skipped", before: []func(*testing.T, string, *carryLeg){skip}},
		{name: "skipped twice, around the edit", before: []func(*testing.T, string, *carryLeg){skip}, after: []func(*testing.T, string, *carryLeg){skip}},
		{name: "a failed partial leg", after: []func(*testing.T, string, *carryLeg){fail}},
		{name: "a failed partial leg, then skipped", after: []func(*testing.T, string, *carryLeg){fail, skip}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "nothing"
			dir := carryRepo(t, id, "a.go", "b.go")
			leg := goLeg("b.go")
			useCarryLegs(t, leg)
			carryVerify(t, id)
			leg.last(t)
			first, _ := carryRecord(t, dir, id)
			for _, run := range tc.before {
				run(t, id, leg)
			}
			writeScopeFile(t, dir, "b.go", carrySource("b.go", "2 > 1"))
			for _, run := range tc.after {
				run(t, id, leg)
			}
			if between, v := carryRecord(t, dir, id); v.Summary.MutantsInScope != 0 || len(between.LastMeasured) != 1 {
				t.Fatalf("a run that measured nothing scored %d mutants and kept %d legs, want 0 and 1", v.Summary.MutantsInScope, len(between.LastMeasured))
			}

			carryVerify(t, id)
			wantFiles(t, "the next verify", leg.last(t), "b.go")
			tests, _ := carryRecord(t, dir, id)
			if a := rowOf(tests, "a.go"); a.Tree != first.MeasuredTree || len(tests.LastMeasured) != 0 {
				t.Errorf("a.go = %+v with %d legs left over, want it carried from %s into the leg", a, len(tests.LastMeasured), first.MeasuredTree)
			}
		})
	}
}

// TestFailedFullRunKeepsTheResults: --full gives up the earlier results only for
// new ones.
func TestFailedFullRunKeepsTheResults(t *testing.T) {
	const id = "fullfails"
	carryRepo(t, id, "a.go", "b.go")
	leg := goLeg()
	useCarryLegs(t, leg)
	carryVerify(t, id)
	leg.err = errors.New("the tool broke")
	carryVerify(t, id, "--full")
	leg.err, leg.runs = nil, nil
	carryVerify(t, id)
	if len(leg.runs) != 0 {
		t.Errorf("nothing changed, and the tool was launched over %v", leg.runs)
	}
}

// planBlock is the lines out says the plan with.
func planBlock(t *testing.T, out string) []string {
	t.Helper()
	_, after, ok := strings.Cut(out, "verify: re-measuring ")
	if !ok {
		t.Fatalf("the plan was not printed:\n%s", out)
	}
	lines := strings.Split(after, "\n")
	for i, l := range lines[1:] {
		if !strings.HasPrefix(l, "  ") {
			return lines[:i+1]
		}
	}
	return lines
}

// TestPlanIsPrintedBeforeTheRun and is what the adapter then gets. A test file in
// scope is in neither number, and is not handed over.
func TestPlanIsPrintedBeforeTheRun(t *testing.T) {
	const id = "block"
	dir := carryRepo(t, id, "p/a.go", "q/b.go", "q/x_test.go")
	leg := goLeg()
	useCarryLegs(t, leg)
	if b := planBlock(t, carryVerify(t, id)); b[0] != "2 file(s), carrying 0" || b[1] != "  re-measuring p/a.go, q/b.go: no earlier run is recorded" {
		t.Errorf("first run: %q", b)
	}
	wantFiles(t, "first run", leg.last(t), "p/a.go", "q/b.go")

	writeScopeFile(t, dir, "q/b.go", carrySource("q/b.go", "2 > 1"))
	skipped := carryVerify(t, id, "--skip-mutation")
	if len(leg.runs) != 0 {
		t.Fatalf("--skip-mutation launched the tool over %v", leg.runs)
	}
	if !strings.Contains(skipped, "gremlins would mutate on local") || !strings.Contains(skipped, "total 2 sites\n") {
		t.Errorf("--skip-mutation does not count b.go's two sites alone:\n%s", skipped)
	}

	leg.output = etaStdout(t)
	if err := runCmd(t, Verify(), id); err != nil {
		t.Fatal(err)
	}
	wantFiles(t, "second run", leg.last(t), "q/b.go")
	block := planBlock(t, leg.before)
	if want := []string{"1 file(s), carrying 1", "  re-measuring q/b.go: it changed since it was measured"}; !slices.Equal(block, want) {
		t.Errorf("before the run: %q, want %q", block, want)
	}
	if !strings.Contains(leg.before, "total 2 sites\n") {
		t.Errorf("the sites are not b.go's two alone:\n%s", leg.before)
	}
	if got := planBlock(t, skipped); !slices.Equal(got, block) {
		t.Errorf("--skip-mutation printed %q, the run %q", got, block)
	}
}

// TestTestsOnlyPhaseLaunchesNothing on its first verify: no tool has a file to
// mutate there.
func TestTestsOnlyPhaseLaunchesNothing(t *testing.T) {
	const id = "testsonly"
	carryRepo(t, id, "x_test.go")
	leg := goLeg()
	host := useCarryLegs(t, leg)
	out := carryVerify(t, id)
	if len(leg.runs) != 0 || host.asked != 0 {
		t.Errorf("launched over %v, asked for %d hosts; want neither", leg.runs, host.asked)
	}
	if b := planBlock(t, out); !slices.Equal(b, []string{"0 file(s), carrying 0"}) {
		t.Errorf("the plan = %q, want no file in either number", b)
	}
}

// TestEverythingIsMeasuredWithAReason when the earlier run cannot be used, though
// the tree did not move.
func TestEverythingIsMeasuredWithAReason(t *testing.T) {
	later := func(t *testing.T, dir, id string) {
		rewriteTests(t, dir, id, func(tests *verify.Tests) { tests.GeneratedAt = tests.GeneratedAt.Add(time.Second) })
	}
	for _, tc := range []struct {
		name   string
		since  func(t *testing.T, dir, id string)
		args   []string
		reason string
	}{
		{"--full", nil, []string{"--full"}, "--full was passed"},
		{"a hand-changed generated_at", later, nil, "tests.json and verify.toml are from different runs"},
		{"a hand-changed generated_at, then a skipped run", func(t *testing.T, dir, id string) {
			later(t, dir, id)
			carryVerify(t, id, "--skip-mutation")
		}, nil, "it has no earlier result"},
		{"a changed setting", func(t *testing.T, _, _ string) {
			mustRunSet(t, "mutation.gremlins.timeout_coefficient", "41")
		}, nil, "the [mutation] settings changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "reason"
			dir := carryRepo(t, id, "a.go", "b.go")
			leg := goLeg()
			useCarryLegs(t, leg)
			carryVerify(t, id)
			leg.last(t)
			first, _ := carryRecord(t, dir, id)
			if tc.since != nil {
				tc.since(t, dir, id)
			}
			out := carryVerify(t, append([]string{id}, tc.args...)...)
			wantFiles(t, tc.name, leg.last(t), "a.go", "b.go")
			if want := "  re-measuring a.go, b.go: " + tc.reason + "\n"; !strings.Contains(out, want) {
				t.Errorf("%q was not printed:\n%s", want, out)
			}
			if tests, _ := carryRecord(t, dir, id); tests.MeasuredTree != first.MeasuredTree {
				t.Errorf("fixture: the tree moved, so the case shows nothing")
			}
		})
	}
}

// TestFullRefusesReuseReport before anything is built.
func TestFullRefusesReuseReport(t *testing.T) {
	const id = "fullreuse"
	carryRepo(t, id, "a.go")
	leg := goLeg()
	host := useCarryLegs(t, leg)
	err := runCmd(t, Verify(), id, "--full", "--reuse-report")
	if err == nil || !strings.Contains(err.Error(), "--full with --reuse-report") {
		t.Errorf("err = %v, want the pair refused", err)
	}
	if host.asked != 0 || len(leg.runs) != 0 {
		t.Errorf("adapters were built %d times and run over %v before the refusal", host.asked, leg.runs)
	}
}

// TestReusedReportAnswersForTheWholeLeg: every file of the Stryker leg, changed
// or not, while the other leg is carried as ever.
func TestReusedReportAnswersForTheWholeLeg(t *testing.T) {
	const id = "reusewhole"
	dir := carryRepo(t, id, "a.go", "c.ts", "d.ts")
	useCarryLegs(t, goLeg(), tsLeg())
	carryVerify(t, id)
	writeScopeFile(t, dir, "d.ts", carrySource("d.ts", "2 > 1"))

	root := filepath.Join(dir, RootDirName)
	proj, err := project.Load(filepath.Join(root, project.File))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := captureMeasuredTree(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := []string{"a.go", "c.ts", "d.ts"}
	run, err := planMeasureRun(proj, root, id, verify.CarryInput{
		Tree: tree.Tree, Files: files, Scope: verify.NewScope(verify.ScopeInput{Root: dir, Git: files}),
		Settings: verify.SettingsFingerprints(proj.Mutation),
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(run.files, []string{"c.ts", "d.ts"}) || !slices.Equal(run.carry(), []string{"a.go"}) || len(run.partialLegs()) != 0 {
		t.Errorf("handed %v, carried %v, partial %v; want the whole Stryker leg handed and a.go carried", run.files, run.carry(), run.partialLegs())
	}
	if out := captureStdout(t, run.print); !strings.Contains(out, "c.ts, d.ts: --reuse-report was passed") {
		t.Errorf("the reason was not printed:\n%s", out)
	}
}

// TestPartialStrykerLegHasNoTime: the recorded times are for whole legs, so one
// of ten files is neither estimated from them nor added to them.
func TestPartialStrykerLegHasNoTime(t *testing.T) {
	const id = "strykerpart"
	var files []string
	for i := range 10 {
		files = append(files, fmt.Sprintf("f%d.ts", i))
	}
	dir := carryRepo(t, id, files...)
	if n := mutationtiming.RecordLeg(dir, "local", "stryker:.", mutationtiming.LegSample{
		Run: "r-a", At: time.Now().UTC().Add(-time.Hour), WallSec: 20 * 60,
	}); n != "" {
		t.Fatalf("seed: %s", n)
	}
	samples := func() int { return len(strykerLegsRecorded(t, dir)["local"]["stryker:."]) }
	leg := tsLeg()
	leg.wall = 20 * time.Minute
	useCarryLegs(t, leg)

	out := carryVerify(t, id)
	if !strings.Contains(out, "stryker (.) on local: ETA ~20m ") || samples() != 2 {
		t.Errorf("ten of ten: want an ETA and a second sample, got %d:\n%s", samples(), out)
	}
	leg.last(t)

	writeScopeFile(t, dir, "f3.ts", carrySource("f3.ts", "2 > 1"))
	out = carryVerify(t, id)
	wantFiles(t, "one of ten", leg.last(t), "f3.ts")
	if !strings.Contains(out, "stryker (.) on local: no ETA - re-measures 1 of 10 files") || strings.Contains(out, "ETA ~") || samples() != 2 {
		t.Errorf("one of ten: want no ETA and still two samples, got %d:\n%s", samples(), out)
	}
}

// TestPartialPackageHasNoRate: a real gremlins leg, over one of its package's
// three files and over all of them.
func TestPartialPackageHasNoRate(t *testing.T) {
	const id = "gremlinspart"
	dir := carryRepo(t, id, "pkg/a.go", "pkg/b.go", "pkg/c.go")
	useCarryLegs(t, &mutation.Gremlins{ProjectRoot: dir, Workers: 3, FileScoped: true, KeepUncovered: true})
	// It reports on every file the argv does not exclude.
	bin := t.TempDir()
	script := "#!/bin/sh\nall=\"$*\"\nwhile [ $# -gt 0 ]; do\n  [ \"$1\" = --output ] && out=\"$2\"\n  shift\ndone\n" +
		"files=\nfor f in a b c; do\n  case \"$all\" in *\"$f\\\\.go\"*) continue ;; esac\n" +
		"  files=\"$files${files:+,}{\\\"file_name\\\":\\\"$f.go\\\",\\\"mutations\\\":[" +
		strings.ReplaceAll(mutantJSON(3, "CONDITIONALS_BOUNDARY", "KILLED"), `"`, `\"`) + "]}\"\ndone\n" +
		"printf '{\"go_module\":\"example.com/x\",\"elapsed_time\":60,\"files\":[%s]}' \"$files\" > \"$out\"\n"
	if err := os.WriteFile(filepath.Join(bin, "gremlins"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	samples := func() int { return len(timingLoad(t, dir)["local"].Packages["./pkg"]) }

	carryVerify(t, id)
	if n := samples(); n != 1 {
		t.Fatalf("three of three left %d samples, want 1", n)
	}
	writeScopeFile(t, dir, "pkg/b.go", carrySource("pkg/b.go", "2 > 1"))
	out := carryVerify(t, id)
	tests, _ := carryRecord(t, dir, id)
	if !rowOf(tests, "pkg/a.go").Carried || rowOf(tests, "pkg/b.go").Carried || rowOf(tests, "pkg/b.go").Killed != 1 {
		t.Fatalf("fixture: want b.go alone measured:\n%s", out)
	}
	if n := samples(); n != 1 {
		t.Errorf("one of three left %d samples, want still 1", n)
	}
	carryVerify(t, id, "--full")
	if n := samples(); n != 2 {
		t.Errorf("three of three again left %d samples, want 2", n)
	}
}

// TestRefusedRunLeavesTheRecordAlone: --no-wait on a held host.
func TestRefusedRunLeavesTheRecordAlone(t *testing.T) {
	const id = "heldhost"
	dir := carryRepo(t, id, "a.go", "b.go")
	useCarryLegs(t, goLeg())
	carryVerify(t, id)
	testsPath, verifyPath := verify.FilePaths(filepath.Join(dir, RootDirName), id)
	tests, toml := mustRead(t, testsPath), mustRead(t, verifyPath)

	writeScopeFile(t, dir, "b.go", carrySource("b.go", "2 > 1"))
	useCarryLegs(t, &busyAdapter{})
	var err error
	captureStdout(t, func() { err = runCmd(t, Verify(), id, "--no-wait") })
	if exitCodeOf(err) != exitVerifyHostBusy {
		t.Fatalf("err = %v, want the busy refusal", err)
	}
	if mustRead(t, testsPath) != tests || mustRead(t, verifyPath) != toml {
		t.Error("a refused run changed the record")
	}
}

// TestUnreadableRecordWarnsAndMeasuresEverything, naming the file that is broken.
func TestUnreadableRecordWarnsAndMeasuresEverything(t *testing.T) {
	for _, name := range []string{verify.TestsFile, verify.VerifyFile} {
		t.Run(name, func(t *testing.T) {
			const id = "unreadable"
			dir := carryRepo(t, id, "a.go", "b.go")
			leg := goLeg()
			useCarryLegs(t, leg)
			carryVerify(t, id)
			leg.last(t)
			mustWrite(t, filepath.Join(dir, RootDirName, "phases", id, name), "{ broken")

			var out string
			stderr := captureStderr(t, func() { out = carryVerify(t, id) })
			if !strings.Contains(stderr, "warning: the earlier run's "+name+" could not be read") {
				t.Errorf("stderr = %q, want a warning about %s", stderr, name)
			}
			if !strings.Contains(out, "a.go, b.go: the earlier run's "+name+" could not be read\n") {
				t.Errorf("the reason does not name %s:\n%s", name, out)
			}
			wantFiles(t, name, leg.last(t), "a.go", "b.go")
			if tests, v := carryRecord(t, dir, id); !tests.GeneratedAt.Equal(v.Verify.GeneratedAt) {
				t.Error("the record was not written again")
			}
		})
	}
}

// TestMeasuredOnNamesTheCarriedHosts: the run-level field of both files takes in
// the machines the carried results came from, whether the rows say which or, in a
// record from before they did, only the leg does.
func TestMeasuredOnNamesTheCarriedHosts(t *testing.T) {
	for name, rowHost := range map[string]string{"the rows say": "helicon", "only the leg says": ""} {
		t.Run(name, func(t *testing.T) {
			const id = "carriedhosts"
			dir := carryRepo(t, id, "a.go", "b.go")
			leg := goLeg()
			useCarryLegs(t, leg)
			carryVerify(t, id)
			rewriteTests(t, dir, id, func(tests *verify.Tests) {
				lr := &tests.Languages[0]
				lr.MeasuredOn = "helicon"
				for f, row := range lr.FileResults {
					row.MeasuredOn = rowHost
					lr.FileResults[f] = row
				}
			})
			check := func(what, want, a, b string) {
				t.Helper()
				tests, v := carryRecord(t, dir, id)
				if tests.MeasuredOn != want || v.Summary.MeasuredOn != want {
					t.Errorf("%s: tests.json says %q and verify.toml %q, want %q", what, tests.MeasuredOn, v.Summary.MeasuredOn, want)
				}
				if onA, onB := rowOf(tests, "a.go").MeasuredOn, rowOf(tests, "b.go").MeasuredOn; onA != a || onB != b {
					t.Errorf("%s: a.go is on %q and b.go on %q, want %q and %q", what, onA, onB, a, b)
				}
			}
			carryVerify(t, id)
			check("nothing launched", "helicon", "helicon", "helicon")

			writeScopeFile(t, dir, "a.go", carrySource("a.go", "2 > 1"))
			carryVerify(t, id)
			check("a.go measured here", "local, helicon", "local", "helicon")

			// The leg a.go is carried from names helicon too, and a.go's row does not.
			writeScopeFile(t, dir, "b.go", carrySource("b.go", "2 > 1"))
			carryVerify(t, id)
			check("b.go measured here as well", "local", "local", "local")

			carryVerify(t, id, "--full")
			check("both measured here", "local", "local", "local")
		})
	}
}

// TestMeasuredOnBesideAFallback: the fallback's entry is this machine's, so a
// result carried from here adds nothing to it, and no machine is named twice.
func TestMeasuredOnBesideAFallback(t *testing.T) {
	row := func(carried bool) verify.FileResult { return verify.FileResult{Carried: carried} }
	prior := &verify.Tests{Languages: []verify.LanguageRun{{
		Tool: "gremlins", MeasuredOn: "local, beta", Mutation: &mutation.Report{}, FileResults: map[string]verify.FileResult{"b.go": row(false)},
	}}}
	merged := &verify.Tests{Languages: []verify.LanguageRun{{
		Tool: "gremlins", Mutation: &mutation.Report{}, FileResults: map[string]verify.FileResult{"a.go": row(false), "b.go": row(true)},
	}}}
	on := func(host string) []mutation.Adapter {
		return []mutation.Adapter{&mutation.Gremlins{Remote: &remote.Target{Host: host}}}
	}
	run := &measureRun{prior: prior}
	for _, tc := range []struct {
		ran    []mutation.Adapter
		tuning mutationTuning
		want   string
	}{
		{on("alpha"), mutationTuning{}, "alpha, local, beta"},
		{on("beta"), mutationTuning{}, "beta, local"},
		{[]mutation.Adapter{&mutation.Gremlins{}}, mutationTuning{FellBackFrom: "alpha", FallbackWhy: "down, again"}, "local (fell back from alpha: down, again), beta"},
		{nil, mutationTuning{}, "local, beta"},
	} {
		if got := run.measuredOn(tc.ran, tc.tuning, merged); got != tc.want {
			t.Errorf("measured on %q, want %q", got, tc.want)
		}
	}
}

// skipRows is the recorded skips of file.
func skipRows(tests *verify.Tests, file string) []verify.SkippedFile {
	var out []verify.SkippedFile
	for _, s := range tests.Skipped {
		if s.File == file {
			out = append(out, s)
		}
	}
	return out
}

// TestToolsOwnSkipOutlivesARunThatMeasuresNothing: gen.ts was ruled out by
// Stryker's config, so asking again would only launch Stryker for that answer.
func TestToolsOwnSkipOutlivesARunThatMeasuresNothing(t *testing.T) {
	setup := func(t *testing.T, id string) (string, *carryLeg, verify.SkippedFile) {
		dir := carryRepo(t, id, "web/c.ts", "web/gen.ts")
		leg := tsLeg()
		leg.excluded = map[string]bool{"web/gen.ts": true}
		useCarryLegs(t, leg)
		carryVerify(t, id)
		leg.last(t)
		first, _ := carryRecord(t, dir, id)
		skips := skipRows(first, "web/gen.ts")
		if len(skips) != 1 || skips[0].Tree != first.MeasuredTree {
			t.Fatalf("fixture: gen.ts skipped as %+v, want once, at the run's tree", skips)
		}
		carryVerify(t, id, "--skip-mutation")
		return dir, leg, skips[0]
	}

	t.Run("no edit", func(t *testing.T) {
		const id = "skipkept"
		dir, leg, want := setup(t, id)
		check := func(what string) {
			t.Helper()
			tests, _ := carryRecord(t, dir, id)
			if got := skipRows(tests, "web/gen.ts"); len(got) != 1 || got[0] != want {
				t.Errorf("%s: gen.ts is recorded as %+v, want %+v", what, got, want)
			}
		}
		check("--skip-mutation")
		carryVerify(t, id)
		if len(leg.runs) != 0 {
			t.Errorf("Stryker was launched over %v", leg.runs)
		}
		check("the next verify")

		if err := os.Remove(filepath.Join(dir, "web/gen.ts")); err != nil {
			t.Fatal(err)
		}
		carryVerify(t, id)
		tests, _ := carryRecord(t, dir, id)
		if got := skipRows(tests, "web/gen.ts"); len(got) != 1 || !strings.Contains(got[0].Reason, "no longer exists") {
			t.Errorf("deleted: gen.ts is recorded as %+v, want once, as gone", got)
		}
	})
	t.Run("settings changed since", func(t *testing.T) {
		// The skip is the old settings' answer, and only the leg kept beside it
		// says which those were.
		const id = "skipmoved"
		_, leg, _ := setup(t, id)
		mustRunSet(t, "mutation.stryker.workdir", "web")
		carryVerify(t, id)
		wantFiles(t, "new settings", leg.last(t), "web/c.ts", "web/gen.ts")
	})
}

// TestChangedSettingAsksStrykerAgainWhenItLeftEverythingOut: such a run records
// no leg, so the skip alone says which settings it is the answer to.
func TestChangedSettingAsksStrykerAgainWhenItLeftEverythingOut(t *testing.T) {
	const id = "allskipped"
	dir := carryRepo(t, id, "web/gen.ts")
	leg := tsLeg()
	leg.excluded = map[string]bool{"web/gen.ts": true}
	useCarryLegs(t, leg)
	carryVerify(t, id)
	wantFiles(t, "first run", leg.last(t), "web/gen.ts")
	if tests, _ := carryRecord(t, dir, id); len(tests.Languages) != 0 || len(skipRows(tests, "web/gen.ts")) != 1 {
		t.Fatalf("fixture: legs %+v, skipped %+v; want no leg and one skip", tests.Languages, tests.Skipped)
	}
	unchanged := func(what string) {
		t.Helper()
		carryVerify(t, id)
		if len(leg.runs) != 0 {
			t.Errorf("%s: nothing changed, and Stryker was launched over %v", what, leg.runs)
			leg.runs = nil
		}
	}
	unchanged("after the first run")

	mustRunSet(t, "mutation.stryker.workdir", "web")
	carryVerify(t, id, "--skip-mutation")
	out := carryVerify(t, id)
	wantFiles(t, "new settings", leg.last(t), "web/gen.ts")
	if want := "  re-measuring web/gen.ts: the [mutation] settings changed\n"; !strings.Contains(out, want) {
		t.Errorf("%q was not printed:\n%s", want, out)
	}
	unchanged("after asking again")
}

// TestCappedNames: at the cap every name is printed, and past it the count is of
// the names left out.
func TestCappedNames(t *testing.T) {
	names := make([]string, scopeFileListCap+3)
	for i := range names {
		names[i] = scopeSummaryFile(i)
	}
	whole := strings.Join(names[:scopeFileListCap], ", ")
	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, ""},
		{1, names[0]},
		{scopeFileListCap, whole},
		{scopeFileListCap + 1, whole + " (+1 more)"},
		{scopeFileListCap + 3, whole + " (+3 more)"},
	} {
		if got := cappedNames(names[:tc.n]); got != tc.want {
			t.Errorf("cappedNames of %d names = %q, want %q", tc.n, got, tc.want)
		}
	}
}
