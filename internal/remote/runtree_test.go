package remote_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/remotetest"
)

// These tests run the real scripts and real pushes against a fake host, and
// judge them by what is on its disk.

// legs is a checkout and the fake host its legs run on.
type legs struct {
	t    *testing.T
	host *remotetest.FakeHost
	src  string
	tgt  remote.Target
}

func newLegs(t *testing.T) *legs {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	l := &legs{t: t, host: remotetest.New(t), src: filepath.Join(t.TempDir(), "src")}
	l.tgt = l.host.Target("dross")
	l.tgt.Lock.Holder = remote.Holder{Project: "dross", RunID: "r-1"}
	l.write(l.src, ".gitignore", "/out/\n*.cache\n")
	l.write(l.src, "a.txt", "one\n")
	l.write(l.src, "sub/b.txt", "two\n")
	l.git("init", "-q", "-b", "main")
	l.git("config", "user.email", "t@t")
	l.git("config", "user.name", "t")
	l.git("config", "gc.auto", "0")
	l.git("add", "-A")
	l.git("commit", "-q", "-m", "init")
	return l
}

func (l *legs) git(args ...string) {
	l.t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", l.src}, args...)...).CombinedOutput(); err != nil {
		l.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (l *legs) write(dir, rel, body string) {
	l.t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		l.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		l.t.Fatal(err)
	}
}

// at sets a file's modification time.
func (l *legs) at(dir, rel string, when time.Time) {
	l.t.Helper()
	if err := os.Chtimes(filepath.Join(dir, rel), when, when); err != nil {
		l.t.Fatal(err)
	}
}

// want fails unless the file holds body. An empty body means it must not exist.
func (l *legs) want(dir, rel, body string) {
	l.t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, rel))
	switch {
	case body == "" && !errors.Is(err, fs.ErrNotExist):
		l.t.Errorf("%s exists in %s (%v)", rel, dir, err)
	case body != "" && (err != nil || string(b) != body):
		l.t.Errorf("%s in %s reads %q, %v; want %q", rel, dir, b, err, body)
	}
}

func (l *legs) exists(p string) bool {
	l.t.Helper()
	_, err := os.Lstat(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		l.t.Fatal(err)
	}
	return err == nil
}

func (l *legs) root() string {
	l.t.Helper()
	root, err := remote.RunsRoot(l.tgt)
	if err != nil {
		l.t.Fatal(err)
	}
	return root
}

func (l *legs) tree(id string) string {
	l.t.Helper()
	tree, err := remote.RunTree(l.tgt, id)
	if err != nil {
		l.t.Fatal(err)
	}
	return tree.Workdir
}

func (l *legs) run(id string) string { return filepath.Join(l.tgt.Workdir, remote.RunsDirName, id) }

// try runs a built script on the host.
func (l *legs) try(script string, err error) (string, error) {
	l.t.Helper()
	if err != nil {
		l.t.Fatalf("no script: %v", err)
	}
	return remote.ExecScript(l.tgt, script)
}

func (l *legs) do(script string, err error) string {
	l.t.Helper()
	out, err := l.try(script, err)
	if err != nil {
		l.t.Fatalf("script failed: %v\n%s", err, out)
	}
	return out
}

func (l *legs) prepare(id string) string {
	l.t.Helper()
	return l.do(remote.PrepareTreeScript(l.tgt, id, remote.AttachedLeg))
}
func (l *legs) refresh(id string) { l.t.Helper(); l.do(remote.RefreshSeedScript(l.tgt, id)) }
func (l *legs) drop(id string)    { l.t.Helper(); l.do(remote.DropScript(l.tgt, id)) }

// sync pushes the checkout to tgt and returns the files whose content was sent.
func (l *legs) sync(tgt remote.Target, opts []string, rules ...string) []string {
	l.t.Helper()
	steps, cleanup, err := remote.SyncSteps(tgt, l.src, rules...)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			l.t.Error(err)
		}
	}()
	var sent []string
	for _, argv := range steps {
		args := append(append([]string{"--itemize-changes"}, opts...), argv[1:]...)
		out, err := exec.Command(argv[0], args...).CombinedOutput()
		if err != nil {
			l.t.Fatalf("%v: %v\n%s", args, err, out)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "<f") || strings.HasPrefix(line, ">f") {
				_, name, _ := strings.Cut(line, " ")
				sent = append(sent, strings.TrimSpace(name))
			}
		}
	}
	return sent
}

// shared is what `dross test` does: a plain sync into the granted workdir.
func (l *legs) shared() {
	l.t.Helper()
	if err := os.MkdirAll(l.tgt.Workdir, 0o755); err != nil {
		l.t.Fatal(err)
	}
	l.sync(l.tgt, nil)
}

// push is a leg's push into its own tree; toPush is the same one, only listed.
func (l *legs) push(id string) []string { l.t.Helper(); return l.legSync(id, nil) }
func (l *legs) toPush(id string) []string {
	l.t.Helper()
	return l.legSync(id, []string{"--dry-run"})
}

func (l *legs) legSync(id string, opts []string) []string {
	l.t.Helper()
	tree, err := remote.RunTree(l.tgt, id)
	if err != nil {
		l.t.Fatal(err)
	}
	return l.sync(tree, opts, remote.LegPushRules()...)
}

// rsyncThen replaces the rsync on PATH by one that runs body first. body sees
// the arguments, and $real is the rsync it stands in front of.
func (l *legs) rsyncThen(body string) {
	l.t.Helper()
	l.stub("rsync", body+"\nexec \"$real\" \"$@\"\n")
}

// stub puts a program called name ahead of the current one.
func (l *legs) stub(name, body string) {
	l.t.Helper()
	real, err := exec.LookPath(name)
	if err != nil {
		l.t.Fatal(err)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		l.t.Fatal(err)
	}
	dir := l.t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!"+bash+"\nreal='"+real+"'\n"+body), 0o755); err != nil {
		l.t.Fatal(err)
	}
	l.t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func wantFiles(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%s sends %q, want %q", what, got, want)
	}
}

// --- where a tree is ----------------------------------------------------------

// TestRunsRootIsBesideTheWorkdir: not in it, where a suite run would walk every
// tree, and not in the build cache, which is removed whole when a leg ends.
func TestRunsRootIsBesideTheWorkdir(t *testing.T) {
	tgt := remote.Target{Host: "h", Workdir: "/srv/dross", ScratchBase: "/mnt/big"}
	root, err := remote.RunsRoot(tgt)
	if err != nil || root != "/srv/.dross-cache/dross.runs" {
		t.Errorf("RunsRoot = %q, %v", root, err)
	}
	tree, err := remote.RunTree(tgt, "r-1")
	if err != nil || tree.Workdir != "/srv/.dross-cache/dross.runs/r-1/tree" || tree.Host != "h" {
		t.Errorf("RunTree = %+v, %v", tree, err)
	}
	for _, bad := range []string{"/", "", "srv/dross", "/srv/../dross"} {
		if root, err := remote.RunsRoot(remote.Target{Host: "h", Workdir: bad}); !errors.Is(err, remote.ErrUnsafeTarget) {
			t.Errorf("RunsRoot for workdir %q = %q, %v; want a refusal", bad, root, err)
		}
	}
}

// TestScratchCleanupSparesTheTrees removes what a leg's end removes: the build
// cache of the same workdir.
func TestScratchCleanupSparesTheTrees(t *testing.T) {
	l := newLegs(t)
	l.prepare("r-1")
	l.push("r-1")
	l.refresh("r-1")
	cache := filepath.Join(filepath.Dir(l.tgt.Workdir), ".dross-cache", filepath.Base(l.tgt.Workdir))
	l.write(cache, "go-build/x", "cache\n")
	l.write(l.root(), "deps/key/x", "dependency\n")
	l.do("rm -rf '"+cache+"'\n", nil)
	l.want(l.tree("r-1"), "a.txt", "one\n")
	l.want(l.root(), "seed/a.txt", "one\n")
	l.want(l.root(), "deps/key/x", "dependency\n")
}

// TestTreeScriptsRefuseWhatIsNotARun: these ids become the operand of rm -rf.
func TestTreeScriptsRefuseWhatIsNotARun(t *testing.T) {
	tgt := remote.Target{Host: "h", Workdir: "/srv/dross"}
	tgt.Lock.Holder.RunID = "r-1"
	for _, id := range []string{"", ".", "..", "seed", "deps", "r-", "r-x", "r-1/..", "../r-1", "r-1 x", "r-1'", "r-1\nr-2", "*"} {
		for name, build := range map[string]func() (string, error){
			"prepare": func() (string, error) { return remote.PrepareTreeScript(tgt, id, remote.AttachedLeg) },
			"refresh": func() (string, error) { return remote.RefreshSeedScript(tgt, id) },
			"drop":    func() (string, error) { return remote.DropScript(tgt, id) },
			"tree":    func() (string, error) { r, err := remote.RunTree(tgt, id); return r.Workdir, err },
		} {
			if out, err := build(); !errors.Is(err, remote.ErrUnsafeTarget) || out != "" {
				t.Errorf("%s for id %q = %q, %v; want a refusal", name, id, out, err)
			}
		}
	}
	if _, err := remote.PrepareTreeScript(tgt, "r-1", "other"); !errors.Is(err, remote.ErrUnsafeTarget) {
		t.Errorf("an unknown kind of leg was prepared: %v", err)
	}
	tgt.Lock.Holder.RunID = ""
	if _, err := remote.PrepareTreeScript(tgt, "r-1", remote.AttachedLeg); !errors.Is(err, remote.ErrUnsafeTarget) {
		t.Errorf("a tree with no owner was prepared: %v", err)
	}
}

// --- what a push sends ----------------------------------------------------------

// TestFirstLegSendsOnlyWhatChanged: with no seed yet, the shared workdir is what
// the host already has.
func TestFirstLegSendsOnlyWhatChanged(t *testing.T) {
	l := newLegs(t)
	l.shared()
	l.write(l.src, "sub/b.txt", "TWO\n")
	if out := l.prepare("r-1"); out != "" {
		t.Errorf("a clean prepare said %q", out)
	}
	wantFiles(t, "the first leg", l.toPush("r-1"), "sub/b.txt")
	l.push("r-1")
	l.want(l.tree("r-1"), "sub/b.txt", "TWO\n")
	l.want(l.tgt.Workdir, "sub/b.txt", "two\n")
}

// TestNextLegSendsNothingTheLastOneSent, whether or not the last one is over.
func TestNextLegSendsNothingTheLastOneSent(t *testing.T) {
	for _, dropped := range []bool{true, false} {
		name := "last leg live"
		if dropped {
			name = "last leg dropped"
		}
		t.Run(name, func(t *testing.T) {
			l := newLegs(t)
			l.prepare("r-1")
			l.write(l.src, "new.txt", "pushed by the first leg\n")
			if sent := l.push("r-1"); !slices.Contains(sent, "new.txt") {
				t.Fatalf("the first leg sent %q, without the new file", sent)
			}
			l.refresh("r-1")
			if dropped {
				l.drop("r-1")
			}
			l.prepare("r-2")
			wantFiles(t, "the second leg", l.toPush("r-2"))
			l.want(l.tree("r-2"), "new.txt", "pushed by the first leg\n")
		})
	}
}

// TestPrepareTakesTheNewerCopy from whichever side has it.
func TestPrepareTakesTheNewerCopy(t *testing.T) {
	l := newLegs(t)
	old, recent := time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
	seed := filepath.Join(l.root(), "seed")
	for _, f := range []struct {
		dir, name, body string
		at              time.Time
	}{
		{seed, "x", "seed, older\n", old}, {l.tgt.Workdir, "x", "shared, newer\n", recent},
		{seed, "y", "seed, newer\n", recent}, {l.tgt.Workdir, "y", "shared, older\n", old},
	} {
		l.write(f.dir, f.name, f.body)
		l.at(f.dir, f.name, f.at)
	}
	l.prepare("r-1")
	l.want(l.tree("r-1"), "x", "shared, newer\n")
	l.want(l.tree("r-1"), "y", "seed, newer\n")
}

// TestPushLeavesOnlyWhatItSent. A linked worktree is pushed in steps of its own,
// so it is asked the same.
func TestPushLeavesOnlyWhatItSent(t *testing.T) {
	for _, kind := range []string{"main checkout", "linked worktree"} {
		t.Run(kind, func(t *testing.T) {
			l := newLegs(t)
			if kind == "linked worktree" {
				wt := filepath.Join(t.TempDir(), "wt")
				l.git("worktree", "add", "-q", "-b", "feat", wt)
				l.src = wt
			}
			// Ignored here too, so the push has an exclude for it.
			l.write(l.src, "out/local.txt", "ignored\n")
			seed := filepath.Join(l.root(), "seed")
			for _, dir := range []string{seed, l.tgt.Workdir} {
				for _, rel := range []string{"only.txt", "out/local.txt", "out/host.txt", "sub/x.cache", "gone/deep/f.txt"} {
					l.write(dir, rel, "only on the host\n")
				}
			}
			l.prepare("r-1")
			l.push("r-1")
			tree := l.tree("r-1")
			var got []string
			err := filepath.WalkDir(tree, func(p string, d fs.DirEntry, err error) error {
				if err != nil || p == tree {
					return err
				}
				rel, err := filepath.Rel(tree, p)
				if rel == ".git" {
					return fs.SkipDir
				}
				got = append(got, rel)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{".gitignore", "a.txt", "sub", "sub/b.txt"}; !slices.Equal(got, want) {
				t.Errorf("the tree holds %q, want %q", got, want)
			}
			for _, args := range [][]string{{"rev-parse", "HEAD"}, {"status", "--porcelain"}} {
				here, err1 := exec.Command("git", append([]string{"-C", l.src}, args...)...).Output()
				there, err2 := exec.Command("git", append([]string{"-C", tree}, args...)...).Output()
				if err1 != nil || err2 != nil || string(here) != string(there) {
					t.Errorf("git %v in the tree = %q (%v), want %q (%v)", args, there, err2, here, err1)
				}
			}
		})
	}
}

// TestLegPushRulesNeverReachRsyncRaw: given --delete-excluded itself, macOS's
// openrsync sends no protect rules and the host loses .git and its run state.
func TestLegPushRulesNeverReachRsyncRaw(t *testing.T) {
	l := newLegs(t)
	tree, err := remote.RunTree(l.tgt, "r-1")
	if err != nil {
		t.Fatal(err)
	}
	steps, cleanup, err := remote.SyncSteps(tree, l.src, remote.LegPushRules()...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	}()
	if slices.Contains(steps[0], "--delete-excluded") || !slices.Contains(steps[0], remote.RunsProtectRule) {
		t.Errorf("the push is %q", steps[0])
	}
}

// TestDamagedSeedIsCorrected: same size, same time, other bytes. Only comparing
// content finds it, and the refresh has to mend the seed or every later leg
// sends the file again.
func TestDamagedSeedIsCorrected(t *testing.T) {
	l := newLegs(t)
	l.prepare("r-1")
	l.push("r-1")
	l.refresh("r-1")
	info, err := os.Stat(filepath.Join(l.src, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(l.root(), "seed")
	l.write(seed, "a.txt", "bad\n")
	l.at(seed, "a.txt", info.ModTime())

	l.prepare("r-2")
	l.want(l.tree("r-2"), "a.txt", "bad\n")
	wantFiles(t, "the leg after the damage", l.push("r-2"), "a.txt")
	l.want(l.tree("r-2"), "a.txt", "one\n")
	l.refresh("r-2")
	l.want(seed, "a.txt", "one\n")
}

// --- a tree is its own ------------------------------------------------------------

// TestLegKeepsItsCopy whatever is done to what it was copied from. A hard-linked
// copy passes the rename and fails the write in place.
func TestLegKeepsItsCopy(t *testing.T) {
	l := newLegs(t)
	seed := filepath.Join(l.root(), "seed")
	names := []string{"in-place", "renamed"}
	for _, n := range names {
		l.write(seed, "seed-"+n, "before\n")
		l.write(l.tgt.Workdir, "shared-"+n, "before\n")
	}
	l.prepare("r-1")
	for _, from := range []struct{ dir, name string }{{seed, "seed-"}, {l.tgt.Workdir, "shared-"}} {
		l.write(from.dir, from.name+"in-place", "after\n")
		l.write(from.dir, "tmp", "after\n")
		if err := os.Rename(filepath.Join(from.dir, "tmp"), filepath.Join(from.dir, from.name+"renamed")); err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			l.want(from.dir, from.name+n, "after\n")
			l.want(l.tree("r-1"), from.name+n, "before\n")
		}
	}
}

// TestTreeTakesOnlySources from a shared workdir that tools have been run in.
func TestTreeTakesOnlySources(t *testing.T) {
	l := newLegs(t)
	l.shared()
	litter := []string{
		"node_modules/a/index.js", "web/node_modules/b/index.js",
		"reports/gremlins/x.json", "web/reports/mutation/mutation.json",
		".stryker-tmp/sandbox/a.txt", "web/.stryker-tmp/sandbox/a.txt", "StrykerOutput/x/y.json",
		remote.RunsDirName + "/r-0/state", "big.cache", "sub/big.cache",
	}
	for _, rel := range litter {
		l.write(l.tgt.Workdir, rel, "not source\n")
	}
	ids := []string{"r-1", "r-2", "r-3"}
	for _, id := range ids {
		l.prepare(id)
	}
	for _, id := range ids {
		l.want(l.tree(id), "sub/b.txt", "two\n")
		for _, rel := range append(litter, remote.RunsDirName, "node_modules", "reports", "r-1", "r-2", ".dross-cache") {
			if l.exists(filepath.Join(l.tree(id), rel)) {
				t.Errorf("the tree of %s holds %s", id, rel)
			}
		}
	}
}

// --- claims, failures and removal -----------------------------------------------

// TestPrepareClaimsItsRun says whose the tree is, on a host with no workdir yet.
func TestPrepareClaimsItsRun(t *testing.T) {
	l := newLegs(t)
	if l.exists(l.tgt.Workdir) {
		t.Fatal("the workdir exists before the first prepare")
	}
	l.prepare("r-1-gremlins")
	l.want(l.run("r-1-gremlins"), "owner", "attached r-1\n")
	l.tgt.Lock.Holder.RunID = "r-2"
	l.do(remote.PrepareTreeScript(l.tgt, "r-2", remote.DetachedLeg))
	l.want(l.run("r-2"), "owner", "detached r-2\n")
	l.push("r-2")
	l.want(l.tree("r-2"), "a.txt", "one\n")
}

// snapshot is every path below dir with its content and time.
func (l *legs) snapshot(dir string) map[string]string {
	l.t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[p] = info.Mode().String() + info.ModTime().String()
		if d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(p)
		out[p] += string(b)
		return err
	})
	if err != nil {
		l.t.Fatal(err)
	}
	return out
}

func TestPrepareOfATakenIdChangesNothing(t *testing.T) {
	l := newLegs(t)
	l.prepare("r-1")
	l.push("r-1")
	l.write(l.run("r-1"), "state", "running")
	run, tree := l.snapshot(l.run("r-1")), l.snapshot(filepath.Dir(l.tree("r-1")))
	l.write(l.tgt.Workdir, "a.txt", "changed since\n")

	out, err := l.try(remote.PrepareTreeScript(l.tgt, "r-1", remote.DetachedLeg))
	if !errors.Is(err, remote.ErrRemoteCommand) || !strings.Contains(out, "r-1 already exists") {
		t.Errorf("preparing a taken id = %q, %v", out, err)
	}
	if got := l.snapshot(l.run("r-1")); !reflect.DeepEqual(got, run) {
		t.Errorf("the run directory went from %v to %v", run, got)
	}
	if got := l.snapshot(filepath.Dir(l.tree("r-1"))); !reflect.DeepEqual(got, tree) {
		t.Error("the tree changed")
	}
}

// TestPrepareTakesNoOneElsesTree: a tree whose run directory is gone may still
// have a run in it. The claim is given back, so nothing is left that looks like
// a run.
func TestPrepareTakesNoOneElsesTree(t *testing.T) {
	l := newLegs(t)
	l.write(l.tree("r-1"), "a.txt", "somebody's\n")
	if out, err := l.try(remote.PrepareTreeScript(l.tgt, "r-1", remote.AttachedLeg)); !errors.Is(err, remote.ErrRemoteCommand) {
		t.Errorf("prepare over an existing tree = %q, %v", out, err)
	}
	l.want(l.tree("r-1"), "a.txt", "somebody's\n")
	if l.exists(l.run("r-1")) {
		t.Error("the failed prepare left its run directory")
	}
}

// TestPrepareSurvivesAShortCopy of either source: the push completes the tree.
func TestPrepareSurvivesAShortCopy(t *testing.T) {
	for _, c := range []struct{ name, source, code, says string }{
		{"seed fails part-way", "/seed/", "23", "the seed was not copied whole"},
		{"shared file vanishes", "/srv/dross/", "24", "the shared workdir was not copied whole"},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLegs(t)
			l.shared()
			l.prepare("r-1")
			l.push("r-1")
			l.refresh("r-1")
			// The source is the last operand but one. One file arrives.
			l.rsyncThen(`n=$#; src=${@:n-1:1}; dst=${@:n:1}
case "$src" in *` + c.source + `) mkdir -p "$dst/sub"; echo torn > "$dst/sub/b.txt"; exit ` + c.code + ` ;; esac`)
			if out := l.prepare("r-2"); !strings.Contains(out, c.says) {
				t.Errorf("the prepare said %q, want it to mention that %s", out, c.says)
			}
			l.push("r-2")
			l.want(l.tree("r-2"), "a.txt", "one\n")
			l.want(l.tree("r-2"), "sub/b.txt", "two\n")
		})
	}
}

// TestRefreshWithoutATreeKeepsTheSeed rather than mirroring nothing over it.
func TestRefreshWithoutATreeKeepsTheSeed(t *testing.T) {
	l := newLegs(t)
	l.write(l.root(), "seed/a.txt", "seeded\n")
	if out, err := l.try(remote.RefreshSeedScript(l.tgt, "r-9")); !errors.Is(err, remote.ErrRemoteCommand) || !strings.Contains(out, "r-9") {
		t.Errorf("refreshing from a tree that is not there = %q, %v", out, err)
	}
	l.want(l.root(), "seed/a.txt", "seeded\n")
}

// TestDropRemovesOneRun and nothing beside it, read-only directories included.
func TestDropRemovesOneRun(t *testing.T) {
	l := newLegs(t)
	for _, id := range []string{"r-1", "r-10"} {
		l.prepare(id)
		l.push(id)
	}
	l.refresh("r-1")
	sealed := filepath.Join(l.tree("r-1"), "mod")
	l.write(sealed, "f.go", "package f\n")
	outside := t.TempDir()
	if err := os.Chmod(outside, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(l.tree("r-1"), "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sealed, 0o555); err != nil {
		t.Fatal(err)
	}
	// An attached leg shows it on the terminal.
	if out := l.do(remote.DropScript(l.tgt, "r-1")); out != "" {
		t.Errorf("the drop of an attached leg said %q", out)
	}
	for _, gone := range []string{filepath.Dir(l.tree("r-1")), l.run("r-1")} {
		if l.exists(gone) {
			t.Errorf("%s survived the drop", gone)
		}
	}
	l.want(l.tree("r-10"), "a.txt", "one\n")
	l.want(l.run("r-10"), "owner", "attached r-1\n")
	l.want(l.root(), "seed/a.txt", "one\n")
	l.want(l.tgt.Workdir, "a.txt", "")
	if info, err := os.Stat(outside); err != nil || info.Mode().Perm() != 0o555 {
		t.Errorf("a directory the tree linked to is now %v (%v)", info, err)
	}
	l.drop("r-1") // and again, with nothing there
}

// TestInterruptedDropLeavesTheRunDirectory: the script is killed right after its
// first removal. What is left has to say whose it was.
func TestInterruptedDropLeavesTheRunDirectory(t *testing.T) {
	l := newLegs(t)
	l.prepare("r-1")
	l.push("r-1")
	l.stub("rm", "\"$real\" \"$@\"; kill -KILL $PPID\n")
	if out, err := l.try(remote.DropScript(l.tgt, "r-1")); err == nil {
		t.Fatalf("the drop was not interrupted: %q", out)
	}
	if l.exists(filepath.Dir(l.tree("r-1"))) {
		t.Error("the tree is still there after the first removal")
	}
	l.want(l.run("r-1"), "owner", "attached r-1\n")
}

// TestTreeScriptsTakeTurns: neither a prepare nor a refresh touches the seed
// while another holds the runs root.
func TestTreeScriptsTakeTurns(t *testing.T) {
	l := newLegs(t)
	l.host.NeedFlock(t)
	l.prepare("r-1")
	l.push("r-1")
	dir := t.TempDir()
	held, release := filepath.Join(dir, "held"), filepath.Join(dir, "release")
	hold := exec.Command("bash", "-c", `exec 8< "$1"; flock 8; touch "$2"; while [ ! -e "$3" ]; do sleep 0.02; done`,
		"hold", l.root(), held, release)
	if err := hold.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Already waited for when the test got to its end.
		if err := hold.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("the lock holder may still be running: %v", err)
		}
	})
	for deadline := time.Now().Add(10 * time.Second); !l.exists(held); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the lock was never taken")
		}
	}
	prepare, err := remote.PrepareTreeScript(l.tgt, "r-2", remote.AttachedLeg)
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := remote.RefreshSeedScript(l.tgt, "r-1")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for _, script := range []string{prepare, refresh} {
		go func() { _, err := remote.ExecScript(l.tgt, script); done <- err }()
	}
	waiting := 2
	select {
	case err := <-done:
		waiting--
		t.Errorf("a script finished while another held the runs root (%v)", err)
	case <-time.After(500 * time.Millisecond):
	}
	if l.exists(l.run("r-2")) || l.exists(filepath.Join(l.root(), "seed")) {
		t.Error("a script wrote to the runs root without the lock")
	}
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for range waiting {
		if err := <-done; err != nil {
			t.Errorf("a script that waited its turn failed: %v", err)
		}
	}
	if err := hold.Wait(); err != nil {
		t.Error(err)
	}
}
