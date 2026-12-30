package mutation

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/remote"
)

func scratchLauncher(t *testing.T, target *remote.Target, vars []string) *Launcher {
	t.Helper()
	root := t.TempDir()
	l, err := newLauncher("gremlins", "", target, root, "", vars)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func localOf(argv []string) *exec.Cmd { return exec.Command(argv[0], argv[1:]...) }

func envValue(cmd *exec.Cmd, name string) (string, bool) {
	// LAST occurrence wins, which is what exec itself does — asserting on the
	// first would report an overridden ambient value as the effective one.
	val, found := "", false
	for _, e := range cmd.Env {
		if n, v, ok := strings.Cut(e, "="); ok && n == name {
			val, found = v, true
		}
	}
	return val, found
}

// TestLocalRunUsesScratchCache: a local run compiles into its own cache, not the
// developer's. The ambient value must be overridden rather than merely
// accompanied — exec resolves a repeated name to the last one, so order is the
// mechanism here.
func TestLocalRunUsesScratchCache(t *testing.T) {
	t.Setenv("GOCACHE", "/home/dev/Library/Caches/go-build")
	l := scratchLauncher(t, nil, []string{"GOCACHE"})

	cmd, err := l.toolCmd([]string{"gremlins", "unleash"}, localOf)
	if err != nil {
		t.Fatal(err)
	}

	got, ok := envValue(cmd, "GOCACHE")
	if !ok {
		t.Fatal("the command carries no GOCACHE at all")
	}
	if got == "/home/dev/Library/Caches/go-build" {
		t.Error("the run inherited the developer's shared cache")
	}
	if l.scratch == nil || got != l.scratch.Dir {
		t.Errorf("GOCACHE = %q, want the scratch dir", got)
	}
	if _, err := os.Stat(got); err != nil {
		t.Errorf("the scratch dir does not exist: %v", err)
	}
	// The rest of the environment has to survive, or the tool loses PATH.
	if _, ok := envValue(cmd, "PATH"); !ok {
		t.Error("the command lost the ambient environment")
	}
}

// TestNoCacheVarsLeavesTheCommandUnchanged: a stack whose profile declares none
// must be byte-identical to what it was before this existed. That is what keeps
// c-6 true for every stack that is not Go.
func TestNoCacheVarsLeavesTheCommandUnchanged(t *testing.T) {
	l := scratchLauncher(t, nil, nil)

	cmd, err := l.toolCmd([]string{"gremlins", "unleash"}, localOf)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Env != nil {
		t.Errorf("a run with no declared cache vars had its Env rewritten: %v", cmd.Env)
	}
	if l.scratch != nil {
		t.Error("a scratch was created for a stack that declared no cache var")
	}
	entries, err := os.ReadDir(l.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("a no-op run left %v beside the project", entries)
	}
}

// TestRemoteScriptExportsScratch: the remote transport carries the same
// redirection, through the script rather than through cmd.Env.
func TestRemoteScriptExportsScratch(t *testing.T) {
	target := helicon("/home/rivil/dross")
	l := scratchLauncher(t, target, []string{"GOCACHE"})

	tt, err := l.toolTarget()
	if err != nil {
		t.Fatal(err)
	}
	script, err := remote.Script(tt, []string{"gremlins", "unleash"})
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(script, "export GOCACHE=") {
		t.Errorf("the remote script exports no GOCACHE:\n%s", script)
	}
	want := remoteScratchDir(target.Workdir)
	if !strings.Contains(script, want) {
		t.Errorf("the script does not point the cache at %q:\n%s", want, script)
	}
}

// TestRemoteScriptExportsTmpdir: gremlins copies the whole module via
// os.MkdirTemp, which honours TMPDIR and NOT GOTMPDIR — so redirecting the Go
// toolchain alone covers the compiler and leaves the harness's own scratch
// wherever the host defaults it. On helicon that default is RAM.
func TestRemoteScriptExportsTmpdir(t *testing.T) {
	target := helicon("/home/rivil/dross")
	l := scratchLauncher(t, target, []string{"GOCACHE"})

	tt, err := l.toolTarget()
	if err != nil {
		t.Fatal(err)
	}
	var tmpdir string
	for _, e := range tt.Env {
		if e.Name == "TMPDIR" {
			tmpdir = e.Value
		}
	}
	if tmpdir == "" {
		t.Fatal("the remote run exports no TMPDIR — the harness's own copy stays on the host's default volume")
	}
	if tmpdir != remoteScratchDir(target.Workdir) {
		t.Errorf("TMPDIR = %q, want this run's scratch %q", tmpdir, remoteScratchDir(target.Workdir))
	}
	if strings.HasPrefix(tmpdir, target.Workdir+"/") {
		t.Errorf("TMPDIR = %q is inside the tree — every t.TempDir() in the suite would become a child of the repo", tmpdir)
	}
}

// TestRemoteScratchIsBesideWorkdir: on the volume the operator granted, never
// the host's temp, and never inside the tree. This is the locked
// scratch_location decision as the first live run corrected it.
func TestRemoteScratchIsBesideWorkdir(t *testing.T) {
	target := helicon("/home/rivil/dross")
	l := scratchLauncher(t, target, []string{"GOCACHE", "GOMODCACHE"})

	tt, err := l.toolTarget()
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, e := range tt.Env {
		switch e.Name {
		case "GOCACHE", "GOMODCACHE", "TMPDIR":
			seen++
			if strings.HasPrefix(e.Value, target.Workdir+"/") {
				t.Errorf("%s = %q is INSIDE the tree — the failure the first live run found", e.Name, e.Value)
			}
			if filepath.Dir(filepath.Dir(e.Value)) != filepath.Dir(target.Workdir) {
				t.Errorf("%s = %q is not beside the granted workdir, so it may not share its volume", e.Name, e.Value)
			}
			if strings.HasPrefix(e.Value, "/tmp") || strings.HasPrefix(e.Value, "/var/tmp") {
				t.Errorf("%s = %q landed in a host temp path — on helicon that is a 32 G tmpfs in RAM", e.Name, e.Value)
			}
		}
	}
	if seen != 3 {
		t.Errorf("exported %d of the 3 expected vars", seen)
	}
}

// TestRemoteRunWithNoCacheVarsExportsNothing: the no-op case on the remote side
// too — a stack declaring none must not gain a TMPDIR it never had.
func TestRemoteRunWithNoCacheVarsExportsNothing(t *testing.T) {
	target := helicon("/home/rivil/dross")
	l := scratchLauncher(t, target, nil)

	tt, err := l.toolTarget()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range tt.Env {
		if e.Name == "TMPDIR" || e.Name == "GOCACHE" {
			t.Errorf("a stack with no declared cache var exported %s=%s", e.Name, e.Value)
		}
	}
}

// TestLauncherCloseWipesScratch: every exit path calls Close, and it is
// idempotent because a deferred wipe must not fight an explicit one.
func TestLauncherCloseWipesScratch(t *testing.T) {
	root := t.TempDir()
	l, err := newLauncher("gremlins", "", nil, root, "", []string{"GOCACHE"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.toolCmd([]string{"gremlins"}, localOf); err != nil {
		t.Fatal(err)
	}
	dir := l.scratch.Dir
	if dir == "" {
		t.Fatal("no scratch was created, so this proves nothing")
	}
	if err := os.WriteFile(filepath.Join(dir, "archive.a"), []byte("compiled"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the scratch survived Close: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Errorf("a second Close errored: %v", err)
	}
	// A nil launcher is the early-return path some adapters take.
	var none *Launcher
	if err := none.Close(); err != nil {
		t.Errorf("Close on a nil launcher: %v", err)
	}
}

// TestScratchIsReusedWithinARun: one run, one cache. Creating a fresh directory
// per package would defeat the point — gremlins is invoked once per package and
// the whole run is meant to share the scratch.
func TestScratchIsReusedWithinARun(t *testing.T) {
	l := scratchLauncher(t, nil, []string{"GOCACHE"})

	first, err := l.toolCmd([]string{"gremlins", "unleash", "./a"}, localOf)
	if err != nil {
		t.Fatal(err)
	}
	second, err := l.toolCmd([]string{"gremlins", "unleash", "./b"}, localOf)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := envValue(first, "GOCACHE")
	b, _ := envValue(second, "GOCACHE")
	if a == "" || a != b {
		t.Errorf("two packages in one run used different caches: %q vs %q", a, b)
	}
}

// TestRemoteScriptCreatesScratchDir: exporting a path without creating it is not
// a redirection, it is a broken run.
//
// This is the defect the real verify caught and the unit tests did not: gremlins
// copies the module through os.MkdirTemp, which honours the exported TMPDIR and
// fails outright against a directory that does not exist — "impossible to create
// the workdir", and the run ends before measuring anything.
func TestRemoteScriptCreatesScratchDir(t *testing.T) {
	target := helicon("/home/rivil/dross")
	l := scratchLauncher(t, target, []string{"GOCACHE"})
	rec := recordRemote(t, nil)

	if _, err := l.toolCmd([]string{"gremlins", "unleash"}, localOf); err != nil {
		t.Fatal(err)
	}
	if len(legScripts(*rec)) == 0 {
		t.Fatal("no remote script was built")
	}
	script := legScripts(*rec)[0]
	dir := remoteScratchDir(target.Workdir)

	mk := strings.Index(script, "mkdir")
	// The command, not the name: the leg's tree is named after the adapter.
	tool := strings.Index(script, "exec 'gremlins'")
	if mk < 0 || tool < 0 {
		t.Fatalf("the script does not both create the scratch it exports and run the tool:\n%s", script)
	}
	if mk > tool {
		t.Errorf("mkdir runs AFTER the tool — TMPDIR is already missing by then:\n%s", script)
	}
	if !strings.Contains(script, dir) {
		t.Errorf("the script does not create %q:\n%s", dir, script)
	}
}

// TestRemoteRunWithNoCacheVarsCreatesNothing: the no-op case must not gain an
// mkdir it never had.
func TestRemoteRunWithNoCacheVarsCreatesNothing(t *testing.T) {
	target := helicon("/home/rivil/dross")
	l := scratchLauncher(t, target, nil)
	rec := recordRemote(t, nil)

	if _, err := l.toolCmd([]string{"gremlins", "unleash"}, localOf); err != nil {
		t.Fatal(err)
	}
	ss := legScripts(*rec)
	if len(ss) != 1 {
		t.Fatalf("want the tool's script alone, got:\n%v", ss)
	}
	if script := withoutRegistration(t, *target, ss[0]); strings.Contains(script, "mkdir") {
		t.Errorf("a run with no declared cache var still creates a scratch:\n%s", script)
	}
}

// TestRemoteCloseWipesScratch: c-2 on the remote side. Without this the host
// accumulates a build cache per repo forever — the same unbounded growth,
// moved to a machine nobody is watching.
func TestRemoteCloseWipesScratch(t *testing.T) {
	target := helicon("/home/rivil/dross")
	root := t.TempDir()
	l, err := newLauncher("gremlins", "", target, root, "", []string{"GOCACHE"})
	if err != nil {
		t.Fatal(err)
	}
	rec := recordRemote(t, nil)
	if err := l.ensureHeld(); err != nil {
		t.Fatal(err)
	}

	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	ss := remoteScripts(*rec)
	if len(ss) == 0 {
		t.Fatal("Close issued no remote command — the host keeps the scratch")
	}
	last := ss[len(ss)-1]
	// The script quotes every argument, so the removal reads `'rm' '-rf' '...'`.
	if !strings.Contains(last, "'rm'") || !strings.Contains(last, "'-rf'") {
		t.Errorf("Close did not remove the remote scratch:\n%s", last)
	}
	if !strings.Contains(last, remoteScratchDir(target.Workdir)) {
		t.Errorf("the removal does not name this run's scratch:\n%s", last)
	}

	// Idempotent: a deferred Close and an explicit one must not each pay for a
	// round trip, nor error.
	before := len(remoteScripts(*rec))
	if err := l.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if now := len(remoteScripts(*rec)); now != before {
		t.Errorf("a second Close issued another remote command (%d -> %d)", before, now)
	}
}

// TestCloseWithoutTheHostWipesNothing: every run on a workdir has the same
// scratch, so one that does not hold the host may be looking at another run's.
func TestCloseWithoutTheHostWipesNothing(t *testing.T) {
	lost := func(l *Launcher) error {
		if err := l.ensureHeld(); err != nil {
			return err
		}
		l.hold.(*fakeHold).lost = true
		return nil
	}
	for _, tc := range []struct {
		name string
		run  func(l *Launcher) error
		says bool // whether a scratch may be left, and this run was the one to know
	}{
		{"never asked for it", func(*Launcher) error { return nil }, false},
		{"was refused it", func(l *Launcher) error {
			launcherHold = func(remote.Target, remote.HoldEvents) (hostHold, error) { return nil, remote.ErrHostBusy }
			if err := l.ensurePushed(); !errors.Is(err, remote.ErrHostBusy) {
				return fmt.Errorf("the push went ahead: %v", err)
			}
			return nil
		}, false},
		{"lost it", lost, true},
		{"lost it and noticed", func(l *Launcher) error {
			if err := lost(l); err != nil {
				return err
			}
			if l.checkHeld() == nil {
				return errors.New("the loss was not noticed")
			}
			return nil
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := launcherHold
			t.Cleanup(func() { launcherHold = orig })
			l, err := newLauncher("gremlins", "", helicon("/home/rivil/dross"), t.TempDir(), "", []string{"GOCACHE"})
			if err != nil {
				t.Fatal(err)
			}
			rec := recordRemote(t, nil)
			if err := tc.run(l); err != nil {
				t.Fatal(err)
			}
			said, _, _ := captureStderr(t, func() (*Report, error) {
				_ = l.Close() // a lost lock is an error, and not what is asked here
				_ = l.Close() // a deferred one says nothing twice
				return nil, nil
			})
			for _, s := range remoteScripts(*rec) {
				if strings.Contains(s, "'rm'") {
					t.Errorf("the scratch was removed:\n%s", s)
				}
			}
			want := 0
			if tc.says {
				want = 1
			}
			if got := strings.Count(said, "left the scratch build cache at /home/rivil/.dross-cache/dross on helicon"); got != want {
				t.Errorf("the scratch left behind is named %d times, want %d:\n%s", got, want, said)
			}
		})
	}
}

// TestRemoteScratchBaseIsUsedThroughout: the directory the host is asked about is
// the one that is made, compiled into and removed. One that is made and not
// exported would leave the build on the volume the setting is there to spare.
func TestRemoteScratchBaseIsUsedThroughout(t *testing.T) {
	const want, beside = "/mnt/big/.dross-cache/dross", "/home/rivil/.dross-cache/dross"
	target := helicon("/home/rivil/dross")
	target.ScratchBase = "/mnt/big"
	asked := hostVolumes(t, map[string]int{"/mnt/big/.dross-cache": 500 << 20, "/home/rivil/.dross-cache": 500 << 20})
	rec := recordRemote(t, nil)
	l, err := newLauncher("gremlins", "", target, t.TempDir(), "", []string{"GOCACHE"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.toolCmd([]string{"gremlins"}, localOf); err != nil {
		t.Fatal(err)
	}
	tool, err := l.toolTarget()
	if err != nil {
		t.Fatal(err)
	}
	_, script, err := l.remoteToolScript([]string{"gremlins"})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	if len(*asked) == 0 || (*asked)[0] != target.Workdir+" "+path.Dir(want) {
		t.Errorf("asked how full %v is, want %s first", *asked, path.Dir(want))
	}
	if !strings.Contains(script, "'mkdir' '-p' '"+want+"'") {
		t.Errorf("the script does not make %s:\n%s", want, script)
	}
	for _, e := range tool.Env {
		if e.Value != want && !strings.HasPrefix(e.Value, want+"/") {
			t.Errorf("%s is exported as %s, want it in %s", e.Name, e.Value, want)
		}
	}
	if len(tool.Env) != 2 {
		t.Errorf("exported %v, want GOCACHE and TMPDIR", tool.Env)
	}
	removed := false
	for _, s := range remoteScripts(*rec) {
		removed = removed || strings.Contains(s, "'rm' '-rf' '"+want+"'")
		if strings.Contains(s, "'"+beside+"'") || strings.Contains(s, beside+"/") {
			t.Errorf("a script names the directory the setting replaces:\n%s", s)
		}
	}
	if !removed {
		t.Errorf("%s was not removed", want)
	}
}

// TestRemoteWipeRefusesForeignPath: an `rm -rf` is the one command worth being
// paranoid about. Only a directory of its own below a .dross-cache is removed,
// and never one near the filesystem root.
func TestRemoteWipeRefusesForeignPath(t *testing.T) {
	for _, tc := range []struct{ workdir, base string }{
		{"/", ""}, {"/dross", ""}, {"/", "/mnt/big"}, {"/srv/dross", "/"}, {"a/relative/one/dross", ""},
	} {
		l, err := newLauncher("gremlins", "", helicon("/home/rivil/dross"), t.TempDir(), "", []string{"GOCACHE"})
		if err != nil {
			t.Fatal(err)
		}
		rec := recordRemote(t, nil)
		// Swapped underneath the launcher, past the checks a grant goes through.
		l.Target = helicon(tc.workdir)
		l.Target.ScratchBase = tc.base
		if err := l.removeRemoteScratch(); err == nil {
			t.Errorf("workdir %q, base %q: %s was removed", tc.workdir, tc.base, l.remoteScratch())
		}
		for _, s := range remoteScripts(*rec) {
			if strings.Contains(s, "'rm'") {
				t.Errorf("a removal was issued despite the refusal:\n%s", s)
			}
		}
	}
}

// TestLocalCloseIssuesNoRemoteCommand: a local run has no host to talk to, and
// an ssh round trip on every local Close would be a cost paid for nothing.
func TestLocalCloseIssuesNoRemoteCommand(t *testing.T) {
	l := scratchLauncher(t, nil, []string{"GOCACHE"})
	rec := recordRemote(t, nil)

	if _, err := l.toolCmd([]string{"gremlins"}, localOf); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if ss := remoteScripts(*rec); len(ss) != 0 {
		t.Errorf("a local run issued %d remote command(s): %v", len(ss), ss)
	}
}

// TestScratchIsNotInsideTheTree is the lesson from the first live run, pinned.
//
// A scratch inside the tree is not a smaller version of the right answer, it is
// a different bug: the exported TMPDIR is what gremlins copies the module
// through, so every t.TempDir() in the suite becomes a child of the repo, and
// every test asserting dross cannot find a root from a temp directory starts
// finding one. Nine tests went red on helicon and green locally for a reason
// that had nothing to do with the code — the shape of red this repo has a whole
// guard against.
func TestScratchIsNotInsideTheTree(t *testing.T) {
	for _, tree := range []string{"/home/rivil/dross", "/home/rivil/dross/", "/srv/work/repo"} {
		t.Run(tree, func(t *testing.T) {
			dir := scratchDirFor(tree)
			clean := filepath.Clean(tree)
			if strings.HasPrefix(dir, clean+string(filepath.Separator)) || dir == clean {
				t.Errorf("scratch %q is inside the tree %q — FindRoot would walk up into the repo under test", dir, clean)
			}
			if filepath.Dir(filepath.Dir(dir)) != filepath.Dir(clean) {
				t.Errorf("scratch %q is not beside the tree (parent %q) — it must share the volume the operator chose", dir, filepath.Dir(clean))
			}
			if !strings.Contains(dir, filepath.Base(clean)) {
				t.Errorf("scratch %q is not keyed by the tree name; two repos on one machine would share it", dir)
			}

			// A remote leg's checkout is a tree of its own. Deriving the scratch
			// from where the tool runs would, for a tool with a Workdir, put it
			// back inside the checkout.
			for _, workdir := range []string{"", "web"} {
				l, err := newLauncher("stryker", "", helicon(clean), t.TempDir(), workdir, []string{"GOCACHE"})
				if err != nil {
					t.Fatal(err)
				}
				tt, err := l.toolTarget()
				if err != nil {
					t.Fatal(err)
				}
				checkout := legDir(clean, "stryker")
				if want := path.Join(checkout, workdir); tt.Workdir != want {
					t.Fatalf("the tool runs in %q, want %q", tt.Workdir, want)
				}
				seen := 0
				for _, e := range tt.Env {
					seen++
					if strings.HasPrefix(e.Value, checkout+"/") {
						t.Errorf("%s = %q is inside the leg's checkout %q", e.Name, e.Value, checkout)
					}
					if want := path.Dir(clean) + "/.dross-cache/" + path.Base(clean); e.Value != want {
						t.Errorf("%s = %q, want %q beside the granted workdir", e.Name, e.Value, want)
					}
				}
				if seen != 2 {
					t.Errorf("the leg exports %d variables, want GOCACHE and TMPDIR", seen)
				}
			}
		})
	}
}

// TestLocalScratchIsNotInsideTheProject: the same property for a local run,
// where a cache inside the tree would also show up in git status and in the
// adapters' own file scans.
func TestLocalScratchIsNotInsideTheProject(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := newLauncher("gremlins", "", nil, root, "", []string{"GOCACHE"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	cmd, err := l.toolCmd([]string{"gremlins"}, localOf)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := envValue(cmd, "GOCACHE")
	if got == "" {
		t.Fatal("no scratch was assigned")
	}
	if strings.HasPrefix(got, root+string(filepath.Separator)) {
		t.Errorf("the local scratch %q is inside the project tree %q", got, root)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("the run left %v inside the project tree", entries)
	}
}
