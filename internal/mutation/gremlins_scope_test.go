package mutation

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

const (
	// noSites holds nothing gremlins mutates by default; fiveSites holds five.
	noSites   = "package p\n\ntype T struct{ A int }\n"
	fiveSites = "package p\n\nfunc F(a int) int { a++; a++; a++; a++; a++; return a }\n"
)

// scopeSteps is the steps of a file-scoped run over files.
func scopeSteps(t *testing.T, root string, files ...string) []PackageStep {
	t.Helper()
	steps, err := (&Gremlins{ProjectRoot: root, FileScoped: true}).DetachSteps(files)
	if err != nil {
		t.Fatalf("DetachSteps(%v): %v", files, err)
	}
	return steps
}

// scopeRegexp is the --exclude-files value in a scoped step's argv.
func scopeRegexp(t *testing.T, s PackageStep) *regexp.Regexp {
	t.Helper()
	for i, a := range s.Argv {
		if a == "--exclude-files" && i+1 < len(s.Argv) {
			return regexp.MustCompile(s.Argv[i+1])
		}
	}
	t.Fatalf("no --exclude-files in %v", s.Argv)
	return nil
}

// TestScopePatternLeavesOnlyTheScopedFile puts each name in scope in turn. One
// turn alone would not do: "a.go" contains no sibling's name, so it cannot tell
// a dropped anchor, but ab.go beside b.go and a.go.go beside a.go can, and
// a_go.go is what an unquoted a.go.go matches.
func TestScopePatternLeavesOnlyTheScopedFile(t *testing.T) {
	names := []string{"a.go", "ab.go", "b.go", "a_go.go", "a.go.go", "x+(1).go"}
	below := []string{"sub/a.go", "sub/deeper/a.go", "testdata/a.go"}
	files := map[string]string{}
	for _, n := range append(append([]string{}, names...), below...) {
		files["p/"+n] = noSites
	}
	root := writeSiteFiles(t, files)
	for _, scoped := range names {
		re := scopeRegexp(t, scopeSteps(t, root, "p/"+scoped)[0])
		if re.MatchString(scoped) {
			t.Errorf("scope %s: %s leaves it out", scoped, re)
		}
		for _, n := range append(append([]string{}, names...), below...) {
			if n != scoped && !re.MatchString(n) {
				t.Errorf("scope %s: %s lets %s be mutated", scoped, re, n)
			}
		}
	}

	re := scopeRegexp(t, scopeSteps(t, root, "p/a.go", "p/b.go")[0])
	if re.MatchString("a.go") || re.MatchString("b.go") || !re.MatchString("ab.go") {
		t.Errorf("two files in scope: %s", re)
	}
}

func TestScopePatternLeavesTestFilesUnnamed(t *testing.T) {
	root := writeSiteFiles(t, map[string]string{"p/a.go": noSites, "p/b.go": noSites, "p/b_test.go": noSites, "p/notes.md": ""})
	re := scopeRegexp(t, scopeSteps(t, root, "p/a.go")[0]).String()
	if !strings.Contains(re, `b\.go`) {
		t.Errorf("%s does not name b.go", re)
	}
	for _, n := range []string{"b_test", "notes"} {
		if strings.Contains(re, n) {
			t.Errorf("%s names %s, which gremlins never mutates", re, n)
		}
	}
}

// TestRunAndDetachStepsBuildTheSameArgv pins the argv of every switch setting
// in full, and holds the attached run to the same one.
func TestRunAndDetachStepsBuildTheSameArgv(t *testing.T) {
	plain := func(report string, more ...string) []string {
		args := []string{"gremlins", "unleash", "--output", "reports/gremlins/" + report,
			"--timeout-coefficient", "30", "--workers", "2", "--test-cpu", "1"}
		return append(append(args, more...), "./p")
	}
	for _, tc := range []struct {
		name         string
		scoped, keep bool
		want         []string
		exit         string
	}{
		{"both off", false, false, plain("p.json"), "p.exit"},
		{"KeepUncovered", false, true, plain("p.json"), "p.exit"},
		{"FileScoped", true, false, plain("p.scoped.json", "--exclude-files", `(?s)^(?:b\.go|.+/.+)$`), "p.scoped.exit"},
		{"both on", true, true, plain("p.scoped.json", "--exclude-files", `(?s)^(?:b\.go|.+/.+)$`), "p.scoped.exit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeSiteFiles(t, map[string]string{"p/a.go": noSites, "p/b.go": noSites, "p/sub/c.go": noSites})
			g := &Gremlins{ProjectRoot: root, Workers: 2, FileScoped: tc.scoped, KeepUncovered: tc.keep}
			steps, err := g.DetachSteps([]string{"p/a.go"})
			if err != nil || len(steps) != 1 {
				t.Fatalf("DetachSteps = %+v, %v", steps, err)
			}
			if !reflect.DeepEqual(steps[0].Argv, tc.want) {
				t.Errorf("DetachSteps argv\n got %q\nwant %q", steps[0].Argv, tc.want)
			}
			if want := "reports/gremlins/" + tc.exit; steps[0].ExitRel != want {
				t.Errorf("ExitRel = %s, want %s", steps[0].ExitRel, want)
			}

			var ran [][]string
			orig := gremlinsBuildCmd
			t.Cleanup(func() { gremlinsBuildCmd = orig })
			gremlinsBuildCmd = func(_ *Gremlins, args []string) *exec.Cmd {
				ran = append(ran, args)
				return exec.Command("true")
			}
			if _, err := g.Run([]string{"p/a.go"}); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if want := [][]string{steps[0].Argv}; !reflect.DeepEqual(ran, want) {
				t.Errorf("Run spawned\n%q\nDetachSteps says\n%q", ran, want)
			}
		})
	}
}

// TestScopePatternSurvivesTheRemoteLauncher sends a pattern full of shell
// syntax to a host the way an attached leg does. The detached way is held by
// internal/cmd's TestDetachSequenceCarriesAScopedStep.
func TestScopePatternSurvivesTheRemoteLauncher(t *testing.T) {
	l := newFakeLegs(t)
	for _, f := range []string{"a/it's.go", `a/"q".go`, "a/$(id) `id`.go", "a/c,d.go", "a/*.go", "a/x+(1).go", "a/;&|.go"} {
		l.write(l.src, f, noSites)
	}
	l.host.Tool(t, "gremlins", `#!/bin/sh
printf '%s\0' gremlins "$@" > '`+l.file("argv")+`'
printf '{"files":[]}' > "$3"
`)
	g := l.adapter()
	g.FileScoped = true
	steps, err := g.DetachSteps([]string{"a/x.go"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Run([]string{"a/x.go"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(l.read(l.file("argv")), "\x00"), "\x00")
	if !reflect.DeepEqual(got, steps[0].Argv) {
		t.Errorf("gremlins on the host read\n%q\nwant\n%q", got, steps[0].Argv)
	}
}

// TestScopedRemoteRunReadsItsOwnReport: an attached leg on a host clears and
// fetches the report its step writes. The push carries in what earlier local
// runs left under reports/, where a project does not ignore it: a scoped report
// among them must be gone before its package runs, or it is read as this run's,
// and a whole-package one is not this run's to touch.
func TestScopedRemoteRunReadsItsOwnReport(t *testing.T) {
	const stale = `{"files":[{"file_name":"x.go","mutations":[{"type":"STALE","status":"LIVED","line":1,"column":1}]}]}`
	l := newFakeLegs(t)
	l.write(l.src, "a/x.go", fiveSites)
	l.write(l.src, "b/x.go", fiveSites)
	for _, stem := range []string{"a", "b", "a.scoped", "b.scoped"} {
		l.write(l.src, "reports/gremlins/"+stem+".json", stale)
	}
	// a reports one survivor; b exits clean and writes nothing.
	l.gremlins(`case "$out" in *b.scoped.json) ls reports/gremlins > '`+l.file("left")+`'; exit 0 ;; esac`, "echo FRESH")

	g := l.adapter()
	g.FileScoped, g.KeepUncovered = true, true
	rep, err := g.Run([]string{"a/x.go", "b/x.go"})
	if op := l.survivor(rep, err); op != "FRESH" || rep.Surviving[0].File != "a/x.go" {
		t.Errorf("survivor = %+v, want the one the host reported for a/x.go", rep.Surviving[0])
	}
	wantNotMeasured(t, rep, "b/x.go")
	if len(g.Unmeasured) != 1 || g.Unmeasured[0].Package != "./b" {
		t.Errorf("Unmeasured = %+v, want only ./b", g.Unmeasured)
	}
	if got := strings.Fields(l.read(l.file("left"))); !reflect.DeepEqual(got, []string{"a.json", "a.scoped.json", "b.json"}) {
		t.Errorf("reports on the host when b ran: %v, want b.scoped.json cleared and the whole-package ones kept", got)
	}
	for _, stem := range []string{"a", "b"} {
		if got := l.read(filepath.Join(l.src, "reports", "gremlins", stem+".json")); got != stale {
			t.Errorf("the local whole-package report %s.json was touched: %s", stem, got)
		}
	}
}

// TestScopeWithNothingMutableSpawnsNothing: a package in scope only through its
// tests or its testdata has no file to hold gremlins to.
func TestScopeWithNothingMutableSpawnsNothing(t *testing.T) {
	files := []string{"p/x_test.go", "p/testdata/x.go", "README.md"}
	root := writeSiteFiles(t, map[string]string{"p/y.go": fiveSites, files[0]: noSites, files[1]: fiveSites, files[2]: ""})
	for _, remoteRun := range []bool{false, true} {
		refuseGremlinsExec(t)
		rec := recordRemote(t, nil)
		g := &Gremlins{ProjectRoot: root, FileScoped: true}
		if remoteRun {
			g.Remote = helicon("/srv/dross")
		}
		if steps, err := g.DetachSteps(files); err != nil || len(steps) != 0 {
			t.Errorf("DetachSteps = %+v, %v; want no step", steps, err)
		}
		rep, err := g.Run(files)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(rep.NotMeasured) != 0 {
			t.Errorf("files gremlins never mutates are listed as not measured: %v", rep.NotMeasured)
		}
		if len(*rec) != 0 {
			t.Errorf("remote %v: commands were sent: %v", remoteRun, *rec)
		}
	}
	// Off, the tests still owe their package a run.
	steps, err := (&Gremlins{ProjectRoot: root}).DetachSteps(files)
	if err != nil || len(steps) != 1 || steps[0].Package != "./p" || len(steps[0].Files) != 0 {
		t.Errorf("unscoped DetachSteps = %+v, %v; want ./p with no files", steps, err)
	}
}

// bothWays runs check on the attached path and on a collect of the same thing.
// reports is each package's payload; a package in reports is also given exit 0,
// as is every package in clean, which has no report.
func bothWays(t *testing.T, newG func() *Gremlins, files []string, reports map[string]string, clean []string, check func(*testing.T, *Gremlins, *Report)) {
	t.Helper()
	t.Run("Run", func(t *testing.T) {
		defer fakeGremlinsPerPackage(t, reports)()
		g := newG()
		rep, err := g.Run(files)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		check(t, g, rep)
	})
	t.Run("Collect", func(t *testing.T) {
		g := newG()
		steps, err := g.DetachSteps(files)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range steps {
			payload, ok := reports[s.Package]
			if ok {
				writeStepReport(t, g.ProjectRoot, s, payload)
			}
			for _, c := range clean {
				ok = ok || c == s.Package
			}
			if ok {
				writeStepExit(t, g.ProjectRoot, s, "0")
			}
		}
		rep, err := g.Collect(steps, "helicon")
		if err != nil {
			t.Fatalf("Collect: %v", err)
		}
		check(t, g, rep)
	})
}

func wantNotMeasured(t *testing.T, rep *Report, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(rep.NotMeasured, want) {
		t.Errorf("NotMeasured = %v, want %v", rep.NotMeasured, want)
	}
}

func TestKeepUncoveredKeepsTheSurvivors(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		for _, keep := range []bool{false, true} {
			t.Run(fmt.Sprintf("scoped=%v keep=%v", scoped, keep), func(t *testing.T) {
				newG := func() *Gremlins {
					return &Gremlins{ProjectRoot: t.TempDir(), FileScoped: scoped, KeepUncovered: keep}
				}
				bothWays(t, newG, []string{"p/b.go"}, map[string]string{"./p": gremlinsAllNotCovered}, nil, func(t *testing.T, g *Gremlins, rep *Report) {
					if !keep {
						if rep.Survived != 0 || len(g.Unmeasured) != 1 || g.Unmeasured[0].Kind != UnmeasuredUncovered {
							t.Errorf("the skip changed: %+v, unmeasured %+v", rep, g.Unmeasured)
						}
						// Two survivors were just left out of the report.
						wantNotMeasured(t, rep, "p/b.go")
						return
					}
					if rep.Survived != 2 || rep.NotCovered != 2 || len(rep.Surviving) != 2 {
						t.Fatalf("want both survivors kept, got %+v", rep)
					}
					for _, m := range rep.Surviving {
						if m.File != "p/b.go" || !m.NotCovered {
							t.Errorf("survivor %+v, want a NOT COVERED one in p/b.go", m)
						}
					}
					if len(g.Unmeasured) != 0 {
						t.Errorf("a merged package is still listed as left out: %+v", g.Unmeasured)
					}
					wantNotMeasured(t, rep)
				})
			})
		}
	}
}

// TestCleanExitWithNoReport: gremlins writes nothing when it finds no mutant, so
// silence vouches only for a file with none in it.
func TestCleanExitWithNoReport(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		newG := func() *Gremlins {
			return &Gremlins{FileScoped: scoped, ProjectRoot: writeSiteFiles(t, map[string]string{"p/zero.go": noSites, "p/five.go": fiveSites})}
		}
		bothWays(t, newG, []string{"p/zero.go", "p/five.go", "p/gone.go"}, nil, []string{"./p"}, func(t *testing.T, _ *Gremlins, rep *Report) {
			wantNotMeasured(t, rep, "p/five.go", "p/gone.go")
		})
	}
}

// TestPredictedSitesOutweighTheSources: the counts a caller took at dispatch
// decide, whatever the file was edited into since.
func TestPredictedSitesOutweighTheSources(t *testing.T) {
	newG := func() *Gremlins {
		return &Gremlins{
			FileScoped:     true,
			ProjectRoot:    writeSiteFiles(t, map[string]string{"p/emptied.go": noSites, "p/filled.go": fiveSites, "p/unlisted.go": noSites}),
			PredictedSites: map[string]int{"p/emptied.go": 5, "./p/filled.go": 0},
		}
	}
	bothWays(t, newG, []string{"p/emptied.go", "p/filled.go", "p/unlisted.go"}, nil, []string{"./p"}, func(t *testing.T, _ *Gremlins, rep *Report) {
		wantNotMeasured(t, rep, "p/emptied.go", "p/unlisted.go")
	})
}

func TestRunCountsSitesBeforeItSpawns(t *testing.T) {
	g := scriptedGremlins(t, `printf 'package p\n' > p/a.go; exit 0`)
	g.ProjectRoot = writeSiteFiles(t, map[string]string{"p/a.go": fiveSites})
	_, rep, err := captureStderr(t, func() (*Report, error) { return g.Run([]string{"p/a.go"}) })
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(g.ProjectRoot, "p", "a.go")); err != nil || string(b) != "package p\n" {
		t.Fatalf("the source was not edited mid-run: %q, %v", b, err)
	}
	wantNotMeasured(t, rep, "p/a.go")
}

// TestUnvouchedPackageNamesOnlyItsOwnFiles: with no exit code, or a report that
// does not parse, even a file with no mutants in it cannot be called measured.
func TestUnvouchedPackageNamesOnlyItsOwnFiles(t *testing.T) {
	files := []string{"a/zero.go", "a/five.go", "b/c.go", "c/zero.go"}
	sources := map[string]string{files[0]: noSites, files[1]: fiveSites, files[2]: fiveSites, files[3]: noSites}

	t.Run("unreadable report", func(t *testing.T) {
		newG := func() *Gremlins { return &Gremlins{ProjectRoot: writeSiteFiles(t, sources), FileScoped: true} }
		reports := map[string]string{"./a": `{"files": [`, "./b": gremlinsCovered}
		bothWays(t, newG, files, reports, []string{"./c"}, func(t *testing.T, _ *Gremlins, rep *Report) {
			wantNotMeasured(t, rep, "a/zero.go", "a/five.go")
			if rep.Killed != 1 {
				t.Errorf("./b's result was lost: %+v", rep)
			}
		})
	})

	for name, code := range map[string]string{"no exit file": "", "unreadable exit file": "killed"} {
		t.Run(name, func(t *testing.T) {
			g := &Gremlins{ProjectRoot: writeSiteFiles(t, sources), FileScoped: true}
			steps, err := g.DetachSteps(files)
			if err != nil || len(steps) != 3 {
				t.Fatalf("DetachSteps = %+v, %v", steps, err)
			}
			if code != "" {
				writeStepExit(t, g.ProjectRoot, steps[0], code)
			}
			writeStepReport(t, g.ProjectRoot, steps[1], gremlinsCovered)
			writeStepExit(t, g.ProjectRoot, steps[2], "0")
			rep, err := g.Collect(steps, "helicon")
			if err != nil {
				t.Fatal(err)
			}
			wantNotMeasured(t, rep, "a/zero.go", "a/five.go")
		})
	}
}

// TestReportThatOmitsAFileDoesNotVouchForIt: a project config can exclude a
// handed file, and then the package's report is fine and that file was never
// touched. A file whose only mutants count towards nothing was.
func TestReportThatOmitsAFileDoesNotVouchForIt(t *testing.T) {
	const report = `{"files":[
{"file_name":"a.go","mutations":[{"line":3,"column":1,"type":"X","status":"KILLED"}]},
{"file_name":"unviable.go","mutations":[{"line":3,"column":1,"type":"X","status":"NOT VIABLE"}]},
{"file_name":"const.go","mutations":[{"line":3,"column":13,"type":"ARITHMETIC_BASE","status":"NOT COVERED"}]},
{"file_name":"skipped.go","mutations":[{"line":3,"column":1,"type":"X","status":"SKIPPED"}]}]}`
	newG := func() *Gremlins {
		return &Gremlins{ProjectRoot: writeSiteFiles(t, map[string]string{
			"p/a.go": fiveSites, "p/unviable.go": fiveSites, "p/const.go": "package p\n\nconst C = 1 + 2\n",
			"p/skipped.go": fiveSites, "p/omitted.go": fiveSites, "p/zero.go": noSites,
		})}
	}
	files := []string{"p/a.go", "p/unviable.go", "p/const.go", "p/skipped.go", "p/omitted.go", "p/zero.go"}
	bothWays(t, newG, files, map[string]string{"./p": report}, nil, func(t *testing.T, _ *Gremlins, rep *Report) {
		if rep.NotCovered != 0 {
			t.Fatalf("the const mutant was not dropped, so it proves nothing here: %+v", rep)
		}
		wantNotMeasured(t, rep, "p/skipped.go", "p/omitted.go")
	})
}

// recordedScopePattern is the --exclude-files value edges-scoped.gremlins.json
// was recorded with: edges.go alone in scope, otherwise as the header of
// sitecount_oracle_test.go says. A builder that writes anything else makes the
// recording evidence about a pattern nobody uses; record it again.
const recordedScopePattern = `(?s)^(?:gen\.go|tagged\.go|.+/.+)$`

func TestScopedReportHoldsOnlyTheScopedFile(t *testing.T) {
	if got := scopeRegexp(t, scopeSteps(t, siteOracleDir, "edges/edges.go")[0]).String(); got != recordedScopePattern {
		t.Errorf("the builder writes %s, the report was recorded with %s: record it again", got, recordedScopePattern)
	}
	recorded := oracleSites(t, "edges-scoped.gremlins.json")
	for i := range recorded {
		if recorded[i].File != "edges.go" {
			t.Errorf("the report has a row in %s", recorded[i].File)
		}
		recorded[i].File = "edges/" + recorded[i].File
	}
	count, err := CountFileSites(siteOracleDir, []string{"edges/edges.go"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range siteDiff(recorded, count.Positions) {
		t.Error(d)
	}
	if count.Sites != len(recorded) || count.Sites == 0 {
		t.Errorf("CountFileSites = %d, gremlins reports %d rows", count.Sites, len(recorded))
	}
}

func TestCountFileSitesCountsTheNamedFilesOnly(t *testing.T) {
	root := writeSiteFiles(t, map[string]string{
		"p/a.go": fiveSites, "p/b.go": fiveSites, "p/sub/c.go": fiveSites, "p/a_test.go": fiveSites,
		"q/d.go": "package q\n\nfunc G(a int) int { return a - 1 }\n", "p/broken.go": "package p\n\nfunc B( {\n",
	})
	got, err := CountFileSites(root, []string{"p/a.go", "./p/a.go", "p/a_test.go", "q/d.go", "README.md"})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"INCREMENT_DECREMENT": 5, "ARITHMETIC_BASE": 1, "INVERT_NEGATIVES": 1}; got.Sites != 7 || !reflect.DeepEqual(got.PerOp, want) {
		t.Errorf("CountFileSites = %d %v, want 7 %v", got.Sites, got.PerOp, want)
	}
	for file, names := range map[string]string{"p/broken.go": "p/broken.go:3", "p/gone.go": "p/gone.go", "/abs.go": "/abs.go"} {
		got, err := CountFileSites(root, []string{"p/a.go", file})
		if err == nil || !strings.Contains(err.Error(), names) {
			t.Errorf("%s: error %v, want one naming %s", file, err, names)
		}
		if got.Sites != 0 {
			t.Errorf("%s: a partial count came back with the error: %+v", file, got)
		}
	}
}

// TestScopedFailureNamesNoSibling: the invocation goes into the error, and the
// error into tests.json. Two hundred file names there would bury the cause.
func TestScopedFailureNamesNoSibling(t *testing.T) {
	files := map[string]string{"p/a.go": fiveSites, "p/a_test.go": noSites}
	for i := 0; i < 200; i++ {
		files[fmt.Sprintf("p/sibling%03d.go", i)] = noSites
	}
	root := writeSiteFiles(t, files)
	check := func(t *testing.T, err error, cause string) {
		t.Helper()
		if err == nil {
			t.Fatal("the failed package gave no error")
		}
		for _, want := range []string{cause, "--exclude-files <200 names>"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the error does not say %q:\n%.2000s", want, err)
			}
		}
		if strings.Contains(err.Error(), "sibling") {
			t.Errorf("the error names the files left out:\n%.2000s", err)
		}
	}

	t.Run("failed before its report", func(t *testing.T) {
		g := scriptedGremlins(t, "exit 1")
		g.ProjectRoot, g.FileScoped = root, true
		_, _, err := captureStderr(t, func() (*Report, error) { return g.Run([]string{"p/a.go"}) })
		check(t, err, "package ./p: gremlins exited 1")
	})

	t.Run("did not start", func(t *testing.T) {
		orig := gremlinsBuildCmd
		t.Cleanup(func() { gremlinsBuildCmd = orig })
		gremlinsBuildCmd = func(_ *Gremlins, args []string) *exec.Cmd {
			return exec.Command("/nonexistent/dross-gremlins", args[1:]...)
		}
		g := &Gremlins{ProjectRoot: root, FileScoped: true}
		_, _, err := captureStderr(t, func() (*Report, error) { return g.Run([]string{"p/a.go"}) })
		check(t, err, "did not start")
	})
}

// TestScopeOfAPackageThatIsGone: a detached run is collected from steps derived
// again, and by then its package may be deleted here. A directory that is there
// and cannot be listed is another matter, because a pattern that names nothing
// would mutate all of it.
func TestScopeOfAPackageThatIsGone(t *testing.T) {
	root := writeSiteFiles(t, map[string]string{"file": ""})
	steps := scopeSteps(t, root, "gone/a.go")
	if len(steps) != 1 || steps[0].ReportRel != "reports/gremlins/gone.scoped.json" {
		t.Errorf("steps = %+v, want gone's scoped report", steps)
	}
	if steps, err := (&Gremlins{ProjectRoot: root, FileScoped: true}).DetachSteps([]string{"file/a.go"}); err == nil {
		t.Errorf("file/a.go was scoped without its directory: %+v", steps)
	}
	// No file derives such a package today, so the refusal is asked directly.
	if s, err := scopeExclusion(root, "./../p", nil); err == nil {
		t.Errorf("a package outside the project was scoped: %+v", s)
	}
}

func TestScopeRefusesANameNoPatternCanHold(t *testing.T) {
	root := writeSiteFiles(t, map[string]string{"p/a.go": noSites})
	if err := os.WriteFile(filepath.Join(root, "p", "\xff.go"), nil, 0o644); err != nil {
		t.Skipf("this filesystem takes no such name: %v", err)
	}
	_, err := (&Gremlins{ProjectRoot: root, FileScoped: true}).DetachSteps([]string{"p/a.go"})
	if err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Errorf("DetachSteps = %v, want a refusal naming UTF-8", err)
	}
}
