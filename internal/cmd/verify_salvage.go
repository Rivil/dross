package cmd

// Reading what a detached run that died or failed did finish.
//
// There are two parts to it. What the run measured is in its log on the host,
// where mutation.SalvageLog finds the files it was done with. What it was told to
// reuse is in the plan its record keeps here, and stays usable when the host does
// not answer.
//
// None of this writes anything, on either side, and none of it is an error to the
// caller. What cannot be used is measured again, so all that is owed is the reason.

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// salvagedRun is what a recorded run is good for although it cannot be collected.
type salvagedRun struct {
	// legs are the results, as a collect would have recorded them: the ones the
	// run was told to reuse, and then its own.
	legs []verify.LanguageRun
	// finished is the files those results answer for, each of them once, sorted. A
	// file that is reused because its tool leaves it out is among them. It has no
	// result, and so is in no leg.
	finished []string
	// reason is why nothing the run measured itself can be used, on one line. It
	// is empty when something can. legs may hold reused results beside a reason,
	// which then names the run.
	reason string
	// connectionLost is whether the reason is that the host could not be reached,
	// or was lost on the way. The run may then have more to give when it is asked
	// again. With any other reason it has not.
	connectionLost bool
}

// salvageRun reads what the detached run rec finished. st and statusErr are what
// detachStatus says of it, which the caller reads because it has to note that too
// (noteRunOver).
//
// Only a run that is over has anything to give, and only one that a collect would
// refuse. When its host does not answer, it is over if an earlier command saw that
// it was.
func salvageRun(repoDir string, rec localstore.DetachedRun, st remote.RunStatus, statusErr error) salvagedRun {
	var out salvagedRun
	without := func(err error) salvagedRun {
		out.reason = strings.Join(strings.Fields(err.Error()), " ")
		out.connectionLost = errors.Is(err, remote.ErrTransport)
		return out
	}
	if statusErr != nil {
		statusErr = unreadOn(rec.Host, "its state", statusErr)
		if rec.State != stateDead && rec.State != stateFailed {
			return without(statusErr)
		}
	} else if err := notSalvageable(rec, st); err != nil {
		return without(err)
	}
	plan, err := salvagePlan(repoDir, rec)
	if err != nil {
		return without(err)
	}

	// Into an empty record, which leaves the carried results alone.
	reused := verify.MergeCarried(&verify.Tests{}, plan.Prior, plan.Carry, plan.Scope)
	out.legs = reused.Languages
	for _, leg := range reused.Languages {
		out.finished = append(out.finished, sortedMapKeys(leg.FileResults)...)
	}
	for _, s := range reused.Skipped {
		out.finished = append(out.finished, s.File)
	}

	var leg verify.LanguageRun
	if err = statusErr; err == nil {
		leg, err = measuredByRun(repoDir, rec, st, plan)
	}
	if err == nil {
		out.legs = append(out.legs, leg)
		out.finished = append(out.finished, sortedMapKeys(leg.FileResults)...)
	} else if len(out.finished) > 0 {
		err = fmt.Errorf("run %s added nothing to what it was told to reuse: %w", rec.RunID, err)
	}
	slices.Sort(out.finished)
	out.finished = slices.Compact(out.finished)
	if err != nil {
		return without(err)
	}
	return out
}

// notSalvageable is why rec's run has nothing to salvage by the state it is in, or
// nil when it died or failed and nothing of it is still going.
func notSalvageable(rec localstore.DetachedRun, st remote.RunStatus) error {
	if rec.State == stateUncollectable {
		return errors.New("a collect found its reports missing or empty")
	}
	switch v := judgeRun(rec, st); v.outcome {
	case outcomeDead, outcomeFailedPackage, outcomeFailedEarly:
		if st.GroupLeft {
			return fmt.Errorf("something it started is still running on %s", rec.Host)
		}
		return nil
	case outcomeFinished:
		return errors.New("it finished, and has not been collected")
	case outcomeScheduled:
		return errors.New("it has not started yet")
	case outcomeRunning:
		return errors.New("it is still running")
	case outcomeGone:
		return fmt.Errorf("its directory is gone from %s", rec.Host)
	default:
		// outcomeUnconfirmed, and any outcome added later.
		return fmt.Errorf("its state can't be confirmed: %s", v.why)
	}
}

// salvagePlan is openDetachPlan without what its error tells somebody who is
// collecting the run.
func salvagePlan(repoDir string, rec localstore.DetachedRun) (*detachPlan, error) {
	if rec.Plan == "" {
		return nil, errors.New("its record does not say what it was to measure")
	}
	plan, err := openDetachPlan(repoDir, rec, "")
	if err != nil {
		if cause := errors.Unwrap(err); cause != nil {
			err = cause
		}
		return nil, fmt.Errorf("its plan can't be used: %w", err)
	}
	return plan, nil
}

// measuredByRun is the leg of the files rec's run finished, by its log. It is an
// error when there are none.
//
// What was to be measured is read from the tree the run was given, and never from
// the work tree. An edit made since would change which mutants to expect.
func measuredByRun(repoDir string, rec localstore.DetachedRun, st remote.RunStatus, plan *detachPlan) (verify.LanguageRun, error) {
	var none verify.LanguageRun
	c, err := plan.collection(repoDir)
	if err != nil {
		return none, fmt.Errorf("its plan can't be used: %w", err)
	}
	c.g.FileScoped = rec.FileScoped
	steps, err := c.g.DetachSteps(c.files)
	if err != nil {
		return none, fmt.Errorf("what it ran can't be worked out: %w", err)
	}
	if rec.MeasuredTree == "" {
		return none, errors.New("its record names no measured tree")
	}
	trees := recordedTrees{dir: repoDir}
	switch ok, err := trees.Ensure(rec.MeasuredTree, rec.MeasuredCommit); {
	case err != nil:
		return none, fmt.Errorf("the tree it measured could not be read: %w", err)
	case !ok:
		return none, errors.New("the tree it measured is gone from this clone")
	}

	beforeAny := errors.New("it ended before its first package started")
	if st.State == "scheduled" {
		// The state says running before the tool gets its turn, so this run died
		// while it was still waiting.
		return none, beforeAny
	}
	log, err := readRunLog(rec)
	if err != nil {
		return none, err
	}
	parsed := mutation.ParseGremlinsLog(log, rec.RunID)
	switch {
	case len(log) == 0:
		return none, errors.New("its log is empty")
	case len(parsed.Marks) == 0:
		// A run that could not get as far as its first mark looks the same.
		return none, errors.New("its log does not say when anything happened: it was dispatched by an earlier dross, or ended before its first package")
	case len(parsed.Sections) == 0:
		return none, beforeAny
	}

	got := mutation.SalvageLog(mutation.LogSalvage{
		Log:   parsed,
		Steps: steps,
		Source: func(file string) ([]byte, bool, error) {
			return trees.Blob(rec.MeasuredTree, file)
		},
		// Not by the outcome: a run with a failed package can have been cut short
		// as well, and only an exit code of 0 says that it got to its end.
		CutShort: !st.HasExit || st.ExitCode != 0,
	})
	if len(got.Finished) == 0 {
		return none, noneFinished(got.Unfinished)
	}
	finished := slices.DeleteFunc(c.files, func(f string) bool { return !slices.Contains(got.Finished, f) })
	leg, _ := detachedLeg(rec, finished, got.Report, c.scope, c.settings)
	return leg, nil
}

// noneFinished says why a run finished none of its files, by the first of them.
func noneFinished(files []mutation.UnfinishedFile) error {
	if len(files) == 0 {
		return errors.New("it had no file to mutate")
	}
	return fmt.Errorf("it finished none of its %d file(s) — %s: %s", len(files), files[0].File, files[0].Reason)
}

// readRunLog is the log of rec's run, read over the host rec names: today's grant
// may be another. A script prints it, where detachFetchLog copies the file: that
// one takes a place to put it, and exec consent, which `verify status` does not ask
// for.
func readRunLog(rec localstore.DetachedRun) ([]byte, error) {
	target := remote.Target{Host: rec.Host, Workdir: rec.Workdir}
	script, err := remote.RunLogScript(target, rec.RunDir)
	if err != nil {
		return nil, unreadOn(rec.Host, "its log", err)
	}
	out, err := cleanupScript(target, script)
	if err != nil {
		return nil, unreadOn(rec.Host, "its log", err)
	}
	log, found, err := remote.ParseRunLog(out)
	switch {
	case err != nil:
		return nil, unreadOn(rec.Host, "its log", err)
	case !found:
		return nil, fmt.Errorf("its log is missing from %s", rec.Host)
	}
	return log, nil
}

// unreadOn is err, from reading what on host, with whether the connection is to
// blame said first. A script that ran and did not give an answer is not that.
func unreadOn(host, what string, err error) error {
	if errors.Is(err, remote.ErrTransport) {
		return fmt.Errorf("the connection to %s failed before %s could be read: %w", host, what, err)
	}
	return fmt.Errorf("%s could not be read on %s: %w", what, host, err)
}
