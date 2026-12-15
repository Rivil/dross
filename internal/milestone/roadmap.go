package milestone

import (
	"bytes"
	"errors"

	"github.com/BurntSushi/toml"
)

// ErrConflictMarkers is Decode's refusal of a toml git left mid-conflict.
var ErrConflictMarkers = errors.New("milestone toml holds git conflict markers")

// ErrNotAMilestone is Decode's refusal of a body that is not milestone toml.
var ErrNotAMilestone = errors.New("not a milestone toml")

// hasConflictMarker reports whether data holds a line git writes into a file
// it could not merge. A milestone toml holding one is a half-resolved
// conflict: whatever it decodes to is not a roadmap anyone chose.
func hasConflictMarker(data []byte) bool {
	for _, line := range bytes.Split(data, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if bytes.HasPrefix(line, []byte("<<<<<<<")) || bytes.HasPrefix(line, []byte(">>>>>>>")) ||
			bytes.Equal(line, []byte("=======")) {
			return true
		}
	}
	return false
}

// Decode parses a milestone toml from bytes — a blob read off a branch rather
// than a file in the work tree. It refuses a body carrying git conflict
// markers even where the toml grammar would let one through, so a caller can
// never mistake a half-merged file for a roadmap.
//
// Its error carries no byte of the input: those bytes are whatever the ref
// held, and a toml syntax error quotes the text it choked on, so the
// decoder's message is dropped rather than wrapped.
func Decode(data []byte) (*Milestone, error) {
	if hasConflictMarker(data) {
		return nil, ErrConflictMarkers
	}
	var m Milestone
	//dross:taint-cleared a branch's committed milestone toml decoded into typed fields — version, title, status, dates, base, scope prose and phase slugs — repository content, the bytes Load reads from the work tree; the decoder's error is dropped
	if _, err := toml.Decode(string(data), &m); err != nil {
		return nil, ErrNotAMilestone
	}
	return &m, nil
}

// RoadmapDiff is the set difference between two roadmaps, each direction kept
// apart: OnlyMine lists the slugs mine has and other lacks, OnlyOther the
// reverse. Both keep their own list's order. Order alone is never a
// difference.
type RoadmapDiff struct {
	OnlyMine  []string
	OnlyOther []string
}

// Empty reports whether the two roadmaps list the same phases.
func (d RoadmapDiff) Empty() bool { return len(d.OnlyMine) == 0 && len(d.OnlyOther) == 0 }

// DiffRoadmap compares two phase lists as sets.
func DiffRoadmap(mine, other []string) RoadmapDiff {
	return RoadmapDiff{OnlyMine: missingFrom(mine, other), OnlyOther: missingFrom(other, mine)}
}

// missingFrom lists, in from's order and once each, the slugs of from that
// set does not hold.
func missingFrom(from, set []string) []string {
	in := setOf(set)
	var out []string
	seen := map[string]bool{}
	for _, s := range from {
		if !in[s] && !seen[s] {
			out = append(out, s)
		}
		seen[s] = true
	}
	return out
}

// Side is one side of a roadmap merge: its current phase list, and the list
// its removals are judged against. A slug in Base and not in Phases is one
// this side removed; a slug in Phases and not in Base is one it added.
//
// The two sides of a phase landing take different bases (status-truth's
// hybrid merge): the milestone side is judged against the merge-base just
// before the landing, so a phase the milestone added, that a sync carried
// into the phase branch, and that the milestone then removed stays removed;
// the phase side is judged against the recorded fork point, so an entry lost
// while resolving a sync merge on the phase branch is not read as removed.
type Side struct {
	Base   []string
	Phases []string
}

// removed reports whether this side took slug out.
func (s Side) removed(slug string) bool {
	return contains(s.Base, slug) && !contains(s.Phases, slug)
}

// reordered reports whether this side changed the relative order of the
// slugs it shares with its base.
func (s Side) reordered() bool {
	in := setOf(s.Base)
	var mine []string
	for _, p := range dedupe(s.Phases) {
		if in[p] {
			mine = append(mine, p)
		}
	}
	have := setOf(mine)
	var base []string
	for _, p := range dedupe(s.Base) {
		if have[p] {
			base = append(base, p)
		}
	}
	for i := range mine {
		if mine[i] != base[i] {
			return true
		}
	}
	return false
}

// MergeRoadmap merges two roadmaps that moved apart. Every slug either side
// lists is kept unless the other side removed it, so both sides' additions
// survive and neither side's removal or rename is undone by the other's stale
// copy. Each slug appears once.
//
// Order: the result follows ours, unless only theirs reordered the phases it
// shares with its base, in which case it follows theirs. Each slug only the
// other side lists is placed just before the next slug that follows it on its
// own side and is already placed — so an insert between a and b lands between
// a and b — or at the tail when nothing after it is.
func MergeRoadmap(ours, theirs Side) []string {
	keep := func(slug string) bool {
		inOurs, inTheirs := contains(ours.Phases, slug), contains(theirs.Phases, slug)
		switch {
		case inOurs && inTheirs:
			return true
		case inOurs:
			return !theirs.removed(slug)
		default:
			return !ours.removed(slug)
		}
	}

	primary, secondary := ours.Phases, theirs.Phases
	if !ours.reordered() && theirs.reordered() {
		primary, secondary = theirs.Phases, ours.Phases
	}

	var out []string
	placed := map[string]bool{}
	for _, s := range primary {
		if !placed[s] && keep(s) {
			out = append(out, s)
			placed[s] = true
		}
	}
	sec := dedupe(secondary)
	for i := len(sec) - 1; i >= 0; i-- {
		s := sec[i]
		if placed[s] || !keep(s) {
			continue
		}
		at := len(out)
		for _, next := range sec[i+1:] {
			if placed[next] {
				at = indexOf(out, next)
				break
			}
		}
		out = append(out[:at], append([]string{s}, out[at:]...)...)
		placed[s] = true
	}
	return out
}

func setOf(list []string) map[string]bool {
	m := make(map[string]bool, len(list))
	for _, s := range list {
		m[s] = true
	}
	return m
}

func contains(list []string, s string) bool { return indexOf(list, s) >= 0 }

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range list {
		if !seen[s] {
			out = append(out, s)
			seen[s] = true
		}
	}
	return out
}
