package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/state"
	"github.com/Rivil/dross/internal/verify"
)

// TestVerifySummaryPrintsPackagesAndSurvivors: the summary finishVerify prints
// — the one attached and collected runs share — carries each package's counts
// beneath the leg line and every in-scope survivor by position and operator, two
// on one line included.
func TestVerifySummaryPrintsPackagesAndSurvivors(t *testing.T) {
	const id = "leg-summary"
	root := finishFixture(t, id)
	// The NOT COVERED survivor would otherwise send finishVerify off to build a
	// real coverage profile.
	stubNotCoveredProfile(t, notCoveredFixtureProfile(t))
	ts := finishTests(id)
	m := ts.Languages[0].Mutation
	m.Killed, m.Survived, m.NotCovered = 9, 4, 1
	m.Files = map[string]mutation.FileStat{
		"internal/cmd/verify.go":   {Killed: 6, Survived: 3, NotCovered: 1},
		"internal/verify/score.go": {Killed: 3, Survived: 1},
	}
	m.Surviving = []mutation.Mutant{
		{File: "internal/cmd/verify.go", Line: 42, Column: 9, Op: "CONDITIONALS_NEGATION"},
		{File: "internal/cmd/verify.go", Line: 42, Column: 21, Op: "CONDITIONALS_NEGATION"},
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
		"    internal/cmd: killed=6 survived=3 (not_covered=1) timeout=0",
		"    internal/verify: killed=3 survived=1 (not_covered=0) timeout=0",
		"    survivors (4):",
		"      internal/cmd/verify.go:42:9 (CONDITIONALS_NEGATION)",
		"      internal/cmd/verify.go:42:21 (CONDITIONALS_NEGATION)",
		"      internal/cmd/verify.go:77 (ARITHMETIC_BASE) NOT COVERED",
		"      internal/verify/score.go:9 (INCREMENT_DECREMENT)",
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

// TestKeylessAckClearsEveryColumn (c-8): a keyless survivor is acked by its
// file:line:op, so an ack recorded before columns existed must still clear the
// record a run with two columns on that line leaves behind.
func TestKeylessAckClearsEveryColumn(t *testing.T) {
	v := verify.Skeleton(&verify.Tests{
		Phase: "p1",
		OutOfScope: []verify.OutOfScopeMutant{
			{File: "f.go", Line: 12, Column: 9, Op: "op", Lifecycle: verify.LifecycleUnclassified},
			{File: "f.go", Line: 12, Column: 21, Op: "op", Lifecycle: verify.LifecycleUnclassified},
		},
	}, nil)
	if len(v.Survivors) != 1 {
		t.Fatalf("recorded %+v, want one record for the line and operator", v.Survivors)
	}
	root := ackRepo(t, v.Survivors...)
	if err := runCmd(t, Milestone(), "ack", "survivor:f.go:12:op", "v9.9", "--reason", "r"); err != nil {
		t.Fatalf("ack: %v", err)
	}
	j, err := loadCloseout(root, "v9.9")
	if err != nil {
		t.Fatal(err)
	}
	if open := ckKind(j.Open, closeoutSurvivor); len(open) != 0 {
		t.Errorf("the ack left a survivor open: %+v", open)
	}
	if len(j.Applied) != 1 || j.Applied[0].Item.ID != "survivor:f.go:12:op" {
		t.Errorf("applied acks = %+v, want survivor:f.go:12:op alone", j.Applied)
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
// recorded a leg (here one with neither a report nor an error) is not an
// all-excluded run either, even with an excluded file beside it.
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
			Phase:     "reportless-leg",
			Languages: []verify.LanguageRun{{Name: "ts", Tool: "stryker", Files: []string{"src/a.ts"}}},
			Skipped:   []verify.SkippedFile{{File: "src/a.test.ts", Reason: string(mutation.ExcludedTestFile)}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := verify.Skeleton(tc.ts, nil)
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

// mutationStatusLine returns the summary's one mutation status line.
func mutationStatusLine(t *testing.T, out string) string {
	t.Helper()
	var found []string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "mutation status:") {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one mutation status line, got %q:\n%s", found, out)
	}
	return found[0]
}

// crashedTests is a run whose only leg, stryker's, errored. It carries a scope,
// as every real run does, so the scope block prints too.
func crashedTests(phaseID string) *verify.Tests {
	return &verify.Tests{
		Phase: phaseID,
		Scope: &verify.Scope{Files: []string{"src/a.ts"}, Source: verify.SourceUnion},
		Languages: []verify.LanguageRun{{
			Name: "ts", Tool: "stryker", Files: []string{"src/a.ts"}, Error: "the tool exited 1",
		}},
	}
}

// TestVerifySummaryCrashedOnlyRunNamesTheTool is c-5's report: a run whose only
// leg crashed says which tool failed, and reads neither as a run nobody
// attempted nor as a score of zero. The "criterion coverage alone" advice is
// for a run with nothing to measure, so it must not appear either.
func TestVerifySummaryCrashedOnlyRunNamesTheTool(t *testing.T) {
	const id = "crashed-only"
	root := finishFixture(t, id)
	out := captureStdout(t, func() {
		if err := finishVerify(root, id, finishSpec(id, "c-5"), crashedTests(id), "local", nil); err != nil {
			t.Fatalf("finishVerify: %v", err)
		}
	})

	line := mutationStatusLine(t, out)
	if !strings.Contains(line, "mutation status: failed") || !strings.Contains(line, "stryker") {
		t.Errorf("the status line does not say stryker failed: %q", line)
	}
	for _, never := range []string{"skipped", "no adapter ran", "score", "criterion coverage alone"} {
		if strings.Contains(out, never) {
			t.Errorf("summary of a crashed-only run contains %q:\n%s", never, out)
		}
	}
	if !strings.Contains(out, "in-scope mutants: none measured") {
		t.Errorf("the scope block does not say nothing was measured:\n%s", out)
	}
}

// TestVerifySummaryFailedLineNamesOnlyFailedTools: every errored leg is named,
// and a leg that ran is not blamed for the one that did not.
func TestVerifySummaryFailedLineNamesOnlyFailedTools(t *testing.T) {
	failed := func(tool string) verify.LanguageRun {
		return verify.LanguageRun{Tool: tool, Files: []string{"f"}, Error: "boom"}
	}
	empty := verify.LanguageRun{Tool: "gremlins", Files: []string{"f"}, Mutation: &mutation.Report{Tool: "gremlins"}}
	for _, tc := range []struct {
		name string
		legs []verify.LanguageRun
		want string
	}{
		{"one of two", []verify.LanguageRun{empty, failed("stryker")}, "failed — stryker failed"},
		{"both", []verify.LanguageRun{failed("gremlins"), failed("stryker")}, "failed — gremlins, stryker failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := &verify.Tests{Phase: "p", Languages: tc.legs}
			out := captureStdout(t, func() { printVerifySummary(ts, verify.Skeleton(ts, nil)) })
			if line := mutationStatusLine(t, out); !strings.Contains(line, tc.want) {
				t.Errorf("status line = %q, want it to contain %q", line, tc.want)
			}
		})
	}
}

// TestVerifyFinalizeRecordsAFailedRunInHistory: the verified history entry
// carries the status where a measured run carries its score, so a crash reads
// as one in `dross state` long after the summary scrolled away.
func TestVerifyFinalizeRecordsAFailedRunInHistory(t *testing.T) {
	const id = "crashed-history"
	root := finishFixture(t, id)
	v := verify.Skeleton(crashedTests(id), []string{"c-5"})
	v.Verify.Verdict = "partial"
	_, verifyPath := verify.FilePaths(root, id)
	if err := v.Save(verifyPath); err != nil {
		t.Fatal(err)
	}
	if err := runCmd(t, Verify(), "finalize", id); err != nil {
		t.Fatal(err)
	}
	s, err := state.Load(filepath.Join(root, state.File))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.History) == 0 {
		t.Fatal("finalize appended no history entry")
	}
	if got, want := s.History[len(s.History)-1].Action, "verified crashed-history: partial (0/1, mutation failed)"; got != want {
		t.Errorf("last history entry = %q, want %q", got, want)
	}
}

// TestCollectOfAFailedRunKeepsTheEarlierVerdict: "failed" is an attached run's
// status. A detached run that measured nothing is still refused at collect with
// its own code, and the artefacts of the run before it are left as they were.
func TestCollectOfAFailedRunKeepsTheEarlierVerdict(t *testing.T) {
	const id = "collect"
	dir := collectRepo(t, id)
	testsPath, verifyPath := verify.FilePaths(filepath.Join(dir, RootDirName), id)
	const earlier = "# an earlier run's verdict, hand-edited\n[verify]\n  phase = \"collect\"\n  verdict = \"partial\"\n"
	if err := os.WriteFile(verifyPath, []byte(earlier), 0o644); err != nil {
		t.Fatal(err)
	}

	stubStatus(t, remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 2}, nil)
	detachFetchReports = func(remote.Target, string, []mutation.PackageStep) error { return nil }

	err := collectDetached(id)
	if got := exitCodeOf(err); got != exitResultsFailed {
		t.Errorf("exit code = %d (%v), want %d (failed)", got, err, exitResultsFailed)
	}
	if got := mustRead(t, verifyPath); got != earlier {
		t.Errorf("the refused collect rewrote verify.toml:\n%s", got)
	}
	if _, err := os.Stat(testsPath); !os.IsNotExist(err) {
		t.Errorf("the refused collect wrote tests.json (stat: %v)", err)
	}
}
