package boardsync

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/forge"
)

// reapTagsPhase writes phase id's directory with status, and — unless status
// is "" — seeds its phase card and one task card t-1, linked in board.json and
// carrying their identity tags. It returns the two card keys.
func reapTagsPhase(t *testing.T, ctx *Ctx, f *faultBoard, id, status string, n int) (phaseKey, taskKey string) {
	t.Helper()
	dir := filepath.Join(ctx.Root, "phases", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "changes.json"), []byte(`{"phase":"`+id+`","status":"`+status+`","tasks":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	phaseKey, taskKey = "PROJ-"+itoa(n), "PROJ-"+itoa(n+1)
	f.seed(forge.Issue{Key: phaseKey, State: "closed", Labels: []string{LabelMarker, PhaseLabel(id)}})
	f.seed(forge.Issue{Key: taskKey, State: "closed", Labels: []string{LabelMarker, PhaseLabel(id), TaskLabel(id, "t-1")}})
	ctx.Board.SetPhase(id, phaseKey)
	ctx.Board.SetTask(id, "t-1", taskKey)
	return phaseKey, taskKey
}

func reapTagNames(tags []ReapTag) []string {
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		out = append(out, t.Tag)
	}
	sort.Strings(out)
	return out
}

// TestFindCollectableTagsPlansCompletePhasesOnly: three complete phases'
// tags are collectable, each naming its link; a tag of a deleted phase is
// kept "no phase record"; the in-flight phase is not in the plan; nothing is
// deleted.
func TestFindCollectableTagsPlansCompletePhasesOnly(t *testing.T) {
	f := newFaultBoard()
	ctx, _ := boardCtx(t, f)
	links := map[string]string{}
	for i, id := range []string{"a", "b", "c"} {
		pk, tk := reapTagsPhase(t, ctx, f, id, "complete", 10*(i+1))
		links[PhaseLabel(id)], links[TaskLabel(id, "t-1")] = pk, tk
	}
	reapTagsPhase(t, ctx, f, "live", "in_progress", 90)
	f.extraLabels[PhaseLabel("gone")] = true

	collectable, kept, err := FindCollectableTags(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for tag := range links {
		want = append(want, tag)
	}
	sort.Strings(want)
	if got := reapTagNames(collectable); !reflect.DeepEqual(got, want) {
		t.Errorf("collectable = %v, want %v", got, want)
	}
	for _, c := range collectable {
		if c.Why != "board.json links "+links[c.Tag] {
			t.Errorf("%s: why = %q, want it to name %s", c.Tag, c.Why, links[c.Tag])
		}
	}
	if len(kept) != 1 || kept[0].Tag != PhaseLabel("gone") || !strings.Contains(kept[0].Why, "no phase record") {
		t.Errorf("kept = %+v, want only dross/phase:gone, \"no phase record\"", kept)
	}
	for _, tags := range [][]ReapTag{collectable, kept} {
		for _, c := range tags {
			if c.Phase == "live" {
				t.Errorf("the in-flight phase is in the plan: %+v", c)
			}
		}
	}
	if got := f.callsOf("DeleteLabel"); len(got) != 0 {
		t.Errorf("the dry path deleted: %v", got)
	}
}

// TestApplyTagsLeavesCatchUpMintsForTheNextRun: catch-up creating phase p's
// cards in the same --apply mints p's tags; they are not deleted then, and
// the next plan lists them.
func TestApplyTagsLeavesCatchUpMintsForTheNextRun(t *testing.T) {
	f := newFaultBoard()
	ctx := finalizeFixture(t, f, "complete", true, "") // phase p, no cards yet
	reapTagsPhase(t, ctx, f, "a", "complete", 50)

	missing, err := FindMissing(ctx, nil)
	if err != nil || len(missing) != 1 || missing[0].Phase != "p" {
		t.Fatalf("FindMissing = %+v, %v; want phase p", missing, err)
	}
	collectable, _, err := FindCollectableTags(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	planned := map[string]bool{}
	for _, c := range collectable {
		planned["DeleteLabel "+c.Tag] = true
	}
	if err := Apply(ctx, &ReapPlan{Missing: missing, Tags: collectable}); err != nil {
		t.Fatal(err)
	}
	if len(f.created) == 0 {
		t.Fatal("catch-up created no card for p")
	}
	for _, c := range f.callsOf("DeleteLabel") {
		if !planned[c] {
			t.Errorf("%s: a tag outside plan.Tags was deleted", c)
		}
	}
	next, _, err := FindCollectableTags(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(next) == 0 {
		t.Fatal("the next plan is empty, want p's freshly minted tags")
	}
	for _, c := range next {
		if c.Phase != "p" {
			t.Errorf("next plan carries %s of %s, already collected", c.Tag, c.Phase)
		}
	}
}

// TestFindCollectableTagsNamespaceScope: Quicks/Backlog skip the lane with no
// label read; Phases or Tasks in any case run it.
func TestFindCollectableTagsNamespaceScope(t *testing.T) {
	for _, tc := range []struct {
		ns   []string
		runs bool
	}{
		{[]string{"Quicks"}, false},
		{[]string{"Backlog"}, false},
		{[]string{"phases"}, true},
		{[]string{" TASKS "}, true},
	} {
		f := newFaultBoard()
		ctx, _ := boardCtx(t, f)
		reapTagsPhase(t, ctx, f, "a", "complete", 10)
		if _, _, err := FindCollectableTags(ctx, tc.ns); err != nil {
			t.Fatal(err)
		}
		if got := len(f.callsOf("ListLabelNames")) > 0; got != tc.runs {
			t.Errorf("--namespace %v: lane ran = %v, want %v (calls %v)", tc.ns, got, tc.runs, f.calls)
		}
	}
}

// TestInventoryReadsNoLabels: the inventory doctor and watch use never walks
// the label index.
func TestInventoryReadsNoLabels(t *testing.T) {
	f := newFaultBoard()
	ctx, _ := boardCtx(t, f)
	reapTagsPhase(t, ctx, f, "a", "complete", 10)
	if _, _, err := Inventory(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.callsOf("ListLabelNames"); len(got) != 0 {
		t.Errorf("Inventory read labels: %v", got)
	}
}

// TestApplyTagsRecordsAndContinues: one delete failing still deletes the
// rest; the error names the failed tag.
func TestApplyTagsRecordsAndContinues(t *testing.T) {
	f := newFaultBoard()
	ctx, _ := boardCtx(t, f)
	reapTagsPhase(t, ctx, f, "a", "complete", 10)
	reapTagsPhase(t, ctx, f, "b", "complete", 20)
	collectable, _, err := FindCollectableTags(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.failDelete[PhaseLabel("a")] = errors.New("HTTP 500")
	err = ApplyTags(ctx, collectable)
	if err == nil || !strings.Contains(err.Error(), PhaseLabel("a")) {
		t.Fatalf("err = %v, want it to name %s", err, PhaseLabel("a"))
	}
	if got := len(f.deletedLabels); got != len(collectable)-1 {
		t.Errorf("%d tag(s) deleted, want every one but the failed tag (%d)", got, len(collectable)-1)
	}
}

// TestApplyTagsKeepsATagCarriedSinceThePlan: an unlinked card picking a
// planned tag up between the plan and the apply keeps it.
func TestApplyTagsKeepsATagCarriedSinceThePlan(t *testing.T) {
	f := newFaultBoard()
	ctx, out := boardCtx(t, f)
	reapTagsPhase(t, ctx, f, "a", "complete", 10)
	collectable, _, err := FindCollectableTags(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.seed(forge.Issue{Key: "PROJ-77", Labels: []string{LabelMarker, PhaseLabel("a")}})
	if err := ApplyTags(ctx, collectable); err != nil {
		t.Fatal(err)
	}
	if f.deletedLabels[PhaseLabel("a")] {
		t.Error("a tag an unlinked card now carries was deleted")
	}
	if !strings.Contains(out.String(), "kept "+PhaseLabel("a")) || !strings.Contains(out.String(), "PROJ-77") {
		t.Errorf("output = %q, want the kept tag and its card named", out.String())
	}
}

// reapTagsGoneBoard answers DeleteLabel "no such label" for every tag.
type reapTagsGoneBoard struct{ *faultBoard }

func (reapTagsGoneBoard) DeleteLabel(string) (bool, error) { return false, nil }

// TestApplyTagsCountsATagAlreadyGone: a delete that finds no label is
// counted and named, never dropped from the summary.
func TestApplyTagsCountsATagAlreadyGone(t *testing.T) {
	f := newFaultBoard()
	ctx, out := boardCtx(t, f)
	reapTagsPhase(t, ctx, f, "a", "complete", 10)
	collectable, _, err := FindCollectableTags(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx.Client = reapTagsGoneBoard{f}
	if err := ApplyTags(ctx, collectable); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "already gone "+itoa(len(collectable))) {
		t.Errorf("output = %q, want every tag counted as already gone", out.String())
	}
}

// reapTagsShuffledBoard answers ListLabelNames in reverse order, as a tracker
// whose label index is not alphabetical does.
type reapTagsShuffledBoard struct{ *faultBoard }

func (b reapTagsShuffledBoard) ListLabelNames(prefix string) ([]string, error) {
	names, err := b.faultBoard.ListLabelNames(prefix)
	for i, j := 0, len(names)-1; i < j; i, j = i+1, j-1 {
		names[i], names[j] = names[j], names[i]
	}
	return names, err
}

// TestFindCollectableTagsSortsOrphansByTag: tags of deleted phases come back
// in index order zeta, alpha (and a task tag after them); the plan lists
// them sorted by tag, so the dry run reads the same on every tracker.
func TestFindCollectableTagsSortsOrphansByTag(t *testing.T) {
	f := newFaultBoard()
	ctx, _ := boardCtx(t, f)
	for _, tag := range []string{PhaseLabel("alpha"), PhaseLabel("zeta"), TaskLabel("mid", "t-1")} {
		f.extraLabels[tag] = true
	}
	ctx.Client = reapTagsShuffledBoard{f}

	_, kept, err := FindCollectableTags(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(kept))
	for _, k := range kept {
		got = append(got, k.Tag)
	}
	want := []string{PhaseLabel("alpha"), PhaseLabel("zeta"), TaskLabel("mid", "t-1")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("kept = %v, want sorted by tag %v", got, want)
	}
}
