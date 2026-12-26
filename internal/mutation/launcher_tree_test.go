package mutation

import (
	"bytes"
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
	"github.com/Rivil/dross/internal/remotetest"
)

// An attached leg measures a tree of its own. Most of these run the real scripts
// and real pushes against a fake host, and judge a leg by what is on its disk.

// fakeLegs is a checkout, and the fake host its legs run on.
type fakeLegs struct {
	t    *testing.T
	host *remotetest.FakeHost
	src  string
	tgt  *remote.Target
	// before, when set, sees every command a leg sends and may replace it.
	before func(argv []string, stdin string) *exec.Cmd
	// sent is the kinds of what was sent, and sawTree whether a tree was there
	// when any of it was.
	sent    []string
	sawTree bool
}

func newFakeLegs(t *testing.T) *fakeLegs {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv(ScratchBaseEnv, "")
	l := &fakeLegs{t: t, host: remotetest.New(t), src: filepath.Join(t.TempDir(), "src")}
	tgt := l.host.Target("dross")
	tgt.Lock = testLock()
	l.tgt = &tgt
	l.write(l.src, "a/x.go", "package a // THE_LEGS_OWN\n")

	origCmd, origProbe := launcherCommand, remoteSpaceProbe
	t.Cleanup(func() { launcherCommand, remoteSpaceProbe = origCmd, origProbe })
	remoteSpaceProbe = prodSpaceProbe
	launcherCommand = func(argv []string, stdin string) *exec.Cmd {
		l.sent = append(l.sent, kinds([][]string{append(append([]string(nil), argv...), stdin)})...)
		for _, e := range l.ls(l.runsRoot()) {
			l.sawTree = l.sawTree || strings.HasPrefix(e, "r-")
		}
		if l.before != nil {
			if cmd := l.before(argv, stdin); cmd != nil {
				return cmd
			}
		}
		return prodLauncherCommand(argv, stdin)
	}
	return l
}

func (l *fakeLegs) write(dir, rel, body string) {
	l.t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		l.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		l.t.Fatal(err)
	}
}

func (l *fakeLegs) read(p string) string {
	l.t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		l.t.Fatal(err)
	}
	return string(b)
}

func (l *fakeLegs) git(dir string, args ...string) string {
	l.t.Helper()
	full := append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)
	out, err := exec.Command("git", full...).CombinedOutput()
	if err != nil {
		l.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// ls is the names in a directory, none when it does not exist.
func (l *fakeLegs) ls(dir string) []string {
	var names []string
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		l.t.Errorf("read %s: %v", dir, err)
	}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// runsRoot is where trees are kept, spelled out rather than asked of the code
// under test.
func (l *fakeLegs) runsRoot() string {
	return filepath.Join(filepath.Dir(l.tgt.Workdir), ".dross-cache", "dross.runs")
}

// wantNoTree fails unless the host holds nothing of any leg but the seed and the
// dependencies it keeps, and the directory runs are registered in.
func (l *fakeLegs) wantNoTree() {
	l.t.Helper()
	for _, name := range l.ls(l.runsRoot()) {
		if name != "seed" && name != "deps" {
			l.t.Errorf("%s is left in the runs root", name)
		}
	}
	runs := filepath.Join(l.tgt.Workdir, remote.RunsDirName)
	for _, name := range l.ls(runs) {
		if name == ".use" {
			if info, err := os.Lstat(filepath.Join(runs, name)); err == nil && info.IsDir() {
				continue
			}
		}
		l.t.Errorf("%s is left in the runs directory", name)
	}
}

// file is a path a fake tool and the test talk through.
func (l *fakeLegs) file(name string) string { return filepath.Join(l.host.Root, name) }

// gremlins puts a fake gremlins on the host. Its report has one survivor, named
// after whatever op prints in the directory it was started in. body runs first.
func (l *fakeLegs) gremlins(body, op string) {
	l.t.Helper()
	l.host.Tool(l.t, "gremlins", `#!/bin/sh
while [ $# -gt 0 ]; do
if [ "$1" = --output ]; then out=$2; fi
shift
done
pwd > '`+l.file("ran-in")+`'
`+body+`
op=$(`+op+`)
printf '{"files":[{"file_name":"x.go","mutations":[{"type":"%s","status":"LIVED","line":1,"column":1}]}]}' "$op" > "$out"
`)
}

// sourceWord prints the word in the comment of a/x.go.
const sourceWord = `sed -n 's,^package a // ,,p' a/x.go`

func (l *fakeLegs) adapter() *Gremlins { return &Gremlins{ProjectRoot: l.src, Remote: l.tgt} }

// survivor is the one survivor the fake gremlins reported.
func (l *fakeLegs) survivor(rep *Report, err error) string {
	l.t.Helper()
	if err != nil {
		l.t.Fatalf("Run: %v", err)
	}
	if len(rep.Surviving) != 1 {
		l.t.Fatalf("want the fake gremlins' one survivor, got %+v", rep)
	}
	return rep.Surviving[0].Op
}

// suiteSync is what `dross test` does with a checkout: a plain sync into the
// granted workdir.
func (l *fakeLegs) suiteSync(src string) {
	l.t.Helper()
	steps, cleanup, err := remote.SyncSteps(*l.tgt, src)
	if err != nil {
		l.t.Fatal(err)
	}
	for _, argv := range steps {
		if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
			l.t.Fatalf("%v: %v\n%s", argv, err, out)
		}
	}
	if err := cleanup(); err != nil {
		l.t.Error(err)
	}
}

// TestLegMeasuresWhatItPushed is c-2 end to end: while the tool runs, a suite
// syncs other sources into the granted workdir, and the tool reads its own only
// after that.
func TestLegMeasuresWhatItPushed(t *testing.T) {
	l := newFakeLegs(t)
	l.gremlins(`: > '`+l.file("started")+`'
n=0
while [ ! -e '`+l.file("go")+`' ]; do
n=$((n+1)); if [ $n -gt 600 ]; then exit 9; fi
sleep 0.1
done`, sourceWord)
	// A test that gives up must not leave the tool waiting.
	t.Cleanup(func() { _ = os.WriteFile(l.file("go"), nil, 0o644) })

	type result struct {
		rep *Report
		err error
	}
	done := make(chan result, 1)
	go func() {
		rep, err := l.adapter().Run([]string{"a/x.go"})
		done <- result{rep, err}
	}()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(l.file("started")); err == nil {
			break
		}
		select {
		case r := <-done:
			t.Fatalf("the leg ended before its tool started: %+v, %v", r.rep, r.err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the tool never started")
		}
	}

	suite := t.TempDir()
	l.write(suite, "a/x.go", "package a // THE_SUITES\n")
	l.suiteSync(suite)
	if got := l.read(filepath.Join(l.tgt.Workdir, "a", "x.go")); got != "package a // THE_SUITES\n" {
		t.Fatalf("the suite's sync did not reach the granted workdir: %q", got)
	}
	l.write(l.host.Root, "go", "")

	r := <-done
	if got := l.survivor(r.rep, r.err); got != "THE_LEGS_OWN" {
		t.Errorf("the leg measured %q, want the sources it pushed", got)
	}
	if got, want := strings.TrimSpace(l.read(l.file("ran-in"))), legDir(l.tgt.Workdir, "gremlins"); got != want {
		t.Errorf("the tool ran in %s, want %s", got, want)
	}
	l.wantNoTree()
}

// TestRemoteLegStepOrder is the whole sequence, for the adapter that has every
// step in it.
func TestRemoteLegStepOrder(t *testing.T) {
	failLocalSpawns(t)
	useRealScope(t)
	t.Setenv(ScratchBaseEnv, "")
	t.Setenv(ScratchMinFreeEnv, "20")
	var rec [][]string
	recordHold(t, &rec, nil)
	orig := remoteSpaceProbe
	remoteSpaceProbe = func(remote.Target, []string) (string, error) {
		rec = append(rec, []string{"space"})
		return "F 1024-blocks Used Available Capacity M\n/dev/x 1 1 999999999 1% /\n", nil
	}
	t.Cleanup(func() { remoteSpaceProbe = orig })
	scopeRemote(t, &rec, func(argv []string, stdin string) *exec.Cmd {
		switch {
		case strings.Contains(stdin, "const __dross"):
			return exec.Command("printf", "%s\n", `{"dross_scope":{"files":["src/a.ts"],"verdicts":["mutate"]}}`)
		case isFetch(argv):
			if err := os.WriteFile(argv[3], []byte(strykerPayload), 0o644); err != nil {
				t.Fatalf("fake fetch write: %v", err)
			}
		}
		return exec.Command("true")
	})
	s := &Stryker{ProjectRoot: t.TempDir(), PackageManager: "pnpm", Remote: helicon("/srv/dross"), CacheVars: []string{"CACHE"}}
	if _, err := s.Run([]string{"src/a.ts"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// The last rm is the scratch's: like the drop, it belongs inside the hold.
	want := []string{"hold", "space", "prepare", "push", "seed", "restore", "scope", "rm", "tool", "fetch", "rm", "drop", "release"}
	if got := scopeKinds(rec); !reflect.DeepEqual(got, want) {
		t.Fatalf("sequence = %v, want %v", got, want)
	}
	if wipe := remoteScript(rec[10]); !strings.Contains(wipe, "cd '/srv/dross' && ") || !strings.Contains(wipe, "'/srv/.dross-cache/dross'") {
		t.Errorf("the scratch is not wiped from the granted workdir: %q", wipe)
	}
}

// TestEveryEndLeavesNoTree is c-6 for an attached leg. Each way of ending is
// checked to have had a tree in the first place.
func TestEveryEndLeavesNoTree(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(l *fakeLegs) Adapter
		// want is in the error; empty for a leg that succeeds.
		want string
		last []string
	}{
		{"a clean finish", func(l *fakeLegs) Adapter {
			l.gremlins("", sourceWord)
			return l.adapter()
		}, "", []string{"run", "fetch", "drop"}},
		{"an adapter error", func(l *fakeLegs) Adapter {
			l.gremlins("exit 3", "true")
			return l.adapter()
		}, "exited 3", []string{"run", "fetch", "drop"}},
		{"a failed push", func(l *fakeLegs) Adapter {
			l.before = func(argv []string, _ string) *exec.Cmd {
				if isPush(argv) {
					return exitingCmd(12)
				}
				return nil
			}
			return l.adapter()
		}, "rsync", []string{"prepare", "push", "drop"}},
		{"a failed restore", func(l *fakeLegs) Adapter {
			l.host.Tool(l.t, "pnpm", "#!/bin/sh\nexit 1\n")
			return &Stryker{ProjectRoot: l.src, PackageManager: "pnpm", Remote: l.tgt}
		}, "pnpm install --frozen-lockfile", []string{"rm", "run", "drop"}},
		{"a connection lost as the tree was made", func(l *fakeLegs) Adapter {
			l.before = func(argv []string, stdin string) *exec.Cmd {
				if treeStep(append(append([]string(nil), argv...), stdin)) != "prepare" {
					return nil
				}
				cmd := exec.Command("sh", append([]string{"-c", `"$@"; exit 255`, "sh"}, argv...)...)
				cmd.Stdin = strings.NewReader(stdin)
				return cmd
			}
			return l.adapter()
		}, "make this leg's own tree on " + remotetest.HostName, []string{"prepare", "drop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newFakeLegs(t)
			a := tc.setup(l)
			_, rep, err := captureStderr(t, func() (*Report, error) { return a.Run([]string{"a/x.go"}) })
			switch {
			case tc.want == "":
				if got := l.survivor(rep, err); got != "THE_LEGS_OWN" {
					t.Errorf("the leg measured %q", got)
				}
			case err == nil || !strings.Contains(err.Error(), tc.want):
				t.Errorf("Run = %v, want an error naming %q", err, tc.want)
			}
			if n := len(l.sent) - len(tc.last); n < 0 || !reflect.DeepEqual(l.sent[n:], tc.last) {
				t.Errorf("the leg ended with %v, want %v", l.sent, tc.last)
			}
			if !l.sawTree {
				t.Error("there was never a tree to leave behind")
			}
			l.wantNoTree()
		})
	}
}

// TestRefusedPrepareLeavesTheOtherRunAlone: a run directory that is there already
// is not this leg's, and nor is what is beside it.
func TestRefusedPrepareLeavesTheOtherRunAlone(t *testing.T) {
	l := newFakeLegs(t)
	other := filepath.Join(l.tgt.Workdir, remote.RunsDirName, "r-1-gremlins")
	l.write(other, "state", "running\n")
	l.write(legDir(l.tgt.Workdir, "gremlins"), "a/x.go", "somebody's\n")
	out, _, err := captureStderr(t, func() (*Report, error) { return l.adapter().Run([]string{"a/x.go"}) })
	if err == nil || !errors.Is(err, remote.ErrRemoteCommand) {
		t.Errorf("Run = %v, want the host's refusal", err)
	}
	if !strings.Contains(out, "already exists") {
		t.Errorf("the host's reason did not reach the terminal: %q", out)
	}
	if want := []string{"prepare"}; !reflect.DeepEqual(l.sent, want) {
		t.Errorf("the refused leg sent %v, want %v", l.sent, want)
	}
	if got := l.read(filepath.Join(other, "state")) + l.read(filepath.Join(legDir(l.tgt.Workdir, "gremlins"), "a", "x.go")); got != "running\nsomebody's\n" {
		t.Errorf("the other run was changed: %q", got)
	}
}

// TestFailedCleanupDoesNotFailTheLeg: neither the drop nor the seed has a say in
// what was measured. Both are reported, and the host is released all the same.
func TestFailedCleanupDoesNotFailTheLeg(t *testing.T) {
	payload, err := os.ReadFile(filepath.Join("testdata", "gremlins_pkg_report.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ leg, said string }{
		{"drop", "could not remove this leg's tree (run r-1-gremlins) from helicon"},
		{"seed", "could not keep this leg's sources on helicon"},
	} {
		t.Run(tc.leg, func(t *testing.T) {
			failLocalSpawns(t)
			rec := scriptRemote(t, []remoteExit{{match: tc.leg, code: 1}}, func(argv []string) {
				if matchesLeg(argv, "fetch") {
					if err := os.WriteFile(argv[3], payload, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			})
			fh := recordHold(t, rec, nil)
			out, rep, err := captureStderr(t, func() (*Report, error) {
				return remoteGremlins(t.TempDir()).Run([]string{"internal/argfence/argfence.go"})
			})
			if err != nil || rep == nil || rep.Killed != 2 {
				t.Fatalf("a failed %s cost the measurement: %+v, %v", tc.leg, rep, err)
			}
			if !strings.Contains(out, tc.said) {
				t.Errorf("stderr does not say %q:\n%s", tc.said, out)
			}
			if countLeg(*rec, tc.leg) != 1 || fh.releases != 1 {
				t.Errorf("%d %s and %d releases, want one of each", countLeg(*rec, tc.leg), tc.leg, fh.releases)
			}
		})
	}
}

// TestALegAfterAFailedDropMeasures: one command runs an adapter several times under
// one run id. A tree that could not be removed must not cost the legs after it.
func TestALegAfterAFailedDropMeasures(t *testing.T) {
	l := newFakeLegs(t)
	l.gremlins("", sourceWord)
	drops := 0
	l.before = func(argv []string, stdin string) *exec.Cmd {
		if treeStep(append(append([]string(nil), argv...), stdin)) != "drop" {
			return nil
		}
		if drops++; drops == 1 {
			return exitingCmd(255)
		}
		return nil
	}
	first := legDir(l.tgt.Workdir, "gremlins")
	for i, want := range []string{first, filepath.Join(l.runsRoot(), "r-1-gremlins-2", "tree"), filepath.Join(l.runsRoot(), "r-1-gremlins-2", "tree")} {
		_, rep, err := captureStderr(t, func() (*Report, error) { return l.adapter().Run([]string{"a/x.go"}) })
		if got := l.survivor(rep, err); got != "THE_LEGS_OWN" {
			t.Errorf("leg %d measured %q", i+1, got)
		}
		if got := strings.TrimSpace(l.read(l.file("ran-in"))); got != want {
			t.Errorf("leg %d ran in %s, want %s", i+1, got, want)
		}
	}
	if got, want := l.ls(l.runsRoot()), []string{"r-1-gremlins", "seed"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the runs root holds %v, want %v: only the first leg's drop failed", got, want)
	}
}

// TestAFailedPushIsNotForgotten: the push is tried once, and what comes after a
// failed one is told so rather than let loose on half a tree.
func TestAFailedPushIsNotForgotten(t *testing.T) {
	rec := scriptRemote(t, []remoteExit{{match: "push", code: 255}}, nil)
	l, err := newLauncher("gremlins", "", helicon("/srv/dross"), t.TempDir(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := l.ensurePushed(); !errors.Is(err, remote.ErrTransport) {
			t.Errorf("attempt %d = %v, want the failed push", i+1, err)
		}
	}
	if got, want := kinds(*rec), []string{"prepare", "push"}; !reflect.DeepEqual(got, want) {
		t.Errorf("sent %v, want %v", got, want)
	}
}

// TestAdaptersOfOneRunHaveTheirOwnTrees: the legs of one verify share a run id.
func TestAdaptersOfOneRunHaveTheirOwnTrees(t *testing.T) {
	l := newFakeLegs(t)
	legs := map[string]*Launcher{}
	for _, adapter := range []string{"gremlins", "stryker"} {
		lr, err := newLauncher(adapter, "", l.tgt, l.src, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := lr.ensurePushed(); err != nil {
			t.Fatalf("%s: %v", adapter, err)
		}
		legs[adapter] = lr
	}
	if got, want := l.ls(l.runsRoot()), []string{"r-1-gremlins", "r-1-stryker", "seed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the runs root holds %v, want %v", got, want)
	}
	if err := legs["gremlins"].Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if got := l.read(filepath.Join(legDir(l.tgt.Workdir, "stryker"), "a", "x.go")); got != "package a // THE_LEGS_OWN\n" {
		t.Errorf("after the other leg ended, this one's source reads %q", got)
	}
	if err := legs["stryker"].Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	l.wantNoTree()
}

// TestFullVolumeRefusesBeforeAnythingIsPushed asks a df on the host itself, in
// the directory the probe really cds to: a probe sent to the leg's tree, which is
// not there yet, gets no answer, and no answer refuses nothing.
func TestFullVolumeRefusesBeforeAnythingIsPushed(t *testing.T) {
	for _, base := range []string{"", "big"} {
		t.Run("scratch base "+base, func(t *testing.T) {
			l := newFakeLegs(t)
			t.Setenv(ScratchMinFreeEnv, "20")
			// Full everywhere but on the volume the scratch was moved to.
			l.host.Tool(t, "df", `#!/bin/sh
for dir in "$@"; do :; done
[ -d "$dir" ] || exit 1
case "$dir" in
'`+l.file("big")+`'*) free=999999999 ;;
*) free=1024 ;;
esac
echo "Filesystem 1024-blocks Used Available Capacity Mounted on"
echo "/dev/x 1 1 $free 99% /"
`)
			l.write(l.tgt.Workdir, "a/x.go", "shared\n")
			if base != "" {
				l.tgt.ScratchBase = l.file(base)
				l.write(l.tgt.ScratchBase, ".dross-cache/keep", "")
			}
			lr, err := newLauncher("stryker", "", l.tgt, l.src, "web", []string{"CACHE"})
			if err != nil {
				t.Fatal(err)
			}
			err = lr.ensurePushed()
			if err == nil || !strings.Contains(err.Error(), "refusing to start") || !strings.Contains(err.Error(), filepath.Dir(l.runsRoot())) {
				t.Errorf("a leg whose tree would go on a full volume was not refused: %v", err)
			}
			if len(l.sent) != 0 || len(l.ls(l.runsRoot())) != 0 {
				t.Errorf("the refused leg sent %v, and the runs root holds %v", l.sent, l.ls(l.runsRoot()))
			}
		})
	}
}

// worktree makes the checkout a linked worktree, one commit ahead of the
// repository it belongs to.
func (l *fakeLegs) worktree() {
	l.t.Helper()
	main := l.src
	l.write(main, ".gitignore", "reports/\n")
	l.git(main, "init", "-q", "-b", "main")
	l.git(main, "config", "gc.auto", "0")
	l.git(main, "add", "-A")
	l.git(main, "commit", "-q", "-m", "init")
	l.src = filepath.Join(l.t.TempDir(), "wt")
	l.git(main, "worktree", "add", "-q", "-b", "wt", l.src)
	l.write(l.src, "a/y.go", "package a\n")
	l.git(l.src, "add", "-A")
	l.git(l.src, "commit", "-q", "-m", "ahead")
}

// TestWorktreeLegsShareWhatWasSent: git works in the tree of a leg run from a
// linked worktree, at that worktree's commit, and a second leg with nothing
// changed has no objects to send.
func TestWorktreeLegsShareWhatWasSent(t *testing.T) {
	l := newFakeLegs(t)
	l.worktree()
	l.gremlins("", "git rev-parse HEAD")
	var listing *bytes.Buffer
	l.before = func(argv []string, stdin string) *exec.Cmd {
		if !isPushStep(argv) || !strings.HasSuffix(argv[len(argv)-2], "/objects/.git") {
			return nil
		}
		cmd := prodLauncherCommand(append([]string{argv[0], "--itemize-changes"}, argv[1:]...), stdin)
		cmd.Stdout = listing
		return cmd
	}
	objects := func(runID string) int {
		t.Helper()
		listing = &bytes.Buffer{}
		l.tgt.Lock.Holder.RunID = runID
		if got, want := l.survivor(l.adapter().Run([]string{"a/x.go"})), l.git(l.src, "rev-parse", "HEAD"); got != want {
			t.Errorf("in the tree of %s HEAD is %q, want the worktree's %s", runID, got, want)
		}
		n := 0
		for _, line := range strings.Split(listing.String(), "\n") {
			if strings.HasPrefix(line, "<f") || strings.HasPrefix(line, ">f") {
				n++
			}
		}
		return n
	}
	if n := objects("r-1"); n == 0 {
		t.Fatal("the first leg sent no object files, so the count proves nothing")
	}
	if n := objects("r-2"); n != 0 {
		t.Errorf("a second leg from an unchanged worktree sent %d object files", n)
	}
	l.wantNoTree()
}

// isPushStep is any rsync that sends to the host, whatever its options.
func isPushStep(argv []string) bool {
	return argv[0] == "rsync" && strings.HasPrefix(argv[len(argv)-1], remotetest.HostName+":")
}

// TestAStagedGitThatStaysIsReported: the copy staged for a worktree's push can
// hold credentials, so failing to delete it is said. It does not undo the push.
func TestAStagedGitThatStaysIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can delete from a read-only directory")
	}
	l := newFakeLegs(t)
	l.worktree()
	tmp := filepath.Join(t.TempDir(), "tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(tmp, 0o700); err != nil {
			t.Error(err)
		}
	})
	lr, err := newLauncher("gremlins", "", l.tgt, l.src, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	l.before = func(argv []string, _ string) *exec.Cmd {
		if isPushStep(argv) {
			if err := os.Chmod(tmp, 0o500); err != nil {
				t.Error(err)
			}
		}
		return nil
	}
	t.Setenv("TMPDIR", tmp)
	var stderr bytes.Buffer
	captureStderrInto(t, &stderr, func() { err = lr.ensurePushed() })
	if err != nil {
		t.Errorf("a push that went through failed over its cleanup: %v", err)
	}
	if want := fmt.Sprintf("could not remove the staged .git at %s", tmp); !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr does not say %q:\n%s", want, stderr.String())
	}
	if err := lr.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	l.wantNoTree()
}
