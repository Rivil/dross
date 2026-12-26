package cmd

// `dross remote clean` on bootHost: the listing, the lock and the removal are the
// real ones, over what a real bootstrap put there.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/remote"
)

const staticcheckLane = `[[runtime.test_lane]]
name = "lint"
match = ["**/*.go"]
command = "staticcheck ./..."
`

func runClean(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var err error
	out := captureStdout(t, func() { err = runCmd(t, Remote(), append([]string{"clean"}, args...)...) })
	return out, err
}

func mustClean(t *testing.T, args ...string) string {
	t.Helper()
	out, err := runClean(t, args...)
	if err != nil {
		t.Fatalf("clean %v: %v\n%s", args, err, out)
	}
	return out
}

func wantExit1(t *testing.T, err error, out string) {
	t.Helper()
	var code *ExitCodeError
	if !errors.As(err, &code) || code.Code != 1 {
		t.Errorf("err = %v, want exit 1:\n%s", err, out)
	}
}

// toolchainDisk is disk without what is outside the toolchain directory. It is
// empty when there is no such directory.
func (b *bootHost) toolchainDisk() map[string]string {
	b.t.Helper()
	dir, err := remote.ToolchainDir(b.tgt)
	if err != nil {
		b.t.Fatal(err)
	}
	got := b.disk()
	for path := range got {
		if path != dir && !strings.HasPrefix(path, dir+"/") {
			delete(got, path)
		}
	}
	return got
}

func (b *bootHost) wantToolchain(there bool) {
	b.t.Helper()
	if n := len(b.toolchainDisk()); (n > 0) != there {
		b.t.Errorf("the toolchain directory has %d entries, want it there: %t", n, there)
	}
}

// line runs an install line on the host, as bootstrap does for a lane.
func (b *bootHost) line(lane, line string) error {
	b.t.Helper()
	if err := os.MkdirAll(b.tgt.Workdir, 0o755); err != nil {
		b.t.Fatal(err)
	}
	script, err := remote.InstallLineScript(b.tgt, lane, line)
	if err != nil {
		b.t.Fatal(err)
	}
	_, err = remote.ExecScript(b.tgt, script)
	return err
}

func TestCleanDryRunListsAndLeavesTheHostAlone(t *testing.T) {
	b := newBootHost(t, staticcheckLane, "gremlins")
	b.publishGo("1.27.5")
	b.apply()
	before, holds := b.disk(), b.holds

	out := mustClean(t)
	_, staticcheck, _ := strings.Cut(staticcheckPin, "@")
	_, gremlins, _ := strings.Cut(gremlinsPin, "@")
	for _, want := range []string{"→ go 1.27.5\n", "→ staticcheck " + staticcheck + "\n", "→ gremlins " + gremlins + "\n", "--apply"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q from:\n%s", want, out)
		}
	}
	// No line was recorded, so there is nothing to say about one.
	for _, not := range []string{"by hand", "install line", "left over"} {
		if strings.Contains(out, not) {
			t.Errorf("says %q without a reason:\n%s", not, out)
		}
	}
	if after := b.disk(); !reflect.DeepEqual(after, before) {
		t.Errorf("the dry run changed the host's disk from\n%v\nto\n%v", before, after)
	}
	if b.holds != holds {
		t.Error("the dry run took the host lock")
	}
}

func TestCleanThenBootstrapPlansTheSameAsAtFirst(t *testing.T) {
	b := newBootHost(t, staticcheckLane, "gremlins")
	b.publishGo("1.27.5")
	first, err := runBootstrap(t)
	if err != nil {
		t.Fatalf("%v\n%s", err, first)
	}
	b.apply()
	if installed, err := runBootstrap(t); err != nil || installed == first {
		t.Fatalf("the install changed nothing in the plan (%v):\n%s", err, installed)
	}

	if out := mustClean(t, "--apply"); !strings.Contains(out, "✓ removed ") {
		t.Errorf("the removal is not reported:\n%s", out)
	}
	b.wantToolchain(false)
	if again, err := runBootstrap(t); err != nil || again != first {
		t.Errorf("after clean the plan (%v) is\n%s\nwant, as at first,\n%s", err, again, first)
	}

	// With nothing there, there is nothing to take the lock for.
	holds := b.holds
	if out := mustClean(t, "--apply"); !strings.Contains(out, "nothing to clean") || b.holds != holds {
		t.Errorf("a second clean took %d lock(s):\n%s", b.holds-holds, out)
	}
}

func TestCleanLeavesTheHostsOwnTools(t *testing.T) {
	b := newBootHost(t, staticcheckLane, "gremlins")
	b.host.Tool(t, "go", b.goProgram("1.27.5"))
	b.host.Tool(t, "gremlins", "#!/bin/sh\necho the host\\'s own\n")
	b.apply()
	b.wantDid(0, 1)

	out := mustClean(t, "--apply")
	if n := strings.Count(out, "  → "); n != 1 || !strings.Contains(out, "→ staticcheck ") {
		t.Errorf("lists %d thing(s), want staticcheck alone:\n%s", n, out)
	}
	b.wantToolchain(false)
	if got := b.says("gremlins"); got != "the host's own" {
		t.Errorf("the host's gremlins says %q", got)
	}
	if out, err := remote.Exec(b.tgt, []string{"staticcheck"}); err == nil {
		t.Errorf("staticcheck still runs: %q", out)
	}
}

// TestCleanPrintsEveryInstallLine in both modes, whether the line succeeded or
// not, and whether the removal did or not.
func TestCleanPrintsEveryInstallLine(t *testing.T) {
	b := newBootHost(t, "", "gremlins")
	if err := b.line("docs", `echo x > "$GOBIN/docs-tool"`); err != nil {
		t.Fatal(err)
	}
	if err := b.line("web", "echo half > \"$GOBIN/half\"\nexit 3"); err == nil {
		t.Fatal("the line that exits 3 succeeded")
	}
	wantLines := func(out string) {
		t.Helper()
		for lane, line := range map[string]string{
			"docs": `echo x > "$GOBIN/docs-tool"`,
			"web":  "echo half > \"$GOBIN/half\"\n      exit 3",
		} {
			if said := lineContaining(t, out, "lane "+lane+" "); !strings.Contains(said, "by hand") {
				t.Errorf("lane %s is not said to need a hand: %q", lane, said)
			}
			if !strings.Contains(out, "      "+line+"\n") {
				t.Errorf("the line of lane %s is not in:\n%s", lane, out)
			}
		}
	}
	wantLines(mustClean(t))

	orig := toolchainRemoveFn
	t.Cleanup(func() { toolchainRemoveFn = orig })
	toolchainRemoveFn = func(tgt remote.Target) (string, error) { return "", remote.Classify("ssh", tgt.Host, 255) }
	out, err := runClean(t, "--apply")
	wantExit1(t, err, out)
	wantLines(out)
	if !strings.Contains(out, "was not removed") || !strings.Contains(out, "again to finish") {
		t.Errorf("a dropped connection is not told as one:\n%s", out)
	}

	toolchainRemoveFn = orig
	wantLines(mustClean(t, "--apply"))
	b.wantToolchain(false)
}

// TestCleanListsWhatCameBeforeTheLock: a line recorded after the first listing is
// printed before its record goes.
func TestCleanListsWhatCameBeforeTheLock(t *testing.T) {
	b := newBootHost(t, "", "gremlins")
	if err := b.line("docs", "true"); err != nil {
		t.Fatal(err)
	}
	b.beforeHold = func() {
		if err := b.line("late", "echo late >/dev/null"); err != nil {
			t.Error(err)
		}
	}
	if out := mustClean(t, "--apply"); !strings.Contains(out, "lane late ") || !strings.Contains(out, "echo late") {
		t.Errorf("the line of lane late is removed unseen:\n%s", out)
	}
	b.wantToolchain(false)
}

func TestCleanRefusesAHostInUse(t *testing.T) {
	session := func(open func(remote.Target, remote.HoldEvents) (*remote.Hold, error)) func(*testing.T, remote.Target) func() {
		return func(t *testing.T, run remote.Target) func() {
			hold, err := open(run, remote.HoldEvents{})
			if err != nil {
				t.Fatal(err)
			}
			return func() {
				if err := hold.Release(); err != nil {
					t.Error(err)
				}
			}
		}
	}
	for name, start := range map[string]func(*testing.T, remote.Target) func(){
		"a leg with the lock": session(remote.Acquire),
		"a suite alongside":   session(remote.Register),
		"a scheduled run": func(t *testing.T, run remote.Target) func() {
			if _, err := exec.LookPath("setsid"); err != nil {
				t.Skip("no setsid on this machine")
			}
			dir := remote.RunsDirName + "/" + run.Lock.Holder.RunID
			script, err := remote.DetachScript(run, dir, []string{"true"}, time.Now().Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if out, err := remote.ExecScript(run, script); err != nil {
				t.Fatalf("dispatch: %v\n%s", err, out)
			}
			// The whole group: the job and the sleep it is in. Each of them has the
			// registration, so wait until both are gone.
			end := `pid=$(cat '` + filepath.Join(run.Workdir, dir, "pid") + `') || exit 1
kill -9 -- "-$pid" || exit 1
i=0
while kill -0 -- "-$pid" 2>/dev/null && [ "$i" -lt 50 ]; do sleep 0.1; i=$((i + 1)); done
`
			return func() {
				if _, err := remote.ExecScript(run, end); err != nil {
					t.Errorf("end the scheduled run: %v", err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBootHost(t, "", "gremlins")
			b.host.NeedFlock(t)
			b.publishGo("1.27.5")
			b.apply()
			run := b.tgt
			run.Lock.Holder = remote.Holder{Project: "other", RunID: "leg-7"}
			stop := start(t, run)
			stopped := false
			defer func() {
				if !stopped {
					stop()
				}
			}()
			before := b.toolchainDisk()

			if out := mustClean(t); !strings.Contains(out, "→ go 1.27.5\n") {
				t.Errorf("the dry run beside a run does not list go:\n%s", out)
			}
			out, err := runClean(t, "--apply")
			wantExit1(t, err, out)
			if !strings.Contains(out, "leg-7") {
				t.Errorf("the run is not named:\n%s", out)
			}
			if after := b.toolchainDisk(); !reflect.DeepEqual(after, before) {
				t.Errorf("the toolchain is now\n%v\nwant\n%v", after, before)
			}

			stopped = true
			stop()
			mustClean(t, "--apply")
			b.wantToolchain(false)
		})
	}
}

// TestCleanStopsWhenTheLockIsLost, and lets go of the host however it ends.
func TestCleanStopsWhenTheLockIsLost(t *testing.T) {
	b := newBootHost(t, "", "gremlins")
	b.publishGo("1.27.5")
	b.apply()
	hold := &fakeHold{lost: true}
	hold.install(t)
	out, err := runClean(t, "--apply")
	wantExit1(t, err, out)
	if !strings.Contains(out, "the host lock was lost") {
		t.Errorf("the reason is not in:\n%s", out)
	}
	b.wantToolchain(true)

	hold.lost = false
	mustClean(t, "--apply")
	b.wantToolchain(false)
	if hold.taken != 2 || hold.released != 2 {
		t.Errorf("the lock was taken %d and released %d time(s), want 2 of each", hold.taken, hold.released)
	}
}

func TestCleanGoesOnPastAnUnreachableHost(t *testing.T) {
	b := newBootHost(t, "", "gremlins")
	b.publishGo("1.27.5")
	b.apply()
	mustWrite(t, filepath.Join(b.repo, RootDirName, LocalFile), fmt.Sprintf(
		"remote_host = \"asleep\"\nremote_workdir = \"/srv/dross\"\n[[remote_pool]]\nhost = %q\nworkdir = %q\n", b.tgt.Host, b.tgt.Workdir))

	out, err := runClean(t, "--apply")
	wantExit1(t, err, out)
	if err != nil && (!strings.Contains(err.Error(), "asleep") || strings.Contains(err.Error(), b.tgt.Host)) {
		t.Errorf("err = %v, want it to name asleep alone", err)
	}
	if !strings.Contains(out, "remote asleep — could not be reached") {
		t.Errorf("the host that did not answer is not named:\n%s", out)
	}
	b.wantToolchain(false)
}

func TestCleanWithoutAGrantNamesTheGrant(t *testing.T) {
	root := bootstrapFixture(t, "gremlins")
	mustWrite(t, filepath.Join(root, LocalFile), "")
	out, err := runClean(t)
	if err == nil || !strings.Contains(err.Error(), "dross remote grant") {
		t.Errorf("err = %v, want one that names the grant:\n%s", err, out)
	}
}
