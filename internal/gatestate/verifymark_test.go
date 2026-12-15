package gatestate

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// holdHelperEnv makes TestVerifyMarkHoldHelper, re-executed alone, a process
// that holds one verify marker until it is killed: "<phase>:<root>".
const holdHelperEnv = "DROSS_GATESTATE_HOLD_HELPER"

// TestVerifyMarkHoldHelper is not a test: TestVerifyMarkClearsWhenHolderDies
// runs the test binary with only this function selected and holdHelperEnv
// set. Without the variable it returns at once.
func TestVerifyMarkHoldHelper(t *testing.T) {
	spec := os.Getenv(holdHelperEnv)
	if spec == "" {
		return
	}
	phase, root, _ := strings.Cut(spec, ":")
	if _, err := HoldVerify(root, phase); err != nil {
		os.Stdout.WriteString("error: " + err.Error() + "\n")
		os.Exit(2)
	}
	os.Stdout.WriteString("held\n")
	time.Sleep(10 * time.Minute)
	os.Exit(0)
}

func holders(t *testing.T, root string) []string {
	t.Helper()
	got, err := VerifyHolders(root)
	if err != nil {
		t.Fatalf("VerifyHolders: %v", err)
	}
	return got
}

func hold(t *testing.T, root, phase string) func() {
	t.Helper()
	release, err := HoldVerify(root, phase)
	if err != nil {
		t.Fatalf("HoldVerify(%q): %v", phase, err)
	}
	t.Cleanup(release)
	return release
}

// TestVerifyMarkClearsWhenHolderDies: liveness is the lock. A holder killed
// without running any cleanup stops reading as running, though its file is
// still on disk.
func TestVerifyMarkClearsWhenHolderDies(t *testing.T) {
	root := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestVerifyMarkHoldHelper$")
	cmd.Env = append(os.Environ(), holdHelperEnv+"=alpha:"+root)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Best-effort teardown for a failed run: by the time it runs the test
		// has usually killed and reaped the helper already, so both calls are
		// expected to fail and their errors say nothing about the test.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "held\n" {
		t.Fatalf("helper did not report holding: %q, %v", line, err)
	}

	if got := holders(t, root); !reflect.DeepEqual(got, []string{"alpha"}) {
		t.Fatalf("holders while the helper lives = %v, want [alpha]", got)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait() // a killed process exits non-zero; the kill is the point

	if got := holders(t, root); len(got) != 0 {
		t.Fatalf("holders after the helper was killed = %v, want none", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".dross", "gate", VerifyDir, "alpha")); err != nil {
		t.Fatalf("marker file should outlive its holder (liveness is the lock, not the file): %v", err)
	}
}

func TestVerifyMarkSharedHolders(t *testing.T) {
	root := t.TempDir()
	first := hold(t, root, "alpha")
	hold(t, root, "alpha")
	first()
	first() // a second release is harmless
	if got := holders(t, root); !reflect.DeepEqual(got, []string{"alpha"}) {
		t.Fatalf("after releasing one of two holders = %v, want [alpha]", got)
	}
}

func TestVerifyMarkNamesEveryPhase(t *testing.T) {
	root := t.TempDir()
	hold(t, root, "beta")
	release := hold(t, root, "alpha")
	if got := holders(t, root); !reflect.DeepEqual(got, []string{"alpha", "beta"}) {
		t.Fatalf("holders = %v, want [alpha beta]", got)
	}
	release()
	if got := holders(t, root); !reflect.DeepEqual(got, []string{"beta"}) {
		t.Fatalf("after releasing alpha = %v, want [beta]", got)
	}
}

// TestVerifyHoldersConcurrentProbesAgree: probes running at once each take a
// brief exclusive lock; none may read another's as a running verify.
func TestVerifyHoldersConcurrentProbesAgree(t *testing.T) {
	root := t.TempDir()
	release := hold(t, root, "alpha")
	release() // the file exists, nobody holds it
	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				got, err := VerifyHolders(root)
				if err != nil || len(got) != 0 {
					errs <- fmt.Sprintf("holders = %v, err = %v", got, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("a concurrent probe read another probe as a running verify: %s", e)
	}
}

// TestVerifyHoldersStalledProbeIsNotAHolder: a probe descheduled mid-probe,
// holding the probe lock and its exclusive lock on a marker far longer than
// any retry window, must not read as a running verify to a probe beside it.
// The second probe waits its turn and then finds the marker free.
func TestVerifyHoldersStalledProbeIsNotAHolder(t *testing.T) {
	root := t.TempDir()
	release := hold(t, root, "alpha")
	release() // the file exists, nobody holds it
	dir := filepath.Join(root, ".dross", "gate", VerifyDir)

	// The stalled probe: the same two locks VerifyHolders takes, in its order.
	lf, err := os.OpenFile(filepath.Join(dir, probeLockFile), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := lockExclusive(lf.Fd()); err != nil {
		t.Fatal(err)
	}
	mf, err := os.Open(filepath.Join(dir, "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	defer mf.Close()
	if err := lockExclusive(mf.Fd()); err != nil {
		t.Fatal(err)
	}
	var finished atomic.Bool
	go func() {
		time.Sleep(50 * time.Millisecond)
		finished.Store(true)
		// Closing drops each lock, marker first, as a finishing probe would.
		_ = mf.Close() // a second close from the defers is harmless
		_ = lf.Close()
	}()

	got := holders(t, root)
	if len(got) != 0 {
		t.Fatalf("holders beside a stalled probe = %v, want none: the probe read as a running verify", got)
	}
	if !finished.Load() {
		t.Fatal("VerifyHolders returned while the stalled probe still held the probe lock: probes are not taking turns")
	}
}

func TestVerifyMarkContentIsIgnored(t *testing.T) {
	if runtime.GOOS == "windows" {
		// LockFileEx locks are mandatory: another handle cannot write a
		// held marker there, so the scribble below cannot happen.
		t.Skip("windows file locks are mandatory")
	}
	root := t.TempDir()
	hold(t, root, "alpha")
	path := filepath.Join(root, ".dross", "gate", VerifyDir, "alpha")
	for _, body := range []string{"", "\x00garbage{not json\n"} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := holders(t, root); !reflect.DeepEqual(got, []string{"alpha"}) {
			t.Fatalf("body %q: holders = %v, want [alpha]", body, got)
		}
	}
	// A stale file nobody holds, whatever it says, is not running.
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "beta"), []byte("running pid 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := holders(t, root); !reflect.DeepEqual(got, []string{"alpha"}) {
		t.Fatalf("an unheld file read as running: %v", got)
	}
}

func TestVerifyHoldersCreatesNothing(t *testing.T) {
	root := t.TempDir()
	if got := holders(t, root); got != nil {
		t.Fatalf("holders in an empty repo = %v", got)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("VerifyHolders created %v", entries)
	}
}

func TestVerifyMarkStaysOutOfGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	hold(t, root, "alpha")
	holders(t, root) // the probe's own lock file must stay out of git too
	out, err := exec.Command("git", "-C", root, "status", "--porcelain", "--untracked-files=all").CombinedOutput()
	if err != nil {
		t.Fatalf("git status: %v\n%s", err, out)
	}
	if len(out) != 0 {
		t.Fatalf("a held marker shows in git status:\n%s", out)
	}
}

func TestVerifyMarkRefusesPathPhases(t *testing.T) {
	root := t.TempDir()
	for _, phase := range []string{"", ".", "..", "a/b", "../x", `a\b`, "a\x00b", ".hidden"} {
		if _, err := HoldVerify(root, phase); !errors.Is(err, ErrBadVerifyPhase) {
			t.Errorf("HoldVerify(%q) err = %v, want ErrBadVerifyPhase", phase, err)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a refused phase wrote %v", entries)
	}
}

// TestVerifyMarkBuildsForWindows: goreleaser ships a windows binary and no PR
// CI job builds one, so a broken flock_windows.go — or any other file the
// windows build alone compiles — would first surface at release. It builds the
// whole module, from its root two directories up.
func TestVerifyMarkBuildsForWindows(t *testing.T) {
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if _, err := os.Stat(gobin); err != nil {
		t.Skip("no go toolchain beside this test binary")
	}
	cmd := exec.Command(gobin, "build", "-o", os.DevNull, "./...")
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("GOOS=windows go build: %v\n%s", err, out)
	}
}
