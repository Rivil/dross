package cmd

import (
	"errors"
	"io/fs"
	"strconv"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/milestone"
	"github.com/Rivil/dross/internal/phase"
)

// milestoneStep is the milestone's own next step, for a session with no
// current phase: the command to run and why. status's `phase:` line shows the
// command alone; the next: line shows both.
type milestoneStep struct {
	cmd string
	why string
}

// String is the step as the next: line prints it.
func (s milestoneStep) String() string { return s.cmd + " — " + s.why }

// milestoneNext names what the milestone needs next when no phase is current.
// It replaces the `/dross-spec --new` both status surfaces used to print
// whatever the roadmap said, which sent a user with unfinished roadmap phases
// off to invent a new one, and a user with every phase done anywhere but the
// close-out.
//
// The roadmap is this branch's copy of the milestone toml, else the copy on
// milestone/<version> (local, then origin): a phase branch cut before the
// milestone was scoped, or a fresh checkout of main, holds none of its own. In
// roadmap order, the first phase that is not done is named. With none left, a
// phase that only shipped is named before the close-out, since closing a
// milestone over an open PR closes it over unmerged work.
//
// `/dross-spec --new` is the answer only when no copy anywhere lists a phase.
// A copy that exists but cannot be read is named instead, never taken for an
// empty roadmap: suggesting a fresh phase over a roadmap nobody could read is
// the guess this exists to stop. It reads and never fails; status and reentry
// are hook targets.
func milestoneNext(root, repoDir, version string) milestoneStep {
	// The milestone branch's copies are found once: every slug's record is
	// looked for on the same refs.
	refs := milestoneBranchRefs(repoDir, version)
	m, step, ok := milestoneRoadmap(root, repoDir, version, refs)
	if !ok {
		return step
	}
	if m.Milestone.Status == "complete" {
		return milestoneStep{"/dross-milestone", version + " is already closed; scope the next milestone"}
	}
	if len(m.Phases) == 0 {
		return milestoneStep{"/dross-spec --new \"<title>\"", "the " + version + " roadmap lists no phases yet; clarify the first one"}
	}
	mainBranch := mainBranchName(root)
	var shipped *roadmapPhase
	for _, slug := range m.Phases {
		p := roadmapPhaseState(root, repoDir, slug, refs)
		if !p.done {
			return milestoneStep{"/dross-spec " + slug, "the next unfinished phase on the " + version + " roadmap"}
		}
		if !p.complete && shipped == nil {
			shipped = &p
		}
	}
	if shipped != nil {
		return shippedStep(repoDir, *shipped, mainBranch)
	}
	return milestoneStep{"`dross milestone complete " + version + "`", "every phase on the " + version + " roadmap is done; close the milestone"}
}

// milestoneRoadmap finds the roadmap milestoneNext reads. ok is false when the
// answer is already known without one: step is then the unreadable copy to
// fix, or `/dross-spec --new` when no branch holds a copy at all.
func milestoneRoadmap(root, repoDir, version string, refs []string) (*milestone.Milestone, milestoneStep, bool) {
	rel := RootDirName + "/milestones/" + version + ".toml"
	m, err := milestone.Load(milestone.FilePath(root, version))
	if err == nil {
		return m, milestoneStep{}, true
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, milestoneStep{"fix " + rel, "it does not parse, so the roadmap's next phase cannot be read"}, false
	}
	unreadable := ""
	for _, ref := range refs {
		r := roadmapAt(repoDir, ref, version)
		switch r.State {
		case roadmapPresent:
			// The copy's status rides along: a milestone closed on its own
			// branch must not read as open here and be closed again.
			return &milestone.Milestone{Phases: r.Phases, Milestone: milestone.Meta{Status: r.Status}}, milestoneStep{}, true
		case roadmapAbsent:
			// This ref holds no copy; try the next.
		case roadmapUnknown:
			if unreadable == "" {
				unreadable = ref
			}
		}
	}
	if unreadable != "" {
		return nil, milestoneStep{"fix " + rel + " on " + unreadable, "it cannot be read there, and this branch has no copy of the roadmap"}, false
	}
	return nil, milestoneStep{"/dross-spec --new \"<title>\"", "no branch holds a " + version + " roadmap yet; clarify the first phase"}, false
}

// milestoneBranchRefs lists the copies of milestone/<version> that exist: the local
// branch, then the last-fetched origin one. A ref git does not report is left
// out rather than read as unknown, so a repo that never cut the branch — or
// has no git at all — reads as holding no roadmap there.
func milestoneBranchRefs(repoDir, version string) []string {
	branch := "milestone/" + version
	if validateGitRef("milestone branch", branch) != nil {
		return nil
	}
	var out []string
	for _, ref := range []string{"refs/heads/" + branch, "refs/remotes/origin/" + branch} {
		if gitRefExists(repoDir, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// roadmapPhase is what milestoneNext knows about one roadmap slug.
type roadmapPhase struct {
	slug string
	// done: a record says shipped or complete — phase.Done's test.
	done bool
	// complete: a record says complete.
	complete bool
	// pr and base: the first PR number and base any copy of the record holds.
	pr   int
	base string
}

// roadmapPhaseState reads slug's record from this branch, then from refs —
// milestone/<version>'s copies, local then origin — then from phase/<slug>: on
// main a phase merged into the milestone branch has no directory yet, and on
// phase/y the copy of x's record may predate x's completion. A completion on any copy wins, as in
// lookupPhaseRecord. A copy that cannot be read adds nothing, so a slug
// nothing can vouch for stays unfinished — phase.Done's rule for a listed slug
// with no directory.
func roadmapPhaseState(root, repoDir, slug string, refs []string) roadmapPhase {
	p := roadmapPhase{slug: slug}
	take := func(ch *changes.Changes) {
		if ch == nil {
			return
		}
		switch ch.Status {
		case changes.StatusComplete:
			p.done, p.complete = true, true
		case changes.StatusShipped:
			p.done = true
		}
		if p.pr == 0 {
			p.pr = ch.PR
		}
		if p.base == "" {
			//dross:taint-cleared the recorded base branch read out of a committed changes.json; it reaches git only after validateGitRef in shippedStep, and nothing else from the record is kept but a PR number and a status test
			p.base = ch.Base
		}
	}
	if _, err := phase.ContainID(root, slug); err != nil {
		return p
	}
	if phase.DirExists(root, slug) {
		if ch, err := changes.Load(changes.FilePath(root, slug), slug); err == nil {
			take(ch)
		}
	}
	if p.complete {
		return p
	}
	// The phase's own branch comes last: until its PR merges, a shipped
	// phase's record is there and nowhere else, and reading it as unfinished
	// would send the user to re-spec work that is waiting on a merge.
	sources := refs
	if validateGitRef("phase branch", "phase/"+slug) == nil {
		sources = append(append([]string(nil), refs...), "refs/heads/phase/"+slug)
	}
	for _, ref := range sources {
		if ch, ok := refPhaseRecord(repoDir, ref, slug); ok {
			take(ch)
		}
		if p.complete {
			break
		}
	}
	return p
}

// shippedStep names the step for a phase that shipped and never completed,
// once every other phase is done. A merge the local refs confirm gets the
// completion itself, as waitingPhases would name it; anything else — open, or
// unknown because the branch or base is not here — gets the merge first, which
// is harmless advice if the PR has in fact landed since the last fetch. The
// line never says the PR is unmerged: unknown is not open.
func shippedStep(repoDir string, p roadmapPhase, mainBranch string) milestoneStep {
	pr := "its PR"
	if p.pr != 0 {
		pr = "PR #" + strconv.Itoa(p.pr)
	}
	if p.pr != 0 && validateGitRef("phase branch", "phase/"+p.slug) == nil &&
		(p.base == "" || validateGitRef("recorded base", p.base) == nil) &&
		recordMergeState(repoDir, p.slug, p.pr, p.base, mainBranch) == mergeMerged {
		return milestoneStep{"`dross phase complete " + p.slug + "`", pr + " for " + p.slug + " is merged; this writes the completion record before the close-out"}
	}
	return milestoneStep{"merge " + pr + " for " + p.slug + ", then `dross phase complete " + p.slug + "`", "it shipped and has no completion record, and the close-out waits on it"}
}
