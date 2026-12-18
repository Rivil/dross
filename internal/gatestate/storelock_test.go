package gatestate

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// dispatchHelperEnv makes TestDispatchHoldHelper, re-executed alone, a process
// that holds one dispatch lock until it is killed: "<run id>:<root>".
const dispatchHelperEnv = "DROSS_GATESTATE_DISPATCH_HELPER"

// TestDispatchHoldHelper is not a test: TestDispatchLockClearsWhenHolderDies
// runs the test binary with only this function selected and dispatchHelperEnv
// set. Without the variable it returns at once.
func TestDispatchHoldHelper(t *testing.T) {
	spec := os.Getenv(dispatchHelperEnv)
	if spec == "" {
		return
	}
	id, root, _ := strings.Cut(spec, ":")
	// Neither write's error is checked: the parent reads this output, and fails
	// its test when the line it waits for does not arrive.
	if _, err := HoldDispatch(root, id); err != nil {
		_, _ = os.Stdout.WriteString("error: " + err.Error() + "\n")
		os.Exit(2)
	}
	_, _ = os.Stdout.WriteString("held\n")
	time.Sleep(10 * time.Minute)
	os.Exit(0)
}

func dispatching(t *testing.T, root string) []string {
	t.Helper()
	got, err := DispatchHolders(root)
	if err != nil {
		t.Fatalf("DispatchHolders: %v", err)
	}
	return got
}

func holdDispatch(t *testing.T, root, id string) func() {
	t.Helper()
	release, err := HoldDispatch(root, id)
	if err != nil {
		t.Fatalf("HoldDispatch(%q): %v", id, err)
	}
	t.Cleanup(release)
	return release
}

// TestDispatchLockClearsWhenHolderDies: the killed holder's file is still on
// disk and no longer reads as a dispatch.
func TestDispatchLockClearsWhenHolderDies(t *testing.T) {
	root := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestDispatchHoldHelper$")
	cmd.Env = append(os.Environ(), dispatchHelperEnv+"=r-1:"+root)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Best-effort teardown for a failed run; the test has usually killed and
		// reaped the helper by now, so both calls are expected to fail.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "held\n" {
		t.Fatalf("helper did not report holding: %q, %v", line, err)
	}
	if got := dispatching(t, root); !reflect.DeepEqual(got, []string{"r-1"}) {
		t.Fatalf("holders while the helper lives = %v, want [r-1]", got)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait() // a killed process exits non-zero; the kill is the point
	if got := dispatching(t, root); len(got) != 0 {
		t.Fatalf("holders after the helper was killed = %v, want none", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".dross", "gate", DispatchDir, "r-1")); err != nil {
		t.Fatalf("the killed holder's file should still be there, or this proves nothing about the lock: %v", err)
	}
}

// TestDispatchLockNamesEachRun: every held id is listed, a released one is not,
// and its file goes with it.
func TestDispatchLockNamesEachRun(t *testing.T) {
	root := t.TempDir()
	if got := dispatching(t, root); got != nil {
		t.Fatalf("holders in an empty repo = %v", got)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("asking created %v (err %v)", entries, err)
	}
	holdDispatch(t, root, "r-b")
	release := holdDispatch(t, root, "r-a")
	if got := dispatching(t, root); !reflect.DeepEqual(got, []string{"r-a", "r-b"}) {
		t.Fatalf("holders = %v, want [r-a r-b]", got)
	}
	release()
	release() // a second release is harmless
	if got := dispatching(t, root); !reflect.DeepEqual(got, []string{"r-b"}) {
		t.Fatalf("holders after releasing r-a = %v, want [r-b]", got)
	}
	entries, err := os.ReadDir(filepath.Join(root, ".dross", "gate", DispatchDir))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "r-b" {
		t.Errorf("dispatch files = %v, want only r-b", entries)
	}
}

// TestDispatchLockIsHeldOnce: release deletes the file, so a second holder of
// the same id would lose its lock to the first one's release.
func TestDispatchLockIsHeldOnce(t *testing.T) {
	root := t.TempDir()
	holdDispatch(t, root, "r-1")
	if _, err := HoldDispatch(root, "r-1"); err == nil || !strings.Contains(err.Error(), "r-1") {
		t.Fatalf("a second hold of one run id gave %v, want a refusal naming it", err)
	}
	if got := dispatching(t, root); !reflect.DeepEqual(got, []string{"r-1"}) {
		t.Errorf("after the refused hold, holders = %v, want [r-1]", got)
	}
}

func TestDispatchLockRefusesPathIDs(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"", ".", "..", "a/b", "../x", `a\b`, "a\x00b", ".hidden", " r-1"} {
		if _, err := HoldDispatch(root, id); !errors.Is(err, ErrBadRunID) {
			t.Errorf("HoldDispatch(%q) err = %v, want ErrBadRunID", id, err)
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("a refused id wrote %v (err %v)", entries, err)
	}
}

// TestWithLocalStoreTakesTurns: while one caller is inside the lock, no other
// one is.
func TestWithLocalStoreTakesTurns(t *testing.T) {
	root := t.TempDir()
	inside := make(chan struct{}, 1)
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- WithLocalStore(root, func() error {
				select {
				case inside <- struct{}{}:
				default:
					return errors.New("two callers were inside the lock at once")
				}
				time.Sleep(2 * time.Millisecond)
				<-inside
				return nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestWithLocalStoreReturnsTheError: the caller's failure comes back as it was,
// and the lock does not outlive the call.
func TestWithLocalStoreReturnsTheError(t *testing.T) {
	root := t.TempDir()
	boom := errors.New("boom")
	if err := WithLocalStore(root, func() error { return boom }); err != boom {
		t.Fatalf("err = %v, want the one fn returned", err)
	}
	ran := make(chan error, 1)
	go func() { ran <- WithLocalStore(root, func() error { return nil }) }()
	select {
	case err := <-ran:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the lock is still held after a failed call")
	}
}

// TestStoreLocksStayOutOfGit: the repo has no .gitignore at all.
func TestStoreLocksStayOutOfGit(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	git("init", "-q")
	holdDispatch(t, root, "r-1")
	if err := WithLocalStore(root, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(Path(root, localStoreLockFile)); err != nil {
		t.Fatalf("no lock file, so its absence from git status proves nothing: %v", err)
	}
	if out := git("status", "--porcelain", "--untracked-files=all"); out != "" {
		t.Errorf("the lock files show in git status:\n%s", out)
	}
}
