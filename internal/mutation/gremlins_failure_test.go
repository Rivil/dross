package mutation

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/remote"
)

// The gremlins half of c-1: THREE fatal paths, not two. The attached loop's
// invocation-failed and reportless-exit branches, and Collect's detached site —
// which is the one this repo actually runs.
const canaryG = "CANARY-G-8b03"

// noisyRemoteTool swaps the launcher seam for one whose TOOL leg prints out and
// exits code, leaving every other leg (push, fetch, rm) clean.
//
// scriptRemote's exitingCmd prints nothing, which is exactly what a byte-count
// assertion cannot be written against.
//
// The payload is `cat`-ed from a FILE rather than embedded in the argv. dross
// echoes the invocation into the error on this path — legitimately, it is
// dross-composed argv — so a canary inside the stub's own command line would
// arrive there and read as a leak the production path cannot have.
func noisyRemoteTool(t *testing.T, out string, code int) {
	t.Helper()
	payload := filepath.Join(t.TempDir(), "tool-output.txt")
	if err := os.WriteFile(payload, []byte(out+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := launcherCommand
	launcherCommand = func(argv []string, stdin string) *exec.Cmd {
		cp := append(append([]string(nil), argv...), stdin)
		if matchesLeg(cp, "tool") {
			return exec.Command("sh", "-c", fmt.Sprintf("cat %s; exit %d", payload, code))
		}
		return exec.Command("true")
	}
	t.Cleanup(func() { launcherCommand = orig })
}

// TestGremlinsReportlessExitIsRecorded is the attached fatal path that fires on
// a remote run: the tool exited non-zero and wrote nothing.
//
// Three things have to hold at once and each is a separate way to break it —
// the record must be reachable, the refusal's identity must survive so verify
// still grades the leg, and the tool's output must be on the terminal and not
// in the error.
func TestGremlinsReportlessExitIsRecorded(t *testing.T) {
	failLocalSpawns(t)
	noisyRemoteTool(t, "gremlins: gathering "+canaryG, 7)

	g := remoteGremlins(t.TempDir())
	out, _, err := captureStderr(t, func() (*Report, error) { return g.Run([]string{"internal/cmd/verify.go"}) })
	if err == nil {
		t.Fatal("a reportless non-zero exit returned nil error")
	}

	var rec *toolFailure
	if !errors.As(err, &rec) {
		t.Fatalf("the reportless-exit path returned a bare error, not a record: %v", err)
	}
	if !strings.Contains(err.Error(), "exit status 7") {
		t.Errorf("the record does not name the real exit status:\n%v", err)
	}
	// The refusal keeps its identity, or verify stops grading the leg BLOCKING
	// and cmd/test.go stops classifying it.
	if !errors.Is(err, remote.ErrRemoteCommand) {
		t.Errorf("the reportless refusal no longer satisfies errors.Is(remote.ErrRemoteCommand): %v", err)
	}
	// The whole prefix, not the bare path: a real invocation, echoed below the
	// refusal, carries the path too and would satisfy a looser match.
	if want := "package ./internal/cmd: remote gremlins on helicon exited 7"; !strings.Contains(err.Error(), want) {
		t.Errorf("the refusal does not say %q:\n%v", want, err)
	}
	if !strings.Contains(err.Error(), "unmeasured rather than clean") {
		t.Errorf("dross's own refusal prose was swallowed by the record:\n%v", err)
	}

	if strings.Contains(err.Error(), canaryG) {
		t.Errorf("tool output reached the error, which is what gets persisted:\n%v", err)
	}
	if !strings.Contains(out, canaryG) {
		t.Errorf("the tool's output never reached the terminal:\n%s", out)
	}
	// The tee is what makes the byte count true. Without it the record reports
	// nothing observed while the tool plainly printed.
	if strings.Contains(err.Error(), " 0 bytes") {
		t.Errorf("the record observed 0 bytes of a run that printed — the attached output is not being teed:\n%v", err)
	}
}

// scriptedGremlins swaps the local process seam for a real shell script, so the
// exit code and the signal under test come from a process that actually ended
// that way. The script sees $pkg, the package under test, and $out, the report
// path gremlins was told to write; it runs in the project root.
//
// The body lives in a FILE for the reason noisyRemoteTool's payload does: the
// invocation is echoed into the error, and a canary in argv would read as a leak.
func scriptedGremlins(t *testing.T, body string) *Gremlins {
	t.Helper()
	script := filepath.Join(t.TempDir(), "gremlins.sh")
	parse := `out=; prev=; pkg=; for a in "$@"; do [ "$prev" = --output ] && out=$a; prev=$a; pkg=$a; done` + "\n"
	if err := os.WriteFile(script, []byte(parse+body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := gremlinsBuildCmd
	gremlinsBuildCmd = func(g *Gremlins, args []string) *exec.Cmd {
		cmd := exec.Command("sh", append([]string{script}, args...)...)
		cmd.Dir = g.ProjectRoot
		return cmd
	}
	t.Cleanup(func() { gremlinsBuildCmd = orig })
	return &Gremlins{ProjectRoot: t.TempDir()}
}

// writeGremlinsPayload parks the fixture report where a script can copy it from.
func writeGremlinsPayload(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "payload.json")
	if err := os.WriteFile(p, []byte(fixtureGremlins), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestLocalReportlessExitFailsTheRun is the local half of the reportless rule.
// It used to be a skip, so a package whose tests did not even pass read as one
// with no covered mutants.
func TestLocalReportlessExitFailsTheRun(t *testing.T) {
	g := scriptedGremlins(t, "echo 'gremlins: gathering "+canaryG+"'; exit 1")
	out, rep, err := captureStderr(t, func() (*Report, error) { return g.Run([]string{"internal/x/y.go"}) })
	if err == nil {
		t.Fatalf("a local gremlins that exited 1 and wrote nothing was skipped: %+v", g.Unmeasured)
	}
	if rep != nil {
		t.Errorf("a fatal reportless exit still produced a Report: %+v", rep)
	}
	if len(g.Unmeasured) != 0 {
		t.Errorf("a fatal reportless exit was also filed as Unmeasured: %+v", g.Unmeasured)
	}
	if want := "package ./internal/x: gremlins exited 1 and wrote no report"; !strings.Contains(err.Error(), want) {
		t.Errorf("the error does not say %q:\n%v", want, err)
	}
	// No host took part, so neither remote identity may classify this.
	if errors.Is(err, remote.ErrRemoteCommand) || errors.Is(err, remote.ErrTransport) {
		t.Errorf("a local failure carries a remote identity: %v", err)
	}
	var rec *toolFailure
	if !errors.As(err, &rec) {
		t.Errorf("the local reportless path returned a bare error, not a record: %v", err)
	}
	if strings.Contains(err.Error(), canaryG) {
		t.Errorf("tool output reached the error, which is what gets persisted:\n%v", err)
	}
	if !strings.Contains(out, canaryG) {
		t.Errorf("the tool's output never reached the terminal:\n%s", out)
	}
}

// TestLocalReportlessExitOutweighsAMeasuredPackage: one package scoring cleanly
// must not stand in for one that failed before it was measured.
func TestLocalReportlessExitOutweighsAMeasuredPackage(t *testing.T) {
	g := scriptedGremlins(t, `[ "$pkg" = ./a ] && cp '`+writeGremlinsPayload(t)+`' "$out" && exit 0; exit 2`)
	_, rep, err := captureStderr(t, func() (*Report, error) { return g.Run([]string{"a/x.go", "b/y.go"}) })
	if err == nil {
		t.Fatalf("./a's score was returned as the run's, with ./b unmeasured: %+v", rep)
	}
	if rep != nil {
		t.Errorf("a failed run still returned ./a's report: %+v", rep)
	}
	if want := "package ./b: gremlins exited 2"; !strings.Contains(err.Error(), want) {
		t.Errorf("the error does not say %q:\n%v", want, err)
	}
	// The premise: ./a really was measured before ./b failed.
	if _, serr := os.Stat(GremlinsReportPath(g.ProjectRoot, "./a")); serr != nil {
		t.Errorf("./a wrote no report, so this proves nothing about a mixed run: %v", serr)
	}
}

// TestLocalReportlessRuleSparesTheBenignCases holds the two states the rule must
// not touch: a clean exit with no report, and a bad exit with one.
func TestLocalReportlessRuleSparesTheBenignCases(t *testing.T) {
	t.Run("exit 0 with no report is one missing package", func(t *testing.T) {
		g := scriptedGremlins(t, "exit 0")
		_, rep, err := captureStderr(t, func() (*Report, error) { return g.Run([]string{"internal/x/y.go"}) })
		if err != nil {
			t.Fatalf("a package with no covered mutants was made fatal: %v", err)
		}
		if rep == nil {
			t.Error("a skip must still produce an (empty) Report")
		}
		if len(g.Unmeasured) != 1 || g.Unmeasured[0].Kind != UnmeasuredMissing || g.Unmeasured[0].Package != "./internal/x" {
			t.Errorf("want one UnmeasuredMissing entry for ./internal/x, got %+v", g.Unmeasured)
		}
	})

	t.Run("exit 1 with a report is a bad result", func(t *testing.T) {
		g := scriptedGremlins(t, `cp '`+writeGremlinsPayload(t)+`' "$out"; exit 1`)
		_, rep, err := captureStderr(t, func() (*Report, error) { return g.Run([]string{"internal/x/y.go"}) })
		if err != nil {
			t.Fatalf("surviving mutants (exit 1) were escalated to a failure: %v", err)
		}
		if rep == nil || rep.Killed == 0 || rep.Survived == 0 {
			t.Errorf("the report was not parsed after a tolerated exit 1: %+v", rep)
		}
		if len(g.Unmeasured) != 0 {
			t.Errorf("a measured package was filed as Unmeasured: %+v", g.Unmeasured)
		}
	})
}

// TestLocalKilledGremlinsSaysKilled: a signal death (the OOM killer, usually)
// has no exit code. Go answers -1 for it, which the message must not repeat as a
// status gremlins chose, nor the record as a tool that never started.
func TestLocalKilledGremlinsSaysKilled(t *testing.T) {
	g := scriptedGremlins(t, "kill -9 $$")
	_, _, err := captureStderr(t, func() (*Report, error) { return g.Run([]string{"internal/x/y.go"}) })
	if err == nil {
		t.Fatal("a gremlins killed before writing a report was skipped")
	}
	if want := "package ./internal/x: gremlins was killed by signal 9"; !strings.Contains(err.Error(), want) {
		t.Errorf("the error does not say %q:\n%v", want, err)
	}
	for _, wrong := range []string{"exited -1", "exit status -1", "did not start"} {
		if strings.Contains(err.Error(), wrong) {
			t.Errorf("a signal death is reported as %q:\n%v", wrong, err)
		}
	}
}

// TestGremlinsInvocationFailureIsRecorded is the attached path where the
// process never started. There is no exit status to name, so the record says so
// rather than reporting -1 as though gremlins had chosen it.
func TestGremlinsInvocationFailureIsRecorded(t *testing.T) {
	orig := gremlinsBuildCmd
	gremlinsBuildCmd = func(_ *Gremlins, _ []string) *exec.Cmd {
		return exec.Command("/nonexistent/dross-gremlins-does-not-exist")
	}
	t.Cleanup(func() { gremlinsBuildCmd = orig })

	g := &Gremlins{ProjectRoot: t.TempDir()}
	_, _, err := captureStderr(t, func() (*Report, error) { return g.Run([]string{"internal/cmd/verify.go"}) })
	if err == nil {
		t.Fatal("a gremlins binary that could not be started returned nil error")
	}

	var rec *toolFailure
	if !errors.As(err, &rec) {
		t.Fatalf("the invocation-failed path returned a bare error, not a record: %v", err)
	}
	if !strings.Contains(err.Error(), "did not start") {
		t.Errorf("a start failure does not say so:\n%v", err)
	}
	if strings.Contains(err.Error(), "exit status -1") {
		t.Errorf("a start failure reports an exit status gremlins never chose:\n%v", err)
	}
	// dross's own context survives — the install hint is the actionable half.
	if !strings.Contains(err.Error(), "is gremlins installed?") {
		t.Errorf("the install hint was swallowed by the record:\n%v", err)
	}
}

// TestGremlinsDetachedCollectRecordsNotCaptured is the path this repo actually
// runs, and the reason `capture` has two shapes.
//
// A detached run tees nothing anywhere this process can see. Recording it as
// `0 bytes observed` would be a structurally false claim that gremlins was
// silent; NotCaptured says nobody was watching, which is the true statement.
func TestGremlinsDetachedCollectRecordsNotCaptured(t *testing.T) {
	root := t.TempDir()
	g := &Gremlins{ProjectRoot: root}
	steps, err := g.DetachSteps([]string{"pkga/x.go"})
	if err != nil {
		t.Fatal(err)
	}
	writeStepExit(t, root, steps[0], "9")

	_, err = g.Collect(steps, "helicon")
	if err == nil {
		t.Fatal("a detached package that exited 9 without a report was collected as merely unmeasured")
	}

	var rec *toolFailure
	if !errors.As(err, &rec) {
		t.Fatalf("Collect's fatal path returned a bare error, not a record: %v", err)
	}
	if !strings.Contains(err.Error(), "exit status 9") {
		t.Errorf("the record does not name the real exit status:\n%v", err)
	}
	if !strings.Contains(err.Error(), "detached") {
		t.Errorf("the record does not say why nothing was captured:\n%v", err)
	}
	if strings.Contains(err.Error(), " 0 bytes") || strings.Contains(err.Error(), "bytes of tool output") {
		t.Errorf("a detached run reported a byte count, claiming the tool was silent:\n%v", err)
	}
	// The pre-existing refusal is unchanged: package, code and measuring host.
	for _, want := range []string{steps[0].Package, "exited 9", "helicon"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal no longer names %q: %v", want, err)
		}
	}
	if !errors.Is(err, remote.ErrRemoteCommand) {
		t.Errorf("the detached refusal no longer satisfies errors.Is(remote.ErrRemoteCommand): %v", err)
	}
}

// TestGremlinsRemoteStartFailureStaysTransport is the boundary the record must
// not swallow. A local ssh that could not be started means NOTHING reached the
// host — verify grades that BLOCKING, not FLAG — and naming gremlins would send
// the user to audit an installation that was never consulted.
func TestGremlinsRemoteStartFailureStaysTransport(t *testing.T) {
	failLocalSpawns(t)
	orig := launcherCommand
	launcherCommand = func(argv []string, stdin string) *exec.Cmd {
		cp := append(append([]string(nil), argv...), stdin)
		if matchesLeg(cp, "tool") {
			return exec.Command("/nonexistent/dross-ssh-does-not-exist")
		}
		return exec.Command("true")
	}
	t.Cleanup(func() { launcherCommand = orig })

	g := remoteGremlins(t.TempDir())
	_, _, err := captureStderr(t, func() (*Report, error) { return g.Run([]string{"internal/cmd/verify.go"}) })
	if err == nil {
		t.Fatal("an ssh that could not be started returned nil error")
	}
	if !errors.Is(err, remote.ErrTransport) {
		t.Errorf("the start failure is no longer a transport error, so verify would grade it FLAG: %v", err)
	}
	if !strings.Contains(err.Error(), "helicon") {
		t.Errorf("the error no longer names the host: %v", err)
	}
	var rec *toolFailure
	if errors.As(err, &rec) {
		t.Errorf("a transport failure was recorded as a gremlins tool failure, which sends the user to the wrong box: %v", err)
	}
}
