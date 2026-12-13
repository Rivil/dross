package cmd

// Roadmap reconcile on `dross phase complete` (status-truth c-12).
//
// A phase squash-merged into milestone/<version> carries whatever copy of the
// milestone toml the merge resolved to. When the milestone and the phase both
// edited its `phases` array since they forked, that resolution can drop one
// side's entry: e884881 is the incident, where a squash carried the phase
// branch's older array and silently took an in-flight phase off its own
// milestone. Complete is the first command to run on the base after the
// landing, so it puts back what either side added and the landing lost, and
// keeps out what either side removed.
//
// The merge is status-truth's hybrid (milestone.Side): the milestone side's
// removals are judged against the merge-base just before the landing, the
// phase side's against the recorded fork point. Known limit, accepted at plan
// time: a phase the milestone added, that a sync carried into the phase
// branch, and that the phase branch then deliberately deleted comes back —
// it looks the same as one lost in a sync's conflict.

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/gitrun"
	"github.com/Rivil/dross/internal/milestone"
)

// landingCapture is what complete records about a phase landing on a
// milestone branch while it still sits on the phase branch: after the switch
// the phase's record and its tip are no longer in the working tree, and after
// --recover the local base tip has been reset away.
type landingCapture struct {
	// branch and version are the milestone branch and its version; both are
	// empty when the base is not a milestone branch, which turns the whole
	// reconcile into a no-op.
	branch, version string
	fork            string // the phase's recorded fork point
	phaseTip        string // phase/<id>'s tip, local or origin's copy
	localTip        string // the local base branch's tip before the switch
	originTip       string // origin/<base>'s tip before the switch
	// reason, when set, is why a capture came up empty; the reconcile then
	// reports the roadmap not checked instead of guessing.
	reason string
}

// captureLanding reads everything the reconcile needs from before the switch.
// It never fails: a value it cannot read is left empty or recorded in reason,
// and the reconcile after the landing turns that into "not checked".
func captureLanding(repoDir, root, phaseID, base, phaseTip string) landingCapture {
	version, ok := strings.CutPrefix(base, "milestone/")
	if !ok || version == "" {
		return landingCapture{}
	}
	c := landingCapture{branch: base, version: version, phaseTip: phaseTip}
	if c.phaseTip == "" {
		c.phaseTip = revParseCommit(repoDir, "refs/remotes/origin/phase/"+phaseID)
	}
	c.localTip = revParseCommit(repoDir, "refs/heads/"+base)
	c.originTip = revParseCommit(repoDir, "refs/remotes/origin/"+base)
	// NoCache: the cached form writes the resolved fork point into the
	// phase's changes.json, a write this read has no business making.
	if fork, err := phaseForkPointNoCache(repoDir, root, phaseID); err == nil && fork != "" {
		c.fork = fork
	} else {
		c.reason = "the phase's fork point can't be resolved"
	}
	return c
}

// revParseCommit resolves ref to a commit sha, or "" when it names none.
func revParseCommit(repoDir, ref string) string {
	sha, err := gitrun.Trim(repoDir, gitRefArgs("rev-parse", []string{"--verify", "--quiet"}, ref+"^{commit}")...)
	if err != nil {
		return ""
	}
	return sha
}

// roadmapOutcome is what the reconcile did, for complete to narrate.
type roadmapOutcome struct {
	// notChecked, when set, is why the roadmap was left as it landed.
	notChecked string
	// changed: the milestone toml was rewritten. Added and removed are
	// against what the base held; neither set means only the order moved.
	changed        bool
	added, removed []string
}

// landingRoadmaps are the phase lists one reconcile reads. Each is a roadmap
// as some commit holds it; the bases (Fork, MergeBase, LocalBase) read empty
// when that commit predates the milestone's toml, every other list is one a
// branch actually holds.
type landingRoadmaps struct {
	Fork, PhaseTip        []string // the phase side: its fork point and its tip
	MergeBase, PreLanding []string // the milestone side: its merge-base with the phase tip, and the commit before the landing
	Landed, Current       []string // the landing commit, and the base tip being written
	// HasLocal: a local base tip the current one does not contain, which
	// --recover is about to reset away; LocalBase is its merge-base with
	// the current tip.
	HasLocal         bool
	LocalBase, Local []string
}

// reconcileLandingRoadmap is the pure core: what the landing should have
// produced, then the base's own changes since the landing folded over it,
// then a diverged local base's own changes folded over that. Each fold judges
// both of its sides against the same commit, so an entry either side removed
// since then stays out and one either side added stays in.
func reconcileLandingRoadmap(r landingRoadmaps) []string {
	should := milestone.MergeRoadmap(
		milestone.Side{Base: r.MergeBase, Phases: r.PreLanding},
		milestone.Side{Base: r.Fork, Phases: r.PhaseTip},
	)
	out := milestone.MergeRoadmap(
		milestone.Side{Base: r.Landed, Phases: r.Current},
		milestone.Side{Base: r.Landed, Phases: should},
	)
	if r.HasLocal {
		out = milestone.MergeRoadmap(
			milestone.Side{Base: r.LocalBase, Phases: out},
			milestone.Side{Base: r.LocalBase, Phases: r.Local},
		)
	}
	return out
}

// errRoadmapUnreadable is a roadmap read git could not answer, or a side with
// no roadmap at all; either one leaves the reconcile changing nothing.
var errRoadmapUnreadable = errors.New("roadmap unreadable")

// reconcileLandedRoadmap runs after the fast-forward or the recovery and
// before the completion commit, so a rewrite rides that commit and its
// publish route. It writes the milestone toml only when the reconciled list
// differs from the base's, and then sets only `phases`: every other field is
// the base's own. recovered says the work tree was just restored from the
// phase tip, so the copy to edit is origin/<base>'s, captured before the
// reset, not the phase branch's.
func reconcileLandedRoadmap(repoDir, root, phaseID string, c landingCapture, recovered bool) roadmapOutcome {
	if c.version == "" {
		return roadmapOutcome{}
	}
	target := revParseCommit(repoDir, "HEAD")
	// kept is what a recovery that could not put the base's copy back owes
	// the narration: the work tree still holds the phase branch's toml.
	kept := ""
	if recovered {
		target = c.originTip
		kept = ", so the work tree keeps phase/" + phaseID + "'s copy of the milestone"
	}
	if target == "" {
		return roadmapOutcome{notChecked: c.branch + "'s tip can't be read" + kept}
	}
	cur := roadmapAt(repoDir, target, c.version)
	switch cur.State {
	case roadmapAbsent:
		// No roadmap on the base at all: nothing a landing could have lost.
		return roadmapOutcome{}
	case roadmapUnknown:
		return roadmapOutcome{notChecked: c.branch + "'s roadmap can't be read" + kept}
	}

	rel := filepath.ToSlash(filepath.Join(RootDirName, "milestones", c.version+".toml"))
	if recovered {
		// Recovery restored .dross/ from the phase tip, which put the phase
		// branch's copy over the milestone's title, base, scope and acks.
		// The base's own copy comes back first, before any reason to leave
		// the phases alone, so "left as they landed" is true of the whole
		// file; only its phases move below.
		if err := gitrun.Run(repoDir, gitRefPathArgs("checkout", nil, []string{target}, rel)...); err != nil {
			return roadmapOutcome{notChecked: "origin's copy of the roadmap can't be restored" + kept}
		}
	}
	if c.reason != "" {
		return roadmapOutcome{notChecked: c.reason}
	}
	if c.phaseTip == "" {
		return roadmapOutcome{notChecked: "phase/" + phaseID + " is gone, so what it added can't be read"}
	}

	in, why := readLandingRoadmaps(repoDir, root, phaseID, c, target)
	if why != "" {
		return roadmapOutcome{notChecked: why}
	}
	in.Current = cur.Phases
	want := reconcileLandingRoadmap(in)

	if slices.Equal(want, cur.Phases) {
		return roadmapOutcome{}
	}
	path := listedMilestonePath(root, c.version)
	if path == "" {
		return roadmapOutcome{notChecked: c.branch + "'s roadmap is not in the work tree"}
	}
	m, err := milestone.Load(path)
	if err != nil {
		return roadmapOutcome{notChecked: c.branch + "'s roadmap can't be read"}
	}
	m.Phases = want
	if err := m.Save(path); err != nil {
		return roadmapOutcome{notChecked: "the reconciled roadmap can't be written"}
	}
	d := milestone.DiffRoadmap(want, cur.Phases)
	return roadmapOutcome{changed: true, added: d.OnlyMine, removed: d.OnlyOther}
}

// listedMilestonePath is the work tree's toml for version, or "" when
// milestones/ lists none. The file to rewrite is named by the version the
// directory lists, never by the one cut out of the recorded base: that base is
// a ref read back from a hand-editable changes.json, and only a toml already
// under milestones/ is one complete may rewrite.
func listedMilestonePath(root, version string) string {
	listed, err := milestone.List(root)
	if err != nil {
		return ""
	}
	for _, v := range listed {
		if v == version {
			return milestone.FilePath(root, v)
		}
	}
	return ""
}

// readLandingRoadmaps finds the landing and reads every list the merge
// needs. A non-empty second return is why it could not, phrased for the
// "not checked" line.
func readLandingRoadmaps(repoDir, root, phaseID string, c landingCapture, target string) (landingRoadmaps, string) {
	var in landingRoadmaps
	var err error
	if in.Fork, err = baseRoadmapAt(repoDir, c.fork, c.version); err != nil {
		return in, "the roadmap at the phase's fork point can't be read"
	}
	landing := landingCommit(repoDir, root, phaseID, c.fork, target)
	if landing == "" {
		return in, "no commit on " + c.branch + " since the fork carries the phase's record, so its landing can't be found"
	}
	pre := revParseCommit(repoDir, landing+"^1")
	if pre == "" {
		return in, "the commit before the landing can't be read"
	}
	mb, err := gitrun.Trim(repoDir, gitRefArgs("merge-base", nil, pre, c.phaseTip)...)
	if err != nil || mb == "" {
		return in, "the phase and " + c.branch + " share no merge-base"
	}
	if in.MergeBase, err = baseRoadmapAt(repoDir, mb, c.version); err != nil {
		return in, "the roadmap the phase and " + c.branch + " last shared can't be read"
	}
	if in.PreLanding, err = sideRoadmapAt(repoDir, pre, c.version); err != nil {
		return in, c.branch + "'s roadmap before the landing can't be read"
	}
	if in.PhaseTip, err = sideRoadmapAt(repoDir, c.phaseTip, c.version); err != nil {
		return in, "phase/" + phaseID + "'s roadmap can't be read"
	}
	if in.Landed, err = sideRoadmapAt(repoDir, landing, c.version); err != nil {
		return in, "the roadmap the landing carried can't be read"
	}

	if c.localTip == "" || c.localTip == target {
		return in, ""
	}
	contained, err := isAncestor(repoDir, c.localTip, target)
	if err != nil {
		return in, "local " + c.branch + " can't be compared with origin's"
	}
	if contained {
		return in, ""
	}
	lb, err := gitrun.Trim(repoDir, gitRefArgs("merge-base", nil, c.localTip, target)...)
	if err != nil || lb == "" {
		return in, "local " + c.branch + " and origin's share no merge-base"
	}
	in.HasLocal = true
	if in.LocalBase, err = baseRoadmapAt(repoDir, lb, c.version); err != nil {
		return in, "the roadmap local and origin " + c.branch + " last shared can't be read"
	}
	if in.Local, err = sideRoadmapAt(repoDir, c.localTip, c.version); err != nil {
		return in, "local " + c.branch + "'s roadmap can't be read"
	}
	return in, ""
}

// landingCommit is the first commit on target's first-parent line since the
// fork to touch the phase's changes.json — the squash (or merge) that landed
// it, since nothing but the phase's own branch writes that record before the
// landing. "" when there is none or git can't say.
func landingCommit(repoDir, root, phaseID, fork, target string) string {
	if validateGitRef("fork point", fork) != nil || validateGitRef("base tip", target) != nil {
		return ""
	}
	rel, err := filepath.Rel(repoDir, changes.FilePath(root, phaseID))
	if err != nil {
		return ""
	}
	out, err := gitrun.Read(repoDir, gitRefPathArgs("rev-list", []string{"--first-parent", "--reverse"},
		[]string{fork + ".." + target}, filepath.ToSlash(rel))...)
	if err != nil {
		return ""
	}
	//dross:taint-cleared rev-list prints one commit id per line, and first is the oldest of them
	first, _, _ := strings.Cut(out, "\n")
	return strings.TrimSpace(first)
}

// baseRoadmapAt reads a roadmap a side's changes are judged against. A commit
// from before the milestone had a toml held no phases, so absent reads empty;
// only an answer git could not give is an error.
func baseRoadmapAt(repoDir, ref, version string) ([]string, error) {
	r := roadmapAt(repoDir, ref, version)
	switch r.State {
	case roadmapPresent:
		return r.Phases, nil
	case roadmapAbsent:
		return []string{}, nil
	}
	return nil, errRoadmapUnreadable
}

// sideRoadmapAt reads one side's own roadmap. Absent is an error here: a side
// with no toml would read as one that removed every phase.
func sideRoadmapAt(repoDir, ref, version string) ([]string, error) {
	r := roadmapAt(repoDir, ref, version)
	if r.State != roadmapPresent {
		return nil, errRoadmapUnreadable
	}
	return r.Phases, nil
}

// narrateRoadmap says what the reconcile did: nothing when there was nothing
// to do, the phases it put back or kept out when it rewrote the roadmap, and
// why it did not look when it could not.
func narrateRoadmap(c landingCapture, o roadmapOutcome) {
	switch {
	case o.notChecked != "":
		Printf("roadmap: not checked — %s; %s's phases were left as they landed — compare them with `dross phase list`\n",
			o.notChecked, c.branch)
	case o.changed:
		var parts []string
		if len(o.added) > 0 {
			parts = append(parts, "added "+strings.Join(o.added, ", "))
		}
		if len(o.removed) > 0 {
			parts = append(parts, "removed "+strings.Join(o.removed, ", "))
		}
		if len(parts) == 0 {
			parts = append(parts, "reordered")
		}
		Printf("roadmap: reconciled %s after the landing — %s\n", c.branch, strings.Join(parts, "; "))
	}
}
