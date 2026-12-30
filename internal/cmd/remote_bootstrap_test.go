package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/toolchain"
)

var bootstrapTarget = remote.Target{Host: "helicon", Workdir: "/home/rivil/dross"}

// bootstrapProject builds a project whose [mutation].adapters allowlist is
// exactly adapters (empty = every adapter, which is what configuredAdapters
// means by an empty allowlist).
func bootstrapProject(adapters ...string) *project.Project {
	p := &project.Project{}
	p.Mutation.Adapters = adapters
	return p
}

// probeMissing stubs the shared seam so that exactly the named binaries are
// absent from the host.
func probeMissing(t *testing.T, missing ...string) *[]string {
	t.Helper()
	var asked []string
	absent := map[string]bool{}
	for _, m := range missing {
		absent[m] = true
	}
	fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		asked = append(asked, tools...)
		r := remote.Readiness{Cores: 10}
		for _, tool := range tools {
			if absent[tool] {
				r.Missing = append(r.Missing, tool)
			}
		}
		return r, nil
	})
	return &asked
}

// pinRuntimes makes the repo at dir pin every runtime.
func pinRuntimes(t *testing.T, dir string) {
	t.Helper()
	for _, p := range pinnedRuntimes {
		mustWrite(t, filepath.Join(dir, p.file), p.body)
	}
}

// pinnedReleases offers each runtime at the version pinRuntimes asks for. A
// runtime in down has a publisher that does not answer.
type pinnedReleases struct{ down map[toolchain.Runtime]error }

func (r pinnedReleases) Lookup(_ context.Context, pin toolchain.Pin, _ toolchain.Platform) (toolchain.Release, error) {
	if err := r.down[pin.Runtime]; err != nil {
		return toolchain.Release{}, err
	}
	for _, p := range pinnedRuntimes {
		if p.rt == pin.Runtime {
			return toolchain.Release{Runtime: p.rt, Version: p.match}, nil
		}
	}
	return toolchain.Release{}, fmt.Errorf("no release of %s", pin.Runtime)
}

// withRuntimes completes the answer of a stub that says only what is missing: the
// host has every other runtime itself, at the version pinRuntimes asks for.
func withRuntimes(r remote.Readiness, asked []string) remote.Readiness {
	if r.Runtimes != nil {
		return r
	}
	for _, p := range pinnedRuntimes {
		if name := string(p.rt); slices.Contains(asked, name) {
			on := remote.RuntimeStatus{Name: name}
			if !slices.Contains(r.Missing, name) {
				on.Host = has(p.match)
			}
			r.Runtimes = append(r.Runtimes, on)
		}
	}
	return r
}

// planBootstrapFor probes target the way the bootstrap COMMAND does — one
// question over bootstrapProbeSet — and hands the answer to the plan, for a repo
// that pins every runtime.
//
// Built from the production derivation, not a copy of it: a helper that assembled
// its own probe set would keep passing after the real one drifted.
func planBootstrapFor(t *testing.T, target remote.Target, p *project.Project) ([]bootstrapStep, error) {
	t.Helper()
	dir := t.TempDir()
	pinRuntimes(t, dir)
	withReleases(t, pinnedReleases{})
	return planBootstrapIn(t, dir, target, p)
}

// planBootstrapIn is planBootstrapFor for the repo at dir, with whatever it pins.
func planBootstrapIn(t *testing.T, dir string, target remote.Target, p *project.Project) ([]bootstrapStep, error) {
	t.Helper()
	tools, _, _ := remoteProbeTools(p)
	probe := bootstrapProbeSet(tools)
	ready, err := remoteProbeFn(target, probe)
	if err != nil {
		return nil, fmt.Errorf("cannot plan a bootstrap for %s: %w", target.Host, err)
	}
	return planRemoteBootstrap(context.Background(), filepath.Join(dir, ".dross"), p, withRuntimes(ready, probe))
}

func stepFor(steps []bootstrapStep, tool string) (bootstrapStep, bool) {
	for _, s := range steps {
		if s.Tool == tool {
			return s, true
		}
	}
	return bootstrapStep{}, false
}

// TestPlanRefusesMissingRuntime: a missing runtime that the repo pins is no longer
// refused. It is a step of its own ahead of the tool that needs it, and names the
// version and the file. Only an unpinned one is refused (locked runtime_install).
func TestPlanRefusesMissingRuntime(t *testing.T) {
	probeMissing(t, "gremlins", "go")

	steps, err := planBootstrapFor(t, bootstrapTarget, bootstrapProject("gremlins"))
	if err != nil {
		t.Fatal(err)
	}
	at := func(tool string) int {
		return slices.IndexFunc(steps, func(s bootstrapStep) bool { return s.Tool == tool })
	}
	if at("go") < 0 || at("gremlins") < at("go") {
		t.Fatalf("want a go step and then a gremlins step: %+v", steps)
	}
	v := steps[at("go")].Runtime
	if v == nil || v.Action != runtimeInstall || v.Release.Version != "1.27.5" || v.Pin.File != "go.mod" {
		t.Errorf("the go step does not install what go.mod pins: %+v", steps[at("go")])
	}
	s := steps[at("gremlins")]
	if s.Refusal != "" || s.Present || !slices.Equal(s.Argv, []string{"go", "install", gremlinsPin}) {
		t.Errorf("gremlins is not planned behind go: %+v", s)
	}
	if !slices.Equal(s.Needs, []toolchain.Runtime{toolchain.Go}) {
		t.Errorf("gremlins needs %v, want go", s.Needs)
	}

	// The same host for a repo with no go.mod.
	steps, err = planBootstrapIn(t, t.TempDir(), bootstrapTarget, bootstrapProject("gremlins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"go", "gremlins"} {
		if s, _ := stepFor(steps, tool); !strings.Contains(s.Refusal, "go.mod") || s.Argv != nil || s.Runtime != nil {
			t.Errorf("%s: want a refusal naming go.mod: %+v", tool, s)
		}
	}
}

// TestPlanInstallsAdapterIntoAnExistingRuntime: the other side of the same
// line. gremlins is a Go PACKAGE, and installing it into a toolchain that is
// already there is the same `go install` the local developer ran.
func TestPlanInstallsAdapterIntoAnExistingRuntime(t *testing.T) {
	probeMissing(t, "gremlins") // go is present

	steps, err := planBootstrapFor(t, bootstrapTarget, bootstrapProject("gremlins"))
	if err != nil {
		t.Fatal(err)
	}
	s, _ := stepFor(steps, "gremlins")
	if s.Refusal != "" {
		t.Errorf("refused with a runtime present: %q", s.Refusal)
	}
	if len(s.Argv) == 0 {
		t.Fatal("no install planned for a missing adapter package")
	}
	if s.Argv[0] != "go" || s.Argv[1] != "install" {
		t.Errorf("argv = %v, want a `go install`", s.Argv)
	}
	// Pinned, not @latest: two hosts bootstrapped a week apart must run the
	// same mutator, and an unpinned spec is a supply-chain hole.
	last := s.Argv[len(s.Argv)-1]
	if strings.HasSuffix(last, "@latest") || !strings.Contains(last, "@v") {
		t.Errorf("install spec %q is not pinned to a version", last)
	}
}

// TestPlanSkipsPresentTools: a second bootstrap over a provisioned host plans
// nothing. A verb that reinstalled on every run would make `--apply` unsafe to
// repeat, which is the property that lets ship or a script call it.
func TestPlanSkipsPresentTools(t *testing.T) {
	probeMissing(t) // nothing missing

	steps, err := planBootstrapFor(t, bootstrapTarget, bootstrapProject("gremlins", "stryker", "stryker-net"))
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) == 0 {
		t.Fatal("no steps planned at all — the tool set is empty")
	}
	for _, s := range steps {
		if !s.Present {
			t.Errorf("%s: not marked present on a fully provisioned host (%+v)", s.Tool, s)
		}
		if len(s.Argv) != 0 || s.Refusal != "" {
			t.Errorf("%s: a present tool carries work: argv=%v refusal=%q", s.Tool, s.Argv, s.Refusal)
		}
	}
}

// TestPlanUsesConfiguredAdapters: bootstrap and doctor must never disagree
// about which adapters a repo has, so both read remoteMutationTools. A second,
// slightly different tool list is how bootstrap ends up provisioning for an
// adapter that never runs.
func TestPlanUsesConfiguredAdapters(t *testing.T) {
	for _, adapters := range [][]string{
		{"gremlins"},
		{"stryker"},
		{"gremlins", "stryker-net"},
		nil, // empty allowlist = every adapter
	} {
		name := strings.Join(adapters, "+")
		if name == "" {
			name = "empty allowlist"
		}
		t.Run(name, func(t *testing.T) {
			p := bootstrapProject(adapters...)
			probeMissing(t)

			steps, err := planBootstrapFor(t, bootstrapTarget, p)
			if err != nil {
				t.Fatal(err)
			}
			// Doctor's adapter set, with the runtime in place of a program that
			// comes with it, plus the host lock's tool, which every remote
			// mutation leg needs regardless of adapter.
			tools, _ := remoteMutationTools(p)
			want := append([]string{remote.LockTool}, runtimeNames(tools)...)
			for _, tool := range tools {
				if _, comes := toolRuntimes[tool]; !comes {
					want = append(want, tool)
				}
			}
			var got []string
			for _, s := range steps {
				got = append(got, s.Tool)
			}
			sort.Strings(want)
			sort.Strings(got)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("planned for %v, want doctor's %v", got, want)
			}
		})
	}
}

// TestPlanStepsNameTheirTool: a step is in exactly one state. One in none is a
// tool the run would silently skip; one in two is a plan that contradicts itself.
func TestPlanStepsNameTheirTool(t *testing.T) {
	for _, missing := range [][]string{
		{},
		{"gremlins"},
		{"gremlins", "go"},
		{"npx"},
		{"dotnet"},
		{"gremlins", "npx", "dotnet", "go"},
	} {
		t.Run(strings.Join(missing, "+"), func(t *testing.T) {
			probeMissing(t, missing...)

			steps, err := planBootstrapFor(t, bootstrapTarget, bootstrapProject())
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range steps {
				if s.Tool == "" {
					t.Errorf("a step names no tool: %+v", s)
				}
				if s.Adapter == "" && s.Tool != remote.LockTool {
					t.Errorf("%s: no adapter named — the reader cannot tell why the host needs it", s.Tool)
				}
				if s.Tool == remote.LockTool && s.origin() != "host lock" {
					t.Errorf("%s: origin = %q, want the host lock named", s.Tool, s.origin())
				}
				has := 0
				if s.Present {
					has++
				}
				if len(s.Argv) > 0 {
					has++
				}
				if s.Runtime != nil {
					has++
				}
				if s.Refusal != "" {
					has++
				}
				if has != 1 {
					t.Errorf("%s: %d of present/argv/runtime/refusal set, want exactly 1: %+v", s.Tool, has, s)
				}
			}
		})
	}
}

// TestPlanRefusesRuntimeTools: npx and dotnet come with a runtime, so neither is
// ever installed by a command. The runtime is a step under its own name, and is
// refused, naming the file to add, when the repo does not pin it.
func TestPlanRefusesRuntimeTools(t *testing.T) {
	probeMissing(t, "npx", "node", "dotnet")
	p := bootstrapProject("stryker", "stryker-net")

	pinned, err := planBootstrapFor(t, bootstrapTarget, p)
	if err != nil {
		t.Fatal(err)
	}
	unpinned, err := planBootstrapIn(t, t.TempDir(), bootstrapTarget, p)
	if err != nil {
		t.Fatal(err)
	}
	for _, steps := range [][]bootstrapStep{pinned, unpinned} {
		if s, ok := stepFor(steps, "npx"); ok {
			t.Errorf("npx has a step beside node's: %+v", s)
		}
	}
	for runtime, file := range map[string]string{"node": ".nvmrc", "dotnet": "global.json"} {
		if s, _ := stepFor(pinned, runtime); s.Runtime == nil || !s.Runtime.Installs() || s.Runtime.Pin.File != file {
			t.Errorf("%s: want an install of what %s pins: %+v", runtime, file, s)
		}
		if s, _ := stepFor(unpinned, runtime); s.Runtime != nil || s.Argv != nil || !strings.Contains(s.Refusal, file) {
			t.Errorf("%s: want a refusal naming %s: %+v", runtime, file, s)
		}
	}
}

// TestPlanRefusesAProgramItsRuntimeLacks: the host's node is the pinned one and
// stays, so nothing dross does would bring npx.
func TestPlanRefusesAProgramItsRuntimeLacks(t *testing.T) {
	probeMissing(t, "npx")
	steps, err := planBootstrapFor(t, bootstrapTarget, bootstrapProject("stryker"))
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := stepFor(steps, "node"); !s.Present {
		t.Errorf("the pinned node is there: %+v", s)
	}
	if s, _ := stepFor(steps, "npx"); !strings.Contains(s.Refusal, "npx comes with node") {
		t.Errorf("a missing npx is not reported: %+v", s)
	}
}

// TestPlanTransportFailureIsNotMissingTools: a host that could not be reached
// told us nothing. Reporting it as "every tool is absent" would propose
// installing a whole toolchain onto a machine that is merely down.
func TestPlanTransportFailureIsNotMissingTools(t *testing.T) {
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{}, fmt.Errorf("ssh: connect: %w", remote.ErrTransport)
	})

	steps, err := planBootstrapFor(t, bootstrapTarget, bootstrapProject())
	if err == nil {
		t.Fatalf("an unreachable host produced a plan: %+v", steps)
	}
	if !errors.Is(err, remote.ErrTransport) {
		t.Errorf("err = %v, want the transport class preserved", err)
	}
	if !strings.Contains(err.Error(), bootstrapTarget.Host) {
		t.Errorf("err = %v, want the host named", err)
	}
	if len(steps) != 0 {
		t.Errorf("an unreachable host returned %d step(s)", len(steps))
	}
}

// TestPlanProbesRuntimesInOneRoundTrip: the runtimes are probed alongside the
// tools. A second probe would be a second chance for the host to change
// underneath the answer, and would double the latency of the common case.
func TestPlanProbesRuntimesInOneRoundTrip(t *testing.T) {
	asked := probeMissing(t)

	if _, err := planBootstrapFor(t, bootstrapTarget, bootstrapProject("gremlins")); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(*asked, ",")
	for _, want := range []string{"gremlins", "go"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the probe did not ask about %q: %v", want, *asked)
		}
	}
}

// TestPlanUnknownToolFailsClosed: a tool nobody wrote a recipe for is refused
// by name, never silently skipped. Adding an adapter must not quietly add an
// unprovisionable tool that bootstrap reports nothing about.
func TestPlanUnknownToolFailsClosed(t *testing.T) {
	orig := bootstrapRecipes
	bootstrapRecipes = map[string]bootstrapRecipe{} // every tool now unknown
	t.Cleanup(func() { bootstrapRecipes = orig })
	probeMissing(t, "gremlins")

	steps, err := planBootstrapFor(t, bootstrapTarget, bootstrapProject("gremlins"))
	if err != nil {
		t.Fatal(err)
	}
	s, _ := stepFor(steps, "gremlins")
	if s.Refusal == "" {
		t.Fatal("a tool with no recipe produced no refusal — it would be silently skipped")
	}
	if !strings.Contains(s.Refusal, "gremlins") {
		t.Errorf("the refusal does not name the tool: %q", s.Refusal)
	}
}

// TestBootstrapRefusesToInstallFlock: the lock's tool is a system package —
// util-linux — and the locked install_scope line puts it with the runtimes:
// named, never `go install`ed.
func TestBootstrapRefusesToInstallFlock(t *testing.T) {
	probeMissing(t, "flock")
	steps, err := planBootstrapFor(t, bootstrapTarget, bootstrapProject("gremlins"))
	if err != nil {
		t.Fatal(err)
	}
	s, ok := stepFor(steps, "flock")
	if !ok {
		t.Fatalf("no flock step in %+v", steps)
	}
	if s.Argv != nil {
		t.Errorf("bootstrap would run %v for flock", s.Argv)
	}
	if !strings.Contains(s.Refusal, "util-linux") {
		t.Errorf("the refusal does not name util-linux: %q", s.Refusal)
	}

	probeMissing(t)
	steps, err = planBootstrapFor(t, bootstrapTarget, bootstrapProject("gremlins"))
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := stepFor(steps, "flock"); !s.Present {
		t.Errorf("flock present on the host is not a Present step: %+v", s)
	}
}

// TestPlanJudgesAToolByItsRecord: what dross installed is replaced when the wanted
// version or the runtime behind it moves, and at no other time. What it did not
// install is left alone.
func TestPlanJudgesAToolByItsRecord(t *testing.T) {
	const newer = "github.com/go-gremlins/gremlins/cmd/gremlins@v0.7.0"
	none := remote.RuntimeCopy{}
	row := func(spec, with string) []remote.Installed {
		_, version, _ := strings.Cut(spec, "@")
		return []remote.Installed{{Kind: remote.InstalledTool, Name: "gremlins", Version: version, Spec: spec, With: with}}
	}
	requires := "require github.com/go-gremlins/gremlins v0.7.0\n"
	for _, tc := range []struct {
		name        string
		goMod       string
		host, dross remote.RuntimeCopy
		installed   []remote.Installed
		gone        bool
		want        string // the spec to install, or empty for a tool that stays
	}{
		{"nothing moved", "go 1.27.5\n", none, has("1.27.5"), row(gremlinsPin, "1.27.5"), false, ""},
		{"the repo pins another version", "go 1.27.5\n" + requires, none, has("1.27.5"), row(gremlinsPin, "1.27.5"), false, newer},
		{"the repo's version is there", "go 1.27.5\n" + requires, none, has("1.27.5"), row(newer, "1.27.5"), false, ""},
		{"the repo no longer pins it", "go 1.27.5\n", none, has("1.27.5"), row(newer, "1.27.5"), false, gremlinsPin},
		{"dross's Go is to be replaced", "go 1.27.5\n", none, has("1.27.4"), row(gremlinsPin, "1.27.4"), false, gremlinsPin},
		{"dross's Go was replaced and the tool was not", "go 1.27\n", none, has("1.27.5"), row(gremlinsPin, "1.27.4"), false, gremlinsPin},
		{"dross's Go gives way to the host's", "go 1.27.5\n", has("1.27.5"), has("1.27.4"), row(gremlinsPin, "1.27.4"), false, gremlinsPin},
		{"the host's Go moved within the pin", "go 1.27\n", has("1.27.5"), none, row(gremlinsPin, "1.27.4"), false, ""},
		{"recorded but gone", "go 1.27.5\n", none, has("1.27.5"), row(gremlinsPin, "1.27.5"), true, gremlinsPin},
		{"the host's own", "go 1.27.5\n" + requires, has("1.27.5"), none, nil, false, ""},
		{"the host's own beside a new Go", "go 1.27.5\n" + requires, has("1.24.1"), none, nil, false, ""},
		{"a lane's line of that name is no record of it", "go 1.27.5\n" + requires, has("1.27.5"), none,
			[]remote.Installed{{Kind: remote.InstalledLine, Name: "gremlins", Spec: "make gremlins"}}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "go.mod"), "module x\n\n"+tc.goMod)
			withReleases(t, pinnedReleases{})
			ready := remote.Readiness{Installed: tc.installed, Runtimes: []remote.RuntimeStatus{{Name: "go", Host: tc.host, Dross: tc.dross}}}
			if tc.gone {
				ready.Missing = []string{"gremlins"}
			}
			steps, err := planRemoteBootstrap(context.Background(), filepath.Join(dir, ".dross"), bootstrapProject("gremlins"), ready)
			if err != nil {
				t.Fatal(err)
			}
			s, _ := stepFor(steps, "gremlins")
			if tc.want == "" {
				if !s.Present || s.Argv != nil {
					t.Errorf("got %+v, want the tool left alone", s)
				}
				return
			}
			if want := []string{"go", "install", tc.want}; s.Present || !slices.Equal(s.Argv, want) {
				t.Errorf("got %+v, want %v", s, want)
			}
		})
	}
	if bootstrapRecipes["gremlins"].argv[2] != gremlinsPin {
		t.Error("planning a repo's own version changed the table")
	}
}

// TestPlanJudgesALaneToolByItsRecord: a tool from the lanes' table is held to its
// record as an adapter's is.
func TestPlanJudgesALaneToolByItsRecord(t *testing.T) {
	const repoSpec = "honnef.co/go/tools/cmd/staticcheck@v0.6.1"
	for _, tc := range []struct {
		name, requires, goInT string
		want                  string // the spec to install, or empty for a tool that stays
	}{
		{"nothing moved", "", "1.27.5", ""},
		{"dross's Go is to be replaced", "", "1.27.4", staticcheckPin},
		{"the repo pins another version", "\nrequire honnef.co/go/tools v0.6.1\n", "1.27.5", repoSpec},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			mustWrite(t, filepath.Join(dir, "go.mod"), "module x\n\ngo 1.27.5\n"+tc.requires)
			withReleases(t, pinnedReleases{})
			p := bootstrapProject("gremlins")
			p.Runtime.TestLane = []project.TestLane{{Name: "lint", Command: "staticcheck ./..."}}
			_, version, _ := strings.Cut(staticcheckPin, "@")
			ready := remote.Readiness{
				Runtimes: []remote.RuntimeStatus{{Name: "go", Dross: has(tc.goInT)}},
				Installed: []remote.Installed{{
					Kind: remote.InstalledTool, Name: "staticcheck", Version: version, Spec: staticcheckPin, With: tc.goInT,
				}},
			}
			steps, err := planRemoteBootstrap(context.Background(), filepath.Join(dir, ".dross"), p, ready)
			if err != nil {
				t.Fatal(err)
			}
			s, _ := stepFor(steps, "staticcheck")
			if s.Lane != "lint" {
				t.Fatalf("got %+v, want a step for the lane", s)
			}
			if tc.want == "" {
				if !s.Present || s.Argv != nil {
					t.Errorf("got %+v, want the tool left alone", s)
				}
				return
			}
			if want := []string{"go", "install", tc.want}; s.Present || !slices.Equal(s.Argv, want) {
				t.Errorf("got %+v, want %v", s, want)
			}
		})
	}
}

// TestPlanRefusesAToolWhosePinCannotBeRead: the shipped version must not stand in
// for one the repo asks for and dross cannot read.
func TestPlanRefusesAToolWhosePinCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "go.mod"), "module x\n\ngo 1.27.5\n\nrequire (\n")
	probeMissing(t, "gremlins")
	steps, err := planBootstrapIn(t, dir, bootstrapTarget, bootstrapProject("gremlins"))
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := stepFor(steps, "gremlins"); s.Argv != nil || !strings.Contains(s.Refusal, "go.mod") {
		t.Errorf("got %+v, want a refusal naming go.mod", s)
	}
}
