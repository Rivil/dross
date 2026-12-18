package cmd

// Replacing a run that came to nothing.
//
// A phase has one detached run at a time, and its record is what a second
// `--detach` runs into. When that run is over and there is nothing to collect
// from it, the record only stands in the way, so the dispatch takes its place.
// Whether it is over is the word of the host the run was sent to, never a guess:
// a run that may still be going, or still has a result, refuses the dispatch.
//
// Nothing of the old run is touched until the new one has been started and
// recorded. A replacement that fails before that leaves the phase as it was.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/remote"
)

// replacedRun is a recorded run that a dispatch may take the place of.
type replacedRun struct {
	rec localstore.DetachedRun
	// why reads on from "which ".
	why string
	// dead is whether the run died. Only then are its finished reports kept
	// (locked dead_run_retention).
	dead bool
}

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
	// what is an error so that a lost connection stays recognisable as one.
	refuse := func(what error, wayOut string) (*replacedRun, error) {
		return nil, fmt.Errorf("phase %q already has detached run %s on %s (dispatched %s), and %w.\n%s",
			phaseID, rec.RunID, rec.Host, rec.DispatchedAt.Format(time.RFC3339), what, wayOut)
	}
	collect := fmt.Sprintf("`dross verify results %s`", phaseID)
	cancel := fmt.Sprintf("`dross verify status --cancel %s`", phaseID)

	st, err := detachStatus(remote.Target{Host: rec.Host, Workdir: rec.Workdir}, rec.RunDir)
	if err != nil {
		return refuse(fmt.Errorf("its state could not be read: %w", err),
			"It may still be running. Dispatch again once "+rec.Host+" answers, or give the run up with "+cancel)
	}
	// A run is not over while a tool it started still works in its tree, whatever
	// became of the run itself.
	replace := func(why string, dead bool) (*replacedRun, error) {
		if st.GroupLeft {
			return refuse(fmt.Errorf("something it started is still running there, though it %s", why),
				"Dispatch again once that has ended, or give the run up with "+cancel+
					", which does not stop it: a new run may then have to wait for it")
		}
		return &replacedRun{rec: *rec, why: why, dead: dead}, nil
	}
	switch v := judgeRun(*rec, st); v.outcome {
	case outcomeDead:
		return replace("failed — "+v.why, true)
	case outcomeFailedPackage, outcomeFailedEarly:
		return replace("failed — "+v.why, false)
	case outcomeFinished:
		if rec.State == stateUncollectable {
			return replace(fmt.Sprintf("finished (exit %d), but a collect found its reports missing or empty", st.ExitCode), false)
		}
		return refuse(fmt.Errorf("it finished (exit %d) and has not been collected", st.ExitCode),
			"Collect it with "+collect+", or give it up with "+cancel)
	case outcomeScheduled:
		return refuse(fmt.Errorf("it has not started yet — %s", scheduledReason(*rec, st, time.Now())),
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

// recordDispatch makes rec its phase's run, in the place of old unless that is
// nil. It returns the directories that nothing needs any more from then on, which
// it has noted as leftovers.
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
	if old.dead {
		// Its reports are the phase's most recent now, so they push out the ones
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
	return owed, localstore.ReplaceDetachedRun(root, repoDir, old.rec.RunID, rec)
}

// cleanUp removes what is left of the replaced run on its host, once rec has
// taken its place. Nothing here fails the dispatch: the new run is under way, and
// what a host did not remove is still noted or still named by rec.
func (old *replacedRun) cleanUp(root string, rec localstore.DetachedRun, owed []localstore.HostLeftover) {
	dropLeftovers(root, owed)
	if !old.dead || old.rec.TreeDir == "" {
		return
	}
	target := remote.Target{Host: old.rec.Host, Workdir: old.rec.Workdir}
	if target.Host == rec.Host && target.Workdir == rec.Workdir {
		// The prepare of the new run's tree swept this workdir a moment ago, after
		// the run was found dead.
		return
	}
	// A sweep rather than a drop. It moves the finished reports out of the tree
	// before removing it, and it goes by the run being dead: the run's directory is
	// not a leftover, because rec keeps the reports in it.
	script, err := remote.SweepScript(target, nil)
	if err == nil {
		var out string
		out, err = cleanupScript(target, script)
		// It was given no written-off run, so there is none it finished with. The
		// notes are read even when it failed: they say how far it got.
		_, notes := remote.ParseSweep(out)
		for _, note := range notes {
			fmt.Fprintf(os.Stderr, "warning: cleaning up after run %s on %s: %s\n", old.rec.RunID, target.Host, note)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: the sources of run %s may still be on %s: %v — they go with its reports, or with the next leg there\n",
			old.rec.RunID, target.Host, err)
	}
}
