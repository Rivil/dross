package mutationtiming

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/gitrun"
)

func storeGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{"-c", "user.email=t@example.com", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)
	if err := gitrun.Run(dir, full...); err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
}

// storeRepo is a git repo with one commit holding .gitignore (which does NOT
// cover the store) and a .dross/ dir.
func storeRepo(t *testing.T, gitignore string) string {
	t.Helper()
	dir := t.TempDir()
	storeGit(t, dir, "init", "-q")
	writeFile(t, filepath.Join(dir, ".gitignore"), gitignore)
	writeFile(t, filepath.Join(dir, ".dross", "state.json"), "{}\n")
	storeGit(t, dir, "add", "-A")
	storeGit(t, dir, "commit", "-q", "-m", "init")
	return dir
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readBytes(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return b
}

func sum(b []byte) [32]byte { return sha256.Sum256(b) }

func pkgSample(run string, day int) Sample {
	return Sample{Run: run, At: at(day), ElapsedSec: 120, Mutants: 240, Workers: 8}
}

func mustRecord(t *testing.T, root, host string, samples map[string]Sample) {
	t.Helper()
	if note := RecordPackages(root, host, samples); note != "" {
		t.Fatalf("RecordPackages: %s", note)
	}
}

func TestStoreDedupesOnRun(t *testing.T) {
	root := storeRepo(t, "")
	two := map[string]Sample{"./a": pkgSample("r-1", 1), "./b": pkgSample("r-1", 1)}
	mustRecord(t, root, "helicon", two)
	mustRecord(t, root, "helicon", two)
	h, c := Load(root)
	if c != OK {
		t.Fatalf("condition %s", c)
	}
	for _, p := range []string{"./a", "./b"} {
		if n := len(h["helicon"].Packages[p]); n != 1 {
			t.Errorf("%s: %d samples after recording r-1 twice, want 1", p, n)
		}
	}
	mustRecord(t, root, "helicon", map[string]Sample{"./a": pkgSample("r-2", 2), "./b": pkgSample("r-2", 2)})
	h, _ = Load(root)
	for _, p := range []string{"./a", "./b"} {
		if n := len(h["helicon"].Packages[p]); n != 2 {
			t.Errorf("%s: %d samples after r-2, want 2", p, n)
		}
	}
}

func TestStoreDedupSurvivesReload(t *testing.T) {
	root := storeRepo(t, "")
	mustRecord(t, root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)})
	// A fresh process: nothing in memory, only the file.
	if h, _ := Load(root); len(h["helicon"].Packages["./a"]) != 1 {
		t.Fatal("r-1 not on disk")
	}
	mustRecord(t, root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)})
	if h, _ := Load(root); len(h["helicon"].Packages["./a"]) != 1 {
		t.Errorf("r-1 recorded twice across a reload: %d samples", len(h["helicon"].Packages["./a"]))
	}
	leg := LegSample{Run: "r-1", At: at(1), WallSec: 2700}
	for i := 0; i < 2; i++ {
		if note := RecordLeg(root, "helicon", "stryker:web", leg); note != "" {
			t.Fatal(note)
		}
	}
	if h, _ := Load(root); len(h["helicon"].Legs["stryker:web"]) != 1 {
		t.Errorf("leg r-1 recorded twice: %d", len(h["helicon"].Legs["stryker:web"]))
	}
}

func TestStoreKeepsTwentyNewest(t *testing.T) {
	root := storeRepo(t, "")
	for i := 0; i < 25; i++ {
		run := "r-" + string(rune('a'+i))
		mustRecord(t, root, "helicon", map[string]Sample{"./a": pkgSample(run, 100-i)}) // recorded newest-first
		if note := RecordLeg(root, "helicon", "stryker:web", LegSample{Run: run, At: at(100 - i), WallSec: 60}); note != "" {
			t.Fatal(note)
		}
	}
	h, _ := Load(root)
	for name, ats := range map[string][]time.Time{
		"package": func() (o []time.Time) {
			for _, s := range h["helicon"].Packages["./a"] {
				o = append(o, s.At)
			}
			return
		}(),
		"leg": func() (o []time.Time) {
			for _, s := range h["helicon"].Legs["stryker:web"] {
				o = append(o, s.At)
			}
			return
		}(),
	} {
		if len(ats) != 20 {
			t.Fatalf("%s: %d samples kept, want 20", name, len(ats))
		}
		for _, a := range ats {
			if a.Before(at(81)) {
				t.Errorf("%s: kept %v, older than the 20 newest (days 81..100)", name, a)
			}
		}
	}
}

func TestStoreCorruptResetsOnNextRecord(t *testing.T) {
	root := storeRepo(t, "")
	writeFile(t, storePath(root), `{"version":1,"hosts":{"helicon":{"packages":{"./a":[{"run":"r-1",`)
	h, c := Load(root)
	if c != Corrupt || len(h) != 0 {
		t.Fatalf("truncated file → %s with %d hosts, want corrupt and empty", c, len(h))
	}
	if c.Note() == "" || strings.Contains(c.Note(), "\n") {
		t.Errorf("corrupt note %q is not one line", c.Note())
	}
	mustRecord(t, root, "helicon", map[string]Sample{"./a": pkgSample("r-2", 2)})
	if h, c := Load(root); c != OK || len(h["helicon"].Packages["./a"]) != 1 {
		t.Errorf("after the reset: %s, %v", c, h)
	}
	// A pre-versioned (version 0) document is not this schema either.
	writeFile(t, storePath(root), `{"hosts":{}}`)
	if _, c := Load(root); c != Corrupt {
		t.Errorf("version 0 → %s, want corrupt", c)
	}
}

func TestStoreRefusesNewerVersion(t *testing.T) {
	root := storeRepo(t, "")
	body := `{"version":2,"hosts":{"helicon":{"packages":{}}}}`
	writeFile(t, storePath(root), body)
	if _, c := Load(root); c != Newer {
		t.Fatalf("condition %s, want newer", c)
	}
	before := sum(readBytes(t, storePath(root)))
	if note := RecordPackages(root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)}); note != Newer.Note() {
		t.Errorf("note = %q, want the newer refusal", note)
	}
	if sum(readBytes(t, storePath(root))) != before {
		t.Error("a newer-version store was overwritten")
	}
	if note := RecordLeg(root, "helicon", "stryker:web", LegSample{Run: "r-1", At: at(1), WallSec: 60}); note == "" {
		t.Error("RecordLeg wrote over a newer store")
	}
}

func TestStoreTrackedIsReadNotWritten(t *testing.T) {
	root := storeRepo(t, "")
	mustRecord(t, root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)})
	storeGit(t, root, "add", "-f", File)
	storeGit(t, root, "commit", "-q", "-m", "track it")
	exclude := filepath.Join(root, ".git", "info", "exclude")
	beforeStore, beforeExclude := sum(readBytes(t, storePath(root))), sum(readBytes(t, exclude))

	h, c := Load(root)
	if c != Tracked || len(h["helicon"].Packages["./a"]) != 1 {
		t.Fatalf("tracked load = %s, %v; want tracked with the history read", c, h)
	}
	for i := 0; i < 3; i++ {
		if note := RecordPackages(root, "helicon", map[string]Sample{"./a": pkgSample("r-9", 9)}); note != Tracked.Note() {
			t.Fatalf("note = %q, want the tracked refusal", note)
		}
	}
	if sum(readBytes(t, storePath(root))) != beforeStore {
		t.Error("a tracked store was written")
	}
	if sum(readBytes(t, exclude)) != beforeExclude {
		t.Error("info/exclude changed for a store that was refused")
	}
}

func TestStoreAbsentIsEmpty(t *testing.T) {
	h, c := Load(t.TempDir())
	if c != Absent || len(h) != 0 || c.Note() != "" || OK.Note() != "" {
		t.Errorf("absent store → %s, %v, %q", c, h, c.Note())
	}
}

func TestStoreUnreadable(t *testing.T) {
	root := storeRepo(t, "")
	if err := os.MkdirAll(storePath(root), 0o755); err != nil { // the path is a directory
		t.Fatal(err)
	}
	if _, c := Load(root); c != Unreadable || c.Note() == "" {
		t.Fatalf("condition %s", c)
	}
	if note := RecordPackages(root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)}); note == "" {
		t.Error("recorded over a directory")
	}
}

func TestStoreWriteFailureKeepsOriginal(t *testing.T) {
	root := storeRepo(t, "")
	mustRecord(t, root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)})
	orig := readBytes(t, storePath(root))

	prev := writeTemp
	writeTemp = func(*os.File, []byte) error { return errors.New("disk full") }
	t.Cleanup(func() { writeTemp = prev })

	note := RecordPackages(root, "helicon", map[string]Sample{"./a": pkgSample("r-2", 2)})
	if !strings.Contains(note, "disk full") || strings.Contains(note, "\n") {
		t.Errorf("note = %q, want one line naming the failure", note)
	}
	if !bytes.Equal(readBytes(t, storePath(root)), orig) {
		t.Error("original bytes changed by a failed write")
	}
	tmps, _ := filepath.Glob(filepath.Join(root, ".dross", "*.tmp"))
	if len(tmps) != 0 {
		t.Errorf("temp files left behind: %v", tmps)
	}
}

func TestStoreHostsAndLegKeysStayApart(t *testing.T) {
	root := storeRepo(t, "")
	mustRecord(t, root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)})
	mustRecord(t, root, "local", map[string]Sample{"./a": {Run: "r-2", At: at(2), ElapsedSec: 60, Mutants: 10}})
	if note := RecordLeg(root, "helicon", "stryker:web", LegSample{Run: "r-1", At: at(1), WallSec: 2700}); note != "" {
		t.Fatal(note)
	}
	h, _ := Load(root)
	if got := h["helicon"].Packages["./a"]; len(got) != 1 || got[0].Run != "r-1" || got[0].Workers != 8 || !got[0].At.Equal(at(1)) {
		t.Errorf("helicon round trip = %+v", got)
	}
	if got := h["local"].Packages["./a"]; len(got) != 1 || got[0].Run != "r-2" {
		t.Errorf("local bled or lost: %+v", got)
	}
	if e := EstimateLeg("helicon", "stryker:web", h); !e.HasETA || e.ETAMinutes != 45 {
		t.Errorf("stryker:web leg = %+v, want ~45", e)
	}
	for _, key := range []string{"stryker:.", "stryker-net:web"} {
		if e := EstimateLeg("helicon", key, h); e.HasETA {
			t.Errorf("%s borrowed stryker:web's history: %+v", key, e)
		}
	}
	if e := EstimateLeg("local", "stryker:web", h); e.HasETA {
		t.Errorf("local borrowed helicon's leg: %+v", e)
	}
}

func TestStoreAddsItselfToInfoExclude(t *testing.T) {
	root := storeRepo(t, "other/\n")
	gi := filepath.Join(root, ".gitignore")
	giBefore := readBytes(t, gi)
	exclude := filepath.Join(root, ".git", "info", "exclude")

	mustRecord(t, root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)})
	if !strings.Contains(string(readBytes(t, exclude)), File+"\n") {
		t.Fatalf("info/exclude lacks the store:\n%s", readBytes(t, exclude))
	}
	if err := gitrun.Quiet(root, "check-ignore", "-q", "--", File); err != nil {
		t.Errorf("git check-ignore after the first Record: %v", err)
	}
	if out, err := gitrun.Raw(root, "status", "--porcelain"); err != nil || out != "" {
		t.Errorf("git status --porcelain = %q, %v; want clean", out, err)
	}
	if !bytes.Equal(readBytes(t, gi), giBefore) {
		t.Error(".gitignore (a tracked file) changed")
	}

	excludeAfter := readBytes(t, exclude)
	mustRecord(t, root, "helicon", map[string]Sample{"./a": pkgSample("r-2", 2)})
	if !bytes.Equal(readBytes(t, exclude), excludeAfter) {
		t.Errorf("second Record rewrote info/exclude:\n%s", readBytes(t, exclude))
	}
}

func TestStoreAlreadyIgnoredWritesNoExclude(t *testing.T) {
	root := storeRepo(t, File+"\n")
	exclude := filepath.Join(root, ".git", "info", "exclude")
	before := readBytes(t, exclude)
	mustRecord(t, root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)})
	if !bytes.Equal(readBytes(t, exclude), before) {
		t.Error("info/exclude written though .gitignore already covers the store")
	}
}

func TestStoreExcludeInLinkedWorktree(t *testing.T) {
	root := storeRepo(t, "")
	wt := filepath.Join(t.TempDir(), "wt")
	storeGit(t, root, "worktree", "add", "-q", wt)

	mustRecord(t, wt, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)})
	if err := gitrun.Quiet(wt, "check-ignore", "-q", "--", File); err != nil {
		t.Fatalf("store not ignored in the linked worktree: %v", err)
	}
	if out, _ := gitrun.Raw(wt, "status", "--porcelain"); out != "" {
		t.Errorf("worktree status = %q, want clean", out)
	}
	want, err := excludePath(wt)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readBytes(t, want)), File) {
		t.Errorf("the exclude git reads (%s) lacks the store", want)
	}
	if _, err := os.Stat(filepath.Join(wt, ".git", "info", "exclude")); err == nil {
		t.Error("wrote a literal <worktree>/.git/info/exclude — .git is a file there")
	}
}

func TestStoreUnprovableIgnoreWritesNothing(t *testing.T) {
	t.Run("check-ignore errors", func(t *testing.T) {
		root := storeRepo(t, "")
		prev := checkIgnore
		checkIgnore = func(string, string) int { return 128 }
		t.Cleanup(func() { checkIgnore = prev })
		note := RecordPackages(root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)})
		if note == "" || strings.Contains(note, "\n") || !strings.Contains(note, "128") {
			t.Errorf("note = %q, want one line naming exit 128", note)
		}
		if _, err := os.Stat(storePath(root)); !errors.Is(err, os.ErrNotExist) {
			t.Error("store written without proof it is ignored")
		}
	})
	t.Run("exclude unwritable", func(t *testing.T) {
		// A directory where the exclude file goes. Pointed at through the
		// seam, not by replacing .git/info/exclude: git check-ignore exits 128
		// on a directory there, so record would refuse before appendLine.
		root := storeRepo(t, "")
		dir := filepath.Join(t.TempDir(), "exclude")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		_, readErr := os.ReadFile(dir)
		if readErr == nil {
			t.Fatal("reading a directory succeeded; the case cannot fail appendLine")
		}
		prev := excludePath
		excludePath = func(string) (string, error) { return dir, nil }
		t.Cleanup(func() { excludePath = prev })

		note := RecordLeg(root, "helicon", "stryker:web", LegSample{Run: "r-1", At: at(1), WallSec: 60})
		want := "timings not recorded: cannot add " + File + " to git's info/exclude: " + unwrapPath(readErr).Error()
		if note != want {
			t.Errorf("note = %q, want %q", note, want)
		}
		if _, err := os.Stat(storePath(root)); !errors.Is(err, os.ErrNotExist) {
			t.Error("store written un-ignored")
		}
	})
	t.Run("exclude path unknown", func(t *testing.T) {
		// The real lookup, run where git cannot start: its error is the note.
		root := storeRepo(t, "")
		gone := filepath.Join(t.TempDir(), "gone")
		prev := excludePath
		excludePath = func(string) (string, error) { return prev(gone) }
		t.Cleanup(func() { excludePath = prev })

		note := RecordLeg(root, "helicon", "stryker:web", LegSample{Run: "r-1", At: at(1), WallSec: 60})
		if !strings.HasPrefix(note, "timings not recorded: cannot locate git's info/exclude") || strings.Contains(note, "\n") {
			t.Errorf("note = %q, want one line naming the failed lookup", note)
		}
		if _, err := os.Stat(storePath(root)); !errors.Is(err, os.ErrNotExist) {
			t.Error("store written un-ignored")
		}
	})
	t.Run("gitignore re-includes it", func(t *testing.T) {
		root := storeRepo(t, "!"+File+"\n")
		note := RecordPackages(root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)})
		if !strings.Contains(note, "still not ignored") {
			t.Errorf("note = %q", note)
		}
		if _, err := os.Stat(storePath(root)); !errors.Is(err, os.ErrNotExist) {
			t.Error("store written un-ignored")
		}
	})
}

func TestStoreUnmarshalableSampleWritesNothing(t *testing.T) {
	root := storeRepo(t, "")
	_, merr := json.Marshal(math.NaN())
	if merr == nil {
		t.Fatal("json marshalled NaN; the case cannot fail the encode")
	}
	note := RecordLeg(root, "helicon", "stryker:web", LegSample{Run: "r-1", At: at(1), WallSec: math.NaN()})
	if want := "timings not recorded: " + merr.Error(); note != want {
		t.Errorf("note = %q, want %q", note, want)
	}
	if _, err := os.Stat(storePath(root)); !errors.Is(err, os.ErrNotExist) {
		t.Error("store written from a history that would not encode")
	}
}

func TestStoreOutsideGitSkipsIgnoreCheck(t *testing.T) {
	root := t.TempDir()
	mustRecord(t, root, "local", map[string]Sample{"./a": pkgSample("r-1", 1)})
	if h, c := Load(root); c != OK || len(h["local"].Packages["./a"]) != 1 {
		t.Errorf("outside git: %s, %v", c, h)
	}
}

func TestAppendLineAddsMissingNewline(t *testing.T) {
	p := filepath.Join(t.TempDir(), "info", "exclude")
	writeFile(t, p, "# comment")
	if err := appendLine(p, File); err != nil {
		t.Fatal(err)
	}
	if got := string(readBytes(t, p)); got != "# comment\n"+File+"\n" {
		t.Errorf("exclude = %q", got)
	}
}

func TestStoreRefusesWhenGitCannotReadTheCheckout(t *testing.T) {
	// A .git that git cannot read — the shape a safe.directory refusal or a
	// broken checkout takes. It is a repo, so the store must not be written as
	// though it were outside one.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	note := RecordPackages(root, "helicon", map[string]Sample{"./a": pkgSample("r-1", 1)})
	if !strings.Contains(note, "cannot tell whether git tracks") {
		t.Errorf("note = %q, want the tracked-unknown refusal", note)
	}
	if _, err := os.Stat(storePath(root)); !errors.Is(err, os.ErrNotExist) {
		t.Error("store written in a checkout git could not read")
	}
	if note := ensureIgnored(root); !strings.Contains(note, "cannot be proved ignored") {
		t.Errorf("ensureIgnored = %q, want a refusal, not a skip", note)
	}
	// Reading still degrades quietly.
	if _, c := Load(root); c != Absent {
		t.Errorf("Load = %s, want absent", c)
	}
}

func TestInGitFindsAncestorCheckout(t *testing.T) {
	root := storeRepo(t, "")
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if !inGit(sub) {
		t.Error("a subdirectory of a checkout is not in git")
	}
	if inGit(t.TempDir()) {
		t.Error("a bare temp dir is in git")
	}
}
