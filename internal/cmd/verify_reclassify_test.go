package cmd

import (
	"os"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/verify"
)

// reclassifyFixture is lifecycleRepo after one verify run: a.go:3 is the
// phase's own survivor, so the run leaves it in-diff — one BLOCKING, and
// unclassified_in_scope = 1. The judgement step has then filled c-1 and added
// a finding of its own, which a reclassify must not lose.
func reclassifyFixture(t *testing.T, slug string) (dir, phaseID string) {
	t.Helper()
	dir = lifecycleRepo(t, slug)
	phaseID = "01-" + slug
	runVerifyCapturing(t, phaseID)

	_, verifyPath := verify.FilePaths(".dross", phaseID)
	v, err := verify.LoadVerify(verifyPath)
	if err != nil || v == nil {
		t.Fatalf("load verify.toml after the run: %v", err)
	}
	if v.Summary.UnclassifiedInScope != 1 {
		t.Fatalf("fixture premise: unclassified_in_scope = %d after the run, want 1", v.Summary.UnclassifiedInScope)
	}
	for i := range v.Criteria {
		if v.Criteria[i].ID == "c-1" {
			v.Criteria[i].Status = "covered"
			v.Criteria[i].Tests = []string{"TestA"}
		}
	}
	v.Summary.CriteriaCovered = 1
	v.Findings = append(v.Findings, verify.Finding{Severity: "FLAG", Text: "judged by hand: A's boundary is untested"})
	if err := v.Save(verifyPath); err != nil {
		t.Fatal(err)
	}
	return dir, phaseID
}

func loadReclassified(t *testing.T, phaseID string) *verify.Verify {
	t.Helper()
	_, verifyPath := verify.FilePaths(".dross", phaseID)
	v, err := verify.LoadVerify(verifyPath)
	if err != nil || v == nil {
		t.Fatalf("load verify.toml: %v", err)
	}
	return v
}

// TestReclassifyPicksUpAnAcceptance is the reason the command exists: draining
// a survivor must clear it from the gate without a fresh mutation run.
func TestReclassifyPicksUpAnAcceptance(t *testing.T) {
	_, phaseID := reclassifyFixture(t, "recl")
	refuseAdapters(t) // a reclassify that measured anything would reach these

	if err := runCmd(t, Survivor(), "accept", "a.go:3", "--op", "CONDITIONALS_BOUNDARY",
		"--reason", "boundary is unreachable by construction"); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := runCmd(t, Verify(), "reclassify", phaseID); err != nil {
		t.Fatalf("reclassify: %v", err)
	}

	v := loadReclassified(t, phaseID)
	if v.Summary.UnclassifiedInScope != 0 {
		t.Errorf("unclassified_in_scope = %d after accepting the only in-scope survivor, want 0", v.Summary.UnclassifiedInScope)
	}
	for _, f := range v.Findings {
		if f.Severity == "BLOCKING" && strings.Contains(f.Text, "a.go:3") {
			t.Errorf("the accepted survivor is still BLOCKING: %q", f.Text)
		}
	}
	if v.Verify.Verdict != "pending" {
		t.Errorf("verdict = %q, want pending — the survivor picture under it changed", v.Verify.Verdict)
	}

	testsPath, _ := verify.FilePaths(".dross", phaseID)
	tr, err := verify.LoadTests(testsPath)
	if err != nil || tr == nil {
		t.Fatalf("load tests.json: %v", err)
	}
	m := tr.Languages[0].Mutation.Surviving[0]
	if m.Lifecycle != verify.LifecycleAccepted {
		t.Errorf("tests.json still records a.go:3 as %q, want %q", m.Lifecycle, verify.LifecycleAccepted)
	}
}

// TestReclassifyKeepsTheJudgement: the criterion rows and findings the
// judgement step wrote survive; the seeded findings are rebuilt, never doubled.
func TestReclassifyKeepsTheJudgement(t *testing.T) {
	_, phaseID := reclassifyFixture(t, "keep")
	before := loadReclassified(t, phaseID)

	if err := runCmd(t, Verify(), "reclassify", phaseID); err != nil {
		t.Fatalf("reclassify: %v", err)
	}
	v := loadReclassified(t, phaseID)

	if len(v.Criteria) != 1 || v.Criteria[0].Status != "covered" || len(v.Criteria[0].Tests) != 1 {
		t.Errorf("c-1 lost its judgement: %+v", v.Criteria)
	}
	if v.Summary.CriteriaCovered != 1 {
		t.Errorf("criteria_covered = %d, want the judged 1", v.Summary.CriteriaCovered)
	}
	var hand int
	for _, f := range v.Findings {
		if strings.HasPrefix(f.Text, "judged by hand:") {
			hand++
		}
	}
	if hand != 1 {
		t.Errorf("hand-written finding appears %d time(s), want exactly 1", hand)
	}
	// Nothing changed in the store, so the rebuilt skeleton plus the carried
	// finding is exactly what was there.
	if len(v.Findings) != len(before.Findings) {
		t.Errorf("findings went %d → %d on a no-op reclassify — seeded rows were doubled or dropped:\n%+v",
			len(before.Findings), len(v.Findings), v.Findings)
	}
}

// TestReclassifyRefusesAFinalizedVerdict: rewriting the skeleton would discard
// a recorded verdict.
func TestReclassifyRefusesAFinalizedVerdict(t *testing.T) {
	_, phaseID := reclassifyFixture(t, "final")
	_, verifyPath := verify.FilePaths(".dross", phaseID)
	v := loadReclassified(t, phaseID)
	v.Verify.Verdict, v.Verify.Finalized = "partial", true
	if err := v.Save(verifyPath); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(verifyPath)

	err := runCmd(t, Verify(), "reclassify", phaseID)
	if err == nil || !strings.Contains(err.Error(), "finalized") {
		t.Fatalf("reclassify of a finalized verdict: err = %v, want a refusal naming it", err)
	}
	after, _ := os.ReadFile(verifyPath)
	if string(before) != string(after) {
		t.Error("a refused reclassify rewrote verify.toml")
	}
}

// TestReclassifyRefusesAMovedTree: survivor keys resolve from work-tree lines,
// so a tree that moved since the run would key them against unmutated text.
func TestReclassifyRefusesAMovedTree(t *testing.T) {
	dir, phaseID := reclassifyFixture(t, "moved")
	testsPath, _ := verify.FilePaths(".dross", phaseID)
	before, _ := os.ReadFile(testsPath)

	writeScopeFile(t, dir, "a.go", "package x\n\n// moved\nfunc A() bool { return 1 > 0 }\n")
	err := runCmd(t, Verify(), "reclassify", phaseID)
	if err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("reclassify over a moved tree: err = %v, want a refusal", err)
	}
	if !strings.Contains(err.Error(), "a.go") {
		t.Errorf("refusal does not name what moved: %v", err)
	}
	after, _ := os.ReadFile(testsPath)
	if string(before) != string(after) {
		t.Error("a refused reclassify rewrote tests.json")
	}
}

// TestReclassifyRefusesWithoutARun: nothing measured, nothing to reclassify —
// and the refusal names the command that measures.
func TestReclassifyRefusesWithoutARun(t *testing.T) {
	lifecycleRepo(t, "none")
	err := runCmd(t, Verify(), "reclassify", "01-none")
	if err == nil || !strings.Contains(err.Error(), "dross verify 01-none") {
		t.Fatalf("reclassify with no run: err = %v, want a refusal naming `dross verify 01-none`", err)
	}
}
