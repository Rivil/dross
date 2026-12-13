package cmd

import (
	"fmt"
	"strings"

	"github.com/Rivil/dross/internal/gitrun"
)

// This file holds the one rule for whether a milestone's recorded base branch
// still exists, and the check `milestone set milestone.base` runs before it
// re-points one. `milestone complete` picks its PR target by the rule, and
// status and `milestone show` warn by it (locked dead_base_rule): two rules
// would let the warning and the close-out disagree about the same branch.

// baseState is what the recorded base's refs say about it.
type baseState int

const (
	// baseUnknown: git could not settle it — no origin, no origin/<main>, a
	// fetch refspec that never tracks the base, or a probe that failed. It is
	// never read as gone: a warning has to be one git confirmed.
	baseUnknown baseState = iota
	// basePresent: origin/<base> resolves, or there is no base beyond main.
	basePresent
	// baseGone: origin is configured and tracks the branch, yet carries none.
	baseGone
)

func (s baseState) String() string {
	switch s {
	case basePresent:
		return "present"
	case baseGone:
		return "gone"
	}
	return "unknown"
}

// milestoneBaseState classifies base from this repo's refs alone — no fetch,
// so it costs status nothing and answers from the last-fetched view of origin.
// `milestone complete` calls it after its own fetch.
//
// Present is exactly what milestonePRBase has always tested, a resolving
// refs/remotes/origin/<base>, so the PR target is unchanged. A missing ref only
// counts as gone when the absence is evidence: an origin to be missing from,
// an origin/<main> showing its refs were fetched at all, and a fetch refspec
// that would have brought the branch in. Without all three it is unknown.
//
// No recorded base, or main itself, is present without a probe: either reads
// as the main branch, which is never a dead base.
func milestoneBaseState(repoDir, mainBranch, base string) baseState {
	if base == "" || base == mainBranch {
		return basePresent
	}
	switch refProbe(repoDir, "refs/remotes/origin/"+base) {
	case 0:
		return basePresent
	case 1:
	default:
		return baseUnknown
	}
	if gitrun.ExitCode(gitrun.Quiet(repoDir, "config", "--get", "remote.origin.url")) != 0 {
		return baseUnknown
	}
	if refProbe(repoDir, "refs/remotes/origin/"+mainBranch) != 0 {
		return baseUnknown
	}
	if !originFetchTracks(repoDir, base) {
		return baseUnknown
	}
	return baseGone
}

// refProbe is `rev-parse --verify --quiet ref`'s exit status, the same argv
// gitRefExists runs: 0 resolves, 1 does not, anything else is no answer.
func refProbe(repoDir, ref string) int {
	return gitrun.ExitCode(gitrun.Quiet(repoDir, gitRefArgs("rev-parse", []string{"--verify", "--quiet"}, ref)...))
}

// originFetchTracks reports whether origin's configured fetch refspecs map
// refs/heads/<base> to refs/remotes/origin/<base>. A single-branch clone, or a
// negative refspec naming the branch, never fetches it, so its absence there
// says nothing about origin. An unreadable config reads as not tracked.
func originFetchTracks(repoDir, base string) bool {
	out, err := gitrun.Read(repoDir, "config", "--get-all", "remote.origin.fetch")
	if err != nil {
		return false
	}
	src, dst := "refs/heads/"+base, "refs/remotes/origin/"+base
	tracked := false
	for _, spec := range strings.Split(out, "\n") {
		spec = strings.TrimSpace(spec)
		if neg, ok := strings.CutPrefix(spec, "^"); ok {
			if _, hit := refspecMatch(neg, src); hit {
				return false
			}
			continue
		}
		from, to, ok := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
		if !ok || to == "" {
			continue
		}
		if capture, hit := refspecMatch(from, src); hit {
			if strings.Contains(from, "*") {
				to = strings.Replace(to, "*", capture, 1)
			}
			if to == dst {
				tracked = true
			}
		}
	}
	return tracked
}

// refspecMatch matches ref against one side of a refspec: exact, or a pattern
// with a single `*`, whose match it returns.
func refspecMatch(pattern, ref string) (string, bool) {
	pre, post, glob := strings.Cut(pattern, "*")
	if !glob {
		return "", pattern == ref
	}
	if len(ref) < len(pre)+len(post) || !strings.HasPrefix(ref, pre) || !strings.HasSuffix(ref, post) {
		return "", false
	}
	return ref[len(pre) : len(ref)-len(post)], true
}

// validateMilestoneBase refuses any base close-out could not target, before
// `milestone set` writes it. version is the milestone file's own version, not
// its toml's version field, which is hand-settable and can name another
// milestone.
//
// Accepted: a branch on origin (by its last-fetched ref), or a local branch
// when the repo has no origin. Refused: a malformed name, the milestone's own
// branch, a branch that exists nowhere (tags and commits included — a base is a
// branch), and a local-only branch in a repo with an origin, which close-out
// would silently drop for main. A probe git cannot answer refuses too: nothing
// is written that was not checked. So an accepted base reads as present or,
// with no origin, unknown — never gone.
func validateMilestoneBase(repoDir, version, base string) error {
	if err := validateGitRef("milestone.base", base); err != nil {
		return err
	}
	if own := "milestone/" + version; base == own {
		return fmt.Errorf("milestone.base %s is milestone %s's own branch — a milestone cannot be based on itself", base, version)
	}
	couldNot := func(err error) error {
		return fmt.Errorf("milestone.base %s: could not check the branch with git (%w); nothing written", base, err)
	}

	// A symbolic ref names whatever branch it points at today, never one
	// branch close-out can target: origin/HEAD resolves in any clone, so
	// `HEAD` would otherwise pass as a base on origin.
	for _, ref := range []string{"refs/remotes/origin/" + base, "refs/heads/" + base} {
		err := gitrun.Quiet(repoDir, gitRefArgs("symbolic-ref", []string{"--quiet"}, ref)...)
		switch gitrun.ExitCode(err) {
		case 0:
			return fmt.Errorf("milestone.base %s is a symbolic ref (%s), not a branch close-out can target; name the branch it points at", base, ref)
		case 1:
		default:
			return couldNot(err)
		}
	}

	err := gitrun.Quiet(repoDir, gitRefArgs("rev-parse", []string{"--verify", "--quiet"}, "refs/remotes/origin/"+base)...)
	switch gitrun.ExitCode(err) {
	case 0:
		return nil
	case 1:
	default:
		return couldNot(err)
	}

	originErr := gitrun.Quiet(repoDir, "config", "--get", "remote.origin.url")
	hasOrigin := gitrun.ExitCode(originErr)
	if hasOrigin != 0 && hasOrigin != 1 {
		return couldNot(originErr)
	}
	err = gitrun.Quiet(repoDir, gitRefArgs("rev-parse", []string{"--verify", "--quiet"}, "refs/heads/"+base)...)
	switch gitrun.ExitCode(err) {
	case 0:
		if hasOrigin == 0 {
			return fmt.Errorf("milestone.base %s exists only locally; close-out targets origin, so push it first (`git push -u origin %s`) and re-run", base, base)
		}
		return nil
	case 1:
		return fmt.Errorf("milestone.base %s: no such branch on origin or locally (a base is a branch name, not a tag or commit)", base)
	}
	return couldNot(err)
}
