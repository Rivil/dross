package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/verify"
)

// twoLegs is a carryRepo whose gremlins leg runs on this machine or on helicon,
// and answers the same on both: what the tool says of each file is one JSON
// object under rows, by the file's path.
type twoLegs struct {
	t       *testing.T
	dir, id string
	rows    string
	ts      *carryLeg
	// host is whether helicon is granted, asked how often it was asked for, and
	// hostErr what that comes to.
	host    bool
	asked   int
	hostErr error
	rec     *detachRecorder
}

// twoLegsRepo has every file killed once, and adds a row per entry of survivors:
// the status of one more mutant on line 3 of that file.
func twoLegsRepo(t *testing.T, id string, survivors map[string]string, files ...string) *twoLegs {
	t.Helper()
	l := &twoLegs{t: t, id: id, rows: t.TempDir(), ts: tsLeg(), rec: &detachRecorder{}}
	l.dir = carryRepo(t, id, files...)
	writeScopeFile(t, l.dir, ".gitignore", "/reports/\n")
	mustGit(t, l.dir, "add", ".gitignore")
	mustGit(t, l.dir, "commit", "-qm", "ignore tool reports")
	for _, f := range files {
		if strings.HasSuffix(f, ".go") && !strings.HasSuffix(f, "_test.go") {
			statuses := []string{"KILLED"}
			if s := survivors[f]; s != "" {
				statuses = append(statuses, s)
			}
			l.answer(f, statuses...)
		}
	}
	// It reports on every file of its package that the argv does not exclude, and
	// writes no report when that leaves none.
	bin := t.TempDir()
	script := `#!/bin/sh
all="$*"
while [ $# -gt 0 ]; do
  case "$1" in --output) out="$2" ;; ./*) pkg="$1" ;; esac
  shift
done
rows=
for f in '` + l.rows + `'/"$pkg"/*.go; do
  [ -e "$f" ] || continue
  name=$(basename "$f" .go)
  case "$all" in *"$name\\.go"*) continue ;; esac
  rows="$rows${rows:+,}$(cat "$f")"
done
[ -z "$rows" ] || printf '{"go_module":"example.com/x","elapsed_time":60,"files":[%s]}' "$rows" > "$out"
`
	if err := os.WriteFile(filepath.Join(bin, "gremlins"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	prev := configuredAdaptersFn
	t.Cleanup(func() { configuredAdaptersFn = prev })
	configuredAdaptersFn = func(_ *project.Project, _ string, skip bool, _ string, _ remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
		if skip {
			return nil, mutationTuning{}, nil
		}
		l.asked++
		g := &mutation.Gremlins{ProjectRoot: l.dir, Workers: 3, FileScoped: true, KeepUncovered: true}
		tuning := mutationTuning{}
		if l.host {
			g.Remote = detachTarget()
			tuning.Target = g.Remote
		}
		return []mutation.Adapter{g, l.ts}, tuning, l.hostErr
	}
	return l
}

// answer sets what the tool reports for file: one mutant per status on line 3,
// or no row at all.
func (l *twoLegs) answer(file string, statuses ...string) {
	l.t.Helper()
	path := filepath.Join(l.rows, file)
	if len(statuses) == 0 {
		if err := os.Remove(path); err != nil {
			l.t.Fatal(err)
		}
		return
	}
	ops := []string{"CONDITIONALS_NEGATION", "CONDITIONALS_BOUNDARY"}
	var mutants []string
	for i, s := range statuses {
		mutants = append(mutants, mutantJSON(3, ops[i], s))
	}
	mustWrite(l.t, path, `{"file_name":"`+filepath.Base(file)+`","mutations":[`+strings.Join(mutants, ",")+`]}`)
}

// during has l report to the subtest t until it ends.
func (l *twoLegs) during(t *testing.T) {
	was := l.t
	l.t = t
	t.Cleanup(func() { l.t = was })
}

func (l *twoLegs) root() string { return filepath.Join(l.dir, RootDirName) }

func (l *twoLegs) edit(file, expr string) {
	l.t.Helper()
	writeScopeFile(l.t, l.dir, file, carrySource(file, expr))
}

// attached is a verify on this machine.
func (l *twoLegs) attached(args ...string) string {
	l.t.Helper()
	l.host = false
	return carryVerify(l.t, append([]string{l.id}, args...)...)
}

// dispatch is verify --detach. rec is what it did.
func (l *twoLegs) dispatch(args ...string) (string, error) {
	l.t.Helper()
	l.host, l.rec = true, &detachRecorder{}
	l.rec.install(l.t)
	var out string
	err := runCmdCapturing(l.t, &out, Verify(), append([]string{l.id, "--detach"}, args...)...)
	return out, err
}

// dispatched is a dispatch that worked, and has since finished on the host.
func (l *twoLegs) dispatched(args ...string) (string, *localstore.DetachedRun) {
	l.t.Helper()
	out, err := l.dispatch(args...)
	if err != nil {
		l.t.Fatalf("verify --detach %v: %v\n%s", args, err, out)
	}
	if len(l.rec.scripts) != 1 {
		l.t.Fatalf("dispatched %d runs, want one:\n%s", len(l.rec.scripts), out)
	}
	run := l.record()
	if run == nil {
		l.t.Fatal("the dispatch left no record")
	}
	l.hostFinished(l.rec.scripts[0])
	return out, run
}

func (l *twoLegs) record() *localstore.DetachedRun {
	l.t.Helper()
	run, err := findDetachedRun(l.root(), l.dir, l.id)
	if err != nil {
		l.t.Fatal(err)
	}
	return run
}

// hostFinished has the host hold what the gremlins calls in script come to with
// the files there are now, and returns the report names that are asked for.
func (l *twoLegs) hostFinished(script string) *[]string {
	l.t.Helper()
	paths, err := filepath.Glob(filepath.Join(l.rows, "*", "*.go"))
	if err != nil {
		l.t.Fatal(err)
	}
	reports := map[string][]string{} // by package
	for _, p := range paths {
		if !strings.Contains(script, regexp.QuoteMeta(filepath.Base(p))) {
			pkg := "./" + filepath.Base(filepath.Dir(p))
			reports[pkg] = append(reports[pkg], mustRead(l.t, p))
		}
	}
	stubFinishedRun(l.t)
	stubHostLog(l.t)
	var asked []string
	detachFetchReports = func(_ remote.Target, localRoot string, steps []mutation.PackageStep) error {
		for _, s := range steps {
			asked = append(asked, filepath.ToSlash(s.ReportRel))
			for _, rel := range []string{s.ReportRel, s.ExitRel} {
				if err := os.Remove(filepath.Join(localRoot, rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			if !strings.Contains(script, s.ReportRel) {
				continue
			}
			mustWrite(l.t, filepath.Join(localRoot, s.ExitRel), "0\n")
			if rows := reports[s.Package]; len(rows) > 0 {
				mustWrite(l.t, filepath.Join(localRoot, s.ReportRel),
					`{"go_module":"example.com/x","elapsed_time":60,"files":[`+strings.Join(rows, ",")+`]}`)
			}
		}
		return nil
	}
	return &asked
}

// recordBytes is the phase's two files as they are on disk.
func (l *twoLegs) recordBytes() [2]string {
	l.t.Helper()
	tests, toml := verify.FilePaths(l.root(), l.id)
	return [2]string{mustRead(l.t, tests), mustRead(l.t, toml)}
}

func (l *twoLegs) restore(files [2]string) {
	l.t.Helper()
	tests, toml := verify.FilePaths(l.root(), l.id)
	mustWrite(l.t, tests, files[0])
	mustWrite(l.t, toml, files[1])
}

// comparable is the phase's record without what two measurements of one tree may
// differ in: their times, and the host they were made on.
func (l *twoLegs) comparable() (*verify.Tests, *verify.Verify) {
	l.t.Helper()
	tests, v := carryRecord(l.t, l.dir, l.id)
	if !v.Verify.GeneratedAt.Equal(tests.GeneratedAt) {
		l.t.Errorf("the two files are from different runs: %v and %v", tests.GeneratedAt, v.Verify.GeneratedAt)
	}
	tests.GeneratedAt, tests.MeasuredOn = time.Time{}, ""
	v.Verify.GeneratedAt, v.Summary.MeasuredOn = time.Time{}, ""
	for i := range tests.Languages {
		tests.Languages[i].MeasuredOn = ""
		for f, row := range tests.Languages[i].FileResults {
			if !row.Carried { // a carried row keeps its own time and host
				row.MeasuredAt, row.MeasuredOn = time.Time{}, ""
				tests.Languages[i].FileResults[f] = row
			}
		}
	}
	for i := range v.Summary.Legs {
		v.Summary.Legs[i].MeasuredOn = ""
	}
	return tests, v
}

// withoutPlacement takes out the one thing that may follow an edit made after
// the measurement: which NOT COVERED survivors are uncoverable and which are a
// test gap. The profile that says so can only be built from the files on disk.
func withoutPlacement(tests *verify.Tests, v *verify.Verify) (*verify.Tests, *verify.Verify) {
	v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap = 0, 0
	for _, leg := range tests.Languages {
		for i := range leg.Mutation.Surviving {
			leg.Mutation.Surviving[i].Placement = mutation.Unplaced
		}
	}
	return tests, v
}

func wantSameRecord(t *testing.T, what string, got, want *verify.Tests, gotToml, wantToml *verify.Verify) {
	t.Helper()
	asJSON := func(v any) string {
		b, err := json.MarshalIndent(v, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if g, w := asJSON(got), asJSON(want); g != w {
		t.Errorf("%s: tests.json is\n%s\nwant\n%s", what, g, w)
	}
	if !reflect.DeepEqual(gotToml, wantToml) {
		t.Errorf("%s: verify.toml is\n%s\nwant\n%s", what, asJSON(gotToml), asJSON(wantToml))
	}
}

// rewritePlan changes the recorded run's plan.
func (l *twoLegs) rewritePlan(to string) {
	l.t.Helper()
	run := l.record()
	run.Plan = to
	if err := localstore.ReplaceDetachedRun(l.root(), l.dir, run.RunID, *run); err != nil {
		l.t.Fatal(err)
	}
}

// TestDetachedReverifyRecordsWhatAnAttachedOneDoes: the same edit and the same
// reports, once through each, from the same earlier record.
func TestDetachedReverifyRecordsWhatAnAttachedOneDoes(t *testing.T) {
	l := twoLegsRepo(t, "equal", map[string]string{"pkg/a.go": "LIVED", "pkg/b.go": "NOT COVERED", "other/e.go": "LIVED"},
		"pkg/a.go", "pkg/b.go", "pkg/x_test.go", "other/e.go", "web/c.ts", "docs/d.md")
	mustGit(t, l.dir, "rm", "-q", "b.go")
	mustGit(t, l.dir, "commit", "-qm", "the phase deletes b.go")
	l.attached()
	before := l.recordBytes()
	l.edit("pkg/a.go", "2 > 1")
	writeScopeFile(t, l.dir, "README.txt", "changed, and no tool's\n")

	l.attached()
	attached, attachedToml := l.comparable()
	if !rowOf(attached, "pkg/b.go").Carried || !rowOf(attached, "web/c.ts").Carried || rowOf(attached, "pkg/a.go").Carried {
		t.Fatalf("fixture: want pkg/a.go alone measured, got %+v", attached.Languages)
	}
	if len(skipRows(attached, "b.go")) != 1 || len(skipRows(attached, "docs/d.md")) != 1 || len(attached.NotRemeasured) == 0 || attached.Languages[0].Settings == "" {
		t.Fatalf("fixture: want skips, a change nothing looked at and settings to compare, got %+v", attached)
	}

	l.restore(before)
	l.dispatched()
	if l.recordBytes() != before {
		t.Error("the dispatch changed the phase's record")
	}
	collectCapturing(t, l.id)
	tests, _ := carryRecord(t, l.dir, l.id)
	if tests.MeasuredOn != "helicon, local" || tests.Languages[0].MeasuredOn != "helicon, local" {
		t.Errorf("measured on %q, the leg on %q; want helicon, and local for what was carried", tests.MeasuredOn, tests.Languages[0].MeasuredOn)
	}
	if a, b := rowOf(tests, "pkg/a.go").MeasuredOn, rowOf(tests, "pkg/b.go").MeasuredOn; a != "helicon" || b != "local" {
		t.Errorf("a.go is on %q and b.go on %q, want helicon for the one measured and local for the one carried", a, b)
	}
	got, gotToml := l.comparable()
	wantSameRecord(t, "detached", got, attached, gotToml, attachedToml)
	if l.record() != nil {
		t.Error("the collected run is still recorded")
	}
}

// TestNothingInBetweenChangesTheCollectedRecord: one dispatch, collected after
// each thing that can happen to the checkout while the run is out, and after all
// of them.
func TestNothingInBetweenChangesTheCollectedRecord(t *testing.T) {
	l := twoLegsRepo(t, "between", map[string]string{"pkg/a.go": "NOT COVERED", "pkg/b.go": "LIVED"}, "pkg/a.go", "pkg/b.go")
	// A profile of the files on disk: A's line has a block no test ran, until an
	// edit takes the line away from it.
	profile := func(line int) *survivor.Profile {
		path := filepath.Join(t.TempDir(), "cover.out")
		mustWrite(t, path, fmt.Sprintf("mode: set\nexample.com/x/pkg/a.go:%d.1,%d.60 1 0\n", line, line))
		p, err := survivor.ParseProfile(path)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	asDispatched, moved := profile(3), profile(5)
	stubNotCoveredProfile(t, nil) // puts the real one back
	notCoveredProfileFn = func(root string, _ []string) *survivor.Profile {
		if strings.Contains(mustRead(t, filepath.Join(root, "pkg/a.go")), "// moved") {
			return moved
		}
		return asDispatched
	}

	l.attached()
	l.edit("pkg/a.go", "2 > 1")
	l.dispatched()
	localToml := filepath.Join(l.root(), LocalFile)
	run, before := mustRead(t, localToml), l.recordBytes()
	collectCapturing(t, l.id)
	full, fullToml := l.comparable()
	if fullToml.Summary.MutantsTestGap != 1 || fullToml.Summary.MutantsNoBlock != 0 {
		t.Fatalf("fixture: summary %+v, want a.go's survivor a test gap", fullToml.Summary)
	}
	if fullToml.Summary.MutantsSurvived != 2 || !rowOf(full, "pkg/b.go").Carried {
		t.Fatalf("fixture: want a.go's survivor measured and b.go's carried, got %+v", full.Languages)
	}
	head := mustGit(t, l.dir, "rev-parse", "HEAD")

	type step struct {
		name string
		do   func(t *testing.T)
	}
	steps := []step{
		{"b.go edited", func(*testing.T) { l.edit("pkg/b.go", "3 > 1") }},
		{"c.go committed", func(t *testing.T) {
			writeScopeFile(t, l.dir, "pkg/c.go", carrySource("pkg/c.go", "1 > 0"))
			l.answer("pkg/c.go", "LIVED")
			mustGit(t, l.dir, "add", "pkg/c.go")
			mustGit(t, l.dir, "commit", "-qm", "c.go joins the phase")
		}},
		{"an attached verify", func(*testing.T) { l.attached() }},
		{"tests.json deleted", func(t *testing.T) {
			tests, _ := verify.FilePaths(l.root(), l.id)
			if err := os.Remove(tests); err != nil {
				t.Fatal(err)
			}
		}},
		{"a.go edited", func(t *testing.T) {
			writeScopeFile(t, l.dir, "pkg/a.go", "package x\n\n// moved\n\nfunc A() bool { return 2 > 1 }\n")
		}},
	}
	collectAfter := func(name string, steps ...step) {
		t.Run(name, func(t *testing.T) {
			l.during(t)
			mustWrite(t, localToml, run)
			l.restore(before)
			l.edit("pkg/a.go", "2 > 1")
			l.edit("pkg/b.go", "1 > 0")
			mustGit(t, l.dir, "reset", "-q", "--soft", head)
			mustGit(t, l.dir, "reset", "-q")
			for _, at := range []string{l.dir, l.rows} {
				if err := os.RemoveAll(filepath.Join(at, "pkg/c.go")); err != nil {
					t.Fatal(err)
				}
			}
			for _, s := range steps {
				s.do(t)
			}
			collectCapturing(t, l.id)
			got, gotToml := l.comparable()
			want, wantToml := full, fullToml
			if steps[len(steps)-1].name == "a.go edited" {
				// The test of withoutPlacement: here it has something to leave out.
				if gotToml.Summary.MutantsNoBlock != 1 || gotToml.Summary.MutantsTestGap != 0 {
					t.Errorf("summary %+v, want the edit to move the survivor to uncoverable", gotToml.Summary)
				}
				got, gotToml = withoutPlacement(got, gotToml)
				want, wantToml = withoutPlacement(reloaded(t, full), copied(fullToml))
				if got.Languages[0].Mutation.Surviving[0].Key == "" {
					t.Error("a.go's survivor has no key to compare")
				}
			}
			wantSameRecord(t, name, got, want, gotToml, wantToml)
		})
	}
	for _, s := range steps {
		collectAfter(s.name, s)
	}
	collectAfter("all of it", steps...)
}

// reloaded is a copy of tests that shares nothing with it.
func reloaded(t *testing.T, tests *verify.Tests) *verify.Tests {
	t.Helper()
	b, err := json.Marshal(tests)
	if err != nil {
		t.Fatal(err)
	}
	var out verify.Tests
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return &out
}

func copied(v *verify.Verify) *verify.Verify {
	out := *v
	return &out
}

// TestDetachDispatchesOnlyTheChangedFile, and counts only its sites. Its package
// can be deleted here before the collect.
func TestDetachDispatchesOnlyTheChangedFile(t *testing.T) {
	l := twoLegsRepo(t, "onefile", map[string]string{"pkg/a.go": "LIVED", "pkg/b.go": "LIVED"}, "pkg/a.go", "pkg/b.go", "other/e.go")
	l.attached()
	rewriteTests(t, l.dir, l.id, func(tests *verify.Tests) {
		for i := range tests.Languages[0].Mutation.Surviving {
			tests.Languages[0].Mutation.Surviving[i].Note = "a note on it"
		}
	})
	l.edit("pkg/a.go", "2 > 1")
	out, run := l.dispatched()

	script := l.rec.scripts[0]
	if !strings.Contains(script, `b\.go`) || strings.Contains(script, `a\.go`) || strings.Contains(script, "gremlins/other") {
		t.Errorf("the host was not given pkg/a.go alone:\n%s", script)
	}
	if !strings.Contains(out, "  ./pkg  2 sites\n") || !strings.Contains(out, "total 2 sites\n") || strings.Contains(out, "./other") {
		t.Errorf("the sites are not a.go's two alone:\n%s", out)
	}
	if want := []string{"1 file(s), carrying 2", "  re-measuring pkg/a.go: it changed since it was measured"}; !slices.Equal(planBlock(t, out), want) {
		t.Errorf("the plan was printed as %q, want %q", planBlock(t, out), want)
	}
	if !strings.Contains(run.Plan, "pkg/b.go") || strings.Contains(run.Plan, "a note on it") {
		t.Error("a survivor's note was kept in local.toml")
	}

	asked := l.hostFinished(script)
	if err := os.RemoveAll(filepath.Join(l.dir, "pkg")); err != nil {
		t.Fatal(err)
	}
	collectCapturing(t, l.id)
	if want := []string{"reports/gremlins/pkg.scoped.json"}; !slices.Equal(*asked, want) {
		t.Errorf("collected %v, want %v", *asked, want)
	}
	tests, v := carryRecord(t, l.dir, l.id)
	if a, b := rowOf(tests, "pkg/a.go"), rowOf(tests, "pkg/b.go"); a.Carried || a.Survived != 1 || !b.Carried || b.Survived != 1 {
		t.Errorf("a.go = %+v, b.go = %+v; want one measured and one carried", a, b)
	}
	if len(skipRows(tests, "pkg/a.go"))+len(skipRows(tests, "pkg/b.go")) != 0 || v.Summary.MutantsSurvived != 2 {
		t.Errorf("skipped %+v, %d survivors; want the files the run had to count as they were", tests.Skipped, v.Summary.MutantsSurvived)
	}
}

// TestDetachPlanLeavesNotesOut, and only from what is stored.
func TestDetachPlanLeavesNotesOut(t *testing.T) {
	m := mutation.Mutant{File: "a.go", Line: 3, Key: "k", Note: "routed to later"}
	leg := func() verify.LanguageRun {
		return verify.LanguageRun{Tool: "gremlins", Mutation: &mutation.Report{Surviving: []mutation.Mutant{m}}}
	}
	prior := &verify.Tests{
		Languages:    []verify.LanguageRun{leg(), {Tool: "stryker", Error: "it broke"}},
		LastMeasured: []verify.LanguageRun{leg()},
		OutOfScope:   []verify.OutOfScopeMutant{{File: "b.go", Note: "n"}},
	}
	kept := keptPrior(prior)
	if len(kept.Languages) != 1 || len(kept.LastMeasured) != 1 || len(kept.OutOfScope) != 0 {
		t.Fatalf("kept %+v, want the two legs that have a result", kept)
	}
	for _, l := range []verify.LanguageRun{kept.Languages[0], kept.LastMeasured[0]} {
		if s := l.Mutation.Surviving[0]; s.Note != "" || s.Key != "k" || s.Line != 3 {
			t.Errorf("kept %+v, want the survivor without its note", s)
		}
	}
	if prior.Languages[0].Mutation.Surviving[0] != m || prior.LastMeasured[0].Mutation.Surviving[0] != m {
		t.Error("the record the plan was made from was changed")
	}
	if keptPrior(nil) != nil {
		t.Error("no earlier run became an empty one")
	}
}

// TestDetachWithNothingChangedStaysHere: the record is written again without a
// host, which is not even there to ask.
func TestDetachWithNothingChangedStaysHere(t *testing.T) {
	l := twoLegsRepo(t, "unchanged", map[string]string{"pkg/a.go": "LIVED"}, "pkg/a.go", "pkg/b.go", "web/c.ts")
	l.attached()
	l.ts.last(t)
	first, _ := carryRecord(t, l.dir, l.id)
	asked := l.asked
	l.hostErr = errors.New("no host answers")

	out, err := l.dispatch()
	if err != nil {
		t.Fatalf("verify --detach: %v\n%s", err, out)
	}
	if len(l.rec.order) != 0 || l.asked != asked || len(l.ts.runs) != 0 {
		t.Errorf("the host saw %v, adapters were asked for %d more times, stryker got %v; want nothing", l.rec.order, l.asked-asked, l.ts.runs)
	}
	if l.record() != nil {
		t.Error("a run that was never started is recorded")
	}
	tests, v := carryRecord(t, l.dir, l.id)
	if !tests.GeneratedAt.After(first.GeneratedAt) || !v.Verify.GeneratedAt.Equal(tests.GeneratedAt) {
		t.Errorf("generated_at %v and %v, want one new time after %v", tests.GeneratedAt, v.Verify.GeneratedAt, first.GeneratedAt)
	}
	if v.Summary.MutantsSurvived != 1 || !rowOf(tests, "pkg/a.go").Carried || !rowOf(tests, "web/c.ts").Carried {
		t.Errorf("summary %+v, want the first run's results carried", v.Summary)
	}
	if !strings.Contains(out, "nothing is dispatched") {
		t.Errorf("it does not say that no run was started:\n%s", out)
	}
}

// TestDetachFullDispatchesEverything the phase has in scope.
func TestDetachFullDispatchesEverything(t *testing.T) {
	l := twoLegsRepo(t, "detachfull", nil, "pkg/a.go", "pkg/b.go", "other/e.go")
	l.attached()
	out, _ := l.dispatched("--full")
	if want := []string{"3 file(s), carrying 0", "  re-measuring other/e.go, pkg/a.go, pkg/b.go: --full was passed"}; !slices.Equal(planBlock(t, out), want) {
		t.Errorf("the plan was printed as %q, want %q", planBlock(t, out), want)
	}
	if script := l.rec.scripts[0]; strings.Contains(script, `a\.go`) || strings.Contains(script, `b\.go`) || !strings.Contains(script, "other.scoped.json") {
		t.Errorf("a file was left out of the run:\n%s", script)
	}
	collectCapturing(t, l.id)
	tests, _ := carryRecord(t, l.dir, l.id)
	for _, f := range []string{"pkg/a.go", "pkg/b.go", "other/e.go"} {
		if row := rowOf(tests, f); row.Carried || row.Killed != 1 || row.Tree != tests.MeasuredTree {
			t.Errorf("%s = %+v, want it measured", f, row)
		}
	}
}

// TestRunThatCameToNothingLeavesTheRecord: the results stay what they were, byte
// for byte, and the next verify measures no more than it would have.
func TestRunThatCameToNothingLeavesTheRecord(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, l *twoLegs){
		"cancelled": func(t *testing.T, l *twoLegs) {
			stubCancel(t, nil)
			captureStdout(t, func() {
				if err := runCmd(t, Verify(), "status", "--cancel", l.id); err != nil {
					t.Fatal(err)
				}
			})
		},
		"failed on the host": func(t *testing.T, l *twoLegs) {
			stubStatus(t, cutShort(), nil)
			var err error
			captureStdout(t, func() { err = collectDetached(l.id) })
			if exitCodeOf(err) != exitResultsFailed {
				t.Errorf("collect = %v, want exit %d", err, exitResultsFailed)
			}
			assertRecordKept(t, l.root(), l.id)
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := twoLegsRepo(t, "cametonothing", map[string]string{"pkg/b.go": "LIVED"}, "pkg/a.go", "pkg/b.go")
			l.attached()
			before := l.recordBytes()
			l.edit("pkg/a.go", "2 > 1")
			l.dispatched()
			end(t, l)
			if l.recordBytes() != before {
				t.Error("the phase's record changed")
			}
			if got := planBlock(t, l.attached())[0]; got != "1 file(s), carrying 1" {
				t.Errorf("the next verify plans %q, want a.go measured and b.go carried", got)
			}
		})
	}
}

// TestUnusablePlanRefusesTheCollect before the host is asked and before anything
// is written, and leaves the run to be cancelled.
func TestUnusablePlanRefusesTheCollect(t *testing.T) {
	l := twoLegsRepo(t, "badplan", map[string]string{"pkg/b.go": "LIVED"}, "pkg/a.go", "pkg/b.go")
	l.attached()
	l.edit("pkg/a.go", "2 > 1")
	_, run := l.dispatched()
	changed := func(edit func(*detachPlan)) string {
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
	const out = "../outside.go"
	for _, tc := range []struct{ name, plan, want string }{
		{"not JSON", "{ broken", "invalid character"},
		{"cut short", run.Plan[:len(run.Plan)/2], "unexpected end"},
		{"null", "null", "no scope"},
		{"no scope", changed(func(p *detachPlan) { p.Scope = nil }), "no scope"},
		{"nothing dispatched", changed(func(p *detachPlan) { p.Files = nil }), "no file that was dispatched"},
		{"carries from nothing", changed(func(p *detachPlan) { p.Prior = nil }), "no earlier results"},
		{"scope climbs", changed(func(p *detachPlan) { p.Scope.Files = append(p.Scope.Files, out) }), out},
		{"hunks climb", changed(func(p *detachPlan) { p.Scope.Hunks[out] = nil }), out},
		{"files climb", changed(func(p *detachPlan) { p.Files = []string{out} }), out},
		{"a dispatched file is absolute", changed(func(p *detachPlan) { p.Files = []string{"/etc/x.go"} }), "/etc/x.go"},
		{"gone climbs", changed(func(p *detachPlan) { p.Gone = []string{out} }), out},
		{"carry climbs", changed(func(p *detachPlan) { p.Carry = []string{out} }), out},
		{"reused climbs", changed(func(p *detachPlan) { p.Reused = []string{out} }), out},
		{"reuses what it does not carry", changed(func(p *detachPlan) { p.Reused, p.Carry = p.Carry, nil }), "does not carry"},
		{"not remeasured climbs", changed(func(p *detachPlan) { p.NotRemeasured = []string{out} }), out},
		{"sites climb", changed(func(p *detachPlan) { p.Sites[out] = 1 }), out},
		{"a skip climbs", changed(func(p *detachPlan) { p.Skipped = []verify.SkippedFile{{File: out}} }), out},
		{"an earlier skip climbs", changed(func(p *detachPlan) { p.Prior.Skipped = []verify.SkippedFile{{File: out}} }), out},
		{"an earlier row climbs", changed(func(p *detachPlan) { p.Prior.Languages[0].FileResults[out] = verify.FileResult{} }), out},
		{"an earlier survivor climbs", changed(func(p *detachPlan) { p.Prior.Languages[0].Mutation.Surviving[0].File = out }), out},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l.during(t)
			l.rewritePlan(tc.plan)
			asked := l.hostFinished(l.rec.scripts[0])
			status := stubStatus(t, remote.RunStatus{DirExists: true, State: "finished", HasExit: true}, nil)
			before := l.recordBytes()
			var err error
			captureStdout(t, func() { err = collectDetached(l.id) })
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "--cancel "+l.id) {
				t.Errorf("collect = %v, want a refusal that says %q and how to give the run up", err, tc.want)
			}
			if len(*asked) != 0 || len(*status) != 0 {
				t.Errorf("the host was asked for %v and %v before the refusal", *status, *asked)
			}
			if l.recordBytes() != before {
				t.Error("a refused collect wrote to the phase's record")
			}
			assertRecordKept(t, l.root(), l.id)
		})
	}
}

// resumeOut is a run over b.go that is out, or done on its host, and reuses what a
// dead run found of a.go: two kills.
func resumeOut(t *testing.T, id string) (l *twoLegs, dead, out *localstore.DetachedRun) {
	t.Helper()
	l = twoLegsRepo(t, id, nil, "pkg/a.go", "pkg/b.go")
	_, dead = l.dispatched()
	l.resumed(l.diedAfter(dead.RunID, "pkg/a.go"), "--detach")
	out = l.wantPlan([]string{"pkg/b.go"}, []string{"pkg/a.go"})
	l.hostFinished(l.rec.scripts[0])
	return l, dead, out
}

// attachedSince is a verify here of both files, with a.go edited since the dispatch
// and a survivor in each. It returns what that recorded.
func (l *twoLegs) attachedSince() *verify.Tests {
	l.t.Helper()
	l.edit("pkg/a.go", "2 > 1")
	l.answer("pkg/a.go", "KILLED", "LIVED")
	l.answer("pkg/b.go", "KILLED", "LIVED")
	l.attached()
	tests, _ := carryRecord(l.t, l.dir, l.id)
	for _, f := range []string{"pkg/a.go", "pkg/b.go"} {
		if row := rowOf(tests, f); row.Carried || row.Survived != 1 {
			l.t.Fatalf("fixture: %s = %+v, want it measured here", f, row)
		}
	}
	return tests
}

func survivorsOf(tests *verify.Tests, file string) []mutation.Mutant {
	var out []mutation.Mutant
	for _, leg := range tests.Languages {
		for _, m := range leg.Mutation.Surviving {
			if m.File == file {
				out = append(out, m)
			}
		}
	}
	return out
}

// wantDeadRunsResult: tests has for a.go what the dead run found.
func wantDeadRunsResult(t *testing.T, tests *verify.Tests, dead *localstore.DetachedRun) {
	t.Helper()
	row := rowOf(tests, "pkg/a.go")
	if !row.Carried || row.Killed != 2 || row.Survived != 0 || row.Tree != dead.MeasuredTree || !row.MeasuredAt.Equal(dead.DispatchedAt) || row.MeasuredOn != "helicon" {
		t.Errorf("a.go = %+v, want the dead run's result", row)
	}
}

// TestCollectKeepsANewerResult the phase's record has by then for a file that was
// reused from a dead run. The file the run measured itself is the run's.
func TestCollectKeepsANewerResult(t *testing.T) {
	l, dead, run := resumeOut(t, "newer")
	between := l.attachedSince()
	collectCapturing(t, l.id)
	tests, v := carryRecord(t, l.dir, l.id)

	got, want := rowOf(tests, "pkg/a.go"), rowOf(between, "pkg/a.go")
	want.Carried = true
	if !got.MeasuredAt.Equal(want.MeasuredAt) {
		t.Errorf("a.go was measured at %v, want %v", got.MeasuredAt, want.MeasuredAt)
	}
	got.MeasuredAt = want.MeasuredAt
	if got != want || got.Tree == dead.MeasuredTree || got.MeasuredOn != "local" {
		t.Errorf("a.go = %+v, want the newer %+v", got, want)
	}
	// Its line is looked up in the tree it was measured in, where it holds other code
	// than in the run's.
	gotS, wantS := survivorsOf(tests, "pkg/a.go"), survivorsOf(between, "pkg/a.go")
	if len(gotS) != 1 || len(wantS) != 1 || wantS[0].Key == "" || gotS[0].Key != wantS[0].Key || gotS[0].Line != wantS[0].Line {
		t.Errorf("a.go's survivors are %+v, want %+v", gotS, wantS)
	}
	if b := rowOf(tests, "pkg/b.go"); b.Carried || b.Killed != 1 || b.Survived != 0 || b.MeasuredOn != "helicon" || !b.MeasuredAt.Equal(run.DispatchedAt) {
		t.Errorf("b.go = %+v, want what the run measured", b)
	}
	if v.Summary.MutantsKilled != 2 || v.Summary.MutantsSurvived != 1 || tests.MeasuredOn != "helicon, local" {
		t.Errorf("summary %+v, measured on %q; want the two results added up, from both hosts", v.Summary, tests.MeasuredOn)
	}
	if len(tests.LastMeasured) != 0 {
		t.Errorf("last_measured = %+v, want the older result gone", tests.LastMeasured)
	}
}

// TestCollectFallsBackToTheDeadRunsResult when there is no newer one it can read.
func TestCollectFallsBackToTheDeadRunsResult(t *testing.T) {
	for name, between := range map[string]func(t *testing.T, l *twoLegs, testsPath string){
		"no verify in between": func(*testing.T, *twoLegs, string) {},
		"tests.json missing": func(t *testing.T, l *twoLegs, testsPath string) {
			l.attachedSince()
			if err := os.Remove(testsPath); err != nil {
				t.Fatal(err)
			}
		},
		"tests.json unreadable": func(t *testing.T, l *twoLegs, testsPath string) {
			l.attachedSince()
			mustWrite(t, testsPath, "{ broken")
		},
		"a plan without the list": func(t *testing.T, l *twoLegs, _ string) {
			l.attachedSince()
			l.rewritePlan(changedPlan(t, *l.record(), func(p *detachPlan) {
				if !slices.Equal(p.Reused, []string{"pkg/a.go"}) {
					t.Errorf("the plan lists %q as reused, want a.go", p.Reused)
				}
				p.Reused = nil
			}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			l, dead, _ := resumeOut(t, "fallbackrow")
			testsPath, _ := verify.FilePaths(l.root(), l.id)
			between(t, l, testsPath)
			captureStderr(t, func() { collectCapturing(t, l.id) })
			tests, _ := carryRecord(t, l.dir, l.id)
			wantDeadRunsResult(t, tests, dead)
			if b := rowOf(tests, "pkg/b.go"); b.Carried || b.Killed != 1 || b.Survived != 0 {
				t.Errorf("b.go = %+v, want what the run measured", b)
			}
		})
	}
}

// TestCollectRecordsNoResultForOneItCannotUse: tests.json has a newer result of
// a.go, and no verify.toml vouches for it. The older one does not take its place.
func TestCollectRecordsNoResultForOneItCannotUse(t *testing.T) {
	l, _, run := resumeOut(t, "unusable")
	l.attachedSince()
	_, toml := verify.FilePaths(l.root(), l.id)
	if err := os.Remove(toml); err != nil {
		t.Fatal(err)
	}
	warned := captureStderr(t, func() { collectCapturing(t, l.id) })
	if !strings.Contains(warned, "pkg/a.go") || !strings.Contains(warned, run.RunID) || !strings.Contains(warned, "not measured") {
		t.Errorf("the warning does not say what became of a.go:\n%s", warned)
	}

	tests, leg := recordedLeg(t, l.dir, l.id)
	if _, ok := verify.PriorResults(tests)["pkg/a.go"]; ok || !slices.Equal(leg.Files, []string{"pkg/a.go", "pkg/b.go"}) {
		t.Errorf("a.go: rows %+v over %q; want it in the leg with no row anywhere", leg.FileResults, leg.Files)
	}
	if b := rowOf(tests, "pkg/b.go"); b.Carried || b.Killed != 1 {
		t.Errorf("b.go = %+v, want what the run measured", b)
	}
	var named bool
	for _, f := range loadVerifyToml(t, l.dir, l.id).Findings {
		named = named || strings.Contains(f.Text, "did not measure pkg/a.go")
	}
	if !named {
		t.Error("no finding says that a.go was not measured")
	}
	if got := planBlock(t, l.attached())[0]; got != "1 file(s), carrying 1" {
		t.Errorf("the next verify plans %q, want a.go measured and b.go carried", got)
	}
}

// TestFileReusedTwiceGivesWay to a newer result all the same: the run that was told
// to reuse it died as well, and passed it on.
func TestFileReusedTwiceGivesWay(t *testing.T) {
	l := twoLegsRepo(t, "reusedtwice", nil, "pkg/a.go", "pkg/b.go", "pkg/c.go")
	_, one := l.dispatched()
	l.resumed(l.diedAfter(one.RunID, "pkg/a.go"), "--detach")
	two := l.wantPlan([]string{"pkg/b.go", "pkg/c.go"}, []string{"pkg/a.go"})
	l.resumed(l.diedAfter(two.RunID, "pkg/b.go"), "--detach")
	l.wantPlan([]string{"pkg/c.go"}, []string{"pkg/a.go", "pkg/b.go"})
	l.hostFinished(l.rec.scripts[0])

	between := l.attachedSince()
	collectCapturing(t, l.id)
	tests, _ := carryRecord(t, l.dir, l.id)
	for _, f := range []string{"pkg/a.go", "pkg/b.go"} {
		if got, want := rowOf(tests, f), rowOf(between, f); !got.Carried || got.Survived != 1 || !got.MeasuredAt.Equal(want.MeasuredAt) {
			t.Errorf("%s = %+v, want the newer %+v", f, got, want)
		}
	}
	if row := rowOf(tests, "pkg/c.go"); row.Carried || row.MeasuredOn != "helicon" {
		t.Errorf("c.go = %+v, want what the run measured", row)
	}
}

// TestOnlyAnUncollectedResultIsListed: b.go's is in the phase's record too, and the
// run that died was only told to carry it.
func TestOnlyAnUncollectedResultIsListed(t *testing.T) {
	l := twoLegsRepo(t, "listed", nil, "pkg/a.go", "pkg/b.go", "pkg/c.go")
	l.attached()
	l.edit("pkg/a.go", "2 > 1")
	l.edit("pkg/c.go", "2 > 1")
	_, first := l.dispatched()
	reused := func() []string {
		t.Helper()
		plan, err := openDetachPlan(l.dir, *l.record(), "")
		if err != nil {
			t.Fatal(err)
		}
		return plan.Reused
	}
	if got := reused(); len(got) != 0 {
		t.Errorf("with no dead run, %q is listed as reused", got)
	}
	l.resumed(l.diedAfter(first.RunID, "pkg/a.go"), "--detach")
	l.wantPlan([]string{"pkg/c.go"}, []string{"pkg/a.go", "pkg/b.go"})
	if got := reused(); !slices.Equal(got, []string{"pkg/a.go"}) {
		t.Errorf("%q is listed as reused, want a.go alone", got)
	}
}

// TestRunWithoutAPlanIsCollectedAsBefore: over the scope as it is now, carrying
// nothing.
func TestRunWithoutAPlanIsCollectedAsBefore(t *testing.T) {
	l := twoLegsRepo(t, "noplan", nil, "pkg/a.go", "pkg/b.go", "other/e.go")
	l.attached()
	l.edit("pkg/a.go", "2 > 1")
	_, run := l.dispatched()
	if run.Plan == "" {
		t.Fatal("the dispatch kept no plan")
	}
	l.rewritePlan("")
	asked := l.hostFinished(l.rec.scripts[0])
	collectCapturing(t, l.id)
	slices.Sort(*asked)
	if want := []string{"reports/gremlins/other.scoped.json", "reports/gremlins/pkg.scoped.json"}; !slices.Equal(*asked, want) {
		t.Errorf("collected %v, want every package in scope, %v", *asked, want)
	}
	tests, leg := recordedLeg(t, l.dir, l.id)
	if want := []string{"other/e.go", "pkg/a.go", "pkg/b.go"}; !slices.Equal(leg.Files, want) || leg.Settings != "" {
		t.Errorf("leg over %v with settings %q, want %v and none", leg.Files, leg.Settings, want)
	}
	if rowOf(tests, "pkg/b.go").Carried || len(tests.LastMeasured) != 0 || tests.MeasuredOn != "helicon" {
		t.Errorf("measured on %q with b.go %+v, %d legs kept; want nothing of the earlier run", tests.MeasuredOn, rowOf(tests, "pkg/b.go"), len(tests.LastMeasured))
	}
}

// TestResultsBaseHasToBeTheDispatchedOne: what the run measured was decided by
// the base it was dispatched with.
func TestResultsBaseHasToBeTheDispatchedOne(t *testing.T) {
	l := twoLegsRepo(t, "resultsbase", nil, "pkg/a.go")
	_, run := l.dispatched()
	before := mustRead(t, filepath.Join(l.root(), LocalFile))
	asked := l.hostFinished(l.rec.scripts[0])
	for _, tc := range []struct{ base, want string }{
		{"HEAD", run.RunID},
		{"nosuchrev", "does not resolve"},
	} {
		var err error
		captureStdout(t, func() { err = runCmd(t, Verify(), "results", l.id, "--base", tc.base) })
		if err == nil || !strings.Contains(err.Error(), "--base") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("--base %s: %v, want a refusal that says %q", tc.base, err, tc.want)
		}
	}
	if len(*asked) != 0 || mustRead(t, filepath.Join(l.root(), LocalFile)) != before {
		t.Errorf("a refused collect fetched %v, or changed the run's record", *asked)
	}
	captureStdout(t, func() {
		if err := runCmd(t, Verify(), "results", l.id, "--base", "base"); err != nil {
			t.Errorf("the base it was dispatched with: %v", err)
		}
	})
}

// TestDetachRefusesAnotherToolsFiles, changed or never measured, by name and with
// no host touched. One that is unchanged is carried beside the Go files.
func TestDetachRefusesAnotherToolsFiles(t *testing.T) {
	const id = "detachts"
	refused := func(t *testing.T, l *twoLegs, files string) {
		t.Helper()
		asked := l.asked
		out, err := l.dispatch()
		if err == nil || !strings.Contains(err.Error(), "the stryker leg has to measure "+files) || !strings.Contains(err.Error(), "`dross verify "+id+"`") {
			t.Errorf("err = %v, want a refusal that names %s and what to run\n%s", err, files, out)
		}
		if len(l.rec.order) != 0 || l.asked != asked || l.record() != nil {
			t.Errorf("the host saw %v and was asked for %d times before the refusal", l.rec.order, l.asked-asked)
		}
	}
	t.Run("never measured", func(t *testing.T) {
		refused(t, twoLegsRepo(t, id, nil, "pkg/a.go", "web/c.ts", "web/d.ts"), "web/c.ts, web/d.ts")
	})
	t.Run("edited", func(t *testing.T) {
		l := twoLegsRepo(t, id, nil, "pkg/a.go", "web/c.ts", "web/d.ts")
		l.attached()
		l.edit("pkg/a.go", "2 > 1")
		l.edit("web/d.ts", "2 > 1")
		refused(t, l, "web/d.ts")
	})
	t.Run("unchanged", func(t *testing.T) {
		l := twoLegsRepo(t, id, nil, "pkg/a.go", "web/c.ts")
		l.ts.survivors = map[string]bool{"web/c.ts": true}
		l.attached()
		first, _ := carryRecord(t, l.dir, l.id)
		l.edit("pkg/a.go", "2 > 1")
		l.dispatched()
		collectCapturing(t, l.id)
		tests, v := carryRecord(t, l.dir, l.id)
		if row := rowOf(tests, "web/c.ts"); !row.Carried || row.Survived != 1 || row.Tree != first.MeasuredTree {
			t.Errorf("c.ts = %+v, want the first run's result", row)
		}
		if len(v.Summary.Legs) != 2 || v.Summary.Legs[1].MeasuredOn != "local" || v.Summary.Legs[0].MeasuredOn != "helicon" {
			t.Errorf("legs %+v, want gremlins from helicon and stryker from here", v.Summary.Legs)
		}
	})
}

// TestSitesAreTheOnesCountedAtDispatch: a package that left no report had either
// nothing to mutate or was not measured, and only the files as they were
// dispatched say which.
func TestSitesAreTheOnesCountedAtDispatch(t *testing.T) {
	l := twoLegsRepo(t, "sites", nil, "pkg/a.go", "none/n.go", "other/e.go")
	l.edit("none/n.go", "true") // nothing in it to mutate
	l.attached()
	first, _ := carryRecord(t, l.dir, l.id)
	l.answer("pkg/a.go")
	l.answer("none/n.go")
	l.dispatched("--full")
	l.edit("pkg/a.go", "true")
	l.edit("none/n.go", "2 > 1")
	collectCapturing(t, l.id)

	tests, leg := recordedLeg(t, l.dir, l.id)
	if _, ok := leg.FileResults["pkg/a.go"]; ok || !slices.Contains(leg.Files, "pkg/a.go") {
		t.Errorf("a.go: rows %+v over %v, want it in the leg with no row", leg.FileResults, leg.Files)
	}
	if len(tests.LastMeasured) != 1 || rowOf(tests, "pkg/a.go").Tree != first.MeasuredTree {
		t.Errorf("last_measured = %+v, want a.go's earlier result there", tests.LastMeasured)
	}
	if row, ok := leg.FileResults["none/n.go"]; !ok || row.Killed != 0 {
		t.Errorf("n.go: rows %+v, want one of zeros", leg.FileResults)
	}
	var named bool
	for _, f := range loadVerifyToml(t, l.dir, l.id).Findings {
		named = named || strings.Contains(f.Text, "pkg/a.go")
	}
	if !named {
		t.Error("no finding says that a.go was not measured")
	}
}

// TestPartialDetachedRunHasNoRate: what one file of a package took is no measure
// of the package. Over all of them it is one.
func TestPartialDetachedRunHasNoRate(t *testing.T) {
	l := twoLegsRepo(t, "detachrate", nil, "pkg/a.go", "pkg/b.go")
	l.attached()
	samples := func() int { return len(timingLoad(t, l.dir)["helicon"].Packages["./pkg"]) }
	l.edit("pkg/a.go", "2 > 1")
	l.dispatched()
	collectCapturing(t, l.id)
	if n := samples(); n != 0 {
		t.Errorf("one file of two left %d samples, want none", n)
	}
	l.dispatched("--full")
	collectCapturing(t, l.id)
	if n := samples(); n != 1 {
		t.Errorf("both files left %d samples, want 1", n)
	}
}

// TestDetachRefusesSkipMutation: the pair used to fail as a missing host.
func TestDetachRefusesSkipMutation(t *testing.T) {
	l := twoLegsRepo(t, "detachskip", nil, "pkg/a.go")
	_, err := l.dispatch("--skip-mutation")
	if err == nil || !strings.Contains(err.Error(), "--skip-mutation with --detach") {
		t.Errorf("err = %v, want the pair refused", err)
	}
	if len(l.rec.order) != 0 || l.asked != 0 {
		t.Errorf("the host saw %v, and was asked for %d times", l.rec.order, l.asked)
	}
}
