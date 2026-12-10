package boardsync

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/forge"
)

// collectFinalized is complete phase p (plan t-1..t-3) after a first
// finalize: phase card PROJ-1 and task cards PROJ-2..4, closed, linked in
// board.json, still carrying their identity tags.
func collectFinalized(t *testing.T) (*Ctx, *faultBoard) {
	t.Helper()
	f := newFaultBoard()
	ctx := finalizeFixture(t, f, "complete", true, "")
	if err := FinalizePhase(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	return ctx, f
}

// collectAllTags is every identity tag of p after collectFinalized.
var collectAllTags = []string{PhaseLabel("p"), TaskLabel("p", "t-1"), TaskLabel("p", "t-2"), TaskLabel("p", "t-3")}

func collectKeptTag(rep CollectReport, tag string) (KeptTag, bool) {
	for _, k := range rep.Kept {
		if k.Tag == tag {
			return k, true
		}
	}
	return KeptTag{}, false
}

// TestCollectDeletesTagsOnlyLinkedCardsCarry: the happy path — every tag
// deleted, and stripped from the cards.
func TestCollectDeletesTagsOnlyLinkedCardsCarry(t *testing.T) {
	ctx, f := collectFinalized(t)
	rep, err := CollectPhaseTags(ctx, "p", false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rep.Deleted, collectAllTags) || len(rep.Kept) != 0 {
		t.Errorf("report = %+v, want every tag deleted", rep)
	}
	for key, iss := range f.issues {
		if got := remintIdentity(iss.Labels); len(got) != 0 {
			t.Errorf("%s still carries %v", key, got)
		}
	}
}

// TestCollectDryRunDeletesNothing: the dry run reports what it would delete
// and deletes nothing.
func TestCollectDryRunDeletesNothing(t *testing.T) {
	ctx, f := collectFinalized(t)
	rep, err := CollectPhaseTags(ctx, "p", true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rep.Deleted, collectAllTags) {
		t.Errorf("dry report = %+v, want every tag listed", rep)
	}
	if got := f.callsOf("DeleteLabel"); len(got) != 0 {
		t.Errorf("a dry run deleted: %v", got)
	}
}

// TestCollectKeepsATagAnUnlinkedDuplicateCarries: a duplicate phase card not
// in board.json carries dross/phase:p — the tag is its identity, so it stays
// and the report names the card.
func TestCollectKeepsATagAnUnlinkedDuplicateCarries(t *testing.T) {
	ctx, f := collectFinalized(t)
	f.seed(forge.Issue{Key: "PROJ-9", Labels: []string{LabelMarker, PhaseLabel("p")}})
	rep, err := CollectPhaseTags(ctx, "p", false)
	if err != nil {
		t.Fatal(err)
	}
	k, ok := collectKeptTag(rep, PhaseLabel("p"))
	if !ok || k.Card != "PROJ-9" {
		t.Errorf("report = %+v, want dross/phase:p kept naming PROJ-9", rep)
	}
	for _, c := range f.callsOf("DeleteLabel") {
		if c == "DeleteLabel "+PhaseLabel("p") {
			t.Error("the phase tag was deleted though an unlinked card carries it")
		}
	}
}

// TestCollectKeepsATagAnotherPhasesCardCarries: a carrier linked as phase
// y's card is not one of p's — kept.
func TestCollectKeepsATagAnotherPhasesCardCarries(t *testing.T) {
	ctx, f := collectFinalized(t)
	f.seed(forge.Issue{Key: "PROJ-9", Labels: []string{LabelMarker, PhaseLabel("p")}})
	ctx.Board.SetPhase("y", "PROJ-9")
	rep, err := CollectPhaseTags(ctx, "p", false)
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := collectKeptTag(rep, PhaseLabel("p")); !ok || k.Card != "PROJ-9" {
		t.Errorf("report = %+v, want dross/phase:p kept for y's card PROJ-9", rep)
	}
}

// TestCollectKeepsATagWhoseListingMayBeTruncated: a full page of carriers,
// every one linked, still keeps the tag — the page might not be all of them.
func TestCollectKeepsATagWhoseListingMayBeTruncated(t *testing.T) {
	ctx, f := collectFinalized(t)
	// PROJ-1..4 carry the phase tag; 46 more linked task cards make 50.
	for i := 0; i < collectListPageLimit-4; i++ {
		key := "PROJ-" + itoa(100+i)
		f.seed(forge.Issue{Key: key, State: "closed", Labels: []string{LabelMarker, PhaseLabel("p")}})
		ctx.Board.SetTask("p", "x-"+itoa(i), key)
	}
	rep, err := CollectPhaseTags(ctx, "p", false)
	if err != nil {
		t.Fatal(err)
	}
	k, ok := collectKeptTag(rep, PhaseLabel("p"))
	if !ok || !strings.Contains(k.Why, "listing may be truncated") {
		t.Errorf("report = %+v, want the phase tag kept as possibly truncated", rep)
	}
}

// TestCollectKeepsATagWhoseListingFails: a listing error keeps the tag.
func TestCollectKeepsATagWhoseListingFails(t *testing.T) {
	ctx, f := collectFinalized(t)
	f.listFail[TaskLabel("p", "t-2")] = errors.New("HTTP 503")
	rep, err := CollectPhaseTags(ctx, "p", false)
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := collectKeptTag(rep, TaskLabel("p", "t-2")); !ok || !strings.Contains(k.Why, "listing may be truncated") {
		t.Errorf("report = %+v, want t-2's tag kept", rep)
	}
}

// TestCollectNeverTouchesAPrefixSibling: collecting p never deletes p-bar's
// tags, though dross/phase:p is a prefix of dross/phase:p-bar.
func TestCollectNeverTouchesAPrefixSibling(t *testing.T) {
	ctx, f := collectFinalized(t)
	f.extraLabels["dross/phase:p-bar"] = true
	f.extraLabels["dross/task:p-bar/t-1"] = true
	if _, err := CollectPhaseTags(ctx, "p", false); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.callsOf("DeleteLabel") {
		if strings.Contains(c, "p-bar") {
			t.Errorf("collecting p deleted a p-bar tag: %s", c)
		}
	}
}

// TestCollectRefusesAnIncompletePhase: not complete → error, nothing deleted.
func TestCollectRefusesAnIncompletePhase(t *testing.T) {
	f := newFaultBoard()
	ctx := finalizeFixture(t, f, "shipped", true, "")
	f.seed(forge.Issue{Key: "PROJ-1", Labels: []string{LabelMarker, PhaseLabel("p")}})
	ctx.Board.SetPhase("p", "PROJ-1")
	if _, err := CollectPhaseTags(ctx, "p", false); err == nil || !strings.Contains(err.Error(), "not complete") {
		t.Errorf("err = %v, want a refusal", err)
	}
	if got := f.callsOf("DeleteLabel"); len(got) != 0 {
		t.Errorf("an incomplete phase lost tags: %v", got)
	}
}

// TestCollectSkipsATagAbsentFromTheIndex: a plan task whose tag the board
// does not hold costs no delete.
func TestCollectSkipsATagAbsentFromTheIndex(t *testing.T) {
	ctx, f := collectFinalized(t)
	f.deletedLabels[TaskLabel("p", "t-3")] = true
	if _, err := CollectPhaseTags(ctx, "p", false); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.callsOf("DeleteLabel") {
		if c == "DeleteLabel "+TaskLabel("p", "t-3") {
			t.Error("a tag absent from the index was deleted")
		}
	}
}

// collectRaceBoard tags an unlinked card with raceTag right after that tag's
// first carrier listing — between the plan and the delete.
type collectRaceBoard struct {
	*faultBoard
	raceTag string
	raced   bool
}

func (r *collectRaceBoard) ListIssues(filter forge.IssueFilter) ([]forge.Issue, error) {
	out, err := r.faultBoard.ListIssues(filter)
	if !r.raced && len(filter.Labels) == 1 && filter.Labels[0] == r.raceTag {
		r.raced = true
		r.seed(forge.Issue{Key: "PROJ-77", Labels: []string{LabelMarker, r.raceTag}})
	}
	return out, err
}

// TestCollectRechecksCarriersBeforeTheDelete: a card tagged after the plan
// keeps the tag — the carriers are listed again right before the delete.
func TestCollectRechecksCarriersBeforeTheDelete(t *testing.T) {
	ctx, f := collectFinalized(t)
	race := &collectRaceBoard{faultBoard: f, raceTag: TaskLabel("p", "t-1")}
	ctx.Client = race
	rep, err := CollectPhaseTags(ctx, "p", false)
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := collectKeptTag(rep, TaskLabel("p", "t-1")); !ok || k.Card != "PROJ-77" {
		t.Errorf("report = %+v, want t-1's tag kept for PROJ-77", rep)
	}
	for _, c := range f.callsOf("DeleteLabel") {
		if c == "DeleteLabel "+TaskLabel("p", "t-1") {
			t.Error("the raced tag was deleted")
		}
	}
}

// TestCollectRecordsAndContinuesPastAFailedDelete: one delete failing still
// deletes the rest, and the error names the failed tag.
func TestCollectRecordsAndContinuesPastAFailedDelete(t *testing.T) {
	ctx, f := collectFinalized(t)
	f.failDelete[TaskLabel("p", "t-2")] = errors.New("HTTP 500")
	rep, err := CollectPhaseTags(ctx, "p", false)
	if err == nil || !strings.Contains(err.Error(), TaskLabel("p", "t-2")) {
		t.Fatalf("err = %v, want it to name the failed tag", err)
	}
	want := []string{PhaseLabel("p"), TaskLabel("p", "t-1"), TaskLabel("p", "t-3")}
	if !reflect.DeepEqual(rep.Deleted, want) {
		t.Errorf("deleted = %v, want %v", rep.Deleted, want)
	}
}

// TestCollectNeedsALabelDeleter: a board that cannot delete labels is an
// error, not a silent no-op.
func TestCollectNeedsALabelDeleter(t *testing.T) {
	ctx := finalizeFixture(t, newFakeBoard(), "complete", true, "")
	if _, err := CollectPhaseTags(ctx, "p", false); err == nil || !strings.Contains(err.Error(), "cannot delete labels") {
		t.Errorf("err = %v, want the missing capability named", err)
	}
}

// collectVanishBoard answers every DeleteLabel the way Jira does.
type collectVanishBoard struct{ *faultBoard }

func (collectVanishBoard) DeleteLabel(string) (bool, error) { return false, forge.ErrLabelsVanish }

// TestCollectRecordsAVanishingBoardAsNoop: labels that vanish on their own
// are a recorded no-op, not an error.
func TestCollectRecordsAVanishingBoardAsNoop(t *testing.T) {
	ctx, f := collectFinalized(t)
	ctx.Client = collectVanishBoard{f}
	rep, err := CollectPhaseTags(ctx, "p", false)
	if err != nil || !rep.Noop || len(rep.Deleted) != 0 {
		t.Errorf("report = %+v, %v; want a no-op", rep, err)
	}
}

// TestCollectRoundTripNeverRemints (c-7): finalize, collect, then catch-up,
// a re-run finalize and reap discovery all see the phase as finished.
func TestCollectRoundTripNeverRemints(t *testing.T) {
	ctx, f := collectFinalized(t)
	if _, err := CollectPhaseTags(ctx, "p", false); err != nil {
		t.Fatal(err)
	}
	missing, err := FindMissing(ctx, nil)
	if err != nil || len(missing) != 0 {
		t.Errorf("FindMissing = %+v, %v; want nothing missing", missing, err)
	}
	f.calls = nil
	if err := FinalizePhase(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"CreateIssue", "UpdateIssue", "CloseIssue"} {
		if got := f.callsOf(m); len(got) != 0 {
			t.Errorf("a re-run finalize after the collect wrote: %v", got)
		}
	}
	found, unclassifiable, err := Discover(ctx, ReapLanes)
	if err != nil || len(found) != 0 || len(unclassifiable) != 0 {
		t.Errorf("Discover = %v, %v, %v; want no candidate and no unclassifiable card", found, unclassifiable, err)
	}
}

// collectGoneBoard answers DeleteLabel "no such label" for goneTag, as a
// tracker does when someone deleted it between the plan and the delete.
type collectGoneBoard struct {
	*faultBoard
	goneTag string
}

func (g collectGoneBoard) DeleteLabel(name string) (bool, error) {
	if name == g.goneTag {
		return false, nil
	}
	return g.faultBoard.DeleteLabel(name)
}

// TestCollectReportsATagAlreadyGone: a delete that finds no label is
// reported as gone — never dropped from the report.
func TestCollectReportsATagAlreadyGone(t *testing.T) {
	ctx, f := collectFinalized(t)
	ctx.Client = collectGoneBoard{faultBoard: f, goneTag: TaskLabel("p", "t-2")}
	rep, err := CollectPhaseTags(ctx, "p", false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rep.Gone, []string{TaskLabel("p", "t-2")}) {
		t.Errorf("report = %+v, want t-2's tag reported gone", rep)
	}
	want := []string{PhaseLabel("p"), TaskLabel("p", "t-1"), TaskLabel("p", "t-3")}
	if !reflect.DeepEqual(rep.Deleted, want) {
		t.Errorf("deleted = %v, want %v", rep.Deleted, want)
	}
}
