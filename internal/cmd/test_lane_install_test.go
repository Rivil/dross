package cmd

// `dross test lane install` — the verb that owns both sides.
//
// The side it chose is asserted on CALL COUNTS rather than on prose: a header
// naming the host while the local seam fires is exactly the bug prose cannot
// catch, and it is the bug that provisions the wrong machine.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/remote"
)

// mustGrantLaneInstall consents to a lane's declared install line on this
// machine, through the real verb rather than the store — the gate is behaviour
// under test everywhere else, so a fixture that wrote around it could pass while
// the verb was broken.
func mustGrantLaneInstall(t *testing.T, name string) {
	t.Helper()
	if err := runCmd(t, Trust(), "--lane-install", name); err != nil {
		t.Fatalf("dross trust --lane-install %s: %v", name, err)
	}
}

// probeWithRuntimes stubs a host that lacks missing and has every other tool, the
// runtimes included, and says which version those are.
func probeWithRuntimes(t *testing.T, missing ...string) {
	t.Helper()
	fakeProbe(t, func(_ remote.Target, asked []string) (remote.Readiness, error) {
		return withRuntimes(remote.Readiness{Cores: 8, Missing: missing}, asked), nil
	})
}

// installLane runs `dross test lane install` and returns its report.
func installLane(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out string
	err := runCmdCapturing(t, &out, Test(), append([]string{"lane", "install"}, args...)...)
	return out, err
}

// laneInstallVerbFixture is a granted repo with one lane whose toolchain is
// `pnpm`, plus recording stubs for both install seams.
//
// hostMissing is what the granted host's probe reports absent; localMissing is
// what this machine lacks. Two independent knobs, because every side-selection
// case here is a different combination of the two.
func laneInstallVerbFixture(t *testing.T, lanes string, hostMissing, localMissing []string) (remoteCalls, localCalls *int) {
	t.Helper()
	grantedLaneFixture(t, lanes)
	installLaneLookPath(t, localMissing...)
	probeWithRuntimes(t, hostMissing...)
	return installSeamRecorder(t)
}

const pnpmLane = `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "pnpm test"`

// TestInstallActsOnTheSideWithTheGap is c-6, asserted in both directions on
// call counts. A verb that always reached one seam would satisfy either half
// alone.
func TestInstallActsOnTheSideWithTheGap(t *testing.T) {
	t.Run("gap on the host", func(t *testing.T) {
		rn, ln := laneInstallVerbFixture(t, pnpmLane, []string{"pnpm"}, nil)
		var out string
		if err := runCmdCapturing(t, &out, Test(), "lane", "install", "web", "--apply"); err != nil {
			t.Fatal(err)
		}
		if *rn != 1 || *ln != 0 {
			t.Errorf("a host-side gap installed remote=%d local=%d, want 1 and 0", *rn, *ln)
		}
		if !strings.Contains(out, "helicon") {
			t.Errorf("the output does not name the machine it acted on:\n%s", out)
		}
		if strings.Contains(out, "this machine") {
			t.Errorf("a host install named this machine:\n%s", out)
		}
	})

	t.Run("gap on this machine", func(t *testing.T) {
		rn, ln := laneInstallVerbFixture(t, pnpmLane, nil, []string{"pnpm"})
		var out string
		if err := runCmdCapturing(t, &out, Test(), "lane", "install", "web", "--apply"); err != nil {
			t.Fatal(err)
		}
		if *rn != 0 || *ln != 1 {
			t.Errorf("a local gap installed remote=%d local=%d, want 0 and 1", *rn, *ln)
		}
		if !strings.Contains(out, "this machine") {
			t.Errorf("the output does not name the machine it acted on:\n%s", out)
		}
	})
}

// TestBothMachinesMissingInstallsOnTheHost: the side the lane would have RUN on
// wins, rather than whichever branch happens to be checked first. A refusal
// there would send the user to install by hand exactly what dross can install.
func TestBothMachinesMissingInstallsOnTheHost(t *testing.T) {
	rn, ln := laneInstallVerbFixture(t, pnpmLane, []string{"pnpm"}, []string{"pnpm"})

	var out string
	if err := runCmdCapturing(t, &out, Test(), "lane", "install", "web", "--apply"); err != nil {
		t.Fatal(err)
	}
	if *rn != 1 || *ln != 0 {
		t.Errorf("both machines missing installed remote=%d local=%d, want the HOST", *rn, *ln)
	}
	if !strings.Contains(out, "helicon") {
		t.Errorf("the output does not name the host it provisioned:\n%s", out)
	}
}

// TestFailedProbeInstallsNowhere: a probe that failed told us nothing about
// either machine. A local install firing on the strength of an unanswered probe
// provisions the wrong machine on no evidence at all.
func TestFailedProbeInstallsNowhere(t *testing.T) {
	grantedLaneFixture(t, pnpmLane)
	installLaneLookPath(t, "pnpm")
	log := &runLog{}
	log.probeSeam(t, nil, remoteTransportErr())
	rn, ln := installSeamRecorder(t)

	err := runCmd(t, Test(), "lane", "install", "web", "--apply")
	if err == nil {
		t.Fatal("a failed probe was treated as an answer")
	}
	if *rn != 0 || *ln != 0 {
		t.Errorf("a failed probe still installed: remote=%d local=%d", *rn, *ln)
	}
	if !strings.Contains(err.Error(), "helicon") {
		t.Errorf("the failure does not name the host that did not answer: %v", err)
	}
}

// TestInstallIsDryRunByDefault is c-5's first half. The preview still has to
// show the argv, or a dry run is a verb that prints nothing useful and gets
// skipped straight to --apply.
func TestInstallIsDryRunByDefault(t *testing.T) {
	rn, ln := laneInstallVerbFixture(t, pnpmLane, []string{"pnpm"}, nil)

	var out string
	if err := runCmdCapturing(t, &out, Test(), "lane", "install", "web"); err != nil {
		t.Fatal(err)
	}
	if *rn != 0 || *ln != 0 {
		t.Fatalf("a dry run installed: remote=%d local=%d", *rn, *ln)
	}
	if !strings.Contains(out, "npm install -g pnpm") {
		t.Errorf("the dry run does not print what it would run:\n%s", out)
	}
	if !strings.Contains(out, "--apply") {
		t.Errorf("the dry run does not end with the --apply hint:\n%s", out)
	}
}

// TestATestFallbackInstallsNothing is c-5's other half — "never as a side
// effect". Asserted through a full `dross test --files` run that DOES fall
// back, with both install counters read afterwards.
func TestATestFallbackInstallsNothing(t *testing.T) {
	grantedLaneFixture(t, pnpmLane)
	installLaneLookPath(t)
	log := &runLog{}
	log.probeSeam(t, []string{"pnpm"}, nil)
	log.spawnSeam(t)
	installSpawnRecorder(t, nil)
	rn, ln := installSeamRecorder(t)

	var out string
	if err := runCmdCapturing(t, &out, Test(), "--files", "web/app.ts"); err != nil {
		t.Fatalf("dross test --files: %v", err)
	}
	if !strings.Contains(out, "fallback") {
		t.Fatalf("the fixture did not fall back, so it proves nothing:\n%s", out)
	}
	if *rn != 0 || *ln != 0 {
		t.Errorf("a fallback installed as a side effect: remote=%d local=%d", *rn, *ln)
	}
}

// TestLocalFlagForcesThisMachine is locked install_local_override: the escape
// hatch for a granted host that is up but is not the machine the user wants
// provisioned.
func TestLocalFlagForcesThisMachine(t *testing.T) {
	rn, ln := laneInstallVerbFixture(t, pnpmLane, []string{"pnpm"}, []string{"pnpm"})

	var out string
	if err := runCmdCapturing(t, &out, Test(), "lane", "install", "web", "--apply", "--local"); err != nil {
		t.Fatal(err)
	}
	if *ln != 1 || *rn != 0 {
		t.Errorf("--local installed remote=%d local=%d, want this machine", *rn, *ln)
	}
	if !strings.Contains(out, "this machine") {
		t.Errorf("--local did not name this machine:\n%s", out)
	}
	if strings.Contains(out, "helicon") {
		t.Errorf("--local still named the host:\n%s", out)
	}
}

// TestVerbRefusesAnUngrantedDeclaredLine: refused before ANY I/O, so an
// ungranted line does not even earn a connection to another machine.
func TestVerbRefusesAnUngrantedDeclaredLine(t *testing.T) {
	grantedLaneFixture(t, `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "pnpm test"
install = "corepack enable pnpm"`)
	installLaneLookPath(t, "pnpm")
	log := &runLog{}
	log.probeSeam(t, []string{"pnpm"}, nil)
	rn, ln := installSeamRecorder(t)

	err := runCmd(t, Test(), "lane", "install", "web", "--apply")
	if err == nil {
		t.Fatal("an ungranted declared install line was accepted")
	}
	if *rn != 0 || *ln != 0 {
		t.Errorf("a refused install still reached a seam: remote=%d local=%d", *rn, *ln)
	}
	if log.probes != 0 {
		t.Errorf("an ungranted line was probed for anyway (%d probes) — refused before ANY I/O", log.probes)
	}
	if !strings.Contains(err.Error(), "corepack enable pnpm") {
		t.Errorf("the refusal does not print the line: %v", err)
	}
	if !strings.Contains(err.Error(), "dross trust --lane-install web") {
		t.Errorf("the refusal does not name the fix: %v", err)
	}
}

// TestRefusalIsNotAFailedAttempt is c-8. A refusal and a failed exec have
// different remedies and only one of them is dross's to perform, so they are
// counted apart even though both exit non-zero.
func TestRefusalIsNotAFailedAttempt(t *testing.T) {
	t.Run("a runtime is refused, never attempted", func(t *testing.T) {
		rn, ln := laneInstallVerbFixture(t, `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "node run.js"`, []string{"node"}, nil)

		var out string
		err := runCmdCapturing(t, &out, Test(), "lane", "install", "web", "--apply")
		if err == nil {
			t.Fatal("a runtime refusal exited 0")
		}
		if *rn != 0 || *ln != 0 {
			t.Errorf("a refusal was attempted: remote=%d local=%d", *rn, *ln)
		}
		if !strings.Contains(out, "refused") || !strings.Contains(out, "1 refused, 0 failed") {
			t.Errorf("the refusal was not counted apart from a failure:\n%s", out)
		}
	})

	t.Run("a failed exec is counted as a failure", func(t *testing.T) {
		grantedLaneFixture(t, `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "pnpm test"
install = "corepack enable pnpm"`)
		installLaneLookPath(t, "pnpm")
		probeWithRuntimes(t, "pnpm")
		mustGrantLaneInstall(t, "web")
		rec := &execRecorder{err: fmt.Errorf("exit status 1")}
		rec.install(t)

		var out string
		err := runCmdCapturing(t, &out, Test(), "lane", "install", "web", "--apply")
		if err == nil {
			t.Fatal("a failed install exited 0")
		}
		if len(rec.argvs) != 1 || !strings.Contains(out, "0 refused, 1 failed") {
			t.Errorf("a failed exec was not counted as a failure:\n%s", out)
		}
	})
}

// TestUndeclaredToolIsReportedAndExitsZero is locked undeclared_exit. Counting
// it would make every repo with lanes and no install lines start exiting 1 on a
// command that passed the day before.
func TestUndeclaredToolIsReportedAndExitsZero(t *testing.T) {
	rn, ln := laneInstallVerbFixture(t, `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "bespoke-runner test"`, []string{"bespoke-runner"}, nil)

	var out string
	if err := runCmdCapturing(t, &out, Test(), "lane", "install", "web", "--apply"); err != nil {
		t.Fatalf("a tool with no recipe and no install line exited non-zero: %v", err)
	}
	if *rn != 0 || *ln != 0 {
		t.Errorf("an unknown tool was attempted: remote=%d local=%d", *rn, *ln)
	}
	if !strings.Contains(out, "no install line") {
		t.Errorf("the report does not name the gap:\n%s", out)
	}
	if !strings.Contains(out, "--install") {
		t.Errorf("the report does not say how to close it:\n%s", out)
	}
}

// TestLaneInstallCountsWithNoRemoteGranted: a repo with no host has its own
// report, and its counts are what a script or a reader goes by.
func TestLaneInstallCountsWithNoRemoteGranted(t *testing.T) {
	t.Run("a failed install", func(t *testing.T) {
		filesFixture(t, pnpmLane)
		refuseProbe(t, "a host was probed with none granted")
		installLaneLookPath(t, "pnpm")
		rn, _ := installSeamRecorder(t)
		ran := 0
		localInstallFn = func([]string) error { // restored by the recorder's cleanup
			ran++
			return errors.New("exit status 1")
		}

		out, err := installLane(t, "web", "--apply")
		wantExit1(t, err, out)
		if ran != 1 || *rn != 0 {
			t.Errorf("installs run: local=%d remote=%d, want 1 and 0", ran, *rn)
		}
		if !strings.Contains(out, "\n0 installed on this machine, 0 refused, 1 failed.\n") {
			t.Errorf("the failure is not counted:\n%s", out)
		}
	})

	t.Run("a tool with no recipe", func(t *testing.T) {
		filesFixture(t, `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "bespoke-runner test"`)
		refuseProbe(t, "a host was probed with none granted")
		installLaneLookPath(t, "bespoke-runner")
		rn, ln := installSeamRecorder(t)

		out, err := installLane(t, "web", "--apply")
		if err != nil {
			t.Fatalf("a tool with no recipe and no install line exited non-zero: %v", err)
		}
		if *rn != 0 || *ln != 0 {
			t.Errorf("an unknown tool was attempted: remote=%d local=%d", *rn, *ln)
		}
		if !strings.Contains(out, "\n1 tool(s) have no install recipe and no install line") {
			t.Errorf("the tool is not counted:\n%s", out)
		}
	})
}

// TestNothingToInstallExitsZero: a provisioned machine is the success case, and
// a verb that failed on "there was nothing to do" could not go in a script.
func TestNothingToInstallExitsZero(t *testing.T) {
	rn, ln := laneInstallVerbFixture(t, pnpmLane, nil, nil)

	var out string
	if err := runCmdCapturing(t, &out, Test(), "lane", "install", "web", "--apply"); err != nil {
		t.Fatalf("a fully provisioned lane exited non-zero: %v", err)
	}
	if *rn != 0 || *ln != 0 {
		t.Errorf("nothing was missing but something installed: remote=%d local=%d", *rn, *ln)
	}
	if !strings.Contains(out, "nothing to install") {
		t.Errorf("the no-op case is not reported:\n%s", out)
	}
}

// TestInstallResolvesLanesThroughTheSharedFinder: an unknown name lists the
// declared lanes exactly as `dross trust --lane` does, and does it before
// anything is probed.
func TestInstallResolvesLanesThroughTheSharedFinder(t *testing.T) {
	grantedLaneFixture(t, pnpmLane)
	installLaneLookPath(t)
	log := &runLog{}
	log.probeSeam(t, []string{"pnpm"}, nil)
	installSeamRecorder(t)

	err := runCmd(t, Test(), "lane", "install", "nope")
	if err == nil {
		t.Fatal("`lane install nope` was accepted")
	}
	for _, want := range []string{"nope", "web"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not mention %q: %v", want, err)
		}
	}
	if log.probes != 0 {
		t.Errorf("an unknown lane was probed for anyway: %d probes", log.probes)
	}
}

// TestTheOfferedInvocationResolves: the fallback line advertises `dross test
// lane install <name>`, and a transcript that offered a command the binary does
// not have would be worse than offering nothing.
func TestTheOfferedInvocationResolves(t *testing.T) {
	// Resolved through cobra's own tree, from the string the fallback prints,
	// rather than by calling the builder directly — the builder existing is not
	// the same as it being registered where the offer points.
	root := &cobra.Command{Use: "dross"}
	root.AddCommand(Test())

	offered := strings.Fields("test lane install web")
	found, _, err := root.Find(offered)
	if err != nil {
		t.Fatalf("the offered invocation does not resolve: %v", err)
	}
	if found.Name() != "install" {
		t.Errorf("`dross %s` resolved to %q, want the install command", strings.Join(offered, " "), found.Name())
	}
	if found.Flags().Lookup("apply") == nil || found.Flags().Lookup("local") == nil {
		t.Error("the resolved command is missing --apply or --local")
	}
}

// TestLaneInstallLeavesRuntimesToBootstrap: what needs a runtime that runs on the
// host do not get at the pinned version is refused, and the refusal names the
// command that sees to it. The lane's own line runs when the repo pins no version,
// since it may be what provides the runtime.
func TestLaneInstallLeavesRuntimesToBootstrap(t *testing.T) {
	const (
		bootstrap = "`dross remote bootstrap --apply`"
		web       = "[[runtime.test_lane]]\nname = \"web\"\nmatch = [\"web/**\"]\n"
		nodeLane  = web + "command = \"node run.js\"\n"
		npxLane   = web + "command = \"npx vitest\"\n"
		pnpm      = web + "command = \"pnpm test\"\n"
		line      = "install = \"make tools\"\n"
		two       = "toolchain = [\"pnpm\", \"bespoke\"]\n"
	)
	none := remote.RuntimeCopy{}
	recipe := laneInstallRecipes["pnpm"].argv
	makeTools := []string{"sh", "-c", "make tools"}
	for _, tc := range []struct {
		name        string
		lane        string
		missing     []string
		host, dross remote.RuntimeCopy
		unpinned    bool
		ran         []string // nil for a refusal
		says        []string
	}{
		{"node itself", nodeLane, []string{"node"}, none, none, false, nil, []string{"node (lane web) refused", "not on the host", ".nvmrc", bootstrap}},
		{"node itself, not pinned", nodeLane, []string{"node"}, none, none, true, nil, []string{"add an .nvmrc", bootstrap}},
		{"a program of node", npxLane, []string{"npx", "node"}, none, none, false, nil, []string{"npx (lane web) refused", "not on the host", bootstrap}},
		{"a program the host's node lacks", npxLane, []string{"npx"}, has("24.20.0"), none, false, nil, []string{"npx comes with node"}},
		{"a tool", pnpm, []string{"pnpm", "node"}, none, none, false, nil, []string{"pnpm (lane web) refused", "not on the host", bootstrap}},
		{"a tool, not pinned", pnpm, []string{"pnpm", "node"}, none, none, true, nil, []string{"add an .nvmrc", bootstrap}},
		{"a tool, and node is another version", pnpm, []string{"pnpm"}, has("20.1.0"), none, false, nil, []string{"found 20.1.0", bootstrap}},
		{"a tool, and dross's node is in the way", pnpm, []string{"pnpm"}, has("24.20.0"), has("20.1.0"), false, nil, []string{"found 20.1.0", bootstrap}},
		{"a tool, and the host's node will do", pnpm, []string{"pnpm"}, has("24.20.0"), none, false, recipe, nil},
		{"a tool, and nothing says which node", pnpm, []string{"pnpm"}, has("20.1.0"), none, true, recipe, nil},
		{"a line, not pinned", nodeLane + line, []string{"node"}, none, none, true, makeTools, nil},
		{"a line, pinned", nodeLane + line, []string{"node"}, none, none, false, nil, []string{"not on the host", bootstrap}},
		{"a line for two tools runs once", pnpm + two + line, []string{"pnpm", "bespoke"}, has("24.20.0"), none, false, makeTools, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := bootstrapLaneFixture(t, tc.lane, "gremlins")
			withReleases(t, nil) // looking for a release would panic: no runtime is installed here
			if tc.unpinned {
				unpin(t, root, ".nvmrc")
			}
			if strings.HasSuffix(tc.lane, line) {
				mustGrantLaneInstall(t, "web")
			}
			fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
				return remote.Readiness{Missing: tc.missing, Runtimes: []remote.RuntimeStatus{{Name: "node", Host: tc.host, Dross: tc.dross}}}, nil
			})
			rec := &execRecorder{}
			rec.install(t)

			dry, dryErr := installLane(t, "web")
			if len(rec.argvs) != 0 || rec.hold.taken != 0 {
				t.Errorf("a dry run ran %q and took %d lock(s)", rec.argvs, rec.hold.taken)
			}
			out, err := installLane(t, "web", "--apply")
			if tc.ran != nil {
				if err != nil || dryErr != nil || !reflect.DeepEqual(rec.argvs, [][]string{tc.ran}) {
					t.Errorf("ran %q (%v, %v), want %q alone:\n%s", rec.argvs, dryErr, err, tc.ran, out)
				}
				return
			}
			if len(rec.argvs) != 0 {
				t.Errorf("ran %q", rec.argvs)
			}
			wantExit1(t, dryErr, dry)
			wantExit1(t, err, out)
			if !strings.Contains(out, "0 installed, 1 refused, 0 failed") {
				t.Errorf("want one refusal:\n%s", out)
			}
			for _, want := range tc.says {
				if !strings.Contains(dry, want) || !strings.Contains(out, want) {
					t.Errorf("missing %q from the dry run\n%s\nor from --apply\n%s", want, dry, out)
				}
			}
		})
	}
}

// TestLaneInstallRefusesALineOverPinsThatContradict: that repo does pin node, so
// the line is not what has to provide it.
func TestLaneInstallRefusesALineOverPinsThatContradict(t *testing.T) {
	root := bootstrapLaneFixture(t, pnpmLane+"\ninstall = \"make tools\"", "gremlins")
	mustWrite(t, filepath.Join(filepath.Dir(root), "package.json"), `{"engines": {"node": ">=26"}}`)
	mustGrantLaneInstall(t, "web")
	probeWithRuntimes(t, "pnpm", "node")
	rec := &execRecorder{}
	rec.install(t)
	out, err := installLane(t, "web", "--apply")
	wantExit1(t, err, out)
	if len(rec.argvs) != 0 || !strings.Contains(out, ".nvmrc") || !strings.Contains(out, "package.json") {
		t.Errorf("ran %q, want a refusal naming both files:\n%s", rec.argvs, out)
	}
}

// TestLaneInstallReplacesWhatDrossInstalled: the host has the tool, but the repo's
// pin has moved since dross put it there. One of the host's own is left alone.
func TestLaneInstallReplacesWhatDrossInstalled(t *testing.T) {
	ours := []remote.Installed{{Kind: remote.InstalledTool, Name: "pnpm", Version: "9.0.0", Spec: "pnpm@9.0.0", With: "24.20.0"}}
	for name, tc := range map[string]struct {
		installed []remote.Installed
		want      [][]string
	}{
		"dross's":    {ours, [][]string{{"npm", "install", "-g", "pnpm@9.1.0"}}},
		"the host's": {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			root := bootstrapLaneFixture(t, pnpmLane, "gremlins")
			mustWrite(t, filepath.Join(filepath.Dir(root), "package.json"), `{"packageManager": "pnpm@9.1.0"}`)
			installLaneLookPath(t)
			fakeProbe(t, func(_ remote.Target, asked []string) (remote.Readiness, error) {
				return withRuntimes(remote.Readiness{Installed: tc.installed}, asked), nil
			})
			rec := &execRecorder{}
			rec.install(t)
			if out, err := installLane(t, "web", "--apply"); err != nil || !reflect.DeepEqual(rec.argvs, tc.want) {
				t.Errorf("ran %q (%v), want %q:\n%s", rec.argvs, err, tc.want, out)
			}
		})
	}
}

// TestLaneInstallReportsARefusalOnAHostWithEveryTool: a tool dross installed may be
// the wrong version by now, and a pin that cannot be read leaves that open. Both
// machines have every tool, so nothing else would speak of it.
func TestLaneInstallReportsARefusalOnAHostWithEveryTool(t *testing.T) {
	tool := func(name, spec, with string) []remote.Installed {
		_, version, _ := strings.Cut(spec, "@")
		return []remote.Installed{{Kind: remote.InstalledTool, Name: name, Version: version, Spec: spec, With: with}}
	}
	none := remote.RuntimeCopy{}
	pnpm, staticcheck := tool("pnpm", "pnpm@9.0.0", "24.20.0"), tool("staticcheck", staticcheckPin, "1.27.5")
	const noPnpm, noModule = `{"packageManager": "pnpm@latest"}`, "module x\n\nrequire (\n"
	for _, tc := range []struct {
		name, lanes, lane string
		file, body        string
		runtime           remote.RuntimeStatus
		installed         []remote.Installed
		refused           bool
	}{
		{"packageManager", pnpmLane, "web", "package.json", noPnpm, remote.RuntimeStatus{Name: "node", Host: has("24.20.0")}, pnpm, true},
		{"packageManager, and node is another version", pnpmLane, "web", "package.json", noPnpm, remote.RuntimeStatus{Name: "node", Host: has("20.1.0")}, pnpm, true},
		{"go.mod, and the only go is dross's", staticcheckLane, "lint", "go.mod", noModule, remote.RuntimeStatus{Name: "go", Host: none, Dross: has("1.27.5")}, staticcheck, true},
		{"the host's own tool", pnpmLane, "web", "package.json", noPnpm, remote.RuntimeStatus{Name: "node", Host: has("24.20.0")}, nil, false},
		{"the host's own tool, and node is another version", pnpmLane, "web", "package.json", noPnpm, remote.RuntimeStatus{Name: "node", Host: has("20.1.0")}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := bootstrapLaneFixture(t, tc.lanes, "gremlins")
			mustWrite(t, filepath.Join(filepath.Dir(root), tc.file), tc.body)
			installLaneLookPath(t)
			fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
				return remote.Readiness{Runtimes: []remote.RuntimeStatus{tc.runtime}, Installed: tc.installed}, nil
			})
			rn, ln := installSeamRecorder(t)
			for _, args := range [][]string{{tc.lane}, {tc.lane, "--apply"}} {
				out, err := installLane(t, args...)
				if *rn != 0 || *ln != 0 {
					t.Errorf("%v installed: remote=%d local=%d", args, *rn, *ln)
				}
				if !tc.refused {
					if err != nil || !strings.Contains(out, "nothing to install") {
						t.Errorf("%v: err = %v, want nothing to install:\n%s", args, err, out)
					}
					continue
				}
				wantExit1(t, err, out)
				if !strings.Contains(out, "(lane "+tc.lane+") refused") || !strings.Contains(out, tc.file) || !strings.Contains(out, "helicon") {
					t.Errorf("%v: want a refusal naming %s and the host:\n%s", args, tc.file, out)
				}
			}
		})
	}
}

// TestLaneInstallNeverCallsAnUnfinishedToolInstalled: while its runtime waits for
// bootstrap a tool stays as it is, but one whose last change was cut off is refused
// like a missing one. So is one the lane's own line would have to finish.
func TestLaneInstallNeverCallsAnUnfinishedToolInstalled(t *testing.T) {
	const (
		bootstrap = "`dross remote bootstrap --apply`"
		clean     = "`dross remote clean --apply`"
		refused   = "pnpm (lane web) refused"
		installed = "pnpm (lane web) already installed"
		two       = "\ntoolchain = [\"pnpm\", \"bespoke\"]"
		line      = "\ninstall = \"make tools\""
	)
	none, old, right := remote.RuntimeCopy{}, has("20.1.0"), has("24.20.0")
	for _, tc := range []struct {
		name     string
		more     string // of the lane
		missing  []string
		host     remote.RuntimeCopy
		unpinned bool
		finished bool
		says     []string
	}{
		{"node is another version", "", nil, old, false, false, []string{refused, "found 20.1.0", bootstrap}},
		{"node is not there", "", []string{"node"}, none, false, false, []string{refused, "not on the host", bootstrap}},
		{"node is not there and not pinned", "", []string{"node"}, none, true, false, []string{refused, "add an .nvmrc", bootstrap}},
		{"beside a missing tool", two, []string{"bespoke"}, old, false, false, []string{refused, "found 20.1.0", bootstrap}},
		{"finished", "", nil, old, false, true, []string{"nothing to install"}},
		{"finished, beside a missing tool", two, []string{"bespoke"}, old, false, true, []string{installed}},
		{"a line", line, nil, right, false, false, []string{refused, "did not finish", clean, bootstrap}},
		{"a line, and node is another version", line, nil, old, false, false, []string{refused, "did not finish", clean, bootstrap}},
		{"a line, and the tool is not there", line, []string{"pnpm"}, right, false, false, []string{refused, "did not finish", clean, bootstrap}},
		{"a line, finished", line, nil, right, false, true, []string{"nothing to install"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := bootstrapLaneFixture(t, pnpmLane+tc.more, "gremlins")
			if tc.unpinned {
				unpin(t, root, ".nvmrc")
			}
			if tc.more == line {
				mustGrantLaneInstall(t, "web")
			}
			installLaneLookPath(t)
			row := remote.Installed{Kind: remote.InstalledTool, Name: "pnpm", Version: "9.0.0", With: "24.20.0"}
			if tc.finished {
				row.Spec = "pnpm@9.0.0"
			}
			fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
				return remote.Readiness{Missing: tc.missing, Installed: []remote.Installed{row},
					Runtimes: []remote.RuntimeStatus{{Name: "node", Host: tc.host}}}, nil
			})
			rn, ln := installSeamRecorder(t)
			for _, args := range [][]string{{"web"}, {"web", "--apply"}} {
				out, err := installLane(t, args...)
				if *rn != 0 || *ln != 0 {
					t.Errorf("%v installed: remote=%d local=%d", args, *rn, *ln)
				}
				if tc.finished {
					if err != nil {
						t.Errorf("%v: %v\n%s", args, err, out)
					}
				} else {
					wantExit1(t, err, out)
					if strings.Contains(out, "already installed") {
						t.Errorf("%v: an unfinished tool is called installed:\n%s", args, out)
					}
				}
				for _, want := range tc.says {
					if !strings.Contains(out, want) {
						t.Errorf("%v: missing %q from:\n%s", args, want, out)
					}
				}
			}
		})
	}
}

// TestLaneInstallPlansUnderTheLock: the second look, taken with the lock held, is
// the one that counts, and the lock is let go however it ends.
func TestLaneInstallPlansUnderTheLock(t *testing.T) {
	for name, tc := range map[string]struct {
		missing []string
		err     error
		runs    int
		fails   bool
	}{
		"still missing":    {missing: []string{"pnpm"}, runs: 1},
		"there by now":     {},
		"node gone by now": {missing: []string{"pnpm", "node"}, fails: true},
		"no answer":        {err: remote.Classify("ssh", "helicon", 255), fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			bootstrapLaneFixture(t, pnpmLane, "gremlins")
			rec := &execRecorder{}
			rec.install(t)
			fakeProbe(t, func(_ remote.Target, asked []string) (remote.Readiness, error) {
				if rec.hold.taken == 0 {
					return withRuntimes(remote.Readiness{Missing: []string{"pnpm"}}, asked), nil
				}
				return withRuntimes(remote.Readiness{Missing: tc.missing}, asked), tc.err
			})
			out, err := installLane(t, "web", "--apply")
			if len(rec.argvs) != tc.runs || (err != nil) != tc.fails {
				t.Errorf("ran %q and err = %v, want %d step(s) and a failure %t:\n%s", rec.argvs, err, tc.runs, tc.fails, out)
			}
			if tc.err != nil && !(errors.Is(err, remote.ErrTransport) && strings.Contains(err.Error(), "nothing was changed on helicon")) {
				t.Errorf("err = %v, want the lost connection and that nothing was changed", err)
			}
			if rec.hold.taken != 1 || rec.hold.released != 1 {
				t.Errorf("the lock was taken %d and released %d time(s)", rec.hold.taken, rec.hold.released)
			}
		})
	}
}

// TestLaneInstallRefusesAHostInUse, whether the run there has the host lock or runs
// alongside whoever does.
func TestLaneInstallRefusesAHostInUse(t *testing.T) {
	for name, start := range map[string]func(remote.Target, remote.HoldEvents) (*remote.Hold, error){
		"a leg with the lock": remote.Acquire,
		"a suite without it":  remote.Register,
	} {
		t.Run(name, func(t *testing.T) {
			b := newBootHost(t, staticcheckLane, "no-such-adapter")
			b.host.NeedFlock(t)
			b.host.Tool(t, "go", b.goProgram("1.27.5"))
			if err := os.MkdirAll(b.tgt.Workdir, 0o755); err != nil {
				t.Fatal(err)
			}
			run := b.tgt
			run.Lock.Holder = remote.Holder{Project: "other", RunID: "leg-7"}
			hold, err := start(run, remote.HoldEvents{})
			if err != nil {
				t.Fatal(err)
			}
			out, err := installLane(t, "lint", "--apply")
			if err == nil || !strings.Contains(out+err.Error(), "leg-7") {
				t.Errorf("err = %v, want a refusal that names the run:\n%s", err, out)
			}
			b.wantDid(0, 0)
			if err := hold.Release(); err != nil {
				t.Fatal(err)
			}
			if out, err := installLane(t, "lint", "--apply"); err != nil {
				t.Fatalf("with the run over: %v\n%s", err, out)
			}
			b.wantDid(0, 1)
		})
	}
}

// TestLocalLaneInstallIsThisMachinesOwn: --local runs the installers as the user
// would. Where they put things is the user's setting, and nothing is recorded.
func TestLocalLaneInstallIsThisMachinesOwn(t *testing.T) {
	b := newBootHost(t, staticcheckLane+"\n"+pnpmLane, "no-such-adapter")
	mustWrite(t, filepath.Join(b.repo, "package.json"), `{"packageManager": "pnpm@9.1.0"}`)
	for _, name := range []string{"GOBIN", "npm_config_prefix", "NPM_CONFIG_PREFIX"} {
		t.Setenv(name, "") // which puts it back afterwards
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(b.host.Root, "local.log")
	for _, name := range []string{"go", "npm"} {
		b.host.Tool(t, name, "#!/bin/sh\necho \"${0##*/} $* ${GOBIN-unset} ${npm_config_prefix-unset} ${NPM_CONFIG_PREFIX-unset}\" >> '"+log+"'\n")
	}

	installLaneLookPath(t, "staticcheck", "pnpm")
	for _, lane := range []string{"lint", "web"} {
		if out, err := installLane(t, lane, "--local", "--apply"); err != nil {
			t.Fatalf("%s: %v\n%s", lane, err, out)
		}
	}
	want := "go install " + staticcheckPin + " unset unset unset\nnpm install -g pnpm@9.1.0 unset unset unset\n"
	if got := mustRead(t, log); got != want {
		t.Errorf("this machine ran\n%swant\n%s", got, want)
	}

	installLaneLookPath(t, "staticcheck", "go")
	out, err := installLane(t, "lint", "--local", "--apply")
	wantExit1(t, err, out)
	if !strings.Contains(out, "staticcheck needs go there first") || mustRead(t, log) != want {
		t.Errorf("want a refusal naming go, and nothing run:\n%s", out)
	}
	b.wantToolchain(false)
	if b.holds != 0 {
		t.Error("an install on this machine took the host's lock")
	}
}

// TestLaneInstallShowsWhoChoseTheVersion on a host, as bootstrap does.
func TestLaneInstallShowsWhoChoseTheVersion(t *testing.T) {
	root := bootstrapLaneFixture(t, pnpmLane, "gremlins")
	probeWithRuntimes(t, "pnpm")
	for _, tc := range []struct{ pkg, want string }{
		{`{}`, pnpmPin + " — " + strings.TrimPrefix(pnpmPin, "pnpm@") + ", the version dross ships"},
		{`{"packageManager": "pnpm@9.1.0"}`, "pnpm@9.1.0 — 9.1.0, pinned by package.json"},
	} {
		mustWrite(t, filepath.Join(filepath.Dir(root), "package.json"), tc.pkg)
		out, err := installLane(t, "web")
		if err != nil || !slices.Contains(strings.Split(out, "\n"), "  → pnpm (lane web) would install: npm install -g "+tc.want) {
			t.Errorf("want %q (%v):\n%s", tc.want, err, out)
		}
	}
}
