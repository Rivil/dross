package cmd

// `dross remote bootstrap`'s lane coverage (c-2).
//
// The point of every test here is that a host's readiness for LANES and for
// MUTATION is one answer. Two probes, two vocabularies, or a private derivation
// on either side would make them two — and the shape that failure takes is
// doctor and bootstrap both passing on a host the run then falls back from.

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
)

// bootstrapLaneFixture is bootstrapFixture with lanes appended to project.toml.
func bootstrapLaneFixture(t *testing.T, lanes string, adapters ...string) string {
	t.Helper()
	root := bootstrapFixture(t, adapters...)
	if lanes == "" {
		return root
	}
	path := filepath.Join(root, project.File)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(string(b)+"\n"+lanes+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

const bootstrapTwoLanes = `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "pnpm test"

[[runtime.test_lane]]
name = "unit"
match = ["internal/**"]
command = "go test ./..."`

// TestBootstrapProbesOnceForAdaptersAndLanes is c-2 stated as the round trip it
// forbids. The recorder asserts BOTH the count and the argument: one probe
// asking only the adapters' tools would satisfy a count-only test while leaving
// the lanes unplanned.
func TestBootstrapProbesOnceForAdaptersAndLanes(t *testing.T) {
	bootstrapLaneFixture(t, bootstrapTwoLanes, "gremlins")
	var asked [][]string
	fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		asked = append(asked, append([]string(nil), tools...))
		return remote.Readiness{Cores: 10}, nil
	})
	rec := &execRecorder{}
	rec.install(t)

	if _, err := runBootstrap(t); err != nil {
		t.Fatal(err)
	}

	if len(asked) != 1 {
		t.Fatalf("bootstrap probed %d times, want exactly 1: %v", len(asked), asked)
	}
	for _, want := range []string{"gremlins", "pnpm", "go"} {
		if !contains(asked[0], want) {
			t.Errorf("the probe did not ask for %q: %v", want, asked[0])
		}
	}
}

// TestBootstrapPlansLaneStepsWithNoAdapterAllowlist: a repo that declares lanes
// and names no adapters must have its lanes planned, or bootstrap answers only
// half the question and the lane half has to be asked somewhere else — which is
// the "two separate answers" c-2 exists to end.
//
// It is NOT a zero-adapter repo: an empty allowlist means every adapter runs,
// which is configuredAdapters' own rule. The zero-tools arm is asserted
// separately below, where it is actually reachable.
func TestBootstrapPlansLaneStepsWithNoAdapterAllowlist(t *testing.T) {
	bootstrapLaneFixture(t, bootstrapTwoLanes)
	probeMissing(t, "pnpm")
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t)
	if err != nil {
		t.Fatalf("bootstrap failed on a repo with lanes: %v\n%s", err, out)
	}
	if strings.Contains(out, "nothing to bootstrap") {
		t.Fatalf("a repo declaring lanes was reported as having nothing to bootstrap:\n%s", out)
	}
	if !strings.Contains(out, "lane web") {
		t.Errorf("the lane step was not planned or not attributed:\n%s", out)
	}
	if !strings.Contains(out, "npm install -g pnpm") {
		t.Errorf("the lane's built-in recipe was not planned:\n%s", out)
	}
}

// TestBootstrapWithNoAdaptersOrLanesStillPlansTheHostLock: a repo whose
// allowlist selects no known adapter and declares no lane used to be the one
// shape with nothing to bootstrap. It is not any more — every granted host
// needs the lock's tool (remote-host-mutex), and the plan says so in its own
// words rather than claiming there is nothing to do.
func TestBootstrapWithNoAdaptersOrLanesStillPlansTheHostLock(t *testing.T) {
	bootstrapLaneFixture(t, "", "no-such-adapter")
	probeMissing(t)
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "nothing to bootstrap") {
		t.Fatalf("a granted host was told there is nothing to bootstrap while it still needs the lock tool:\n%s", out)
	}
	if !strings.Contains(out, "flock (host lock)") {
		t.Errorf("the plan does not name the host lock's tool:\n%s", out)
	}
}

// TestBootstrapDedupesASharedTool: `go` is wanted by gremlins' recipe and by a
// Go lane, and it is ONE step. Two would ask the host the same question twice
// and print one gap as two.
func TestBootstrapDedupesASharedTool(t *testing.T) {
	bootstrapLaneFixture(t, bootstrapTwoLanes, "gremlins")
	probeMissing(t, "go")
	rec := &execRecorder{}
	rec.install(t)

	out, _ := runBootstrap(t)

	if n := strings.Count(out, "  ✗ go ") + strings.Count(out, "  → go ") + strings.Count(out, "  ✓ go "); n != 1 {
		t.Errorf("go appears as %d steps, want 1:\n%s", n, out)
	}
}

// TestBootstrapAndDoctorShareTheirDerivation: a private derivation in bootstrap
// drifts, and the drift shows up as doctor passing on a host the run then falls
// back from. Asserted by comparing the probe sets the two surfaces actually
// send.
func TestBootstrapAndDoctorShareTheirDerivation(t *testing.T) {
	bootstrapLaneFixture(t, bootstrapTwoLanes, "gremlins")
	var asked [][]string
	fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		asked = append(asked, append([]string(nil), tools...))
		return remote.Readiness{Cores: 10}, nil
	})
	rec := &execRecorder{}
	rec.install(t)

	if _, err := runBootstrap(t); err != nil {
		t.Fatal(err)
	}
	bootstrapAsked := asked[0]

	asked = nil
	var out string
	doctorIssues(t, &out)
	if len(asked) == 0 {
		t.Fatal("doctor did not probe")
	}
	doctorAsked := asked[0]

	// Bootstrap probes a superset — it adds the recipes' runtime prerequisites,
	// which doctor has no use for. Every tool doctor asks about must be in it.
	for _, tool := range doctorAsked {
		if !contains(bootstrapAsked, tool) {
			t.Errorf("doctor asks about %q and bootstrap does not: doctor=%v bootstrap=%v", tool, doctorAsked, bootstrapAsked)
		}
	}
	// And the lane attribution both read is the same map.
	root, err := FindRoot()
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(filepath.Join(root, project.File))
	if err != nil {
		t.Fatal(err)
	}
	_, _, laneBy := remoteProbeTools(p)
	if laneBy["pnpm"] != "web" {
		t.Errorf("the shared attribution does not name the lane: %v", laneBy)
	}
}

// TestBootstrapVocabularyIsSharedAcrossOrigins is c-2's other half: a present
// lane tool and a present adapter tool produce the same shape, differing only
// in the tag. Two vocabularies would read as two commands' output interleaved.
func TestBootstrapVocabularyIsSharedAcrossOrigins(t *testing.T) {
	bootstrapLaneFixture(t, bootstrapTwoLanes, "gremlins")
	probeMissing(t) // everything present
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"✓ gremlins (gremlins) already installed",
		"✓ pnpm (lane web) already installed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q from:\n%s", want, out)
		}
	}
}

// TestBootstrapUndeclaredLaneToolExitsZero is locked undeclared_exit at the
// report layer. The report is the useful part; a non-zero exit here would be
// noise that trains the loop to ignore the command.
func TestBootstrapUndeclaredLaneToolExitsZero(t *testing.T) {
	bootstrapLaneFixture(t, `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "bespoke-runner test"`)
	probeMissing(t, "bespoke-runner")
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t)
	if err != nil {
		t.Fatalf("a lane tool with no recipe and no install line exited non-zero: %v\n%s", err, out)
	}
	if !strings.Contains(out, "no install line") {
		t.Errorf("the gap was not reported:\n%s", out)
	}
	if strings.Contains(out, "refused") {
		t.Errorf("an unreported tool was counted as a refusal:\n%s", out)
	}
}

// TestUnchangedMutationRefusalStillExitsOne: the undeclared arm must not soften
// the ladder around it. A refusal in the same run still exits 1, or adding a
// lane to a repo would quietly turn its adapter refusals green.
func TestUnchangedMutationRefusalStillExitsOne(t *testing.T) {
	bootstrapLaneFixture(t, `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "bespoke-runner test"`, "stryker")
	probeMissing(t, "bespoke-runner", "npx")
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t)
	if err == nil {
		t.Fatalf("a mutation refusal beside an undeclared lane tool exited 0:\n%s", out)
	}
	if !strings.Contains(out, "no install line") {
		t.Errorf("the lane gap stopped being reported:\n%s", out)
	}
	if !strings.Contains(out, "refused") {
		t.Errorf("the adapter refusal stopped being reported:\n%s", out)
	}
}

// TestLaneRuntimeRefusalIsCountedRefusedNotFailed is c-8 on the bootstrap
// surface: a runtime the repo does not pin is a gap in the repo, and no attempt
// was made that could have failed.
func TestLaneRuntimeRefusalIsCountedRefusedNotFailed(t *testing.T) {
	root := bootstrapLaneFixture(t, `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "node run.js"`, "gremlins")
	unpin(t, root, ".nvmrc")
	probeMissing(t, "node")
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t, "--apply")
	if err == nil {
		t.Fatalf("a lane runtime refusal exited 0:\n%s", out)
	}
	if len(rec.argvs) != 0 {
		t.Errorf("a refusal was attempted: %v", rec.argvs)
	}
	if !strings.Contains(out, "0 installed, 1 refused, 0 failed") {
		t.Errorf("the refusal was not counted apart from a failure:\n%s", out)
	}
}

// TestBootstrapIsNotAWayAroundTheInstallGate: a second surface that installed a
// lane's declared line without its grant would make the gate the lane-scoped
// verb enforces worth nothing.
func TestBootstrapIsNotAWayAroundTheInstallGate(t *testing.T) {
	lane := `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "pnpm test"
install = "corepack enable pnpm"`

	t.Run("ungranted is a refusal, not an attempt", func(t *testing.T) {
		bootstrapLaneFixture(t, lane)
		probeMissing(t, "pnpm")
		rec := &execRecorder{}
		rec.install(t)

		out, err := runBootstrap(t, "--apply")
		if err == nil {
			t.Fatalf("an ungranted install line was accepted:\n%s", out)
		}
		if len(rec.argvs) != 0 {
			t.Fatalf("an ungranted install line reached the exec seam: %v", rec.argvs)
		}
		if !strings.Contains(out, "refused") {
			t.Errorf("it was not reported as a refusal:\n%s", out)
		}
		if strings.Contains(out, "0 refused, 1 failed") {
			t.Errorf("an ungranted line was reported as a failed attempt:\n%s", out)
		}
		if !strings.Contains(out, "dross trust --lane-install web") {
			t.Errorf("the refusal does not name the fix:\n%s", out)
		}
	})

	t.Run("granted reaches the seam as sh -c", func(t *testing.T) {
		bootstrapLaneFixture(t, lane)
		probeMissing(t, "pnpm")
		mustGrantLaneInstall(t, "web")
		rec := &execRecorder{}
		rec.install(t)

		if _, err := runBootstrap(t, "--apply"); err != nil {
			t.Fatal(err)
		}
		if len(rec.argvs) != 1 {
			t.Fatalf("the granted line reached the seam %d times, want 1: %v", len(rec.argvs), rec.argvs)
		}
		want := []string{"sh", "-c", "corepack enable pnpm"}
		if len(rec.argvs[0]) != 3 || rec.argvs[0][0] != want[0] || rec.argvs[0][1] != want[1] || rec.argvs[0][2] != want[2] {
			t.Errorf("the declared line reached the seam as %q, want %q", rec.argvs[0], want)
		}
	})
}

// TestBootstrapDryRunNeverInstallsALaneTool is c-5 on this surface. The default
// has to be the safe one for lanes exactly as it is for adapters.
func TestBootstrapDryRunNeverInstallsALaneTool(t *testing.T) {
	bootstrapLaneFixture(t, bootstrapTwoLanes)
	probeMissing(t, "pnpm")
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.argvs) != 0 {
		t.Errorf("a dry run installed a lane tool: %v", rec.argvs)
	}
	if !strings.Contains(out, "would install") {
		t.Errorf("the dry run does not show what it would do:\n%s", out)
	}
}

// TestOneNodeStepForEveryProgramOfNode: three lanes that need npx, npm and node
// have one gap between them.
func TestOneNodeStepForEveryProgramOfNode(t *testing.T) {
	root := bootstrapLaneFixture(t, `[[runtime.test_lane]]
name = "a"
match = ["a/**"]
command = "npx vitest"

[[runtime.test_lane]]
name = "b"
match = ["b/**"]
command = "npm test"

[[runtime.test_lane]]
name = "c"
match = ["c/**"]
command = "node run.js"`, "gremlins")
	probeMissing(t, "npx", "npm", "node")

	nodeSteps := func(out string) []string {
		var lines []string
		for _, line := range strings.Split(out, "\n") {
			for _, name := range []string{" node (", " npm (", " npx ("} {
				if strings.Contains(line, name) {
					lines = append(lines, line)
				}
			}
		}
		return lines
	}
	out, err := runBootstrap(t)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := nodeSteps(out); len(got) != 1 || !strings.Contains(got[0], "node (lane a) would install 24.20.0") || !strings.Contains(got[0], ".nvmrc") {
		t.Errorf("want one node step with the version and its file, got %q:\n%s", got, out)
	}

	mustWrite(t, filepath.Join(filepath.Dir(root), "package.json"), `{"engines": {"node": ">=26"}}`)
	out, err = runBootstrap(t)
	if err == nil {
		t.Errorf("pins that contradict each other exited 0:\n%s", out)
	}
	if got := nodeSteps(out); len(got) != 1 || !strings.Contains(got[0], "refused") || !strings.Contains(got[0], ".nvmrc") || !strings.Contains(got[0], "package.json") {
		t.Errorf("want one refusal naming both files, got %q:\n%s", got, out)
	}
}

// TestALaneToolTakesTheReposPin, and the shipped version without one.
func TestALaneToolTakesTheReposPin(t *testing.T) {
	root := bootstrapLaneFixture(t, bootstrapTwoLanes, "gremlins")
	probeMissing(t, "pnpm")

	if out, err := runBootstrap(t); err != nil || !strings.Contains(out, "npm install -g "+pnpmPin) {
		t.Errorf("no pin: want %s (%v):\n%s", pnpmPin, err, out)
	}
	mustWrite(t, filepath.Join(filepath.Dir(root), "package.json"), `{"packageManager": "pnpm@9.1.0"}`)
	if out, err := runBootstrap(t); err != nil || !strings.Contains(out, "npm install -g pnpm@9.1.0") {
		t.Errorf("want the repo's pnpm@9.1.0 (%v):\n%s", err, out)
	}
}

// TestAToolIsInstalledAtTheReposPin, by either command, and the line that installs
// it names the file of the pin.
func TestAToolIsInstalledAtTheReposPin(t *testing.T) {
	for _, tc := range []struct{ tool, file, body, spec, with string }{
		// v2 is another package than the v1 dross ships.
		{"golangci-lint", "go.mod", "module x\n\ngo 1.27.5\n\nrequire github.com/golangci/golangci-lint/v2 v2.1.6\n",
			"github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.1.6", "go 1.27.5"},
		{"gotestsum", "go.mod", "module x\n\ngo 1.27.5\n\nrequire gotest.tools/gotestsum v1.12.0\n",
			"gotest.tools/gotestsum@v1.12.0", "go 1.27.5"},
		{"markdownlint", "package.json", `{"devDependencies": {"markdownlint-cli": "0.41.0"}}`,
			"markdownlint-cli@0.41.0", "node 24.20.0"},
	} {
		for name, install := range map[string]func(*testing.T, ...string) (string, error){
			"dross test lane install": func(t *testing.T, args ...string) (string, error) {
				return installLane(t, append([]string{"x"}, args...)...)
			},
			"dross remote bootstrap": runBootstrap,
		} {
			t.Run(tc.tool+"/"+name, func(t *testing.T) {
				b := newBootHost(t, "[[runtime.test_lane]]\nname = \"x\"\nmatch = [\"x/**\"]\ncommand = \""+tc.tool+" x\"\n", "no-such-adapter")
				b.host.Tool(t, "go", b.goProgram("1.27.5"))
				b.host.Tool(t, "node", "#!/bin/sh\necho v24.20.0\n")
				b.host.Tool(t, "npm", b.npmProgram("24.20.0"))
				mustWrite(t, filepath.Join(b.repo, tc.file), tc.body)

				_, version, _ := strings.Cut(tc.spec, "@")
				for _, args := range [][]string{nil, {"--apply"}} {
					out, err := install(t, args...)
					if err != nil {
						t.Fatalf("%v: %v\n%s", args, err, out)
					}
					line, want := lineContaining(t, out, "→ "+tc.tool+" ("), " "+tc.spec+" — "+version+", pinned by "+tc.file
					if !strings.HasSuffix(line, want) {
						t.Errorf("%v: %q, want it to end in %q", args, line, want)
					}
					b.wantDid(0, len(args)) // the dry run installs nothing
				}
				if got, want := b.says(tc.tool), tc.spec+" by "+tc.with; got != want {
					t.Errorf("a run gets %q, want %q", got, want)
				}
				// By bootstrap for both: with nothing left to do on the host, the lane
				// install turns to this machine.
				if out, err := runBootstrap(t, "--apply"); err != nil || !strings.Contains(out, "✓ "+tc.tool+" (lane x) already installed") {
					t.Errorf("once more: %v\n%s", err, out)
				}
				b.wantDid(0, 1)
			})
		}
	}
}

// TestLaneInstallAndBootstrapInstallTheSame: the tool is in the toolchain directory
// and nowhere in the host user's home, and the record does not say which of the two
// commands put it there.
func TestLaneInstallAndBootstrapInstallTheSame(t *testing.T) {
	b := newBootHost(t, staticcheckLane, "no-such-adapter")
	b.host.Tool(t, "go", b.goProgram("1.27.5"))
	dir, err := remote.ToolchainDir(b.tgt)
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "manifest")
	home := filepath.Join(b.host.Root, "home")
	mustWrite(t, filepath.Join(home, "go", "bin", "mine"), "the user's own")
	t.Setenv("HOME", home)
	homeNow := func() map[string]string {
		got := b.disk()
		for path := range got {
			if path != home && !strings.HasPrefix(path, home+"/") {
				delete(got, path)
			}
		}
		return got
	}
	before := homeNow()

	out, err := installLane(t, "lint", "--apply")
	if err != nil || !strings.Contains(out, "1 installed, 0 refused, 0 failed") {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := b.toolchain("bin"); !slices.Equal(got, []string{"staticcheck"}) {
		t.Errorf("the toolchain's bin has %v, want staticcheck", got)
	}
	if got, want := b.says("staticcheck"), staticcheckPin+" by go 1.27.5"; got != want {
		t.Errorf("a run gets %q, want %q", got, want)
	}
	if after := homeNow(); !reflect.DeepEqual(after, before) {
		t.Errorf("the host user's home went from\n%v\nto\n%v", before, after)
	}
	byLane := mustRead(t, manifest)

	// Bootstrap finds nothing left to do, and does the same from scratch.
	b.apply()
	b.wantDid(0, 1)
	mustClean(t, "--apply")
	b.apply()
	b.wantDid(0, 2)
	if got := mustRead(t, manifest); got != byLane {
		t.Errorf("bootstrap recorded\n%s\nand the lane install\n%s", got, byLane)
	}
}

// TestADeclaredLineIsPointedAtTheToolchainOnBothSurfaces, and clean names it, since
// it may have put something elsewhere.
func TestADeclaredLineIsPointedAtTheToolchainOnBothSurfaces(t *testing.T) {
	const line = `cp /bin/echo "$GOBIN/bespoke" && echo "$GOBIN $npm_config_prefix" > where`
	const lane = "[[runtime.test_lane]]\nname = \"x\"\nmatch = [\"x/**\"]\ncommand = \"bespoke test\"\ninstall = '" + line + "'\n"
	for name, install := range map[string]func(*testing.T) (string, error){
		"dross test lane install": func(t *testing.T) (string, error) { return installLane(t, "x", "--apply") },
		"dross remote bootstrap":  func(t *testing.T) (string, error) { return runBootstrap(t, "--apply") },
	} {
		t.Run(name, func(t *testing.T) {
			b := newBootHost(t, lane, "no-such-adapter")
			// The probe makes do without a workdir only when it asks for a runtime.
			if err := os.MkdirAll(b.tgt.Workdir, 0o755); err != nil {
				t.Fatal(err)
			}
			mustGrantLaneInstall(t, "x")
			if out, err := install(t); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			dir, err := remote.ToolchainDir(b.tgt)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := mustRead(t, filepath.Join(b.tgt.Workdir, "where")), dir+"/bin "+dir+"/npm\n"; got != want {
				t.Errorf("the line was pointed at %q, want %q", got, want)
			}
			if got := b.says("bespoke", "it", "runs"); got != "it runs" {
				t.Errorf("the lane's tool says %q", got)
			}
			if out := mustClean(t); !strings.Contains(out, "lane x ran this install line") || !strings.Contains(out, line) {
				t.Errorf("clean does not name the line:\n%s", out)
			}
		})
	}
}

// TestADeclaredLineDoesNotFinishACutOffTool: the lane got its line after dross's own
// install was cut off, before or after the tool could be run. The line leaves the
// tool's row as it is, so bootstrap does not run it, and what it says to do instead
// works. A tool that was finished is installed, line or no line.
func TestADeclaredLineDoesNotFinishACutOffTool(t *testing.T) {
	for name, tc := range map[string]struct {
		cutOffAt string // empty for an install that finished
		live     bool
	}{
		"cut off before it is live": {"/manifest", false},
		"cut off once it is live":   {"/bin/staticcheck", true},
		"finished":                  {"", true},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBootHost(t, staticcheckLane, "no-such-adapter")
			b.host.Tool(t, "go", b.goProgram("1.27.5"))
			if err := os.MkdirAll(b.tgt.Workdir, 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.cutOffAt == "" {
				b.apply()
			} else {
				b.applyFails("mv", diesAfterMoveTo(tc.cutOffAt))
			}
			if got := slices.Contains(b.toolchain("bin"), "staticcheck"); got != tc.live {
				t.Fatalf("staticcheck is live: %t, want %t", got, tc.live)
			}

			// The lane is the last thing in the file.
			config := filepath.Join(b.repo, ".dross", project.File)
			mustWrite(t, config, mustRead(t, config)+"install = 'echo ran >> ran; cp /bin/echo \"$GOBIN/staticcheck\"'\n")
			mustGrantLaneInstall(t, "lint")
			ran := filepath.Join(b.tgt.Workdir, "ran")

			for _, args := range [][]string{nil, {"--apply"}} {
				out, err := runBootstrap(t, args...)
				line := lineContaining(t, out, " staticcheck (lane lint)")
				if tc.cutOffAt == "" {
					if err != nil || !strings.Contains(line, "already installed") {
						t.Errorf("%v: err = %v, and it says %q of a finished tool", args, err, line)
					}
				} else {
					wantExit1(t, err, out)
					for _, want := range []string{"refused", "last change of it did not finish", "`dross remote clean --apply`", "`dross remote bootstrap --apply`"} {
						if !strings.Contains(line, want) {
							t.Errorf("%v: missing %q from %q", args, want, line)
						}
					}
					if strings.Contains(line, "already installed") {
						t.Errorf("%v: an unfinished tool is called installed: %q", args, line)
					}
				}
				if _, err := os.Stat(ran); !os.IsNotExist(err) {
					t.Fatalf("%v: the line was run (%v)", args, err)
				}
			}
			if tc.cutOffAt == "" {
				return
			}

			mustClean(t, "--apply")
			b.apply()
			if got := mustRead(t, ran); got != "ran\n" {
				t.Errorf("after the clean the line left %q, want it run once", got)
			}
			if got := b.says("staticcheck", "the", "line's"); got != "the line's" {
				t.Errorf("staticcheck says %q, want the one the line put there", got)
			}
			b.wantDone()
		})
	}
}

// TestAnUnpinnedDotnetIsRefused, and moves the exit code either way. What needs it
// can still be installed with the host's own copy, and without one it cannot.
func TestAnUnpinnedDotnetIsRefused(t *testing.T) {
	root := bootstrapLaneFixture(t, `[[runtime.test_lane]]
name = "db"
match = ["db/**"]
command = "dotnet-ef database update"
toolchain = ["dotnet", "dotnet-ef"]
install = "dotnet tool install dotnet-ef"`, "gremlins")
	unpin(t, root, "global.json")
	mustGrantLaneInstall(t, "db")

	for _, tc := range []struct {
		name    string
		missing []string
		tool    string
	}{
		{"on the host", []string{"dotnet-ef", "gremlins"}, "→ dotnet-ef (lane db) would install: sh -c dotnet tool install dotnet-ef"},
		{"not on the host", []string{"dotnet-ef", "gremlins", "dotnet"}, "✗ dotnet-ef (lane db) refused — dotnet: the repo needs it but pins no version: add a global.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probeMissing(t, tc.missing...)
			out, err := runBootstrap(t)
			if err == nil {
				t.Errorf("an unpinned runtime exited 0:\n%s", out)
			}
			for _, want := range []string{
				"✗ dotnet (lane db) refused — dotnet: the repo needs it but pins no version: add a global.json",
				tc.tool,
				"→ gremlins (gremlins) would install", // has nothing to do with dotnet
			} {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q from:\n%s", want, out)
				}
			}
		})
	}
}

// TestADeclaredLineSuppliesAProgramItsRuntimeLacks: the runtime stays as it is and
// is there without the program. The lane's own line is how to get it, once it is
// trusted, and without a line somebody has to install it on the host.
func TestADeclaredLineSuppliesAProgramItsRuntimeLacks(t *testing.T) {
	for _, tc := range []struct {
		name, program, install string
		granted                bool
		unpinned               string
		want                   string
	}{
		{"granted", "npm", "make npm", true, "", "→ npm (lane x) would install: sh -c make npm"},
		{"granted, npx", "npx", "make npx", true, "", "→ npx (lane x) would install: sh -c make npx"},
		{"granted, gofmt", "gofmt", "make gofmt", true, "", "→ gofmt (lane x) would install: sh -c make gofmt"},
		{"granted, the host's node is not pinned", "npm", "make npm", true, ".nvmrc", "→ npm (lane x) would install: sh -c make npm"},
		{"not granted", "npm", "make npm", false, "", "✗ npm (lane x) refused — lane x's install line is not trusted"},
		{"no line", "npm", "", false, "", "✗ npm (lane x) refused — npm comes with node"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lane := `[[runtime.test_lane]]
name = "x"
match = ["x/**"]
command = "` + tc.program + ` test"
toolchain = ["` + tc.program + `"]`
			if tc.install != "" {
				lane += "\ninstall = \"" + tc.install + "\""
			}
			root := bootstrapLaneFixture(t, lane, "gremlins")
			if tc.unpinned != "" {
				unpin(t, root, tc.unpinned)
			}
			if tc.granted {
				mustGrantLaneInstall(t, "x")
			}
			probeMissing(t, tc.program)
			out, err := runBootstrap(t)
			if !strings.Contains(out, tc.want) {
				t.Errorf("missing %q from:\n%s", tc.want, out)
			}
			if ok := tc.granted && tc.unpinned == ""; (err == nil) != ok {
				t.Errorf("err = %v, want success %t:\n%s", err, ok, out)
			}
		})
	}
}
