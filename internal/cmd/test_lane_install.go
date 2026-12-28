package cmd

// `dross test lane install <name>` — the lane-scoped install verb.
//
// It owns BOTH sides. The local half cannot live under the `remote` noun —
// `dross remote bootstrap --local` is a contradiction in its own name — and the
// lane is the noun the two installs actually share, so this is where they
// belong (locked install_surface). `dross remote bootstrap` keeps its whole-host
// role: "is this machine ready" is a different question from "give this one lane
// what it needs".
//
// The host's half is bootstrap's: planned by the same planner, reported by the
// same report, and done by the same scripts under the same lock. What differs is
// the scope. It looks at one lane, and leaves the language runtimes to bootstrap.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/consent"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/testlane"
	"github.com/Rivil/dross/internal/toolchain"
)

// thisMachine is what the report calls the machine dross itself runs on.
const thisMachine = "this machine"

func laneTools(lane project.TestLane) []string {
	return testlane.Toolchain(lane.Command, lane.Prepare, lane.Relate, lane.Toolchain)
}

// laneInstallSteps turns the gap on this machine into the steps that would close
// it. planLaneInstall does that for a host.
//
// A lane declaring its own install line yields exactly ONE step whatever the
// size of the gap: the line is the lane's install, not one tool's, and running
// it once per missing binary would run the user's command N times for a gesture
// they wrote once. A lane declaring none yields one step per missing tool, each
// resolved from the built-in table.
//
// present is what this machine has of the tools and of the runtimes behind them,
// so a recipe whose runtime is missing is refused by name rather than attempted.
// A recipe takes the version the repo at repoDir pins, else the one dross ships.
func laneInstallSteps(repoDir string, lane project.TestLane, gap []string, present map[string]bool) []installStep {
	if lane.Install != "" {
		// Labelled with the first missing tool: the step has to name something
		// concrete for the transcript, and the first gap is what the user went
		// looking for.
		return []installStep{resolveInstall(gap[0], lane.Install)}
	}
	steps := make([]installStep, 0, len(gap))
	for _, tool := range gap {
		step := resolveInstall(tool, "")
		if step.Runtime != "" && !present[step.Runtime] {
			steps = append(steps, installStep{
				Tool:    tool,
				Refusal: fmt.Sprintf("%s needs %s there first — install it on this machine (dross installs a language runtime only on a granted host)", tool, step.Runtime),
			})
			continue
		}
		steps = append(steps, atReposVersion(step, repoDir))
	}
	return steps
}

func testLaneInstall() *cobra.Command {
	var apply bool
	var local bool
	c := &cobra.Command{
		Use:   "install <name>",
		Short: "Install the toolchain one test lane is missing, on the machine that is missing it",
		Long: "Probes the lane's toolchain and installs what is absent — on the granted\n" +
			"host when the lane would have run there, on this machine when this machine\n" +
			"is the one missing the tool. Every line says which machine it acted on.\n\n" +
			"Dry-run by default: it prints what it would run and changes nothing. Pass\n" +
			"--apply to install, and --local to force the install onto this machine\n" +
			"whichever side the probe found the gap on.\n\n" +
			"A tool is installed at the version the repo pins, else the one dross ships.\n" +
			"On the host it goes where `dross remote bootstrap` puts it, and a dross run\n" +
			"in flight there is left alone and named. A language runtime is never\n" +
			"installed here: `dross remote bootstrap` does that on the host.\n\n" +
			"An install command is never guessed: it comes from a built-in recipe or\n" +
			"from the lane's own `install` line, and a tool with neither is named rather\n" +
			"than attempted. A declared line needs its own grant — `dross trust\n" +
			"--lane-install <name>` — since installing changes a machine.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			root, p, err := loadProjectForLanes()
			if err != nil {
				return err
			}
			// Resolved through the SHARED finder, so an unknown name lists the
			// declared lanes exactly as `dross trust --lane` does — and does it
			// before anything is probed.
			lane, err := findLane(p, args[0])
			if err != nil {
				return err
			}
			repoDir := filepath.Dir(root)
			// The consent gate runs BEFORE any I/O, not just before the seam: a
			// probe is a connection to another machine, and an ungranted line
			// has not earned one. runLaneInstall gates too — this is the early
			// half, not a substitute for it.
			if lane.Install != "" {
				state, cerr := consent.LaneInstallConsented(localstore.GrantStore(root), repoDir, lane.Name, consent.LaneInstallLine(lane))
				if cerr != nil {
					return consent.LaneInstallRefusal(lane, state, cerr)
				}
			}

			if !local {
				host, steps, err := laneInstallHost(root, p, lane)
				if err != nil {
					return err
				}
				if host != nil {
					return installLaneOnHost(root, p, lane, *host, steps, apply)
				}
			}
			tools := laneTools(lane)
			gap, present := localLaneGap(tools)
			if len(gap) == 0 {
				// Exit 0. A provisioned machine is the success case, and a verb
				// that failed on "there was nothing to do" would be one nobody
				// could put in a script.
				Printf("lane %s: nothing to install — %s has %s\n", lane.Name, thisMachine, joinTools(tools))
				return nil
			}
			return reportLaneInstall(root, repoDir, lane, gap, present, apply)
		},
	}
	c.Flags().BoolVar(&apply, "apply", false, "actually install (default is a dry run that changes nothing)")
	c.Flags().BoolVar(&local, "local", false, "install on this machine even when the granted host is the side with the gap")
	return c
}

// laneInstallHost picks the granted host to act on and plans what to do there, from
// ONE probe. It returns nil when this machine is the one to act on.
//
// The default needs no flag to be right (c-6): the gap goes to the side that
// has it. When the granted host lacks a tool, that is the side the lane would
// have run on, so that is where the install lands — including when THIS machine
// lacks it too, because refusing there would send the user to install by hand
// exactly what dross can install. When the host is fine and this machine is not,
// this machine is the gap.
//
// --local inverts that deliberately (locked install_local_override): it is the
// escape hatch for a granted host that is up but is not the machine the user
// wants provisioned — this laptop ahead of a trip, say.
//
// A probe that failed is never read as an answer. It is returned as an error, so
// nothing installs on either side: a local install firing on the strength of an
// unanswered probe would provision the wrong machine on no evidence at all.
func laneInstallHost(root string, p *project.Project, lane project.TestLane) (*remote.Target, []bootstrapStep, error) {
	tools := laneTools(lane)
	// Resolved by walking the pool, from the SAME probe the decision is made on
	// (c-2). Reading the scalar grant and probing it separately is how this
	// surface came to name a host the run would not have used.
	_, pool, err := resolveRemoteHost(root, filepath.Dir(root), tools, runtimeNames(tools)...)
	if err != nil {
		host := "the granted host"
		if pool.Failed != nil {
			host = pool.Failed.Host
		}
		return nil, nil, fmt.Errorf("cannot decide what lane %q needs: %s did not answer: %w", lane.Name, host, err)
	}
	if pool.Fallback {
		return nil, nil, fmt.Errorf("cannot decide what lane %q needs: %s", lane.Name, pool.Why)
	}
	if len(pool.Candidates) == 0 {
		return nil, nil, nil
	}
	// The gap is decided against the candidate the LANE would run on, not against
	// whichever host answered first. If some candidate already holds the whole
	// toolchain, that is where the lane goes, and installing into the first host
	// anyway would provision a machine this lane never touches.
	if holder := laneToolHolder(pool, tools); holder != nil {
		steps := planLaneInstall(root, p, lane, holder.Ready)
		if slices.ContainsFunc(steps, func(s bootstrapStep) bool { return s.changes() || s.Refusal != "" }) {
			// A tool dross installed there is not at the version it should be, or
			// there is no telling which version that is.
			return holder.Target, steps, nil
		}
		// The pool has everything this lane needs. Anything left to install is
		// here.
		return nil, nil, nil
	}
	// No candidate holds it: the lane runs on the first one and falls back from
	// there, so that is the side with the gap.
	c := pool.Candidates[0]
	return c.Target, planLaneInstall(root, p, lane, c.Ready), nil
}

// laneToolHolder is the first candidate holding every one of tools, or nil.
//
// Declared order is the preference, so the first that qualifies wins — the same
// rule the run applies when it routes the lane.
func laneToolHolder(pool remotePool, tools []string) *poolCandidate {
	for i, c := range pool.Candidates {
		if !slices.ContainsFunc(tools, func(tool string) bool { return containsTool(c.Ready.Missing, tool) }) {
			return &pool.Candidates[i]
		}
	}
	return nil
}

// planLaneInstall decides what to do on a host about one lane's tools. ready is the
// host's answer over the tools and the runtimes behind them.
//
// Bootstrap's own planner decides about each tool, so the two commands install the
// same thing at the same version. A language runtime is bootstrap's alone. What
// needs one that runs there do not get at the pinned version is refused, naming
// that command: installed with another version, it would be installed again as soon
// as the runtime is there.
func planLaneInstall(root string, p *project.Project, lane project.TestLane, ready remote.Readiness) []bootstrapStep {
	b := bootstrapPlanner{
		root: root, repoDir: filepath.Dir(root), p: p,
		missing:   map[string]bool{},
		installed: map[string]remote.Installed{},
		verdicts:  map[toolchain.Runtime]runtimeVerdict{},
	}
	for _, m := range ready.Missing {
		b.missing[m] = true
	}
	for _, i := range ready.Installed {
		if i.Kind == remote.InstalledTool {
			b.installed[i.Name] = i
		}
	}
	tools := laneTools(lane)
	verdicts := judgeRuntimes(tools, b.repoDir, p.Mutation.Stryker.Workdir, ready)
	for _, v := range verdicts {
		b.verdicts[v.Runtime] = v
	}
	if strings.TrimSpace(lane.Install) != "" {
		return b.planLaneLine(lane, tools, verdicts)
	}

	var steps []bootstrapStep
	for _, tool := range tools {
		step := bootstrapStep{Tool: tool, Lane: lane.Name}
		_, comesWithRuntime := toolRuntimes[tool]
		there := !b.missing[tool]
		if comesWithRuntime && there {
			continue // which version it is, bootstrap and doctor report
		}
		rt, _ := runtimeFor(tool)
		v := b.verdicts[rt]
		switch {
		case there && needsBootstrap(v) && !b.unfinished(tool):
			// It stays until bootstrap has seen to the runtime. A pin of it that
			// cannot be read is no matter of the runtime's, and is said now.
			step.Present = true
			if _, ours := b.installed[tool]; ours {
				if _, _, err := toolchain.ReadTool(tool, b.repoDir); err != nil {
					step.Present, step.Refusal = false, err.Error()
				}
			}
		case needsBootstrap(v):
			step.Refusal = bootstrapFirst(v)
		case comesWithRuntime:
			step.Refusal = b.lacksProgram(tool, v)
		default:
			b.planTool(&step)
		}
		steps = append(steps, step)
	}
	return steps
}

// planLaneLine plans the lane's own install line, ONCE however many tools are
// missing: it is the lane's line, not one tool's. With none missing there is
// nothing to do, unless one is unfinished, which the line cannot put right.
//
// The line may be what provides a runtime, so one that the repo pins nowhere does
// not hold it back. One that is pinned does, since bootstrap installs that.
func (b bootstrapPlanner) planLaneLine(lane project.TestLane, tools []string, verdicts []runtimeVerdict) []bootstrapStep {
	if i := slices.IndexFunc(tools, b.unfinished); i >= 0 {
		return []bootstrapStep{{Tool: tools[i], Lane: lane.Name, Refusal: cannotFinish}}
	}
	gap := absentTools(tools, b.missing)
	if len(gap) == 0 {
		return nil
	}
	step := bootstrapStep{Tool: gap[0], Lane: lane.Name}
	for _, v := range verdicts {
		var why *toolchain.Refusal
		if errors.As(v.Refusal, &why) && why.Unpinned {
			delete(b.verdicts, v.Runtime) // planLine refuses over it otherwise
			continue
		}
		if needsBootstrap(v) {
			step.Refusal = bootstrapFirst(v)
			return []bootstrapStep{step}
		}
	}
	b.planLine(lane, resolveInstall(gap[0], lane.Install), &step)
	return []bootstrapStep{step}
}

// needsBootstrap reports whether a runtime has to change on the host, or come
// there, before a tool is installed with it. The host's own copy will do when the
// repo pins no version.
func needsBootstrap(v runtimeVerdict) bool {
	return v.Installs() || v.Action == runtimeRetire || v.Action == runtimeRefused && !v.OnHost
}

// bootstrapFirst refuses a step over the runtime v is about.
func bootstrapFirst(v runtimeVerdict) string {
	if v.Action == runtimeRefused {
		return fmt.Sprintf("%s — once that is fixed, `dross remote bootstrap --apply` installs it", v)
	}
	return fmt.Sprintf("%s — run `dross remote bootstrap --apply` first, which gives runs there the pinned version", v)
}

// installLaneOnHost reports steps and, under apply, does them while it holds the
// host's lock. As bootstrap does, it looks at the host and plans again once it has
// the lock, and carries out that plan.
func installLaneOnHost(root string, p *project.Project, lane project.TestLane, t remote.Target, steps []bootstrapStep, apply bool) error {
	if !apply || !slices.ContainsFunc(steps, bootstrapStep.changes) {
		return reportBootstrap(t, steps, apply, nil)
	}
	unchanged := func(err error) error {
		return fmt.Errorf("lane %s: nothing was changed on %s: %w", lane.Name, t.Host, err)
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
	ready, err := remoteProbeFn(t, bootstrapProbeSet(laneTools(lane)))
	if err != nil {
		return unchanged(err)
	}
	return reportBootstrap(t, planLaneInstall(root, p, lane, ready), true, hold)
}

// localLaneGap is what THIS machine lacks of tools, in lane order, and what it has
// of them and of the runtimes behind them. It resolves through the same lookPath
// the run spawns with.
func localLaneGap(tools []string) (gap []string, present map[string]bool) {
	present = map[string]bool{}
	for _, tool := range bootstrapProbeSet(tools) {
		if _, err := laneLookPath(tool); err == nil {
			present[tool] = true
		} else if containsTool(tools, tool) {
			gap = append(gap, tool)
		}
	}
	return gap, present
}

// reportLaneInstall prints each step on this machine and, under --apply, runs the
// installable ones. reportBootstrap does that for a host.
//
// One failure never aborts the rest, on reportBootstrap's precedent: the steps
// are independent tools, and stopping at the first would leave a machine
// half-provisioned for reasons that had nothing to do with the tools never
// attempted.
//
// Refused, failed and unreported are counted APART. A refusal is a fact about
// the machine with a remedy only its owner can perform; a failed exec is dross's
// attempt that did not work; and a tool with no recipe and no install line is a
// gap in this repo's configuration. Only the first two are non-zero, and only
// the second is a failure (locked undeclared_exit, c-8).
func reportLaneInstall(root, repoDir string, lane project.TestLane, gap []string, present map[string]bool, apply bool) error {
	Printf("lane %s on %s — %s\n", lane.Name, thisMachine, bootstrapMode(apply))
	installed, refused, failed, unreported := 0, 0, 0, 0

	for _, s := range laneInstallSteps(repoDir, lane, gap, present) {
		switch {
		case s.Refusal != "":
			Printf("  ✗ %s refused on %s — %s\n", s.Tool, thisMachine, s.Refusal)
			refused++
		case s.Unknown:
			Printf("  · %s on %s — %s\n", s.Tool, thisMachine, s.Note)
			unreported++
		case !apply:
			Printf("  → %s would install on %s: %s\n", s.Tool, thisMachine, installPreview(s))
		default:
			Printf("  → %s installing on %s: %s\n", s.Tool, thisMachine, installPreview(s))
			if err := runLaneInstall(root, repoDir, lane, s); err != nil {
				Printf("    ✗ %v\n", err)
				failed++
				continue
			}
			installed++
		}
	}

	switch {
	case !apply:
		Printf("\nDry run — %s was not changed. Re-run with --apply to install.\n", thisMachine)
	default:
		Printf("\n%d installed on %s, %d refused, %d failed.\n", installed, thisMachine, refused, failed)
	}
	if unreported > 0 {
		Printf("%d tool(s) have no install recipe and no install line — add one with `dross test lane edit %s --install \"<cmd>\"`.\n", unreported, lane.Name)
	}
	if refused > 0 || failed > 0 {
		return &ExitCodeError{Code: 1, Err: fmt.Errorf("lane %s: %d tool(s) refused, %d failed — %s is not fully provisioned", lane.Name, refused, failed, thisMachine)}
	}
	return nil
}

// installPreview renders what a step would run, for reading. Display only — the
// argv the seam receives is built by installArgv, which is the only renderer
// anything executes.
func installPreview(s installStep) string {
	if s.Line != "" {
		return s.Line
	}
	return shellPreview(s.Argv)
}
