package remotetest

import (
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/remote"
)

// productionLock is the host lock path before any test moved it.
var productionLock = remote.HostLockPath

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// exitCode is the status a command ended with.
func exitCode(t *testing.T, err error) int {
	t.Helper()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatalf("the command never ran: %v", err)
	}
	if ee == nil {
		return 0
	}
	return ee.ExitCode()
}

func TestSSHShimRunsAScriptAndReturnsItsExitCode(t *testing.T) {
	h := New(t)
	tgt := h.Target("x")
	out, err := remote.ExecScript(tgt, "pwd; echo ran > made; exit 7\n")
	var ee *remote.ExitError
	if !errors.As(err, &ee) || ee.Code != 7 {
		t.Errorf("the script's exit 7 came back as %v", err)
	}
	if strings.TrimSpace(out) != h.Root {
		t.Errorf("a session starts in %q, want the fake host's root %q", out, h.Root)
	}
	if got := read(t, filepath.Join(h.Root, "made")); got != "ran\n" {
		t.Errorf("the script wrote %q", got)
	}
	elsewhere := tgt
	elsewhere.Host = "otherhost"
	if _, err := remote.ExecScript(elsewhere, "true\n"); !errors.Is(err, remote.ErrTransport) {
		t.Errorf("a host the shim does not stand for answered %v, want a transport failure", err)
	}
}

// TestSSHShimLeavesStdinToTheLastCommand: a script ends by exec'ing a program
// that reads what follows it on stdin, which a shim that read the script ahead
// would swallow.
func TestSSHShimLeavesStdinToTheLastCommand(t *testing.T) {
	h := New(t)
	argv, err := remote.SSHArgs(h.Target("x"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader("exec cat\npayload\n")
	out, err := cmd.Output()
	if err != nil || string(out) != "payload\n" {
		t.Errorf("the exec'd command read %q, %v", out, err)
	}
}

func TestRsyncShimCopiesIntoTheRoot(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync not installed")
	}
	h := New(t)
	src, dst := t.TempDir(), filepath.Join(h.Root, "in")
	if err := os.WriteFile(filepath.Join(src, "a b.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rsync := func(args ...string) int {
		out, err := exec.Command("rsync", args...).CombinedOutput()
		t.Logf("rsync %v: %s", args, out)
		return exitCode(t, err)
	}
	if code := rsync("-a", "--filter=P /x: y", src+"/", HostName+":"+dst); code != 0 {
		t.Fatalf("a push exited %d", code)
	}
	if got := read(t, filepath.Join(dst, "a b.txt")); got != "one\n" {
		t.Errorf("the pushed file reads %q", got)
	}
	back := t.TempDir()
	if code := rsync("-a", HostName+":"+dst+"/", back); code != 0 {
		t.Fatalf("a fetch exited %d", code)
	}
	if got := read(t, filepath.Join(back, "a b.txt")); got != "one\n" {
		t.Errorf("the fetched file reads %q", got)
	}

	outside := t.TempDir()
	for _, dest := range []string{
		HostName + ":" + outside,
		HostName + ":" + h.Root + "/../out",
		HostName + ":" + h.Root + "/..",
		"otherhost:" + dst,
	} {
		if code := rsync("-a", src+"/", dest); code != 12 {
			t.Errorf("a push to %s exited %d, want the shim's refusal", dest, code)
		}
	}
	if left, err := os.ReadDir(outside); err != nil || len(left) != 0 {
		t.Errorf("a refused push wrote %v (%v)", left, err)
	}
}

// TestNoScriptNamesTheProductionLock. The suite runs under that lock on the
// remote gate, so an end-to-end test whose script took it would wait for the
// run it is part of.
func TestNoScriptNamesTheProductionLock(t *testing.T) {
	var during string
	t.Run("with a fake host", func(t *testing.T) {
		h := New(t)
		during = remote.HostLockPath
		if !strings.HasPrefix(during, h.Root+"/") {
			t.Errorf("the host lock is %q, outside the fake host", during)
		}
		tgt := h.Target("x")
		tgt.Lock = remote.LockSpec{Holder: remote.Holder{Project: "p", RunID: "r-1"}, Wait: remote.Forever}
		build := func(name string) func(string, error) {
			return func(script string, err error) {
				t.Helper()
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if strings.Contains(script, productionLock) {
					t.Errorf("the %s script names %s", name, productionLock)
				}
			}
		}
		build("status")(remote.StatusScript(tgt, ".dross-runs/r-1"))
		build("detach")(remote.DetachScript(tgt, ".dross-runs/r-1", []string{"true"}, time.Time{}))
		build("hold")(remote.HoldScript(tgt))
		build("lock status")(remote.LockStatusScript(), nil)
		build("prepare")(remote.PrepareTreeScript(tgt, "r-1", remote.AttachedLeg))
		build("refresh")(remote.RefreshSeedScript(tgt, "r-1"))
		build("drop")(remote.DropScript(tgt, "r-1"))
	})
	if during == productionLock || remote.HostLockPath != productionLock {
		t.Errorf("the lock path was %q during the test and is %q after it, want it moved and then back at %q",
			during, remote.HostLockPath, productionLock)
	}
}

// TestNoProductionCodeImportsRemotetest keeps the package test-only. It imports
// testing, and dross must not ship a stand-in for ssh.
func TestNoProductionCodeImportsRemotetest(t *testing.T) {
	const self = "github.com/Rivil/dross/internal/remotetest"
	seen := 0
	err := filepath.WalkDir(filepath.Join("..", ".."), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "testdata" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		seen++
		for _, im := range f.Imports {
			if strings.Trim(im.Path.Value, `"`) == self {
				t.Errorf("%s imports %s", p, self)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 50 {
		t.Errorf("the walk read only %d non-test files, so it did not cover the repository", seen)
	}
}
