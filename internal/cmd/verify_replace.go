package cmd

// Replacing a run that came to nothing.
//
// A phase has one detached run at a time, and its record is what a second
// `--detach` runs into. When that run is over and there is nothing to collect
// from it, the record only stands in the way, so the dispatch takes its place.
// Whether it is over is the word of the host the run was sent to, never a guess:
// a run that may still be going, or still has a result, refuses the dispatch. A
// run stays over, so what the host said is stamped on the record, and that counts
// when the host can no longer be asked.
//
// What a run that died or failed did finish is kept on its host until the phase
// collects a run or cancels one (locked failed_run_retention), or a verify that
// reused it has written its record.
//
// Nothing of the old run is touched until the new one has been started and
// recorded. A replacement that fails before that leaves the phase as it was.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/remote"
)

// The recorded states of a run that is over without a result to collect, with
// nothing it started still running.
const (
	// stateDead: it left no exit code.
	stateDead = "dead"
	// stateFailed: it left one, and had not measured everything.
	stateFailed = "failed"
)

// endedAs is the state to record for a run that came to o, and empty when o is
// not a run that died or failed.
func endedAs(o runOutcome) string {
	switch o {
	case outcomeDead:
		return stateDead
	case outcomeFailedPackage, outcomeFailedEarly:
		return stateFailed
	default:
		return ""
	}
}

// noteRunOver stamps rec's record when st shows that the run died or failed, so
// that a later dispatch can replace it without its host. A run that left a tool
// running is not over yet and is not stamped.
//
// Whoever read st has an answer of their own to give, so a record that cannot be
// written is only said.
func noteRunOver(root string, rec localstore.DetachedRun, st remote.RunStatus) {
	state := endedAs(judgeRun(rec, st).outcome)
	if state == "" || state == rec.State || st.GroupLeft {
		return
	}
	if err := localstore.SetDetachedRunState(root, filepath.Dir(root), rec.Phase, rec.RunID, state); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not record that run %s is over: %v\n", rec.RunID, err)
	}
}

// replacedRun is a recorded run that a dispatch may take the place of.
type replacedRun struct {
	rec localstore.DetachedRun
	// why reads on from "which ".
	why string
	// state is what the run came to: stateDead, stateFailed or
	// stateUncollectable.
	state string
	// push is what the host said of the run's push, zero when it was not asked.
	push remote.PushStatus
	// pushOpen is whether the host may still send it. recordDispatch sets it.
	pushOpen bool
}

// kept is whether the run's log and finished reports stay on its host. One that a
// collect refused has none worth keeping.
func (old *replacedRun) kept() bool { return old.state != stateUncollectable }

// runToReplace decides what a dispatch does about the run phaseID already has:
// nil when it has none, the run when it can be replaced, and otherwise an error
// that names the run and the way out.
//
// The host asked is the record's. Today's grant may name another, which knows
// nothing of the run and would report it gone.
func runToReplace(root, phaseID string) (*replacedRun, error) {
	rec, err := localstore.FindDetachedRun(root, filepath.Dir(root), phaseID)
	if err != nil || rec == nil {
		return nil, err
	}
	st, err := detachStatus(remote.Target{Host: rec.Host, Workdir: rec.Workdir}, rec.RunDir)
	return judgeReplace(*rec, st, err)
}

// judgeReplace is runToReplace for the recorded run rec, by what detachStatus says
// of it: st and statusErr.
func judgeReplace(rec localstore.DetachedRun, st remote.RunStatus, statusErr error) (*replacedRun, error) {
	// what is an error so that a lost connection stays recognisable as one.
	refuse := func(what error, wayOut string) (*replacedRun, error) {
		return nil, fmt.Errorf("phase %q already has detached run %s on %s (dispatched %s), and %w.\n%s",
			rec.Phase, rec.RunID, rec.Host, rec.DispatchedAt.Format(time.RFC3339), what, wayOut)
	}
	collect := fmt.Sprintf("`dross verify results %s`", rec.Phase)
	cancel := fmt.Sprintf("`dross verify status --cancel %s`", rec.Phase)

	if statusErr != nil {
		if rec.State == stateDead || rec.State == stateFailed {
			return &replacedRun{rec: rec, state: rec.State,
				why: fmt.Sprintf("was already recorded as %s; its state could not be read now: %v", rec.State, statusErr)}, nil
		}
		return refuse(fmt.Errorf("its state could not be read: %w", statusErr),
			"It may still be running. Dispatch again once "+rec.Host+" answers, or give the run up with "+cancel)
	}
	// A run is not over while a tool it started still works in its tree, whatever
	// became of the run itself.
	replace := func(why, state string) (*replacedRun, error) {
		if st.GroupLeft {
			return refuse(fmt.Errorf("something it started is still running there, though it %s", why),
				"Dispatch again once that has ended, or give the run up with "+cancel+
					", which does not stop it: a new run may then have to wait for it")
		}
		return &replacedRun{rec: rec, why: why, state: state, push: st.Push}, nil
	}
	switch v := judgeRun(rec, st); v.outcome {
	case outcomeDead, outcomeFailedPackage, outcomeFailedEarly:
		return replace("failed — "+v.why, endedAs(v.outcome))
	case outcomeFinished:
		if rec.State == stateUncollectable {
			return replace(fmt.Sprintf("finished (exit %d), but a collect found its reports missing or empty", st.ExitCode), stateUncollectable)
		}
		return refuse(fmt.Errorf("it finished (exit %d) and has not been collected", st.ExitCode),
			"Collect it with "+collect+", or give it up with "+cancel)
	case outcomeScheduled:
		return refuse(fmt.Errorf("it has not started yet — %s", scheduledReason(rec, st, time.Now())),
			"Collect it with "+collect+" once it has finished, or cancel it with "+cancel)
	case outcomeRunning:
		return refuse(errors.New("it is still running"),
			"Collect it with "+collect+" once it has finished, or cancel it with "+cancel)
	case outcomeGone:
		return refuse(fmt.Errorf("its directory %s is no longer there, so nothing says how it ended", rec.RunDir),
			"Clear its record with "+cancel+" and dispatch again")
	default:
		// outcomeUnconfirmed. An outcome added later refuses here too, until
		// somebody decides that it is safe to replace.
		return refuse(fmt.Errorf("its state can't be confirmed — %s", v.why),
			"It may still be running. Ask again later, or give it up with "+cancel)
	}
}

// requirePlannedRun refuses a dispatch when the run phaseID has on record is not old
// any more, the one it was planned from (nil for none). What the plan measures, and
// what it reuses, was worked out for that run. Its host is not asked again: a run that
// was over stays over.
func requirePlannedRun(root, phaseID string, old *replacedRun) error {
	now, err := localstore.FindDetachedRun(root, filepath.Dir(root), phaseID)
	switch {
	case err != nil:
		return err
	case now == nil && old == nil, now != nil && old != nil && now.RunID == old.rec.RunID:
		return nil
	case now == nil:
		err = fmt.Errorf("run %s on %s is no longer on record", old.rec.RunID, old.rec.Host)
	case old == nil:
		err = fmt.Errorf("phase %q now has detached run %s on %s", phaseID, now.RunID, now.Host)
	default:
		err = &localstore.RunReplacedError{Want: old.rec.RunID, Now: *now}
	}
	return fmt.Errorf("the phase's detached run changed while this one was being planned: %w.\n"+
		"Nothing was dispatched. Run the same command again to plan from what is on record now", err)
}

// recordDispatch makes rec its phase's run, in the place of old unless that is
// nil. It returns the directories that nothing needs any more from then on, which
// it has noted as leftovers. By then no notification of old is being sent from here,
// and none will be.
//
// Of two dispatches that judged the same run replaceable, one gets the record.
// The other's error names that one, and its caller has a started run to cancel.
func recordDispatch(root string, rec localstore.DetachedRun, old *replacedRun) ([]localstore.HostLeftover, error) {
	repoDir := filepath.Dir(root)
	if old == nil {
		return nil, localstore.RecordDetachedRun(root, repoDir, rec)
	}
	// The old run's own directories first, then any reports it was keeping.
	dirs := hostDirsOf(old.rec)
	owed := dirs[:1]
	rec.Retained = old.rec.Retained
	if old.kept() {
		// Its results are the phase's most recent now, so they push out the ones
		// before them. They are kept where they are: the new run may be on
		// another host.
		owed = dirs[1:]
		rec.Retained = &localstore.RetainedRun{Host: old.rec.Host, Workdir: old.rec.Workdir, RunDir: old.rec.RunDir}
	}
	// Noted while the old record still stands, which keeps them from being swept
	// until it goes.
	if err := noteLeftovers(root, owed); err != nil {
		return nil, err
	}
	old.pushOpen = pushIsOpen(root, old.rec, old.push)
	if err := localstore.ReplaceDetachedRun(root, repoDir, old.rec.RunID, rec); err != nil {
		return owed, err
	}
	awaitSender(root, old.rec)
	return owed, nil
}

// cleanUp removes what is left of the replaced run on its host, once rec has
// taken its place: everything, or its sources alone when its results are kept.
// Nothing here fails the dispatch: the new run is under way, and what a host did
// not remove is still noted or still named by rec.
func (old *replacedRun) cleanUp(root string, rec localstore.DetachedRun, owed []localstore.HostLeftover) {
	unstopped := dropLeftovers(root, owed)
	if old.pushOpen && slices.ContainsFunc(unstopped, func(d localstore.HostLeftover) bool { return d.RunID == old.rec.RunID }) {
		warnPush(old.rec)
	}
	if !old.kept() || old.rec.TreeDir == "" {
		return
	}
	target := remote.Target{Host: old.rec.Host, Workdir: old.rec.Workdir}
	if old.state == stateDead && target.Host == rec.Host && target.Workdir == rec.Workdir {
		// The prepare of the new run's tree swept this workdir a moment ago, after
		// the run was found dead. A sweep passes over a failed run, which has an
		// exit code.
		return
	}
	script, err := remote.KeepScript(target, old.rec.RunID)
	var out string
	if err == nil {
		out, err = cleanupScript(target, script)
		if _, why, ok := strings.Cut(out, "keep: "); ok {
			fmt.Fprintf(os.Stderr, "warning: cleaning up after run %s on %s: %s\n", old.rec.RunID, target.Host, strings.TrimSpace(why))
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: the sources of run %s may still be on %s: %v — they go with its reports, once run %s is collected or cancelled\n",
			old.rec.RunID, target.Host, err, rec.RunID)
	}
	if old.pushOpen && !remote.SaidPushStopped(out) {
		warnPush(old.rec)
	}
}
