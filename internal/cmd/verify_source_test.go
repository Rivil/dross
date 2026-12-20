package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/treefp"
	"github.com/Rivil/dross/internal/verify"
)

// workTreeReads is the part of verify's output that says survivors were looked
// up in the work tree.
const workTreeReads = "from the work tree"

// stubReportOf makes the fetch deliver a report of mutants in a.go.
func stubReportOf(t *testing.T, mutants ...string) {
	t.Helper()
	orig := detachFetchReports
	t.Cleanup(func() { detachFetchReports = orig })
	detachFetchReports = func(_ remote.Target, localRoot string, steps []mutation.PackageStep) error {
		for _, s := range steps {
			p := filepath.Join(localRoot, s.ReportRel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte(gremlinsReportWith("a.go", mutants...)), 0o644); err != nil {
				return err
			}
		}
		return nil
	}
}

// keyNow is the key of a line of the work tree as it is now.
func keyNow(t *testing.T, dir, file string, line int, op string) string {
	t.Helper()
	res, err := survivor.ResolveAt(dir, file, line, op)
	if err != nil {
		t.Fatal(err)
	}
	return res.Key
}

// onlySurvivor is the one survivor of the recorded run's one leg.
func onlySurvivor(t *testing.T, dir, phaseID string) mutation.Mutant {
	t.Helper()
	_, leg := recordedLeg(t, dir, phaseID)
	if leg.Mutation == nil || len(leg.Mutation.Surviving) != 1 {
		t.Fatalf("want one recorded survivor, got %+v", leg.Mutation)
	}
	return leg.Mutation.Surviving[0]
}

// TestCollectKeepsIdentityAcrossAnEdit: ten lines go in above the survivor
// between dispatch and collect, so its line number holds other code by then,
// and that code has an accepted survivor of its own.
func TestCollectKeepsIdentityAcrossAnEdit(t *testing.T) {
	const id, op = "collectmoved", "CONDITIONALS_BOUNDARY"
	dir := detachTreeRepo(t, id)
	(&detachRecorder{}).install(t)
	want := keyNow(t, dir, "a.go", 3, op)
	dispatchAndRecord(t, dir, id)

	inserted := strings.Repeat("func init() { println(2 > 1) }\n", 10)
	writeScopeFile(t, dir, "a.go", "package x\n\n"+inserted+"func A() bool { return 1 > 0 }\n")
	if err := runCmd(t, Survivor(), "accept", "a.go:3", "--op", op, "--reason", "start-up print"); err != nil {
		t.Fatal(err)
	}
	if keyNow(t, dir, "a.go", 3, op) == want {
		t.Fatal("the edit left the same code at a.go:3, so the case tests nothing")
	}
	stubFinishedRun(t)
	stubReportOf(t, mutantJSON(3, op, "LIVED"))
	out := collectCapturing(t, id)

	got := onlySurvivor(t, dir, id)
	if got.Key != want {
		t.Errorf("key = %q (%s), want %q, the one it had before the edit", got.Key, got.Note, want)
	}
	if got.Lifecycle != verify.LifecycleInDiff {
		t.Errorf("lifecycle = %q, want %q: the acceptance is for the code now at that line", got.Lifecycle, verify.LifecycleInDiff)
	}
	if strings.Contains(out, workTreeReads) {
		t.Errorf("the output says the work tree was read:\n%s", out)
	}
}

// TestCollectFiltersByTheMeasuredSource: whether a mutant could be killed at all
// is a fact about the code that was mutated. Code that became a const since
// keeps its survivor, and a const that became code still loses its own.
func TestCollectFiltersByTheMeasuredSource(t *testing.T) {
	const (
		code     = "package x\n\nfunc A() int { return 1 + 2 }\n"
		constant = "package x\n\nconst A = 1 + 2\n"
	)
	for _, tc := range []struct {
		name, id, dispatched, collected string
		want                            int
	}{
		{"code, then a const", "codetoconst", code, constant, 1},
		{"a const, then code", "consttocode", constant, code, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := detachTreeRepo(t, tc.id)
			(&detachRecorder{}).install(t)
			writeScopeFile(t, dir, "a.go", tc.dispatched)
			dispatchAndRecord(t, dir, tc.id)
			writeScopeFile(t, dir, "a.go", tc.collected)
			stubFinishedRun(t)
			stubReportOf(t, mutantJSON(3, "CONDITIONALS_NEGATION", "KILLED"), mutantJSON(3, "ARITHMETIC_BASE", "LIVED"))
			collectCapturing(t, tc.id)

			_, leg := recordedLeg(t, dir, tc.id)
			if leg.Mutation == nil || len(leg.Mutation.Surviving) != tc.want || leg.Mutation.Survived != tc.want {
				t.Errorf("recorded %+v, want %d survivor(s)", leg.Mutation, tc.want)
			}
		})
	}
}

// TestCollectIdentifiesADeletedFile: the file is gone by collect, and its
// survivor still has the key it had when it was measured.
func TestCollectIdentifiesADeletedFile(t *testing.T) {
	const id, op = "collectdeleted", "CONDITIONALS_BOUNDARY"
	dir := detachTreeRepo(t, id)
	(&detachRecorder{}).install(t)
	// Another file of the package in scope, so the package is still collected.
	writeScopeFile(t, dir, "b.go", "package x\n\nfunc B() bool { return 3 > 2 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits b.go")
	want := keyNow(t, dir, "a.go", 3, op)
	dispatchAndRecord(t, dir, id)
	if err := os.Remove(filepath.Join(dir, "a.go")); err != nil {
		t.Fatal(err)
	}
	stubFinishedRun(t)
	stubReportOf(t, mutantJSON(3, op, "LIVED"))
	collectCapturing(t, id)

	got := onlySurvivor(t, dir, id)
	if got.Key != want || got.Lifecycle != verify.LifecycleInDiff {
		t.Errorf("survivor of the deleted file: key %q, %s (%s); want %q, %s", got.Key, got.Lifecycle, got.Note, want, verify.LifecycleInDiff)
	}
}

// TestCollectWithoutAMeasuredTree: a run whose record names no tree, or one no
// longer here, is collected against the work tree, filter included, and says so.
func TestCollectWithoutAMeasuredTree(t *testing.T) {
	const op = "CONDITIONALS_BOUNDARY"
	for _, tc := range []struct{ name, id, tree, why string }{
		{"none recorded", "notree", "", "recorded no measured tree"},
		{"gone from this clone", "gonetree", strings.Repeat("b", 40), "gone from this clone"},
		{"not an object id", "badtree", "HEAD", "could not be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := collectRepo(t, tc.id) // its record has no tree
			root := filepath.Join(dir, RootDirName)
			rec, err := findDetachedRun(root, dir, tc.id)
			if err != nil || rec == nil {
				t.Fatalf("no record: %v, %v", rec, err)
			}
			rec.MeasuredTree = tc.tree
			if err := localstore.ReplaceDetachedRun(root, dir, rec.RunID, *rec); err != nil {
				t.Fatal(err)
			}
			writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 5 > 4 }\n\nconst C = 1 + 2\n")
			stubReportOf(t, mutantJSON(3, op, "LIVED"), mutantJSON(5, "ARITHMETIC_BASE", "LIVED"))
			out := collectCapturing(t, tc.id)

			if got, want := onlySurvivor(t, dir, tc.id), keyNow(t, dir, "a.go", 3, op); got.Key != want {
				t.Errorf("key = %q, want the work tree's %q", got.Key, want)
			}
			if !strings.Contains(out, tc.why) || strings.Count(out, workTreeReads) != 1 {
				t.Errorf("want the output to say once that the work tree was read, because the tree %s:\n%s", tc.why, out)
			}
		})
	}
}

// TestAttachedRunReadsTheMeasuredSource: an attached leg can be raced by an edit
// too. The real adapter runs a gremlins that rewrites a.go before it reports, so
// line 3 was code when measured and is a const by the time anything reads it.
func TestAttachedRunReadsTheMeasuredSource(t *testing.T) {
	const id, op = "attachedrace", "ARITHMETIC_BASE"
	dir := detachCmdRepo(t, id, mutationTuning{})
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() int { return 1 + 2 }\n")
	want := keyNow(t, dir, "a.go", 3, op)

	bin := t.TempDir()
	script := "#!/bin/sh\nwhile [ $# -gt 0 ]; do\n  [ \"$1\" = --output ] && out=\"$2\"\n  shift\ndone\n" +
		"printf 'package x\\n\\nconst A = 1 + 2\\n' > a.go\n" +
		"printf '%s' '" + gremlinsReportWith("a.go", mutantJSON(3, op, "LIVED")) + "' > \"$out\"\n"
	if err := os.WriteFile(filepath.Join(bin, "gremlins"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	runVerifyCapturing(t, id)

	if !strings.Contains(mustRead(t, filepath.Join(dir, "a.go")), "const A") {
		t.Fatal("a.go was not edited during the run, so the case tests nothing")
	}
	if got := onlySurvivor(t, dir, id); got.Key != want {
		t.Errorf("key = %q (%s), want %q, the key of the code that was mutated", got.Key, got.Note, want)
	}
}

// TestMeasuredSourceReads: where each kind of file is read from once there is a
// measured tree, and that git failing is an error and not a look at the disk.
func TestMeasuredSourceReads(t *testing.T) {
	dir := scopedVerifyRepo(t, "measuredreads")
	writeScopeFile(t, dir, ".gitignore", "gen.go\n")
	writeScopeFile(t, dir, "gen.go", "package x // generated\n")
	m, err := treefp.MeasuredTree(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeScopeFile(t, dir, "a.go", "package x // edited since\n")
	src := openMeasuredSource(dir, m)

	if b, err := src.Read("a.go"); err != nil || !strings.Contains(string(b), "return true") {
		t.Errorf("a.go = %q, %v; want the measured text", b, err)
	}
	if b, err := src.Read("gen.go"); err != nil || !strings.Contains(string(b), "generated") {
		t.Errorf("an ignored file = %q, %v; want the one on disk", b, err)
	}
	if _, err := src.Read("nowhere.go"); !errors.Is(err, survivor.ErrSubjectGone) {
		t.Errorf("a file that is nowhere: %v, want ErrSubjectGone", err)
	}
	if _, err := src.Read("../outside.go"); err == nil || errors.Is(err, survivor.ErrSubjectGone) {
		t.Errorf("a path out of the repository: %v, want a refusal", err)
	}
	// An absolute path keys as the relative one does.
	rel, _, err1 := src.Identify("a.go", 3, "OP")
	abs, _, err2 := src.Identify(filepath.Join(dir, "a.go"), 3, "OP")
	if err1 != nil || err2 != nil || rel == "" || rel != abs {
		t.Errorf("keys %q (%v) and %q (%v), want one key", rel, err1, abs, err2)
	}

	out := captureStdout(t, func() { src.printWorkTreeReads(&verify.Tests{}) })
	if !strings.Contains(out, workTreeReads+": gen.go\n") {
		t.Errorf("want gen.go alone named as read from the work tree, got %q", out)
	}

	blob := strings.Fields(mustGit(t, dir, "ls-tree", m.Tree, "--", "b.go"))[2]
	if err := os.Remove(filepath.Join(dir, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if b, err := src.Read("b.go"); err == nil {
		t.Errorf("git could not answer for b.go, and Read gave %q", b)
	}
}

// TestWorkTreeReadsPastTheCap: the line counts every file read from the work
// tree, names the first of them and counts the rest.
func TestWorkTreeReadsPastTheCap(t *testing.T) {
	src := &measuredSource{tree: "measured", files: map[string]sourceFile{"measured.go": {}}}
	var names []string
	for i := range scopeFileListCap + 3 {
		names = append(names, scopeSummaryFile(i))
		src.files[names[i]] = sourceFile{workTree: true}
	}
	out := captureStdout(t, func() { src.printWorkTreeReads(&verify.Tests{}) })
	want := fmt.Sprintf("does not hold %d file(s)", len(names))
	if !strings.Contains(out, want) {
		t.Errorf("want %q, got %q", want, out)
	}
	want = workTreeReads + ": " + strings.Join(names[:scopeFileListCap], ", ") + " (+3 more)\n"
	if !strings.HasSuffix(out, want) {
		t.Errorf("want it to end %q, got %q", want, out)
	}
}
