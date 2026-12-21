package verify

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
)

// partialRun measured a.go and web/d.ts in run 3, and carried b.go from run 1 and
// c.go from run 2. Each Go file has one survivor. docs/a.md and z.go changed
// beside them.
func partialRun(t *testing.T) *Tests {
	t.Helper()
	scope := scopeOf("a.go", "b.go", "c.go", "web/d.ts")
	stat := mutation.FileStat{Killed: 1, Survived: 1}
	only := func(n int, f string) *Tests {
		return goRun(t, n, scope, map[string]mutation.FileStat{f: stat}, mutation.Mutant{File: f, Line: 1, Op: "OP"})
	}
	second := MergeCarried(only(2, "c.go"), only(1, "b.go"), []string{"b.go"}, scope)
	fresh := only(3, "a.go")
	fresh.Languages = append(fresh.Languages, measureAt(t, 3, scope, []string{"web/d.ts"}, &fakeAdapter{
		name: "stryker", supportsExt: []string{".ts"},
		report: reportOf("stryker", map[string]mutation.FileStat{"web/d.ts": {Killed: 1}}),
	}).Languages...)
	got := MergeCarried(fresh, second, []string{"b.go", "c.go"}, scope)
	got.NotRemeasured = []string{"docs/a.md", "z.go"}
	return got
}

// TestSummaryNamesMeasuredAndCarried: each file is under the right heading with
// the tree it was itself measured at, in verify.toml and in the printed leg.
func TestSummaryNamesMeasuredAndCarried(t *testing.T) {
	run := partialRun(t)
	measured := []string{"a.go — " + originAt(3).Tree}
	carried := []string{"b.go — " + originAt(1).Tree, "c.go — " + originAt(2).Tree}

	_, v := skeletonBytes(t, run)
	if leg := v.Summary.Legs[0]; !slices.Equal(leg.Measured, measured) || !slices.Equal(leg.Carried, carried) {
		t.Errorf("verify.toml: measured %q, carried %q\nwant %q and %q", leg.Measured, leg.Carried, measured, carried)
	}
	// The other leg carried nothing, and the file still says what it measured.
	if leg := v.Summary.Legs[1]; !slices.Equal(leg.Measured, []string{"web/d.ts — " + originAt(3).Tree}) || leg.Carried != nil {
		t.Errorf("verify.toml's stryker leg: measured %q, carried %q", leg.Measured, leg.Carried)
	}

	want := []string{
		"    .: killed=3 survived=3 (not_covered=0) timeout=0",
		"    re-measured (1):", "      " + measured[0],
		"    carried (2):", "      " + carried[0], "      " + carried[1],
		"    survivors (3):", "      a.go:1 (OP)", "      b.go:1 (OP)", "      c.go:1 (OP)",
	}
	if got := LegLines(run.Languages[0]); !slices.Equal(got, want) {
		t.Errorf("printed:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Nothing re-measured has no heading of its own, and a row with no tree
	// says that rather than ending in a dash.
	whole := LanguageRun{Mutation: &mutation.Report{}, FileResults: map[string]FileResult{"b.go": {Carried: true}}}
	if got, want := LegLines(whole), []string{"    carried (1):", "      b.go — tree not recorded"}; !slices.Equal(got, want) {
		t.Errorf("printed %q, want %q", got, want)
	}
}

// TestRunThatCarriedNothingWritesTheSameFile: its verify.toml and printed lines
// are the ones it had before there were rows to list.
func TestRunThatCarriedNothingWritesTheSameFile(t *testing.T) {
	run := goRun(t, 1, scopeOf("a.go", "b.go"), map[string]mutation.FileStat{"a.go": {Killed: 1}, "b.go": {Killed: 2}})
	body, _ := skeletonBytes(t, run)
	if lines := LegLines(run.Languages[0]); len(lines) != 1 {
		t.Errorf("printed %q, want the package row alone", lines)
	}
	run.Languages[0].FileResults = nil
	if before, _ := skeletonBytes(t, run); body != before {
		t.Errorf("verify.toml:\n%s\nwant:\n%s", body, before)
	}
}

// TestNotRemeasuredIsOneNote: every path is named in one NOTE, and nothing else
// in the verdict moves.
func TestNotRemeasuredIsOneNote(t *testing.T) {
	run := partialRun(t)
	with := Skeleton(run, nil)
	run.NotRemeasured = nil
	without := Skeleton(run, nil)

	if len(with.Findings) != len(without.Findings)+1 {
		t.Fatalf("findings = %+v, want one more than %+v", with.Findings, without.Findings)
	}
	last := len(with.Findings) - 1
	note := with.Findings[last]
	if note.Severity != "NOTE" || !strings.Contains(note.Text, "not re-measured") || !strings.Contains(note.Text, "docs/a.md, z.go") {
		t.Errorf("finding = %+v, want a NOTE naming both files", note)
	}
	with.Findings = with.Findings[:last]
	if !reflect.DeepEqual(with, without) {
		t.Errorf("the list changed more than the NOTE:\n%+v\n%+v", with, without)
	}
}

// TestLastMeasuredAddsNothingToTheVerdict: results kept for the next run are not
// this one's, whether it was skipped or measured something else.
func TestLastMeasuredAddsNothingToTheVerdict(t *testing.T) {
	scope := scopeOf("a.go", "p/b.go")
	prior := goRun(t, 1, scope, map[string]mutation.FileStat{"p/b.go": {Killed: 5, Survived: 2, NotCovered: 1}},
		mutation.Mutant{File: "p/b.go", Line: 1, Op: "OP"}, mutation.Mutant{File: "p/b.go", Line: 2, Op: "OP", NotCovered: true})
	for name, run := range map[string]*Tests{
		"skipped":  {Phase: "p", Scope: scope},
		"measured": goRun(t, 2, scope, map[string]mutation.FileStat{"a.go": {Killed: 1}}),
	} {
		verdict := func() *Verify {
			v := Skeleton(run, []string{"c-1"})
			SplitNotCovered(v, run, fakeCoverage{at: map[[2]int]mutation.Placement{{2, 0}: mutation.PlacementTestGap}})
			return v
		}
		want := verdict()
		KeepLastMeasured(run, prior, scope)
		if len(run.LastMeasured) != 1 {
			t.Fatalf("%s: premise broken: nothing was kept", name)
		}
		if got := verdict(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: verdict = %+v\nwant %+v", name, got, want)
		}
		if pkgs := NotCoveredPackages(run); len(pkgs) != 0 {
			t.Errorf("%s: a coverage run was asked for %v", name, pkgs)
		}
	}
}

// TestCarriedSurvivorsKeepTheirPlacement: a package is profiled for the NOT
// COVERED survivors this run measured, and the carried ones keep, and are
// counted by, the place they came with.
func TestCarriedSurvivorsKeepTheirPlacement(t *testing.T) {
	scope := scopeOf("only/b.go", "both/b.go", "both/a.go")
	nc := func(file string, p mutation.Placement) mutation.Mutant {
		return mutation.Mutant{File: file, Line: 1, Op: "OP", NotCovered: true, Placement: p}
	}
	stat := mutation.FileStat{Survived: 1, NotCovered: 1}
	prior := goRun(t, 1, scope, map[string]mutation.FileStat{"only/b.go": stat, "both/b.go": stat},
		nc("only/b.go", mutation.PlacementNoBlock), nc("both/b.go", mutation.PlacementNoBlock))
	carry := []string{"only/b.go", "both/b.go"}

	all := MergeCarried(&Tests{Scope: scope}, prior, carry, scope)
	if pkgs := NotCoveredPackages(all); len(pkgs) != 0 {
		t.Errorf("packages = %v with everything carried, want none", pkgs)
	}

	fresh := goRun(t, 2, scope, map[string]mutation.FileStat{"both/a.go": stat}, nc("both/a.go", mutation.Unplaced))
	run := MergeCarried(fresh, prior, carry, scope)
	if pkgs := NotCoveredPackages(run); !slices.Equal(pkgs, []string{"./both"}) {
		t.Errorf("packages = %v, want ./both alone", pkgs)
	}
	v := Skeleton(run, nil)
	SplitNotCovered(v, run, fakeCoverage{at: map[[2]int]mutation.Placement{{1, 0}: mutation.PlacementTestGap}})
	got := map[string]mutation.Placement{}
	for _, m := range run.Languages[0].Mutation.Surviving {
		got[m.File] = m.Placement
	}
	want := map[string]mutation.Placement{
		"only/b.go": mutation.PlacementNoBlock,
		"both/b.go": mutation.PlacementNoBlock,
		"both/a.go": mutation.PlacementTestGap,
	}
	if !maps.Equal(got, want) {
		t.Errorf("placements = %v, want %v", got, want)
	}
	if v.Summary.MutantsNoBlock != 2 || v.Summary.MutantsTestGap != 1 {
		t.Errorf("no-block=%d test-gap=%d, want 2 and 1", v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap)
	}
}

// TestCarriedSurvivorNeverPlacedIsPlaced: the run that measured b.go ended
// before its profile was built. Its NOT COVERED survivors are placed and counted
// now, next to one that came with a place and one the tests ran.
func TestCarriedSurvivorNeverPlacedIsPlaced(t *testing.T) {
	scope := scopeOf("pkg/b.go")
	survivors := []mutation.Mutant{
		{File: "pkg/b.go", Line: 1, Op: "OP", NotCovered: true},
		{File: "pkg/b.go", Line: 2, Op: "OP", NotCovered: true},
		{File: "pkg/b.go", Line: 3, Op: "OP", NotCovered: true, Placement: mutation.PlacementNoBlock},
		{File: "pkg/b.go", Line: 4, Op: "OP"},
	}
	prior := goRun(t, 1, scope, map[string]mutation.FileStat{"pkg/b.go": {Survived: 4, NotCovered: 3}}, survivors...)
	run := MergeCarried(&Tests{Scope: scope}, prior, []string{"pkg/b.go"}, scope)
	if !run.Languages[0].FileResults["pkg/b.go"].Carried {
		t.Fatal("premise broken: pkg/b.go was not carried")
	}
	// Placing the last survivor of a package does not take the package out of
	// the profile it was placed against.
	run.OutOfScope = []OutOfScopeMutant{{File: "pkg/other.go", Line: 2, NotCovered: true}}

	v := Skeleton(run, nil)
	SplitNotCovered(v, run, fakeCoverage{at: map[[2]int]mutation.Placement{
		{1, 0}: mutation.PlacementNoBlock, {2, 0}: mutation.PlacementTestGap,
		{3, 0}: mutation.PlacementTestGap, {4, 0}: mutation.PlacementTestGap,
	}})

	got := map[int]mutation.Placement{}
	for _, m := range run.Languages[0].Mutation.Surviving {
		got[m.Line] = m.Placement
	}
	want := map[int]mutation.Placement{
		1: mutation.PlacementNoBlock, 2: mutation.PlacementTestGap, 3: mutation.PlacementNoBlock, 4: mutation.Unplaced,
	}
	if !maps.Equal(got, want) {
		t.Errorf("placements by line = %v, want %v", got, want)
	}
	if v.Summary.MutantsNoBlock != 2 || v.Summary.MutantsTestGap != 1 {
		t.Errorf("no-block=%d test-gap=%d, want 2 and 1", v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap)
	}
	if got := run.OutOfScope[0].Placement; got != mutation.PlacementTestGap {
		t.Errorf("the out-of-scope survivor of the profiled package = %q, want %q", got, mutation.PlacementTestGap)
	}
}

// TestRescoreLeavesTheCarriedRecordAlone: a disposition moves the survivor
// counts of a partial run and not what it says about where its results are from.
func TestRescoreLeavesTheCarriedRecordAlone(t *testing.T) {
	run := partialRun(t)
	ApplyLifecycle(run, nil, nil, posIdentifier{})
	v := Skeleton(run, nil)
	legs := slices.Clone(v.Summary.Legs)
	rows := maps.Clone(run.Languages[0].FileResults)

	res := Rescore(run, v, onlyKeys("equivalent", rescoreKey("b.go", 1)), nil, posIdentifier{})
	if !res.Moved || v.Summary.UnclassifiedInScope != 2 {
		t.Fatalf("premise broken: result %+v, %d unclassified", res, v.Summary.UnclassifiedInScope)
	}
	if !reflect.DeepEqual(v.Summary.Legs, legs) || len(legs[0].Measured) != 1 || len(legs[0].Carried) != 2 {
		t.Errorf("legs = %+v\nwant %+v", v.Summary.Legs, legs)
	}
	notes := 0
	for _, f := range findingsBySeverity(v, "NOTE") {
		if strings.Contains(f.Text, "not re-measured") {
			notes++
		}
	}
	if notes != 1 {
		t.Errorf("%d NOTEs about files not re-measured, want 1", notes)
	}
	if !maps.Equal(run.Languages[0].FileResults, rows) || len(run.NotRemeasured) != 2 {
		t.Errorf("tests.json changed: rows %+v, not re-measured %v", run.Languages[0].FileResults, run.NotRemeasured)
	}
}
