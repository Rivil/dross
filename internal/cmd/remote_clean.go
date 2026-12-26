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

// toolchainRemoveFn is the seam the removal goes through, as bootstrapRunFn is for
// an install: it removes t's toolchain directory and returns what the host printed.
var toolchainRemoveFn = func(t remote.Target) (string, error) {
	script, err := remote.RemoveToolchainScript(t)
	if err != nil {
		return "", err
	}
	return remote.ExecScript(t, script)
}

// remoteClean registers `dross remote clean`, the undo of bootstrap. Like it, it is
// a dry run by default and covers every granted host.
func remoteClean() *cobra.Command {
	var apply bool
	c := &cobra.Command{
		Use:   "clean",
		Short: "Remove the toolchains dross installed on the granted host",
		Long: "Lists what dross installed on every granted host: the language runtimes and\n" +
			"tools in its own directory beside the granted workdir, with their versions.\n" +
			"What dross did not install is neither listed nor removed.\n\n" +
			"It also lists each lane install line that ran there. What such a line put\n" +
			"outside dross's directory is not known, and must be removed by hand.\n\n" +
			"Dry-run by default: it changes nothing. Pass --apply to remove the directory.\n" +
			"A host with a dross run in flight is left alone and the run is named.\n" +
			"`dross remote bootstrap --apply` installs it all again.",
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
			return cleanPool(targets, p.Project.Name, apply)
		},
	}
	c.Flags().BoolVar(&apply, "apply", false, "actually remove (default is a dry run that changes nothing)")
	return c
}

// cleanPool cleans every granted host in declared order. One that fails is
// reported and moves the exit code, and the others are still done.
func cleanPool(targets []*remote.Target, projectName string, apply bool) error {
	var failures []string
	for i, t := range targets {
		if i > 0 {
			Print("")
		}
		if err := cleanHost(*t, projectName, apply); err != nil {
			failures = append(failures, t.Host)
		}
	}
	if len(failures) == 0 {
		return nil
	}
	return &ExitCodeError{Code: 1, Err: fmt.Errorf("clean did not finish on %s", strings.Join(failures, ", "))}
}

// cleanHost lists one host's toolchain and, under apply, removes it. It has
// printed the reason for any error it returns.
//
// The list comes before the removal. The record of the install lines goes with the
// rest, and nothing could name them afterwards, however the removal ends.
func cleanHost(t remote.Target, projectName string, apply bool) error {
	listed, err := remote.ListToolchain(t)
	if err != nil {
		what := "its toolchain could not be listed"
		if errors.Is(err, remote.ErrTransport) {
			what = "could not be reached"
		}
		Printf("remote %s — %s: %v\n", t.Host, what, err)
		return err
	}
	if !listed.Present {
		Printf("remote %s — nothing to clean, there is no %s\n", t.Host, listed.Dir)
		return nil
	}
	mode := "dry run (pass --apply to remove)"
	if apply {
		mode = "removing"
	}
	Printf("remote %s — %s\n", t.Host, mode)
	printToolchain(listed)
	if !apply {
		Print("\nDry run — nothing was changed. Re-run with --apply to remove this directory.")
		return nil
	}
	return removeListed(t, projectName, listed)
}

// removeListed removes the toolchain while it holds t's host lock. listed is what
// has been printed. The host is asked again under the lock, because an install that
// ended in between may have recorded a line nobody has seen.
func removeListed(t remote.Target, projectName string, listed remote.ToolchainContents) error {
	unchanged := func(err error) error {
		Printf("  ✗ nothing was removed: %v\n", err)
		return err
	}
	t, hold, err := holdForToolchainChange(t, projectName)
	if err != nil {
		return unchanged(err)
	}
	defer func() {
		if err := hold.Release(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: release the host lock: %v\n", err)
		}
	}()
	now, err := remote.ListToolchain(t)
	if err != nil {
		return unchanged(err)
	}
	if !now.Present {
		Printf("  ✓ %s is already gone\n", now.Dir)
		return nil
	}
	if !reflect.DeepEqual(now, listed) {
		Print("  this has changed since; now")
		printToolchain(now)
	}
	if hold.Lost() {
		return unchanged(errors.New("the host lock was lost, so another run may have the host"))
	}
	out, err := toolchainRemoveFn(t)
	if err != nil {
		Printf("  ✗ %s was not removed\n", now.Dir)
		printStepFailure("the removal", out, err)
		if errors.Is(err, remote.ErrTransport) {
			Print("    part of it may be gone; run `dross remote clean --apply` again to finish")
		}
		return err
	}
	Printf("  ✓ removed %s\n", now.Dir)
	return nil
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
