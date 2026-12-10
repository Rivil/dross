package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/state"
	"github.com/Rivil/dross/internal/telemetry"
	"github.com/Rivil/dross/internal/verify"
)

// legCrash is the error the failed leg carries in every test here.
const legCrash = "stryker exited 1: Cannot find module 'typescript'"

// splitRunTests is a run whose gremlins leg measured clean and whose stryker
// leg errored.
func splitRunTests(phaseID string) *verify.Tests {
	return &verify.Tests{
		Phase:       phaseID,
		GeneratedAt: time.Date(2026, 12, 10, 9, 0, 0, 123456789, time.UTC),
		Languages: []verify.LanguageRun{
			{Name: "go", Tool: "gremlins", Files: []string{"a.go"},
				Mutation: &mutation.Report{Tool: "gremlins", Killed: 9, Score: 1}},
			{Name: "typescript", Tool: "stryker", Files: []string{"web/a.ts"}, Error: legCrash},
		},
	}
}

// failedLegFixture saves splitRunTests and the verify.toml the pipeline derives
// from it, with verdict filled in and telemetry on. edit, when given, changes
// either record before it is saved.
func failedLegFixture(t *testing.T, id, verdict string, edit func(*verify.Tests, *verify.Verify)) (root, testsPath, verifyPath string) {
	t.Helper()
	root = finishFixture(t, id)
	mustRunState(t, "current_phase_status", "complete")
	enableTelemetry(t)
	ts := splitRunTests(id)
	v := verify.Skeleton(ts, []string{"c-1"})
	v.Verify.Verdict = verdict
	if len(v.Summary.Legs) != 2 || v.Summary.Legs[1].Error != legCrash {
		t.Fatalf("fixture: verify.toml legs = %+v, want the stryker error recorded", v.Summary.Legs)
	}
	if edit != nil {
		edit(ts, v)
	}
	testsPath, verifyPath = verify.FilePaths(root, id)
	if err := ts.Save(testsPath); err != nil {
		t.Fatal(err)
	}
	if err := v.Save(verifyPath); err != nil {
		t.Fatal(err)
	}
	return root, testsPath, verifyPath
}

// clearLegErrors is the hand edit that hides a failed leg in verify.toml.
func clearLegErrors(_ *verify.Tests, v *verify.Verify) {
	for i := range v.Summary.Legs {
		v.Summary.Legs[i].Error = ""
	}
}

// verifyOutcomes counts the verify outcome events recorded so far.
func verifyOutcomes(t *testing.T) int {
	t.Helper()
	evs, err := telemetry.Load(telemetryPath())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Kind == "outcome" && ev.Command == "verify" {
			n++
		}
	}
	return n
}

// assertFinalizeRefused runs finalize, requires an error naming every want, and
// requires the refusal to have recorded nothing. It returns the error's text.
func assertFinalizeRefused(t *testing.T, root, id string, wants ...string) string {
	t.Helper()
	_, verifyPath := verify.FilePaths(root, id)
	statePath := filepath.Join(root, state.File)
	before, stateBefore := mustRead(t, verifyPath), mustRead(t, statePath)
	err := runCmd(t, Verify(), "finalize", id)
	if err == nil {
		t.Fatal("verdict=pass finalized, want a refusal")
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not name %q:\n%v", want, err)
		}
	}
	if after := mustRead(t, verifyPath); after != before {
		t.Errorf("a refused pass changed verify.toml:\n--- before\n%s\n--- after\n%s", before, after)
	}
	if mustRead(t, statePath) != stateBefore {
		t.Error("a refused pass changed state.json")
	}
	if n := verifyOutcomes(t); n != 0 {
		t.Errorf("a refused pass recorded %d telemetry outcome(s), want 0", n)
	}
	return err.Error()
}

// assertFinalized runs finalize and requires the verdict recorded exactly once.
func assertFinalized(t *testing.T, root, id string) {
	t.Helper()
	if err := runCmd(t, Verify(), "finalize", id); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if !finalizedIn(t, filepath.Dir(root), id) {
		t.Error("finalize did not write the finalized marker")
	}
	if n := verifyOutcomes(t); n != 1 {
		t.Errorf("finalize recorded %d telemetry outcome(s), want 1", n)
	}
}

// TestFinalizeRefusesPassWithFailedLeg is c-6's gate: the clean gremlins leg
// beside it does not answer for the stryker leg that died.
func TestFinalizeRefusesPassWithFailedLeg(t *testing.T) {
	root, _, _ := failedLegFixture(t, "p", "pass", nil)
	msg := assertFinalizeRefused(t, root, "p", "1 mutation leg(s) failed", "typescript (stryker)", legCrash, "dross verify p")
	if n := strings.Count(msg, legCrash); n != 1 {
		t.Errorf("the leg both files record is listed %d times, want 1:\n%s", n, msg)
	}
	if strings.Contains(msg, "gremlins") {
		t.Errorf("refusal names the leg that measured clean:\n%s", msg)
	}
}

// TestFinalizeFailedLegGateReadsBothRecords: either record of the run is enough
// to refuse, so editing or deleting one of them does not unlock pass.
func TestFinalizeFailedLegGateReadsBothRecords(t *testing.T) {
	t.Run("error deleted from verify.toml", func(t *testing.T) {
		root, _, _ := failedLegFixture(t, "p", "pass", clearLegErrors)
		assertFinalizeRefused(t, root, "p", "stryker", legCrash)
	})
	t.Run("tests.json absent", func(t *testing.T) {
		root, testsPath, _ := failedLegFixture(t, "p", "pass", nil)
		if err := os.Remove(testsPath); err != nil {
			t.Fatal(err)
		}
		msg := assertFinalizeRefused(t, root, "p", "stryker", legCrash)
		if strings.Contains(msg, "could not be read") {
			t.Errorf("an absent tests.json was reported as unreadable:\n%s", msg)
		}
	})
}

// TestFinalizeIgnoresFailedLegOfAnotherRun: a tests.json with a different
// generated_at says nothing about this verdict.
func TestFinalizeIgnoresFailedLegOfAnotherRun(t *testing.T) {
	root, _, _ := failedLegFixture(t, "p", "pass", func(ts *verify.Tests, v *verify.Verify) {
		clearLegErrors(ts, v)
		ts.GeneratedAt = ts.GeneratedAt.Add(time.Second)
	})
	assertFinalized(t, root, "p")
}

// TestFinalizePassWithoutTestsFile: with no tests.json and no leg error in
// verify.toml, pass still finalizes.
func TestFinalizePassWithoutTestsFile(t *testing.T) {
	root, testsPath, _ := failedLegFixture(t, "p", "pass", clearLegErrors)
	if err := os.Remove(testsPath); err != nil {
		t.Fatal(err)
	}
	assertFinalized(t, root, "p")
}

// TestFinalizeRefusesPassWithUnparseableTests: a tests.json that is there and
// cannot be read may be the only record of a failed leg, so it stops a pass —
// and does not hide a leg verify.toml names.
func TestFinalizeRefusesPassWithUnparseableTests(t *testing.T) {
	t.Run("verify.toml clean", func(t *testing.T) {
		root, testsPath, _ := failedLegFixture(t, "p", "pass", clearLegErrors)
		mustWrite(t, testsPath, `{"phase":"p","languages":[`)
		msg := assertFinalizeRefused(t, root, "p", filepath.Join("phases", "p", "tests.json"), "unexpected end of JSON input")
		if strings.Contains(msg, "leg(s) failed") {
			t.Errorf("refusal claims a failed leg nothing records:\n%s", msg)
		}
	})
	t.Run("verify.toml names the leg", func(t *testing.T) {
		root, testsPath, _ := failedLegFixture(t, "p", "pass", nil)
		mustWrite(t, testsPath, "not json")
		assertFinalizeRefused(t, root, "p", "stryker", legCrash, filepath.Join("phases", "p", "tests.json"))
	})
}

// TestFinalizeRecordsNonPassOverFailedLeg: only pass is gated, whether the leg
// error is readable from tests.json or not.
func TestFinalizeRecordsNonPassOverFailedLeg(t *testing.T) {
	for _, verdict := range []string{"partial", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			root, _, _ := failedLegFixture(t, "p", verdict, nil)
			assertFinalized(t, root, "p")
			if got := lastVerifyOutcome(t).Tags["verdict"]; got != verdict {
				t.Errorf("recorded verdict = %q, want %q", got, verdict)
			}
		})
		t.Run(verdict+" with unparseable tests.json", func(t *testing.T) {
			root, testsPath, _ := failedLegFixture(t, "p", verdict, nil)
			mustWrite(t, testsPath, "not json")
			assertFinalized(t, root, "p")
		})
	}
}

// TestFinalizeLeavesFinalizedPassAlone: a pass recorded before this gate
// existed is a no-op on a re-run, not a refusal.
func TestFinalizeLeavesFinalizedPassAlone(t *testing.T) {
	_, _, verifyPath := failedLegFixture(t, "p", "pass", func(_ *verify.Tests, v *verify.Verify) {
		v.Verify.Finalized = true
		v.Verify.FinalizedAt = v.Verify.GeneratedAt.Add(time.Hour)
	})
	before := mustRead(t, verifyPath)
	if err := runCmd(t, Verify(), "finalize", "p"); err != nil {
		t.Fatalf("an already finalized pass was refused: %v", err)
	}
	if mustRead(t, verifyPath) != before {
		t.Error("re-running finalize rewrote a finalized verify.toml")
	}
	if n := verifyOutcomes(t); n != 0 {
		t.Errorf("re-running finalize recorded %d telemetry outcome(s), want 0", n)
	}
}

// addFailedLeg records a failed stryker leg in a verify.toml already on disk.
func addFailedLeg(t *testing.T, dir, phaseID string) {
	t.Helper()
	_, path := verify.FilePaths(filepath.Join(dir, RootDirName), phaseID)
	v, err := verify.LoadVerify(path)
	if err != nil || v == nil {
		t.Fatalf("load %s: %v", path, err)
	}
	v.Summary.Legs = append(v.Summary.Legs, verify.LegSummary{Language: "typescript", Tool: "stryker", Error: legCrash})
	if err := v.Save(path); err != nil {
		t.Fatal(err)
	}
}

// TestShipRefusesPassWithFailedLeg: ship's finalize auto-heal carries the gate,
// so the refusal lands before anything leaves the machine.
func TestShipRefusesPassWithFailedLeg(t *testing.T) {
	dir := shipFixture(t, "https://forge.example/me/p.git")
	forge, remoteDir := shipMockFlowRemote(t, dir)
	addFailedLeg(t, dir, "x")
	gitCommit(t, dir, "test: record a failed leg")
	head := mustGit(t, dir, "rev-parse", "HEAD")

	err := runCmd(t, Ship())
	if err == nil {
		t.Fatal("ship succeeded over a pass with a failed leg")
	}
	for _, want := range []string{"auto-finalize verify for x", "stryker", legCrash} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not name %q:\n%v", want, err)
		}
	}
	if refs := mustGit(t, remoteDir, "for-each-ref"); refs != "" {
		t.Errorf("a refused ship pushed:\n%s", refs)
	}
	if forge.posts != 0 {
		t.Errorf("a refused ship opened %d PR(s)", forge.posts)
	}
	if got := mustGit(t, dir, "rev-parse", "HEAD"); got != head {
		t.Errorf("a refused ship committed: HEAD %s -> %s", head, got)
	}
	if finalizedIn(t, dir, "x") {
		t.Error("a refused ship finalized the verdict")
	}
}

// TestPhaseCompleteRefusesPassWithFailedLeg: phase complete heals through the
// same finalize, so it stops before it switches or deletes a branch.
func TestPhaseCompleteRefusesPassWithFailedLeg(t *testing.T) {
	dir, phaseID := completeFixture(t)
	completeVerifyToml(t, dir, phaseID, "pass")
	stubPRMerged(t, true)
	addFailedLeg(t, dir, phaseID)
	gitCommit(t, dir, "test: record a failed leg")

	err := runCmd(t, Phase(), "complete", phaseID)
	if err == nil {
		t.Fatal("phase complete succeeded over a pass with a failed leg")
	}
	if !strings.Contains(err.Error(), legCrash) {
		t.Errorf("refusal does not carry the leg error: %v", err)
	}
	if cur := mustGit(t, dir, "symbolic-ref", "--short", "HEAD"); cur != "phase/"+phaseID {
		t.Errorf("a refused complete left the repo on %q, want phase/%s", cur, phaseID)
	}
}
