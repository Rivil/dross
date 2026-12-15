package cmd

import (
	"github.com/Rivil/dross/internal/gitrun"
	"github.com/Rivil/dross/internal/milestone"
)

// roadmapState is what one branch can say about a milestone's roadmap.
type roadmapState int

const (
	// roadmapUnknown: git could not answer — the ref is missing or
	// unreadable, or the file on it does not decode (garbled toml, git
	// conflict markers). Never a claim about the roadmap either way.
	roadmapUnknown roadmapState = iota
	// roadmapAbsent: the ref exists and holds no toml for this milestone.
	roadmapAbsent
	// roadmapPresent: the ref holds a toml that decodes; Phases is its list.
	roadmapPresent
)

// branchRoadmap is a branch's copy of a milestone's roadmap. Phases is set
// only when State is roadmapPresent, so an absent or unreadable copy can never
// pass for a roadmap with no phases. Status is the copy's [milestone].status,
// so a reader falling back to this copy still knows a closed milestone is
// closed.
type branchRoadmap struct {
	State  roadmapState
	Phases []string
	Status string
}

// roadmapAt reads milestone version's roadmap off ref's committed tree — a
// local branch, a remote-tracking ref or a commit — without touching the work
// tree. Absent and unknown stay apart: a caller may suggest starting a fresh
// roadmap only when a branch answered that it holds none, never when git
// could not answer.
func roadmapAt(repoDir, ref, version string) branchRoadmap {
	if _, err := milestone.ContainVersion(RootDirName, version); err != nil {
		return branchRoadmap{State: roadmapUnknown}
	}
	if validateGitRef("roadmap ref", ref) != nil {
		return branchRoadmap{State: roadmapUnknown}
	}
	path := RootDirName + "/milestones/" + version + ".toml"
	listed, err := gitrun.Read(repoDir, gitRefPathArgs("ls-tree", []string{"--name-only"}, []string{ref}, path)...)
	if err != nil {
		return branchRoadmap{State: roadmapUnknown}
	}
	if listed == "" {
		return branchRoadmap{State: roadmapAbsent}
	}
	blob, err := gitrun.Raw(repoDir, gitRefArgs("show", nil, ref+":"+path)...)
	if err != nil {
		return branchRoadmap{State: roadmapUnknown}
	}
	m, err := milestone.Decode([]byte(blob))
	if err != nil {
		return branchRoadmap{State: roadmapUnknown}
	}
	phases := m.Phases
	if phases == nil {
		phases = []string{}
	}
	return branchRoadmap{State: roadmapPresent, Phases: phases, Status: m.Milestone.Status}
}
