package cmd

import (
	"errors"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/ship"
)

// A chore PR whose auto-merge arm ran out of retries (c-9): complete fails
// naming the PR and the command that finishes the job, never says the arm
// took, and that command really does finish it — joining the open PR rather
// than opening a second one.

// exhaustedArm is the arm retry's verdict once GitHub still answered "not
// mergeable" past the bound.
func exhaustedArm(n int) error { return &ship.ArmNotMergeableError{PR: n, Attempts: 6} }

// squashWhole lands phase/x's whole tree on main as one commit, .dross/
// included, as a real squash-merge does: complete's re-run reads the phase's
// recorded PR back from main once phase/x is behind it.
func squashWhole(g *githubSim) {
	g.t.Helper()
	mustGit(g.t, g.dir, "fetch", "-q", "origin")
	mustGit(g.t, g.dir, "checkout", "-q", "-B", "work", "origin/main")
	mustGit(g.t, g.dir, "checkout", "origin/phase/x", "--", ".")
	mustGit(g.t, g.dir, "add", "-A")
	mustGit(g.t, g.dir, "commit", "-q", "-m", "phase x: Tagging (#42)")
	g.land()
}

// The board route: board.json's publish opens chore PR #41 and the arm runs
// out. Complete's error — boardNotFinalized over finalizeBoard, as complete
// composes them — names #41 and the finalize retry, and nothing printed says
// auto-merge is armed. The retry, with GitHub now arming, joins #41.
func TestCompleteBoardRouteArmExhausted(t *testing.T) {
	f := newTaskCloseFake(t)
	dir := finalizeStepFixture(t, f, false)
	s := &choreSeams{autoErr: exhaustedArm(41)}
	stubChoreSeams(t, s)

	var ferr error
	out := captureStdout(t, func() { ferr = finalizeBoard(dir, "p", "main") })
	if ferr == nil {
		t.Fatal("finalizeBoard succeeded with the chore PR unarmed")
	}
	err := boardNotFinalized("p", ferr)
	if !errors.Is(err, ship.ErrArmNotMergeable) {
		t.Errorf("err = %v, want it to wrap ship.ErrArmNotMergeable", err)
	}
	for _, want := range []string{"chore PR #41", "dross issue phase finalize p"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "dross phase complete") {
		t.Errorf("err = %q names complete's re-run on the board route", err)
	}
	if strings.Contains(out, "auto-merge armed") {
		t.Errorf("stdout says the arm took:\n%s", out)
	}
	if len(s.opened) != 1 {
		t.Fatalf("opened %d chore PRs on the first run, want 1", len(s.opened))
	}

	t.Run("finalize retry joins #41", func(t *testing.T) {
		s.open = &ship.OpenResult{Number: 41, URL: "https://github.com/o/r/pull/41"}
		s.autoErr, s.autoRes = nil, ship.AutoMergeResult{AutoEnabled: true}
		s.lookups = 0
		var rerr error
		out := captureStdout(t, func() { rerr = finalizeBoard(dir, "p", "main") })
		if rerr != nil {
			t.Fatalf("finalize retry: %v", rerr)
		}
		if s.lookups == 0 {
			t.Error("the retry never looked up the open chore PR")
		}
		if len(s.opened) != 1 {
			t.Errorf("the retry opened %d more chore PR(s), want #41 joined", len(s.opened)-1)
		}
		if !strings.Contains(out, "board record: ") || !strings.Contains(out, "joined chore PR #41") || !strings.Contains(out, "auto-merge armed") {
			t.Errorf("the retry did not narrate joining and arming #41:\n%s", out)
		}
	})
}

// The record route: the completion record's publish joins the ship chore PR
// #41 and the arm runs out. Complete fails naming #41 and its own re-run; the
// re-run, with GitHub now arming, joins #41 again and finishes.
func TestCompleteRecordRouteArmExhausted(t *testing.T) {
	dir, origin := protectedFlowRepo(t)
	protectedOrigin(t, origin, false)
	f := &ghPlay{protect: true}
	stubForge(t, f)
	gh := newGithubSim(t, origin)
	if out, err := runCapture(t, nil, func() error { return runCmd(t, Ship()) }); err != nil {
		t.Fatalf("ship: %v\n%s", err, out)
	}
	squashWhole(gh)
	gh.mergeCommit("dross-chores/main") // the ship chore PR stays listed open
	f.merged = true

	// The arm runs out only while the commit being published is the
	// completion record, so the test pins the record route, not another.
	exhaust := true
	ship.AutoMergePRFunc = func(_ ship.OpenOpts, n int, method string) (ship.AutoMergeResult, error) {
		f.armed = append(f.armed, method)
		if exhaust && strings.Contains(mustGit(t, dir, "log", "-1", "--format=%s", "refs/heads/main"), "recording phase completion") {
			return ship.AutoMergeResult{}, exhaustedArm(n)
		}
		return ship.AutoMergeResult{AutoEnabled: true}, nil
	}
	find := ship.FindOpenPRByHeadFunc
	hits := 0
	ship.FindOpenPRByHeadFunc = func(o ship.OpenOpts, head string) (*ship.OpenResult, error) {
		r, err := find(o, head)
		if r != nil && head == "dross-chores/main" {
			hits++
		}
		return r, err
	}

	out, err := runCapture(t, nil, func() error { return runCmd(t, Phase(), "complete", "x") })
	if err == nil {
		t.Fatalf("complete succeeded with the completion record's chore PR unarmed:\n%s", out)
	}
	if !errors.Is(err, ship.ErrArmNotMergeable) {
		t.Errorf("err = %v, want it to wrap ship.ErrArmNotMergeable", err)
	}
	for _, want := range []string{"publish completion record", "chore PR #41", "dross phase complete x"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "dross issue phase finalize") {
		t.Errorf("err = %q names the board's retry on the record route", err)
	}
	if strings.Contains(out, "auto-merge armed") || strings.Contains(out, "completion record:") {
		t.Errorf("stdout says the arm took:\n%s", out)
	}
	opened := len(f.opened)

	exhaust, hits = false, 0
	out, err = runCapture(t, nil, func() error { return runCmd(t, Phase(), "complete", "x") })
	if err != nil {
		t.Fatalf("complete re-run: %v\n%s", err, out)
	}
	if hits == 0 {
		t.Error("the re-run never reached the open chore PR — complete short-circuited before routing the base's chores")
	}
	if len(f.opened) != opened {
		t.Errorf("the re-run opened %d more PR(s), want #41 joined", len(f.opened)-opened)
	}
	if !strings.Contains(out, "joined chore PR #41") || !strings.Contains(out, "auto-merge armed") {
		t.Errorf("the re-run did not narrate joining and arming #41:\n%s", out)
	}
	if got := originRef(t, origin, "refs/heads/dross-chores/main"); got != mustGit(t, dir, "rev-parse", "main") {
		t.Errorf("dross-chores/main = %q, want local main's tip carrying the completion record", got)
	}
	if localBranchExists(dir, "phase/x") {
		t.Error("the re-run left phase/x behind")
	}
}

// withCompleteRerun adds complete's re-run to an exhausted arm only: every
// other routing error already names its own fix and passes through untouched.
func TestWithCompleteRerun(t *testing.T) {
	exhausted := withCompleteRerun("x", exhaustedArm(41))
	if !errors.Is(exhausted, ship.ErrArmNotMergeable) || !strings.Contains(exhausted.Error(), "re-run `dross phase complete x`") {
		t.Errorf("exhausted arm: %v", exhausted)
	}
	other := errors.New("can't tell whether origin's main refuses direct pushes")
	if got := withCompleteRerun("x", other); got != other {
		t.Errorf("other error rewritten to %v", got)
	}
}
