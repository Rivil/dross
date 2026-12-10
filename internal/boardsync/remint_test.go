package boardsync

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/forge"
	"github.com/Rivil/dross/internal/reaplog"
)

// remintFixture is a complete phase p (plan t-1..t-3) after its identity tags
// were collected: cards PROJ-1..4 linked in board.json, closed at their
// terminal status, carrying only the marker and the status label.
func remintFixture(t *testing.T) (*Ctx, *faultBoard) {
	t.Helper()
	f := newFaultBoard()
	ctx := finalizeFixture(t, f, "complete", true, "")
	f.seed(forge.Issue{Key: "PROJ-1", State: "closed", Labels: []string{LabelMarker, StatusLabel(StatusComplete)}})
	ctx.Board.SetPhase("p", "PROJ-1")
	for i, id := range []string{"t-1", "t-2", "t-3"} {
		key := "PROJ-" + itoa(i+2)
		f.seed(forge.Issue{Key: key, State: "closed", Labels: []string{LabelMarker, StatusLabel(StatusTaskComplete)}})
		ctx.Board.SetTask("p", id, key)
	}
	return ctx, f
}

// remintIdentity returns the identity labels of phase p among labels.
func remintIdentity(labels []string) []string {
	var out []string
	for _, l := range labels {
		if l == PhaseLabel("p") || strings.HasPrefix(l, TaskLabel("p", "")) {
			out = append(out, l)
		}
	}
	return out
}

// TestFinalizeNeverRemintsCollectedTags (c-7): a linked card whose tags were
// collected, reopened by a human, is closed again by a re-run finalize without
// its dross/phase: or dross/task: label coming back.
func TestFinalizeNeverRemintsCollectedTags(t *testing.T) {
	ctx, f := remintFixture(t)
	f.issues["PROJ-2"].State = "open"
	f.issues["PROJ-1"].State = "open"

	if err := FinalizePhase(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"PROJ-1", "PROJ-2"} {
		iss := f.issues[key]
		if iss.State != "closed" {
			t.Errorf("%s reads %s, want it closed again", key, iss.State)
		}
		if got := remintIdentity(iss.Labels); len(got) != 0 {
			t.Errorf("%s re-tagged with %v — a collected tag was re-minted", key, got)
		}
		if !hasLabel(iss.Labels, LabelMarker) {
			t.Errorf("%s lost the dross marker: %v", key, iss.Labels)
		}
	}
	if got := f.callsOf("UpdateIssue"); len(got) != 2 {
		t.Errorf("UpdateIssue calls = %v, want the two reopened cards", got)
	}
}

// TestFinalizeKeepsTagsALinkedCardStillCarries: on a first finalize the
// linked cards still carry their tags, and the update keeps them.
func TestFinalizeKeepsTagsALinkedCardStillCarries(t *testing.T) {
	f := newFaultBoard()
	ctx := finalizeFixture(t, f, "complete", true, "")
	seedLifecycle(ctx, f)
	if err := FinalizePhase(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	if got := f.issues["PROJ-1"].Labels; !hasLabel(got, PhaseLabel("p")) {
		t.Errorf("phase card labels = %v, want dross/phase:p kept", got)
	}
	for i, id := range []string{"t-1", "t-2", "t-3"} {
		got := f.issues["PROJ-"+itoa(i+2)].Labels
		if !hasLabel(got, PhaseLabel("p")) || !hasLabel(got, TaskLabel("p", id)) {
			t.Errorf("%s labels = %v, want its tags kept", id, got)
		}
	}
}

// TestFinalizeTagsACardItCreates: a card finalize creates has no link to be
// known by yet, so it gets the full identity label set.
func TestFinalizeTagsACardItCreates(t *testing.T) {
	f := newFaultBoard()
	ctx := finalizeFixture(t, f, "complete", true, "")
	if err := FinalizePhase(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	if len(f.created) != 4 {
		t.Fatalf("created %d card(s), want the phase card and three task cards", len(f.created))
	}
	if !hasLabel(f.created[0].Labels, PhaseLabel("p")) {
		t.Errorf("phase card created with %v, want dross/phase:p", f.created[0].Labels)
	}
	for i, id := range []string{"t-1", "t-2", "t-3"} {
		got := f.created[i+1].Labels
		if !hasLabel(got, PhaseLabel("p")) || !hasLabel(got, TaskLabel("p", id)) {
			t.Errorf("%s created with %v, want its phase and task labels", id, got)
		}
	}
}

// TestFinalizeRerunOnCollectedPhaseOnlyReads (c-8): a re-run over the
// collected phase creates nothing and asks no label query.
func TestFinalizeRerunOnCollectedPhaseOnlyReads(t *testing.T) {
	ctx, f := remintFixture(t)
	if err := FinalizePhase(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	if got := f.callsOf("CreateIssue"); len(got) != 0 {
		t.Errorf("CreateIssue = %v, want none", got)
	}
	if got := f.callsOf("ListIssues"); len(got) != 0 {
		t.Errorf("ListIssues = %v, want none", got)
	}
	if got := f.callsOf("UpdateIssue"); len(got) != 0 {
		t.Errorf("UpdateIssue = %v, want none on a finished board", got)
	}
}

// TestFinalizeStrayFromLinks: a task card board.json links but the plan no
// longer lists is finalized from its link, with no label lookup.
func TestFinalizeStrayFromLinks(t *testing.T) {
	ctx, f := remintFixture(t)
	f.seed(forge.Issue{Key: "PROJ-9", State: "open", Labels: []string{LabelMarker}})
	ctx.Board.SetTask("p", "t-9", "PROJ-9")
	if err := FinalizePhase(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	if f.issues["PROJ-9"].State != "closed" || !hasLabel(f.issues["PROJ-9"].Labels, StatusLabel(StatusTaskComplete)) {
		t.Errorf("the linked stray reads %s %v, want closed at task-complete", f.issues["PROJ-9"].State, f.issues["PROJ-9"].Labels)
	}
	if got := remintIdentity(f.issues["PROJ-9"].Labels); len(got) != 0 {
		t.Errorf("the linked stray was tagged %v", got)
	}
	if got := f.callsOf("ListIssues"); len(got) != 0 {
		t.Errorf("ListIssues = %v, want strays read from links", got)
	}
}

// remintUndoCtx journals one applied run that closed PROJ-2 — phase p's t-1
// card — with dross/phase:p and dross/task:p/t-1 among its prior labels; p's
// changes.json reads status, and board.json links p to PROJ-1 and p/t-1 to
// PROJ-2.
func remintUndoCtx(t *testing.T, status string) (*Ctx, *stateBoard) {
	t.Helper()
	s := newStateBoard()
	s.seed(forge.Issue{Key: "PROJ-2", State: "closed", Labels: []string{LabelMarker, StatusLabel(StatusTaskComplete)}})
	ctx, _ := boardCtx(t, s)
	dir := filepath.Join(ctx.Root, "phases", "p")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "changes.json"), []byte(`{"phase":"p","status":"`+status+`","tasks":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx.Board.SetPhase("p", "PROJ-1")
	ctx.Board.SetTask("p", "t-1", "PROJ-2")
	writeLedger(t, ctx, reaplog.Run{Cards: []reaplog.Card{{
		Issue: "PROJ-2", Class: "Tasks", PriorState: "In Review", Outcome: reaplog.OutcomeClosed,
		PriorLabels: []string{LabelMarker, PhaseLabel("p"), TaskLabel("p", "t-1"), StatusLabel(StatusUAT), "keep-me"},
	}}})
	return ctx, s
}

// TestUndoStripsCollectedIdentity: undo of a complete, linked phase's card
// writes its prior labels back without the identity tags the collector
// deleted; an in-flight phase's ledger is restored verbatim.
func TestUndoStripsCollectedIdentity(t *testing.T) {
	t.Run("complete", func(t *testing.T) {
		ctx, s := remintUndoCtx(t, "complete")
		if err := Undo(ctx); err != nil {
			t.Fatal(err)
		}
		want := []string{LabelMarker, StatusLabel(StatusUAT), "keep-me"}
		if got := s.issues["PROJ-2"].Labels; !reflect.DeepEqual(got, want) {
			t.Errorf("labels = %v, want %v", got, want)
		}
	})
	t.Run("in flight", func(t *testing.T) {
		ctx, s := remintUndoCtx(t, "in_progress")
		if err := Undo(ctx); err != nil {
			t.Fatal(err)
		}
		want := []string{LabelMarker, PhaseLabel("p"), TaskLabel("p", "t-1"), StatusLabel(StatusUAT), "keep-me"}
		if got := s.issues["PROJ-2"].Labels; !reflect.DeepEqual(got, want) {
			t.Errorf("labels = %v, want the ledger verbatim %v", got, want)
		}
	})
}

// TestUndoKeepsIdentityOfAnUnlinkedDuplicate: a card reap closed that is NOT
// the one board.json links keeps its identity labels on undo — the tag is
// the only thing that names it.
func TestUndoKeepsIdentityOfAnUnlinkedDuplicate(t *testing.T) {
	ctx, s := remintUndoCtx(t, "complete")
	ctx.Board.SetTask("p", "t-1", "PROJ-8") // PROJ-2 is a duplicate the link does not name
	if err := Undo(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{LabelMarker, PhaseLabel("p"), TaskLabel("p", "t-1"), StatusLabel(StatusUAT), "keep-me"}
	if got := s.issues["PROJ-2"].Labels; !reflect.DeepEqual(got, want) {
		t.Errorf("labels = %v, want the ledger verbatim %v", got, want)
	}
}

// TestFinalizeDropsADeletedLinkedStray: a linked stray the tracker no longer
// has loses its link, and the re-run still succeeds.
func TestFinalizeDropsADeletedLinkedStray(t *testing.T) {
	ctx, _ := remintFixture(t)
	ctx.Board.SetTask("p", "t-9", "PROJ-9") // never seeded: GetIssue answers not-exist
	if err := FinalizePhase(ctx, "p"); err != nil {
		t.Fatalf("FinalizePhase: %v", err)
	}
	if _, ok := ctx.Board.TaskIssue("p", "t-9"); ok {
		t.Error("the deleted stray's link survived")
	}
}
