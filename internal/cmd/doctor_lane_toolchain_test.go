package cmd

// `dross doctor`'s Remote section, reporting each declared lane's toolchain
// against the granted host (c-8).
//
// The reason this belongs in doctor at all is timing: a locality fallback is
// otherwise first seen halfway through a run, in a transcript nobody reads
// until something goes wrong. The reason it belongs in the SAME probe is
// agreement — a second question is a second answer, and doctor passing on a
// host the run then falls back from is worse than no section at all.

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutationcfg"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/testlane"
)

// doctorLaneFixture is doctorRemoteFixture with lanes appended.
//
// It also pins the PATH lookup, marking every adapter tool present on THIS
// machine. These tests are about the Remote section, but checkMutationToolchain
// walks the real PATH for the same adapters and prints its own advisory — so
// without the pin, whether a developer happens to have gremlins installed
// decides what doctor's output contains, and an assertion over that output
// passes here and fails in CI (it did: TestDoctorLaneGapIsNotAnIssue, run
// 33247017255). Present rather than absent because the local advisory is not
// what any test in this file is asserting; silencing it leaves only the remote
// section these tests exist to check.
func doctorLaneFixture(t *testing.T, host string, adapters []string, lanes string) {
	t.Helper()
	doctorRemoteFixture(t, host, "/srv/dross", adapters)
	present := map[string]bool{}
	allTools, _ := mutationcfg.Tools(&project.Project{}) // empty allowlist = every adapter
	for _, tool := range allTools {
		present[tool] = true
	}
	fakeLookPath(t, present)
	if lanes == "" {
		return
	}
	root, err := FindRoot()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, project.File)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(string(b)+"\n"+lanes+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

const doctorGoAndWebLanes = `[[runtime.test_lane]]
name = "go"
match = ["internal/**"]
command = "go test -count=1 ./..."

[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "pnpm test"`

// TestDoctorNamesTheLaneMissingItsToolchain is c-8's report. Both rows are
// asserted: naming only the gap would leave the reader unable to tell a lane
// doctor checked and cleared from one it never looked at.
func TestDoctorNamesTheLaneMissingItsToolchain(t *testing.T) {
	doctorLaneFixture(t, "helicon", nil, doctorGoAndWebLanes)
	fakeProbe(t, func(_ remote.Target, _ []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Missing: []string{"pnpm"}}, nil
	})

	var out string
	doctorIssues(t, &out)

	gap := lineContaining(t, out, "lane web will run")
	for _, want := range []string{"web", "pnpm", "helicon"} {
		if !strings.Contains(gap, want) {
			t.Errorf("the lane row does not name %q: %q", want, gap)
		}
	}
	ok := lineContaining(t, out, "lane go toolchain")
	if !strings.Contains(ok, "go") || !strings.Contains(ok, "helicon") {
		t.Errorf("the cleared lane's row does not report its toolchain against the host: %q", ok)
	}
	if strings.Contains(ok, "has no") {
		t.Errorf("a lane whose toolchain is present was reported as a gap: %q", ok)
	}
}

// TestDoctorLaneGapIsNotAnIssue: a lane that falls back still runs and still
// reports its own suite result, so failing doctor on it would fail a repo that
// works. An adapter's missing tool has no local fallback and still counts.
func TestDoctorLaneGapIsNotAnIssue(t *testing.T) {
	doctorLaneFixture(t, "helicon", []string{"gremlins"}, doctorGoAndWebLanes)

	fakeProbe(t, func(_ remote.Target, _ []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8}, nil
	})
	var clean string
	base := doctorIssues(t, &clean)

	fakeProbe(t, func(_ remote.Target, _ []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Missing: []string{"pnpm"}}, nil
	})
	var withGap string
	if got := doctorIssues(t, &withGap); got != base {
		t.Errorf("a lane's toolchain gap moved the issue count %d -> %d:\n%s", base, got, withGap)
	}

	fakeProbe(t, func(_ remote.Target, _ []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Missing: []string{"gremlins"}}, nil
	})
	var withAdapter string
	got := doctorIssues(t, &withAdapter)
	if got != base+1 {
		t.Errorf("an adapter's missing tool gave %d issue(s), want %d:\n%s", got, base+1, withAdapter)
	}
	// "there" is load-bearing: the remote line ends "adapter needs it there.",
	// while checkMutationToolchain's LOCAL advisory reads "adapter needs it to
	// measure Go files here." A needle without it is satisfied by the local
	// line on any machine lacking gremlins, so this would pass while the remote
	// attribution it is testing was missing entirely.
	if !strings.Contains(withAdapter, "gremlins adapter needs it there") {
		t.Errorf("the adapter gap lost its attribution:\n%s", withAdapter)
	}
	// A tool the adapter loop never claimed must not fall through it with an
	// empty name — the whole reason that loop is gated on needBy.
	if strings.Contains(withGap, "adapter needs it there") {
		t.Errorf("a lane's missing tool was attributed to an unnamed adapter:\n%s", withGap)
	}
}

// TestDoctorAttributesASharedToolToItsAdapter: when a lane and an adapter want
// the SAME binary, the gap is an issue attributed to the adapter — the adapter
// has no local fallback to take — and the lane's own row still names it.
func TestDoctorAttributesASharedToolToItsAdapter(t *testing.T) {
	doctorLaneFixture(t, "helicon", []string{"gremlins"}, `[[runtime.test_lane]]
name = "mut"
match = ["internal/**"]
command = "gremlins unleash"`)
	fakeProbe(t, func(_ remote.Target, _ []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Missing: []string{"gremlins"}}, nil
	})

	var out string
	if got := doctorIssues(t, &out); got != 1 {
		t.Errorf("issues = %d, want 1 — the adapter's gap counts, the lane's does not:\n%s", got, out)
	}
	if strings.Contains(out, "the  adapter") {
		t.Errorf("a tool was attributed to an unnamed adapter:\n%s", out)
	}
	row := lineContaining(t, out, "lane mut will run")
	if !strings.Contains(row, "gremlins") || !strings.Contains(row, "helicon") {
		t.Errorf("the lane row does not name the shared binary and the host: %q", row)
	}
}

// TestDoctorProbesOnceForAdaptersAndLanes: a second probe is a second answer,
// and two answers that differ are the drift c-8's "never disagree" clause
// forbids.
func TestDoctorProbesOnceForAdaptersAndLanes(t *testing.T) {
	doctorLaneFixture(t, "helicon", []string{"gremlins"}, doctorGoAndWebLanes)
	var asked []string
	calls := fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		asked = append([]string(nil), tools...)
		return remote.Readiness{Cores: 8}, nil
	})

	var out string
	doctorIssues(t, &out)

	if *calls != 1 {
		t.Fatalf("doctor probed %d times, want exactly 1", *calls)
	}
	for _, want := range []string{"go", "pnpm"} {
		if !contains(asked, want) {
			t.Errorf("the probe did not ask for %q: %v", want, asked)
		}
	}
	n := 0
	for _, tool := range asked {
		if tool == "go" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the gremlins tool and the go lane's tool were probed separately: %v", asked)
	}
}

// TestDoctorReusesTheRunsDerivation: doctor re-deriving a lane's toolchain
// would be a copy of the rule, and a copy drifts — after which doctor's report
// is about a probe set the run does not use.
func TestDoctorReusesTheRunsDerivation(t *testing.T) {
	doctorLaneFixture(t, "helicon", nil, doctorGoAndWebLanes)
	var asked []string
	fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		asked = append([]string(nil), tools...)
		return remote.Readiness{Cores: 8}, nil
	})
	var out string
	doctorIssues(t, &out)

	root, err := FindRoot()
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(filepath.Join(root, project.File))
	if err != nil {
		t.Fatal(err)
	}
	for _, lane := range p.Runtime.TestLane {
		for _, tool := range testlane.Toolchain(lane.Command, lane.Prepare, lane.Relate, lane.Toolchain) {
			if !contains(asked, tool) {
				t.Errorf("lane %s needs %q and doctor never asked for it: %v", lane.Name, tool, asked)
			}
		}
	}
}

// TestDoctorAndTheRunNameTheSameBinary drives ONE probe answer through both
// surfaces. Either one alone can be self-consistent and still disagree with the
// other, which is the failure c-8 is worded against.
func TestDoctorAndTheRunNameTheSameBinary(t *testing.T) {
	doctorLaneFixture(t, "helicon", nil, doctorGoAndWebLanes)
	fakeProbe(t, func(_ remote.Target, _ []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Missing: []string{"pnpm"}}, nil
	})
	var doctorOut string
	doctorIssues(t, &doctorOut)
	if !strings.Contains(doctorOut, "pnpm") {
		t.Fatalf("doctor named no missing binary:\n%s", doctorOut)
	}

	grantAllLanes(t)
	if err := GrantConsent(mustRoot(t), "go test ./..."); err != nil {
		t.Fatal(err)
	}
	installLaneLookPath(t)
	installSpawnRecorder(t, nil)
	installRemoteRecorder(t, nil)

	var runOut string
	if err := runCmdCapturing(t, &runOut, Test(), "--files", "web/app.ts"); err != nil {
		t.Fatalf("dross test --files: %v", err)
	}
	fallback := lineContaining(t, runOut, "fallback:")
	if !strings.Contains(fallback, "pnpm") {
		t.Errorf("the run's fallback names a different binary from doctor's report:\n%s\n%s", doctorOut, fallback)
	}
}

// TestDoctorLaneLessOutputIsUnchanged: a repo declaring no lane must read
// exactly as it did before this section existed. Asserted as a golden string,
// because "contains the host" would pass on a line that had grown a field.
func TestDoctorLaneLessOutputIsUnchanged(t *testing.T) {
	doctorLaneFixture(t, "helicon", nil, "")
	fakeProbe(t, func(_ remote.Target, _ []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8}, nil
	})

	var out string
	doctorIssues(t, &out)

	const want = "  ✓ helicon reachable — workdir /srv/dross, 8 cores (mutation runs and `dross test`)"
	if !strings.Contains(out, want+"\n") {
		t.Errorf("the reachable line changed shape:\nwant %q\ngot:\n%s", want, out)
	}
	if strings.Contains(out, "lane ") {
		t.Errorf("a repo with no lanes printed a lane row:\n%s", out)
	}
}

// TestDoctorNamesAnUnprobableDerivedToken: the locked first-token rule takes
// `FOO=1 go test` at its word, so a lane can be pinned to local forever by an
// env prefix. Doctor is the only place that is legible, and the remedy is the
// override rather than an install.
func TestDoctorNamesAnUnprobableDerivedToken(t *testing.T) {
	doctorLaneFixture(t, "helicon", nil, `[[runtime.test_lane]]
name = "go"
match = ["internal/**"]
command = "FOO=1 go test ./..."`)
	fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Missing: tools}, nil
	})

	var out string
	doctorIssues(t, &out)

	if !strings.Contains(out, "FOO=1") {
		t.Errorf("doctor did not name the underivable token:\n%s", out)
	}
	if !strings.Contains(out, "--toolchain") {
		t.Errorf("doctor did not name the override as the fix:\n%s", out)
	}
}

// lineContaining returns the first output line holding sub, failing the test
// when there is none. Assertions here are per LINE: "the output mentions the
// lane and the binary" is satisfied by two unrelated rows.
func lineContaining(t *testing.T, out, sub string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, sub) {
			return line
		}
	}
	t.Fatalf("no line containing %q:\n%s", sub, out)
	return ""
}

func mustRoot(t *testing.T) string {
	t.Helper()
	root, err := FindRoot()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// loadDoctorFixtureProject reads back the project the fixture just wrote, so a
// test can call remoteProbeTools directly rather than only through doctor.
func loadDoctorFixtureProject(t *testing.T) *project.Project {
	t.Helper()
	root, err := FindRoot()
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(filepath.Join(root, project.File))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRemoteProbeToolsAttributesLaneTools: a step that carries only a tool name
// cannot say why the host needs it. bootstrap tags its lane steps from this
// map, and the alternative — bootstrap deriving the lanes itself — is the
// private copy its own drift test forbids.
//
// The two-lane tie is decided by lane ORDER, matching the probe list's own
// order: array position is already the tie-break everywhere lanes are read.
func TestRemoteProbeToolsAttributesLaneTools(t *testing.T) {
	doctorLaneFixture(t, "helicon", nil, `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "pnpm test"

[[runtime.test_lane]]
name = "docs"
match = ["docs/**"]
command = "pnpm lint"

[[runtime.test_lane]]
name = "unit"
match = ["internal/**"]
command = "gotestsum ./..."`)

	_, _, laneBy := remoteProbeTools(loadDoctorFixtureProject(t))

	if got := laneBy["pnpm"]; got != "web" {
		t.Errorf("pnpm attributed to %q, want the FIRST lane in order (web)", got)
	}
	if got := laneBy["gotestsum"]; got != "unit" {
		t.Errorf("gotestsum attributed to %q, want unit", got)
	}
}

// TestRemoteProbeToolsKeepsAdapterAttribution: the widening must not disturb
// the map that was already there, and a tool an adapter claimed must NOT also
// be tagged with a lane — one tool has one reason it is being asked for, and a
// caller printing both would report one gap twice.
func TestRemoteProbeToolsKeepsAdapterAttribution(t *testing.T) {
	// The `mutants` lane spawns the adapter's OWN binary, which is the only way
	// to reach the shared-tool case: `go` is gremlins' RUNTIME, probed
	// separately, and never an entry in the adapter tool map.
	doctorLaneFixture(t, "helicon", []string{"gremlins"}, doctorGoAndWebLanes+`

[[runtime.test_lane]]
name = "mutants"
match = ["internal/mutation/**"]
command = "gremlins unleash ./..."`)

	_, needBy, laneBy := remoteProbeTools(loadDoctorFixtureProject(t))

	if needBy["gremlins"] != "gremlins" {
		t.Errorf("the adapter attribution changed: %v", needBy)
	}
	if _, tagged := laneBy["gremlins"]; tagged {
		t.Errorf("a tool the adapter claimed was also attributed to lane %q", laneBy["gremlins"])
	}
	for tool, adapter := range needBy {
		if lane, tagged := laneBy[tool]; tagged {
			t.Errorf("%q carries both the %s adapter and lane %q", tool, adapter, lane)
		}
	}
	if got := laneBy["pnpm"]; got != "web" {
		t.Errorf("the lane-only tool lost its attribution: %q", got)
	}
	if got := laneBy["go"]; got != "go" {
		t.Errorf("go attributed to %q — it is a lane's tool, not an adapter's (it is gremlins' runtime, probed apart)", got)
	}
}

// TestRemoteProbeToolsListIsUnchanged: this task changes a SIGNATURE, not a
// probe set. A widening that also reordered or grew the list would change what
// every consumer asks the host, silently.
func TestRemoteProbeToolsListIsUnchanged(t *testing.T) {
	doctorLaneFixture(t, "helicon", []string{"gremlins"}, doctorGoAndWebLanes)
	p := loadDoctorFixtureProject(t)

	tools, _, _ := remoteProbeTools(p)

	// Rebuilt here from the two derivations the function is defined in terms
	// of, deduped adapter-first — which is exactly what the list meant before
	// the third return value existed.
	want, _ := remoteMutationTools(p)
	// The host lock's tool sits between the adapters and the lanes
	// (remote-host-mutex); it is the one entry neither derivation produces.
	want = append(want, remote.LockTool)
	seen := map[string]bool{}
	for _, tool := range want {
		seen[tool] = true
	}
	for _, tool := range laneToolUnion(p.Runtime.TestLane) {
		if seen[tool] {
			continue
		}
		seen[tool] = true
		want = append(want, tool)
	}
	if !reflect.DeepEqual(tools, want) {
		t.Errorf("the probe set moved:\n got  %v\n want %v", tools, want)
	}
	// And the dedupe itself, stated rather than implied by the compare.
	counted := map[string]int{}
	for _, tool := range tools {
		counted[tool]++
	}
	for tool, n := range counted {
		if n > 1 {
			t.Errorf("%q appears %d times in the probe set: %v", tool, n, tools)
		}
	}
}

// TestDoctorRemoteSectionSurvivesTheWidening: doctor's own report must be
// untouched. A signature change that also moved a line the user reads would be
// this task doing something it did not claim to.
func TestDoctorRemoteSectionSurvivesTheWidening(t *testing.T) {
	doctorLaneFixture(t, "helicon", []string{"gremlins"}, doctorGoAndWebLanes)
	fakeProbe(t, func(_ remote.Target, _ []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Missing: []string{"pnpm"}}, nil
	})

	var out string
	doctorIssues(t, &out)

	// Pinned as literal expectations rather than against a recomputed string:
	// a golden derived from the same code under test cannot catch the code
	// changing.
	for _, want := range []string{
		"✓ helicon reachable — workdir /srv/dross, 8 cores (mutation runs and `dross test`)",
		"✓ lane go toolchain on helicon: go",
		"⚠ lane web will run on this machine — helicon has no pnpm (lane needs pnpm)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the Remote section lost %q:\n%s", want, out)
		}
	}
	// The lane attribution is a return value, not a report: it must not have
	// leaked into what doctor prints.
	if strings.Contains(out, "laneBy") {
		t.Errorf("the new attribution leaked into doctor's output:\n%s", out)
	}
}

// doctorRelateLane needs one binary for its suite and another for relate.
const doctorRelateLane = `[[runtime.test_lane]]
name = "web"
match = ["web/**"]
command = "pnpm test"
selector = "path"
vouch = true
relate = "node scripts/relate.mjs"`

// TestDoctorAndTheRunBothListRelatesBinary: doctor passing a host the run then
// falls back from is the failure c-8 is worded against, and relate's binary is
// the one a suite-only derivation would miss. The probe, the union and the
// printed row are all asserted, since the first two share a code path and the
// row does not.
func TestDoctorAndTheRunBothListRelatesBinary(t *testing.T) {
	doctorLaneFixture(t, "helicon", []string{"gremlins"}, doctorRelateLane)
	var asked []string
	fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		asked = append([]string(nil), tools...)
		return remote.Readiness{Cores: 8}, nil
	})

	var out string
	doctorIssues(t, &out)

	if want := "✓ lane web toolchain on helicon: pnpm node"; !strings.Contains(out, want) {
		t.Errorf("the Remote section lost relate's binary, want %q:\n%s", want, out)
	}
	if !contains(asked, "node") {
		t.Errorf("doctor never asked the host for relate's binary: %v", asked)
	}
	if union := laneToolUnion(loadDoctorFixtureProject(t).Runtime.TestLane); !contains(union, "node") {
		t.Errorf("the run's union has no relate binary: %v", union)
	}
}

// TestDoctorReportsAHostMissingRelatesBinary: the gap row is what warns a user
// before the run falls back, so it names the binary and the lane's whole set.
func TestDoctorReportsAHostMissingRelatesBinary(t *testing.T) {
	doctorLaneFixture(t, "helicon", []string{"gremlins"}, doctorRelateLane)
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Missing: []string{"node"}}, nil
	})

	var out string
	doctorIssues(t, &out)

	if want := "⚠ lane web will run on this machine — helicon has no node (lane needs pnpm node)"; !strings.Contains(out, want) {
		t.Errorf("the Remote section does not report the gap, want %q:\n%s", want, out)
	}
}

// TestRemoteProbeToolsAttributesRelatesBinaryToItsLane: bootstrap tags a step
// from this map, and an untagged tool has no lane to say why the host needs it.
func TestRemoteProbeToolsAttributesRelatesBinaryToItsLane(t *testing.T) {
	doctorLaneFixture(t, "helicon", []string{"gremlins"}, doctorRelateLane)

	_, _, laneBy := remoteProbeTools(loadDoctorFixtureProject(t))

	if got := laneBy["node"]; got != "web" {
		t.Errorf("node attributed to %q, want web", got)
	}
}

// TestDoctorJudgesTheRuntimeBehindALanesTool: a lane's tool needs its runtime at the
// pinned version just as an adapter's does. gotestsum is all this lane names, and a
// runtime two tools share is asked for and reported once.
func TestDoctorJudgesTheRuntimeBehindALanesTool(t *testing.T) {
	doctorLaneFixture(t, "helicon", []string{"gremlins"}, `[[runtime.test_lane]]
name = "unit"
match = ["internal/**"]
command = "gotestsum ./..."`)
	mustWrite(t, "go.mod", "module x\n\ngo 1.27.5\n")
	var asked []string
	fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		asked = append([]string(nil), tools...)
		return remote.Readiness{Cores: 8, Runtimes: []remote.RuntimeStatus{{Name: "go", Host: has("1.20")}}}, nil
	})

	var out string
	if got := doctorIssues(t, &out); got != 0 {
		t.Errorf("issues = %d, want 0:\n%s", got, out)
	}

	if want := []string{"gremlins", remote.LockTool, "gotestsum", "go"}; !reflect.DeepEqual(asked, want) {
		t.Errorf("asked for %v, want %v", asked, want)
	}
	if n := strings.Count(out, "version mismatch: go: found 1.20"); n != 1 {
		t.Errorf("%d mismatch rows for go, want 1:\n%s", n, out)
	}
}

// TestDoctorLaneRowAndRuntimeRowAgree: a lane whose runtime is on the host at the
// wrong version still runs there, and only the runtime's row warns.
func TestDoctorLaneRowAndRuntimeRowAgree(t *testing.T) {
	doctorLaneFixture(t, "helicon", []string{"gremlins"}, doctorGoAndWebLanes)
	mustWrite(t, "go.mod", "module x\n\ngo 1.27.5\n")
	mustWrite(t, ".nvmrc", "24\n")
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Runtimes: []remote.RuntimeStatus{
			{Name: "go", Host: has("1.20")}, {Name: "node", Host: has("24.20.0")},
		}}, nil
	})

	var out string
	doctorIssues(t, &out)

	for _, want := range []string{
		"  ✓ lane go toolchain on helicon: go\n",
		"  ⚠ version mismatch: go: found 1.20 (the host's own), go.mod pins 1.27.5\n",
		"  ✓ node: 24.20.0 (the host's own) is what .nvmrc pins\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor's output lacks %q:\n%s", want, out)
		}
	}
}
