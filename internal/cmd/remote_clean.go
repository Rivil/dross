package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
)

// cleanRemoveFn is the seam a removal goes through, as bootstrapRunFn is for an
// install: it runs the script on the host and returns what that printed.
var cleanRemoveFn = remote.ExecScript

// remoteClean registers `dross remote clean`, the undo of bootstrap. Like it, it is
// a dry run by default and covers every granted host.
func remoteClean() *cobra.Command {
	var c hostClean
	cmd := &cobra.Command{
		Use:   "clean",
		Short: "Remove the toolchains dross installed on the granted host",
		Long: "Lists what dross installed on every granted host: the language runtimes and\n" +
			"tools in its own directory beside the granted workdir, with their versions.\n" +
			"What dross did not install is neither listed nor removed.\n\n" +
			"It also lists each lane install line that ran there. What such a line put\n" +
			"outside dross's directory is not known, and must be removed by hand.\n\n" +
			"With --all it covers everything in the granted workdir too, whoever put it\n" +
			"there: the synced repo copy and the run directories. The run trees and caches\n" +
			"dross keeps beside the workdir go with them. The workdir itself stays, empty.\n" +
			"A host with a run whose results have not been collected is then left alone,\n" +
			"and the run is named.\n\n" +
			"Dry-run by default: it changes nothing. Pass --apply to remove what is listed.\n" +
			"A host with a dross run in flight is left alone and the run is named.\n" +
			"`dross remote bootstrap --apply` installs the toolchains again, and the next\n" +
			"run syncs the repo.",
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			root, err := FindRoot()
			if err != nil {
				return err
			}
			p, err := project.Load(filepath.Join(root, project.File))
			if err != nil {
				return err
			}
			targets, err := localstore.ReadRemoteGrants(root, filepath.Dir(root))
			if err != nil {
				return err
			}
			if len(targets) == 0 {
				return fmt.Errorf("no remote granted — nothing to clean.\nGrant one with `dross remote grant <host> <workdir>`")
			}
			c.root, c.projectName = root, p.Project.Name
			return c.pool(targets)
		},
	}
	cmd.Flags().BoolVar(&c.apply, "apply", false, "actually remove (default is a dry run that changes nothing)")
	cmd.Flags().BoolVar(&c.all, "all", false, "also remove the synced repo copy, the run directories and what dross keeps beside the workdir")
	return cmd
}

// hostClean is one `dross remote clean`.
type hostClean struct {
	root, projectName string
	// all covers the granted workdir as well as the toolchain directory.
	all, apply bool
}

// cleanable is what a host has that a clean would remove. work is only read, and
// otherwise empty, with --all.
type cleanable struct {
	tools remote.ToolchainContents
	work  remote.WorkdirContents
}

func (f cleanable) nothing() bool {
	return !f.tools.Present && len(f.work.Entries) == 0 && len(f.work.Beside) == 0
}

// pool cleans every granted host in declared order. One that fails is reported
// and moves the exit code, and the others are still done.
func (c hostClean) pool(targets []*remote.Target) error {
	var failures []string
	for i, t := range targets {
		if i > 0 {
			Print("")
		}
		if err := c.host(*t); err != nil {
			failures = append(failures, t.Host)
		}
	}
	if len(failures) == 0 {
		return nil
	}
	return &ExitCodeError{Code: 1, Err: fmt.Errorf("clean did not finish on %s", strings.Join(failures, ", "))}
}

// host lists what one host has and, under apply, removes it. It has printed the
// reason for any error it returns.
//
// The list comes before the removal. The record of the install lines goes with the
// rest, and nothing could name them afterwards, however the removal ends.
func (c hostClean) host(t remote.Target) error {
	listed, writtenOff, err := c.look(t)
	if err != nil {
		what := "what dross has there could not be listed"
		if errors.Is(err, remote.ErrTransport) {
			what = "could not be reached"
		}
		Printf("remote %s — %s: %v\n", t.Host, what, err)
		return err
	}
	if listed.nothing() {
		if c.all {
			Printf("remote %s — nothing to clean, there is nothing in %s and nothing of dross's beside it\n", t.Host, t.Workdir)
		} else {
			Printf("remote %s — nothing to clean, there is no %s\n", t.Host, listed.tools.Dir)
		}
		c.forget(t, writtenOff)
		return nil
	}
	mode := "dry run (pass --apply to remove)"
	if c.apply {
		mode = "removing"
	}
	Printf("remote %s — %s\n", t.Host, mode)
	c.print(listed)
	if !c.apply {
		what := "this directory"
		if c.all {
			what = "all of this"
		}
		Printf("\nDry run — nothing was changed. Re-run with --apply to remove %s.\n", what)
		return nil
	}
	return c.remove(t, listed)
}

// look reads what a clean of t would remove and, for a removal with --all, the
// runs there that are written off here. Those are read first: a run that is
// written off by then and not on the host afterwards is gone for good.
func (c hostClean) look(t remote.Target) (found cleanable, writtenOff []string, err error) {
	if c.all && c.apply {
		owed, err := localstore.SweepableLeftovers(c.root, filepath.Dir(c.root))
		if err != nil {
			return cleanable{}, nil, fmt.Errorf("read which runs are written off: %w", err)
		}
		// The same id can be one a record still needs on another host or workdir.
		for _, d := range owed {
			if d.Host == t.Host && d.Workdir == t.Workdir {
				writtenOff = append(writtenOff, d.RunID)
			}
		}
	}
	if found.tools, err = remote.ListToolchain(t); err != nil {
		return cleanable{}, nil, err
	}
	if c.all {
		if found.work, err = remote.ListWorkdir(t); err != nil {
			return cleanable{}, nil, err
		}
	}
	return found, writtenOff, nil
}

// forget drops the notes of written-off runs that t no longer has. A note that
// stays behind costs the next sweep a look at nothing, so it is only said.
func (c hostClean) forget(t remote.Target, writtenOff []string) {
	if len(writtenOff) == 0 {
		return
	}
	if err := localstore.RemoveLeftovers(c.root, filepath.Dir(c.root), t.Host, t.Workdir, writtenOff...); err != nil {
		fmt.Fprintf(os.Stderr, "warning: %s is gone from %s, but still noted for cleanup: %v\n", strings.Join(writtenOff, ", "), t.Host, err)
	}
}

// remove removes what t has while it holds t's host lock. listed is what has been
// printed. The host is asked again under the lock, because an install that ended in
// between may have recorded a line nobody has seen.
func (c hostClean) remove(t remote.Target, listed cleanable) error {
	unchanged := func(err error) error {
		Printf("  ✗ nothing was removed: %v\n", err)
		return err
	}
	t, hold, err := holdForToolchainChange(t, c.projectName)
	if err != nil {
		return unchanged(err)
	}
	defer func() {
		if err := hold.Release(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: release the host lock: %v\n", err)
		}
	}()
	now, writtenOff, err := c.look(t)
	if err != nil {
		return unchanged(err)
	}
	what := now.tools.Dir
	if c.all {
		what = "everything in " + t.Workdir + " and what dross had beside it"
	}
	if now.nothing() {
		Printf("  ✓ already gone: %s\n", what)
		c.forget(t, writtenOff)
		return nil
	}
	if !reflect.DeepEqual(now, listed) {
		Print("  this has changed since; now")
		c.print(now)
	}
	if hold.Lost() {
		return unchanged(errors.New("the host lock was lost, so another run may have the host"))
	}
	script, err := c.script(t, writtenOff)
	if err != nil {
		return unchanged(err)
	}
	out, err := cleanRemoveFn(t, script)
	if err != nil {
		Printf("  ✗ not removed: %s\n", what)
		printStepFailure("the removal", out, err)
		c.printHowToCollect(t, out)
		if errors.Is(err, remote.ErrTransport) {
			again := "--apply"
			if c.all {
				again = "--all --apply"
			}
			Printf("    part of it may be gone; run `dross remote clean %s` again to finish\n", again)
		}
		return err
	}
	c.forget(t, writtenOff)
	Printf("  ✓ removed %s\n", what)
	return nil
}

func (c hostClean) script(t remote.Target, writtenOff []string) (string, error) {
	if c.all {
		return remote.EmptyWorkdirScript(t, writtenOff)
	}
	return remote.RemoveToolchainScript(t)
}

// notCollected is how a host's reason to keep a run ends when all that is missing
// is the collect (remote.EmptyWorkdirScript).
const notCollected = " is over, but its results have not been collected"

// printHowToCollect says, for every run the host kept because nobody collected it,
// what to do about that. A run no record here knows was dispatched elsewhere, or
// its record is lost.
func (c hostClean) printHowToCollect(t remote.Target, out string) {
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if id, ok := strings.CutSuffix(line, notCollected); ok {
			ids = append(ids, strings.TrimPrefix(id, changeReason+"run "))
		}
	}
	if len(ids) == 0 {
		return
	}
	phases := map[string]string{}
	runs, err := localstore.ReadDetachedRuns(c.root, filepath.Dir(c.root))
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not read which phases these runs are of: %v\n", err)
	}
	for _, r := range runs {
		// An earlier run whose reports r keeps goes when r is collected.
		for _, d := range hostDirsOf(r) {
			if d.Host == t.Host && d.Workdir == t.Workdir {
				phases[d.RunID] = r.Phase
			}
		}
	}
	for _, id := range ids {
		if phase := phases[id]; phase != "" {
			Printf("    collect %s with `dross verify results %s`, or give it up with `dross verify status --cancel %s`\n", id, phase, phase)
			continue
		}
		Printf("    no record here names %s: collect it with `dross verify results <phase>` in the checkout that dispatched it, or remove %s/%s/%s on the host by hand if nobody needs it\n",
			id, t.Workdir, remote.RunsDirName, id)
	}
}

// print prints what a clean removes.
func (c hostClean) print(f cleanable) {
	if f.tools.Present {
		printToolchain(f.tools)
	}
	if c.all {
		printWorkdir(f.work)
	}
}

// printWorkdir prints what a granted workdir holds, and what dross keeps beside it,
// by path.
func printWorkdir(w remote.WorkdirContents) {
	if len(w.Entries) > 0 {
		Printf("  %s, the synced repo copy, holds:\n", w.Workdir)
		for _, name := range w.Entries {
			Printf("  → %s/%s\n", w.Workdir, name)
		}
	}
	if len(w.Runs) > 0 {
		Print("  run directories in it:")
		for _, id := range w.Runs {
			Printf("  → %s/%s/%s\n", w.Workdir, remote.RunsDirName, id)
		}
	}
	if len(w.Beside) > 0 {
		Print("  run trees and caches beside it:")
		for _, dir := range w.Beside {
			Printf("  → %s\n", dir)
		}
	}
}

// printToolchain prints what a toolchain directory holds, and after that the
// install lines, whose effects may be anywhere.
func printToolchain(c remote.ToolchainContents) {
	Printf("  %s holds:\n", c.Dir)
	if len(c.Installed) == 0 && len(c.Leftover) == 0 {
		Print("  · nothing")
	}
	var lines []remote.Installed
	for _, i := range c.Installed {
		if i.Kind == remote.InstalledLine {
			lines = append(lines, i)
			continue
		}
		version := i.Version
		if version == "" {
			version = "(no readable version recorded)"
		}
		Printf("  → %s %s\n", i.Name, version)
	}
	for _, name := range c.Leftover {
		Printf("  → %s (left over, not in dross's record)\n", name)
	}
	if len(lines) > 0 {
		Print("  → whatever these install lines put there")
	}
	for _, l := range lines {
		Printf("  ! lane %s ran this install line; what it put outside that directory must be removed by hand:\n      %s\n",
			l.Name, strings.ReplaceAll(l.Spec, "\n", "\n      "))
	}
}
