package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// handoffMarker is the reentry segment a flagged handoff adds (locked
// marker_shape): the handoffDrift note verbatim, then the resume pointer.
func handoffMarker(note string) string { return " · handoff: " + note + " — /dross-resume" }

// recordHandoff writes a handoff whose /dross-pause header records sha on
// branch, both rendered as given.
func recordHandoff(t *testing.T, sha, branch string) {
	t.Helper()
	mustWrite(t, ".dross/handoff.md", handoffDocument(handoffHeader("branch: "+branch+" · head: "+sha), ""))
}

// bareReentry is the reentry line with no handoff on disk: the line the
// repo's current git and phase state produce today, before any marker.
func bareReentry(t *testing.T) string {
	t.Helper()
	if err := os.Remove(".dross/handoff.md"); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return runReentry(t)
}

// TestReentryHandoffStaleBoundary (c-1, c-2, boundary edge): 10 commits past
// the recorded SHA appends the stale marker right after the next: segment; 9
// leaves the line byte-identical to the one with no handoff at all. A
// threshold of 9 or 11, or `>` for `>=`, fails a row.
func TestReentryHandoffStaleBoundary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		commits int
		marker  string
	}{
		{"9 commits", 9, ""},
		{"10 commits", 10, handoffMarker("10 commit(s) since ⚠ stale handoff")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := handoffGitRepo(t)
			recorded := mustGit(t, dir, "rev-parse", "HEAD")
			commitN(t, dir, tc.commits)
			bare := bareReentry(t)
			recordHandoff(t, recorded, "main")
			if got, want := runReentry(t), bare+tc.marker; got != want {
				t.Errorf("reentry line:\n got %q\nwant %q", got, want)
			}
		})
	}
}

// TestReentryHandoffWithoutSHAUnchanged (c-2, empty edge): no handoff, an
// empty one, one with no recorded SHA and the `(no git)` placeholder all leave
// the line byte-equal to the no-handoff line, however far HEAD has moved.
func TestReentryHandoffWithoutSHAUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		doc  string
		none bool // no handoff.md at all
	}{
		{name: "no handoff", none: true},
		{name: "empty handoff", doc: ""},
		{name: "no SHA", doc: handoffDocument(handoffHeader("branch: main"), "- branch: main\n- dirty: clean\n")},
		{name: "(no git) header", doc: handoffDocument(handoffHeader("branch: (no git) · head: (no git)"), "")},
		{name: "(no git) auto-snapshot", doc: handoffDocument(handoffHeader("branch: main"), "- branch: (no git)\n- head: (no git)\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := handoffGitRepo(t)
			commitN(t, dir, 12)
			bare := bareReentry(t)
			if !tc.none {
				mustWrite(t, ".dross/handoff.md", tc.doc)
			}
			got := runReentry(t)
			if got != bare {
				t.Errorf("reentry line:\n got %q\nwant %q", got, bare)
			}
			if strings.Contains(got, "handoff") {
				t.Errorf("a stray handoff marker: %q", got)
			}
		})
	}
}

// TestReentryHandoffGitFailureDropsNote (c-3, c-7): a git failure while
// checking drift never fails or empties the hook — reentry exits 0 with a
// non-empty envelope whose line carries no handoff note. Outside git, the
// dross dir sits in a git-init-ed parent with GIT_CEILING_DIRECTORIES pinned
// to that parent (git never stops at a ceiling equal to its start dir);
// without the pin, discovery finds the parent and the SHA reads as not found.
// A corrupt recorded object resolves HEAD but fails the probe after it, and
// must drop the note rather than say "recorded commit not found".
func TestReentryHandoffGitFailureDropsNote(t *testing.T) {
	t.Run("outside git", func(t *testing.T) {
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
		bare := bareReentry(t)
		recordHandoff(t, strings.Repeat("ab", 20), "main")
		if got := runReentry(t); got != bare {
			t.Errorf("reentry line:\n got %q\nwant %q", got, bare)
		}
	})
	t.Run("corrupt recorded object", func(t *testing.T) {
		dir := handoffGitRepo(t)
		sha := corruptSHA(t, dir)
		bare := bareReentry(t)
		recordHandoff(t, sha, "main")
		got := runReentry(t)
		if got != bare {
			t.Errorf("reentry line:\n got %q\nwant %q", got, bare)
		}
		if strings.Contains(got, "recorded commit not found") {
			t.Errorf("a corrupt object read as a missing commit: %q", got)
		}
	})
}

// TestReentryHandoffStatusByteEqual (c-4): with a stale handoff, status's last
// line is byte-equal to the reentry envelope's line, marker included — a
// marker added on only one surface fails.
func TestReentryHandoffStatusByteEqual(t *testing.T) {
	dir := handoffGitRepo(t)
	recorded := mustGit(t, dir, "rev-parse", "HEAD")
	commitN(t, dir, 10)
	recordHandoff(t, recorded, "main")
	reentry := runReentry(t)
	if !strings.HasSuffix(reentry, handoffMarker("10 commit(s) since ⚠ stale handoff")) {
		t.Fatalf("the shared line lacks the stale marker: %q", reentry)
	}
	if last := lastLine(runStatus(t)); last != reentry {
		t.Errorf("status's last line != reentry envelope line:\nstatus last: %q\nreentry:     %q", last, reentry)
	}
}

// TestReentryHandoffBesideDebug (c-5, adjacency edge): a stale handoff and an
// open debug session both ride the line, handoff first — the line is the
// debug-only line with the marker spliced in before the debug segment.
func TestReentryHandoffBesideDebug(t *testing.T) {
	dir := handoffGitRepo(t)
	recorded := mustGit(t, dir, "rev-parse", "HEAD")
	commitN(t, dir, 10)
	debugSessionFile(t, dir, "flaky-login", "open", nil)
	debugOnly := bareReentry(t)
	debugSeg := " · debug: flaky-login open — /dross-debug flaky-login"
	if !strings.HasSuffix(debugOnly, debugSeg) {
		t.Fatalf("fixture: the debug-only line lacks the debug segment: %q", debugOnly)
	}
	recordHandoff(t, recorded, "main")
	want := strings.TrimSuffix(debugOnly, debugSeg) + handoffMarker("10 commit(s) since ⚠ stale handoff") + debugSeg
	if got := runReentry(t); got != want {
		t.Errorf("reentry line:\n got %q\nwant %q", got, want)
	}
}

// TestReentryHandoffDriftNotesMatchStatus (c-6, locked drift_states): an
// off-lineage SHA and one the repo no longer has each carry the note exactly
// as status's handoff: line prints it, followed by the resume pointer.
func TestReentryHandoffDriftNotesMatchStatus(t *testing.T) {
	for _, tc := range []struct {
		name   string
		branch string
		sha    func(t *testing.T, dir string) string
		note   string
	}{
		{"off-lineage", "phase/side", func(t *testing.T, dir string) string { return siblingSHA(t, dir, "phase/side") }, "off-lineage (recorded on phase/side)"},
		{"not found", "main", func(t *testing.T, dir string) string { return strings.Repeat("0123456789", 4) }, "recorded commit not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := handoffGitRepo(t)
			sha := tc.sha(t, dir)
			bare := bareReentry(t)
			recordHandoff(t, sha, tc.branch)
			if got, want := handoffStatusLine(t), handoffWith(tc.note); got != want {
				t.Fatalf("status handoff line:\n got %q\nwant %q", got, want)
			}
			if got, want := runReentry(t), bare+handoffMarker(tc.note); got != want {
				t.Errorf("reentry line:\n got %q\nwant %q", got, want)
			}
		})
	}
}

// TestNudgeReentryCarriesHandoffMarker: the context nudge's re-entry is the
// whole next: tail of the reentry line, so a stale handoff marker rides into
// it ahead of the debug segment — a nudge that cuts the marker off or diverges
// from the SessionStart line fails.
func TestNudgeReentryCarriesHandoffMarker(t *testing.T) {
	dir := handoffGitRepo(t)
	recorded := mustGit(t, dir, "rev-parse", "HEAD")
	commitN(t, dir, 10)
	debugSessionFile(t, dir, "flaky-login", "open", nil)
	recordHandoff(t, recorded, "main")
	_, want, ok := strings.Cut(runReentry(t), " — next: ")
	if !ok {
		t.Fatal("the reentry line has no next: segment")
	}
	marker := handoffMarker("10 commit(s) since ⚠ stale handoff")
	if !strings.Contains(want, marker+" · debug: flaky-login") {
		t.Fatalf("fixture: the next: tail lacks the marker before the debug segment: %q", want)
	}
	if got := (nudgeEnv{}).Reentry(dir); got != want {
		t.Errorf("nudge re-entry:\n got %q\nwant %q", got, want)
	}
}
