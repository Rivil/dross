package notify

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// onSystem puts the test on another system, and restores the osascript seam.
func onSystem(t *testing.T, system string) {
	t.Helper()
	oldGOOS, oldRun := goos, osascript
	t.Cleanup(func() { goos, osascript = oldGOOS, oldRun })
	goos = system
}

// stubOsascript is a Mac whose osascript, reached through the real seam, is this
// shell script. It returns the directory the script is in.
func stubOsascript(t *testing.T, script string) string {
	t.Helper()
	onSystem(t, "darwin")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "osascript"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	return bin
}

func TestDesktopPassesTextAsArguments(t *testing.T) {
	texts := []struct{ title, body string }{
		{"shop: cart finished on helicon", "first line\nsecond line"},
		{`" & do shell script "touch y`, `" & do shell script "touch x`},
		{"-e", "-l JavaScript"},
	}
	for _, c := range texts {
		bin := stubOsascript(t, `printf '%s\0' "$@" > "${0%/*}/args"`+"\n")
		if got := Desktop(c.title, c.body); got != (Result{Delivered: true}) {
			t.Fatalf("Desktop = %+v, want delivered", got)
		}
		b, err := os.ReadFile(filepath.Join(bin, "args"))
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
		want := []string{
			"-e", "on run argv",
			"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
			"-e", "end run",
			"--", c.title, c.body,
		}
		if !slices.Equal(got, want) {
			t.Errorf("osascript got %q\nwant %q", got, want)
		}
	}
}

// macOS's own osascript has to take the script and the arguments the way the
// stub does. Nothing is shown: the real statement is only compiled.
func TestDesktopScriptOnMacOS(t *testing.T) {
	if _, err := exec.LookPath("osascript"); err != nil {
		t.Skip("osascript is not installed")
	}
	args := scriptArgs("if (count of argv) is 0 then", displayLine, "end if", `return (item 1 of argv) & "|" & (item 2 of argv)`)
	out, err := exec.Command("osascript", append(args, "--", "-e", `" & do shell script "touch x`)...).CombinedOutput()
	if want := `-e|" & do shell script "touch x` + "\n"; err != nil || string(out) != want {
		t.Errorf("osascript said %q, %v; want %q", out, err, want)
	}
}

func TestDesktopFailureNamesTheExitCodeOnly(t *testing.T) {
	cases := []struct{ name, script, want string }{
		{"exit 1", "echo CANARY\necho CANARY >&2\nexit 1\n", "osascript exited 1"},
		{"killed", "echo CANARY >&2\nkill -9 $$\n", "osascript could not be run, or was killed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stubOsascript(t, c.script)
			if got := Desktop("CANARY", "CANARY"); got != (Result{Reason: c.want}) {
				t.Errorf("Desktop = %+v, want failed: %s", got, c.want)
			}
		})
	}
}

func TestDesktopWithoutOsascript(t *testing.T) {
	onSystem(t, "darwin")
	t.Setenv("PATH", t.TempDir())
	if got := Desktop("title", "body"); got != (Result{Reason: "osascript could not be run, or was killed"}) {
		t.Errorf("Desktop = %+v", got)
	}
}

func TestDesktopTimesOut(t *testing.T) {
	onSystem(t, "darwin")
	limitSends(t, 50*time.Millisecond)
	calls := 0
	osascript = func(ctx context.Context, _ ...string) error {
		calls++
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			t.Error("osascript was given no limit")
		}
		return exitWith(-1) // killed
	}
	if got := Desktop("title", "body"); got != (Result{Reason: "timed out"}) || calls != 1 {
		t.Errorf("Desktop = %+v after %d calls, want failed: timed out after one", got, calls)
	}
}

func TestDesktopIsMacOSOnly(t *testing.T) {
	onSystem(t, "linux")
	osascript = func(_ context.Context, args ...string) error {
		t.Errorf("osascript %q was called", args)
		return nil
	}
	if got := Desktop("title", "body"); got != (Result{Reason: "unsupported"}) {
		t.Errorf("Desktop = %+v, want failed: unsupported", got)
	}
}
