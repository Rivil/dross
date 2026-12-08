package boardsync

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/forge"
)

// collectedIdentityFixture is a complete phase p (plan t-1..t-3) whose cards
// PROJ-1..4 are closed at their terminal status and linked in board.json, but
// carry no dross/phase: or dross/task: label: the shape a phase is in once its
// identity tags are collected (c-7).
func collectedIdentityFixture(t *testing.T) (*Ctx, *faultBoard) {
	t.Helper()
	f := newFaultBoard()
	ctx := finalizeFixture(t, f, "complete", true, "")
	f.seed(forge.Issue{Key: "PROJ-1", State: "closed", Resolved: true, Labels: []string{LabelMarker, StatusLabel(StatusComplete)}})
	ctx.Board.SetPhase("p", "PROJ-1")
	for i, id := range []string{"t-1", "t-2", "t-3"} {
		key := "PROJ-" + itoa(i+2)
		f.seed(forge.Issue{Key: key, State: "closed", Resolved: true, Labels: []string{LabelMarker, StatusLabel(StatusTaskComplete)}})
		ctx.Board.SetTask("p", id, key)
	}
	return ctx, f
}

// TestCompleteLinkTransportErrorKeepsLinkAndMintsNothing: a tracker that
// cannot answer for a linked card is not a tracker that said "gone" — the
// link stays, finalize fails, and no duplicate is minted.
func TestCompleteLinkTransportErrorKeepsLinkAndMintsNothing(t *testing.T) {
	ctx, f := collectedIdentityFixture(t)
	for _, k := range []string{"PROJ-1", "PROJ-2", "PROJ-3", "PROJ-4"} {
		f.failGet[k] = errors.New("GET /api/issues/" + k + ": HTTP 503: unavailable")
	}
	err := FinalizePhase(ctx, "p")
	if err == nil {
		t.Fatal("FinalizePhase succeeded against a tracker answering 503")
	}
	if key, ok := ctx.Board.PhaseIssue("p"); !ok || key != "PROJ-1" {
		t.Errorf("board.json phase link = %q (%v), want PROJ-1 kept", key, ok)
	}
	for i, id := range []string{"t-1", "t-2", "t-3"} {
		if key, ok := ctx.Board.TaskIssue("p", id); !ok || key != "PROJ-"+itoa(i+2) {
			t.Errorf("board.json %s link = %q (%v), want it kept", id, key, ok)
		}
	}
	if got := f.callsOf("CreateIssue"); len(got) != 0 {
		t.Errorf("a 503 minted %d card(s): %v", len(got), got)
	}
}

// TestCompleteLinkNotFoundDropsLinkWithoutLabelFallback: a 404 drops the link
// and asks no label query — the link was the identity.
func TestCompleteLinkNotFoundDropsLinkWithoutLabelFallback(t *testing.T) {
	ctx, f := collectedIdentityFixture(t)
	// A labelled card for p exists, which a label fallback would adopt.
	f.seed(forge.Issue{Key: "PROJ-9", Labels: []string{LabelMarker, PhaseLabel("p")}})
	f.failGet["PROJ-1"] = errors.New("GET /api/issues/PROJ-1: HTTP 404: not found")
	key, err := ResolvePhaseIssue(ctx, "p", "p — Phase")
	if err != nil || key != "" {
		t.Fatalf("ResolvePhaseIssue = %q, %v; want \"\", nil", key, err)
	}
	if _, ok := ctx.Board.PhaseIssue("p"); ok {
		t.Error("a 404 left the phase link in board.json")
	}
	if got := f.callsOf("ListIssues"); len(got) != 0 {
		t.Errorf("a complete phase's dead link fell back to a label lookup: %v", got)
	}

	f.failGet["PROJ-2"] = errors.New("GET: HTTP 404")
	if key, err := resolveTaskIssue(ctx, "p", "t-1"); err != nil || key != "" {
		t.Fatalf("resolveTaskIssue = %q, %v; want \"\", nil", key, err)
	}
	if _, ok := ctx.Board.TaskIssue("p", "t-1"); ok {
		t.Error("a 404 left the task link in board.json")
	}
}

// TestCompleteLinkResolvesWithoutLabels: the collected cards resolve through
// their links alone.
func TestCompleteLinkResolvesWithoutLabels(t *testing.T) {
	ctx, f := collectedIdentityFixture(t)
	if key, err := ResolvePhaseIssue(ctx, "p", "p — Phase"); err != nil || key != "PROJ-1" {
		t.Errorf("ResolvePhaseIssue = %q, %v; want PROJ-1", key, err)
	}
	if key, err := resolveTaskIssue(ctx, "p", "t-2"); err != nil || key != "PROJ-3" {
		t.Errorf("resolveTaskIssue = %q, %v; want PROJ-3", key, err)
	}
	if got := f.callsOf("ListIssues"); len(got) != 0 {
		t.Errorf("linked cards of a complete phase cost label lookups: %v", got)
	}
}

// TestFindMissingTrustsCompleteLinks (c-7): a fully linked complete phase
// whose cards carry no identity labels is missing nothing, and catch-up asks
// the tracker nothing about it.
func TestFindMissingTrustsCompleteLinks(t *testing.T) {
	ctx, f := collectedIdentityFixture(t)
	missing, err := FindMissing(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 {
		t.Errorf("FindMissing = %+v, want nothing missing", missing)
	}
	if got := f.callsOf("ListIssues"); len(got) != 0 {
		t.Errorf("FindMissing made %d ListIssues call(s): %v", len(got), got)
	}
}

// TestFindMissingLabelLooksUpAnUnlinkedTask: the phase card linked, one plan
// task not — that task keeps the label fallback and its labelled card counts.
func TestFindMissingLabelLooksUpAnUnlinkedTask(t *testing.T) {
	ctx, f := collectedIdentityFixture(t)
	delete(ctx.Board.Tasks, "p/t-3")
	f.seed(forge.Issue{Key: "PROJ-4", State: "closed", Labels: []string{LabelMarker, PhaseLabel("p"), TaskLabel("p", "t-3")}})
	missing, err := FindMissing(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 0 {
		t.Errorf("FindMissing = %+v, want t-3's labelled card found (no duplicate)", missing)
	}
	if got := f.callsOf("ListIssues"); len(got) == 0 {
		t.Error("an unlinked task was not looked up by label")
	}
}

// TestInFlightDeadLinkStillReresolves: a phase not yet complete keeps
// today's behaviour — a dead link re-resolves from the tracker by label.
func TestInFlightDeadLinkStillReresolves(t *testing.T) {
	f := newFaultBoard()
	ctx := finalizeFixture(t, f, "in_progress", true, "")
	f.seed(forge.Issue{Key: "PROJ-1", Labels: []string{LabelMarker, PhaseLabel("p")}})
	ctx.Board.SetPhase("p", "PROJ-7")
	f.failGet["PROJ-7"] = errors.New("GET: HTTP 503")
	var key string
	var err error
	stderr := captureStderr(t, func() { key, err = ResolvePhaseIssue(ctx, "p", "p — Phase") })
	if err != nil || key != "PROJ-1" {
		t.Errorf("ResolvePhaseIssue = %q, %v; want the labelled PROJ-1", key, err)
	}
	if !strings.Contains(stderr, "re-resolving from the tracker") {
		t.Errorf("stderr = %q, want the re-resolve warning", stderr)
	}
}

// TestCardNotFound pins what reads as "gone".
func TestCardNotFound(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{errors.New("get issue DRO-1: GET /api/issues/DRO-1: HTTP 404: {}"), true},
		{errors.New("get issue #4: GET /repos/o/r/issues/4: HTTP 410: gone"), true},
		{errors.New("get issue DRO-1: GET /api/issues/DRO-1: HTTP 503: {}"), false},
		{errors.New("dial tcp: connection refused"), false},
	} {
		if got := cardNotFound(tc.err); got != tc.want {
			t.Errorf("cardNotFound(%q) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// TestFindMissingCorruptPlanFallsBackToLabels: an unreadable plan.toml hides
// the task list, so a linked phase card is not taken as the whole answer —
// catch-up looks its cards up by label as it did before links counted.
func TestFindMissingCorruptPlanFallsBackToLabels(t *testing.T) {
	ctx, f := collectedIdentityFixture(t)
	if err := os.WriteFile(filepath.Join(ctx.Root, "phases", "p", "plan.toml"), []byte("[[task]\nnot toml"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := FindMissing(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.callsOf("ListIssues"); len(got) == 0 {
		t.Error("a corrupt plan.toml took the link shortcut — an unlinked task would go unseen")
	}
}
