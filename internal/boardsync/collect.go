package boardsync

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/forge"
)

// Tag collection (c-5, c-7). Every phase mints a dross/phase:<id> tag and a
// dross/task:<id>/<t> tag per task; on most trackers those are standalone
// objects that outlive the work. Once a phase is complete, board.json's links
// are its cards' identity (locked card_identity), so the tags can go — but
// only a tag every carrier of which board.json links as one of this phase's
// cards. A tag on any other card is that card's only identity, and stays.

// collectListPageLimit is the carrier count at which a tag's listing may have
// been cut short: the forge backends answer one page of 50. A tag with that
// many carriers is kept, never deleted on a listing that might be partial.
const collectListPageLimit = 50

// KeptTag is a tag the collector left in place, and why.
type KeptTag struct {
	Tag  string
	Card string // the carrier that kept it, when one did
	Why  string
}

// CollectReport is what CollectPhaseTags did — or, dry, would do.
type CollectReport struct {
	Deleted []string  // tags deleted (dry: that would be)
	Kept    []KeptTag // tags left in place, each with its reason
	// Gone are tags present when the collect planned but absent when it went
	// to delete them: the tracker answered "no such label", so nothing was
	// deleted and nothing is left.
	Gone []string
	// Noop: the board's labels vanish on their own (forge.ErrLabelsVanish),
	// so there was nothing to delete and nothing was.
	Noop bool
}

// CollectPhaseTags deletes the identity tags of complete phase phaseID that
// only its board.json-linked cards carry. dryRun plans without deleting.
//
// The tags considered are the phase tag and every dross/task:<id>/ tag in the
// board's label index; a tag absent from the index costs no request. For each present tag the
// carriers are listed; it is deleted only when every carrier is linked as this
// phase's phase or task card, and the carriers are listed again right before
// the delete, so a card tagged in between keeps it. A listing that fails, or
// that may be truncated, keeps the tag. One tag failing does not stop the
// rest: the error names every tag that failed, beside the report.
func CollectPhaseTags(ctx *Ctx, phaseID string, dryRun bool) (CollectReport, error) {
	var rep CollectReport
	if !changes.Complete(ctx.Root, phaseID) {
		return rep, fmt.Errorf("collect tags of %s: the phase is not complete — its tags are its cards' identity until changes.json reads complete", phaseID)
	}
	deleter, ok := ctx.Client.(forge.LabelDeleter)
	if !ok {
		return rep, fmt.Errorf("collect tags of %s: %s cannot delete labels", phaseID, ctx.Proj.Board.Provider)
	}

	present, err := presentPhaseTags(deleter, phaseID)
	if err != nil {
		return rep, fmt.Errorf("collect tags of %s: %w", phaseID, err)
	}
	linked := phaseLinkedKeys(ctx, phaseID)

	var failed []string
	for _, tag := range present {
		if card, why := tagKeeper(ctx, tag, linked); why != "" {
			rep.Kept = append(rep.Kept, KeptTag{Tag: tag, Card: card, Why: why})
			continue
		}
		if dryRun {
			rep.Deleted = append(rep.Deleted, tag)
			continue
		}
		// Re-checked right before the delete: a card tagged since the first
		// listing makes this tag its identity, and the tag stays.
		if card, why := tagKeeper(ctx, tag, linked); why != "" {
			rep.Kept = append(rep.Kept, KeptTag{Tag: tag, Card: card, Why: why})
			continue
		}
		deleted, err := deleter.DeleteLabel(tag)
		switch {
		case errors.Is(err, forge.ErrLabelsVanish):
			rep.Noop = true
		case err != nil:
			failed = append(failed, fmt.Sprintf("%s: %v", tag, Wrap(err)))
		case deleted:
			rep.Deleted = append(rep.Deleted, tag)
		default:
			rep.Gone = append(rep.Gone, tag)
		}
	}
	if len(failed) > 0 {
		return rep, fmt.Errorf("collect tags of %s: %d tag(s) could not be deleted:\n  %s", phaseID, len(failed), strings.Join(failed, "\n  "))
	}
	return rep, nil
}

// presentPhaseTags is the phase's identity tags that the board's index holds,
// sorted: the phase tag and every tag under dross/task:<id>/. Every task tag
// the plan or board.json could name is under that prefix, so the index alone
// is the full set. Exact names only — the index lookup is by prefix, and
// dross/phase:foo is a prefix of dross/phase:foo-bar.
func presentPhaseTags(deleter forge.LabelDeleter, phaseID string) ([]string, error) {
	phaseTag, taskPrefix := PhaseLabel(phaseID), TaskLabel(phaseID, "")
	var out []string
	for _, prefix := range []string{phaseTag, taskPrefix} {
		names, err := deleter.ListLabelNames(prefix)
		if err != nil {
			return nil, Wrap(err)
		}
		for _, n := range names {
			if n == phaseTag || strings.HasPrefix(n, taskPrefix) {
				out = append(out, n)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// phaseLinkedKeys is the set of card keys board.json links as phaseID's phase
// card or one of its task cards.
func phaseLinkedKeys(ctx *Ctx, phaseID string) map[string]bool {
	keys := map[string]bool{}
	if k, ok := ctx.Board.PhaseIssue(phaseID); ok {
		keys[k] = true
	}
	for _, sc := range linkedTaskCards(ctx, phaseID) {
		keys[sc.key] = true
	}
	return keys
}

// tagKeeper lists tag's carriers and returns why the tag must stay, with the
// card that keeps it — or "" when every carrier is one of linked.
func tagKeeper(ctx *Ctx, tag string, linked map[string]bool) (card, why string) {
	carriers, err := ctx.Client.ListIssues(forge.IssueFilter{State: "all", Labels: []string{tag}})
	if err != nil {
		return "", fmt.Sprintf("listing may be truncated: listing its cards failed (%v)", Wrap(err))
	}
	if len(carriers) >= collectListPageLimit {
		return "", fmt.Sprintf("listing may be truncated: %d cards carry it, a full page", len(carriers))
	}
	keys := make([]string, 0, len(carriers))
	for _, c := range carriers {
		keys = append(keys, c.Key)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !linked[k] {
			return k, "carried by " + k + ", which board.json does not link as one of this phase's cards"
		}
	}
	return "", ""
}
