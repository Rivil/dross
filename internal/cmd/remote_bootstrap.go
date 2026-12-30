package cmd

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Rivil/dross/internal/consent"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/testlane"
	"github.com/Rivil/dross/internal/toolchain"
)

// gremlinsPin is the exact gremlins revision bootstrap installs.
//
// Pinned rather than @latest for the same reason strykerPin exists
// (internal/mutation/stryker.go): `go install …@latest` resolves whatever the
// proxy serves at the moment the command runs, so two hosts bootstrapped a week
// apart measure the same repo with different mutators — and a compromised tag
// lands without anything in this repo changing. A pin is a value someone has to
// edit deliberately.
const gremlinsPin = "github.com/go-gremlins/gremlins/cmd/gremlins@v0.6.0"

// bootstrapStep is what bootstrap intends to do about one runtime or tool the
// host needs.
//
// Exactly one of Present / Argv / Runtime / Refusal / Unknown is meaningful:
//
//   - Present   — the host already has it, at a version that will do. A second
//     bootstrap over a provisioned host plans nothing at all.
//   - Argv      — the tool is a package dross can install with a runtime that is
//     there, or will be once the steps before this one are done.
//   - Runtime   — the step is a language runtime, and runs on the host do not get
//     the version the repo pins.
//   - Refusal   — bootstrap will not do it: the repo pins no version of a runtime
//     (locked runtime_install), a lane's line is not trusted, the tool is a
//     system package, or a change of it was cut off that bootstrap cannot finish.
//     It names what somebody has to do.
//   - Unknown   — nobody has said how to install the tool.
type bootstrapStep struct {
	// Tool is the binary the host must end up with — the same name doctor
	// probes for, so the two cannot disagree about what "ready" means.
	Tool string
	// Adapter is the mutation adapter that wants Tool. Carried so a step can
	// say why the host needs it rather than leaving the reader to guess.
	Adapter string
	// Lane is the declared test lane that wants Tool, when no adapter does.
	// Exactly one of Adapter and Lane is set: the attribution comes from
	// remoteProbeTools, which keeps the two disjoint so one gap is never
	// reported twice.
	Lane string
	// Present reports that the probe already found Tool on the host.
	Present bool
	// Runtime is the verdict on a language runtime that needs a change. When its
	// Err is set there is no release to install, and the step has failed already.
	Runtime *runtimeVerdict
	// Needs is the runtimes Argv runs with. While a step for one of them is not
	// done, this one cannot be either.
	Needs []toolchain.Runtime
	// Argv is the install command as the report shows it. What runs is Package or
	// Line, and exactly one of them is set with it.
	Argv []string
	// Package is the tool of a built-in recipe, at the version to install.
	Package *remote.ToolInstall
	// Line is the lane's own install line, which its owner has trusted.
	Line string
	// Refusal explains why bootstrap will not install Tool. Empty otherwise.
	Refusal string
	// Unknown reports a lane tool with no built-in recipe and no install line.
	// It PRINTS and does not count toward the exit (locked undeclared_exit):
	// counting it would make every repo with lanes and no install lines start
	// exiting 1 on a command that passed the day before. Never set alongside
	// Refusal.
	Unknown bool
	// Note is what the report adds. For Unknown it is what is wrong. For a Present
	// runtime it is the version that is there and the file that pins it. For Argv it
	// is who chose the version and, if so, that the last change of the tool did not
	// finish.
	Note string
}

// changes reports whether --apply does something on the host for this step.
func (s bootstrapStep) changes() bool {
	return len(s.Argv) > 0 || s.Runtime != nil && s.Runtime.Err == nil
}

// origin renders what a step is being installed FOR, in the one shape both
// halves of the report use.
//
// The vocabulary is deliberately shared with the adapter half (c-2): a host's
// readiness for lanes and for mutation must not read as two different answers
// to the reader, so a present lane tool and a present adapter tool produce the
// same line but for this tag.
func (s bootstrapStep) origin() string {
	if s.Lane != "" {
		return "lane " + s.Lane
	}
	if s.Adapter != "" {
		return s.Adapter
	}
	// Attributed to neither: the one tool every remote mutation leg needs.
	return "host lock"
}

// bootstrapRecipe describes how (or whether) one tool can be installed.
type bootstrapRecipe struct {
	// runtime is the language runtime argv runs with. Empty means the tool needs
	// none.
	runtime string
	// argv installs the tool, its last word being the package at the version dross
	// ships. Nil means bootstrap never installs it.
	argv []string
	// refusal is the message used when argv is nil — it names what the host's
	// owner has to install.
	refusal string
}

// bootstrapRecipes is keyed by the tool names remoteMutationTools produces. npx
// and dotnet have no row: they come with a runtime, and a runtime is installed at
// the version the repo pins (see planRuntime), never from a recipe.
var bootstrapRecipes = map[string]bootstrapRecipe{
	"gremlins": {
		runtime: "go",
		argv:    []string{"go", "install", gremlinsPin},
	},
	// The host lock's tool is a system package, not something a Go toolchain
	// installs.
	remote.LockTool: {
		refusal: "flock is part of util-linux — install it with the host's package manager (bootstrap does not install system packages)",
	},
}

// bootstrapProbeSet is every binary bootstrap asks a host about: the tools
// themselves plus the runtimes behind them (see runtimeNames).
//
// Runtimes are probed alongside the tools in ONE round trip: a second probe
// would be a second chance for the host to change underneath the answer.
//
// Extracted so the command's host RESOLUTION and the plan ask the same
// question. A private derivation on either side drifts, and the drift shows up
// as bootstrap provisioning for a probe set nothing else agrees with.
func bootstrapProbeSet(tools []string) []string {
	return dedupeTools(append(append([]string{}, tools...), runtimeNames(tools)...))
}

// planRemoteBootstrap decides what bootstrap would do to a host, without doing
// any of it.
//
// The tool set comes from remoteProbeTools — the same function doctor's Remote
// section reads — so a repo whose [mutation].adapters allowlist selects one
// adapter never has bootstrap planning for another, and a lane's toolchain is
// planned from the SAME derivation the run uses. Two surfaces disagreeing about
// which tools a repo needs is the failure this shares the function to prevent,
// and the shape it takes is doctor passing on a host the run then falls back
// from.
//
// ready is the host's answer over bootstrapProbeSet, taken by the CALLER. It
// arrives here rather than being probed here because resolving which host to
// bootstrap now walks the pool (c-2), and that walk already probed every
// candidate: probing again would be a second round trip per host, and a second
// chance for the host to change underneath the answer. One probe covers
// adapters and lanes together — a host's readiness for lanes and for mutation
// is one question with one answer.
//
// A transport failure never reaches here at all: the walk returns it as an
// error, so a host that could not be reached produces no plan rather than a
// plan whose every step claims the tool is absent — which would propose
// installing a whole toolchain onto a machine that is merely down.
//
// The runtimes come first, because the tools are installed with them. Planning
// asks a runtime's publisher which release to install, and only for a runtime
// that has to be installed. A publisher that does not answer fails that one step
// and no other.
func planRemoteBootstrap(ctx context.Context, root string, p *project.Project, ready remote.Readiness) ([]bootstrapStep, error) {
	tools, needBy, laneBy := remoteProbeTools(p)
	if len(tools) == 0 {
		return nil, nil
	}
	b := bootstrapPlanner{
		root: root, repoDir: filepath.Dir(root), p: p,
		missing:   map[string]bool{},
		installed: map[string]remote.Installed{},
		verdicts:  map[toolchain.Runtime]runtimeVerdict{},
		hosts:     map[toolchain.Runtime]remote.RuntimeCopy{},
	}
	for _, m := range ready.Missing {
		b.missing[m] = true
	}
	for _, r := range ready.Runtimes {
		b.hosts[toolchain.Runtime(r.Name)] = r.Host
	}
	for _, i := range ready.Installed {
		if i.Kind == remote.InstalledTool {
			b.installed[i.Name] = i
		}
	}

	var steps []bootstrapStep
	for _, v := range judgeRuntimes(tools, b.repoDir, p.Mutation.Stryker.Workdir, ready) {
		v = resolveRuntime(ctx, v, ready)
		b.verdicts[v.Runtime] = v
		// Attributed to the first tool that needs it.
		first := tools[slices.IndexFunc(tools, func(tool string) bool {
			rt, ok := runtimeFor(tool)
			return ok && rt == v.Runtime
		})]
		step := bootstrapStep{Tool: string(v.Runtime), Adapter: needBy[first], Lane: laneBy[first]}
		planRuntime(v, &step)
		steps = append(steps, step)
	}
	for _, tool := range tools {
		step := bootstrapStep{Tool: tool, Adapter: needBy[tool], Lane: laneBy[tool]}
		if rt, ok := toolRuntimes[tool]; ok {
			lacks := b.lacksProgram(tool, b.verdicts[rt])
			if lacks == "" {
				continue
			}
			// The lane's own line, if it declares one, says how to get the program.
			if lane, err := findLane(p, step.Lane); err != nil || strings.TrimSpace(lane.Install) == "" {
				step.Refusal = lacks
				steps = append(steps, step)
				continue
			}
		}
		b.planTool(&step)
		steps = append(steps, step)
	}
	return steps, nil
}

// planRuntime fills in the step of one runtime.
func planRuntime(v runtimeVerdict, step *bootstrapStep) {
	switch v.Action {
	case runtimeMatch:
		step.Present = true
		step.Note = v.String()
	case runtimeRefused:
		step.Refusal = v.Refusal.Error()
	default:
		step.Runtime = &v
	}
}

// bootstrapPlanner is what the steps of one host are planned from.
type bootstrapPlanner struct {
	root, repoDir string
	p             *project.Project
	missing       map[string]bool
	// installed is the host's record of the tools dross installed, by name.
	installed map[string]remote.Installed
	verdicts  map[toolchain.Runtime]runtimeVerdict
	// hosts is the host's own copy of each runtime.
	hosts map[toolchain.Runtime]remote.RuntimeCopy
}

// lacksProgram is why no built-in step supplies a program that comes with a
// runtime, or empty when the runtime's own step says all there is to say.
//
// What is left is a runtime that stays as it is and is there without the program,
// as where a distribution packages npm apart from Node.
func (b bootstrapPlanner) lacksProgram(tool string, v runtimeVerdict) string {
	if tool == string(v.Runtime) || !b.missing[tool] || v.Installs() || v.Action == runtimeRefused && !v.OnHost {
		return ""
	}
	return fmt.Sprintf("%s comes with %s, and the %s on the host does not have it — install it there", tool, v.Runtime, v.Runtime)
}

// unfinished reports whether dross's last change of a tool was cut off. The tool
// may then be there or not, and either way it is not installed.
func (b bootstrapPlanner) unfinished(tool string) bool {
	row, ours := b.installed[tool]
	return ours && row.Unfinished()
}

// cannotFinish refuses a tool that is unfinished and that no built-in recipe
// installs any more. A lane's own line does not touch the tool's row, so the tool
// would stay unfinished however often the line ran.
const cannotFinish = "dross's last change of it did not finish, and dross's own recipe no longer installs it — " +
	"run `dross remote clean --apply`, which removes everything dross installed there, and then `dross remote bootstrap --apply`"

// planTool fills in the step of one tool that no runtime's step brings.
//
// A tool is replaced only when dross installed it, which the host's record says.
// One that is there and not in the record belongs to the host, at any version.
func (b bootstrapPlanner) planTool(step *bootstrapStep) {
	var lane project.TestLane
	var install installStep
	if step.Lane != "" {
		var err error
		if lane, err = findLane(b.p, step.Lane); err != nil {
			// Unreachable in practice — the name came from this project's own
			// lanes — but fail closed rather than plan an install for a lane
			// nothing declares.
			step.Refusal = err.Error()
			return
		}
		install = resolveInstall(step.Tool, lane.Install)
	} else {
		r := bootstrapRecipes[step.Tool]
		install = installStep{Runtime: r.runtime, Argv: r.argv, Refusal: r.refusal}
		if r.argv == nil && r.refusal == "" {
			// Fail closed: a tool nobody wrote a recipe for is refused by name
			// rather than silently skipped, so adding an adapter cannot quietly
			// add an unprovisionable tool.
			install.Refusal = fmt.Sprintf("no install recipe for %q — bootstrap will not guess one", step.Tool)
		}
	}
	there := !b.missing[step.Tool]
	if len(install.Argv) > 0 {
		b.planRecipe(install, there, step)
		return
	}
	switch {
	case b.unfinished(step.Tool):
		step.Refusal = cannotFinish
	case there:
		step.Present = true
	case install.Unknown:
		step.Unknown = true
		step.Note = install.Note
	case install.Refusal != "":
		step.Refusal = install.Refusal
	default:
		b.planLine(lane, install, step)
	}
}

// planRecipe plans a tool with a built-in recipe, at the version the repo pins or
// else the one dross ships.
func (b bootstrapPlanner) planRecipe(install installStep, there bool, step *bootstrapStep) {
	row, ours := b.installed[step.Tool]
	if there && !ours {
		step.Present = true
		return
	}
	last := len(install.Argv) - 1
	spec := install.Argv[last]
	pin, pinned, err := toolchain.ReadTool(step.Tool, b.repoDir)
	if err != nil {
		step.Refusal = err.Error()
		return
	}
	chosenBy := "the version dross ships"
	if pinned {
		spec, chosenBy = pin.Spec, "pinned by "+pin.File
	}
	rt := toolchain.Runtime(install.Runtime)
	if there && row.Spec == spec && stillServes(b.verdicts[rt], row.With) {
		step.Present = true
		return
	}
	if step.Refusal = b.lacksRuntime(rt); step.Refusal != "" {
		return
	}
	with := b.runtimeAfter(rt)
	if with == "" && b.verdicts[rt].Err == nil {
		step.Refusal = fmt.Sprintf("the %s on the host does not say which version it is, so there is no telling what %s would be installed with", rt, step.Tool)
		return
	}
	version := spec[strings.LastIndex(spec, "@")+1:]
	step.Needs = []toolchain.Runtime{rt}
	step.Argv = append(append([]string{}, install.Argv[:last]...), spec)
	step.Package = &remote.ToolInstall{Name: step.Tool, Version: version, Runtime: install.Runtime, With: with, Spec: spec}
	step.Note = version + ", " + chosenBy
	if b.unfinished(step.Tool) {
		step.Note += "; dross's last change of it did not finish"
	}
}

// runtimeAfter is the version of rt that runs on the host get once its own step is
// done, or empty when that is not known.
func (b bootstrapPlanner) runtimeAfter(rt toolchain.Runtime) string {
	v := b.verdicts[rt]
	found := v.Found
	switch {
	case v.Installs():
		return v.Release.Version // none when the lookup failed
	case v.Action == runtimeRetire:
		found = foundVersion(v.Pin, b.hosts[rt])
	}
	if found == unreadable {
		return ""
	}
	return found
}

// planLine plans a lane's own install line.
//
// Consent is resolved HERE rather than at the exec site, so an ungranted
// declared line reports as a REFUSAL — the two have different remedies, and
// bootstrap must not become a way around the gate the lane-scoped verb enforces.
func (b bootstrapPlanner) planLine(lane project.TestLane, install installStep, step *bootstrapStep) {
	if _, err := consent.LaneInstallConsented(localstore.GrantStore(b.root), b.repoDir, lane.Name, consent.LaneInstallLine(lane)); err != nil {
		step.Refusal = fmt.Sprintf("lane %s's install line is not trusted on this machine — read it with `dross trust --lane-install %s`", lane.Name, lane.Name)
		return
	}
	// What the line itself runs is not known. The runtimes its lane needs are, and
	// they are there before it runs.
	needs := runtimesFor(testlane.Toolchain(lane.Command, lane.Prepare, lane.Relate, lane.Toolchain))
	for _, rt := range needs {
		if step.Refusal = b.lacksRuntime(rt); step.Refusal != "" {
			return
		}
	}
	argv, err := installArgv(install)
	if err != nil {
		step.Refusal = err.Error()
		return
	}
	step.Needs = needs
	step.Argv = argv
	step.Line = install.Line
	step.Note = "lane " + lane.Name + "'s own install line, which sets the version"
}

// lacksRuntime is why nothing can be installed with rt on this host, or empty when
// something can. A runtime the repo does not pin is never installed, but the
// host's own copy of it can still be used.
func (b bootstrapPlanner) lacksRuntime(rt toolchain.Runtime) string {
	if v := b.verdicts[rt]; v.Action == runtimeRefused && !v.OnHost {
		return v.Refusal.Error()
	}
	return ""
}

// stillServes reports whether a tool dross installed with this version of a
// runtime can stay once the runtime's own step is done.
//
// Dross's copy changes only when dross changes it, so any other version than the
// tool's means that it did. The host's own copy may move at any time, and as long
// as the tool's version meets the pin that is no reason to install anything.
func stillServes(v runtimeVerdict, with string) bool {
	switch {
	case v.Action == runtimeRefused, v.Err != nil:
		return true // there is no version to go by
	case v.Installs():
		return with == v.Release.Version
	case v.Action == runtimeMatch && v.FoundIn == drossCopy:
		return with == v.Found
	}
	return v.Pin.Satisfies(with)
}

// dedupeTools collapses a probe list, keeping first-seen order. A tool asked
// for twice is one question with one answer; asking it twice would only make
// the transcript longer.
func dedupeTools(tools []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		if tool == "" || seen[tool] {
			continue
		}
		seen[tool] = true
		out = append(out, tool)
	}
	return out
}
