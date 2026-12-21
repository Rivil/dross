package verify

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
)

// fakeCoverage places a mutant by its line and column alone: whatever the test
// maps them to. It holds every file but the ones named absent.
type fakeCoverage struct {
	at     map[[2]int]mutation.Placement
	absent []string
}

func (f fakeCoverage) ClassifyNotCovered(_ string, line, column int, _ string) mutation.Placement {
	return f.at[[2]int{line, column}]
}

func (f fakeCoverage) Holds(file string) bool { return !slices.Contains(f.absent, file) }

func notCoveredRun(survivors ...mutation.Mutant) *Tests {
	return &Tests{Languages: []LanguageRun{
		{Name: "go", Tool: "gremlins"}, // a leg that produced no report is skipped, not dereferenced
		{Name: "go", Tool: "gremlins", Mutation: &mutation.Report{Surviving: survivors}},
	}}
}

// TestSplitNotCoveredCountsOnlyNotCoveredSurvivors is c-5's split: a no-block
// line is uncoverable, a line in a block is a test gap, and a line no profile
// placed is neither — it stays reachable without being called either.
// A survivor the tests ran and missed is not NOT COVERED at all, so even a
// line the profile would call no-block must not count.
func TestSplitNotCoveredCountsOnlyNotCoveredSurvivors(t *testing.T) {
	run := notCoveredRun(
		mutation.Mutant{File: "a.go", Line: 1, NotCovered: true},
		mutation.Mutant{File: "a.go", Line: 2, NotCovered: true},
		mutation.Mutant{File: "a.go", Line: 2, NotCovered: true},
		mutation.Mutant{File: "a.go", Line: 3, NotCovered: true},
		mutation.Mutant{File: "a.go", Line: 1}, // LIVED on a no-block line
	)
	v := &Verify{}
	// Stale counts from an earlier split must not survive into this one.
	v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap = 9, 9

	SplitNotCovered(v, run, fakeCoverage{at: map[[2]int]mutation.Placement{
		{1, 0}: mutation.PlacementNoBlock, {2, 0}: mutation.PlacementTestGap, {3, 0}: mutation.Unplaced,
	}})

	if v.Summary.MutantsNoBlock != 1 || v.Summary.MutantsTestGap != 2 {
		t.Errorf("no-block=%d test-gap=%d, want 1 and 2", v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap)
	}
}

// TestSplitNotCoveredStampsEachMutantByColumn: two mutants on one line keep
// their own placement, and one the tests ran carries none, a stale one from an
// earlier split included.
func TestSplitNotCoveredStampsEachMutantByColumn(t *testing.T) {
	run := notCoveredRun(
		mutation.Mutant{File: "a.go", Line: 1, Column: 9, NotCovered: true},
		mutation.Mutant{File: "a.go", Line: 1, Column: 21, NotCovered: true},
		mutation.Mutant{File: "a.go", Line: 1, Column: 9, Placement: mutation.PlacementNoBlock},
	)
	v := &Verify{}

	SplitNotCovered(v, run, fakeCoverage{at: map[[2]int]mutation.Placement{
		{1, 9}: mutation.PlacementNoBlock, {1, 21}: mutation.PlacementTestGap,
	}})

	var got []mutation.Placement
	for _, m := range run.Languages[1].Mutation.Surviving {
		got = append(got, m.Placement)
	}
	want := []mutation.Placement{mutation.PlacementNoBlock, mutation.PlacementTestGap, mutation.Unplaced}
	if !slices.Equal(got, want) {
		t.Errorf("placements = %q, want %q", got, want)
	}
	if v.Summary.MutantsNoBlock != 1 || v.Summary.MutantsTestGap != 1 {
		t.Errorf("no-block=%d test-gap=%d, want 1 and 1", v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap)
	}
}

// TestSplitNotCoveredStampsOutOfScopeWithoutCounting: an out-of-scope survivor
// gets its placement and moves no count, and one the profile cannot speak for
// is left unplaced, because the classifier would call its absence a test gap.
func TestSplitNotCoveredStampsOutOfScopeWithoutCounting(t *testing.T) {
	run := notCoveredRun(mutation.Mutant{File: "internal/a/in.go", Line: 2, NotCovered: true})
	rows := []struct {
		name string
		m    OutOfScopeMutant
		want mutation.Placement
	}{
		{"no block", OutOfScopeMutant{File: "internal/a/out.go", Line: 1, NotCovered: true}, mutation.PlacementNoBlock},
		{"test gap", OutOfScopeMutant{File: "internal/a/out.go", Line: 2, NotCovered: true}, mutation.PlacementTestGap},
		{"a test ran it", OutOfScopeMutant{File: "internal/a/out.go", Line: 1, Placement: mutation.PlacementNoBlock}, mutation.Unplaced},
		{"package not profiled", OutOfScopeMutant{File: "internal/b/out.go", Line: 2, NotCovered: true}, mutation.Unplaced},
		{"package only sharing a path suffix", OutOfScopeMutant{File: "a/in.go", Line: 2, NotCovered: true}, mutation.Unplaced},
		{"profiled package that did not build", OutOfScopeMutant{File: "internal/a/gone.go", Line: 2, NotCovered: true}, mutation.Unplaced},
		{"not Go", OutOfScopeMutant{File: "internal/a/app.ts", Line: 2, NotCovered: true}, mutation.Unplaced},
	}
	for _, r := range rows {
		run.OutOfScope = append(run.OutOfScope, r.m)
	}
	v := &Verify{}

	SplitNotCovered(v, run, fakeCoverage{
		at:     map[[2]int]mutation.Placement{{1, 0}: mutation.PlacementNoBlock, {2, 0}: mutation.PlacementTestGap},
		absent: []string{"internal/a/gone.go"},
	})

	for i, r := range rows {
		if got := run.OutOfScope[i].Placement; got != r.want {
			t.Errorf("%s: placed %q, want %q", r.name, got, r.want)
		}
	}
	if v.Summary.MutantsNoBlock != 0 || v.Summary.MutantsTestGap != 1 {
		t.Errorf("no-block=%d test-gap=%d, want 0 and 1 — only the in-scope survivor counts",
			v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap)
	}
}

// TestSurvivorEntrySaysWhyItIsUncoverable: only an entry whose every mutant is
// in no block says so. One reachable mutant folded into it and the claim is
// false.
func TestSurvivorEntrySaysWhyItIsUncoverable(t *testing.T) {
	const why = " — no coverage block, so no test can kill it"
	noBlock := mutation.Mutant{File: "a.go", Line: 1, Column: 9, Op: "OP", NotCovered: true, Placement: mutation.PlacementNoBlock}
	testGap := noBlock
	testGap.Placement = mutation.PlacementTestGap
	unplaced := noBlock
	unplaced.Placement = mutation.Unplaced

	for _, tc := range []struct {
		name string
		ms   []mutation.Mutant
		want string
	}{
		{"no block", []mutation.Mutant{noBlock}, "      a.go:1:9 (OP) NOT COVERED" + why},
		{"two in no block", []mutation.Mutant{noBlock, noBlock}, "      a.go:1:9 (OP) ×2 NOT COVERED" + why},
		{"test gap", []mutation.Mutant{testGap}, "      a.go:1:9 (OP) NOT COVERED"},
		{"unplaced", []mutation.Mutant{unplaced}, "      a.go:1:9 (OP) NOT COVERED"},
		{"reachable one first", []mutation.Mutant{testGap, noBlock}, "      a.go:1:9 (OP) ×2 NOT COVERED"},
		{"reachable one last", []mutation.Mutant{noBlock, testGap}, "      a.go:1:9 (OP) ×2 NOT COVERED"},
	} {
		lines := LegLines(LanguageRun{Mutation: &mutation.Report{Surviving: tc.ms}})
		if got := lines[len(lines)-1]; got != tc.want {
			t.Errorf("%s: entry = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestSaveReplacesTheRecordInsteadOfRewritingIt: verify saves a run twice, so
// the second save must never truncate the first. A hard link sees the
// difference: it still reads the old record after a rename, and not after a
// rewrite in place.
func TestSaveReplacesTheRecordInsteadOfRewritingIt(t *testing.T) {
	dir := t.TempDir()
	path, first := filepath.Join(dir, TestsFile), filepath.Join(dir, "first.json")
	if err := (&Tests{Phase: "first"}).Save(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, first); err != nil {
		t.Fatal(err)
	}
	if err := (&Tests{Phase: "second"}).Save(path); err != nil {
		t.Fatal(err)
	}

	for p, want := range map[string]string{first: "first", path: "second"} {
		got, err := LoadTests(p)
		if err != nil || got == nil {
			t.Fatalf("load %s: %v, %v", filepath.Base(p), got, err)
		}
		if got.Phase != want {
			t.Errorf("%s holds phase %q, want %q", filepath.Base(p), got.Phase, want)
		}
	}
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 2 {
		t.Errorf("a temp file was left behind: %v", left)
	}
}

// TestNotCoveredPackagesAreLocalRootedAndDeduped pins what reaches `go test`'s
// argv: only Go files, only repo-local paths, each package once, every one
// "./"-rooted so none can read as a flag.
func TestNotCoveredPackagesAreLocalRootedAndDeduped(t *testing.T) {
	run := notCoveredRun(
		mutation.Mutant{File: "internal/b/x.go", NotCovered: true},
		mutation.Mutant{File: "internal/b/y.go", NotCovered: true},
		mutation.Mutant{File: "internal/a/z.go", NotCovered: true},
		mutation.Mutant{File: "root.go", NotCovered: true},
		mutation.Mutant{File: "internal/c/lived.go"},              // ran and missed: not NOT COVERED
		mutation.Mutant{File: "web/app.ts", NotCovered: true},     // not Go
		mutation.Mutant{File: "/etc/abs.go", NotCovered: true},    // absolute
		mutation.Mutant{File: "../escape/e.go", NotCovered: true}, // climbs out
		mutation.Mutant{File: "-exec=x/f.go", NotCovered: true},   // flag-shaped, rooted below
	)

	got := NotCoveredPackages(run)

	want := []string{"./-exec=x", "./.", "./internal/a", "./internal/b"}
	if !slices.Equal(got, want) {
		t.Errorf("packages = %q, want %q", got, want)
	}
	for _, p := range got {
		if p[0] == '-' {
			t.Errorf("package %q would be read as a flag", p)
		}
	}
}

// TestNotCoveredPackagesEmptyWithoutNotCovered: no NOT COVERED survivor means
// no package, so the caller builds no profile at all.
func TestNotCoveredPackagesEmptyWithoutNotCovered(t *testing.T) {
	if got := NotCoveredPackages(notCoveredRun(mutation.Mutant{File: "a/b.go"})); len(got) != 0 {
		t.Errorf("packages = %q, want none", got)
	}
}

// TestNotCoveredPackagesAsksForCarriedSurvivorsWithNoPlacement: a carried
// survivor asks for its package only while it is NOT COVERED and unplaced.
func TestNotCoveredPackagesAsksForCarriedSurvivorsWithNoPlacement(t *testing.T) {
	run := notCoveredRun(
		mutation.Mutant{File: "unplaced/a.go", NotCovered: true},
		mutation.Mutant{File: "mixed/a.go", Line: 1, NotCovered: true, Placement: mutation.PlacementTestGap},
		mutation.Mutant{File: "mixed/a.go", Line: 2, NotCovered: true},
		mutation.Mutant{File: "placed/a.go", Line: 1, NotCovered: true, Placement: mutation.PlacementNoBlock},
		mutation.Mutant{File: "placed/a.go", Line: 2, NotCovered: true, Placement: mutation.PlacementTestGap},
		mutation.Mutant{File: "lived/a.go"},
	)
	leg := &run.Languages[1]
	leg.FileResults = map[string]FileResult{}
	for _, m := range leg.Mutation.Surviving {
		leg.FileResults[m.File] = FileResult{Carried: true}
	}

	if got, want := NotCoveredPackages(run), []string{"./mixed", "./unplaced"}; !slices.Equal(got, want) {
		t.Errorf("packages = %q, want %q", got, want)
	}
}
