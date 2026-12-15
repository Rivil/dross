package cmd

import (
	"path/filepath"
	"reflect"
	"testing"
)

// roadmapRepo builds a repo whose branches each hold a different copy of
// .dross/milestones/v1.2.toml: main holds none, and every other branch
// commits its own body.
func roadmapRepo(t *testing.T, bodies map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	gitInit(t, dir, "https://example.invalid/r.git")
	mustWrite(t, filepath.Join(dir, "README"), "x\n")
	mustGit(t, dir, "add", "README")
	mustGit(t, dir, "commit", "-q", "-m", "init")
	for branch, body := range bodies {
		mustGit(t, dir, "checkout", "-q", "-b", branch, "main")
		mustWrite(t, filepath.Join(dir, ".dross/milestones/v1.2.toml"), body)
		mustGit(t, dir, "add", ".dross/milestones/v1.2.toml")
		mustGit(t, dir, "commit", "-q", "-m", "roadmap on "+branch)
	}
	mustGit(t, dir, "checkout", "-q", "main")
	return dir
}

func TestRoadmapAtReadsBranchCopies(t *testing.T) {
	dir := roadmapRepo(t, map[string]string{
		"milestone/v1.2": "phases = [\"a\", \"b\"]\n\n[milestone]\n  version = \"v1.2\"\n",
		"empty":          "phases = []\n\n[milestone]\n  version = \"v1.2\"\n",
		"garbled":        "phases = [\"a\"\n",
		"conflicted":     "phases = [\n<<<<<<< HEAD\n  \"a\",\n=======\n  \"x\",\n>>>>>>> phase/x\n]\n",
		"closed":         "phases = [\"a\"]\n\n[milestone]\n  version = \"v1.2\"\n  status = \"complete\"\n",
	})

	for _, tc := range []struct {
		name, ref string
		state     roadmapState
		phases    []string
	}{
		{"branch copy", "milestone/v1.2", roadmapPresent, []string{"a", "b"}},
		{"full ref name", "refs/heads/milestone/v1.2", roadmapPresent, []string{"a", "b"}},
		{"an empty roadmap is still present", "empty", roadmapPresent, []string{}},
		{"ref without the file", "main", roadmapAbsent, nil},
		{"missing ref", "milestone/v9.9", roadmapUnknown, nil},
		{"garbled toml", "garbled", roadmapUnknown, nil},
		{"conflict markers", "conflicted", roadmapUnknown, nil},
		{"option-shaped ref", "--output=x", roadmapUnknown, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := roadmapAt(dir, tc.ref, "v1.2")
			if got.State != tc.state {
				t.Fatalf("roadmapAt(%q).State = %v, want %v", tc.ref, got.State, tc.state)
			}
			if !reflect.DeepEqual(got.Phases, tc.phases) {
				t.Fatalf("roadmapAt(%q).Phases = %#v, want %#v", tc.ref, got.Phases, tc.phases)
			}
			// Neither absent nor unknown may ever read as an empty roadmap.
			if tc.state != roadmapPresent && got.Phases != nil {
				t.Fatalf("a %v read carries a roadmap %#v", tc.state, got.Phases)
			}
		})
	}

	if got := roadmapAt(dir, "milestone/v1.2", "v1.2"); got.Status != "" {
		t.Errorf("a copy with no status read Status %q, want empty", got.Status)
	}
	if got := roadmapAt(dir, "closed", "v1.2"); got.State != roadmapPresent || got.Status != "complete" {
		t.Errorf("a closed copy read %v/%q, want present/complete", got.State, got.Status)
	}

	if got := roadmapAt(dir, "milestone/v1.2", "../escape"); got.State != roadmapUnknown {
		t.Errorf("an escaping version read %v, want unknown", got.State)
	}
	if got := roadmapAt(filepath.Join(dir, "no-such-dir"), "milestone/v1.2", "v1.2"); got.State != roadmapUnknown {
		t.Errorf("a repo git cannot open read %v, want unknown", got.State)
	}
}
