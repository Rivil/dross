package treefp

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/gitrun"
)

// dropLoose deletes one loose object, as a gc prune would.
func dropLoose(t *testing.T, dir, id string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, ".git", "objects", id[:2], id[2:])); err != nil {
		t.Fatal(err)
	}
}

func mustEnsure(t *testing.T, dir, tree, commit string, want bool) {
	t.Helper()
	got, err := Ensure(dir, tree, commit)
	if err != nil || got != want {
		t.Fatalf("Ensure(%s, %q) = %v, %v; want %v", tree, commit, got, err, want)
	}
}

// TestChangedStatuses: each path comes back with how it differs, and a rename
// is never paired into one entry.
func TestChangedStatuses(t *testing.T) {
	dir := repo(t)
	body := "package moved\n\n" + strings.Repeat("// the same long body on both sides\n", 20)
	write(t, dir, "old_name.go", body)
	// diff.renames must not be able to turn pairing back on.
	git(t, dir, "config", "diff.renames", "copies")
	before := mustMeasured(t, dir).Tree

	write(t, dir, "a.go", "package a // edited\n")
	write(t, dir, "sp ace\tü.go", "package n\n")
	for _, p := range []string{"b.go", "old_name.go"} {
		if err := os.Remove(filepath.Join(dir, p)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, dir, "new_name.go", body)
	after := mustMeasured(t, dir).Tree

	got, err := Changed(dir, before, after)
	if err != nil {
		t.Fatal(err)
	}
	want := []PathChange{
		{"a.go", Modified}, {"b.go", Deleted}, {"new_name.go", Added},
		{"old_name.go", Deleted}, {"sp ace\tü.go", Added},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Changed = %v\nwant %v", got, want)
	}
	if got, err := Changed(dir, after, after); err != nil || len(got) != 0 {
		t.Errorf("equal trees: Changed = %v, %v; want nothing", got, err)
	}
}

// TestChangedFromSubdirectory: with the dross root below the repository top,
// paths are the root's own, and a change above it is still reported.
func TestChangedFromSubdirectory(t *testing.T) {
	top := initRepo(t)
	write(t, top, "sub/a.go", "package a\n")
	write(t, top, "sub/pkg/c.go", "package c\n")
	write(t, top, "go.mod", "module m\n")
	git(t, top, "add", "-A")
	git(t, top, "commit", "-q", "-m", "init")
	root := filepath.Join(top, "sub")
	before := mustMeasured(t, root).Tree
	write(t, top, "sub/a.go", "package a // edited\n")
	write(t, top, "sub/pkg/c.go", "package c // edited\n")
	write(t, top, "go.mod", "module m // edited\n")
	after := mustMeasured(t, root).Tree

	got, err := Changed(root, before, after)
	if err != nil {
		t.Fatal(err)
	}
	want := []PathChange{{"../go.mod", Modified}, {"a.go", Modified}, {"pkg/c.go", Modified}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Changed = %v, want %v", got, want)
	}

	// Blob takes the same paths back.
	for path, want := range map[string]string{"a.go": "package a\n", "pkg/c.go": "package c\n", "../go.mod": "module m\n"} {
		body, ok, err := Blob(root, before, path)
		if err != nil || !ok || string(body) != want {
			t.Errorf("Blob(%s) = %q, %v, %v; want %q", path, body, ok, err, want)
		}
	}
	if _, ok, err := Blob(root, before, "sub/a.go"); ok || err != nil {
		t.Errorf("the repository-top path resolved under the dross root: %v, %v", ok, err)
	}
}

// TestEnsure: a tree is readable when it is here, or when its commit can write
// the identical one again — and only then.
func TestEnsure(t *testing.T) {
	dir := measuredRepo(t)
	clean := mustMeasured(t, dir)
	mustEnsure(t, dir, clean.Tree, clean.Commit, true)
	mustEnsure(t, dir, clean.Tree, "", true)

	// Move on: later commits change the exempt files too, so dropping them
	// from the old commit's index matches neither HEAD nor the work tree.
	write(t, dir, ".dross/state.json", "{\"v\":2}\n")
	write(t, dir, "ARCHITECTURE.md", "# arch, later\n")
	write(t, dir, "a.go", "package a // later\n")
	git(t, dir, "commit", "-q", "-am", "later")
	write(t, dir, ".dross/state.json", "{\"v\":3}\n")
	write(t, dir, "b.go", "package b // uncommitted\n")
	dirty := mustMeasured(t, dir)
	before := indexState(t, dir)

	dropLoose(t, dir, clean.Tree)
	mustEnsure(t, dir, clean.Tree, "", false)
	mustEnsure(t, dir, clean.Tree, dirty.Commit, false) // another commit's tree is not it
	mustEnsure(t, dir, clean.Tree, strings.Repeat("a", 40), false)
	mustEnsure(t, dir, clean.Tree, clean.Commit, true)
	if body, ok, err := Blob(dir, clean.Tree, "a.go"); err != nil || !ok || strings.Contains(string(body), "later") {
		t.Errorf("after the rebuild Blob = %q, %v, %v; want the measured content", body, ok, err)
	}

	// A run that measured uncommitted edits cannot come back from its commit,
	// however close that commit's tree is.
	dropLoose(t, dir, dirty.Tree)
	mustEnsure(t, dir, dirty.Tree, dirty.Commit, false)
	if _, _, err := Blob(dir, dirty.Tree, "a.go"); err == nil {
		t.Error("a pruned tree still answered a Blob read")
	}

	if after := indexState(t, dir); after != before {
		t.Error("Ensure changed the real index")
	}

	clone := filepath.Join(t.TempDir(), "clone")
	git(t, dir, "clone", "-q", "--no-local", dir, clone)
	if ok, _ := complete(clone, clean.Tree); ok {
		t.Fatal("the clone already holds the measured tree; the rebuild is not exercised")
	}
	mustEnsure(t, clone, clean.Tree, clean.Commit, true)
	mustEnsure(t, clone, dirty.Tree, dirty.Commit, false)
}

// TestEnsureNeedsEveryObject: gc prunes object by object. A tree whose top
// survives but which lost a file's blob is gone.
func TestEnsureNeedsEveryObject(t *testing.T) {
	dir := measuredRepo(t)
	write(t, dir, "a.go", "package a // only this run saw it\n")
	m := mustMeasured(t, dir)
	mustEnsure(t, dir, m.Tree, m.Commit, true)
	dropLoose(t, dir, strings.TrimSpace(git(t, dir, "rev-parse", m.Tree+":a.go")))
	mustEnsure(t, dir, m.Tree, m.Commit, false)
}

// TestEnsureRebuildFailureIsNotGone: a commit that is here but whose tree could
// not be written again is an error. "gone from this clone" would be a wrong
// reason for a full disk or a read-only store.
func TestEnsureRebuildFailureIsNotGone(t *testing.T) {
	dir := measuredRepo(t)
	m := mustMeasured(t, dir)
	dropLoose(t, dir, m.Tree)
	objects := filepath.Join(dir, ".git", "objects")
	var dirs []string
	if err := filepath.WalkDir(objects, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, d := range dirs {
			os.Chmod(d, 0o755)
		}
	})
	if probe, err := os.CreateTemp(objects, "probe"); err == nil {
		probe.Close()
		os.Remove(probe.Name())
		t.Skip("directory modes do not bind this user (root)")
	}
	if ok, err := Ensure(dir, m.Tree, m.Commit); ok || err == nil {
		t.Errorf("Ensure with an unwritable object store = %v, %v; want an error", ok, err)
	}
}

// TestHistoryRefusesNonIDs: an id out of a committed file that is not a full
// object id never reaches git.
func TestHistoryRefusesNonIDs(t *testing.T) {
	dir := repo(t)
	good := mustMeasured(t, dir).Tree
	calls := 0
	gitrun.ArgvRecorder = func([]string) { calls++ }
	t.Cleanup(func() { gitrun.ArgvRecorder = nil })
	for _, bad := range []string{"", "HEAD", "--upload-pack=x", good[:39], strings.ToUpper(good[:39]) + "A", good + "\n"} {
		_, errA := Changed(dir, bad, good)
		_, errB := Changed(dir, good, bad)
		_, _, errC := Blob(dir, bad, "a.go")
		_, errD := Ensure(dir, bad, "")
		for i, err := range []error{errA, errB, errC, errD} {
			if !errors.Is(err, ErrNotObjectID) {
				t.Errorf("id %q, call %d: err = %v, want ErrNotObjectID", bad, i, err)
			}
		}
		if bad == "" {
			continue // no commit recorded is a legal Ensure
		}
		if _, err := Ensure(dir, good, bad); !errors.Is(err, ErrNotObjectID) {
			t.Errorf("commit %q: err = %v, want ErrNotObjectID", bad, err)
		}
	}
	if calls != 0 {
		t.Errorf("git was called %d times for malformed ids", calls)
	}
}

// TestBlob: an empty file, an absent one, a directory, a name with glob and
// magic characters, and a git that cannot answer are all told apart.
func TestBlob(t *testing.T) {
	dir := repo(t)
	write(t, dir, "empty.txt", "")
	write(t, dir, "x/[a]*.txt", "globby\n")
	write(t, dir, ":(top)b", "magic\n")
	write(t, dir, "trail.txt", "\n two \n\n")
	tree := mustMeasured(t, dir).Tree
	write(t, dir, "a.go", "package a // later\n")

	for path, want := range map[string]string{
		"a.go": "package a\n", "empty.txt": "", "x/[a]*.txt": "globby\n", ":(top)b": "magic\n", "trail.txt": "\n two \n\n",
	} {
		body, ok, err := Blob(dir, tree, path)
		if err != nil || !ok || body == nil || string(body) != want {
			t.Errorf("Blob(%s) = %q, %v, %v; want %q", path, body, ok, err, want)
		}
	}
	for _, path := range []string{"nope.go", "x", "x/[a]?.txt", "*.go"} {
		if body, ok, err := Blob(dir, tree, path); err != nil || ok || body != nil {
			t.Errorf("Blob(%s) = %q, %v, %v; want absent and no error", path, body, ok, err)
		}
	}
	if _, ok, err := Blob(dir, strings.Repeat("b", 40), "a.go"); err == nil || ok {
		t.Errorf("a tree git does not have: ok %v, err %v; want an error", ok, err)
	}
	if _, ok, err := Blob(t.TempDir(), tree, "a.go"); err == nil || ok {
		t.Errorf("outside a repository: ok %v, err %v; want an error", ok, err)
	}
}

// TestHistoryGitNotRunning: a git that never answered is an error, not "gone".
func TestHistoryGitNotRunning(t *testing.T) {
	dir := repo(t)
	m := mustMeasured(t, dir)
	prev := Timeout
	Timeout = time.Nanosecond
	t.Cleanup(func() { Timeout = prev })
	if ok, err := Ensure(dir, m.Tree, m.Commit); err == nil || ok {
		t.Errorf("Ensure with git timing out = %v, %v; want an error", ok, err)
	}
	if _, err := Changed(dir, m.Tree, m.Tree); err == nil {
		t.Error("Changed with git timing out returned no error")
	}
}
