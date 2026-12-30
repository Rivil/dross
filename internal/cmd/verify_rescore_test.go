package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/state"
	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/treefp"
	"github.com/Rivil/dross/internal/verify"
)

const (
	rescoreOp   = "CONDITIONALS_NEGATION"
	rescoreNote = "two mutants survived here, and the stale acceptance: a (k) — was discussed"
)

// rescoreFixture is phase id measured for real by `dross verify` with a stub
// adapter, then judged pass and finalized. Two survivors are in scope (a.go:3
// and a.go:5) and one is not (b.go:3). Every seam that measures, or reaches a
// host, fails the test from here on.
func rescoreFixture(t *testing.T, id string) (root string) {
	t.Helper()
	dir := scopedVerifyRepo(t, id)
	phaseSpec(t, id)
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 1 > 0 }\n\nfunc C() bool { return 3 > 2 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits a.go")
	if err := runCmd(t, Changes(), "record", id, "t-1", "--files", "a.go"); err != nil {
		t.Fatal(err)
	}
	mustSetBase(t, id, "base")
	useStubAdapter(t, &stubMutationAdapter{name: "gremlins", exts: []string{".go"}, report: goReport(
		map[string]mutation.FileStat{"a.go": {Killed: 2, Survived: 2}, "b.go": {Survived: 1}},
		mutation.Mutant{File: "a.go", Line: 3, Column: 26, Op: rescoreOp},
		mutation.Mutant{File: "a.go", Line: 5, Column: 26, Op: rescoreOp},
		mutation.Mutant{File: "b.go", Line: 3, Column: 17, Op: rescoreOp},
	)})
	runVerifyCapturing(t, id)
	forbidMeasuring(t)

	root = filepath.Join(dir, RootDirName)
	ts, v := loadRun(t, root, id)
	surviving := ts.Languages[0].Mutation.Surviving
	if len(surviving) != 2 || len(ts.OutOfScope) != 1 || v.Summary.UnclassifiedInScope != 2 || len(v.Survivors) != 1 {
		t.Fatalf("premise broken: %d in scope, %d out, summary %+v, records %+v", len(surviving), len(ts.OutOfScope), v.Summary, v.Survivors)
	}
	surviving[0].Placement, surviving[1].Placement = mutation.PlacementNoBlock, mutation.PlacementTestGap
	ts.OutOfScope[0].Placement = mutation.PlacementTestGap
	v.Criteria[0] = verify.CriterionResult{ID: "c-1", Status: "covered", Tests: []string{"a_test.go::TestA"}, Notes: "kills both bounds"}
	v.Findings = append(v.Findings, verify.Finding{Severity: "FLAG", Text: rescoreNote})
	saveRun(t, root, id, ts, v)
	judgePass(t, root, id)
	return root
}

// forbidMeasuring fails the test if anything builds an adapter or a profile,
// drains, or reaches a host.
func forbidMeasuring(t *testing.T) {
	t.Helper()
	swap := func(name string, seam any) {
		fn := reflect.ValueOf(seam).Elem()
		prev := reflect.New(fn.Type()).Elem()
		prev.Set(fn)
		t.Cleanup(func() { fn.Set(prev) })
		fn.Set(reflect.MakeFunc(fn.Type(), func([]reflect.Value) []reflect.Value {
			t.Errorf("rescore reached %s", name)
			out := make([]reflect.Value, fn.Type().NumOut())
			for i := range out {
				out[i] = reflect.Zero(fn.Type().Out(i))
			}
			return out
		}))
	}
	swap("configuredAdaptersFn", &configuredAdaptersFn)
	swap("notCoveredProfileFn", &notCoveredProfileFn)
	swap("coverageProfileFn", &coverageProfileFn)
	swap("goListDirs", &goListDirs)
	swap("drainRunner", &drainRunner)
	swap("detachSpawn", &detachSpawn)
	swap("detachTreeScript", &detachTreeScript)
	swap("detachSync", &detachSync)
	swap("runDetachArgv", &runDetachArgv)
	swap("detachStatus", &detachStatus)
	swap("detachFetchReports", &detachFetchReports)
	swap("detachFetchLog", &detachFetchLog)
	swap("cleanupScript", &cleanupScript)
	swap("remoteProbeFn", &remoteProbeFn)
	swap("toolchainHoldFn", &toolchainHoldFn)
	swap("bootstrapRunFn", &bootstrapRunFn)
}

// TestForbidMeasuringCoversTheTreeScripts: a prepare or a seed refresh reaches a
// host as surely as a spawn does. Asked of the seam itself, since calling it would
// fail this test.
func TestForbidMeasuringCoversTheTreeScripts(t *testing.T) {
	before := reflect.ValueOf(detachTreeScript).Pointer()
	forbidMeasuring(t)
	if reflect.ValueOf(detachTreeScript).Pointer() == before {
		t.Error("a rescore that reached a prepare or a seed refresh would go unnoticed")
	}
}

func loadRun(t *testing.T, root, id string) (*verify.Tests, *verify.Verify) {
	t.Helper()
	testsPath, verifyPath := verify.FilePaths(root, id)
	ts, err := verify.LoadTests(testsPath)
	if err != nil || ts == nil {
		t.Fatalf("load %s: %v", testsPath, err)
	}
	v, err := verify.LoadVerify(verifyPath)
	if err != nil || v == nil {
		t.Fatalf("load %s: %v", verifyPath, err)
	}
	return ts, v
}

func saveRun(t *testing.T, root, id string, ts *verify.Tests, v *verify.Verify) {
	t.Helper()
	testsPath, verifyPath := verify.FilePaths(root, id)
	if err := errors.Join(ts.Save(testsPath), v.Save(verifyPath)); err != nil {
		t.Fatal(err)
	}
}

// judgePass sets verdict=pass and finalizes it.
func judgePass(t *testing.T, root, id string) {
	t.Helper()
	ts, v := loadRun(t, root, id)
	v.Verify.Verdict = "pass"
	saveRun(t, root, id, ts, v)
	if err := runCmd(t, Verify(), "finalize", id); err != nil {
		t.Fatalf("finalize %s: %v", id, err)
	}
	if !finalizedIn(t, filepath.Dir(root), id) {
		t.Fatalf("finalize %s recorded nothing", id)
	}
}

// artefacts is both records' bytes, "" for one that does not exist.
func artefacts(t *testing.T, root, id string) [2]string {
	t.Helper()
	var out [2]string
	testsPath, verifyPath := verify.FilePaths(root, id)
	for i, p := range []string{testsPath, verifyPath} {
		b, err := os.ReadFile(p)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		out[i] = string(b)
	}
	return out
}

func rescoreOut(t *testing.T, id string) string {
	t.Helper()
	var out string
	if err := runCmdCapturing(t, &out, Verify(), "rescore", id); err != nil {
		t.Fatalf("rescore %s: %v\n%s", id, err, out)
	}
	return out
}

func acceptSurvivor(t *testing.T, loc string) {
	t.Helper()
	if err := runCmd(t, Survivor(), "accept", loc, "--op", rescoreOp, "--reason", "equivalent here"); err != nil {
		t.Fatalf("accept %s: %v", loc, err)
	}
}

func assertSays(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("output does not say %q:\n%s", want, out)
		}
	}
}

// TestRescoreCountsANewAcceptance is c-11: the count moves in both files with
// nothing measured, everything the judgement step wrote stays, and the phase
// can be finalized again.
func TestRescoreCountsANewAcceptance(t *testing.T) {
	root := rescoreFixture(t, "p")
	beforeTests, before := loadRun(t, root, "p")
	acceptSurvivor(t, "a.go:3")

	out := rescoreOut(t, "p")
	assertSays(t, out, "in scope:     2 → 1", "out of scope: 1 → 1", "verdict: pass → pending", "dross verify finalize p")
	if strings.Contains(out, "stopped between") {
		t.Errorf("a first rescore claims to finish an earlier one:\n%s", out)
	}

	ts, v := loadRun(t, root, "p")
	if v.Summary.UnclassifiedInScope != 1 {
		t.Errorf("verify.toml unclassified_in_scope = %d, want 1", v.Summary.UnclassifiedInScope)
	}
	surviving := ts.Languages[0].Mutation.Surviving
	if surviving[0].Lifecycle != verify.LifecycleAccepted || surviving[1].Lifecycle != verify.LifecycleInDiff {
		t.Errorf("tests.json states = %q and %q, want accepted and in-diff", surviving[0].Lifecycle, surviving[1].Lifecycle)
	}
	if v.Verify.Verdict != "pending" || v.Verify.Finalized {
		t.Errorf("verdict = %q finalized = %v, want pending and not finalized", v.Verify.Verdict, v.Verify.Finalized)
	}

	if !reflect.DeepEqual(v.Criteria, before.Criteria) {
		t.Errorf("criteria were rewritten: %+v", v.Criteria)
	}
	body := artefacts(t, root, "p")[1]
	if !strings.Contains(body, rescoreNote) {
		t.Errorf("the hand-written finding is gone:\n%s", body)
	}
	if strings.Contains(body, "a.go:3") || !strings.Contains(body, "a.go:5:26") {
		t.Errorf("the findings do not match the new dispositions:\n%s", body)
	}
	for i, m := range beforeTests.Languages[0].Mutation.Surviving {
		if surviving[i].Placement != m.Placement || surviving[i].Column != m.Column {
			t.Errorf("a.go:%d placement = %q column %d, want %q and %d", m.Line, surviving[i].Placement, surviving[i].Column, m.Placement, m.Column)
		}
	}
	if ts.OutOfScope[0].Placement != mutation.PlacementTestGap {
		t.Errorf("out-of-scope placement = %q, want %q", ts.OutOfScope[0].Placement, mutation.PlacementTestGap)
	}

	judgePass(t, root, "p")
}

// TestRescoreCountsAnOutOfScopeAcceptance: the phase's own count staying put
// does not make the rescore a no-op, verify.toml still lists the survivor.
func TestRescoreCountsAnOutOfScopeAcceptance(t *testing.T) {
	root := rescoreFixture(t, "p")
	before := artefacts(t, root, "p")
	acceptSurvivor(t, "b.go:3")

	assertSays(t, rescoreOut(t, "p"), "in scope:     2 → 2", "out of scope: 1 → 0")

	after := artefacts(t, root, "p")
	if after[0] == before[0] || after[1] == before[1] {
		t.Errorf("rewritten: tests.json %v, verify.toml %v, want both", after[0] != before[0], after[1] != before[1])
	}
	ts, v := loadRun(t, root, "p")
	if ts.OutOfScope[0].Lifecycle != verify.LifecycleAccepted || len(v.Survivors) != 0 {
		t.Errorf("state = %q, records = %+v, want accepted and none", ts.OutOfScope[0].Lifecycle, v.Survivors)
	}
	if v.Verify.Verdict != "pending" || v.Verify.Finalized {
		t.Errorf("verdict = %q finalized = %v, want pending and not finalized", v.Verify.Verdict, v.Verify.Finalized)
	}
}

// TestRescoreAfterARouteIsNotStale: a route is written into a spec.toml, which
// is bookkeeping, not code the run measured.
func TestRescoreAfterARouteIsNotStale(t *testing.T) {
	root := rescoreFixture(t, "p")
	mustWrite(t, filepath.Join(root, "phases", "later", "spec.toml"), "[phase]\nid = \"later\"\ntitle = \"x\"\n")
	if err := runCmd(t, Survivor(), "route", "a.go:5", "--op", rescoreOp, "--target", "later"); err != nil {
		t.Fatal(err)
	}

	assertSays(t, rescoreOut(t, "p"), "in scope:     2 → 1")

	ts, v := loadRun(t, root, "p")
	if m := ts.Languages[0].Mutation.Surviving[1]; m.Lifecycle != verify.LifecycleRouted {
		t.Errorf("a.go:5 = %q, want routed", m.Lifecycle)
	}
	for _, f := range v.Findings {
		if strings.Contains(f.Text, "a.go:5") && (f.Severity != "NOTE" || !strings.Contains(f.Text, "later")) {
			t.Errorf("routed survivor's finding = %+v, want a NOTE naming later", f)
		}
	}
}

// TestRescoreRefuses is c-12: each record that cannot stand for the code as it
// is now is refused for its own reason, and neither file is touched.
func TestRescoreRefuses(t *testing.T) {
	edit := func(f func(*verify.Tests, *verify.Verify)) func(*testing.T, string) {
		return func(t *testing.T, root string) {
			ts, v := loadRun(t, root, "p")
			f(ts, v)
			saveRun(t, root, "p", ts, v)
		}
	}
	remove := func(name string) func(*testing.T, string) {
		return func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, "phases", "p", name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	const gone = "1234567890123456789012345678901234567890"
	for _, tc := range []struct {
		name  string
		spoil func(*testing.T, string)
		wants []string
	}{
		{"a source file edited", func(t *testing.T, root string) {
			writeScopeFile(t, filepath.Dir(root), "b.go", "package x\n\nfunc B() bool { return true }\n")
		}, []string{"1 file(s) changed since the run", "b.go"}},
		{"no tests.json", remove(verify.TestsFile), []string{"no results are recorded", "tests.json is missing"}},
		{"no verify.toml", remove(verify.VerifyFile), []string{"verify.toml is missing"}},
		{"unreadable tests.json", func(t *testing.T, root string) {
			mustWrite(t, filepath.Join(root, "phases", "p", verify.TestsFile), "not json")
		}, []string{"tests.json cannot be read"}},
		{"no leg ran", edit(func(ts *verify.Tests, _ *verify.Verify) { ts.Languages = nil }),
			[]string{"measured nothing", "--skip-mutation"}},
		{"every leg failed", edit(func(ts *verify.Tests, _ *verify.Verify) {
			ts.Languages[0].Mutation, ts.Languages[0].Error = nil, "gremlins exited 2"
		}), []string{"measured nothing", "every mutation leg failed", "gremlins exited 2"}},
		{"no recorded tree", edit(func(ts *verify.Tests, v *verify.Verify) {
			ts.MeasuredTree, v.Verify.MeasuredTree = "", ""
		}), []string{"recorded no tree"}},
		{"a pruned tree", edit(func(ts *verify.Tests, v *verify.Verify) {
			ts.MeasuredTree, v.Verify.MeasuredTree = gone, gone
		}), []string{"gone from this clone", gone}},
		{"a malformed tree", edit(func(ts *verify.Tests, v *verify.Verify) {
			ts.MeasuredTree, v.Verify.MeasuredTree = "", "--output=x"
		}), []string{"not an object id", "--output=x"}},
		{"different runs", edit(func(ts *verify.Tests, _ *verify.Verify) {
			ts.GeneratedAt = ts.GeneratedAt.Add(time.Nanosecond)
		}), []string{"different runs", "generated_at"}},
		// A tree pasted into verify.toml does not make old results fresh.
		{"different trees", edit(func(ts *verify.Tests, _ *verify.Verify) { ts.MeasuredTree = gone }),
			[]string{"different runs", gone}},
		// Dispositions that cannot all be read would restate the counts wrong.
		{"unreadable survivors.toml", func(t *testing.T, root string) {
			mustWrite(t, survivor.Path(root), "not toml")
		}, []string{"load survivors", survivor.StoreFile}},
		{"a spec.toml that does not decode", func(t *testing.T, root string) {
			mustWrite(t, filepath.Join(root, "phases", "other", "spec.toml"), "not toml")
		}, []string{"decode spec", filepath.Join("phases", "other", "spec.toml")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := rescoreFixture(t, "p")
			acceptSurvivor(t, "a.go:3") // so a rescore that went ahead would write
			tc.spoil(t, root)
			before := artefacts(t, root, "p")

			err := runCmd(t, Verify(), "rescore", "p")
			if err == nil {
				t.Fatal("rescore went ahead")
			}
			assertSays(t, err.Error(), append(tc.wants, "refusing to rescore p", "nothing was written")...)
			if artefacts(t, root, "p") != before {
				t.Error("a refused rescore changed a record")
			}
		})
	}
}

// TestRescoreRefusesWhenTheTreeCannotBeTaken: not being able to look is not the
// same as nothing having changed.
func TestRescoreRefusesWhenTheTreeCannotBeTaken(t *testing.T) {
	root := rescoreFixture(t, "p")
	acceptSurvivor(t, "a.go:3")
	before := artefacts(t, root, "p")
	prev := measuredTreeFn
	measuredTreeFn = func(string) (treefp.Measured, error) { return treefp.Measured{}, errors.New("index locked") }
	t.Cleanup(func() { measuredTreeFn = prev })

	err := runCmd(t, Verify(), "rescore", "p")
	if err == nil || !strings.Contains(err.Error(), "index locked") {
		t.Errorf("err = %v, want a refusal naming the failure", err)
	}
	if artefacts(t, root, "p") != before {
		t.Error("a refused rescore changed a record")
	}
}

// TestRescoreWithNoCountMovedWritesNothing: a rescore with nothing to do never
// un-verifies a finished phase. One survivor accepted and another retired moves
// no count either, and is said.
func TestRescoreWithNoCountMovedWritesNothing(t *testing.T) {
	root := rescoreFixture(t, "p")
	before := artefacts(t, root, "p")
	out := rescoreOut(t, "p")
	assertSays(t, out, "no survivor count moved", "2 in scope, 1 out of scope", "verdict=pass stands")
	if strings.Contains(out, "Dispositions did change") || strings.Contains(out, "stale-acceptance") {
		t.Errorf("nothing changed, and the output says something did:\n%s", out)
	}
	if artefacts(t, root, "p") != before {
		t.Error("a rescore that moved no count changed a record")
	}

	acceptSurvivor(t, "a.go:3")
	rescoreOut(t, "p")
	judgePass(t, root, "p")
	before = artefacts(t, root, "p")

	acceptSurvivor(t, "a.go:5")
	if err := runCmd(t, Survivor(), "retire", keyAt(t, filepath.Dir(root), "a.go", 3, rescoreOp)); err != nil {
		t.Fatal(err)
	}
	assertSays(t, rescoreOut(t, "p"), "no survivor count moved", "1 in scope", "Dispositions did change")
	if artefacts(t, root, "p") != before {
		t.Error("a swap that moved no count changed a record")
	}
	if !finalizedIn(t, filepath.Dir(root), "p") {
		t.Error("a rescore that moved no count cleared the finalized marker")
	}
}

// TestRescoreConvergesAfterAFailedWrite: verify.toml lands first, so a failed
// tests.json write leaves the pair apart. The failure is reported, and a re-run
// finishes the job.
func TestRescoreConvergesAfterAFailedWrite(t *testing.T) {
	root := rescoreFixture(t, "p")
	acceptSurvivor(t, "a.go:3")
	before := artefacts(t, root, "p")
	prev := rescoreSaveTests
	t.Cleanup(func() { rescoreSaveTests = prev })
	rescoreSaveTests = func(*verify.Tests, string) error { return errors.New("no space left on device") }

	err := runCmd(t, Verify(), "rescore", "p")
	if err == nil {
		t.Fatal("a rescore that wrote one of two files succeeded")
	}
	assertSays(t, err.Error(), "no space left on device", "dross verify rescore p")
	half := artefacts(t, root, "p")
	if half[0] != before[0] || half[1] == before[1] {
		t.Fatalf("tests.json changed %v, verify.toml changed %v, want only verify.toml", half[0] != before[0], half[1] != before[1])
	}

	rescoreSaveTests = prev
	assertSays(t, rescoreOut(t, "p"), "in scope:     1 → 1", "an earlier rescore had stopped between the two")
	done := artefacts(t, root, "p")
	if done[1] != half[1] {
		t.Errorf("the re-run rewrote verify.toml differently:\n%s\nwant\n%s", done[1], half[1])
	}
	if ts, _ := loadRun(t, root, "p"); ts.Languages[0].Mutation.Surviving[0].Lifecycle != verify.LifecycleAccepted {
		t.Error("the re-run left tests.json behind")
	}
	assertSays(t, rescoreOut(t, "p"), "no survivor count moved")
	entries, err := os.ReadDir(filepath.Join(root, "phases", "p"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

// TestRescoreLeavesVerifyTomlWholeWhenItCannotBeReplaced: verify.toml is
// written beside the old one and renamed, never truncated in place.
func TestRescoreLeavesVerifyTomlWholeWhenItCannotBeReplaced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, verify.VerifyFile)
	mustWrite(t, filepath.Join(path, "in-the-way"), "x") // a rename onto this directory fails
	if err := replaceVerify(&verify.Verify{}, path); err == nil {
		t.Fatal("replaced a directory")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("left behind %v (%v), want verify.toml alone", entries, err)
	}

	path = filepath.Join(t.TempDir(), verify.VerifyFile)
	mustWrite(t, path, "old")
	was, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := replaceVerify(&verify.Verify{}, path); err != nil {
		t.Fatal(err)
	}
	now, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(was, now) {
		t.Error("verify.toml was rewritten in place, want a new file renamed over it")
	}
}

// TestRescoreRefreshesStaleAcceptances: an orphan retired since the run stops
// blocking it, and one recorded since is named. A hand-written finding about
// stale acceptances is neither.
func TestRescoreRefreshesStaleAcceptances(t *testing.T) {
	root := rescoreFixture(t, "p")
	orphan := func(key, file string) survivor.Acceptance {
		return survivor.Acceptance{Key: key, File: file, Op: rescoreOp, Text: "return gone", Line: 3, Reason: "x"}
	}
	setStore := func(as ...survivor.Acceptance) {
		t.Helper()
		if err := os.Remove(survivor.Path(root)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		for _, a := range as {
			if err := survivor.Accept(survivor.Path(root), a); err != nil {
				t.Fatal(err)
			}
		}
	}
	const old, fresh = "00000000000000aa", "00000000000000bb"
	setStore(orphan(old, "b.go"))
	ts, v := loadRun(t, root, "p")
	store, err := survivor.Load(survivor.Path(root))
	if err != nil {
		t.Fatal(err)
	}
	appendStalenessNotes(v, filepath.Dir(root), store)
	saveRun(t, root, "p", ts, v)
	if !strings.Contains(artefacts(t, root, "p")[1], old) {
		t.Fatal("premise broken: the orphan is not in verify.toml")
	}

	setStore(orphan(fresh, "gone (old).go"))
	before := artefacts(t, root, "p")
	assertSays(t, rescoreOut(t, "p"), "no survivor count moved", "stale-acceptance findings changed")
	if artefacts(t, root, "p") != before {
		t.Error("a rescore that moved no count changed a record")
	}

	// The second rescore finds the first one's findings and must not add to them.
	for _, loc := range []string{"a.go:3", "a.go:5"} {
		acceptSurvivor(t, loc)
		rescoreOut(t, "p")
		body := artefacts(t, root, "p")[1]
		if strings.Contains(body, old) {
			t.Errorf("the retired orphan still blocks:\n%s", body)
		}
		if n := strings.Count(body, "stale acceptance: gone (old).go ("+fresh+")"); n != 1 {
			t.Errorf("the new orphan is named %d times, want 1:\n%s", n, body)
		}
		if !strings.Contains(body, rescoreNote) {
			t.Errorf("the hand-written finding is gone:\n%s", body)
		}
	}
}

// TestStalenessFindingMatchesOnlyDrossText holds the pattern to the texts
// appendStalenessNotes really writes, one per reason it can have.
func TestStalenessFindingMatchesOnlyDrossText(t *testing.T) {
	dir := t.TempDir()
	writeScopeFile(t, dir, "b.go", "package x\n")
	v := &verify.Verify{}
	appendStalenessNotes(v, dir, &survivor.Store{Accepted: []survivor.Acceptance{
		{Key: "00000000000000aa", File: "gone.go", Op: rescoreOp, Text: "return 1"},
		{Key: "00000000000000bb", File: "b.go", Op: rescoreOp, Text: "return 1"},
		{Key: "00000000000000cc", File: "b.go", Op: rescoreOp}, // no text to look for
	}})
	if len(v.Findings) != 3 {
		t.Fatalf("premise broken: %d findings, want 3: %+v", len(v.Findings), v.Findings)
	}
	for _, f := range v.Findings {
		if !stalenessFinding.MatchString(f.Text) {
			t.Errorf("dross does not know its own finding: %s", f.Text)
		}
	}
	for _, text := range []string{rescoreNote, "stale acceptance: b.go was retired by hand", v.Findings[0].Text + " — done"} {
		if stalenessFinding.MatchString(text) {
			t.Errorf("claimed as dross's own: %s", text)
		}
	}
}

// TestShipRefusesARescoredPass: the old pass was given over counts that no
// longer hold, so it ships only once it has been given again.
func TestShipRefusesARescoredPass(t *testing.T) {
	dir := shipFixture(t, "https://forge.example/me/p.git")
	root := filepath.Join(dir, RootDirName)
	stampVerdict(t, dir)
	v := loadVerifyToml(t, dir, "x")
	ts := &verify.Tests{
		Phase: "x", GeneratedAt: v.Verify.GeneratedAt, MeasuredTree: v.Verify.MeasuredTree, MeasuredCommit: v.Verify.MeasuredCommit,
		Languages: []verify.LanguageRun{{Name: "typescript", Tool: "stryker", Files: []string{"src/tag.ts"}, Mutation: &mutation.Report{
			Tool: "stryker", Killed: 17, Survived: 1,
			Surviving: []mutation.Mutant{{File: "src/tag.ts", Line: 1, Column: 20, Op: rescoreOp}},
		}}},
	}
	v.Summary.UnclassifiedInScope = 1
	saveRun(t, root, "x", ts, v)
	judgePass(t, root, "x")
	acceptSurvivor(t, "src/tag.ts:1")
	gitCommit(t, dir, "chore(dross): accept a survivor")

	rescoreOut(t, "x")
	gitCommit(t, dir, "chore(dross): rescore")
	err := runCmd(t, Ship(), "--no-push", "x")
	if err == nil || !strings.Contains(err.Error(), `verify verdict is "pending" for x`) {
		t.Fatalf("ship over a rescored pass = %v, want a refusal naming the pending verdict", err)
	}

	judgePass(t, root, "x")
	gitCommit(t, dir, "chore(dross): finalize")
	if err := runCmd(t, Ship(), "--no-push", "x"); err != nil {
		t.Errorf("ship refused the pass given again: %v", err)
	}
}

// TestFinalizeLeavesAnotherPhasesStatusAlone: a shipped phase rescored and
// finalized while another is current must not mark that one verified.
func TestFinalizeLeavesAnotherPhasesStatusAlone(t *testing.T) {
	root := rescoreFixture(t, "a")
	mustRunState(t, "current_phase", "b")
	mustRunState(t, "current_phase_status", "executing")
	acceptSurvivor(t, "a.go:3")
	rescoreOut(t, "a")
	judgePass(t, root, "a")

	s, err := state.Load(filepath.Join(root, state.File))
	if err != nil {
		t.Fatal(err)
	}
	if s.CurrentPhase != "b" || s.CurrentPhaseStatus != "executing" {
		t.Errorf("current phase = %s (%s), want b (executing)", s.CurrentPhase, s.CurrentPhaseStatus)
	}
	if last := s.History[len(s.History)-1].Action; !strings.HasPrefix(last, "verified a: pass ") {
		t.Errorf("last history entry = %q, want a's verified entry", last)
	}

	mustRunState(t, "current_phase", "a")
	acceptSurvivor(t, "a.go:5")
	rescoreOut(t, "a")
	judgePass(t, root, "a")
	if s, err = state.Load(filepath.Join(root, state.File)); err != nil {
		t.Fatal(err)
	}
	if s.CurrentPhaseStatus != "verified" {
		t.Errorf("finalizing the current phase left its status at %q, want verified", s.CurrentPhaseStatus)
	}
}
