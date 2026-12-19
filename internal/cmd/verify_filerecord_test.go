package cmd

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/treefp"
	"github.com/Rivil/dross/internal/verify"
)

// recordedLeg is the one leg of the tests.json a verify of phaseID wrote.
func recordedLeg(t *testing.T, dir, phaseID string) (*verify.Tests, verify.LanguageRun) {
	t.Helper()
	testsPath, _ := verify.FilePaths(filepath.Join(dir, RootDirName), phaseID)
	got, err := verify.LoadTests(testsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got.Languages) != 1 {
		t.Fatalf("want a record with one leg, got %+v", got)
	}
	return got, got.Languages[0]
}

// TestVerifyRowsCarryThePreRunTree: an edit to the measured file while the leg
// runs is not what the row vouches for. The leg says which settings it ran
// under, as project.toml has them.
func TestVerifyRowsCarryThePreRunTree(t *testing.T) {
	var dir string
	dir, _ = measuredRepo(t, "rowtree", func() {
		writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 2 > 1 } // edited mid-run\n")
	})
	mustRunSet(t, "mutation.gremlins.timeout_coefficient", "41")
	before, err := treefp.MeasuredTree(dir)
	if err != nil {
		t.Fatal(err)
	}
	runVerifyCapturing(t, "01-rowtree")

	tests, leg := recordedLeg(t, dir, "01-rowtree")
	row := leg.FileResults["a.go"]
	if row.Tree != before.Tree || row.Commit != before.Commit || row.Survived != 1 {
		t.Errorf("a.go = %+v, want its one survivor at the pre-run tree %s@%s", row, before.Tree, before.Commit)
	}
	if !row.MeasuredAt.Equal(tests.GeneratedAt) {
		t.Errorf("measured_at = %v, want the run's start %v", row.MeasuredAt, tests.GeneratedAt)
	}
	want := verify.SettingsFingerprints(project.Mutation{Gremlins: project.MutationGremlins{TimeoutCoefficient: 41}})["gremlins"]
	if leg.Settings != want {
		t.Errorf("settings = %q, want the fingerprint of project.toml's %q", leg.Settings, want)
	}
}

// TestCollectRowsCarryTheDispatch: a collected row is as old as its dispatch,
// in tree, commit and time, whatever happened since. Its leg's settings are the
// dispatch's too, not the ones project.toml has by the collect.
func TestCollectRowsCarryTheDispatch(t *testing.T) {
	const id = "collectrows"
	dir := detachTreeRepo(t, id)
	(&detachRecorder{}).install(t)
	mustRunSet(t, "mutation.gremlins.timeout_coefficient", "41")
	rec := dispatchAndRecord(t, dir, id)
	mustRunSet(t, "mutation.gremlins.timeout_coefficient", "43")
	writeScopeFile(t, dir, "a.go", "package x\n\nfunc A() bool { return 2 > 1 } // after dispatch\n")
	mustGit(t, dir, "commit", "-qam", "after dispatch")
	stubFinishedRun(t)
	collectCapturing(t, id)

	_, leg := recordedLeg(t, dir, id)
	if got := slices.Collect(maps.Keys(leg.FileResults)); !slices.Equal(got, []string{"a.go"}) {
		t.Fatalf("rows for %v, want a.go alone", got)
	}
	row := leg.FileResults["a.go"]
	if rec.MeasuredTree == "" || row.Tree != rec.MeasuredTree || row.Commit != rec.MeasuredCommit {
		t.Errorf("a.go at %s@%s, want the dispatch's %s@%s", row.Tree, row.Commit, rec.MeasuredTree, rec.MeasuredCommit)
	}
	if rec.DispatchedAt.IsZero() || !row.MeasuredAt.Equal(rec.DispatchedAt) {
		t.Errorf("measured_at = %v, want the dispatch time %v", row.MeasuredAt, rec.DispatchedAt)
	}
	if row.Killed != 1 || row.Survived != 1 {
		t.Errorf("a.go = %+v, want its own 1 killed and 1 survived", row)
	}
	want := verify.SettingsFingerprints(project.Mutation{Gremlins: project.MutationGremlins{TimeoutCoefficient: 41}})["gremlins"]
	if leg.Settings != want {
		t.Errorf("settings = %q, want the fingerprint of the dispatch's %q", leg.Settings, want)
	}
}

// TestCollectFlagsAnUnmeasuredFile: a package that came back without a report
// is named in verify.toml. Its test file and fixture are not, and are no part of
// the leg either: they were in scope, but never dispatched.
func TestCollectFlagsAnUnmeasuredFile(t *testing.T) {
	const id = "collectlost"
	dir := detachTreeRepo(t, id)
	writeScopeFile(t, dir, "x_test.go", "package x\n")
	writeScopeFile(t, dir, "testdata/x.go", "package fixture\n\nfunc X() bool { return 1 > 0 }\n")
	mustGit(t, dir, "add", "x_test.go", "testdata/x.go")
	mustGit(t, dir, "commit", "-qm", "a test and a fixture")
	(&detachRecorder{}).install(t)
	dispatchAndRecord(t, dir, id)
	stubFinishedRun(t)
	detachFetchReports = func(remote.Target, string, []mutation.PackageStep) error { return nil }
	collectCapturing(t, id)

	tests, leg := recordedLeg(t, dir, id)
	for _, f := range []string{"a.go", "x_test.go", "testdata/x.go"} {
		if !slices.Contains(tests.Scope.Files, f) {
			t.Fatalf("scope = %v, want %s in it: the case needs it there to leave out", tests.Scope.Files, f)
		}
	}
	if !slices.Equal(leg.Files, []string{"a.go"}) {
		t.Errorf("leg files = %v, want a.go alone", leg.Files)
	}
	if leg.FileResults == nil || len(leg.FileResults) != 0 || len(verify.MeasuredFiles(tests)) != 0 {
		t.Errorf("rows = %+v, want an empty table: nothing was measured", leg.FileResults)
	}
	var flags []string
	for _, f := range loadVerifyToml(t, dir, id).Findings {
		if f.Severity == "FLAG" {
			flags = append(flags, f.Text)
		}
	}
	if len(flags) != 1 || !strings.Contains(flags[0], "did not measure a.go") {
		t.Errorf("FLAGs = %q, want one, naming a.go", flags)
	}
}
