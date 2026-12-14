package cmd

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// nextRoadmapBody is a v1.0 milestone toml listing phases, with an optional
// extra [milestone] line.
func nextRoadmapBody(extra string, phases ...string) string {
	quoted := make([]string, len(phases))
	for i, p := range phases {
		quoted[i] = fmt.Sprintf("%q", p)
	}
	return "phases = [" + strings.Join(quoted, ", ") + "]\n\n[milestone]\n  version = \"v1.0\"\n" + extra
}

// writeNextRoadmap writes the work tree's v1.0 roadmap.
func writeNextRoadmap(t *testing.T, dir, body string) {
	t.Helper()
	mustWrite(t, filepath.Join(dir, ".dross", "milestones", "v1.0.toml"), body)
}

// writeNextRecord gives a phase a work-tree changes.json with a PR, base and
// status.
func writeNextRecord(t *testing.T, dir, id string, pr int, status string) {
	t.Helper()
	mustWrite(t, filepath.Join(dir, ".dross", "phases", id, "changes.json"),
		fmt.Sprintf(`{"phase":%q,"pr":%d,"base":"main","status":%q,"tasks":{}}`, id, pr, status))
}

// nextSurfaces runs status and reentry and returns status's whole output, its
// phase: line, and the reentry line. Both must exit 0.
func nextSurfaces(t *testing.T) (status, phaseLine, reentry string) {
	t.Helper()
	if err := runCmdCapturing(t, &status, Status()); err != nil {
		t.Fatalf("status: %v", err)
	}
	for _, l := range strings.Split(status, "\n") {
		if strings.HasPrefix(l, "phase:") {
			phaseLine = l
		}
	}
	if phaseLine == "" {
		t.Fatalf("status printed no phase: line:\n%s", status)
	}
	return status, phaseLine, reentryOut(t)
}

// nextFooter is status's last line — the reentry line it shares.
func nextFooter(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	return lines[len(lines)-1]
}

// TestMilestoneNextNamesFirstUnfinished (c-1): with a done and b, c not, both
// surfaces name /dross-spec b, and --new appears nowhere in status's output —
// the phase: line included, which was the second copy of the old hint.
func TestMilestoneNextNamesFirstUnfinished(t *testing.T) {
	dir := waitingRepo(t)
	writeNextRoadmap(t, dir, nextRoadmapBody("", "a", "b", "c"))
	writeNextRecord(t, dir, "a", 3, "complete")

	status, phaseLine, reentry := nextSurfaces(t)
	if !strings.Contains(nextFooter(status), "next: /dross-spec b — ") {
		t.Errorf("status next: should name /dross-spec b:\n%s", status)
	}
	if !strings.Contains(phaseLine, "/dross-spec b)") {
		t.Errorf("phase: line should name /dross-spec b, got %q", phaseLine)
	}
	if !strings.Contains(reentry, "next: /dross-spec b — ") {
		t.Errorf("reentry should name /dross-spec b, got %q", reentry)
	}
	if strings.Contains(status, "--new") || strings.Contains(reentry, "--new") {
		t.Errorf("--new must not appear while the roadmap has unfinished phases:\n%s\n%s", status, reentry)
	}
}

// TestMilestoneNextFollowsRoadmapOrder: the roadmap's order decides, not the
// directory listing's — z is listed first and named though a sorts first.
func TestMilestoneNextFollowsRoadmapOrder(t *testing.T) {
	dir := waitingRepo(t)
	writeNextRoadmap(t, dir, nextRoadmapBody("", "z", "a"))
	for _, id := range []string{"a", "z"} {
		mustWrite(t, filepath.Join(dir, ".dross", "phases", id, "spec.toml"), "[phase]\n  id = \""+id+"\"\n")
	}
	got := milestoneNext(filepath.Join(dir, RootDirName), dir, "v1.0")
	if got.cmd != "/dross-spec z" {
		t.Errorf("milestoneNext = %q, want /dross-spec z", got)
	}
}

// TestMilestoneNextUnscaffoldedSlugIsUnfinished: a listed slug with no
// directory anywhere is unfinished, and is the one named.
func TestMilestoneNextUnscaffoldedSlugIsUnfinished(t *testing.T) {
	dir := waitingRepo(t)
	writeNextRoadmap(t, dir, nextRoadmapBody("", "a", "ghost"))
	writeNextRecord(t, dir, "a", 3, "complete")
	got := milestoneNext(filepath.Join(dir, RootDirName), dir, "v1.0")
	if got.cmd != "/dross-spec ghost" {
		t.Errorf("milestoneNext = %q, want /dross-spec ghost", got)
	}
}

// TestMilestoneNextAllDoneClosesMilestone (c-8): every phase complete, both
// surfaces name the close-out and neither suggests --new.
func TestMilestoneNextAllDoneClosesMilestone(t *testing.T) {
	dir := waitingRepo(t)
	writeNextRoadmap(t, dir, nextRoadmapBody("", "a", "b"))
	writeNextRecord(t, dir, "a", 3, "complete")
	writeNextRecord(t, dir, "b", 4, "complete")

	status, phaseLine, reentry := nextSurfaces(t)
	want := "`dross milestone complete v1.0`"
	for name, s := range map[string]string{"status next:": nextFooter(status), "phase: line": phaseLine, "reentry": reentry} {
		if !strings.Contains(s, want) {
			t.Errorf("%s should name %s, got %q", name, want, s)
		}
	}
	if strings.Contains(status, "--new") || strings.Contains(reentry, "--new") {
		t.Errorf("--new must not appear once every phase is done:\n%s\n%s", status, reentry)
	}
}

// TestMilestoneNextClosedMilestoneScopesNext: a milestone already complete
// points at /dross-milestone, never at closing it again.
func TestMilestoneNextClosedMilestoneScopesNext(t *testing.T) {
	dir := waitingRepo(t)
	writeNextRoadmap(t, dir, nextRoadmapBody("  status = \"complete\"\n", "a"))
	writeNextRecord(t, dir, "a", 3, "complete")

	status, _, reentry := nextSurfaces(t)
	if !strings.Contains(nextFooter(status), "next: /dross-milestone — ") || !strings.Contains(reentry, "next: /dross-milestone — ") {
		t.Errorf("a closed milestone should point at /dross-milestone:\n%s\n%s", status, reentry)
	}
	if strings.Contains(status, "milestone complete") || strings.Contains(reentry, "milestone complete") {
		t.Errorf("a closed milestone must not be closed again:\n%s\n%s", status, reentry)
	}
}

// TestMilestoneNextNoPhasesSuggestsNew (c-8): --new is the answer exactly
// when no copy lists a phase — an empty phases array, or no milestone toml on
// any branch.
func TestMilestoneNextNoPhasesSuggestsNew(t *testing.T) {
	t.Run("empty phases array", func(t *testing.T) {
		dir := waitingRepo(t)
		writeNextRoadmap(t, dir, nextRoadmapBody(""))
		status, phaseLine, reentry := nextSurfaces(t)
		for name, s := range map[string]string{"status next:": nextFooter(status), "phase: line": phaseLine, "reentry": reentry} {
			if !strings.Contains(s, "/dross-spec --new") {
				t.Errorf("%s should suggest /dross-spec --new, got %q", name, s)
			}
		}
	})
	t.Run("no toml on any branch", func(t *testing.T) {
		dir := waitingRepo(t)
		got := milestoneNext(filepath.Join(dir, RootDirName), dir, "v1.0")
		if !strings.HasPrefix(got.cmd, "/dross-spec --new") {
			t.Errorf("milestoneNext = %q, want /dross-spec --new", got)
		}
	})
}

// TestMilestoneNextReadsDoneFromMilestoneBranch: on main, a phase whose
// completion lives only on milestone/v1.0 is done — b is named, not a. The
// origin-only row is a fresh clone that never had the local branch.
func TestMilestoneNextReadsDoneFromMilestoneBranch(t *testing.T) {
	for _, originOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("origin only=%v", originOnly), func(t *testing.T) {
			dir := waitingRepo(t)
			writeNextRoadmap(t, dir, nextRoadmapBody("", "a", "b"))
			mustGit(t, dir, "add", ".")
			mustGit(t, dir, "commit", "-q", "-m", "roadmap")
			mustGit(t, dir, "checkout", "-q", "-b", "milestone/v1.0")
			writeNextRecord(t, dir, "a", 3, "complete")
			mustGit(t, dir, "add", ".")
			mustGit(t, dir, "commit", "-q", "-m", "complete a")
			mustGit(t, dir, "checkout", "-q", "main")
			if originOnly {
				mustGit(t, dir, "push", "-q", "origin", "milestone/v1.0")
				mustGit(t, dir, "branch", "-q", "-D", "milestone/v1.0")
			}
			if pathExists(filepath.Join(dir, ".dross", "phases", "a")) {
				t.Fatal("fixture: a's record should exist only on milestone/v1.0")
			}

			got := milestoneNext(filepath.Join(dir, RootDirName), dir, "v1.0")
			if got.cmd != "/dross-spec b" {
				t.Errorf("milestoneNext = %q, want /dross-spec b", got)
			}
		})
	}
}

// TestMilestoneNextFallsBackToMilestoneRoadmap: a branch with no copy of the
// roadmap reads milestone/v1.0's and never suggests --new; a copy there that
// cannot be read is named rather than taken for an empty roadmap.
func TestMilestoneNextFallsBackToMilestoneRoadmap(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"readable copy", nextRoadmapBody("", "a", "b"), "/dross-spec a"},
		{"garbled copy", "phases = [\"a\"\n", "fix .dross/milestones/v1.0.toml on refs/heads/milestone/v1.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := waitingRepo(t)
			mustGit(t, dir, "checkout", "-q", "-b", "milestone/v1.0")
			writeNextRoadmap(t, dir, tc.body)
			mustGit(t, dir, "add", ".")
			mustGit(t, dir, "commit", "-q", "-m", "roadmap")
			mustGit(t, dir, "checkout", "-q", "main")
			if pathExists(filepath.Join(dir, ".dross", "milestones", "v1.0.toml")) {
				t.Fatal("fixture: main should hold no roadmap")
			}

			status, phaseLine, reentry := nextSurfaces(t)
			if !strings.Contains(phaseLine, tc.want) || !strings.Contains(reentry, tc.want) {
				t.Errorf("want %q on the phase: line and reentry:\n%s\n%s", tc.want, status, reentry)
			}
			if strings.Contains(status, "--new") || strings.Contains(reentry, "--new") {
				t.Errorf("--new must not appear while milestone/v1.0 holds a roadmap:\n%s\n%s", status, reentry)
			}
		})
	}
}

// TestMilestoneNextClosedMilestoneOnBranchFallback: with no roadmap on this
// branch, a milestone/<v> copy that says status = complete keeps the milestone
// closed — both surfaces point at /dross-milestone, never at closing it again.
func TestMilestoneNextClosedMilestoneOnBranchFallback(t *testing.T) {
	dir := waitingRepo(t)
	mustGit(t, dir, "checkout", "-q", "-b", "milestone/v1.0")
	writeNextRoadmap(t, dir, nextRoadmapBody("  status = \"complete\"\n", "a"))
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "closed roadmap")
	mustGit(t, dir, "checkout", "-q", "main")
	if pathExists(filepath.Join(dir, ".dross", "milestones", "v1.0.toml")) {
		t.Fatal("fixture: main should hold no roadmap")
	}
	writeNextRecord(t, dir, "a", 3, "complete")

	status, _, reentry := nextSurfaces(t)
	if !strings.Contains(nextFooter(status), "next: /dross-milestone — ") || !strings.Contains(reentry, "next: /dross-milestone — ") {
		t.Errorf("a milestone closed on milestone/v1.0 should point at /dross-milestone:\n%s\n%s", status, reentry)
	}
	if strings.Contains(status, "milestone complete") || strings.Contains(reentry, "milestone complete") {
		t.Errorf("a milestone closed on milestone/v1.0 must not be closed again:\n%s\n%s", status, reentry)
	}
}

// TestMilestoneNextUnparseableToml: a work-tree toml that does not parse is
// named; neither --new nor the close-out is suggested, and both surfaces exit
// 0.
func TestMilestoneNextUnparseableToml(t *testing.T) {
	dir := waitingRepo(t)
	writeNextRoadmap(t, dir, "phases = [\"a\"\n")

	status, phaseLine, reentry := nextSurfaces(t)
	for name, s := range map[string]string{"status next:": nextFooter(status), "phase: line": phaseLine, "reentry": reentry} {
		if !strings.Contains(s, ".dross/milestones/v1.0.toml") {
			t.Errorf("%s should name the unparseable file, got %q", name, s)
		}
	}
	for _, bad := range []string{"--new", "milestone complete"} {
		if strings.Contains(status, bad) || strings.Contains(reentry, bad) {
			t.Errorf("%q must not appear over an unparseable roadmap:\n%s\n%s", bad, status, reentry)
		}
	}
}

// TestMilestoneNextShippedPhaseNeedsMerge: everything done but one phase that
// only shipped — the merge comes before the close-out. Open (the branch is
// here, unmerged), unknown (no branch to compare) and a record held only on
// the phase branch all say merge; a merge the local refs confirm names the
// completion itself. The phase branch is cut before the roadmap is written:
// its commit takes every untracked file along.
func TestMilestoneNextShippedPhaseNeedsMerge(t *testing.T) {
	t.Run("open PR", func(t *testing.T) {
		dir := waitingRepo(t)
		phaseBranchWithRecord(t, dir, "b", 7, "main", "shipped")
		writeNextRoadmap(t, dir, nextRoadmapBody("", "a", "b"))
		writeNextRecord(t, dir, "a", 3, "complete")
		writeNextRecord(t, dir, "b", 7, "shipped")

		status, phaseLine, reentry := nextSurfaces(t)
		want := "merge PR #7 for b, then `dross phase complete b`"
		for name, s := range map[string]string{"status next:": nextFooter(status), "phase: line": phaseLine, "reentry": reentry} {
			if !strings.Contains(s, want) {
				t.Errorf("%s should say %q, got %q", name, want, s)
			}
		}
		if strings.Contains(status, "milestone complete") || strings.Contains(reentry, "milestone complete") {
			t.Errorf("close-out must wait on the open PR:\n%s\n%s", status, reentry)
		}
	})
	t.Run("no branch to compare", func(t *testing.T) {
		dir := waitingRepo(t)
		writeNextRoadmap(t, dir, nextRoadmapBody("", "a", "b"))
		writeNextRecord(t, dir, "a", 3, "complete")
		writeNextRecord(t, dir, "b", 7, "shipped")
		got := milestoneNext(filepath.Join(dir, RootDirName), dir, "v1.0")
		if got.cmd != "merge PR #7 for b, then `dross phase complete b`" {
			t.Errorf("milestoneNext = %q, want the merge", got)
		}
	})
	t.Run("record only on the phase branch", func(t *testing.T) {
		dir := waitingRepo(t)
		phaseBranchWithRecord(t, dir, "b", 7, "main", "shipped")
		writeNextRoadmap(t, dir, nextRoadmapBody("", "a", "b"))
		writeNextRecord(t, dir, "a", 3, "complete")
		if pathExists(filepath.Join(dir, ".dross", "phases", "b")) {
			t.Fatal("fixture: b's record should exist only on phase/b")
		}
		got := milestoneNext(filepath.Join(dir, RootDirName), dir, "v1.0")
		if got.cmd != "merge PR #7 for b, then `dross phase complete b`" {
			t.Errorf("milestoneNext = %q, want the merge, not a re-spec", got)
		}
	})
	t.Run("merged PR", func(t *testing.T) {
		dir := waitingRepo(t)
		phaseBranchWithRecord(t, dir, "b", 7, "main", "shipped")
		mustGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge b", "phase/b")
		mustGit(t, dir, "push", "-q", "origin", "main")
		writeNextRoadmap(t, dir, nextRoadmapBody("", "a", "b"))
		writeNextRecord(t, dir, "a", 3, "complete")
		got := milestoneNext(filepath.Join(dir, RootDirName), dir, "v1.0")
		if got.cmd != "`dross phase complete b`" {
			t.Errorf("milestoneNext = %q, want the completion", got)
		}
	})
}
