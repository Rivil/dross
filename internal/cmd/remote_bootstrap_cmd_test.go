package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/toolchain"
)

// execRecorder replaces the install seam and records every step it was handed,
// in order: a tool's or a line's argv, and for a runtime its name and the version
// to install, or "retire". Whether anything was run at all is half of what these
// tests assert: a dry run that "reported" correctly while installing would be the
// worst possible pass.
type execRecorder struct {
	argvs [][]string
	err   error
	// fail, when set, decides per step instead of err.
	fail func(bootstrapStep) error
	hold fakeHold
}

func (r *execRecorder) install(t *testing.T) {
	t.Helper()
	r.hold.install(t)
	stubBootstrapRun(t, func(_ remote.Target, s bootstrapStep) error {
		r.argvs = append(r.argvs, stepArgv(s))
		if r.fail != nil {
			return r.fail(s)
		}
		return r.err
	})
}

func stubBootstrapRun(t *testing.T, run func(remote.Target, bootstrapStep) error) {
	t.Helper()
	orig := bootstrapRunFn
	bootstrapRunFn = func(tgt remote.Target, s bootstrapStep) (string, error) { return "", run(tgt, s) }
	t.Cleanup(func() { bootstrapRunFn = orig })
}

func stepArgv(s bootstrapStep) []string {
	switch {
	case s.Runtime == nil:
		return append([]string(nil), s.Argv...)
	case s.Runtime.Action == runtimeRetire:
		return []string{string(s.Runtime.Runtime), "retire"}
	}
	return []string{string(s.Runtime.Runtime), s.Runtime.Release.Version}
}

// fakeHold stands in for the host lock.
type fakeHold struct {
	// refuse is why a host's lock cannot be had, by host.
	refuse          map[string]error
	lost            bool
	taken, released int
}

func (h *fakeHold) Lost() bool     { return h.lost }
func (h *fakeHold) Release() error { h.released++; return nil }

func (h *fakeHold) install(t *testing.T) {
	t.Helper()
	orig := toolchainHoldFn
	toolchainHoldFn = func(tgt remote.Target) (toolchainHold, error) {
		if tgt.Lock.Holder.RunID == "" || tgt.Lock.Wait != (remote.WaitPolicy{}) {
			t.Errorf("the lock was asked for as %+v, want a run id and no wait", tgt.Lock)
		}
		if err := h.refuse[tgt.Host]; err != nil {
			return nil, err
		}
		h.taken++
		return h, nil
	}
	t.Cleanup(func() { toolchainHoldFn = orig })
}

// bootstrapFixture is a repo with a remote granted and an adapter allowlist, so
// the tool set under test is exactly the one named. It pins every runtime, at
// versions the release lookup has.
func bootstrapFixture(t *testing.T, adapters ...string) string {
	t.Helper()
	doctorRemoteFixture(t, "helicon", "/srv/dross", adapters)
	root, err := FindRoot()
	if err != nil {
		t.Fatal(err)
	}
	pinRuntimes(t, filepath.Dir(root))
	withReleases(t, pinnedReleases{})
	return root
}

// unpin takes a file bootstrapFixture wrote out of the repo again.
func unpin(t *testing.T, root, file string) {
	t.Helper()
	if err := os.Remove(filepath.Join(filepath.Dir(root), file)); err != nil {
		t.Fatal(err)
	}
}

// runBootstrap runs the command. A probe stub that does not say which runtimes the
// host has gets the answer withRuntimes gives.
func runBootstrap(t *testing.T, args ...string) (string, error) {
	t.Helper()
	stub := remoteProbeFn
	remoteProbeFn = func(tgt remote.Target, tools []string) (remote.Readiness, error) {
		r, err := stub(tgt, tools)
		if err != nil {
			return r, err
		}
		return withRuntimes(r, tools), nil
	}
	defer func() { remoteProbeFn = stub }()
	var err error
	out := captureStdout(t, func() { err = runCmd(t, Remote(), append([]string{"bootstrap"}, args...)...) })
	return out, err
}

// TestBootstrapDryRunInstallsNothing: c-2. The default has to be the safe one —
// the command's whole job is to modify a machine that is not this one, and a
// verb that installed on sight makes "show me what you would do" unaskable.
func TestBootstrapDryRunInstallsNothing(t *testing.T) {
	bootstrapFixture(t, "gremlins")
	probeMissing(t, "gremlins") // go present, gremlins absent
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t)
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, out)
	}

	for _, want := range []string{"gremlins", "go install", "helicon"} {
		if !strings.Contains(out, want) {
			t.Errorf("the dry run does not name %q:\n%s", want, out)
		}
	}
	if len(rec.argvs) != 0 {
		t.Errorf("the dry run ran %d command(s) on the host: %v", len(rec.argvs), rec.argvs)
	}
}

// TestBootstrapDryRunClosingMessage: a dry run that found only installable work
// ends by offering the remedy that would do it.
//
// The two closing messages are not decoration — they are the difference between
// "one flag fixes this" and "something has to be added first". A run that printed
// the wrong one would send the reader to --apply for a gap --apply cannot close.
func TestBootstrapDryRunClosingMessage(t *testing.T) {
	bootstrapFixture(t, "gremlins")
	probeMissing(t, "gremlins") // installable: go is present
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t)
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if !strings.Contains(out, "--apply") {
		t.Errorf("a dry run with installable work does not offer --apply:\n%s", out)
	}
	if strings.Contains(out, "refused") {
		t.Errorf("a dry run with no refusals speaks of some:\n%s", out)
	}
}

// TestBootstrapDryRunWithRefusalClosingMessage: the other arm. --apply never
// installs a runtime the repo does not pin, so a run with that gap must not offer
// it as the remedy.
func TestBootstrapDryRunWithRefusalClosingMessage(t *testing.T) {
	unpin(t, bootstrapFixture(t, "gremlins"), "go.mod")
	probeMissing(t, "gremlins", "go") // the runtime itself is missing
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t)
	if err == nil {
		t.Fatalf("a dry run carrying a refusal exited 0:\n%s", out)
	}
	if !strings.Contains(out, "each line says why") || !strings.Contains(out, "go.mod") {
		t.Errorf("a refusal-carrying dry run does not say what to do:\n%s", out)
	}
	if strings.Contains(out, "Re-run with --apply") {
		t.Errorf("an unpinned runtime was offered --apply as the fix, which cannot work:\n%s", out)
	}
	if len(rec.argvs) != 0 {
		t.Errorf("a dry run reached the host: %v", rec.argvs)
	}
}

// TestBootstrapApplyInstalls: c-1. --apply runs exactly what the dry run
// promised, in order — a verb whose preview and action differ is worse than one
// with no preview.
func TestBootstrapApplyInstalls(t *testing.T) {
	bootstrapFixture(t, "gremlins")
	probeMissing(t, "gremlins")
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t, "--apply")
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}

	if len(rec.argvs) != 1 {
		t.Fatalf("ran %d command(s), want exactly 1: %v", len(rec.argvs), rec.argvs)
	}
	got := rec.argvs[0]
	if got[0] != "go" || got[1] != "install" {
		t.Errorf("ran %v, want a `go install`", got)
	}
	if strings.HasSuffix(got[len(got)-1], "@latest") {
		t.Errorf("installed an unpinned spec: %v", got)
	}
	if !strings.Contains(out, "1 installed") {
		t.Errorf("the run does not report what it installed:\n%s", out)
	}
}

// TestBootstrapClearsDoctor is c-1 end to end: after the install the thing that
// reported the gap stops reporting it. The probe is what both surfaces read, so
// a host that now has the tool must satisfy doctor without anything else
// changing.
func TestBootstrapClearsDoctor(t *testing.T) {
	root := bootstrapFixture(t, "gremlins")
	repoDir := filepath.Dir(root)

	// Before: gremlins absent, and doctor says so.
	restore := probeMissing(t, "gremlins")
	_ = restore
	var before string
	beforeIssues := captureRemoteDoctor(t, root, repoDir, &before)
	if beforeIssues == 0 || !strings.Contains(before, "gremlins") {
		t.Fatalf("doctor reports no missing gremlins to fix:\n%s", before)
	}

	rec := &execRecorder{}
	rec.install(t)
	if out, err := runBootstrap(t, "--apply"); err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	if len(rec.argvs) == 0 {
		t.Fatal("nothing was installed, so this proves nothing")
	}

	// After: the host has it, and doctor's Remote section is clean.
	probeMissing(t)
	var after string
	if n := captureRemoteDoctor(t, root, repoDir, &after); n != 0 {
		t.Errorf("doctor still reports %d remote issue(s) after the install:\n%s", n, after)
	}
}

// captureRemoteDoctor runs just the Remote section and returns its issue count.
func captureRemoteDoctor(t *testing.T, root, repoDir string, out *string) int {
	t.Helper()
	p := loadWiringProject(t, root)
	n := 0
	*out = captureStdout(t, func() { n = checkRemoteMutation(root, repoDir, p) })
	return n
}

// TestBootstrapRefusesUngranted: with no host there is nothing to provision,
// and the error has to name the grant — the user's next move is that command.
func TestBootstrapRefusesUngranted(t *testing.T) {
	doctorRemoteFixture(t, "", "", []string{"gremlins"})
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t, "--apply")
	if err == nil {
		t.Fatalf("bootstrap ran with no grant:\n%s", out)
	}
	if !strings.Contains(err.Error(), "dross remote grant") {
		t.Errorf("the refusal does not name the grant command: %v", err)
	}
	if len(rec.argvs) != 0 {
		t.Errorf("an ungranted bootstrap reached the host: %v", rec.argvs)
	}
}

// TestBootstrapReportsRefusalDistinctly: c-3. A refusal is not an install
// failure — the remedies differ and only one of them is dross's to perform —
// but the run still exits non-zero so the gap is not lost.
func TestBootstrapReportsRefusalDistinctly(t *testing.T) {
	unpin(t, bootstrapFixture(t, "gremlins"), "go.mod")
	probeMissing(t, "gremlins", "go") // the runtime itself is absent
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t, "--apply")
	if err == nil {
		t.Fatalf("a refused host exited 0:\n%s", out)
	}
	if len(rec.argvs) != 0 {
		t.Errorf("bootstrap installed something despite refusing: %v", rec.argvs)
	}
	if !strings.Contains(out, "refused") {
		t.Errorf("the output does not report a refusal:\n%s", out)
	}
	if !strings.Contains(out, "go") {
		t.Errorf("the refusal does not name the runtime the host needs:\n%s", out)
	}
	if strings.Contains(out, "1 installed") {
		t.Errorf("a refusal was counted as an install:\n%s", out)
	}
}

// TestBootstrapSkipsProvisionedHost: re-running must be a no-op. That property
// is what makes --apply safe to repeat from a script.
func TestBootstrapSkipsProvisionedHost(t *testing.T) {
	bootstrapFixture(t, "gremlins")
	probeMissing(t) // nothing missing
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t, "--apply")
	if err != nil {
		t.Fatalf("a provisioned host errored: %v\n%s", err, out)
	}
	if len(rec.argvs) != 0 {
		t.Errorf("a provisioned host was reinstalled: %v", rec.argvs)
	}
	if !strings.Contains(out, "already installed") {
		t.Errorf("the output does not say the tool was already there:\n%s", out)
	}
}

// TestBootstrapContinuesPastFailure: independent tools. Stopping at the first
// failure leaves a host half-provisioned for reasons that had nothing to do
// with the tools never attempted.
func TestBootstrapContinuesPastFailure(t *testing.T) {
	bootstrapFixture(t, "gremlins", "stryker", "stryker-net")
	probeMissing(t, "gremlins", "npx", "dotnet")
	rec := &execRecorder{err: errors.New("install exploded")}
	rec.install(t)

	out, err := runBootstrap(t, "--apply")
	if err == nil {
		t.Fatalf("a run containing a failure exited 0:\n%s", out)
	}
	// gremlins and dotnet fail, and npx is refused because the node that is there
	// lacks it. Every step must still be reported.
	for _, tool := range []string{"gremlins", "npx", "dotnet"} {
		if !strings.Contains(out, tool) {
			t.Errorf("%s was never reported:\n%s", tool, out)
		}
	}
	if !strings.Contains(out, "refused") {
		t.Errorf("the refusal was not reported:\n%s", out)
	}
}

// TestBootstrapTransportFailureIsNotAPlan: an unreachable host must not produce
// a plan proposing to install a whole toolchain onto a machine that is down.
func TestBootstrapTransportFailureIsNotAPlan(t *testing.T) {
	bootstrapFixture(t, "gremlins")
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{}, remote.Classify("ssh", "helicon", 255)
	})
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t, "--apply")
	if err == nil {
		t.Fatalf("an unreachable host produced a bootstrap:\n%s", out)
	}
	if len(rec.argvs) != 0 {
		t.Errorf("an unreachable host was installed onto: %v", rec.argvs)
	}
}

// TestDocsCoverRemoteBootstrap: a verb the docs do not mention is one nobody
// finds, and the README table is the surface a reader scans first.
func TestDocsCoverRemoteBootstrap(t *testing.T) {
	var found bool
	for _, sub := range Remote().Commands() {
		if sub.Name() == "bootstrap" {
			found = true
		}
	}
	if !found {
		t.Error("`bootstrap` does not resolve against the real Remote() tree")
	}

	root := repoRootForDocs(t)
	for _, doc := range []string{"README.md", filepath.Join("docs", "dross.1")} {
		b, err := os.ReadFile(filepath.Join(root, doc))
		if err != nil {
			t.Fatal(err)
		}
		body := string(b)
		if !strings.Contains(body, "remote bootstrap") {
			t.Errorf("%s does not document `dross remote bootstrap`", doc)
		}
		if !strings.Contains(body, "--apply") {
			t.Errorf("%s does not document the --apply flag", doc)
		}
	}
}

// TestAdapterStepsAreUnchangedByLaneCoverage: the adapter half of the report is
// what every existing user reads, and widening bootstrap to cover lanes must be
// invisible to a repo that declares none. A tag that started reading "lane " for
// an adapter step, or a step that lost its adapter's name, would be this change
// altering output it never claimed to touch.
func TestAdapterStepsAreUnchangedByLaneCoverage(t *testing.T) {
	bootstrapFixture(t, "gremlins")
	probeMissing(t, "gremlins")
	rec := &execRecorder{}
	rec.install(t)

	out, err := runBootstrap(t)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "→ gremlins (gremlins) would install: go install "+gremlinsPin) {
		t.Errorf("the adapter step's line moved:\n%s", out)
	}
	if strings.Contains(out, "lane ") {
		t.Errorf("a repo with no lanes printed a lane tag:\n%s", out)
	}
	if strings.Contains(out, "no install line") {
		t.Errorf("a repo with no lanes reached the unreported arm:\n%s", out)
	}
}

// TestBootstrapReportsAMismatch with both versions and the file, on one line, and
// what it would do about it.
func TestBootstrapReportsAMismatch(t *testing.T) {
	for _, tc := range []struct {
		name        string
		host, dross remote.RuntimeCopy
		want        string
	}{
		{"install", has("1.24.1"), remote.RuntimeCopy{}, "→ go (gremlins) would install 1.27.5 — go: found 1.24.1 (the host's own), go.mod pins 1.27.5"},
		{"retire", has("1.27.5"), has("1.24.1"), "→ go (gremlins) would remove dross's copy — go: found 1.24.1 (dross's copy), go.mod pins 1.27.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bootstrapFixture(t, "gremlins")
			fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
				return remote.Readiness{Runtimes: []remote.RuntimeStatus{{Name: "go", Host: tc.host, Dross: tc.dross}}}, nil
			})
			out, err := runBootstrap(t)
			if err != nil || !strings.Contains(out, tc.want) {
				t.Errorf("want %q (%v):\n%s", tc.want, err, out)
			}
			if strings.Contains(out, "go (gremlins) already installed") {
				t.Errorf("a mismatch reads as already installed:\n%s", out)
			}
		})
	}
}

// TestBootstrapApplyStopsAtARuntime: a runtime that could not be installed exits
// non-zero and leaves out the tools behind it, but no others.
func TestBootstrapApplyStopsAtARuntime(t *testing.T) {
	bootstrapLaneFixture(t, bootstrapTwoLanes, "gremlins")
	probeMissing(t, "go", "gremlins", "pnpm")
	rec := &execRecorder{fail: func(s bootstrapStep) error {
		if s.Runtime != nil {
			return errors.New("no room on the disk")
		}
		return nil
	}}
	rec.install(t)

	out, err := runBootstrap(t, "--apply")
	if err == nil {
		t.Errorf("a runtime step that was not done exited 0:\n%s", out)
	}
	for _, want := range []string{
		"→ go (gremlins) installing 1.27.5 — go: not on the host, go.mod pins 1.27.5",
		"✗ no room on the disk",
		"gremlins (gremlins) not attempted — it needs go first",
		"1 installed, 0 refused, 1 failed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q from:\n%s", want, out)
		}
	}
	if len(rec.argvs) != 2 || rec.argvs[0][0] != "go" || rec.argvs[1][0] != "npm" {
		t.Errorf("ran %v, want go's install and pnpm's", rec.argvs)
	}
}

// TestAnUnreachableReleaseListFailsOneStep: with the reason and the exit code, and
// everything else is still planned.
func TestAnUnreachableReleaseListFailsOneStep(t *testing.T) {
	bootstrapFixture(t, "gremlins", "stryker")
	withReleases(t, pinnedReleases{down: map[toolchain.Runtime]error{toolchain.Go: errors.New("go.dev did not answer")}})
	probeMissing(t, "go", "gremlins", "node", "npx")

	out, err := runBootstrap(t)
	if err == nil {
		t.Errorf("a step that failed exited 0:\n%s", out)
	}
	for _, want := range []string{
		"✗ go (gremlins) failed — go: not on the host, go.mod pins 1.27.5: no release to install: go.dev did not answer",
		"→ gremlins (gremlins) would install",
		"→ node (stryker) would install 24.20.0",
		"each line says why",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q from:\n%s", want, out)
		}
	}

	rec := &execRecorder{}
	rec.install(t)
	if out, err := runBootstrap(t, "--apply"); err == nil || !reflect.DeepEqual(rec.argvs, [][]string{{"node", "24.20.0"}}) {
		t.Errorf("--apply ran %v (%v), want node alone: gremlins needs the Go there is no release of\n%s", rec.argvs, err, out)
	}
}
