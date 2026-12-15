package cmd

import (
	"slices"
	"strconv"
	"strings"

	"github.com/Rivil/dross/internal/gitrun"
	"github.com/Rivil/dross/internal/milestone"
)

// milestoneWarnings lists what `dross status` and `dross milestone show` warn
// about milestone version, one line each, unprefixed: a recorded base that is
// gone from origin (c-4), and a roadmap that diverged from another branch's
// copy (c-5). status prints them under the milestone block, show as `#
// warning:` comment lines, or on stderr with --json (locked
// milestone_show_warnings), so both outputs stay parseable.
//
// A closed milestone still warns: its base and roadmap are what a reopened or
// stacked milestone will read.
//
// Every line is one git confirmed (c-10). A check git cannot answer — no git,
// no repo, a missing origin, a ref or object it cannot read — drops that line
// and nothing else, so the warnings never fail either command and never claim
// a missing base or a divergence they could not see. It reads local refs only:
// no fetch, ls-remote or push, so the origin it speaks for is the last-fetched
// one.
func milestoneWarnings(root, repoDir, mainBranch, version string) []string {
	if _, err := milestone.ContainVersion(RootDirName, version); err != nil {
		return nil
	}
	m, err := milestone.Load(milestone.FilePath(root, version))
	if err != nil {
		return nil
	}
	var out []string
	if w := deadBaseWarning(repoDir, mainBranch, version, m.Milestone.Base); w != "" {
		out = append(out, w)
	}
	return append(out, roadmapDivergence(root, repoDir, mainBranch, version, m.Phases)...)
}

// deadBaseWarning names a recorded base that no longer exists, and the command
// that re-points it. Gone is milestoneBaseState's answer, the rule `milestone
// complete` picks its PR target by (locked dead_base_rule), so status never
// warns about a base the close-out would still target, or the reverse. The fix
// names the main branch: it is where close-out sends the PR for a gone base,
// and `milestone set` accepts it. No base, or main, is never gone; a name
// dross would not hand to git is not checked at all.
func deadBaseWarning(repoDir, mainBranch, version, base string) string {
	if validateGitRef("milestone.base", base) != nil || validateGitRef("main branch", mainBranch) != nil {
		return ""
	}
	if milestoneBaseState(repoDir, mainBranch, base) != baseGone {
		return ""
	}
	return "base " + quoteName(base) + " no longer exists on origin — re-point it with `dross milestone set " +
		version + " milestone.base " + mainBranch + "`"
}

// roadmapDivergence compares this branch's roadmap, mine, with the copies on
// milestone/<version> (local, then last-fetched origin) and on every
// unfinished local phase branch, one line per copy that lists a different set
// of phases (locked roadmap_divergence_scope). Order alone is never a
// divergence.
//
// Two copies are left out of the comparison: the branch HEAD is on, whose
// committed copy differs from the work tree only by an edit not yet
// committed, and a finished phase branch, which keeps whatever roadmap it had
// when it merged. On phase/x, x missing from milestone/<version> is not
// reported: a phase sits on its own branch's roadmap until it merges. Another
// phase branch lacking x is reported like any other difference. origin's copy is left out when
// it differs exactly as the local branch's does, so one stale roadmap on both
// reads as one line, not two.
//
// A copy that is absent or unreadable says nothing either way and is skipped.
func roadmapDivergence(root, repoDir, mainBranch, version string, mine []string) []string {
	// Detached, or no git: no branch of HEAD's to leave out.
	head, _ := gitrun.Trim(repoDir, "symbolic-ref", "--short", "HEAD")
	ownPhase := ""
	if id, ok := strings.CutPrefix(head, "phase/"); ok {
		ownPhase = id
	}
	// exemptOwn: only the milestone branch may lack this branch's own phase
	// without a warning — an off-roadmap phase sits only on its own branch
	// until it merges. Another phase branch lacking it is real divergence.
	diff := func(ref string, exemptOwn bool) (milestone.RoadmapDiff, bool) {
		r := roadmapAt(repoDir, ref, version)
		if r.State != roadmapPresent {
			return milestone.RoadmapDiff{}, false
		}
		d := milestone.DiffRoadmap(mine, r.Phases)
		if exemptOwn && ownPhase != "" {
			d.OnlyMine = without(d.OnlyMine, ownPhase)
		}
		return d, true
	}

	var out []string
	msBranch := "milestone/" + version
	var local *milestone.RoadmapDiff
	for _, ref := range milestoneBranchRefs(repoDir, version) {
		name, isLocal := strings.CutPrefix(ref, "refs/heads/")
		if isLocal && name == head {
			continue
		}
		if !isLocal {
			name = "origin/" + msBranch
		}
		d, ok := diff(ref, true)
		if !ok {
			continue
		}
		if isLocal {
			local = &d
		} else if local != nil && sameRoadmapDiff(*local, d) {
			continue
		}
		if line := divergenceLine(name, d); line != "" {
			out = append(out, line)
		}
	}
	for _, id := range unfinishedPhaseBranches(root, repoDir, mainBranch) {
		branch := "phase/" + id
		if branch == head {
			continue
		}
		if d, ok := diff("refs/heads/"+branch, false); ok {
			if line := divergenceLine(branch, d); line != "" {
				out = append(out, line)
			}
		}
	}
	return out
}

// unfinishedPhaseBranches lists, in refname order, the local phase/<id>
// branches whose roadmap copy is still live: no copy of the phase's record
// says complete, and its PR has not merged as of the last fetch. A shipped
// phase whose PR is still open counts; so does one whose merge git cannot
// settle, since nothing confirmed it finished. A phase whose record cannot be
// read is left out: it may be finished, and an old copy is not worth a guess.
func unfinishedPhaseBranches(root, repoDir, mainBranch string) []string {
	listed, err := gitrun.Trim(repoDir, gitRefArgs("for-each-ref", []string{"--format=%(refname)"}, "refs/heads/phase/")...)
	if err != nil || listed == "" {
		return nil
	}
	var out []string
	for _, ref := range strings.Split(listed, "\n") {
		id, ok := strings.CutPrefix(ref, "refs/heads/phase/")
		if !ok || id == "" || strings.Contains(id, "/") {
			continue
		}
		rec, ok := lookupPhaseRecord(root, repoDir, id, mainBranch)
		if !ok || rec.complete {
			continue
		}
		if recordMergeState(repoDir, id, rec.pr, rec.base, mainBranch) == mergeMerged {
			continue
		}
		out = append(out, id)
	}
	return out
}

// divergenceLine words one copy's difference from this branch's roadmap: what
// the other branch lists that this one lacks, then what it lacks that this one
// lists. "" when the sets agree.
func divergenceLine(branch string, d milestone.RoadmapDiff) string {
	if d.Empty() {
		return ""
	}
	var parts []string
	if len(d.OnlyOther) > 0 {
		parts = append(parts, "lists "+quoteNames(d.OnlyOther)+", which this branch's copy lacks")
	}
	if len(d.OnlyMine) > 0 {
		parts = append(parts, "lacks "+quoteNames(d.OnlyMine)+", which this branch's copy lists")
	}
	return "roadmap diverged — " + quoteName(branch) + " " + strings.Join(parts, ", and ")
}

// sameRoadmapDiff reports whether two copies differ from this branch's
// roadmap in exactly the same way.
func sameRoadmapDiff(a, b milestone.RoadmapDiff) bool {
	return slices.Equal(a.OnlyMine, b.OnlyMine) && slices.Equal(a.OnlyOther, b.OnlyOther)
}

// without returns list minus every s.
func without(list []string, s string) []string {
	var out []string
	for _, v := range list {
		if v != s {
			out = append(out, v)
		}
	}
	return out
}

// quoteNames is quoteName over a list, comma-joined.
func quoteNames(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = quoteName(n)
	}
	return strings.Join(q, ", ")
}

// quoteName prints a slug or branch name read off another branch as is when it
// is a plain name, and Go-quoted otherwise. A roadmap on another branch is
// whatever was committed there, and a newline or terminal escape in a slug
// must not break a warning across lines or reach the terminal raw.
func quoteName(s string) string {
	if s == "" {
		return strconv.Quote(s)
	}
	for _, r := range s {
		plain := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '-' || r == '_' || r == '.' || r == '/'
		if !plain {
			return strconv.Quote(s)
		}
	}
	return s
}
