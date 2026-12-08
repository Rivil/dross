package boardsync

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/forge"
	"github.com/Rivil/dross/internal/phase"
)

// The reap tag lane (c-6, locked backfill_surface). Phases completed before
// finalize collected its tags still carry them on the board; the lane lists
// those tags on the dry run and --apply deletes exactly that list. It is not a
// ReapLanes entry — a tag is not a card, and has no terminal state — and it
// stays out of Inventory, so doctor and watch never pay for a label walk.

// ReapTag is one identity tag the lane planned: collectable, with the link
// that makes it redundant, or kept, with the reason it stays.
type ReapTag struct {
	Tag   string
	Phase string // the phase the tag names
	Why   string
}

// FindCollectableTags walks every complete phase with a dry CollectPhaseTags
// and returns the tags it would delete and the ones it keeps. A dross/phase:
// or dross/task: tag whose phase directory is gone is kept: no record can say
// the card it names is linked. In-flight phases are not looked at. Scoped like
// catch-up — no --namespace, or Phases/Tasks in any case — and a board that
// cannot delete labels has no tag lane.
func FindCollectableTags(ctx *Ctx, namespaces []string) (collectable, kept []ReapTag, err error) {
	if !catchUpInScope(namespaces) {
		return nil, nil, nil
	}
	deleter, ok := ctx.Client.(forge.LabelDeleter)
	if !ok {
		return nil, nil, nil
	}
	ids, err := phase.List(ctx.Root)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range ids {
		if !changes.Complete(ctx.Root, id) {
			continue
		}
		rep, err := CollectPhaseTags(ctx, id, true)
		if err != nil {
			return nil, nil, fmt.Errorf("tag lane %s: %w", id, err)
		}
		for _, tag := range rep.Deleted {
			collectable = append(collectable, ReapTag{Tag: tag, Phase: id, Why: collectableWhy(ctx, id, tag)})
		}
		for _, k := range rep.Kept {
			kept = append(kept, ReapTag{Tag: k.Tag, Phase: id, Why: k.Why})
		}
	}
	orphans, err := orphanPhaseTags(ctx, deleter)
	if err != nil {
		return nil, nil, err
	}
	return collectable, append(kept, orphans...), nil
}

// collectableWhy names the board.json link that makes tag redundant.
func collectableWhy(ctx *Ctx, phaseID, tag string) string {
	var key string
	var ok bool
	if tag == PhaseLabel(phaseID) {
		key, ok = ctx.Board.PhaseIssue(phaseID)
	} else {
		key, ok = ctx.Board.TaskIssue(phaseID, strings.TrimPrefix(tag, TaskLabel(phaseID, "")))
	}
	if !ok || key == "" {
		return "no card carries it"
	}
	return "board.json links " + key
}

// orphanPhaseTags is every identity tag in the index whose phase directory is
// gone, each kept as "no phase record".
func orphanPhaseTags(ctx *Ctx, deleter forge.LabelDeleter) ([]ReapTag, error) {
	var out []ReapTag
	for _, prefix := range []string{forge.IdentityPhasePrefix, forge.IdentityTaskPrefix} {
		names, err := deleter.ListLabelNames(prefix)
		if err != nil {
			return nil, Wrap(err)
		}
		for _, n := range names {
			id := strings.TrimPrefix(n, prefix)
			if prefix == forge.IdentityTaskPrefix {
				id, _, _ = strings.Cut(id, "/")
			}
			if id == "" || phase.DirExists(ctx.Root, id) {
				continue
			}
			out = append(out, ReapTag{Tag: n, Phase: id, Why: "no phase record: .dross/phases/" + id + "/ is gone, so nothing shows its cards are linked"})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tag < out[j].Tag })
	return out, nil
}

// ApplyTags deletes exactly the tags the plan listed (locked
// backfill_surface): a tag catch-up mints during the same --apply is not in
// plan and is left for the next run, whose dry run lists it. Each tag's
// carriers are listed again first, and a card the phase does not link keeps
// it. One delete failing does not stop the rest; the error names every tag
// that failed.
func ApplyTags(ctx *Ctx, tags []ReapTag) error {
	if len(tags) == 0 {
		return nil
	}
	deleter, ok := ctx.Client.(forge.LabelDeleter)
	if !ok {
		return fmt.Errorf("tag lane: %s cannot delete labels", ctx.Proj.Board.Provider)
	}
	var failed []string
	deleted, kept, gone := 0, 0, 0
	for _, t := range tags {
		if _, why := tagKeeper(ctx, t.Tag, phaseLinkedKeys(ctx, t.Phase)); why != "" {
			kept++
			fmt.Fprintf(ctx.out(), "  kept %s: %s\n", t.Tag, why)
			continue
		}
		ok, err := deleter.DeleteLabel(t.Tag)
		switch {
		case errors.Is(err, forge.ErrLabelsVanish):
			// The board drops a label with its last card: nothing to delete.
		case err != nil:
			failed = append(failed, fmt.Sprintf("%s: %v", t.Tag, Wrap(err)))
		case ok:
			deleted++
		default:
			// The tracker had no such label by the time of the delete:
			// someone removed it since the plan. Nothing deleted, nothing
			// left — said, so the count adds up to the plan.
			gone++
			fmt.Fprintf(ctx.out(), "  %s was already gone\n", t.Tag)
		}
	}
	fmt.Fprintf(ctx.out(), "collected %d tag(s), kept %d, already gone %d\n", deleted, kept, gone)
	if len(failed) > 0 {
		return fmt.Errorf("tag lane: %d tag(s) could not be deleted:\n  %s", len(failed), strings.Join(failed, "\n  "))
	}
	return nil
}
