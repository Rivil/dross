package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestStatusNamesReconcileNotAChoreList: the complaint this closes is that a
// read-only surface handed the user N lines to type. One suggestion, not N.
func TestStatusNamesReconcileNotAChoreList(t *testing.T) {
	reconcileFixture(t, "alpha", "beta", "gamma")

	var out string
	if err := runCmdCapturing(t, &out, Status()); err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out, "dross phase reconcile") {
		t.Fatalf("status does not name the batch verb:\n%s", out)
	}
	if n := strings.Count(out, "dross phase complete"); n > 0 {
		t.Errorf("status printed %d per-phase complete line(s) alongside the batch verb — that is the chore list this replaces:\n%s", n, out)
	}
	if !strings.Contains(out, "3 phase branches") {
		t.Errorf("status does not say how many are waiting:\n%s", out)
	}
}

// TestSinglePhaseStillNamesCompleteDirectly: naming a batch verb for one item
// is worse guidance than naming the one command that does it.
func TestSinglePhaseStillNamesCompleteDirectly(t *testing.T) {
	reconcileFixture(t, "alpha")

	var out string
	if err := runCmdCapturing(t, &out, Status()); err != nil {
		t.Fatalf("status: %v", err)
	}
	if strings.Contains(out, "dross phase reconcile") {
		t.Errorf("status suggested the batch verb for a single outstanding phase:\n%s", out)
	}
	if !strings.Contains(out, "`dross phase complete alpha`") {
		t.Errorf("status did not name the one merged phase's completion:\n%s", out)
	}
}

// TestReadOnlySurfacesMutateNothing is the property that makes these surfaces
// safe to run at a glance — and the one a "helpful" suggestion is most likely
// to break by acting on what it found.
//
// Snapshotting the phase dirs, the branch list, HEAD and state.json's bytes
// before and after is the assertion: anything status did would show up in one
// of the four. The fixture has phases waiting, so the lookup that reads other
// refs' records actually runs.
func TestReadOnlySurfacesMutateNothing(t *testing.T) {
	dir := reconcileFixture(t, "alpha", "beta")
	root := filepath.Join(dir, ".dross")

	snapshot := func() (phases []string, branches, head, st string) {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(root, "phases"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			phases = append(phases, e.Name())
		}
		sort.Strings(phases)
		branches = mustGit(t, dir, "branch", "--list", "--format=%(refname:short) %(objectname)")
		head = mustGit(t, dir, "rev-parse", "--symbolic-full-name", "HEAD") + " " + mustGit(t, dir, "rev-parse", "HEAD")
		b, err := os.ReadFile(filepath.Join(root, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		return phases, branches, head, string(b)
	}

	beforePhases, beforeBranches, beforeHead, beforeState := snapshot()

	var out string
	if err := runCmdCapturing(t, &out, Status()); err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out, "dross phase reconcile") {
		t.Fatalf("fixture must have phases waiting, or the lookup never ran:\n%s", out)
	}

	afterPhases, afterBranches, afterHead, afterState := snapshot()
	if strings.Join(beforePhases, ",") != strings.Join(afterPhases, ",") {
		t.Errorf("status changed the phase dirs: %v -> %v", beforePhases, afterPhases)
	}
	if beforeBranches != afterBranches {
		t.Errorf("status changed the branch list:\n%s\n->\n%s", beforeBranches, afterBranches)
	}
	if beforeHead != afterHead {
		t.Errorf("status moved HEAD: %s -> %s", beforeHead, afterHead)
	}
	if beforeState != afterState {
		t.Errorf("status wrote to state.json — a read-only surface that mutates on a glance is a trap")
	}
}

// TestReconcilableCountDoesNotReadState: the count is derived from each
// phase's own completion record, so state.json is not an input at all — a
// garbled one changes nothing.
//
// This inverts the assertion that stood here before. The count used to load
// state.json for its `completed <id>` breadcrumbs and degrade to zero when that
// load failed; the breadcrumb read is gone (a capped 50-entry window is not a
// record), and with it the only reason status ever opened state.json on this
// path. Zero-on-unreadable would now be a silent wrong answer rather than a
// graceful one.
func TestReconcilableCountDoesNotReadState(t *testing.T) {
	dir := reconcileFixture(t, "alpha", "beta")
	root := filepath.Join(dir, ".dross")
	if err := os.WriteFile(filepath.Join(root, "state.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := waitingCount(root); got != 2 {
		t.Errorf("the waiting count with an unreadable state = %d, want 2 — state.json is not an input", got)
	}
}

// TestReconcilableCountIgnoresAnUnreadablePhaseList: a status line is not worth
// failing a status call over, so an unreadable work-tree record leaves its
// phase out rather than propagating a read error into a command the user runs
// to orient themselves — and rather than reporting a merge it read no record
// for.
func TestReconcilableCountIgnoresAnUnreadablePhaseList(t *testing.T) {
	dir := reconcileFixture(t, "alpha", "beta")
	root := filepath.Join(dir, ".dross")
	if err := os.RemoveAll(filepath.Join(root, "phases")); err != nil {
		t.Fatal(err)
	}
	// A regular file where the phases directory belongs: every record read
	// under it errors.
	if err := os.WriteFile(filepath.Join(root, "phases"), []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := waitingCount(root); got != 0 {
		t.Errorf("the waiting count over an unlistable phases dir = %d, want 0", got)
	}
}

// --- c-3 / c-10: only a merged phase is waiting --------------------------------

// nextSteps runs `dross status` and `dross reentry` over the current repo and
// returns what each one's re-entry line names after `next:`. Both must exit 0.
func nextSteps(t *testing.T) (status, reentry string) {
	t.Helper()
	var out string
	if err := runCmdCapturing(t, &out, Status()); err != nil {
		t.Fatalf("status must exit 0: %v", err)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	status = afterNext(t, lines[len(lines)-1])

	// No hook payload to read: a terminal stdin skips the bounded read.
	orig := reentryStdinIsTTY
	reentryStdinIsTTY = func() bool { return true }
	defer func() { reentryStdinIsTTY = orig }()
	var rout string
	if err := runCmdCapturing(t, &rout, Reentry()); err != nil {
		t.Fatalf("reentry must exit 0: %v", err)
	}
	return status, afterNext(t, decodeReentry(t, rout))
}

func afterNext(t *testing.T, line string) string {
	t.Helper()
	_, next, ok := strings.Cut(line, " — next: ")
	if !ok {
		t.Fatalf("no next: step on the re-entry line:\n%s", line)
	}
	return next
}

// assertBothNext applies check to status's and reentry's next step.
func assertBothNext(t *testing.T, check func(surface, next string)) {
	t.Helper()
	s, r := nextSteps(t)
	check("status", s)
	check("reentry", r)
}

// TestWaitingCountsOnlyMergedPhases is c-3's load-bearing case: four phase
// branches, one of them merged. Counting branches — what the line did before —
// calls all four finished work and names the batch verb; only the merged one is.
func TestWaitingCountsOnlyMergedPhases(t *testing.T) {
	dir := waitingRepo(t)
	phaseBranchWithRecord(t, dir, "scaffolded", -1, "", "")
	phaseBranchWithRecord(t, dir, "inprogress", 0, "main", "")
	phaseBranchWithRecord(t, dir, "openpr", 7, "main", "shipped")
	phaseBranchWithRecord(t, dir, "merged", 8, "main", "shipped")
	mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge merged", "phase/merged")
	mustGit(t, dir, "push", "-q", "origin", "main")

	root := filepath.Join(dir, ".dross")
	if got := waitingPhases(root, dir, "main"); strings.Join(got, ",") != "merged" {
		t.Errorf("waitingPhases = %v, want [merged]", got)
	}
	assertBothNext(t, func(surface, next string) {
		if !strings.Contains(next, "`dross phase complete merged`") {
			t.Errorf("%s does not name the merged phase: %s", surface, next)
		}
		for _, id := range []string{"scaffolded", "inprogress", "openpr", "dross phase reconcile"} {
			if strings.Contains(next, id) {
				t.Errorf("%s names %q, which is not merged work: %s", surface, id, next)
			}
		}
	})
}

// TestOneOrManyWaitingPhasesAreEachNamed: one merged phase gets its direct
// command and no batch verb; two get both ids and the batch verb.
func TestOneOrManyWaitingPhasesAreEachNamed(t *testing.T) {
	t.Run("one", func(t *testing.T) {
		reconcileFixture(t, "alpha")
		assertBothNext(t, func(surface, next string) {
			if !strings.Contains(next, "`dross phase complete alpha`") {
				t.Errorf("%s does not name `dross phase complete alpha`: %s", surface, next)
			}
			if strings.Contains(next, "reconcile") {
				t.Errorf("%s names a batch verb for one phase: %s", surface, next)
			}
		})
	})
	t.Run("two", func(t *testing.T) {
		reconcileFixture(t, "alpha", "beta")
		assertBothNext(t, func(surface, next string) {
			for _, want := range []string{"alpha", "beta", "`dross phase reconcile`"} {
				if !strings.Contains(next, want) {
					t.Errorf("%s does not name %q: %s", surface, want, next)
				}
			}
			if strings.Contains(next, "dross phase complete") {
				t.Errorf("%s names a per-phase command beside the batch verb: %s", surface, next)
			}
		})
	})
}

// TestWaitingAnswersTheSameFromMain: the SessionStart hook runs from main,
// whose tree does not carry .dross/phases/<id> until the merge is pulled. The
// phase branch's committed record answers there, and the answer matches the
// one from the phase branch itself.
func TestWaitingAnswersTheSameFromMain(t *testing.T) {
	dir := waitingRepo(t)
	phaseBranchWithRecord(t, dir, "auth", 9, "main", "shipped")
	// The PR lands on origin; local main is never pulled.
	mustGit(t, dir, "push", "-q", "origin", "phase/auth:main")
	if fileExists(filepath.Join(dir, ".dross", "phases", "auth")) {
		t.Fatal("fixture must run from a main that does not carry the phase's directory")
	}

	fromMainS, fromMainR := nextSteps(t)
	mustGit(t, dir, "checkout", "-q", "phase/auth")
	fromBranchS, fromBranchR := nextSteps(t)

	for surface, next := range map[string]string{"status": fromMainS, "reentry": fromMainR} {
		if !strings.Contains(next, "`dross phase complete auth`") {
			t.Errorf("%s from main does not name the merged phase: %s", surface, next)
		}
	}
	if fromMainS != fromBranchS || fromMainR != fromBranchR {
		t.Errorf("main and phase/auth disagree:\nmain:   %s | %s\nbranch: %s | %s", fromMainS, fromMainR, fromBranchS, fromBranchR)
	}
}

// TestCompletionOnTheBaseWinsOverAnOlderTree: run from phase/y, whose tree
// predates x entirely, x's completion recorded on the base — local or origin
// — keeps x off the line.
func TestCompletionOnTheBaseWinsOverAnOlderTree(t *testing.T) {
	dir := waitingRepo(t)
	phaseBranchWithRecord(t, dir, "y", -1, "", "")
	phaseBranchWithRecord(t, dir, "x", 10, "main", "shipped")
	mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge x", "phase/x")
	mustGit(t, dir, "push", "-q", "origin", "main")
	root := filepath.Join(dir, ".dross")

	// Control: merged with no completion anywhere, x is named from phase/y.
	mustGit(t, dir, "checkout", "-q", "phase/y")
	if got := waitingPhases(root, dir, "main"); strings.Join(got, ",") != "x" {
		t.Fatalf("control: waitingPhases from phase/y = %v, want [x]", got)
	}

	// Completed on local main only.
	mustGit(t, dir, "checkout", "-q", "main")
	mustWrite(t, filepath.Join(root, "phases", "x", "changes.json"),
		`{"phase":"x","pr":10,"base":"main","status":"complete","tasks":{}}`)
	mustGit(t, dir, "commit", "-q", "-am", "chore(dross): complete x")
	mustGit(t, dir, "checkout", "-q", "phase/y")
	if fileExists(filepath.Join(root, "phases", "x")) {
		t.Fatal("fixture: phase/y's tree must predate x")
	}
	assertBothNext(t, func(surface, next string) {
		if strings.Contains(next, "phase complete x") || strings.Contains(next, "(x") {
			t.Errorf("%s names x, completed on local main: %s", surface, next)
		}
	})

	// Completed on origin only: local main rewound behind the completion.
	mustGit(t, dir, "push", "-q", "origin", "main")
	mustGit(t, dir, "branch", "-f", "main", "main~1")
	if got := waitingPhases(root, dir, "main"); len(got) != 0 {
		t.Errorf("waitingPhases with x completed on origin/main = %v, want none", got)
	}
}

// TestSquashAndMergeCommitBothCountClosedDoesNot: a merge commit and a squash
// both land the work; a PR closed unmerged leaves it off the base.
func TestSquashAndMergeCommitBothCountClosedDoesNot(t *testing.T) {
	dir := waitingRepo(t)
	phaseBranchWithRecord(t, dir, "merged", 11, "main", "shipped")
	mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge merged", "phase/merged")
	phaseBranchWithRecord(t, dir, "squashed", 12, "main", "shipped")
	mustGit(t, dir, "merge", "-q", "--squash", "phase/squashed")
	mustGit(t, dir, "commit", "-q", "-m", "squashed (#12)")
	phaseBranchWithRecord(t, dir, "closed", 13, "main", "shipped")
	mustGit(t, dir, "push", "-q", "origin", "main")

	root := filepath.Join(dir, ".dross")
	if got := waitingPhases(root, dir, "main"); strings.Join(got, ",") != "merged,squashed" {
		t.Errorf("waitingPhases = %v, want [merged squashed]", got)
	}
	assertBothNext(t, func(surface, next string) {
		for _, want := range []string{"merged", "squashed", "dross phase reconcile"} {
			if !strings.Contains(next, want) {
				t.Errorf("%s does not name %q: %s", surface, want, next)
			}
		}
		if strings.Contains(next, "closed") {
			t.Errorf("%s names a phase whose PR closed unmerged: %s", surface, next)
		}
	})
}

// TestWaitingOutranksADifferentCurrentPhase: finished work still lying around
// beats the current phase's own step, even when it is a single phase.
func TestWaitingOutranksADifferentCurrentPhase(t *testing.T) {
	dir := reconcileFixture(t, "done1")
	mustWrite(t, filepath.Join(dir, ".dross", "phases", "cur", "spec.toml"),
		"[phase]\n  id = \"cur\"\n  title = \"cur\"\n")
	if err := runCmd(t, State(), "set", "current_phase", "cur"); err != nil {
		t.Fatal(err)
	}
	assertBothNext(t, func(surface, next string) {
		if !strings.Contains(next, "`dross phase complete done1`") {
			t.Errorf("%s lets the current phase's step outrank a merged phase: %s", surface, next)
		}
	})

	// Control: with done1 completed, the current phase's own step returns.
	writeReconcileStatus(t, dir, "done1", "complete")
	assertBothNext(t, func(surface, next string) {
		if !strings.Contains(next, "/dross-plan") {
			t.Errorf("control: %s should name cur's own step: %s", surface, next)
		}
	})
}

// TestNextNamesOnlyReconcileCandidates: every id the next: line names is one
// `dross phase reconcile` would sweep from the same tree — from main, where
// neither merged phase's directory is checked out, and from a phase branch.
func TestNextNamesOnlyReconcileCandidates(t *testing.T) {
	dir := waitingRepo(t)
	// alpha and bravo land on origin only; local main never pulls them.
	phaseBranchWithRecord(t, dir, "alpha", 21, "main", "shipped")
	mustGit(t, dir, "push", "-q", "origin", "phase/alpha:main")
	mustGit(t, dir, "checkout", "-q", "phase/alpha")
	phaseBranchWithRecord(t, dir, "bravo", 22, "main", "shipped")
	mustGit(t, dir, "push", "-q", "origin", "phase/bravo:main")
	mustGit(t, dir, "checkout", "-q", "main")
	phaseBranchWithRecord(t, dir, "charlie", 23, "main", "shipped")
	phaseBranchWithRecord(t, dir, "delta", -1, "", "")

	ids := []string{"alpha", "bravo", "charlie", "delta"}
	for _, from := range []string{"main", "phase/charlie"} {
		t.Run(from, func(t *testing.T) {
			mustGit(t, dir, "checkout", "-q", from)
			s, r := nextSteps(t)
			ran := stubReconcileRuns(t, nil)
			if err := runCmd(t, Phase(), "reconcile"); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			named := 0
			for _, id := range ids {
				for surface, next := range map[string]string{"status": s, "reentry": r} {
					if !strings.Contains(next, id) {
						continue
					}
					named++
					if !containsString(*ran, id) {
						t.Errorf("%s from %s names %s, which reconcile does not sweep (ran %v): %s", surface, from, id, *ran, next)
					}
				}
			}
			if named == 0 {
				t.Fatalf("from %s nothing was named — the check proved nothing: %s", from, s)
			}
		})
	}
}

// TestUnconfirmableWaitingIsLeftOut is c-10: whatever git cannot answer for a
// phase leaves that phase off the line, status and reentry still exit 0, and a
// confirmable merged phase beside it is still named.
func TestUnconfirmableWaitingIsLeftOut(t *testing.T) {
	// good adds a confirmably merged phase on top of main and pushes.
	good := func(t *testing.T, dir string) {
		t.Helper()
		phaseBranchWithRecord(t, dir, "good", 30, "main", "shipped")
		mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge good", "phase/good")
		mustGit(t, dir, "push", "-q", "origin", "main")
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{"origin base missing", func(t *testing.T, dir string) {
			phaseBranchWithRecord(t, dir, "bad", 31, "gone", "shipped")
			mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge bad", "phase/bad")
			good(t, dir)
		}},
		{"past the squash scan limit", func(t *testing.T, dir string) {
			phaseBranchWithRecord(t, dir, "bad", 32, "main", "shipped")
			mustGit(t, dir, "merge", "-q", "--squash", "phase/bad")
			mustGit(t, dir, "commit", "-q", "-m", "bad (#32)")
			mustGit(t, dir, "push", "-q", "origin", "main")
			root := filepath.Join(dir, ".dross")
			if got := waitingPhases(root, dir, "main"); strings.Join(got, ",") != "bad" {
				t.Fatalf("control: a squash inside the scan limit = %v, want [bad]", got)
			}
			for i := 0; i <= staleSquashScanLimit; i++ {
				mustGit(t, dir, "commit", "-q", "--allow-empty", "-m", fmt.Sprintf("later %d", i))
			}
			good(t, dir)
		}},
		{"unreadable record", func(t *testing.T, dir string) {
			phaseBranchWithRecord(t, dir, "bad", 33, "main", "shipped")
			mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge bad", "phase/bad")
			good(t, dir)
			mustWrite(t, filepath.Join(dir, ".dross", "phases", "bad", "changes.json"), "not json")
		}},
		{"unreadable copy on the phase branch", func(t *testing.T, dir string) {
			good(t, dir)
			mustGit(t, dir, "checkout", "-q", "-b", "phase/bad")
			mustWrite(t, filepath.Join(dir, ".dross", "phases", "bad", "changes.json"), "not json")
			mustGit(t, dir, "add", ".")
			mustGit(t, dir, "commit", "-q", "-m", "feat(bad): work")
			mustGit(t, dir, "checkout", "-q", "main")
			mustGit(t, dir, "push", "-q", "origin", "phase/bad:main")
			// The work tree's own copy is fine; the branch's is not.
			mustWrite(t, filepath.Join(dir, ".dross", "phases", "bad", "changes.json"),
				`{"phase":"bad","pr":34,"base":"main","status":"shipped","tasks":{}}`)
		}},
		{"corrupt phase ref", func(t *testing.T, dir string) {
			good(t, dir)
			mustWrite(t, filepath.Join(dir, ".git", "refs", "heads", "phase", "bad"), "garbage\n")
			mustWrite(t, filepath.Join(dir, ".dross", "phases", "bad", "changes.json"),
				`{"phase":"bad","pr":35,"base":"main","status":"shipped","tasks":{}}`)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := waitingRepo(t)
			tc.setup(t, dir)
			assertBothNext(t, func(surface, next string) {
				if strings.Contains(next, "bad") {
					t.Errorf("%s names a merge it could not confirm: %s", surface, next)
				}
				if !strings.Contains(next, "`dross phase complete good`") {
					t.Errorf("%s dropped the confirmable phase beside it: %s", surface, next)
				}
			})
		})
	}
}
