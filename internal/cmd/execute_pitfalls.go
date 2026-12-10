package cmd

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/consent"
	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/pathfence"
	"github.com/Rivil/dross/internal/phase"
)

// pitfall is one cause that would stop a run when it reaches Tasks: what is
// wrong, and what clears it.
type pitfall struct {
	Tasks []string
	Why   string
	Fix   string
}

// executePitfalls lists what would stop a run of the plan's pending tasks,
// without running any precondition: a malformed one, a precondition grant that
// is missing or stale, and, when solo is set, a check on the run's mode. An
// ordinary precondition's answer is not predicted, since it can depend on what
// an earlier task leaves behind.
func executePitfalls(root, phaseID string, plan *phase.Plan, solo bool) []pitfall {
	var out []pitfall
	var gated []string
	for i := range plan.Task {
		t := &plan.Task[i]
		if orPending(t.Status) != phase.StatusPending || len(t.Preconditions) == 0 {
			continue
		}
		gated = append(gated, t.ID)
		if problems := taskPreconditionProblems(plan, t); len(problems) > 0 {
			out = append(out, pitfall{[]string{t.ID},
				"malformed precondition: " + listingText(strings.Join(problems, "; ")),
				fmt.Sprintf("correct it with `dross task edit %s %s --precondition …`", phaseID, t.ID)})
		}
		if !solo {
			continue
		}
		drop := "--clear-preconditions`"
		if len(t.Preconditions) > 1 {
			drop = "--precondition …`, one flag for each precondition to keep"
		}
		for n, p := range t.Preconditions {
			if readsRunMode(p.Run) {
				out = append(out, pitfall{[]string{t.ID},
					fmt.Sprintf("precondition %d checks the run's mode, so expect it to refuse --solo: %s", n+1, listingText(p.Run)),
					fmt.Sprintf("run it in pair mode (`/dross-execute --from %s`), then go back to --solo; or, if it need not be attended, take that check out with `dross task edit %s %s %s", t.ID, phaseID, t.ID, drop)})
			}
		}
	}
	if len(gated) == 0 {
		return out
	}
	state, err := consent.PreconditionsConsented(localstore.GrantStore(root), filepath.Dir(root), phaseID, phase.PreconditionSetLine(plan))
	if err == nil {
		return out
	}
	p := pitfall{Tasks: gated, Why: "the preconditions cannot be trusted: " + listingText(err.Error()), Fix: "clear that, then run `dross execute check " + phaseID + "` again"}
	switch state {
	case consent.Absent:
		p.Why = "this machine has not trusted the preconditions"
	case consent.Stale:
		p.Why = "the preconditions changed since this machine trusted them"
	}
	if state == consent.Absent || state == consent.Stale {
		p.Fix = "the user reads the listing and runs `dross trust --preconditions " + phaseID + "`"
	}
	return append(out, p)
}

// readsRunMode reports whether a precondition looks at the record of the run's
// mode. The plan has no pair-only field, so a task that must be attended greps
// that record; only `dross execute begin` can write it.
func readsRunMode(run string) bool { return strings.Contains(run, gatestate.ExecuteFile) }

// printPitfalls prints each cause on a `stops:` line with its `fix:` below,
// or `stops: none`.
func printPitfalls(ps []pitfall) {
	if len(ps) == 0 {
		Print("stops: none")
		return
	}
	for _, p := range ps {
		Printf("stops: %s: %s\n  fix: %s\n", strings.Join(p.Tasks, ", "), p.Why, p.Fix)
	}
}

// executeCheck is `dross execute check <phase-id>`: the pitfalls begin prints,
// before anything is begun. /dross-plan runs it at the lock question, where a
// precondition can still be changed cheaply. It runs and writes nothing.
func executeCheck() *cobra.Command {
	return &cobra.Command{
		Use:   "check <phase-id>",
		Short: "List a plan's precondition commands and what would stop a run, running nothing",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			id := args[0]
			if err := pathfence.Segment("phase id", id); err != nil {
				return err
			}
			root, err := FindRoot()
			if err != nil {
				return err
			}
			plan, err := phase.LoadPlan(filepath.Join(phase.Dir(root, id), "plan.toml"))
			if err != nil {
				return err
			}
			if phase.PreconditionSetLine(plan) == "" {
				Print("preconditions: none")
			} else {
				Print("preconditions:")
				printPreconditions(plan)
			}
			printPitfalls(executePitfalls(root, id, plan, true))
			return nil
		},
	}
}

// printPreconditions lists every precondition in the plan in full: its
// command, bounds, timeout and reason.
func printPreconditions(plan *phase.Plan) {
	for _, t := range plan.Task {
		for i, p := range t.Preconditions {
			Printf("    %s precondition %d\n", t.ID, i+1)
			Printf("        run:     %s\n", listingText(p.Run))
			if p.Min != nil {
				Printf("        min:     %s\n", strconv.FormatFloat(*p.Min, 'g', -1, 64))
			}
			if p.Max != nil {
				Printf("        max:     %s\n", strconv.FormatFloat(*p.Max, 'g', -1, 64))
			}
			d, err := p.EffectiveTimeout()
			switch {
			case err != nil:
				Printf("        timeout: %s (malformed)\n", listingText(p.Timeout))
			case p.Timeout == "":
				Printf("        timeout: %s (default)\n", d)
			default:
				Printf("        timeout: %s\n", d)
			}
			if p.Why != "" {
				Printf("        why:     %s\n", listingText(p.Why))
			}
		}
	}
}
