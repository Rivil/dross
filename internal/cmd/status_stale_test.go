package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/treefp"
	"github.com/Rivil/dross/internal/verify"
)

func staleStatusOut(t *testing.T) string {
	t.Helper()
	return captureStdout(t, func() {
		if err := runCmd(t, Status()); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
}

// staleStatusFixture is the ship fixture — phase x on phase/x, a pass verdict
// that measured its tree — with two files changed and committed since.
func staleStatusFixture(t *testing.T) string {
	t.Helper()
	dir := stampedShipFixture(t)
	mustWrite(t, filepath.Join(dir, "src/tag.ts"), "export const tag = 9\n")
	mustWrite(t, filepath.Join(dir, "src/other.ts"), "export const o = 1\n")
	gitCommit(t, dir, "changes after verify")
	return dir
}

// readyForNextStep fills in what suggestNext checks before it reaches the
// phase's own step: a complete project.toml and a current milestone. Both are
// .dross writes, so they leave the verdict's freshness alone.
func readyForNextStep(t *testing.T, dir string) {
	t.Helper()
	mustWrite(t, filepath.Join(dir, ".dross", "phases", "x", "plan.toml"),
		"[phase]\n  id = \"x\"\n\n[[task]]\n  id = \"t-1\"\n  wave = 1\n  title = \"tag\"\n  covers = [\"C1\"]\n  status = \"done\"\n")
	mustRunSet(t, "project.name", "p")
	mustRunSet(t, "runtime.mode", "native")
	if err := runCmd(t, State(), "set", "current_milestone", "v1"); err != nil {
		t.Fatal(err)
	}
}

func setVerdict(t *testing.T, dir, verdict string) {
	t.Helper()
	path := filepath.Join(dir, ".dross", "phases", "x", verify.VerifyFile)
	v, err := verify.LoadVerify(path)
	if err != nil || v == nil {
		t.Fatalf("load verify.toml: %v", err)
	}
	v.Verify.Verdict = verdict
	if err := v.Save(path); err != nil {
		t.Fatal(err)
	}
}

// TestStatusMarksAStalePassWithCount: a pass that predates changed files is
// marked, with how many.
func TestStatusMarksAStalePassWithCount(t *testing.T) {
	staleStatusFixture(t)
	out := staleStatusOut(t)
	if !strings.Contains(out, "stale") || !strings.Contains(out, "2 file") {
		t.Errorf("status did not mark the stale pass with its count:\n%s", out)
	}
}

// TestStatusNoMarkerWhenFreshOrLegacy: fresh, exempt-only changes, a verdict
// with no tree, and a complete phase all print no stale line.
func TestStatusNoMarkerWhenFreshOrLegacy(t *testing.T) {
	t.Run("fresh", func(t *testing.T) {
		stampedShipFixture(t)
		if out := staleStatusOut(t); strings.Contains(out, "stale:") {
			t.Errorf("a fresh pass was marked stale:\n%s", out)
		}
	})
	t.Run("exempt changes", func(t *testing.T) {
		dir := stampedShipFixture(t)
		mustWrite(t, filepath.Join(dir, "ARCHITECTURE.md"), "# Architecture\n\nlandmarks\n")
		mustWrite(t, filepath.Join(dir, ".dross/phases/x/notes.md"), "bookkeeping\n")
		gitCommit(t, dir, "exempt only")
		if out := staleStatusOut(t); strings.Contains(out, "stale:") {
			t.Errorf(".dross/ and ARCHITECTURE.md changes marked the pass stale:\n%s", out)
		}
	})
	t.Run("legacy", func(t *testing.T) {
		dir := shipFixture(t, "https://forge.example/me/p.git")
		mustWrite(t, filepath.Join(dir, "src/tag.ts"), "export const tag = 10\n")
		gitCommit(t, dir, "change on a verdict with no tree")
		if out := staleStatusOut(t); strings.Contains(out, "stale:") {
			t.Errorf("a verdict with no recorded tree was marked stale:\n%s", out)
		}
	})
	t.Run("complete", func(t *testing.T) {
		dir := staleStatusFixture(t)
		path := changes.FilePath(filepath.Join(dir, ".dross"), "x")
		ch, err := changes.Load(path, "x")
		if err != nil {
			t.Fatal(err)
		}
		ch.Status = changes.StatusComplete
		if err := ch.Save(path); err != nil {
			t.Fatal(err)
		}
		if out := staleStatusOut(t); strings.Contains(out, "stale:") {
			t.Errorf("a complete phase was marked stale:\n%s", out)
		}
	})
}

// TestStatusNoMarkerOnNonPass: only a pass is marked — a pending or failing
// verdict is already not shippable.
func TestStatusNoMarkerOnNonPass(t *testing.T) {
	for _, verdict := range []string{"pending", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			dir := staleStatusFixture(t)
			setVerdict(t, dir, verdict)
			if out := staleStatusOut(t); strings.Contains(out, "stale:") {
				t.Errorf("a %s verdict was marked stale:\n%s", verdict, out)
			}
		})
	}
}

// TestStatusNoMarkerFromMain: from another branch — where the session hook
// usually runs — the phase's freshness is not judged against that tree.
func TestStatusNoMarkerFromMain(t *testing.T) {
	dir := staleStatusFixture(t)
	mustGit(t, dir, "checkout", "-q", "main")
	if out := staleStatusOut(t); strings.Contains(out, "stale:") {
		t.Errorf("status on main marked phase x stale against main's tree:\n%s", out)
	}
	// A branch cut from the phase tip carries the verdict and the changed
	// files, so only the branch check keeps it quiet: phase x is judged on
	// phase/x and nowhere else.
	mustGit(t, dir, "checkout", "-q", "phase/x")
	mustGit(t, dir, "checkout", "-q", "-b", "elsewhere")
	if out := staleStatusOut(t); strings.Contains(out, "stale:") {
		t.Errorf("status off phase/x judged phase x against another branch's tree:\n%s", out)
	}
}

// TestStatusStaleSilentOnError: status is a hook target, so a check that
// cannot run prints nothing and breaks nothing else.
func TestStatusStaleSilentOnError(t *testing.T) {
	t.Run("capture fails", func(t *testing.T) {
		staleStatusFixture(t)
		prev := measuredTreeFn
		measuredTreeFn = func(string) (treefp.Measured, error) { return treefp.Measured{}, errors.New("index.lock exists") }
		t.Cleanup(func() { measuredTreeFn = prev })
		out := staleStatusOut(t)
		if strings.Contains(out, "stale") || !strings.Contains(out, "phase:") {
			t.Errorf("a failed check broke or marked status:\n%s", out)
		}
	})
	t.Run("no longer a git repo", func(t *testing.T) {
		dir := staleStatusFixture(t)
		if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
			t.Fatal(err)
		}
		out := staleStatusOut(t)
		if strings.Contains(out, "stale") || !strings.Contains(out, "phase:") {
			t.Errorf("a non-git root carrying a tree broke or marked status:\n%s", out)
		}
	})
}

// TestStatusStaleWithPrunedTree: a recorded tree this clone does not have
// still marks the verdict — without a count, never silently.
func TestStatusStaleWithPrunedTree(t *testing.T) {
	dir := shipFixture(t, "https://forge.example/me/p.git")
	setRecordedTree(t, dir, "", "0123456789abcdef0123456789abcdef01234567")
	if out := staleStatusOut(t); !strings.Contains(out, "stale (changed files could not be listed)") {
		t.Errorf("an unlistable recorded tree was not marked:\n%s", out)
	}
}

// TestStatusStaleSuggestsReverify: the next step for a stale pass is
// /dross-verify, not ship, and the footer stays byte-equal to reentry's.
func TestStatusStaleSuggestsReverify(t *testing.T) {
	dir := staleStatusFixture(t)
	readyForNextStep(t, dir)
	out := staleStatusOut(t)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, "/dross-verify") || strings.Contains(last, "/dross-ship") {
		t.Errorf("the footer does not route a stale pass to /dross-verify: %q", last)
	}
	reentry := captureStdout(t, func() {
		if err := runCmd(t, Reentry()); err != nil {
			t.Fatal(err)
		}
	})
	if want := decodeReentry(t, reentry); last != want {
		t.Errorf("status footer != reentry line:\nstatus:  %q\nreentry: %q", last, want)
	}
}

// TestStatusStaleWhileShippedSuggestsReverify: with the PR open and a fix
// pushed since the pass, the next step is a re-verify — not the merge.
func TestStatusStaleWhileShippedSuggestsReverify(t *testing.T) {
	dir := stampedShipFixture(t)
	shipMockFlow(t, dir)
	stampVerdict(t, dir)
	if err := runCmd(t, Ship(), "x"); err != nil {
		t.Fatalf("ship: %v", err)
	}
	mustWrite(t, filepath.Join(dir, "src/tag.ts"), "export const tag = 11 // CI fix\n")
	gitCommit(t, dir, "fix CI after the PR opened")
	readyForNextStep(t, dir)

	out := staleStatusOut(t)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(out, "stale:") {
		t.Errorf("a shipped phase with a stale pass was not marked:\n%s", out)
	}
	if !strings.Contains(last, "/dross-verify") || strings.Contains(last, "merge") {
		t.Errorf("the footer sends a stale shipped phase to merge, not re-verify: %q", last)
	}
}

// setPRRecord writes a PR number and status into phase x's work-tree
// changes.json, keeping the tasks the fixture recorded. Left uncommitted: it
// is .dross bookkeeping, so the verdict's freshness is untouched.
func setPRRecord(t *testing.T, dir string, pr int, status string) {
	t.Helper()
	path := changes.FilePath(filepath.Join(dir, ".dross"), "x")
	ch, err := changes.Load(path, "x")
	if err != nil {
		t.Fatal(err)
	}
	ch.PR, ch.Status = pr, status
	if err := ch.Save(path); err != nil {
		t.Fatal(err)
	}
}

// statusAndFooter runs status and returns its output and its last line.
func statusAndFooter(t *testing.T) (string, string) {
	t.Helper()
	out := staleStatusOut(t)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	return out, lines[len(lines)-1]
}

// reentryOut runs reentry and returns the line inside its hook envelope.
func reentryOut(t *testing.T) string {
	t.Helper()
	return decodeReentry(t, captureStdout(t, func() {
		if err := runCmd(t, Reentry()); err != nil {
			t.Fatal(err)
		}
	}))
}

// countMeasuredTree wraps measuredTreeFn to count its calls.
func countMeasuredTree(t *testing.T) *int {
	t.Helper()
	prev := measuredTreeFn
	n := new(int)
	measuredTreeFn = func(dir string) (treefp.Measured, error) {
		*n++
		return prev(dir)
	}
	t.Cleanup(func() { measuredTreeFn = prev })
	return n
}

// TestStatusMeasuresTheTreeOnce (c-7): one status run takes the tree once,
// for the stale: line and the footer alike.
func TestStatusMeasuresTheTreeOnce(t *testing.T) {
	dir := staleStatusFixture(t)
	readyForNextStep(t, dir)
	n := countMeasuredTree(t)
	staleStatusOut(t)
	if *n != 1 {
		t.Errorf("one status run measured the tree %d times, want 1", *n)
	}
}

// TestStatusStaleAndNextShareOneMeasurement (c-7): a tree that reads stale on
// the first measurement and fresh on any later one still prints the stale:
// line and the re-verify step together — both lean on the one measurement.
func TestStatusStaleAndNextShareOneMeasurement(t *testing.T) {
	dir := staleStatusFixture(t)
	readyForNextStep(t, dir)
	v, err := verify.LoadVerify(filepath.Join(dir, ".dross", "phases", "x", verify.VerifyFile))
	if err != nil || v == nil {
		t.Fatalf("load verify.toml: %v", err)
	}
	recorded := treefp.Measured{Commit: v.Verify.MeasuredCommit, Tree: v.Verify.MeasuredTree}
	prev := measuredTreeFn
	calls := 0
	measuredTreeFn = func(d string) (treefp.Measured, error) {
		calls++
		if calls == 1 {
			return prev(d)
		}
		return recorded, nil
	}
	t.Cleanup(func() { measuredTreeFn = prev })

	out, last := statusAndFooter(t)
	if !strings.Contains(out, "stale:") || !strings.Contains(last, "/dross-verify x") {
		t.Errorf("stale: and the re-verify step disagree over one run:\n%s", out)
	}
}

// TestStatusStaleAgreesWithNext (c-7): across every freshness shape and PR
// state, the stale: line prints exactly when next: is the re-verify, and the
// footer is reentry's line byte for byte. A merged PR has landed, so it is
// never stale: its next step is the completion.
func TestStatusStaleAgreesWithNext(t *testing.T) {
	trees := []struct {
		name  string
		stale bool
		build func(t *testing.T) string
	}{
		{"fresh", false, stampedShipFixture},
		{"stale", true, staleStatusFixture},
		{"unlistable", true, func(t *testing.T) string {
			dir := shipFixture(t, "https://forge.example/me/p.git")
			setRecordedTree(t, dir, "", "0123456789abcdef0123456789abcdef01234567")
			return dir
		}},
		{"malformed", true, func(t *testing.T) string {
			dir := shipFixture(t, "https://forge.example/me/p.git")
			setRecordedTree(t, dir, "", "not-a-tree")
			return dir
		}},
		{"no tree", false, func(t *testing.T) string { return shipFixture(t, "https://forge.example/me/p.git") }},
	}
	for _, tr := range trees {
		for _, pr := range []string{"no PR", "open", "merged"} {
			t.Run(tr.name+"/"+pr, func(t *testing.T) {
				dir := tr.build(t)
				switch pr {
				case "open":
					setPRRecord(t, dir, 42, changes.StatusShipped)
					mustGit(t, dir, "update-ref", "refs/remotes/origin/main", "main")
				case "merged":
					setPRRecord(t, dir, 42, changes.StatusShipped)
					mustGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
				}
				readyForNextStep(t, dir)

				out, last := statusAndFooter(t)
				want := tr.stale && pr != "merged"
				gotStale := strings.Contains(out, "stale:")
				gotVerify := strings.Contains(last, "next: /dross-verify x")
				if gotStale != want || gotVerify != want {
					t.Errorf("stale: printed = %v, next is /dross-verify x = %v; want both %v:\n%s", gotStale, gotVerify, want, out)
				}
				if pr == "merged" && !strings.Contains(last, "dross phase complete x") {
					t.Errorf("a merged PR's next step is its completion: %q", last)
				}
				if got := reentryOut(t); last != got {
					t.Errorf("status footer != reentry line:\nstatus:  %q\nreentry: %q", last, got)
				}
			})
		}
	}
}

// TestStatusMalformedTreeNamesField (c-7): a malformed recorded id is named by
// its field on the stale: line, and the re-verify step gives that reason — it
// never says files changed.
func TestStatusMalformedTreeNamesField(t *testing.T) {
	for _, field := range []string{"measured_tree", "measured_commit"} {
		t.Run(field, func(t *testing.T) {
			dir := shipFixture(t, "https://forge.example/me/p.git")
			if field == "measured_tree" {
				setRecordedTree(t, dir, "", "not-a-tree")
			} else {
				m, err := treefp.MeasuredTree(dir)
				if err != nil {
					t.Fatal(err)
				}
				setRecordedTree(t, dir, "not-a-commit", m.Tree)
			}
			readyForNextStep(t, dir)

			out, last := statusAndFooter(t)
			if want := "the verdict's verify.toml " + field + " is not an object id"; !strings.Contains(out, "stale:     "+want) || !strings.Contains(last, want) {
				t.Errorf("stale: line or footer does not name %s:\n%s", field, out)
			}
			if !strings.Contains(last, "next: /dross-verify x") {
				t.Errorf("a malformed verdict's next step is not the re-verify: %q", last)
			}
			if strings.Contains(last, "changed") {
				t.Errorf("the re-verify step claims files changed for a malformed %s: %q", field, last)
			}
		})
	}
}

// TestStatusStaleSilentOnCaptureErrorRoutesNoReverify (c-10): a tree that
// cannot be taken is not evidence of staleness, so next: does not ask for a
// re-verify either, and status still exits 0.
func TestStatusStaleSilentOnCaptureErrorRoutesNoReverify(t *testing.T) {
	dir := staleStatusFixture(t)
	readyForNextStep(t, dir)
	prev := measuredTreeFn
	measuredTreeFn = func(string) (treefp.Measured, error) { return treefp.Measured{}, errors.New("index.lock exists") }
	t.Cleanup(func() { measuredTreeFn = prev })

	out, last := statusAndFooter(t)
	if strings.Contains(out, "stale:") {
		t.Errorf("a failed capture marked the verdict stale:\n%s", out)
	}
	if strings.Contains(last, "/dross-verify") {
		t.Errorf("a failed capture routed next: to a re-verify: %q", last)
	}
}

// TestStatusStalePassReadsVerifiedAndStale (c-2, c-7): an unshipped stale pass
// is still verified-and-unshipped, and the stale: line follows; the verified
// line never points at /dross-ship, which would refuse the stale pass.
func TestStatusStalePassReadsVerifiedAndStale(t *testing.T) {
	dir := staleStatusFixture(t)
	readyForNextStep(t, dir)
	out := staleStatusOut(t)
	var verified string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "verified:") {
			verified = l
		}
	}
	if verified == "" || !strings.Contains(out, "stale:") {
		t.Fatalf("a stale unshipped pass must print both verified: and stale:\n%s", out)
	}
	if strings.Contains(verified, "/dross-ship") {
		t.Errorf("the verified line sends a stale pass to ship: %q", verified)
	}
}

// TestStatusMergedCompleteElsewhereNamesNoStaleStep: a current phase whose PR
// merged and whose completion is recorded only on the base is not named as
// waiting, and its landed work is neither re-verified, merged nor shipped
// again — even though the pass predates later commits.
func TestStatusMergedCompleteElsewhereNamesNoStaleStep(t *testing.T) {
	dir := staleStatusFixture(t)
	mustGit(t, dir, "checkout", "-q", "-b", "landed")
	setPRRecord(t, dir, 42, changes.StatusComplete)
	gitCommit(t, dir, "chore(dross): complete x on the base")
	mustGit(t, dir, "update-ref", "refs/remotes/origin/main", "landed")
	mustGit(t, dir, "checkout", "-q", "phase/x")
	setPRRecord(t, dir, 42, changes.StatusShipped)
	readyForNextStep(t, dir)

	out, last := statusAndFooter(t)
	if strings.Contains(out, "stale:") {
		t.Errorf("a merged PR was marked stale:\n%s", out)
	}
	for _, bad := range []string{"/dross-verify", "/dross-ship", "merge the open PR", "dross phase complete"} {
		if strings.Contains(last, bad) {
			t.Errorf("next: names %q for landed work completed elsewhere: %q", bad, last)
		}
	}
}
