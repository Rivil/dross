package cmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/state"
)

// reconcileFixture builds a repo with the named phase branches present, each
// one's PR merged onto origin/main with a merge commit, and no completion
// records — the candidate shape reconcile sweeps. HEAD is left on main.
func reconcileFixture(t *testing.T, ids ...string) string {
	t.Helper()
	dir := waitingRepo(t)
	for i, id := range ids {
		phaseBranchWithRecord(t, dir, id, 100+i, "main", "shipped")
		mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge "+id, "phase/"+id)
	}
	if len(ids) > 0 {
		mustGit(t, dir, "push", "-q", "origin", "main")
	}
	return dir
}

// phaseBranchWithRecord forks phase/<id> off HEAD with one commit carrying the
// phase's spec and, when pr >= 0, a changes.json holding pr, base and status —
// the record ship commits. HEAD returns to where it was.
func phaseBranchWithRecord(t *testing.T, dir, id string, pr int, base, status string) {
	t.Helper()
	from := mustGit(t, dir, "symbolic-ref", "--short", "HEAD")
	mustGit(t, dir, "checkout", "-q", "-b", "phase/"+id)
	pdir := filepath.Join(dir, ".dross", "phases", id)
	mustWrite(t, filepath.Join(pdir, "spec.toml"), "[phase]\n  id = \""+id+"\"\n  title = \""+id+"\"\n")
	if pr >= 0 {
		mustWrite(t, filepath.Join(pdir, "changes.json"),
			fmt.Sprintf(`{"phase":%q,"pr":%d,"base":%q,"status":%q,"tasks":{}}`, id, pr, base, status))
	}
	mustWrite(t, filepath.Join(dir, id+".txt"), "work on "+id+"\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "feat("+id+"): work")
	mustGit(t, dir, "checkout", "-q", from)
}

// waitingCount is how many phases the shared lookup names as waiting on a
// completion from the repo's own tree.
func waitingCount(root string) int {
	return len(waitingPhases(root, filepath.Dir(root), "main"))
}

// waitingRepo is a dross repo on main, set up far enough that status reaches
// its next-step line, pushed to a bare origin. Returns the repo dir.
func waitingRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	remote := t.TempDir()
	mustGit(t, remote, "init", "-q", "--bare", "-b", "main")
	gitInit(t, dir, remote)
	chdir(t, dir)
	if err := runCmd(t, Init()); err != nil {
		t.Fatalf("init: %v", err)
	}
	// A complete-enough project so status's earlier "finish setup first"
	// branches do not short-circuit ahead of the reconcile hint.
	mustRunSet(t, "project.name", "test-app")
	mustRunSet(t, "runtime.mode", "native")
	if err := runCmd(t, State(), "set", "current_milestone", "v1.0"); err != nil {
		t.Fatalf("state set current_milestone: %v", err)
	}

	mustWrite(t, filepath.Join(dir, "README.md"), "base\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "chore: baseline")
	mustGit(t, dir, "push", "-q", "-u", "origin", "main")
	return dir
}

// writeReconcileStatus gives a phase a work-tree changes.json carrying just a
// status. Its PR number then comes from the phase branch's committed copy.
func writeReconcileStatus(t *testing.T, dir, id, status string) {
	t.Helper()
	mustWrite(t, filepath.Join(dir, ".dross", "phases", id, "changes.json"),
		fmt.Sprintf(`{"phase":%q,"status":%q,"tasks":{}}`, id, status))
}

// stubReconcileRuns replaces the per-phase completion with a recorder, so the
// SWEEP's own behaviour — which phases it picks, that it continues past a
// failure, what it reports — is testable without a live forge. The gate itself
// is `dross phase complete`'s and is tested where it lives.
func stubReconcileRuns(t *testing.T, fail map[string]error) *[]string {
	t.Helper()
	var ran []string
	orig := runSubcommand
	t.Cleanup(func() { runSubcommand = orig })
	runSubcommand = func(_ *cobra.Command, _ *cobra.Command, args ...string) error {
		id := ""
		if len(args) > 0 {
			id = args[0]
		}
		ran = append(ran, id)
		return fail[id]
	}
	return &ran
}

// TestReconcileSkipsUnmergedPhases: a batch that relaxed the gate would be
// worse than the chore list it replaces — it would do the unsafe thing at N
// times the rate. A phase whose completion refuses — the forge says not merged
// where the local refs say merged — stays exactly as it was.
func TestReconcileSkipsUnmergedPhases(t *testing.T) {
	dir := reconcileFixture(t, "alpha")
	stubReconcileRuns(t, map[string]error{"alpha": errors.New("PR #7 is not merged on origin/main")})

	var out string
	if err := runCmdCapturing(t, &out, Phase(), "reconcile"); err != nil {
		t.Fatalf("reconcile should report a skip, not fail: %v", err)
	}
	if !branchExists(t, dir, "phase/alpha") {
		t.Error("a phase whose completion refused lost its branch")
	}
	if !strings.Contains(out, "skipped") || !strings.Contains(out, "not merged") {
		t.Errorf("the skip was not reported with its reason:\n%s", out)
	}
}

// TestReconcileContinuesPastASkip: one blocked phase must not block the verb
// forever. That state — a phase whose PR is still open sitting next to three
// that merged — is precisely what produces the chore list.
func TestReconcileContinuesPastASkip(t *testing.T) {
	reconcileFixture(t, "alpha", "beta", "gamma")
	ran := stubReconcileRuns(t, map[string]error{"beta": errors.New("PR #7 is not merged")})

	var out string
	if err := runCmdCapturing(t, &out, Phase(), "reconcile"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	for _, want := range []string{"alpha", "beta", "gamma"} {
		if !containsString(*ran, want) {
			t.Errorf("reconcile stopped before %s — a blocked phase must not abort the sweep (ran: %v)", want, *ran)
		}
	}
	if !strings.Contains(out, "reconciled 2, skipped 1") {
		t.Errorf("the tally does not match what happened:\n%s", out)
	}
}

// TestReconcileReportsPerPhaseOutcome: a sweep that reported success for a
// phase it did not complete is the worst possible output, because it is the one
// a user would act on.
func TestReconcileReportsPerPhaseOutcome(t *testing.T) {
	reconcileFixture(t, "alpha", "beta")
	stubReconcileRuns(t, map[string]error{"beta": errors.New("inconclusive merge check")})

	var out string
	if err := runCmdCapturing(t, &out, Phase(), "reconcile"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	for _, id := range []string{"alpha", "beta"} {
		if !strings.Contains(out, "--- "+id) {
			t.Errorf("no line for %s:\n%s", id, out)
		}
	}
	if !strings.Contains(out, "inconclusive merge check") {
		t.Errorf("beta's skip reason is missing:\n%s", out)
	}
	if strings.Count(out, "skipped") < 1 {
		t.Errorf("the skip was not labelled:\n%s", out)
	}
}

// TestReconcileWithNothingToDoExitsZero: the ordinary state of a tidy repo is
// not a failure.
func TestReconcileWithNothingToDoExitsZero(t *testing.T) {
	reconcileFixture(t)
	ran := stubReconcileRuns(t, nil)

	var out string
	if err := runCmdCapturing(t, &out, Phase(), "reconcile"); err != nil {
		t.Fatalf("reconcile on a tidy repo must exit 0: %v", err)
	}
	if len(*ran) != 0 {
		t.Errorf("reconcile ran completions with no candidates: %v", *ran)
	}
	if !strings.Contains(out, "nothing to reconcile") {
		t.Errorf("reconcile did not say the repo was tidy:\n%s", out)
	}
}

// TestReconcileSkipsAlreadyCompletedPhases: the completion record is the
// signal, so a phase that was completed by hand is not swept again.
func TestReconcileSkipsAlreadyCompletedPhases(t *testing.T) {
	dir := reconcileFixture(t, "alpha", "beta")
	writeReconcileStatus(t, dir, "alpha", "complete")

	ran := stubReconcileRuns(t, nil)
	if err := runCmd(t, Phase(), "reconcile"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if containsString(*ran, "alpha") {
		t.Errorf("reconcile re-ran a phase that already has a completion record: %v", *ran)
	}
	if !containsString(*ran, "beta") {
		t.Errorf("reconcile skipped a phase that still needs completing: %v", *ran)
	}
}

// TestReconcileIgnoresPhasesWithNoBranch: nothing left to tear down, so nothing
// to do — and running a completion against a missing branch would just produce
// a confusing refusal per phase.
func TestReconcileIgnoresPhasesWithNoBranch(t *testing.T) {
	dir := reconcileFixture(t, "alpha", "beta")
	mustGit(t, dir, "branch", "-D", "phase/alpha")

	ran := stubReconcileRuns(t, nil)
	if err := runCmd(t, Phase(), "reconcile"); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if containsString(*ran, "alpha") {
		t.Errorf("reconcile tried to complete a phase with no branch: %v", *ran)
	}
}

// TestReconcileCountIgnoresAnAgedOutBreadcrumb is c-2's load-bearing case. The
// phase is complete on its own record and its local branch is still lying
// around, and state.json's history is a full 50-entry window that no longer
// names it — the ordinary shape a couple of phases later. Counting from history
// resurrects it as a branch "waiting on a completion" forever.
func TestReconcileCountIgnoresAnAgedOutBreadcrumb(t *testing.T) {
	dir := reconcileFixture(t, "alpha")
	writeReconcileStatus(t, dir, "alpha", "complete")
	root := filepath.Join(dir, ".dross")

	s, err := state.Load(filepath.Join(root, state.File))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		s.Touch(fmt.Sprintf("touched something %d", i))
	}
	if err := s.Save(filepath.Join(root, state.File)); err != nil {
		t.Fatal(err)
	}
	for _, a := range s.History {
		if strings.Contains(a.Action, "completed alpha") {
			t.Fatal("fixture must have aged the breadcrumb out of history")
		}
	}
	if mustGit(t, dir, "rev-parse", "--verify", "--quiet", "refs/heads/phase/alpha") == "" {
		t.Fatal("fixture must keep the phase branch")
	}

	if n := waitingCount(root); n != 0 {
		t.Errorf("the waiting count over a complete record with an aged-out breadcrumb = %d, want 0", n)
	}

	// Control: the breadcrumb alone must not close a phase out either.
	writeReconcileStatus(t, dir, "alpha", "")
	s.Touch("completed alpha")
	if err := s.Save(filepath.Join(root, state.File)); err != nil {
		t.Fatal(err)
	}
	if n := waitingCount(root); n != 1 {
		t.Errorf("a `completed alpha` breadcrumb with no record must not suppress the count, got %d, want 1", n)
	}
}

// TestReconcileCountStillCountsAShippedPhase pins the narrowing. `shipped` is a
// phase mid-flight between the push and the merge — its branch is exactly what
// reconcile exists to clear once the PR lands, and here it has. Widening the
// suppressor to phase.Done (which counts shipped as done) drops it from the
// count.
func TestReconcileCountStillCountsAShippedPhase(t *testing.T) {
	dir := reconcileFixture(t, "alpha")
	writeReconcileStatus(t, dir, "alpha", "shipped")
	if n := waitingCount(filepath.Join(dir, ".dross")); n != 1 {
		t.Errorf("a shipped-not-complete phase must still be reconcilable, got %d, want 1", n)
	}
}
