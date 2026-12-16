package remote

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// These tests push with real git and real rsync into a local directory that
// stands in for the host, and judge the result by asking git in it. An argv can
// look right and still leave a .git no git command opens, which is the whole
// defect (c-8).

// gitPush is a source repository and the directory its syncs land in.
type gitPush struct {
	t    *testing.T
	main string // the main checkout, on branch "main"
	host string // stands in for the granted workdir
}

// newGitPush is a main checkout with two tracked files, an ignore rule and an
// empty host directory.
func newGitPush(t *testing.T) *gitPush {
	t.Helper()
	for _, bin := range []string{"git", "rsync"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
	// The developer's own git config must not decide what status prints.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	g := &gitPush{t: t, main: filepath.Join(t.TempDir(), "main"), host: t.TempDir()}
	if err := os.MkdirAll(g.main, 0o755); err != nil {
		t.Fatal(err)
	}
	g.git(g.main, "init", "-q", "-b", "main")
	g.git(g.main, "config", "user.email", "t@t")
	g.git(g.main, "config", "user.name", "t")
	// A detached `git gc --auto` would race the byte comparisons below.
	g.git(g.main, "config", "gc.auto", "0")
	g.write(g.main, ".gitignore", "/out/\n")
	g.write(g.main, "a.txt", "one\n")
	g.write(g.main, "sub/b.txt", "two\n")
	g.commit(g.main, "init")
	return g
}

func (g *gitPush) git(dir string, args ...string) string {
	g.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return string(out)
}

func (g *gitPush) write(dir, rel, body string) {
	g.t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gitPush) read(p string) string {
	g.t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		g.t.Fatal(err)
	}
	return string(b)
}

func (g *gitPush) commit(dir, msg string) {
	g.t.Helper()
	g.git(dir, "add", "-A")
	g.git(dir, "commit", "-q", "-m", msg)
}

// worktree adds a linked worktree on a new branch, one commit ahead of main.
func (g *gitPush) worktree(branch string) string {
	g.t.Helper()
	dir := filepath.Join(g.t.TempDir(), branch)
	g.git(g.main, "worktree", "add", "-q", "-b", branch, dir)
	g.write(dir, "only-on-"+branch+".txt", branch+"\n")
	g.commit(dir, "work on "+branch)
	return dir
}

// run executes one step with its host operand re-pointed at g.host, itemizing,
// and returns what it listed.
func (g *gitPush) run(argv []string) string {
	g.t.Helper()
	last := len(argv) - 1
	rel, ok := strings.CutPrefix(argv[last], host+":/srv/x")
	if !ok {
		g.t.Fatalf("a step does not end at the granted workdir: %v", argv)
	}
	local := append([]string{"--itemize-changes"}, argv[1:last]...)
	local = append(local, g.host+rel)
	out, err := exec.Command(argv[0], local...).CombinedOutput()
	if err != nil {
		g.t.Fatalf("%s %v: %v\n%s", argv[0], local, err, out)
	}
	return string(out)
}

// steps is SyncSteps for root, cleaned up when the test ends.
func (g *gitPush) steps(root string, filters ...string) [][]string {
	g.t.Helper()
	steps, cleanup, err := SyncSteps(target(), root, filters...)
	if err != nil {
		g.t.Fatalf("SyncSteps(%s) = %v", root, err)
	}
	g.t.Cleanup(func() {
		if err := cleanup(); err != nil {
			g.t.Error(err)
		}
	})
	return steps
}

// push runs a whole sync of root and returns each step's listing.
func (g *gitPush) push(root string) []string {
	g.t.Helper()
	var out []string
	for _, argv := range g.steps(root) {
		out = append(out, g.run(argv))
	}
	return out
}

// wantSameCheckout fails unless git in the host's tree answers exactly what it
// answers in root.
func (g *gitPush) wantSameCheckout(root string) {
	g.t.Helper()
	for _, args := range [][]string{{"rev-parse", "HEAD"}, {"rev-parse", "--abbrev-ref", "HEAD"}, {"status", "--porcelain"}} {
		if got, want := g.git(g.host, args...), g.git(root, args...); got != want {
			g.t.Errorf("git %v on the host = %q, want %q", args, got, want)
		}
	}
	g.git(g.host, "fsck", "--no-dangling")
}

// gitFiles lists every path under the host's .git, relative to it.
func (g *gitPush) gitFiles() []string {
	g.t.Helper()
	base := filepath.Join(g.host, ".git")
	var out []string
	err := filepath.WalkDir(base, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(base, p)
		out = append(out, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		g.t.Fatal(err)
	}
	return out
}

// entries names what is in dir, failing the test when that cannot be read: an
// unreadable directory is not an empty one.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Name())
	}
	return out
}

// sentFiles is the file transfers in an --itemize-changes listing.
func sentFiles(listing string) []string {
	return regexp.MustCompile(`(?m)^[<>]f.*$`).FindAllString(listing, -1)
}

// TestWorktreePushGivesTheHostItsOwnHEAD: git on the host answers for the
// worktree, with staged, unstaged and untracked work all showing.
func TestWorktreePushGivesTheHostItsOwnHEAD(t *testing.T) {
	g := newGitPush(t)
	g.git(g.main, "tag", "-a", "-m", "annotated", "v1")
	g.git(g.main, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/heads/main")
	wt := g.worktree("feat")
	g.write(wt, "a.txt", "edited, not staged\n")
	g.write(wt, "sub/b.txt", "edited and staged\n")
	g.git(wt, "add", "sub/b.txt")
	g.write(wt, "new.txt", "untracked\n")
	g.write(wt, "hidden.txt", "kept out of status by info/exclude\n")
	g.write(g.main, ".git/info/exclude", "hidden.txt\n")

	g.push(wt)
	g.wantSameCheckout(wt)
	if got := g.git(g.host, "status", "--porcelain"); !strings.Contains(got, " M a.txt") || !strings.Contains(got, "M  sub/b.txt") {
		t.Errorf("the fixture's edits do not show in status, so the comparison proved nothing:\n%s", got)
	}
	if got, want := g.git(g.host, "show-ref", "-d"), g.git(wt, "show-ref", "-d"); got != want {
		t.Errorf("the host's refs are\n%s\nwant\n%s", got, want)
	}
	if got := g.git(g.host, "symbolic-ref", "refs/remotes/origin/HEAD"); got != "refs/heads/main\n" {
		t.Errorf("a symbolic ref arrived as %q", got)
	}
}

// TestMainCheckoutPushAfterAWorktreeResolvesToMain. The main checkout's push is
// plain rsync, which skips a file of equal size and time: "main" and "feat"
// make HEADs of one size, and the times are forced equal, so only the staged
// copy's own timestamp keeps the two apart.
func TestMainCheckoutPushAfterAWorktreeResolvesToMain(t *testing.T) {
	g := newGitPush(t)
	wt := g.worktree("feat")
	heads := []string{
		filepath.Join(g.main, ".git", "HEAD"),
		filepath.Join(strings.TrimSpace(g.git(wt, "rev-parse", "--absolute-git-dir")), "HEAD"),
	}
	when := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, h := range heads {
		if err := os.Chtimes(h, when, when); err != nil {
			t.Fatal(err)
		}
	}
	if a, b := g.read(heads[0]), g.read(heads[1]); len(a) != len(b) || a == b {
		t.Fatalf("the two HEADs are %q and %q — the fixture needs different ones of equal size", a, b)
	}

	g.push(wt)
	g.wantSameCheckout(wt)
	g.push(g.main)
	g.wantSameCheckout(g.main)
	g.push(wt)
	g.wantSameCheckout(wt)
}

// TestWorktreePushReplacesAnotherWorktrees: every staged file carries the same
// time, so between two worktrees on branches of equal length only --checksum
// tells one HEAD from the other.
func TestWorktreePushReplacesAnotherWorktrees(t *testing.T) {
	g := newGitPush(t)
	one, two := g.worktree("one1"), g.worktree("two2")
	g.push(one)
	g.wantSameCheckout(one)
	g.push(two)
	g.wantSameCheckout(two)
}

// TestDanglingGitFileOnTheHostIsHealed: an older dross left the worktree's
// pointer file as the host's .git. Either kind of sync replaces it.
func TestDanglingGitFileOnTheHostIsHealed(t *testing.T) {
	for _, from := range []string{"worktree", "main checkout"} {
		t.Run(from, func(t *testing.T) {
			g := newGitPush(t)
			root := g.main
			if from == "worktree" {
				root = g.worktree("feat")
			}
			g.write(g.host, ".git", "gitdir: /nowhere/.git/worktrees/feat\n")
			if err := exec.Command("git", "-C", g.host, "rev-parse", "HEAD").Run(); err == nil {
				t.Fatal("git opened the dangling pointer — the fixture is not broken")
			}
			g.push(root)
			g.wantSameCheckout(root)
		})
	}
}

// TestWorktreeStepsSendObjectsBeforeHEAD: after EVERY step, not only the last,
// the host's HEAD names a commit whose objects are there. The steps run over a
// host that was on main, as a push that died between any two would leave it.
func TestWorktreeStepsSendObjectsBeforeHEAD(t *testing.T) {
	g := newGitPush(t)
	g.push(g.main)
	wt := g.worktree("feat")
	before, after := g.git(g.main, "rev-parse", "HEAD"), g.git(wt, "rev-parse", "HEAD")

	steps := g.steps(wt)
	if len(steps) != 3 {
		t.Fatalf("a worktree takes %d steps, want the tree, the objects and the rest of .git: %v", len(steps), steps)
	}
	for i, argv := range steps {
		g.run(argv)
		g.git(g.host, "fsck", "--no-dangling")
		g.git(g.host, "log", "-1", "--stat", "HEAD")
		want := before
		if i == len(steps)-1 {
			want = after
		}
		if got := g.git(g.host, "rev-parse", "HEAD"); got != want {
			t.Errorf("after step %d HEAD is %q, want %q", i+1, got, want)
		}
	}
}

// TestRootsWhoseGitIsNotAnOrdinaryDirectory: each of these syncs, and where
// there is a repository git works on the host.
func TestRootsWhoseGitIsNotAnOrdinaryDirectory(t *testing.T) {
	t.Run("detached HEAD", func(t *testing.T) {
		g := newGitPush(t)
		wt := g.worktree("feat")
		g.git(wt, "checkout", "-q", "--detach")
		g.push(wt)
		g.wantSameCheckout(wt)
	})
	t.Run("worktree of a bare repo", func(t *testing.T) {
		g := newGitPush(t)
		bare := filepath.Join(t.TempDir(), "repo.git")
		g.git(g.main, "clone", "-q", "--bare", g.main, bare)
		wt := filepath.Join(t.TempDir(), "wt")
		g.git(bare, "worktree", "add", "-q", wt, "main")
		g.write(wt, "a.txt", "edited\n")
		g.push(wt)
		g.wantSameCheckout(wt)
	})
	t.Run("separate git dir", func(t *testing.T) {
		g := newGitPush(t)
		sep := filepath.Join(t.TempDir(), "elsewhere")
		g.git(g.main, "init", "-q", "--separate-git-dir="+sep)
		g.git(g.main, "config", "core.worktree", g.main)
		// Git resolves symlinks in what it prints, so its own answer for the
		// source is what the host must not give.
		here := g.git(g.main, "rev-parse", "--show-toplevel")
		check := func(where string) {
			t.Helper()
			g.push(g.main)
			g.wantSameCheckout(g.main)
			if got := g.git(g.host, "rev-parse", "--show-toplevel"); got == here {
				t.Errorf("with core.worktree in %s, git on the host still works on %s", where, got)
			}
		}
		check("config")

		// `git sparse-checkout` moves the key here.
		g.git(g.main, "config", "extensions.worktreeConfig", "true")
		g.git(g.main, "config", "--worktree", "core.worktree", g.main)
		g.git(g.main, "config", "--file="+filepath.Join(sep, "config"), "--unset-all", "core.worktree")
		if got := g.read(filepath.Join(sep, "config.worktree")); !strings.Contains(got, g.main) {
			t.Fatalf("config.worktree does not name the work tree, so the next check is vacuous:\n%s", got)
		}
		check("config.worktree")
	})
	t.Run("refs kept in a reftable", func(t *testing.T) {
		g := newGitPush(t)
		src := filepath.Join(t.TempDir(), "reftable")
		if err := exec.Command("git", "clone", "-q", "--ref-format=reftable", g.main, src).Run(); err != nil {
			t.Skip("this git has no reftable support")
		}
		wt := filepath.Join(t.TempDir(), "wt")
		g.git(src, "worktree", "add", "-q", "-b", "feat", wt)
		g.push(wt)
		g.wantSameCheckout(wt)
	})
	t.Run("split index", func(t *testing.T) {
		g := newGitPush(t)
		wt := g.worktree("feat")
		g.git(wt, "update-index", "--split-index")
		g.push(wt)
		g.wantSameCheckout(wt)
	})
	t.Run("no .git", func(t *testing.T) {
		g := newGitPush(t)
		root := t.TempDir()
		g.write(root, "a.txt", "plain\n")
		g.push(root)
		if got := g.read(filepath.Join(g.host, "a.txt")); got != "plain\n" {
			t.Errorf("a.txt arrived as %q", got)
		}
	})
}

// TestWorktreePushWithAMissingRepositoryIsRefused: with nothing behind the
// pointer there is no HEAD to give the host, and sending the pointer is the
// defect. Nothing is staged, so nothing is left behind.
func TestWorktreePushWithAMissingRepositoryIsRefused(t *testing.T) {
	g := newGitPush(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	root := t.TempDir()
	g.write(root, ".git", "gitdir: /nowhere/.git/worktrees/x\n")
	steps, _, err := SyncSteps(target(), root)
	if err == nil || steps != nil {
		t.Fatalf("SyncSteps = %v, %v, want a refusal", steps, err)
	}
	if !strings.Contains(err.Error(), "git worktree repair") {
		t.Errorf("the refusal names no way out: %v", err)
	}
	if left := entries(t, tmp); len(left) != 0 {
		t.Errorf("the refusal left %v behind", left)
	}
}

// TestWorktreePushRefusesAnUnreadableHEAD: only git saying HEAD is not symbolic
// makes it detached. When the branch cannot be read for another reason the push
// is refused, although rev-parse would still name the commit.
func TestWorktreePushRefusesAnUnreadableHEAD(t *testing.T) {
	g := newGitPush(t)
	wt := g.worktree("feat")
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	stub := "#!/bin/sh\ncase \" $* \" in *\" symbolic-ref \"*) exit 128;; esac\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	g.git(wt, "rev-parse", "--verify", "HEAD") // still answers, or the refusal proves less
	steps, _, err := SyncSteps(target(), wt)
	if err == nil || steps != nil {
		t.Fatalf("SyncSteps = %v, %v, want a refusal", steps, err)
	}
	if !strings.Contains(err.Error(), "branch HEAD is on") {
		t.Errorf("the refusal does not say what could not be read: %v", err)
	}
}

// TestSyncStepsReportsAGitItCannotLookAt: a .git that cannot be examined is not
// the same as having none.
func TestSyncStepsReportsAGitItCannotLookAt(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if steps, _, err := SyncSteps(target(), file); err == nil || steps != nil {
		t.Errorf("SyncSteps = %v, %v, want the error from looking for .git", steps, err)
	}
}

// TestSyncStepsCleanupReportsWhatItLeaves: the staged config can carry
// credentials, so a staging directory that stays on disk is an error that names
// it.
func TestSyncStepsCleanupReportsWhatItLeaves(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes files from a read-only directory")
	}
	g := newGitPush(t)
	wt := g.worktree("feat")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	_, cleanup, err := SyncSteps(target(), wt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmp, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(tmp, 0o700); err != nil {
			t.Error(err)
		}
	})
	if err := cleanup(); err == nil || !strings.Contains(err.Error(), filepath.Join(tmp, "dross-gitsync-")) {
		t.Errorf("cleanup = %v, want an error naming the directory it left", err)
	}
}

// TestWorktreePushLeavesOtherCheckoutsStateBehind: the pointers back to this
// machine, the other worktrees, any lock and the main checkout's unfinished
// merge never reach the host — and those the main checkout's own push put there
// are gone after it.
func TestWorktreePushLeavesOtherCheckoutsStateBehind(t *testing.T) {
	g := newGitPush(t)
	wt := g.worktree("feat")
	g.worktree("other")
	own := strings.TrimSpace(g.git(wt, "rev-parse", "--absolute-git-dir"))
	shared := filepath.Join(g.main, ".git")
	g.write(shared, "MERGE_HEAD", g.git(wt, "rev-parse", "HEAD"))
	g.write(shared, "packed-refs.lock", "")
	g.write(shared, "objects/info/commit-graph.lock", "")
	g.write(own, "index.lock", "")
	g.write(own, "sharedindex.0000000000000000000000000000000000000000.lock", "")
	for _, f := range []string{"commondir", "gitdir"} {
		g.read(filepath.Join(own, f)) // present at the source, or the check below is vacuous
	}

	check := func() {
		t.Helper()
		for _, f := range g.gitFiles() {
			switch base := filepath.Base(f); {
			case f == "commondir", f == "gitdir", f == "MERGE_HEAD", f == "worktrees",
				strings.HasPrefix(f, "worktrees/"), strings.HasSuffix(base, ".lock"):
				t.Errorf(".git/%s reached the host", f)
			}
		}
	}
	g.push(wt)
	check()

	// The main checkout's plain push does carry its own MERGE_HEAD and
	// worktrees/. The locks go first: that push is not the one under test.
	if err := os.Remove(filepath.Join(shared, "objects", "info", "commit-graph.lock")); err != nil {
		t.Fatal(err)
	}
	g.push(g.main)
	if !strings.Contains(strings.Join(g.gitFiles(), "\n"), "MERGE_HEAD") {
		t.Fatal("the main checkout's MERGE_HEAD is not on the host, so nothing proves it is cleared")
	}
	g.push(wt)
	check()
}

// TestWorktreePushOnlyReadsTheRepository, and its staging directory is gone
// after cleanup while the objects it linked to are not.
func TestWorktreePushOnlyReadsTheRepository(t *testing.T) {
	g := newGitPush(t)
	wt := g.worktree("feat")
	own := strings.TrimSpace(g.git(wt, "rev-parse", "--absolute-git-dir"))
	shared := filepath.Join(g.main, ".git")
	watched := []string{
		filepath.Join(shared, "HEAD"), filepath.Join(shared, "index"), filepath.Join(shared, "config"),
		filepath.Join(own, "HEAD"), filepath.Join(own, "index"), filepath.Join(wt, ".git"),
	}
	before := map[string]string{}
	for _, p := range watched {
		before[p] = g.read(p)
	}

	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	steps, cleanup, err := SyncSteps(target(), wt)
	if err != nil {
		t.Fatal(err)
	}
	if staged := entries(t, tmp); len(staged) == 0 {
		t.Fatal("nothing was staged under TMPDIR — the check after cleanup would prove nothing")
	}
	for _, argv := range steps {
		g.run(argv)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}

	for _, p := range watched {
		if g.read(p) != before[p] {
			t.Errorf("the push changed %s", p)
		}
	}
	if left := entries(t, tmp); len(left) != 0 {
		t.Errorf("cleanup left %v behind", left)
	}
	g.git(g.main, "fsck", "--no-dangling")
}

// TestSecondWorktreePushSendsNoObjects: the objects come straight from the
// shared repository with their own times, so an unchanged push has none to send.
func TestSecondWorktreePushSendsNoObjects(t *testing.T) {
	g := newGitPush(t)
	wt := g.worktree("feat")
	if first := sentFiles(g.push(wt)[1]); len(first) == 0 {
		t.Fatal("the first push lists no object files, so a second listing none proves nothing")
	}
	for i, listing := range g.push(wt) {
		if sent := sentFiles(listing); len(sent) != 0 {
			t.Errorf("step %d of an unchanged push sent %v", i+1, sent)
		}
	}
}

// TestSyncStepFiltersPrecedeTheOperands: rsync reads anything after the source
// as a path, so a filter there would be a second source. Checked on every step
// that sends the tree, for both kinds of root.
func TestSyncStepFiltersPrecedeTheOperands(t *testing.T) {
	g := newGitPush(t)
	for _, root := range []string{g.main, g.worktree("feat")} {
		sends := 0
		for _, argv := range g.steps(root, "--exclude=/x", "--exclude=/y") {
			if argv[len(argv)-2] != root+"/" {
				if contains(argv, "--exclude=/x") {
					t.Errorf("a step that does not send the tree carries its filters: %v", argv)
				}
				continue
			}
			sends++
			rules := argv[:len(argv)-2]
			if !contains(rules, "--exclude=/x") || !contains(rules, "--exclude=/y") {
				t.Errorf("the filters are not ahead of the operands: %v", argv)
			}
		}
		if sends != 1 {
			t.Errorf("%d steps send the tree at %s, want 1", sends, root)
		}
	}
}

// TestWorktreeTreeStepProtectsTheHostsGit even when a caller asks for
// --delete-excluded, which strips an exclude of its protection: losing .git
// there would cost a full resend of the objects on every push.
func TestWorktreeTreeStepProtectsTheHostsGit(t *testing.T) {
	g := newGitPush(t)
	wt := g.worktree("feat")
	g.push(wt)
	g.write(g.host, "stale.txt", "only on the host\n")
	g.run(g.steps(wt, "--delete-excluded")[0])
	if _, err := os.Stat(filepath.Join(g.host, "stale.txt")); !os.IsNotExist(err) {
		t.Errorf("a file only the host has survived the push: %v", err)
	}
	g.wantSameCheckout(wt)
}

// TestDeleteExcludedKeepsWhatIsProtected: asked to delete excluded paths, every
// kind of root does — whichever way the exclude is written — and still leaves
// the host's runs directory and its .git. openrsync drops both when it is given
// the flag itself.
func TestDeleteExcludedKeepsWhatIsProtected(t *testing.T) {
	for _, kind := range []string{"worktree", "main checkout", "no .git"} {
		t.Run(kind, func(t *testing.T) {
			g := newGitPush(t)
			root := g.main
			switch kind {
			case "worktree":
				root = g.worktree("feat")
			case "no .git":
				root = t.TempDir()
				g.write(root, ".gitignore", "/out/\n")
			}
			g.write(root, "out/here.txt", "ignored here\n")
			g.write(root, "skip.txt", "excluded by the caller\n")
			g.push(root)
			g.write(g.host, "out/there.txt", "ignored, only on the host\n")
			g.write(g.host, RunsDirName+"/r-1/pid", "42\n")

			for _, argv := range g.steps(root, "--exclude=/skip.txt", "--delete-excluded") {
				g.run(argv)
			}
			for _, gone := range []string{"out/here.txt", "out/there.txt", "skip.txt"} {
				if _, err := os.Stat(filepath.Join(g.host, gone)); !os.IsNotExist(err) {
					t.Errorf("%s is on the host after a push that deletes excluded paths: %v", gone, err)
				}
			}
			if got := g.read(filepath.Join(g.host, RunsDirName, "r-1", "pid")); got != "42\n" {
				t.Errorf("the run's pid file reads %q", got)
			}
			if kind != "no .git" {
				g.git(g.host, "fsck", "--no-dangling")
				if got, want := g.git(g.host, "rev-parse", "HEAD"), g.git(root, "rev-parse", "HEAD"); got != want {
					t.Errorf("HEAD on the host is %q, want %q", got, want)
				}
			}
		})
	}
}

// TestOrdinaryRootIsSyncArgsAlone: a checkout whose .git is a directory pushes
// exactly as it did before there were steps.
func TestOrdinaryRootIsSyncArgsAlone(t *testing.T) {
	g := newGitPush(t)
	// The exclude list is a fresh temp file per call; everything else is fixed.
	norm := func(argv []string) []string {
		out := append([]string{}, argv...)
		for i, a := range out {
			if strings.HasPrefix(a, "--exclude-from=") {
				out[i] = "--exclude-from="
			}
		}
		return out
	}
	want, cleanup, err := SyncArgs(target(), g.main)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	steps := g.steps(g.main)
	if len(steps) != 1 || !reflect.DeepEqual(norm(steps[0]), norm(want)) {
		t.Errorf("steps = %v, want the single argv %v", steps, want)
	}
}

// TestSyncStepsRefusesAnUnsafeTarget before it stages anything.
func TestSyncStepsRefusesAnUnsafeTarget(t *testing.T) {
	g := newGitPush(t)
	wt := g.worktree("feat")
	if steps, _, err := SyncSteps(Target{Host: "-oProxyCommand=x", Workdir: "/srv/x"}, wt); err == nil || steps != nil {
		t.Errorf("SyncSteps built %v for an unsafe host (%v)", steps, err)
	}
}
