package cmd

import (
	"fmt"
	"strings"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/remote"
)

// runOutcome is what a detached run has come to, as far as one status read of
// its host can say.
//
// The zero value is unconfirmed, as remote.Liveness's is unknown: a run nobody
// judged must not read as one that finished, or one that failed.
type runOutcome int

const (
	// outcomeUnconfirmed: the host answered, but holds too little to tell
	// whether the run is alive.
	outcomeUnconfirmed runOutcome = iota
	// outcomeScheduled: alive, waiting for its --at instant or the host lock.
	outcomeScheduled
	// outcomeRunning: alive and measuring.
	outcomeRunning
	// outcomeFinished: ended, with nothing on the host against collecting it.
	// Whether its reports hold anything measurable is only learned by
	// collecting them.
	outcomeFinished
	// outcomeFailedPackage: ended, and a package failed before its report.
	outcomeFailedPackage
	// outcomeFailedEarly: ended before its packages had all run. Any reports it
	// left cover only a part of what it was dispatched to measure.
	outcomeFailedEarly
	// outcomeDead: the process is gone and left no exit code.
	outcomeDead
	// outcomeGone: the run's directory is no longer on the host.
	outcomeGone
)

// runVerdict is a run's outcome and the reason for it.
type runVerdict struct {
	outcome runOutcome
	// why reads on from "failed — " or "can't be confirmed — ". It is empty
	// for every other outcome, whose callers say what they need themselves.
	why string
}

// judgeRun decides what a detached run has come to. It is the one place that
// does: `verify status` and `verify results` both render from it, so a run
// cannot be failed in the listing and still running at collect.
//
// The order of the questions is the rule:
//
//   - An exit code settles it, whatever became of the process. Every run that
//     finished has no process any more.
//   - A failed package counts only beside the run's exit code. The packages
//     after it still run, so until then the run is simply running.
//   - Dead and rebooted are believed as they stand: remote.ParseStatus reports
//     them only for a run that ended without finishing.
//   - Scheduled and running need a process known to be alive. The state file
//     alone says only how far the run got before anything happened to it.
//
// A run that keeps no package list was dispatched by an earlier dross. Nothing
// is concluded from the absence, and its exit code reads as it always has.
func judgeRun(rec localstore.DetachedRun, st remote.RunStatus) runVerdict {
	switch {
	case !st.DirExists:
		return runVerdict{outcome: outcomeGone}
	case st.HasExit:
		return judgeEnded(st)
	case st.Liveness == remote.LivenessRebooted:
		return runVerdict{outcomeDead, "host rebooted since it started"}
	case st.Liveness == remote.LivenessDead:
		return runVerdict{outcomeDead, "process gone, and it recorded no exit code"}
	case st.State != "scheduled" && st.State != "running":
		// A directory read while it was being removed looks like this.
		return runVerdict{outcomeUnconfirmed, rec.Host + " holds neither an exit code for it nor a state saying it is under way"}
	case st.Liveness != remote.LivenessAlive:
		return runVerdict{outcomeUnconfirmed, fmt.Sprintf(
			"last recorded as %s, but %s holds too little to tell whether it is still alive", st.State, rec.Host)}
	case st.State == "scheduled":
		return runVerdict{outcome: outcomeScheduled}
	default:
		return runVerdict{outcome: outcomeRunning}
	}
}

// judgeEnded judges a run that recorded an exit code. The code is not the last
// package's: 0 shows that the sequence reached its end, whatever its packages came
// to, and how each of them did is in st.Packages alone. Any other code shows that
// it did not, so what the packages before that point reported is not the run's
// result, and collecting it would score a part as the whole.
func judgeEnded(st remote.RunStatus) runVerdict {
	var failed []string
	reported := false
	for _, p := range st.Packages {
		switch {
		case p.Reported:
			reported = true
		case p.Code != 0:
			failed = append(failed, fmt.Sprintf("%s (exit %d)", p.Name, p.Code))
		}
		// Neither: the tool exits 0 without a report when it found nothing to
		// mutate, which is an answer (see mutation.ReportlessExit).
	}
	switch {
	case len(failed) > 0:
		return runVerdict{outcomeFailedPackage, "no report from " + strings.Join(failed, ", ")}
	case st.HasPackages && st.ExitCode != 0 && !reported:
		return runVerdict{outcomeFailedEarly, fmt.Sprintf("exited %d and no package wrote a report", st.ExitCode)}
	case st.HasPackages && st.ExitCode != 0:
		return runVerdict{outcomeFailedEarly, fmt.Sprintf("exited %d before all its packages had run (%d had)", st.ExitCode, len(st.Packages))}
	default:
		return runVerdict{outcome: outcomeFinished}
	}
}
