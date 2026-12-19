package treefp

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Rivil/dross/internal/gitrun"
)

// This file reads trees an earlier run recorded: what changed between two of
// them, what a file held in one, and whether one can still be read at all.
//
// Recorded ids come back out of committed files (tests.json, verify.toml), so
// each is checked to be a full object id before git is spawned: `HEAD`, an
// abbreviation and `--upload-pack=x` never reach an argv.

// ErrNotObjectID is returned, before any git call, for an id that is not a
// full lowercase object id.
var ErrNotObjectID = errors.New("treefp: not a full git object id")

// objectID is a full git object id: SHA-1 or SHA-256, lowercase hex.
var objectID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func checkIDs(ids ...string) error {
	for _, id := range ids {
		if !objectID.MatchString(id) {
			return fmt.Errorf("%w: %q", ErrNotObjectID, id)
		}
	}
	return nil
}

// PathStatus is how one path differs between two trees.
type PathStatus int

const (
	// Added: the path is in the second tree only.
	Added PathStatus = iota + 1
	// Modified: the path is in both and its content, mode or type differs.
	Modified
	// Deleted: the path is in the first tree only.
	Deleted
)

func (s PathStatus) String() string {
	switch s {
	case Added:
		return "added"
	case Modified:
		return "modified"
	case Deleted:
		return "deleted"
	}
	return "unknown"
}

// PathChange is one path that differs between two trees.
type PathChange struct {
	// Path is slash-separated and relative to the dross root. A path outside
	// it (a go.mod at the top of a monorepo) starts with "../", so a caller
	// still learns it changed.
	Path   string
	Status PathStatus
}

// Changed lists the paths whose entries differ from tree a to tree b, in git's
// order, relative to dir — the dross root. A rename is a delete and an add:
// pairing them is a similarity guess, and both halves matter to a reader that
// keeps results per path.
func Changed(dir, a, b string) ([]PathChange, error) {
	if err := checkIDs(a, b); err != nil {
		return nil, err
	}
	out, err := readGit(dir, "diff-tree", "-r", "--no-renames", "--name-status", "-z", "--end-of-options", a, b)
	if err != nil {
		return nil, err
	}
	//dross:taint-cleared git diff-tree --name-status -z prints status letters and NUL-separated repo-relative paths; each is kept as that status or path and nothing else of git's output is
	fields := splitNUL(out)
	if len(fields)%2 != 0 {
		return nil, errors.New("git diff-tree: a status without a path")
	}
	if len(fields) == 0 {
		return nil, nil
	}
	prefix, err := showPrefix(dir)
	if err != nil {
		return nil, err
	}
	var changes []PathChange
	for i := 0; i < len(fields); i += 2 {
		c := PathChange{}
		switch fields[i] {
		case "A":
			c.Status = Added
		case "D":
			c.Status = Deleted
		case "M", "T":
			c.Status = Modified
		default:
			return nil, fmt.Errorf("git diff-tree: unexpected status %q", fields[i])
		}
		if c.Path, err = underPrefix(prefix, fields[i+1]); err != nil {
			return nil, err
		}
		changes = append(changes, c)
	}
	return changes, nil
}

// showPrefix is dir's path below the top of the repository, "" at the top.
func showPrefix(dir string) (string, error) {
	out, err := readGit(dir, "rev-parse", "--show-prefix")
	if err != nil {
		return "", err
	}
	//dross:taint-cleared git rev-parse --show-prefix prints the one path of dir below the repository top
	return strings.TrimSuffix(strings.TrimSuffix(out, "\n"), "/"), nil
}

// underPrefix turns a path from the top of the repository into one from prefix.
func underPrefix(prefix, p string) (string, error) {
	if prefix == "" {
		return p, nil
	}
	rel, err := filepath.Rel(filepath.FromSlash(prefix), filepath.FromSlash(p))
	if err != nil {
		return "", fmt.Errorf("treefp: place %s under %s: %w", p, prefix, err)
	}
	return filepath.ToSlash(rel), nil
}

// Blob reads the file at path, relative to dir (the dross root), as tree holds
// it. ok is false with a nil error when tree has no file there; an error means
// git could not answer. The content of a file that is there is never nil, so
// an empty file and an absent one stay apart.
func Blob(dir, tree, path string) (content []byte, ok bool, err error) {
	if err := checkIDs(tree); err != nil {
		return nil, false, err
	}
	out, err := readGit(dir, "ls-tree", "-z", tree, "--", ":(literal)"+filepath.ToSlash(path))
	if err != nil {
		return nil, false, err
	}
	if out == "" {
		return nil, false, nil
	}
	// <mode> SP <type> SP <id> TAB <path> NUL
	meta, _, _ := strings.Cut(out, "\t")
	entry := strings.Fields(meta)
	if len(entry) != 3 {
		return nil, false, errors.New("git ls-tree: unreadable entry")
	}
	if entry[1] != "blob" {
		return nil, false, nil // a directory or a submodule is not a file
	}
	//dross:taint-cleared the third field of a git ls-tree entry is the object id, and checkIDs refuses anything else
	id := entry[2]
	if err := checkIDs(id); err != nil {
		return nil, false, err
	}
	body, err := readGit(dir, "cat-file", "blob", id)
	if err != nil {
		return nil, false, err
	}
	//dross:taint-cleared git cat-file blob prints one file's recorded bytes and none of git's own text; a caller holds repository source, as it would after reading the file from disk
	return append([]byte{}, body...), true, nil
}

// Ensure reports whether tree, measured at commit in dir (the dross root), can
// be read from this repository: every tree and blob it names.
//
// A measured tree is written loose and no ref holds it, so git's gc prunes it,
// and a clone never receives it. When the run measured exactly what commit
// holds, the same tree can be written again from the commit with measuredExempt
// taken out, and Ensure does that. Only an identical id counts: a run that
// measured uncommitted edits has no commit to come back from, and the tree that
// nearly matches is not the one measured.
//
// false with a nil error is the ordinary "gone from this clone". An error is a
// malformed id, or a git that did not run to an answer.
func Ensure(dir, tree, commit string) (bool, error) {
	if err := checkIDs(tree); err != nil {
		return false, err
	}
	if commit != "" {
		if err := checkIDs(commit); err != nil {
			return false, err
		}
	}
	ok, err := complete(dir, tree)
	if ok || err != nil {
		return ok, err
	}
	if commit == "" {
		return false, nil
	}
	s, err := open(dir)
	if err != nil {
		return false, err
	}
	defer s.close()
	if _, err := s.git(s.dir, "read-tree", commit+"^{commit}"); gone(err) {
		return false, nil // the commit is not in this clone
	} else if err != nil {
		return false, err
	}
	rebuilt, err := s.measuredTree()
	if err != nil {
		return false, err
	}
	if rebuilt != tree {
		return false, nil
	}
	return complete(dir, tree)
}

// complete reports whether every object tree reaches is in the repository. The
// walk matters: gc prunes object by object, so a tree whose top survives can
// still be missing a file.
func complete(dir, tree string) (bool, error) {
	_, err := readGit(dir, "rev-list", "--objects", "--quiet", "--end-of-options", tree)
	if gone(err) {
		return false, nil
	}
	return err == nil, err
}

// gone reports whether err is git running and refusing — its answer for an
// object it does not have. A git that never ran, or was killed at Timeout, has
// no exit status and said nothing about the object.
func gone(err error) bool { return gitrun.ExitCode(err) > 0 }

// measuredTree writes the tree MeasuredTree would have recorded on a clean
// checkout of the commit the scratch index holds.
func (s *scratch) measuredTree() (string, error) {
	// -f: the commit is an old one, and without it git refuses to drop an entry
	// that matches neither HEAD nor the work tree. --cached keeps it off the
	// files themselves.
	args := []string{"rm", "-r", "-f", "--cached", "-q", "--ignore-unmatch", "--"}
	for _, p := range measuredExempt {
		args = append(args, ":(literal)"+p)
	}
	if _, err := s.git(s.dir, args...); err != nil {
		return "", err
	}
	return s.writeTree()
}

// readGit runs one read in dir against the repository's own index and objects.
func readGit(dir string, args ...string) (string, error) {
	out, err := gitrun.RawWith(gitrun.Options{Timeout: Timeout}, dir, args...)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}
