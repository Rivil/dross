package remote

// The git half of a sync: what the host's .git must be when the local one is
// not a directory.
//
// A linked worktree's .git is a FILE naming a directory on this machine
// (`gitdir: /repo/.git/worktrees/x`). Synced like any other file it lands on
// the host pointing at nothing, every git command there fails, and it stays
// broken until something else replaces it. So such a root is pushed in steps:
// the tree without its .git, then a real .git directory built for it from the
// shared repository and the worktree's own HEAD and index.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Rivil/dross/internal/gitrun"
)

// gitStageTime is the modification time every file staged for a worktree's .git
// is given.
//
// The next sync into the same workdir may come from the main checkout, whose
// plain rsync skips a file of the same size and time. Two HEADs naming branches
// of equal length are the same size, so a time shared with the main checkout's
// would leave the host on the worktree's branch. Git stamps what it writes with
// the current time, so a moment before git existed can never be shared.
var gitStageTime = time.Unix(1_000_000_000, 0)

// SyncSteps returns the argvs that push localRoot to the target, in the order
// they must run, and one cleanup the caller must call when the last is done. A
// step that fails stops the rest: each relies on the one before it. The cleanup
// returns an error when a staged .git is still on disk: it holds a copy of the
// repository's config, whose remote URLs can carry credentials, so the caller
// must say so rather than leave it unmentioned.
//
// filters are extra rsync filter rules for the tree, beyond SyncArgs' own. They
// go ahead of the operands, so rsync reads them as rules and never as a path.
// --delete-excluded among them also removes the host's copies of excluded
// paths, but never its .git or RunsDirName (see spellOutDeleteExcluded).
//
// An ordinary root — a .git directory, or none — is one step, SyncArgs' argv.
// Where .git is a file (a linked worktree, a submodule, a separate git dir) it
// is three:
//
//  1. the tree, with /.git neither sent nor deleted on the host;
//  2. the objects, from the repository every worktree shares;
//  3. HEAD, the index, refs and config, staged by stageGit.
//
// Objects come before the HEAD and index that name them, so a push that dies
// part-way leaves the host on its previous commit and never on one whose
// objects are missing. For the same reason nothing here deletes objects: the
// host's old HEAD may still need them, and the next ordinary sync clears them.
func SyncSteps(t Target, localRoot string, filters ...string) ([][]string, func() error, error) {
	noop := func() error { return nil }
	tree, dropIgnore, err := SyncArgs(t, localRoot)
	if err != nil {
		return nil, noop, err
	}
	root := filepath.Clean(localRoot)
	linked, err := hasGitFile(root)
	if err != nil {
		dropIgnore()
		return nil, noop, err
	}
	if !linked {
		return [][]string{withRules(tree, filters)}, func() error { dropIgnore(); return nil }, nil
	}
	gitDir, err := t.In(".git")
	if err != nil {
		dropIgnore()
		return nil, noop, err
	}
	stage, err := os.MkdirTemp("", "dross-gitsync-")
	if err != nil {
		dropIgnore()
		return nil, noop, err
	}
	cleanup := func() error {
		dropIgnore()
		if err := os.RemoveAll(stage); err != nil {
			return fmt.Errorf("could not remove the staged .git at %s — delete it by hand, its config may carry credentials: %w", stage, err)
		}
		return nil
	}
	objects, meta := filepath.Join(stage, "objects", ".git"), filepath.Join(stage, "meta")
	if err := stageGit(root, objects, meta); err != nil {
		return nil, noop, errors.Join(fmt.Errorf("staging a .git for %s: %w", root, err), cleanup())
	}
	return [][]string{
		// The protect rule is not redundant beside the exclude: when a caller
		// asks for --delete-excluded, an exclude stops protecting the host's
		// copy and only this keeps it.
		withRules(tree, append([]string{"--filter=P /.git", "--exclude=/.git"}, filters...)),
		// No trailing slash on the source: rsync then creates <workdir>/.git
		// itself, replacing a dangling .git file an older dross pushed. -k
		// follows the staged link to the shared objects.
		{"rsync", "-azk", "--exclude=*.lock", objects, t.Host + ":" + t.Workdir + "/"},
		// --checksum because every staged file carries one fixed time, so two
		// worktrees' HEADs can match in both size and time. --delete clears
		// what the last push left: another checkout's MERGE_HEAD, a lock, a
		// shallow file. The protected directories are not staged here.
		{"rsync", "-az", "--checksum", "--delete",
			"--filter=P /objects", "--filter=P /lfs", "--filter=P /modules",
			meta + "/", t.Host + ":" + gitDir.Workdir + "/"},
	}, cleanup, nil
}

// withRules returns a sync argv with rules placed ahead of its operands, which
// SyncArgs always puts last.
func withRules(argv, rules []string) []string {
	ends := len(argv) - 2
	opts := append(append([]string{}, argv[:ends]...), rules...)
	return append(spellOutDeleteExcluded(opts), argv[ends:]...)
}

// spellOutDeleteExcluded replaces --delete-excluded with what it means: every
// exclude keeps a path off the wire, and none keeps the host's copy.
//
// The flag itself cannot be used. Given it, macOS's openrsync sends the host no
// rules at all, protect rules included, so whatever rsync runs there deletes
// its .git and its runs directory (read off the wire 2026-12-16). An exclude
// marked `s` applies on the sending side only, which has the same effect on
// what is deleted and leaves the protect rules standing in openrsync and GNU
// rsync alike. Excludes are recognised in the forms this package and its
// callers write: --exclude=, --exclude-from= and the .gitignore merge rule.
func spellOutDeleteExcluded(opts []string) []string {
	const flag = "--delete-excluded"
	if !slices.Contains(opts, flag) {
		return opts
	}
	var out []string
	for _, o := range opts {
		list, isList := strings.CutPrefix(o, "--exclude-from=")
		pattern, isExclude := strings.CutPrefix(o, "--exclude=")
		switch {
		case o == flag:
		case o == gitignoreMergeRule:
			out = append(out, "--filter=:-s .gitignore")
		case isList:
			out = append(out, "--filter=.-s "+list)
		case isExclude:
			out = append(out, "--filter=-s "+pattern)
		default:
			out = append(out, o)
		}
	}
	return out
}

// hasGitFile reports whether root's .git is a regular file, which git reads as
// a pointer to a repository elsewhere. Having no .git at all is an answer; not
// being able to look is an error.
func hasGitFile(root string) (bool, error) {
	info, err := os.Lstat(filepath.Join(root, ".git"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

// stageGit builds the two halves of a real .git for the work tree at root:
// objects, a directory holding only a link to the shared objects, and meta,
// everything else. It only ever reads the repository.
//
// What goes into meta is named here one by one rather than copied and pruned.
// The shared directory also holds the main checkout's own HEAD, index and
// in-progress merge, and the worktree's holds the pointers back to it.
func stageGit(root, objects, meta string) error {
	own, shared, err := gitDirs(root)
	if err != nil {
		return err
	}
	for _, dir := range []string{objects, filepath.Join(meta, "refs"), filepath.Join(meta, "info")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := os.Symlink(filepath.Join(shared, "objects"), filepath.Join(objects, "objects")); err != nil {
		return err
	}
	if err := stageRefs(root, meta); err != nil {
		return err
	}
	copies := [][2]string{
		{filepath.Join(own, "index"), "index"},
		{filepath.Join(own, "config.worktree"), "config.worktree"},
		{filepath.Join(own, "info", "sparse-checkout"), "info/sparse-checkout"},
		{filepath.Join(shared, "config"), "config"},
		{filepath.Join(shared, "shallow"), "shallow"},
		{filepath.Join(shared, "info", "exclude"), "info/exclude"},
		{filepath.Join(shared, "info", "attributes"), "info/attributes"},
	}
	// A split index keeps most of its entries in a file beside it.
	entries, err := os.ReadDir(own)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if n := e.Name(); strings.HasPrefix(n, "sharedindex.") && !strings.HasSuffix(n, ".lock") {
			copies = append(copies, [2]string{filepath.Join(own, n), n})
		}
	}
	for _, c := range copies {
		if err := copyIfPresent(c[0], filepath.Join(meta, filepath.FromSlash(c[1]))); err != nil {
			return err
		}
	}
	if err := correctConfig(root, meta); err != nil {
		return err
	}
	return filepath.WalkDir(meta, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		return os.Chtimes(p, gitStageTime, gitStageTime)
	})
}

// gitDirs returns the git directory of the work tree at root, and the one it
// shares with the repository's other work trees. They are the same directory
// for a submodule or a separate git dir.
func gitDirs(root string) (own, shared string, err error) {
	ownOut, err := gitrun.Raw(root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", "", fmt.Errorf("git cannot open the repository its .git file names (`git worktree repair` fixes a moved one): %w", err)
	}
	sharedOut, err := gitrun.Raw(root, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", "", fmt.Errorf("git rev-parse --git-common-dir: %w", err)
	}
	if own, err = printedDir(root, ownOut); err != nil {
		return "", "", err
	}
	shared, err = printedDir(root, sharedOut)
	return own, shared, err
}

// printedDir is the directory one `git rev-parse` printed, made absolute.
func printedDir(root, out string) (string, error) {
	//dross:taint-cleared git rev-parse --absolute-git-dir and --git-common-dir each print the one path of a git directory; it is only opened for reading or linked to
	p := strings.TrimRight(out, "\r\n")
	if p == "" {
		return "", errors.New("git printed no path for its git directory")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	return filepath.Clean(p), nil
}

// stageRefs writes the work tree's HEAD and every ref it can see.
//
// They are asked of git rather than copied. A worktree's refs are its own
// layered over the shared ones, and a repository may keep them in a format that
// is not files at all; git's answer covers both, and packed-refs is a form every
// git reads. A symbolic ref cannot be packed, so each gets its own file.
// Reflogs are not carried.
func stageRefs(root, meta string) error {
	head, err := stagedHead(root)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(meta, "HEAD"), []byte(head+"\n"), 0o644); err != nil {
		return err
	}
	out, err := gitrun.Raw(root, "for-each-ref", "--format=%(objectname) %(refname) %(symref)")
	if err != nil {
		return fmt.Errorf("git for-each-ref: %w", err)
	}
	var packed strings.Builder
	//dross:taint-cleared git for-each-ref prints an object id, a ref name and a symbolic ref's target per line; those names become the staged copy's refs, and nothing else of git's output is kept
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		switch len(f) {
		case 0:
		case 2:
			packed.WriteString(f[0] + " " + f[1] + "\n")
		case 3:
			p := filepath.Join(meta, filepath.FromSlash(f[1]))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte("ref: "+f[2]+"\n"), 0o644); err != nil {
				return err
			}
		default:
			return errors.New("git for-each-ref printed a line that is not a ref")
		}
	}
	return os.WriteFile(filepath.Join(meta, "packed-refs"), []byte(packed.String()), 0o644)
}

// stagedHead is the content of the work tree's HEAD file: the branch it is on,
// or the commit a detached one names. Only git saying HEAD is not symbolic makes
// it detached; any other failure to read the branch is an error, or the host
// would quietly lose the branch.
func stagedHead(root string) (string, error) {
	branch, err := gitrun.Trim(root, "symbolic-ref", "HEAD")
	if err == nil {
		return "ref: " + branch, nil
	}
	if gitrun.ExitCode(gitrun.Quiet(root, "symbolic-ref", "-q", "HEAD")) != 1 {
		return "", fmt.Errorf("read the branch HEAD is on: %w", err)
	}
	commit, err := gitrun.Trim(root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read the commit a detached HEAD names: %w", err)
	}
	return commit, nil
}

// correctConfig edits the config staged in meta so it describes the .git it now
// sits in: one with a work tree around it, where the shared repository may be
// bare; at no other path, where a submodule's names its own; and with its refs
// in files, as stageRefs wrote them. The path is cleared from config.worktree
// too, which is where `git sparse-checkout` moves it.
func correctConfig(root, meta string) error {
	shared, own := filepath.Join(meta, "config"), filepath.Join(meta, "config.worktree")
	if err := gitrun.Run(root, "config", "--file="+shared, "--replace-all", "core.bare", "false"); err != nil {
		return fmt.Errorf("git config core.bare: %w", err)
	}
	for _, err := range []error{
		gitrun.Quiet(root, "config", "--file="+shared, "--unset-all", "core.worktree"),
		gitrun.Quiet(root, "config", "--file="+own, "--unset-all", "core.worktree"),
		gitrun.Quiet(root, "config", "--file="+shared, "--unset-all", "extensions.refstorage"),
	} {
		// 5 is git's answer for a key that was not set, and for no such file.
		if code := gitrun.ExitCode(err); code != 0 && code != 5 {
			return fmt.Errorf("git config --unset-all: %w", err)
		}
	}
	return nil
}

// copyIfPresent copies one file, keeping its permissions. A file that is not
// there is one this repository does not use.
func copyIfPresent(from, to string) error {
	info, err := os.Stat(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, b, info.Mode().Perm())
}
