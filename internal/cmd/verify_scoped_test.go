package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationcfg"
	"github.com/Rivil/dross/internal/mutationtiming"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

const scopedID = "scopedleg"

// The two names a report of internal/cmd can have.
const (
	wholeReport  = "reports/gremlins/internal_cmd.json"
	scopedReport = "reports/gremlins/internal_cmd.scoped.json"
)

// scopedLegRepo is a phase that edits internal/cmd/a.go (two sites), with b.go
// (four) beside it and sub/c.go (two) below it, neither of them the phase's. The
// adapters are built by the real mutationcfg.Configured, at three workers, on
// target or here when it is nil.
func scopedLegRepo(t *testing.T, target *remote.Target) string {
	t.Helper()
	dir := t.TempDir()
	chdir(t, dir)
	gitInit(t, dir, "git@github.com:example/x.git")
	if err := runCmd(t, Init()); err != nil {
		t.Fatal(err)
	}
	trustFixture(t)
	mustRunSet(t, "project.name", "x")
	mustRunSet(t, "runtime.mode", "native")
	writeScopeFile(t, dir, "internal/cmd/a.go", "package cmd\n\nfunc A() bool { return true }\n")
	writeScopeFile(t, dir, "internal/cmd/b.go", "package cmd\n\nfunc B(n int) bool { return n > 0 && n < 9 }\n")
	writeScopeFile(t, dir, "internal/cmd/sub/c.go", "package sub\n\nfunc C(n int) bool { return n > 3 }\n")
	mustGit(t, dir, "add", "-A")
	mustGit(t, dir, "commit", "-qm", "base")
	mustGit(t, dir, "branch", "base")
	if err := runCmd(t, Phase(), "create", scopedID); err != nil {
		t.Fatal(err)
	}
	phaseSpec(t, scopedID)
	writeScopeFile(t, dir, "internal/cmd/a.go", "package cmd\n\nfunc A() bool { return 1 > 0 }\n")
	mustGit(t, dir, "commit", "-qam", "phase edits a.go")
	if err := runCmd(t, Changes(), "record", scopedID, "t-1", "--files", "internal/cmd/a.go"); err != nil {
		t.Fatal(err)
	}
	mustSetBase(t, scopedID, "base")

	prev := configuredAdaptersFn
	t.Cleanup(func() { configuredAdaptersFn = prev })
	configuredAdaptersFn = func(p *project.Project, root string, skip bool, _ string, _ remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
		return mutationcfg.Configured(p, root, skip, mutationcfg.Source{
			Tuning: func() (int, int, error) { return 3, 1, nil },
			Grants: func() ([]*remote.Target, error) {
				if target == nil {
					return nil, nil
				}
				return []*remote.Target{target}, nil
			},
			Select: func(ts []*remote.Target) (*remote.Target, mutationcfg.Selection, error) {
				return ts[0], mutationcfg.Selection{Cores: 12}, nil
			},
		})
	}
	stubNotCoveredProfile(t, nil)
	return dir
}

// cmdReport is a gremlins report of internal/cmd: one mutant in a.go with the
// given status and, unless the neighbours were left out of the run, one that
// lived in each of b.go and sub/c.go.
func cmdReport(status string, neighbours bool) string {
	row := func(file, status string) string {
		return `{"file_name":"` + file + `","mutations":[` + mutantJSON(3, "CONDITIONALS_BOUNDARY", status) + `]}`
	}
	files := []string{row("a.go", status)}
	if neighbours {
		files = append(files, row("b.go", "LIVED"), row("sub/c.go", "LIVED"))
	}
	return `{"go_module":"example.com/x","files":[` + strings.Join(files, ",") + `]}`
}

// scopedGremlinsOnPath puts a gremlins on PATH that leaves a.go's neighbours out
// when its argv has --exclude-files, or always when the project excludes them
// itself. It returns a reader of the argv it was run with.
func scopedGremlinsOnPath(t *testing.T, status string, projectExcludes bool) func() string {
	t.Helper()
	bin := t.TempDir()
	argv := filepath.Join(bin, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + argv + "'\nall=\"$*\"\n" +
		"while [ $# -gt 0 ]; do\n  [ \"$1\" = --output ] && out=\"$2\"\n  shift\ndone\n" +
		"case \"$all\" in\n" +
		"  *--exclude-files*) printf '%s' '" + cmdReport(status, false) + "' > \"$out\" ;;\n" +
		"  *) printf '%s' '" + cmdReport(status, !projectExcludes) + "' > \"$out\" ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "gremlins"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		b, err := os.ReadFile(argv)
		if err != nil {
			t.Fatalf("gremlins was never run: %v", err)
		}
		return string(b)
	}
}

// hostRan makes the recorded run finished, and the fetch deliver what a host
// that ran script would have: nothing under a name script never wrote. It
// returns the report names the collect asks for.
func hostRan(t *testing.T, script string) *[]string {
	t.Helper()
	stubFinishedRun(t)
	stubHostLog(t)
	var asked []string
	detachFetchReports = func(_ remote.Target, localRoot string, steps []mutation.PackageStep) error {
		for _, s := range steps {
			asked = append(asked, filepath.ToSlash(s.ReportRel))
			if strings.Contains(script, s.ReportRel) {
				mustWrite(t, filepath.Join(localRoot, s.ReportRel), cmdReport("LIVED", !strings.Contains(script, "--exclude-files")))
			}
		}
		return nil
	}
	return &asked
}

// scopedSurvivors is the files with a survivor in the recorded run: in the leg,
// and among the ones found out of scope.
func scopedSurvivors(t *testing.T, dir string) (inScope, outOfScope []string) {
	t.Helper()
	tests, leg := recordedLeg(t, dir, scopedID)
	if leg.Error != "" || leg.Mutation == nil {
		t.Fatalf("the leg has no result: %+v", leg)
	}
	for _, m := range leg.Mutation.Surviving {
		inScope = append(inScope, m.File)
	}
	for _, m := range tests.OutOfScope {
		outOfScope = append(outOfScope, m.File)
	}
	return inScope, outOfScope
}

// TestFirstVerifyMutatesOnlyThePhasesFiles: b.go is left out of the run itself,
// not filtered from its result, so its survivor is nowhere in the record.
func TestFirstVerifyMutatesOnlyThePhasesFiles(t *testing.T) {
	check := func(t *testing.T, dir, argv string) {
		t.Helper()
		if !strings.Contains(argv, "--exclude-files") || !strings.Contains(argv, `b\.go`) || strings.Contains(argv, `a\.go`) {
			t.Errorf("gremlins was not told to leave out b.go and not a.go:\n%s", argv)
		}
		in, out := scopedSurvivors(t, dir)
		if !slices.Equal(in, []string{"internal/cmd/a.go"}) || len(out) != 0 {
			t.Errorf("survivors in %v, out of scope %v; want a.go's alone", in, out)
		}
		for _, f := range loadVerifyToml(t, dir, scopedID).Findings {
			if strings.Contains(f.Text, "b.go") || strings.Contains(f.Text, "c.go") {
				t.Errorf("a finding names a neighbour: %q", f.Text)
			}
		}
	}
	t.Run("attached", func(t *testing.T) {
		dir := scopedLegRepo(t, nil)
		argv := scopedGremlinsOnPath(t, "LIVED", false)
		runVerifyCapturing(t, scopedID)
		check(t, dir, argv())
	})
	t.Run("detached", func(t *testing.T) {
		dir := scopedLegRepo(t, detachTarget())
		rec := &detachRecorder{}
		rec.install(t)
		dispatchAndRecord(t, dir, scopedID)
		hostRan(t, rec.scripts[0])
		collectCapturing(t, scopedID)
		check(t, dir, rec.scripts[0])
	})
}

// TestSitesAndETACoverWhatGremlinsMutates: the phase's file alone, on every path
// that prints the block, and the whole package once the project's own config
// keeps the run from being held to files.
func TestSitesAndETACoverWhatGremlinsMutates(t *testing.T) {
	for _, mode := range []struct {
		name, host string
		args       []string
		target     *remote.Target
		unresolved bool
	}{
		{name: "attached", host: "local"},
		{name: "detach", host: "helicon", args: []string{"--detach"}, target: detachTarget()},
		{name: "skip-mutation", host: "local", args: []string{"--skip-mutation"}},
		{name: "skip-mutation, adapters unresolved", host: "local", args: []string{"--skip-mutation"}, unresolved: true},
	} {
		for _, tc := range []struct {
			name, config string
			sites        int
			eta          string
			reasons      int
		}{
			{"no gremlins config", "", 2, "20m", 0},
			{"a config that excludes nothing", "unleash:\n  tags: e2e\n", 2, "20m", 0},
			{"a config with exclude-files", "unleash:\n  exclude-files:\n    - generated\n", 8, "1h20m", 1},
		} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				dir := scopedLegRepo(t, mode.target)
				if tc.config != "" {
					writeScopeFile(t, dir, ".gremlins.yaml", tc.config)
				}
				// One mutant every ten minutes.
				if note := mutationtiming.RecordPackages(dir, mode.host, map[string]mutationtiming.Sample{
					"./internal/cmd": {Run: "r-1", At: time.Now().UTC(), ElapsedSec: 600, Mutants: 1, Workers: 3},
				}); note != "" {
					t.Fatalf("seed the history: %s", note)
				}
				scopedGremlinsOnPath(t, "LIVED", false)
				(&detachRecorder{}).install(t)
				if mode.unresolved {
					skipResolve(t, errors.New("helicon refused the grant"))
				}
				var out string
				if err := runCmdCapturing(t, &out, Verify(), append([]string{scopedID}, mode.args...)...); err != nil {
					t.Fatalf("verify: %v\n%s", err, out)
				}
				for _, want := range []string{
					fmt.Sprintf("  ./internal/cmd  %d sites\n", tc.sites),
					fmt.Sprintf("total %d sites\n", tc.sites),
					"ETA ~" + tc.eta + " ",
				} {
					if !strings.Contains(out, want) {
						t.Errorf("%q was not printed:\n%s", want, out)
					}
				}
				if n := strings.Count(out, "exclude-files"); n != tc.reasons {
					t.Errorf("the reason for whole packages was printed %d times, want %d:\n%s", n, tc.reasons, out)
				}
			})
		}
	}
}

// TestSitesFollowTheLegsPackages: a parent and a subpackage both in scope are
// counted once each, and a package where the phase changed only tests has no
// line, because the leg has no step for it.
func TestSitesFollowTheLegsPackages(t *testing.T) {
	dir := scopedLegRepo(t, nil)
	writeScopeFile(t, dir, "internal/other/x_test.go", "package other\n\nvar _ = 1 > 0\n")
	leg := []mutation.Adapter{&mutation.Gremlins{ProjectRoot: dir, FileScoped: true}}
	e, ok := buildGremlinsETA(dir, []string{"internal/cmd/a.go", "internal/cmd/sub/c.go", "internal/other/x_test.go"}, leg)
	if !ok {
		t.Fatal("no block for a leg with two files to mutate")
	}
	var got []string
	for _, l := range e.Block.Lines {
		got = append(got, fmt.Sprintf("%s %d", l.Package, l.Sites))
	}
	if want := []string{"./internal/cmd 2", "./internal/cmd/sub 2"}; !slices.Equal(got, want) || e.Block.TotalSites != 4 {
		t.Errorf("lines %v, total %d; want %v, total 4", got, e.Block.TotalSites, want)
	}
	if _, ok := buildGremlinsETA(dir, []string{"internal/other/x_test.go"}, leg); ok {
		t.Error("a block was built for a leg with nothing to mutate")
	}
}

// TestDetachRefusesATestsOnlyPhase: there is nothing for the host to mutate.
func TestDetachRefusesATestsOnlyPhase(t *testing.T) {
	dir := scopedLegRepo(t, detachTarget())
	mustGit(t, dir, "checkout", "-q", "base", "--", "internal/cmd/a.go")
	mustGit(t, dir, "commit", "-qm", "undo the edit to a.go")
	writeScopeFile(t, dir, "internal/cmd/a_test.go", "package cmd\n")
	if err := runCmd(t, Changes(), "record", scopedID, "t-1", "--files", "internal/cmd/a_test.go"); err != nil {
		t.Fatal(err)
	}
	rec := &detachRecorder{}
	rec.install(t)
	err := runCmd(t, Verify(), scopedID, "--detach")
	if err == nil || !strings.Contains(err.Error(), "nothing to mutate") {
		t.Errorf("err = %v, want a refusal: the phase has only a test file", err)
	}
	if len(rec.order) != 0 {
		t.Errorf("the host was touched: %v", rec.order)
	}
}

// TestProjectExclusionsKeepWholePackages: the project's exclusions stay in force
// because no flag replaces them, and an in-scope file no test reaches still has
// its survivors recorded.
func TestProjectExclusionsKeepWholePackages(t *testing.T) {
	dir := scopedLegRepo(t, nil)
	writeScopeFile(t, dir, ".gremlins.yaml", "unleash:\n  exclude-files: [b.go, sub/]\n")
	argv := scopedGremlinsOnPath(t, "NOT COVERED", true)
	runVerifyCapturing(t, scopedID)

	if got := argv(); strings.Contains(got, "--exclude-files") || !strings.Contains(got, wholeReport) {
		t.Errorf("argv = %q, want a whole-package run", got)
	}
	in, _ := scopedSurvivors(t, dir)
	_, leg := recordedLeg(t, dir, scopedID)
	if !slices.Equal(in, []string{"internal/cmd/a.go"}) || leg.FileResults["internal/cmd/a.go"].NotCovered != 1 {
		t.Errorf("survivors in %v, leg %+v; want a.go's uncovered survivor kept", in, leg.Mutation)
	}
}

// TestCollectLooksForTheReportsDispatchNamed: the record says which names the
// run wrote, not the project's gremlins config as it is at collect. A package
// deleted here since is collected too.
func TestCollectLooksForTheReportsDispatchNamed(t *testing.T) {
	exclude := func(t *testing.T, dir string) {
		writeScopeFile(t, dir, ".gremlins.yaml", "unleash:\n  exclude-files: [gen]\n")
	}
	remove := func(path string) func(*testing.T, string) {
		return func(t *testing.T, dir string) {
			if err := os.RemoveAll(filepath.Join(dir, path)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name          string
		before, since func(t *testing.T, dir string)
		want          string
	}{
		{"held to files", nil, nil, scopedReport},
		{"held to files, exclusions added since", nil, exclude, scopedReport},
		{"held to files, package deleted since", nil, remove("internal"), scopedReport},
		{"whole packages", exclude, nil, wholeReport},
		{"whole packages, exclusions dropped since", exclude, remove(".gremlins.yaml"), wholeReport},
		{"whole packages, package deleted since", exclude, remove("internal"), wholeReport},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := scopedLegRepo(t, detachTarget())
			if tc.before != nil {
				tc.before(t, dir)
			}
			rec := &detachRecorder{}
			rec.install(t)
			if run := dispatchAndRecord(t, dir, scopedID); run.FileScoped != (tc.want == scopedReport) {
				t.Errorf("file_scoped = %v for a run that writes %s", run.FileScoped, tc.want)
			}
			if tc.since != nil {
				tc.since(t, dir)
			}
			asked := hostRan(t, rec.scripts[0])
			collectCapturing(t, scopedID)

			if !slices.Equal(*asked, []string{tc.want}) {
				t.Errorf("collected %v, want %s", *asked, tc.want)
			}
			if in, _ := scopedSurvivors(t, dir); !slices.Equal(in, []string{"internal/cmd/a.go"}) {
				t.Errorf("survivors in %v, want a.go's", in)
			}
		})
	}
}

// TestCollectReadsAnOldRecordAsWholePackages: a run dispatched before there was
// file scoping has no file_scoped key, and wrote whole-package reports.
func TestCollectReadsAnOldRecordAsWholePackages(t *testing.T) {
	dir := scopedLegRepo(t, detachTarget())
	root := filepath.Join(dir, RootDirName)
	(&detachRecorder{}).install(t)
	run := dispatchAndRecord(t, dir, scopedID)
	if !strings.Contains(mustRead(t, filepath.Join(root, LocalFile)), "file_scoped = true") {
		t.Fatal("local.toml does not carry file_scoped")
	}
	run.FileScoped = false
	if err := localstore.ReplaceDetachedRun(root, dir, run.RunID, *run); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(mustRead(t, filepath.Join(root, LocalFile)), "file_scoped") {
		t.Fatal("a whole-package record still names file_scoped, so this is not an old one")
	}
	asked := hostRan(t, "gremlins unleash --output "+wholeReport)
	collectCapturing(t, scopedID)
	if !slices.Equal(*asked, []string{wholeReport}) {
		t.Errorf("collected %v, want %s", *asked, wholeReport)
	}
	if in, out := scopedSurvivors(t, dir); !slices.Equal(in, []string{"internal/cmd/a.go"}) || len(out) != 2 {
		t.Errorf("survivors in %v, out of scope %v; want a.go's, and both neighbours' filtered", in, out)
	}
}

// TestCollectTellsADeletionFromBeforeTheDispatch: a file the phase deleted was
// never on the host. It is listed as skipped, and its package is not looked for.
func TestCollectTellsADeletionFromBeforeTheDispatch(t *testing.T) {
	dir := scopedLegRepo(t, detachTarget())
	mustGit(t, dir, "rm", "-q", "internal/cmd/sub/c.go")
	mustGit(t, dir, "commit", "-qm", "phase deletes c.go")
	rec := &detachRecorder{}
	rec.install(t)
	dispatchAndRecord(t, dir, scopedID)
	if err := os.Remove(filepath.Join(dir, "internal/cmd/a.go")); err != nil {
		t.Fatal(err)
	}
	asked := hostRan(t, rec.scripts[0])
	collectCapturing(t, scopedID)

	if !slices.Equal(*asked, []string{scopedReport}) {
		t.Errorf("collected %v, want %s", *asked, scopedReport)
	}
	tests, leg := recordedLeg(t, dir, scopedID)
	if !slices.Equal(leg.Files, []string{"internal/cmd/a.go"}) || !verify.MeasuredFiles(tests)["internal/cmd/a.go"] {
		t.Errorf("leg files %v, rows %v; want a.go, measured", leg.Files, leg.FileResults)
	}
	var skipped []string
	for _, s := range tests.Skipped {
		skipped = append(skipped, s.File)
	}
	if !slices.Contains(skipped, "internal/cmd/sub/c.go") || slices.Contains(skipped, "internal/cmd/a.go") {
		t.Errorf("skipped %v, want c.go and not a.go", skipped)
	}
}

// TestDeletedSinceDispatchReportsAGitFailure: when git cannot say whether the
// host had a file, the collect stops, rather than leave the file's package out.
func TestDeletedSinceDispatchReportsAGitFailure(t *testing.T) {
	dir := scopedLegRepo(t, nil)
	src := &measuredSource{repoRoot: dir, tree: strings.Repeat("b", 40), files: map[string]sourceFile{}}
	if _, _, err := deletedSinceDispatch(src, []string{"internal/cmd/gone.go"}); err == nil || !strings.Contains(err.Error(), "internal/cmd/gone.go") {
		t.Errorf("err = %v, want one naming the file", err)
	}
}
