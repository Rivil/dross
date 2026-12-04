package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// handoffGolden is the pre-phase handoff: line for the fixtures below — two
// open items, header timestamp 2026-06-03 14:33. Every no-SHA case must render
// exactly this (c-5), and every drift note is appended to its body (c-8).
const handoffGolden = "handoff:   ⏸ open handoff (paused 2026-06-03 14:33), 2 item(s) left — /dross-resume"

// handoffWith is the golden line with a drift note spliced in before the
// resume pointer.
func handoffWith(note string) string {
	return strings.TrimSuffix(handoffGolden, " — /dross-resume") + " · " + note + " — /dross-resume"
}

// handoffGitRepo scaffolds a dross repo under a fresh git repo with one
// baseline commit on main, chdir'd into it.
func handoffGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	chdir(t, dir)
	scaffoldPhaseWithSpecOnly(t, "01-h")
	gitInit(t, dir, "https://forge.example/me/p.git")
	mustGit(t, dir, "add", "-A")
	mustGit(t, dir, "commit", "-qm", "baseline")
	return dir
}

// commitN adds n empty commits on the current branch and returns the new HEAD.
func commitN(t *testing.T, dir string, n int) string {
	t.Helper()
	for i := 0; i < n; i++ {
		mustGit(t, dir, "commit", "-q", "--allow-empty", "-m", fmt.Sprintf("c%d", i))
	}
	return mustGit(t, dir, "rev-parse", "HEAD")
}

// handoffDocument renders a handoff whose line 2 is header and, when snapshot
// is non-empty, carries an auto-snapshot section with those body lines.
func handoffDocument(header, snapshot string) string {
	doc := "# Handoff — paused 2026-06-03 14:33\n" + header + "\n\n" +
		"## Thread\nmid-task\n\n" +
		"## Next\n- [ ] apply the guard in issue.go:142\n\n" +
		"## Open loops\n- [ ] delete the dead retry loop\n"
	if snapshot != "" {
		doc += "\n## Auto-snapshot\n- captured: 2026-06-03 14:40 UTC\n" + snapshot
	}
	return doc
}

// handoffStatusLine runs status (which must succeed) and returns its handoff:
// line, or "" when there is none.
func handoffStatusLine(t *testing.T) string {
	t.Helper()
	var err error
	out := captureStdout(t, func() { err = runCmd(t, Status()) })
	if err != nil {
		t.Fatalf("status must never fail on a handoff: %v", err)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "handoff:") {
			return l
		}
	}
	return ""
}

func handoffHeader(fields string) string { return "phase: 01-h · " + fields + " · v0.1.0.0" }

// TestStatusHandoffCommitCountBoundary (c-3, boundary edge): 0 commits shows
// nothing, 9 a bare count, 10 the count plus the stale warning. A threshold of
// 9 or 11, or `>` for `>=`, fails a row.
func TestStatusHandoffCommitCountBoundary(t *testing.T) {
	for _, tc := range []struct {
		commits int
		want    string
	}{
		{0, handoffGolden},
		{1, handoffWith("1 commit(s) since")},
		{9, handoffWith("9 commit(s) since")},
		{10, handoffWith("10 commit(s) since ⚠ stale handoff")},
		{11, handoffWith("11 commit(s) since ⚠ stale handoff")},
	} {
		t.Run(fmt.Sprintf("%d commits", tc.commits), func(t *testing.T) {
			dir := handoffGitRepo(t)
			recorded := mustGit(t, dir, "rev-parse", "HEAD")
			mustWrite(t, ".dross/handoff.md", handoffDocument(handoffHeader("branch: main · head: "+recorded), ""))
			commitN(t, dir, tc.commits)
			if got := handoffStatusLine(t); got != tc.want {
				t.Errorf("handoff line:\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}

// TestStatusHandoffRecordedCommitNotFound (c-4): a well-formed SHA the repo
// does not have reads as not found — no count, and status still exits 0.
func TestStatusHandoffRecordedCommitNotFound(t *testing.T) {
	dir := handoffGitRepo(t)
	commitN(t, dir, 3)
	missing := strings.Repeat("0123456789", 4)
	mustWrite(t, ".dross/handoff.md", handoffDocument(handoffHeader("branch: main · head: "+missing), ""))
	got := handoffStatusLine(t)
	if want := handoffWith("recorded commit not found"); got != want {
		t.Errorf("handoff line:\n got %q\nwant %q", got, want)
	}
	if strings.Contains(got, "commit(s) since") {
		t.Errorf("a not-found SHA must not report a count: %q", got)
	}
}

// corruptSHA returns a commit whose loose object has been overwritten with
// garbage: off HEAD's history and unreferenced (its branch is deleted), so
// nothing else status reads walks through it. The fixture checks the shape the
// test relies on — the bare `cat-file -e` still finds the object, the peeled
// `^{commit}` probe cannot read it.
func corruptSHA(t *testing.T, dir string) string {
	t.Helper()
	sha := siblingSHA(t, dir, "phase/corrupt")
	mustGit(t, dir, "branch", "-q", "-D", "phase/corrupt")
	obj := filepath.Join(dir, ".git", "objects", sha[:2], sha[2:])
	if err := os.Chmod(obj, 0o644); err != nil {
		t.Fatalf("fixture: the commit is not a loose object: %v", err)
	}
	if err := os.WriteFile(obj, []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", dir, "cat-file", "-e", sha).Run(); err != nil {
		t.Fatalf("fixture: bare cat-file -e must still find the corrupt object: %v", err)
	}
	if exec.Command("git", "-C", dir, "cat-file", "-e", sha+"^{commit}").Run() == nil {
		t.Fatal("fixture: the peeled probe read the corrupt object as a commit")
	}
	return sha
}

// TestStatusHandoffCorruptObjectDropsNote (c-7): a recorded SHA whose object
// is present but unreadable as a commit is a git error, not a missing commit —
// the handoff line carries no drift note rather than "recorded commit not
// found", and status still exits 0.
func TestStatusHandoffCorruptObjectDropsNote(t *testing.T) {
	dir := handoffGitRepo(t)
	sha := corruptSHA(t, dir)
	mustWrite(t, ".dross/handoff.md", handoffDocument(handoffHeader("branch: main · head: "+sha), ""))
	if got := handoffStatusLine(t); got != handoffGolden {
		t.Errorf("handoff line:\n got %q\nwant %q", got, handoffGolden)
	}
}

// TestHandoffDriftFlagged: every drift state against whether it warrants a
// flag — stale (10+), off-lineage and not found do, a bare count below the
// threshold and a dropped note do not. A threshold off by one or `>` for `>=`
// fails a row.
func TestHandoffDriftFlagged(t *testing.T) {
	for _, tc := range []struct {
		name     string
		branch   string
		recorded func(t *testing.T, dir string) string
		wantNote string
		wantFlag bool
	}{
		{"0 commits", "main", func(t *testing.T, dir string) string { return commitN(t, dir, 0) }, "", false},
		{"9 commits", "main", func(t *testing.T, dir string) string {
			sha := commitN(t, dir, 0)
			commitN(t, dir, 9)
			return sha
		}, "9 commit(s) since", false},
		{"10 commits", "main", func(t *testing.T, dir string) string {
			sha := commitN(t, dir, 0)
			commitN(t, dir, 10)
			return sha
		}, "10 commit(s) since ⚠ stale handoff", true},
		{"off-lineage", "phase/side", func(t *testing.T, dir string) string { return siblingSHA(t, dir, "phase/side") }, "off-lineage (recorded on phase/side)", true},
		{"not found", "main", func(t *testing.T, dir string) string { return strings.Repeat("0123456789", 4) }, "recorded commit not found", true},
		{"corrupt object", "main", corruptSHA, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := handoffGitRepo(t)
			sha := tc.recorded(t, dir)
			note, flagged := handoffDrift(dir, sha, tc.branch)
			if note != tc.wantNote || flagged != tc.wantFlag {
				t.Errorf("handoffDrift = (%q, %v), want (%q, %v)", note, flagged, tc.wantNote, tc.wantFlag)
			}
		})
	}
}

// siblingSHA commits once on a side branch off the baseline, returns that
// commit, and goes back to main with one commit of its own so the side
// commit exists but is not an ancestor of HEAD. The two commits carry distinct
// messages: same parent, same empty tree and the same second would otherwise
// hash to one object, and the "sibling" would be HEAD itself.
func siblingSHA(t *testing.T, dir, branch string) string {
	t.Helper()
	mustGit(t, dir, "checkout", "-qb", branch)
	mustGit(t, dir, "commit", "-q", "--allow-empty", "-m", "side")
	side := mustGit(t, dir, "rev-parse", "HEAD")
	mustGit(t, dir, "checkout", "-q", "main")
	mustGit(t, dir, "commit", "-q", "--allow-empty", "-m", "main")
	if mustGit(t, dir, "rev-parse", "HEAD") == side {
		t.Fatal("fixture: the side commit is HEAD, not a sibling")
	}
	return side
}

// TestStatusHandoffOffLineage (c-7, ordering edge): a SHA that exists but is
// not an ancestor of HEAD is off-lineage, naming the header's branch when one
// is recorded, and never a count.
func TestStatusHandoffOffLineage(t *testing.T) {
	t.Run("names the header branch", func(t *testing.T) {
		dir := handoffGitRepo(t)
		side := siblingSHA(t, dir, "phase/side")
		mustWrite(t, ".dross/handoff.md", handoffDocument(handoffHeader("branch: phase/side · head: "+side), ""))
		if got, want := handoffStatusLine(t), handoffWith("off-lineage (recorded on phase/side)"); got != want {
			t.Errorf("handoff line:\n got %q\nwant %q", got, want)
		}
	})
	t.Run("no branch recorded", func(t *testing.T) {
		dir := handoffGitRepo(t)
		side := siblingSHA(t, dir, "phase/side")
		mustWrite(t, ".dross/handoff.md", handoffDocument(handoffHeader("head: "+side), ""))
		if got, want := handoffStatusLine(t), handoffWith("off-lineage"); got != want {
			t.Errorf("handoff line:\n got %q\nwant %q", got, want)
		}
	})
}

// TestStatusHandoffWithoutSHAUnchanged (c-5): no head: anywhere renders the
// pre-phase line byte for byte.
func TestStatusHandoffWithoutSHAUnchanged(t *testing.T) {
	dir := handoffGitRepo(t)
	commitN(t, dir, 12)
	mustWrite(t, ".dross/handoff.md", handoffDocument(handoffHeader("branch: main"), "- branch: main\n- dirty: clean\n"))
	if got := handoffStatusLine(t); got != handoffGolden {
		t.Errorf("handoff line:\n got %q\nwant %q", got, handoffGolden)
	}
}

// TestStatusHandoffPauseSHAWins (locked sha_source): a header head: beats a
// newer auto-snapshot head:; the snapshot is used only when the header has none.
func TestStatusHandoffPauseSHAWins(t *testing.T) {
	setup := func(t *testing.T) (a, b string) {
		dir := handoffGitRepo(t)
		a = mustGit(t, dir, "rev-parse", "HEAD")
		b = commitN(t, dir, 3)
		commitN(t, dir, 2)
		return a, b
	}
	t.Run("header SHA measured", func(t *testing.T) {
		a, b := setup(t)
		mustWrite(t, ".dross/handoff.md", handoffDocument(handoffHeader("branch: main · head: "+a), "- branch: main\n- head: "+b+"\n"))
		if got, want := handoffStatusLine(t), handoffWith("5 commit(s) since"); got != want {
			t.Errorf("handoff line:\n got %q\nwant %q", got, want)
		}
	})
	t.Run("auto-snapshot SHA as fallback", func(t *testing.T) {
		_, b := setup(t)
		mustWrite(t, ".dross/handoff.md", handoffDocument(handoffHeader("branch: main"), "- branch: main\n- head: "+b+"\n"))
		if got, want := handoffStatusLine(t), handoffWith("2 commit(s) since"); got != want {
			t.Errorf("handoff line:\n got %q\nwant %q", got, want)
		}
	})
}

// TestStatusHandoffSHALeavesRestOfLine (c-8, adjacency edge): with a SHA
// recorded, the paused value is exactly the header timestamp and the item
// count is the `- [ ]` count — no SHA text leaks into either.
func TestStatusHandoffSHALeavesRestOfLine(t *testing.T) {
	dir := handoffGitRepo(t)
	recorded := mustGit(t, dir, "rev-parse", "HEAD")
	doc := handoffDocument(handoffHeader("branch: main · head: "+recorded), "") + "- [ ] a third loop\n"
	mustWrite(t, ".dross/handoff.md", doc)
	commitN(t, dir, 2)
	got := handoffStatusLine(t)
	want := "handoff:   ⏸ open handoff (paused 2026-06-03 14:33), 3 item(s) left · 2 commit(s) since — /dross-resume"
	if got != want {
		t.Errorf("handoff line:\n got %q\nwant %q", got, want)
	}
	if strings.Contains(got, recorded[:7]) {
		t.Errorf("SHA text leaked into the handoff line: %q", got)
	}
}

// TestStatusHandoffOutsideGit (c-8): a handoff carrying head: in a dross repo
// that is not a git repo draws no drift note, and status exits 0. The dross
// dir sits inside a git-init-ed parent with a commit of its own — the shape a
// TMPDIR inside a work tree gives — and GIT_CEILING_DIRECTORIES pinned to that
// parent stops git's discovery short of it. Git never stops at a ceiling equal
// to the directory it starts in, so the pin names the parent; without it
// rev-parse HEAD finds the parent repo and the SHA reads as not found.
func TestStatusHandoffOutsideGit(t *testing.T) {
	parent := t.TempDir()
	gitInit(t, parent, "https://forge.example/me/outer.git")
	mustGit(t, parent, "commit", "-q", "--allow-empty", "-m", "outer")
	project := filepath.Join(parent, "project")
	if err := os.Mkdir(project, 0o755); err != nil {
		t.Fatal(err)
	}
	chdir(t, project)
	t.Setenv("GIT_CEILING_DIRECTORIES", parent)
	scaffoldPhaseWithSpecOnly(t, "01-h")
	mustWrite(t, ".dross/handoff.md", handoffDocument(handoffHeader("branch: main · head: "+strings.Repeat("ab", 20)), ""))
	if got := handoffStatusLine(t); got != handoffGolden {
		t.Errorf("handoff line:\n got %q\nwant %q", got, handoffGolden)
	}
}

// TestStatusHandoffNoGitPlaceholder: the `(no git)` placeholder in either
// place is no SHA — the golden line, never "not found".
func TestStatusHandoffNoGitPlaceholder(t *testing.T) {
	for name, doc := range map[string]string{
		"header":        handoffDocument(handoffHeader("branch: (no git) · head: (no git)"), ""),
		"auto-snapshot": handoffDocument(handoffHeader("branch: main"), "- branch: (no git)\n- head: (no git)\n"),
	} {
		t.Run(name, func(t *testing.T) {
			dir := handoffGitRepo(t)
			commitN(t, dir, 1)
			mustWrite(t, ".dross/handoff.md", doc)
			if got := handoffStatusLine(t); got != handoffGolden {
				t.Errorf("handoff line:\n got %q\nwant %q", got, handoffGolden)
			}
		})
	}
}

// TestStatusHandoffIgnoresProseHead: a head: in ## Thread or ## Open loops is
// prose, not the recorded SHA.
func TestStatusHandoffIgnoresProseHead(t *testing.T) {
	dir := handoffGitRepo(t)
	old := mustGit(t, dir, "rev-parse", "HEAD")
	commitN(t, dir, 4)
	doc := "# Handoff — paused 2026-06-03 14:33\n" + handoffHeader("branch: main") + "\n\n" +
		"## Thread\nwas at head: " + old + " when it broke\n\n" +
		"## Next\n- [ ] apply the guard in issue.go:142\n\n" +
		"## Open loops\n- [ ] delete the dead retry loop\n- head: " + old + "\n"
	mustWrite(t, ".dross/handoff.md", doc)
	if got := handoffStatusLine(t); got != handoffGolden {
		t.Errorf("handoff line:\n got %q\nwant %q", got, handoffGolden)
	}
}

// TestStatusHandoffFallbackNamesSnapshotBranch: off-lineage through the
// auto-snapshot fallback names the snapshot's `- branch:`, not the header's.
func TestStatusHandoffFallbackNamesSnapshotBranch(t *testing.T) {
	dir := handoffGitRepo(t)
	side := siblingSHA(t, dir, "phase/snap-side")
	mustWrite(t, ".dross/handoff.md", handoffDocument(handoffHeader("branch: phase/header-branch"), "- branch: phase/snap-side\n- head: "+side+"\n"))
	if got, want := handoffStatusLine(t), handoffWith("off-lineage (recorded on phase/snap-side)"); got != want {
		t.Errorf("handoff line:\n got %q\nwant %q", got, want)
	}
}
