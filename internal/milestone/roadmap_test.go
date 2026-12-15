package milestone

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// same builds the Side pair for a merge with one common base.
func same(base, ours, theirs []string) (Side, Side) {
	return Side{Base: base, Phases: ours}, Side{Base: base, Phases: theirs}
}

func l(s ...string) []string { return s }

func TestMergeRoadmapKeepsBothSidesAdditions(t *testing.T) {
	got := MergeRoadmap(same(l("a"), l("a", "m"), l("a", "p")))
	if want := l("a", "m", "p"); !reflect.DeepEqual(got, want) {
		t.Fatalf("merge = %v, want %v", got, want)
	}
}

func TestMergeRoadmapDoesNotRevive(t *testing.T) {
	base := l("a", "b", "c")
	for _, tc := range []struct {
		name         string
		ours, theirs []string
	}{
		{"ours removed b", l("a", "c"), l("a", "b", "c")},
		{"theirs removed b", l("a", "b", "c"), l("a", "c")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := MergeRoadmap(same(base, tc.ours, tc.theirs))
			if want := l("a", "c"); !reflect.DeepEqual(got, want) {
				t.Fatalf("merge = %v, want %v (a removal must not be undone by the other side's stale copy)", got, want)
			}
		})
	}
}

func TestMergeRoadmapRenameTakesTheSlot(t *testing.T) {
	got := MergeRoadmap(same(l("a", "b"), l("a", "b2"), l("a", "b", "p")))
	if want := l("a", "b2", "p"); !reflect.DeepEqual(got, want) {
		t.Fatalf("merge = %v, want %v", got, want)
	}
}

func TestMergeRoadmapInsertKeepsItsSlot(t *testing.T) {
	for _, tc := range []struct {
		name               string
		base, ours, theirs []string
		want               []string
	}{
		{"theirs inserts", l("a", "b"), l("a", "b"), l("a", "p", "b"), l("a", "p", "b")},
		{"ours inserts", l("a", "b"), l("a", "p", "b"), l("a", "b"), l("a", "p", "b")},
		{"both insert in different gaps", l("a", "b", "c"), l("a", "m", "b", "c"), l("a", "b", "p", "c"), l("a", "m", "b", "p", "c")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := MergeRoadmap(same(tc.base, tc.ours, tc.theirs))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("merge = %v, want %v (an insert lands in its gap, not at the tail)", got, tc.want)
			}
		})
	}
}

func TestMergeRoadmapOneSidedReorderSurvives(t *testing.T) {
	base := l("a", "b", "c")
	for _, tc := range []struct {
		name         string
		ours, theirs []string
		want         []string
	}{
		{"theirs reordered", l("a", "b", "c"), l("c", "a", "b"), l("c", "a", "b")},
		{"ours reordered", l("b", "a", "c"), l("a", "b", "c"), l("b", "a", "c")},
		{"theirs reordered, ours added", l("a", "b", "c", "m"), l("c", "a", "b"), l("c", "a", "b", "m")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := MergeRoadmap(same(base, tc.ours, tc.theirs))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("merge = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestMergeRoadmapHybridBases: the milestone (ours) added m, a sync carried m
// into the phase branch, and the milestone then removed or renamed it. Judged
// against the merge-base just before landing (which holds m), the milestone's
// removal stands. A merge that judged both sides against the recorded fork
// point alone (which predates m) would read m as the phase branch's addition
// and bring it back.
func TestMergeRoadmapHybridBases(t *testing.T) {
	fork := l("a")
	synced := l("a", "m")
	for _, tc := range []struct {
		name string
		ours []string
		want []string
	}{
		{"milestone removed m", l("a"), l("a", "x")},
		{"milestone renamed m", l("a", "m2"), l("a", "m2", "x")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			theirs := Side{Base: fork, Phases: l("a", "m", "x")}
			got := MergeRoadmap(Side{Base: synced, Phases: tc.ours}, theirs)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("hybrid merge = %v, want %v", got, tc.want)
			}
			// The counterfactual this row exists for: a fork-point-only merge revives m.
			naive := MergeRoadmap(Side{Base: fork, Phases: tc.ours}, theirs)
			if !contains(naive, "m") {
				t.Fatalf("fork-point-only merge = %v; the fixture no longer exercises the revival", naive)
			}
		})
	}

	// The other half of the hybrid: the phase side is judged against the fork
	// point, so m dropped while resolving the sync merge on the phase branch is
	// an entry lost, not removed, and the milestone's m stays.
	got := MergeRoadmap(Side{Base: synced, Phases: l("a", "m")}, Side{Base: fork, Phases: l("a", "x")})
	if want := l("a", "m", "x"); !reflect.DeepEqual(got, want) {
		t.Fatalf("phase-side loss: merge = %v, want %v", got, want)
	}
}

func TestMergeRoadmapNothingAdded(t *testing.T) {
	in := l("c", "a", "b")
	got := MergeRoadmap(same(in, in, in))
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("merge = %v, want the input order %v", got, in)
	}
	// Duplicates on either side come out once.
	got = MergeRoadmap(same(l("a", "b"), l("a", "b", "a"), l("a", "b", "b")))
	if want := l("a", "b"); !reflect.DeepEqual(got, want) {
		t.Fatalf("merge = %v, want %v with no duplicate slug", got, want)
	}
}

func TestDiffRoadmap(t *testing.T) {
	d := DiffRoadmap(l("a", "b", "m"), l("a", "p", "b", "q"))
	if want := l("m"); !reflect.DeepEqual(d.OnlyMine, want) {
		t.Errorf("OnlyMine = %v, want %v", d.OnlyMine, want)
	}
	if want := l("p", "q"); !reflect.DeepEqual(d.OnlyOther, want) {
		t.Errorf("OnlyOther = %v, want %v", d.OnlyOther, want)
	}
	if d.Empty() {
		t.Error("a real difference reads Empty")
	}
	if d := DiffRoadmap(l("a", "b", "c"), l("c", "a", "b")); !d.Empty() {
		t.Errorf("order-only difference reported: %+v", d)
	}
	if d := DiffRoadmap(nil, nil); !d.Empty() {
		t.Errorf("two empty roadmaps differ: %+v", d)
	}
}

func TestDecode(t *testing.T) {
	m, err := Decode([]byte("phases = [\"a\", \"b\"]\n\n[milestone]\n  version = \"v1.2\"\n"))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !reflect.DeepEqual(m.Phases, l("a", "b")) || m.Milestone.Version != "v1.2" {
		t.Fatalf("decoded %+v", m)
	}

	if _, err := Decode([]byte("phases = [\"a\"\n")); !errors.Is(err, ErrNotAMilestone) {
		t.Error("garbled toml decoded")
	}

	conflicted := strings.Join([]string{
		`phases = [`,
		`<<<<<<< HEAD`,
		`  "a", "m",`,
		`=======`,
		`  "a", "x",`,
		`>>>>>>> phase/x`,
		`]`,
	}, "\n")
	if _, err := Decode([]byte(conflicted)); !errors.Is(err, ErrConflictMarkers) {
		t.Errorf("conflicted toml: err = %v, want ErrConflictMarkers", err)
	}
	// A marker inside a string value is still a half-merged file.
	inString := "phases = [\"a\"]\n[milestone]\n  title = \"\"\"\n=======\n\"\"\"\n"
	if _, err := Decode([]byte(inString)); !errors.Is(err, ErrConflictMarkers) {
		t.Errorf("marker in a multi-line string: err = %v, want ErrConflictMarkers", err)
	}
}
