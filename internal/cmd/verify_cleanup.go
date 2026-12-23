package cmd

// Removing what detached runs leave on their hosts.
//
// A collect, a cancel, or a verify that reused the run's results has no more use for
// its directories, but the host that holds them may not answer just then. So every directory is noted as a
// leftover before the run's record goes, and the note goes once the host has
// removed the directory: at no point does one exist that nothing here names.
// While the record is there a leftover is not swept (see
// localstore.SweepableLeftovers), so noting it early puts nothing at risk.
//
// What stays noted is removed by the next leg on that host: an attached one sweeps
// ahead of its run (sweepOwed), a detached dispatch as it prepares its own tree
// (prepareDetachedTree).

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// cleanupScript runs a drop, cancel or sweep script on a host and returns what
// it printed. Swapped in tests.
var cleanupScript = remote.ExecScript

// stateUncollectable is the recorded state of a run that finished and was
// refused at collect because it measured nothing, or not everything. Only a
// collect can learn that: to a status read the run is simply finished.
const stateUncollectable = "uncollectable"

// markUncollectable stamps the refusal on the run's record. The refusal itself
// is the caller's answer, so a record that cannot be written is only said.
func markUncollectable(root string, rec localstore.DetachedRun) {
	if err := localstore.SetDetachedRunState(root, filepath.Dir(root), rec.Phase, rec.RunID, stateUncollectable); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not record that run %s can't be collected: %v\n", rec.RunID, err)
	}
}

// reportTarget is where a run's package reports are: in its own tree, or in the
// shared workdir for a run that measured that one.
func reportTarget(rec localstore.DetachedRun) remote.Target {
	if rec.TreeDir != "" {
		return remote.Target{Host: rec.Host, Workdir: rec.TreeDir}
	}
	return remote.Target{Host: rec.Host, Workdir: rec.Workdir}
}

// hostDirsOf is everything rec keeps on a host: the run's own directories
// first, then the log and reports of an earlier run that died or failed, if it keeps
// any. Those are named by the host they are on, which need not be the run's.
func hostDirsOf(rec localstore.DetachedRun) []localstore.HostLeftover {
	dirs := []localstore.HostLeftover{{
		Host: rec.Host, Workdir: rec.Workdir, RunDir: rec.RunDir, TreeDir: rec.TreeDir, RunID: rec.RunID,
	}}
	if k := rec.Retained; k != nil {
		dirs = append(dirs, localstore.HostLeftover{
			Host: k.Host, Workdir: k.Workdir, RunDir: k.RunDir, RunID: path.Base(k.RunDir),
		})
	}
	return dirs
}

// noteLeftovers records dirs as owed a cleanup.
func noteLeftovers(root string, dirs []localstore.HostLeftover) error {
	for _, d := range dirs {
		if err := localstore.AddLeftover(root, filepath.Dir(root), d); err != nil {
			return fmt.Errorf("note run %s on %s for cleanup: %w", d.RunID, d.Host, err)
		}
	}
	return nil
}

// forgetLeftover drops the note for directories the host no longer has. A note
// that stays behind costs the next sweep a look at nothing, so it is only said.
func forgetLeftover(root string, d localstore.HostLeftover) {
	if err := localstore.RemoveLeftovers(root, filepath.Dir(root), d.Host, d.Workdir, d.RunID); err != nil {
		fmt.Fprintf(os.Stderr, "warning: run %s is gone from %s, but is still noted for cleanup: %v\n", d.RunID, d.Host, err)
	}
}

// warnLeftover says that a host still has a run's directories.
func warnLeftover(d localstore.HostLeftover, err error) {
	fmt.Fprintf(os.Stderr, "warning: run %s's directories may still be on %s: %v — a later run there removes them\n", d.RunID, d.Host, err)
}

// dropLeftovers removes noted directories from their hosts, each on its own:
// one host that does not answer must not cost the others their cleanup. A
// failure is a warning and not an error, because the directory stays noted and
// whatever the caller did with the run is already done.
func dropLeftovers(root string, dirs []localstore.HostLeftover) {
	for _, d := range dirs {
		target := remote.Target{Host: d.Host, Workdir: d.Workdir}
		script, err := remote.DropScript(target, d.RunID)
		if err == nil {
			_, err = cleanupScript(target, script)
		}
		if err != nil {
			warnLeftover(d, err)
			continue
		}
		forgetLeftover(root, d)
	}
}

// usedUpRecorded reports whether the phase's detached run has nothing left to give
// once t, the merged record of r, is written. It is false when r reused nothing that
// only that run had.
//
// It is false as well when the connection was lost before the run's own results could
// be read, and t has no result for a file that r was to measure: the run may hold one.
// What r did reuse then came from the plan kept here.
func (r *measureRun) usedUpRecorded(t *verify.Tests) bool {
	if !r.resumes {
		return false
	}
	if !r.recorded.connectionLost {
		return true
	}
	have := verify.MeasuredFiles(t)
	return !slices.ContainsFunc(r.measure(), func(f string) bool { return !have[f] })
}

// cancelOnHost stops rec's run and removes its directories, through
// remote.CancelScript.
//
// The two answers are separate. The outcome is empty when the host never said
// what became of the process; the error is nil only when the directories went.
// A script that stopped the run and then could not remove a file returns both.
func cancelOnHost(rec localstore.DetachedRun) (remote.CancelOutcome, error) {
	target := remote.Target{Host: rec.Host, Workdir: rec.Workdir}
	script, err := remote.CancelScript(target, rec.RunDir, rec.TreeDir)
	if err != nil {
		return "", err
	}
	out, err := cleanupScript(target, script)
	outcome, perr := remote.ParseCancel(out)
	if err == nil {
		err = perr
	}
	return outcome, err
}

// sweepOwed removes the leftovers owed to target's host and workdir, ahead of
// an attached leg there. It contacts the host only when there are some. A nil
// target is a run on this machine, which sweeps nothing.
//
// Only the entries for this host AND workdir are passed on. The script goes by
// run id alone, and the same id can be one a record still needs elsewhere.
//
// Nothing here fails the leg: what could not be cleaned up stays noted, and
// costs disk space until the next leg tries again.
func sweepOwed(root string, target *remote.Target) {
	if target == nil {
		return
	}
	repoDir := filepath.Dir(root)
	warn := func(err error) {
		fmt.Fprintf(os.Stderr, "warning: could not clean up after earlier runs on %s: %v\n", target.Host, err)
	}
	owed, err := localstore.SweepableLeftovers(root, repoDir)
	if err != nil {
		warn(err)
		return
	}
	var ids []string
	for _, d := range owed {
		if d.Host == target.Host && d.Workdir == target.Workdir {
			ids = append(ids, d.RunID)
		}
	}
	if len(ids) == 0 {
		return
	}
	script, err := remote.SweepScript(*target, ids)
	if err != nil {
		warn(err)
		return
	}
	// Read whatever came back even from a sweep that failed: a connection lost
	// half-way through has still removed the runs it named.
	out, err := cleanupScript(*target, script)
	finished, notes := remote.ParseSweep(out)
	for _, note := range notes {
		fmt.Fprintf(os.Stderr, "warning: cleaning up after earlier runs on %s: %s\n", target.Host, note)
	}
	if err != nil {
		warn(err)
	}
	if len(finished) == 0 {
		return
	}
	if err := localstore.RemoveLeftovers(root, repoDir, target.Host, target.Workdir, finished...); err != nil {
		warn(err)
	}
}
