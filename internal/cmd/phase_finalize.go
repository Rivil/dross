package cmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/boardsync"
	"github.com/Rivil/dross/internal/gitrun"
	"github.com/Rivil/dross/internal/state"
)

// finalizeBoard closes a completed phase's board: every task card at
// task-complete and the phase card at complete (boardsync.FinalizePhase), then
// the board.json it wrote is committed and published like any other .dross
// chore on the base, so complete still hands back a clean tree level with
// origin. Last, once both succeeded, the phase's dross/phase: and dross/task:
// tags are collected (boardsync.CollectPhaseTags). With board sync off it
// builds no client and makes no call.
//
// `dross phase complete` runs it last, after the completion record and the
// branch teardown (locked board_failure_posture): a board that cannot be
// reached never rolls back a completion that is already true.
// `dross issue phase finalize` runs the same function as the retry.
func finalizeBoard(repoDir, phaseID, base string) error {
	ctx, enabled, err := openBoard()
	if err != nil {
		return err
	}
	if !enabled {
		return nil
	}
	var finalizeErr error
	if err := boardsync.FinalizePhase(ctx, phaseID); err != nil {
		finalizeErr = &finalizeStepError{Step: stepCloseCards, Err: err}
	}
	// What the finalizer did write is committed and routed even when a card
	// failed: those links let the retry resume instead of starting over.
	if _, err := autoCommitDrossDirt(repoDir, "finalizing the board"); err != nil {
		return errors.Join(finalizeErr, &finalizeStepError{Step: stepCommitBoard, Err: err})
	}
	route, err := routeBaseChores(repoDir, base)
	if err != nil {
		return errors.Join(finalizeErr, &finalizeStepError{Step: stepPublishBoard, Err: err})
	}
	if c := route.ChorePR; c != nil {
		Printf("board record: %s\n", c.narrate())
	}
	if finalizeErr != nil {
		return finalizeErr
	}
	// Tags go last, once every card is closed and board.json — the links that
	// are the cards' identity from here on (locked card_identity) — is out. A
	// tag collected before its link was published would leave a clone or a
	// re-run with neither to find the card by.
	//
	// On a fresh client: the finalizer's client cached the label index as it
	// stood before it created any card, and gitlab mints the label objects of
	// a card it creates without a word to the client — collecting through that
	// cache would miss every tag this run minted.
	ctx, _, err = openBoard()
	if err != nil {
		return &finalizeStepError{Step: stepCollectTags, Err: err}
	}
	rep, err := boardsync.CollectPhaseTags(ctx, phaseID, false)
	if err != nil {
		// What did go is still said; a collect that failed before touching a
		// tag says nothing beyond its error.
		if len(rep.Deleted)+len(rep.Kept)+len(rep.Gone) > 0 {
			narrateCollect(rep)
		}
		return &finalizeStepError{Step: stepCollectTags, Err: err}
	}
	narrateCollect(rep)
	return nil
}

// narrateCollect prints what the tag collector did: how many of the phase's
// identity tags it deleted, and each one it kept with the reason — a card
// board.json does not link carries it, so the tag is that card's identity.
func narrateCollect(rep boardsync.CollectReport) {
	if rep.Noop {
		Print("board tags: none to collect — this board's labels vanish once no card carries them")
		return
	}
	line := fmt.Sprintf("board tags: collected %d, kept %d", len(rep.Deleted), len(rep.Kept))
	if len(rep.Kept) > 0 {
		kept := make([]string, 0, len(rep.Kept))
		for _, k := range rep.Kept {
			kept = append(kept, k.Tag+": "+k.Why)
		}
		line += " (" + strings.Join(kept, "; ") + ")"
	}
	Print(line)
}

// The steps finalizeBoard can fail at, as finalizeStepError names them.
const (
	stepCloseCards   = "close cards"
	stepCommitBoard  = "commit board.json"
	stepPublishBoard = "publish board.json"
	stepCollectTags  = "collect tags"
)

// finalizeStepError is one finalizeBoard step that failed. Which step it was
// decides what complete tells the user: a card left open means the board was
// not finalized, while a board.json that only failed to commit or publish, or
// tags that failed to collect, means every card is already closed and only
// the record or the tag cleanup is behind.
type finalizeStepError struct {
	Step string
	Err  error
}

func (e *finalizeStepError) Error() string { return e.Step + ": " + e.Err.Error() }

func (e *finalizeStepError) Unwrap() error { return e.Err }

// finalizeFailedSteps walks err — a single error or an errors.Join tree — and
// returns the finalizeStepErrors in it. other reports any error that is not
// one: openBoard's failure, before a single card was asked about, is one.
func finalizeFailedSteps(err error) (steps []*finalizeStepError, other bool) {
	if err == nil {
		return nil, false
	}
	if se, ok := err.(*finalizeStepError); ok {
		return []*finalizeStepError{se}, false
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range j.Unwrap() {
			s, o := finalizeFailedSteps(e)
			steps = append(steps, s...)
			other = other || o
		}
		return steps, other
	}
	return nil, true
}

// boardNotFinalized is the error complete returns when the completion stood but
// the board did not follow. It names what failed and the one command that
// finishes the job: when only board.json's commit or publish failed, every
// card is already closed, and saying "the board was not finalized" would send
// the user looking at cards that are fine.
func boardNotFinalized(phaseID string, err error) error {
	steps, other := finalizeFailedSteps(err)
	cardsFailed := other || len(steps) == 0
	var record []string
	for _, s := range steps {
		if s.Step == stepCloseCards {
			cardsFailed = true
			continue
		}
		record = append(record, s.Step)
	}
	if !cardsFailed {
		return fmt.Errorf("%s is complete and every board card is closed, but %s failed: %w — "+
			"re-run `dross issue phase finalize %s`", phaseID, strings.Join(record, " and "), err, phaseID)
	}
	if len(record) > 0 {
		return fmt.Errorf("%s is complete, but its board was not finalized and %s failed: %w\n"+
			"Re-run `dross issue phase finalize %s` once the board is reachable — the completion record is already written",
			phaseID, strings.Join(record, " and "), err, phaseID)
	}
	return fmt.Errorf("%s is complete, but its board was not finalized: %w\n"+
		"Re-run `dross issue phase finalize %s` once the board is reachable — the completion record is already written", phaseID, err, phaseID)
}

// issuePhaseFinalize is the retry for a board `dross phase complete` could not
// finish: the same finalizer, run from the base the phase was merged into.
func issuePhaseFinalize() *cobra.Command {
	var baseFlag string
	c := &cobra.Command{
		Use:   "finalize <phase-id>",
		Short: "Close a completed phase's board cards: tasks at task-complete, the phase at complete",
		Long: "Bring a completed phase's board to its terminal state — the same step `dross phase complete` " +
			"runs last. Every task card ends at task-complete and the phase card at complete, all closed; " +
			"missing cards are created closed; a card already there is left alone, so a re-run only reads. " +
			"Refuses unless the phase's changes.json reads complete and HEAD is on the phase's recorded base " +
			"(or --base, for a phase completed with --base). With board sync off it does nothing.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			phaseID := args[0]
			proj, _, err := loadProject()
			if err != nil {
				return err
			}
			if !proj.Board.Enabled {
				return nil
			}
			root, err := FindRoot()
			if err != nil {
				return err
			}
			repoDir := filepath.Dir(root)
			s, err := state.Load(filepath.Join(root, state.File))
			if err != nil {
				return err
			}
			base, err := resolveCompleteBase(repoDir, root, proj, s, phaseID, baseFlag)
			if err != nil {
				return err
			}
			cur, err := gitrun.Trim(repoDir, "symbolic-ref", "--short", "HEAD")
			if err != nil {
				return fmt.Errorf("read the current branch: %w", err)
			}
			if cur != base {
				return fmt.Errorf("finalize %s from %s, the branch it was merged into — HEAD is on %s", phaseID, base, cur)
			}
			return finalizeBoard(repoDir, phaseID, base)
		},
	}
	c.Flags().StringVar(&baseFlag, "base", "",
		"the branch the phase was merged into, when it records none (a phase completed with --base)")
	return c
}
