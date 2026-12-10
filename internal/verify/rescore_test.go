package verify

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/mutation"
)

// posIdentifier keys a survivor by its position, which is all these tests need
// to accept, route and retire one by name.
type posIdentifier struct{}

func (posIdentifier) Identify(file string, line int, op string) (string, bool, error) {
	return rescoreKey(file, line), false, nil
}

func rescoreKey(file string, line int) string { return fmt.Sprintf("%s:%d", file, line) }

const (
	rescoreIn  = "internal/a/a.go"
	rescoreOut = "internal/z/z.go"
	handNote   = "two mutants survived in a.go, both worth a closer look"
)

var rescoreFinalizedAt = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// recordedRun is a finished, judged run: two in-scope survivors (lines 10 and
// 20), two out of scope (lines 30 and 40), a leg that failed, a skipped file,
// and a verify.toml the judgement step has filled in and finalized.
func recordedRun(accepted, routed map[string]string) (*Tests, *Verify) {
	t := &Tests{
		Phase: "p",
		Languages: []LanguageRun{
			{Name: "go", Tool: "gremlins", Files: []string{rescoreIn}, Mutation: &mutation.Report{
				Tool: "gremlins", Killed: 6, Survived: 2, NotCovered: 1, Score: 0.75,
				Surviving: []mutation.Mutant{
					{File: rescoreIn, Line: 10, Column: 7, Op: "CONDITIONALS_NEGATION"},
					{File: rescoreIn, Line: 20, Column: 9, Op: "ARITHMETIC_BASE", NotCovered: true, Placement: mutation.PlacementTestGap},
				},
			}},
			{Name: "typescript", Tool: "stryker", Files: []string{"web/a.ts"}, Error: "stryker exited 1"},
		},
		Skipped: []SkippedFile{{File: "README.md", Reason: "no adapter"}},
		OutOfScope: []OutOfScopeMutant{
			{File: rescoreOut, Line: 30, Column: 3, Op: "CONDITIONALS_NEGATION", Language: "go"},
			{File: rescoreOut, Line: 40, Column: 5, Op: "CONDITIONALS_NEGATION", Language: "go"},
		},
	}
	ApplyLifecycle(t, accepted, routed, posIdentifier{})
	v := Skeleton(t, []string{"c-1", "c-2"})
	v.Summary.MutantsTestGap = 1
	v.Criteria[0] = CriterionResult{ID: "c-1", Status: "covered", Tests: []string{"a_test.go::TestA"}, Notes: "kills line 10's neighbour"}
	v.Criteria[1] = CriterionResult{ID: "c-2", Status: "weak", Notes: "one assertion"}
	v.Findings = append(v.Findings, Finding{Severity: "FLAG", Text: handNote})
	v.Verify.Verdict = "pass"
	v.Verify.Finalized = true
	v.Verify.FinalizedAt = rescoreFinalizedAt
	return t, v
}

// snapshot renders both records whole, so "unchanged" means every field.
func snapshot(t *Tests, v *Verify) (Tests, Verify) {
	vc := *v
	vc.Findings = slices.Clone(v.Findings)
	vc.Survivors = slices.Clone(v.Survivors)
	vc.Criteria = slices.Clone(v.Criteria)
	return *cloneSurvivors(t), vc
}

func findingWith(v *Verify, part string) *Finding {
	for i := range v.Findings {
		if strings.Contains(v.Findings[i].Text, part) {
			return &v.Findings[i]
		}
	}
	return nil
}

func onlyKeys(reason string, lines ...string) map[string]string {
	m := map[string]string{}
	for _, l := range lines {
		m[l] = reason
	}
	return m
}

func TestRescoreAppliesNewDispositions(t *testing.T) {
	tests, v := recordedRun(nil, nil)
	if v.Summary.UnclassifiedInScope != 2 {
		t.Fatalf("premise broken: unclassified_in_scope = %d, want 2", v.Summary.UnclassifiedInScope)
	}
	wantSummary := v.Summary
	wantSummary.UnclassifiedInScope = 0
	criteria := slices.Clone(v.Criteria)

	res := Rescore(tests, v, onlyKeys("equivalent", rescoreKey(rescoreIn, 10)),
		onlyKeys("later-phase", rescoreKey(rescoreIn, 20)), posIdentifier{})

	if !res.Moved || !res.DispositionsChanged {
		t.Errorf("result = %+v, want moved with dispositions changed", res)
	}
	if want := (SurvivorCounts{2, 2}); res.Before != want {
		t.Errorf("Before = %+v, want %+v", res.Before, want)
	}
	if want := (SurvivorCounts{0, 2}); res.After != want {
		t.Errorf("After = %+v, want %+v", res.After, want)
	}

	// Score, killed, survived, the placement split, the status and every leg,
	// the failed one included: only the one count may differ.
	if !reflect.DeepEqual(v.Summary, wantSummary) {
		t.Errorf("summary = %+v\nwant      %+v", v.Summary, wantSummary)
	}
	if !reflect.DeepEqual(v.Criteria, criteria) {
		t.Errorf("criteria were rewritten: %+v", v.Criteria)
	}

	if f := findingWith(v, "a.go:10"); f != nil {
		t.Errorf("the accepted survivor still has a finding: %+v", *f)
	}
	routed := findingWith(v, "a.go:20:9")
	if routed == nil || routed.Severity != "NOTE" || !strings.Contains(routed.Text, "later-phase") {
		t.Errorf("routed survivor's finding = %+v, want a NOTE naming later-phase", routed)
	}
	for _, kept := range []string{handNote, "mutation adapter stryker failed: stryker exited 1", "skipped README.md"} {
		if findingWith(v, kept) == nil {
			t.Errorf("finding lost: %q", kept)
		}
	}

	if v.Verify.Verdict != "pending" || v.Verify.Finalized || !v.Verify.FinalizedAt.IsZero() {
		t.Errorf("verdict = %q finalized = %v at %v, want pending and not finalized",
			v.Verify.Verdict, v.Verify.Finalized, v.Verify.FinalizedAt)
	}

	surviving := tests.Languages[0].Mutation.Surviving
	if surviving[0].Lifecycle != LifecycleAccepted || surviving[1].Lifecycle != LifecycleRouted {
		t.Errorf("tests.json states = %q, %q", surviving[0].Lifecycle, surviving[1].Lifecycle)
	}
	if surviving[1].Placement != mutation.PlacementTestGap || surviving[1].Column != 9 {
		t.Errorf("restamping lost what was measured: %+v", surviving[1])
	}
}

// TestRescoreRetiredAcceptanceComesBack: an acceptance taken back since the run
// is debt again, and has to block again.
func TestRescoreRetiredAcceptanceComesBack(t *testing.T) {
	accepted := onlyKeys("equivalent", rescoreKey(rescoreIn, 10), rescoreKey(rescoreIn, 20))
	tests, v := recordedRun(accepted, nil)
	if v.Summary.UnclassifiedInScope != 0 || findingWith(v, "a.go:10") != nil {
		t.Fatalf("premise broken: %+v", v.Findings)
	}

	res := Rescore(tests, v, onlyKeys("equivalent", rescoreKey(rescoreIn, 20)), nil, posIdentifier{})

	if !res.Moved || v.Summary.UnclassifiedInScope != 1 {
		t.Errorf("moved = %v, unclassified_in_scope = %d, want true and 1", res.Moved, v.Summary.UnclassifiedInScope)
	}
	if f := findingWith(v, "a.go:10:7"); f == nil || f.Severity != "BLOCKING" {
		t.Errorf("finding = %+v, want it BLOCKING again", f)
	}
}

// TestRescoreOutOfScopeAloneCounts: the phase's own count staying put does not
// make an out-of-scope acceptance a no-op. verify.toml still lists the survivor
// for close-out, so it has to be rewritten.
func TestRescoreOutOfScopeAloneCounts(t *testing.T) {
	tests, v := recordedRun(nil, nil)
	if findingWith(v, "filtered 2 out-of-scope") == nil || len(v.Survivors) != 2 {
		t.Fatalf("premise broken: %+v", v)
	}

	res := Rescore(tests, v, onlyKeys("equivalent", rescoreKey(rescoreOut, 30)), nil, posIdentifier{})

	if !res.Moved || res.After != (SurvivorCounts{2, 1}) {
		t.Errorf("result = %+v, want moved to {2 1}", res)
	}
	if f := findingWith(v, "z.go:30"); f != nil {
		t.Errorf("the accepted survivor's FLAG stayed: %+v", *f)
	}
	if len(v.Survivors) != 1 || v.Survivors[0].Line != 40 {
		t.Errorf("[[survivor]] = %+v, want line 40 alone", v.Survivors)
	}
	if findingWith(v, "filtered 1 out-of-scope") == nil || findingWith(v, "filtered 2 out-of-scope") != nil {
		t.Errorf("the filtered-survivors NOTE does not match the new total: %+v", v.Findings)
	}
}

func TestRescoreWithNoCountMovedTouchesNothing(t *testing.T) {
	accepted := onlyKeys("equivalent", rescoreKey(rescoreIn, 10))
	for _, tc := range []struct {
		name         string
		accepted     map[string]string
		dispositions bool
	}{
		{"same stores", accepted, false},
		// One accepted, one retired: both counts stay, and the caller has to be
		// able to say that something did change.
		{"a swap", onlyKeys("equivalent", rescoreKey(rescoreIn, 20)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tests, v := recordedRun(accepted, nil)
			wantT, wantV := snapshot(tests, v)

			res := Rescore(tests, v, tc.accepted, nil, posIdentifier{})

			if res.Moved || res.DispositionsChanged != tc.dispositions {
				t.Errorf("result = %+v, want not moved, dispositions changed = %v", res, tc.dispositions)
			}
			if !reflect.DeepEqual(*tests, wantT) {
				t.Errorf("tests.json changed: %+v", tests)
			}
			if !reflect.DeepEqual(*v, wantV) {
				t.Errorf("verify.toml changed: %+v", v)
			}
		})
	}
}

// TestRescoreReplacesColumnlessFindings: a verify.toml from before columns
// names the same survivors without them, and must not end up with both.
func TestRescoreReplacesColumnlessFindings(t *testing.T) {
	tests, v := recordedRun(nil, nil)
	for i := range v.Findings {
		for _, col := range []string{":7 (", ":9 (", ":3 (", ":5 ("} {
			v.Findings[i].Text = strings.Replace(v.Findings[i].Text, col, " (", 1)
		}
	}
	if findingWith(v, "a.go:20 (ARITHMETIC_BASE)") == nil || findingWith(v, "z.go:40 (CONDITIONALS_NEGATION)") == nil {
		t.Fatalf("premise broken, findings still carry columns: %+v", v.Findings)
	}

	Rescore(tests, v, onlyKeys("equivalent", rescoreKey(rescoreIn, 10)), nil, posIdentifier{})

	for text, want := range map[string]int{"a.go:10": 0, "a.go:20": 1, "a.go:20:9": 1, "z.go:30": 1, "z.go:40:5": 1} {
		n := 0
		for _, f := range v.Findings {
			n += strings.Count(f.Text, text)
		}
		if n != want {
			t.Errorf("%d finding(s) name %s, want %d: %+v", n, text, want, v.Findings)
		}
	}
}

// TestRescoreConvergesAfterAHalfWrittenRescore: the caller writes verify.toml,
// then tests.json, and can die in between. verify.toml then agrees with the
// stores already, so only tests.json shows the work is unfinished.
func TestRescoreConvergesAfterAHalfWrittenRescore(t *testing.T) {
	accepted := onlyKeys("equivalent", rescoreKey(rescoreIn, 10), rescoreKey(rescoreOut, 30))
	routed := onlyKeys("later-phase", rescoreKey(rescoreIn, 20))

	done, doneV := recordedRun(nil, nil)
	Rescore(done, doneV, accepted, routed, posIdentifier{})

	// The crash: the rescored verify.toml beside the tests.json of the run.
	half, _ := recordedRun(nil, nil)
	_, halfV := snapshot(done, doneV)

	if res := Rescore(half, &halfV, accepted, routed, posIdentifier{}); !res.Moved {
		t.Error("a half-written rescore read as finished")
	}
	if !reflect.DeepEqual(half, done) {
		t.Errorf("tests.json = %+v\nwant         %+v", half, done)
	}
	if !reflect.DeepEqual(&halfV, doneV) {
		t.Errorf("verify.toml = %+v\nwant          %+v", halfV, *doneV)
	}
	if res := Rescore(half, &halfV, accepted, routed, posIdentifier{}); res.Moved {
		t.Error("the finished pair moved again")
	}

	// Dispositions that change again before the re-run leave nothing behind
	// from the state the crash wrote: line 10 blocks in no version of the
	// stores that is current.
	tests, v := recordedRun(onlyKeys("equivalent", rescoreKey(rescoreIn, 10)), nil)
	_, crashed := snapshot(tests, v)
	scratch, _ := recordedRun(onlyKeys("equivalent", rescoreKey(rescoreIn, 10)), nil)
	Rescore(scratch, &crashed, nil, nil, posIdentifier{})
	if findingWith(&crashed, "a.go:10:7") == nil {
		t.Fatal("premise broken: the crashed rescore did not bring line 10 back")
	}
	Rescore(tests, &crashed, onlyKeys("equivalent", rescoreKey(rescoreIn, 10)), nil, posIdentifier{})
	if f := findingWith(&crashed, "a.go:10"); f != nil {
		t.Errorf("a finding from the abandoned state stayed: %+v", *f)
	}
}

func TestRescoreWithoutARecordDoesNothing(t *testing.T) {
	tests, v := recordedRun(nil, nil)
	accepted := onlyKeys("equivalent", rescoreKey(rescoreIn, 10))
	if res := Rescore(nil, v, accepted, nil, posIdentifier{}); res != (Rescored{}) {
		t.Errorf("no tests.json: %+v", res)
	}
	if res := Rescore(tests, nil, accepted, nil, posIdentifier{}); res != (Rescored{}) {
		t.Errorf("no verify.toml: %+v", res)
	}
}

// TestRescoreReadsTheOldCountsFromVerifyToml: tests.json agreeing with the
// stores is not enough. A verify.toml behind it, in either count, still shows
// its reader debt that has been settled.
func TestRescoreReadsTheOldCountsFromVerifyToml(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		line       int
	}{
		{"in scope", rescoreIn, 10},
		{"out of scope", rescoreOut, 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accepted := onlyKeys("equivalent", rescoreKey(tc.file, tc.line))
			current, _ := recordedRun(accepted, nil)
			_, behind := recordedRun(nil, nil)

			if res := Rescore(current, behind, accepted, nil, posIdentifier{}); !res.Moved {
				t.Fatal("a verify.toml behind tests.json read as up to date")
			}
			if f := findingWith(behind, rescoreKey(tc.file, tc.line)); f != nil {
				t.Errorf("the settled survivor's finding stayed: %+v", *f)
			}
		})
	}
}
