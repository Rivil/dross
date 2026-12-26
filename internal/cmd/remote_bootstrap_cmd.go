package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/toolchain"
)

// remoteExecFn is the seam `dross test lane install` installs through on a host.
//
// A package-level var for the same reason remoteProbeFn is one: installing CHANGES
// another machine, and every test of it has to be able to assert what it would
// have run without running it. Production never reassigns it, and it goes through
// remote.Exec so the argv gets the transport's own quoting rather than a shell
// line built here (locked install_transport).
var remoteExecFn = remote.Exec

// bootstrapRunFn is the same seam for bootstrap: it does one step on a host and
// returns what the host printed.
var bootstrapRunFn = runBootstrapStep

// toolchainHold is the part of a remote.Hold that a toolchain change needs.
type toolchainHold interface {
	Lost() bool
	Release() error
}

// toolchainHoldFn is the host-lock seam for a toolchain change.
var toolchainHoldFn = func(t remote.Target) (toolchainHold, error) {
	h, err := remote.Acquire(t, remote.HoldEvents{Log: os.Stderr})
	if err != nil {
		return nil, err
	}
	return h, nil
}

// holdForToolchainChange takes t's host lock for a change to its toolchain, and
// does not wait for it: a host in use is refused, naming the run. The target it
// returns is the one to make the change on, and the caller must release the hold.
//
// A run can also be there without the lock. That is for remote.ExclusiveScript to
// find, which every change goes through.
func holdForToolchainChange(t remote.Target, projectName string) (remote.Target, toolchainHold, error) {
	t = remote.ForToolchainChange(t)
	t.Lock = remote.LockSpec{Holder: remote.Holder{Project: projectName, RunID: "tc-" + time.Now().UTC().Format("20060102-150405")}}
	hold, err := toolchainHoldFn(t)
	return t, hold, err
}

// remoteBootstrap registers `dross remote bootstrap`.
//
// Dry-run by default, --apply writes. The default is the safe one because the
// command's whole job is to modify a machine that is not this one: a verb that
// installed on sight would make "let me see what it would do" impossible to ask.
func remoteBootstrap() *cobra.Command {
	var apply bool
	c := &cobra.Command{
		Use:   "bootstrap",
		Short: "Install the mutation and lane toolchains the granted host is missing",
		Long: "Probes every granted host for what this repo's configured mutation adapters\n" +
			"AND its declared test lanes need, and installs what is missing.\n\n" +
			"A language runtime (Go, Node, the .NET SDK) is installed at the version the\n" +
			"repo pins, in go.mod, .nvmrc or package.json, and global.json. The host's\n" +
			"own copy is used when it is that version. A runtime the repo pins nowhere\n" +
			"is refused, naming the file to add.\n\n" +
			"A tool is installed at the version the repo pins, else the one dross ships.\n" +
			"A lane's own install line replaces dross's recipe, once it is trusted. System\n" +
			"packages such as flock are never installed.\n\n" +
			"Everything dross installs goes into one directory beside the granted\n" +
			"workdir, and is on PATH only for dross's own runs. A lane's install line may\n" +
			"put things elsewhere too.\n\n" +
			"Dry-run by default: it prints each step with its version and where that\n" +
			"comes from, and changes nothing. Pass --apply to install. A host with a\n" +
			"dross run in flight is left alone and the run is named. Re-running over a\n" +
			"provisioned host does nothing; after a pin changes, the new version\n" +
			"replaces the old one.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := FindRoot()
			if err != nil {
				return err
			}
			p, err := project.Load(filepath.Join(root, project.File))
			if err != nil {
				return err
			}
			// The probe set comes from the same derivation the plan uses.
			// Asking a different question is how a surface ends up agreeing
			// about the host and disagreeing about what it holds.
			tools, _, _ := remoteProbeTools(p)
			if len(tools) == 0 {
				// Names BOTH sources, because a repo can be empty for two
				// reasons and a message naming only adapters would tell a
				// lanes-only repo it has no lanes.
				//
				// Answered before any probe: a repo with nothing to install has
				// no question to ask a host, and asking anyway would make an
				// unreachable pool fail a command that had no work to do.
				Print("no mutation adapters and no test lanes configured — nothing to bootstrap")
				return nil
			}
			targets, err := localstore.ReadRemoteGrants(root, filepath.Dir(root))
			if err != nil {
				return err
			}
			if len(targets) == 0 {
				// Named, not merely reported: the user's next move is the grant,
				// and an error that only says "no remote" sends them looking.
				return fmt.Errorf("no remote granted — nothing to bootstrap.\nGrant one with `dross remote grant <host> <workdir>`")
			}
			// EVERY candidate, not the one a run would choose (c-3). Per-lane
			// routing assumes the pool is provisioned; bringing up only the
			// first host leaves the rest exactly as they were, and the next
			// run's lane still comes home for a tool nothing installed.
			pool, err := probeEveryCandidate(targets, bootstrapProbeSet(tools))
			if err != nil {
				return err
			}
			if len(pool.Candidates) == 0 {
				// Unreachable is not ungranted, and the remedies differ. An
				// error that said "no remote granted" would send the user to
				// re-grant hosts that are already authorized and merely down.
				return fmt.Errorf("no granted host answered — nothing to bootstrap.\n%s", pool.Why)
			}
			return bootstrapPool(cmd.Context(), root, p, targets, pool, apply)
		},
	}
	c.Flags().BoolVar(&apply, "apply", false, "actually install (default is a dry run that changes nothing)")
	return c
}

// bootstrapPool provisions every granted candidate, in declared order, and
// reports each one on its own.
//
// The per-host report is the point of the verb once a pool exists (c-3). A
// single merged outcome cannot say what the user has to act on: a tool that
// installed on alpha and was refused on beta is two different situations with
// two different remedies, and folding them into one line hides whichever is
// worse behind whichever is louder.
//
// An unreachable candidate is REPORTED and skipped, never fatal. Aborting on it
// would leave the live hosts exactly as unprovisioned as the dead one, which is
// the opposite of what the user asked for — but it still moves the exit code,
// because a pool with a host nobody could reach is not provisioned.
//
// Each candidate is planned from ITS OWN readiness, taken by the walk above.
// One plan reused across hosts would install onto a machine that already had
// the tool and skip one that did not.
func bootstrapPool(ctx context.Context, root string, p *project.Project, targets []*remote.Target, pool remotePool, apply bool) error {
	ready := map[string]remote.Readiness{}
	for _, c := range pool.Candidates {
		ready[c.Target.Host] = c.Ready
	}
	why := map[string]string{}
	for _, m := range pool.Unreached {
		why[m.Target.Host] = m.Why
	}

	var failures []string
	first := true
	for _, t := range targets {
		if !first {
			Print("")
		}
		first = false
		if reason, missed := why[t.Host]; missed {
			// Named with its reason, in the same list as the hosts that
			// answered: a candidate silently absent from the report reads as
			// one that had nothing to do.
			Printf("remote %s — could not be reached: %s\n", t.Host, reason)
			failures = append(failures, t.Host)
			continue
		}
		steps, err := planRemoteBootstrap(ctx, root, p, ready[t.Host])
		if err != nil {
			return err
		}
		switch {
		case len(steps) == 0:
			Printf("remote %s — nothing to bootstrap\n", t.Host)
		case apply && slices.ContainsFunc(steps, bootstrapStep.changes):
			err = applyBootstrap(ctx, root, p, *t)
		default:
			err = reportBootstrap(*t, steps, apply, nil)
		}
		if err != nil {
			// Recorded and carried, not returned: one host's refusals must not
			// stop the pool, and a candidate never attempted is a candidate
			// still missing the toolchain the next run assumes.
			failures = append(failures, t.Host)
		}
	}
	if len(failures) == 0 {
		return nil
	}
	return &ExitCodeError{Code: 1, Err: fmt.Errorf(
		"the pool is not fully provisioned — %s", strings.Join(failures, ", "))}
}

// applyBootstrap provisions one host while it holds that host's lock.
//
// The plan that said there is something to do was made without the lock. The host
// or a pin may have changed since, so both are looked at again and that plan is
// the one carried out.
func applyBootstrap(ctx context.Context, root string, p *project.Project, t remote.Target) error {
	unchanged := func(err error) error {
		Printf("remote %s — nothing was changed: %v\n", t.Host, err)
		return err
	}
	t, hold, err := holdForToolchainChange(t, p.Project.Name)
	if err != nil {
		return unchanged(err)
	}
	defer func() {
		if err := hold.Release(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: release the host lock: %v\n", err)
		}
	}()
	tools, _, _ := remoteProbeTools(p)
	ready, err := remoteProbeFn(t, bootstrapProbeSet(tools))
	if err != nil {
		return unchanged(err)
	}
	steps, err := planRemoteBootstrap(ctx, root, p, ready)
	if err != nil {
		return unchanged(err)
	}
	return reportBootstrap(t, steps, true, hold)
}

// reportBootstrap prints each step and, under apply, runs the installable ones.
// hold is the host's lock. It is nil when no step changes anything.
//
// A lost lock ends it before the next change: a mutation leg may have the host by
// then, and an install would spoil what it measures.
//
// One failure never aborts the rest. Only the tools that need a runtime whose
// step was not done are left out; the others have nothing to do with it, and
// stopping would leave the host half-provisioned. The exit is still non-zero, so
// nothing reads the run as clean.
func reportBootstrap(target remote.Target, steps []bootstrapStep, apply bool, hold toolchainHold) error {
	Printf("remote %s — %s\n", target.Host, bootstrapMode(apply))
	installed, removed, refused, failed, unreported := 0, 0, 0, 0, 0
	notDone := map[toolchain.Runtime]bool{}

	for _, s := range steps {
		waitsFor := slices.IndexFunc(s.Needs, func(rt toolchain.Runtime) bool { return notDone[rt] })
		if apply && s.changes() && hold.Lost() {
			Printf("  ✗ stopped before %s (%s) — the host lock was lost, so another run may have the host\n", s.Tool, s.origin())
			failed++
			break
		}
		switch {
		case s.Present:
			Printf("  ✓ %s (%s) already installed%s\n", s.Tool, s.origin(), s.note())
		case s.Refusal != "":
			// A refusal is not an install failure, and the two must not be
			// reported as one thing: the remedies are different and only one of
			// them is dross's to perform.
			Printf("  ✗ %s (%s) refused — %s\n", s.Tool, s.origin(), s.Refusal)
			refused++
		case s.Unknown:
			// Printed, never counted (locked undeclared_exit). A declared lane
			// with no recipe and no install line is a gap in THIS repo's
			// configuration rather than a failure of the host, and exiting 1 on
			// it would make every repo with lanes start failing a command that
			// passed the day before.
			Printf("  · %s (%s) — %s\n", s.Tool, s.origin(), s.Note)
			unreported++
		case s.Runtime != nil && s.Runtime.Err != nil:
			Printf("  ✗ %s (%s) failed — %s: %v\n", s.Tool, s.origin(), s.Runtime, s.Runtime.Err)
			failed++
			notDone[s.Runtime.Runtime] = true
		case s.Runtime != nil && !apply:
			Printf("  → %s (%s) would %s — %s\n", s.Tool, s.origin(), runtimeChange(*s.Runtime, "install", "remove"), s.Runtime)
		case !apply:
			Printf("  → %s (%s) would install: %s%s\n", s.Tool, s.origin(), shellPreview(s.Argv), s.note())
		case waitsFor >= 0:
			// Not counted: the runtime's own step already is.
			Printf("  · %s (%s) not attempted — it needs %s first\n", s.Tool, s.origin(), s.Needs[waitsFor])
		default:
			if s.Runtime != nil {
				Printf("  → %s (%s) %s — %s\n", s.Tool, s.origin(), runtimeChange(*s.Runtime, "installing", "removing"), s.Runtime)
			} else {
				Printf("  → %s (%s) installing: %s%s\n", s.Tool, s.origin(), shellPreview(s.Argv), s.note())
			}
			out, err := bootstrapRunFn(target, s)
			switch {
			case err != nil:
				printStepFailure(s.Tool, out, err)
				failed++
				if s.Runtime != nil {
					notDone[s.Runtime.Runtime] = true
				}
			case s.Runtime != nil && s.Runtime.Action == runtimeRetire:
				removed++
			default:
				installed++
			}
		}
	}

	switch {
	case !apply && refused == 0 && failed == 0:
		Print("\nDry run — nothing was changed. Re-run with --apply to install.")
	case !apply:
		Print("\nDry run — nothing was changed. --apply does nothing about what is refused or failed above; each line says why.")
	default:
		Printf("\n%d installed, %d refused, %d failed.\n", installed, refused, failed)
		if removed > 0 {
			Printf("%d of dross's copies removed, because the host has the pinned version itself.\n", removed)
		}
	}
	if unreported > 0 {
		Printf("%d lane tool(s) have no install recipe and no install line — add one with `dross test lane edit <name> --install \"<cmd>\"`.\n", unreported)
	}
	if refused > 0 || failed > 0 {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("%d step(s) refused, %d failed — the host is not fully provisioned", refused, failed)}
	}
	return nil
}

// note renders Note as the end of a report line.
func (s bootstrapStep) note() string {
	if s.Note == "" {
		return ""
	}
	return " — " + s.Note
}

// runtimeChange says what a runtime's step does on the host, with the caller's
// form of the two verbs.
func runtimeChange(v runtimeVerdict, install, remove string) string {
	if v.Action == runtimeRetire {
		return remove + " " + drossCopy
	}
	return install + " " + v.Release.Version
}

// runBootstrapStep does one step on t.
func runBootstrapStep(t remote.Target, s bootstrapStep) (string, error) {
	script, err := bootstrapStepScript(t, s)
	if err != nil {
		return "", err
	}
	return remote.ExecScript(t, script)
}

func bootstrapStepScript(t remote.Target, s bootstrapStep) (string, error) {
	switch {
	case s.Runtime != nil && s.Runtime.Action == runtimeRetire:
		return remote.RetireRuntimeScript(t, string(s.Runtime.Runtime))
	case s.Runtime != nil:
		r := s.Runtime.Release
		return remote.InstallRuntimeScript(t, remote.RuntimeArchive{
			Name: string(r.Runtime), Version: r.Version, File: r.File, URL: r.URL, Algo: r.Algo, Sum: r.Sum,
		})
	case s.Package != nil:
		return remote.InstallToolScript(t, *s.Package)
	case s.Line != "":
		return remote.InstallLineScript(t, s.Lane, s.Line)
	}
	return "", fmt.Errorf("there is nothing to run for %s", s.Tool)
}

// changeReason starts each line in which a toolchain change says why it failed.
// Whatever else it prints is the installer's.
const changeReason = "toolchain: "

// printStepFailure reports a step that failed: the host's reasons in the report,
// and the installer's own output on stderr. A host that gave none, or a connection
// that broke, is told by err.
func printStepFailure(tool, out string, err error) {
	var said []string
	reasons := 0
	for _, line := range strings.Split(out, "\n") {
		if why, ok := strings.CutPrefix(line, changeReason); ok {
			Printf("    ✗ %s\n", why)
			reasons++
			continue
		}
		said = append(said, line)
	}
	if reasons == 0 || !errors.Is(err, remote.ErrRemoteCommand) {
		Printf("    ✗ %v\n", err)
	}
	printInstallOutput(tool, []byte(strings.Join(said, "\n")))
}

func bootstrapMode(apply bool) string {
	if apply {
		return "installing"
	}
	return "dry run (pass --apply to install)"
}

// shellPreview renders an argv for reading. It is display only: no host is ever
// given this string.
func shellPreview(argv []string) string {
	out := ""
	for i, a := range argv {
		if i > 0 {
			out += " "
		}
		out += a
	}
	return out
}
