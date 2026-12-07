package cmd

import (
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/verify"
)

// TestVerifySummaryPrintsPackagesAndSurvivors: the summary finishVerify prints
// — the one attached and collected runs share — carries each package's counts
// beneath the leg line and every in-scope survivor's file:line.
func TestVerifySummaryPrintsPackagesAndSurvivors(t *testing.T) {
	const id = "leg-summary"
	root := finishFixture(t, id)
	// The NOT COVERED survivor would otherwise send finishVerify off to build a
	// real coverage profile.
	stubNotCoveredProfile(t, notCoveredFixtureProfile(t))
	ts := finishTests(id)
	m := ts.Languages[0].Mutation
	m.Killed, m.Survived, m.NotCovered = 9, 3, 1
	m.Files = map[string]mutation.FileStat{
		"internal/cmd/verify.go":   {Killed: 6, Survived: 2, NotCovered: 1},
		"internal/verify/score.go": {Killed: 3, Survived: 1},
	}
	m.Surviving = []mutation.Mutant{
		{File: "internal/cmd/verify.go", Line: 42, Op: "CONDITIONALS_NEGATION"},
		{File: "internal/cmd/verify.go", Line: 77, Op: "ARITHMETIC_BASE", NotCovered: true},
		{File: "internal/verify/score.go", Line: 9, Op: "INCREMENT_DECREMENT"},
	}
	ts.Languages[0].Files = []string{"internal/cmd/verify.go", "internal/verify/score.go"}

	out := captureStdout(t, func() {
		if err := finishVerify(root, id, finishSpec(id, "c-5"), ts, "local", nil); err != nil {
			t.Fatalf("finishVerify: %v", err)
		}
	})
	for _, want := range []string{
		"    internal/cmd: killed=6 survived=2 (not_covered=1) timeout=0",
		"    internal/verify: killed=3 survived=1 (not_covered=0) timeout=0",
		"      internal/cmd/verify.go:42",
		"      internal/cmd/verify.go:77 NOT COVERED",
		"      internal/verify/score.go:9",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("summary is missing %q:\n%s", want, out)
		}
	}
	leg := strings.Index(out, "go (gremlins):")
	row := strings.Index(out, "    internal/cmd: killed=")
	if leg < 0 || row < leg {
		t.Errorf("the package rows do not follow the leg's counts line:\n%s", out)
	}
}

// TestVerifySummaryAllExcludedSaysNothingMeasured is c-5's report: a run whose
// every changed file a leg excluded records no leg, and the summary says so in
// its own words — each file named with its reason, then "nothing measured" —
// never "no adapter ran" (an adapter was there) and never a clean score.
func TestVerifySummaryAllExcludedSaysNothingMeasured(t *testing.T) {
	ts := &verify.Tests{
		Phase: "all-excluded",
		Skipped: []verify.SkippedFile{
			{File: "src/routes/+page.svelte.test.ts", Reason: string(mutation.ExcludedTestFile)},
			{File: "src/lib/generated/schema.ts", Reason: string(mutation.ExcludedByStrykerConfig)},
			{File: "scripts/x.ts", Reason: string(mutation.ExcludedOutsideStrykerDefaults)},
			{File: "src/routes/a,b/+page.ts", Reason: string(mutation.ExcludedCommaPath)},
		},
	}
	v := verify.Skeleton(ts, []string{"c-5"})
	if v.Summary.MutationStatus != verify.MutationSkipped {
		t.Fatalf("Skeleton status = %q, want %q for a run with no leg", v.Summary.MutationStatus, verify.MutationSkipped)
	}
	out := captureStdout(t, func() { printVerifySummary(ts, v) })

	for _, s := range ts.Skipped {
		if want := "  skipped " + s.File + " — " + s.Reason + "\n"; !strings.Contains(out, want) {
			t.Errorf("summary does not name %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "nothing measured: every changed file was skipped") {
		t.Errorf("summary has no \"nothing measured\" line:\n%s", out)
	}
	for _, never := range []string{"1.00", "score=1", "no adapter ran"} {
		if strings.Contains(out, never) {
			t.Errorf("summary of an all-excluded run contains %q:\n%s", never, out)
		}
	}
}

// TestVerifySummaryNoAdapterWordingKeptForUnsupportedFiles: a docs-only run,
// whose skipped files never had an adapter, still says "no adapter ran" — the
// nothing-measured wording is for files a leg chose to leave alone. A run that
// recorded a leg (here a failed one) is not an all-excluded run either, even
// with an excluded file beside it.
func TestVerifySummaryNoAdapterWordingKeptForUnsupportedFiles(t *testing.T) {
	for _, tc := range []struct {
		name string
		ts   *verify.Tests
	}{
		{"docs only", &verify.Tests{
			Phase:   "docs-only",
			Skipped: []verify.SkippedFile{{File: "README.md", Reason: "no mutation adapter for .md"}},
		}},
		{"a leg was recorded", &verify.Tests{
			Phase:     "failed-leg",
			Languages: []verify.LanguageRun{{Name: "ts", Tool: "stryker", Files: []string{"src/a.ts"}, Error: "stryker exited 1"}},
			Skipped:   []verify.SkippedFile{{File: "src/a.test.ts", Reason: string(mutation.ExcludedTestFile)}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := verify.Skeleton(tc.ts, nil)
			v.Summary.MutationStatus = verify.MutationSkipped
			out := captureStdout(t, func() { printVerifySummary(tc.ts, v) })
			if !strings.Contains(out, "mutation status: skipped — no adapter ran.") {
				t.Errorf("summary lost the \"no adapter ran\" wording:\n%s", out)
			}
			if strings.Contains(out, "nothing measured") {
				t.Errorf("summary says \"nothing measured\" for a run that is not all-excluded:\n%s", out)
			}
			for _, s := range tc.ts.Skipped {
				if want := "  skipped " + s.File + " — " + s.Reason + "\n"; !strings.Contains(out, want) {
					t.Errorf("summary does not name %q:\n%s", want, out)
				}
			}
		})
	}
}
