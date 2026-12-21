package mutation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const salvageRun = "r-1"

// legLog writes the log of a leg, one mark or line at a time.
type legLog struct{ strings.Builder }

func (l *legLog) mark(at int, kind, rest string) {
	fmt.Fprintf(l, "%s %s %s %d%s\n", logMarkVersion, salvageRun, kind, at, rest)
}
func (l *legLog) start(at int, pkg string) { l.mark(at, "start", " "+strconv.Quote(pkg)) }
func (l *legLog) beat(at int)              { l.mark(at, "beat", "") }
func (l *legLog) end(at int, pkg string, code int, reported string) {
	l.mark(at, "end", fmt.Sprintf(" %d %s %s", code, reported, strconv.Quote(pkg)))
}

// results writes one line per site, all with the same status.
func (l *legLog) results(status string, sites ...Site) {
	for _, s := range sites {
		fmt.Fprintf(l, "%12s %s at %s:%d:%d\n", status, s.Op, s.File, s.Line, s.Column)
	}
}

// tree is the measured sources by path.
type tree map[string]string

func (tr tree) read(file string) ([]byte, bool, error) {
	src, ok := tr[file]
	return []byte(src), ok, nil
}

// sites are file's, named as gremlins names them: relative to the package.
func (tr tree) sites(t *testing.T, pkg, name string) []Site {
	t.Helper()
	sites, err := SourceSites(name, []byte(tr[inPackage(pkg, name)]))
	if err != nil {
		t.Fatal(err)
	}
	return sites
}

// scoped is a file-scoped step, whole one that mutates its whole package.
func scoped(pkg string, files ...string) PackageStep {
	return PackageStep{Package: pkg, Files: files, scope: scopePattern{regex: "x"}}
}
func whole(pkg string, files ...string) PackageStep { return PackageStep{Package: pkg, Files: files} }

func (l *legLog) salvage(tr tree, cutShort bool, steps ...PackageStep) Salvaged {
	return SalvageLog(LogSalvage{Log: ParseGremlinsLog([]byte(l.String()), salvageRun), Steps: steps, Source: tr.read, CutShort: cutShort})
}

// wantFinished fails unless exactly these files are finished, and every other one
// has a reason that contains its entry in why.
func wantFinished(t *testing.T, got Salvaged, finished []string, why map[string]string) {
	t.Helper()
	if !slices.Equal(got.Finished, finished) {
		t.Errorf("finished = %q, want %q (unfinished: %v)", got.Finished, finished, got.Unfinished)
	}
	left := map[string]string{}
	for _, u := range got.Unfinished {
		left[u.File] = u.Reason
	}
	for f, want := range why {
		if reason, ok := left[f]; !ok || !strings.Contains(reason, want) {
			t.Errorf("%s is unfinished because %q, want %q", f, reason, want)
		}
	}
	if len(left) != len(why) {
		t.Errorf("unfinished = %v, want reasons for %d files", got.Unfinished, len(why))
	}
	for f := range got.Report.Files {
		if !slices.Contains(finished, f) {
			t.Errorf("the report has a row for %s, which is not finished", f)
		}
	}
}

const twelveSites = "package p\n\nfunc F(a int) int {\n\ta++\n\ta++\n\ta++\n\ta++\n\ta++\n\ta++\n\ta++\n\ta++\n\ta++\n\ta++\n\ta++\n\ta++\n\treturn a\n}\n"

func TestSalvageNeedsAResultForEveryMutant(t *testing.T) {
	tr := tree{"p/a.go": twelveSites, "p/b.go": twelveSites}
	for _, tc := range []struct {
		name string
		last string // the twelfth result of a.go; empty for none
		why  string
	}{
		{"none", "", "1 of its 12 mutants have no result"},
		{"killed", "KILLED", ""},
		{"not viable", "NOT VIABLE", ""},
		{"skipped", "SKIPPED", "1 of its mutants were not tried"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := tr.sites(t, "./p", "a.go"), tr.sites(t, "./p", "b.go")
			if len(a) != 12 {
				t.Fatalf("the fixture has %d sites", len(a))
			}
			var l legLog
			l.start(1000, "./p")
			for i := range 11 {
				l.results("KILLED", a[i], b[i])
			}
			l.results("LIVED", b[11])
			if tc.last != "" {
				l.results(tc.last, a[11])
			}
			l.beat(1010)
			l.beat(1200) // and then the host went
			got := l.salvage(tr, true, scoped("./p", "p/a.go", "p/b.go"))
			if tc.why != "" {
				wantFinished(t, got, []string{"p/b.go"}, map[string]string{"p/a.go": tc.why})
			} else {
				wantFinished(t, got, []string{"p/a.go", "p/b.go"}, nil)
				killed := 12
				if tc.last == "NOT VIABLE" {
					killed = 11 // it is a result, and counts for nothing
				}
				if row := got.Report.Files["p/a.go"]; row != (FileStat{Killed: killed}) {
					t.Errorf("a.go = %+v, want %d killed", row, killed)
				}
			}
			if row := got.Report.Files["p/b.go"]; row != (FileStat{Killed: 11, Survived: 1}) {
				t.Errorf("b.go = %+v, want 11 killed, 1 survived", row)
			}
		})
	}
}

func TestSalvageDoesNotBelieveTheLastMoments(t *testing.T) {
	tr := tree{"p/a.go": fiveSites}
	a := tr.sites(t, "./p", "a.go")
	for _, status := range []string{"KILLED", "LIVED"} {
		for before, done := range map[int]bool{119: false, 120: true, 121: true} {
			for _, closed := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %ds before, closed %v", status, before, closed), func(t *testing.T) {
					var l legLog
					l.start(1000, "./p")
					l.results("KILLED", a[:4]...)
					l.beat(1500)
					l.results(status, a[4])
					l.beat(2000 - before) // the result is no later than this
					if closed {
						l.end(2000-before+5, "./p", 0, "yes")
					}
					l.beat(2000)
					got := l.salvage(tr, true, scoped("./p", "p/a.go"))
					if done {
						wantFinished(t, got, []string{"p/a.go"}, nil)
					} else {
						wantFinished(t, got, nil, map[string]string{"p/a.go": "1 of its results came in the last 2m0s"})
					}
				})
			}
		}
	}
	t.Run("no mark after it", func(t *testing.T) {
		var l legLog
		l.start(1000, "./p")
		l.beat(2000)
		l.results("KILLED", a...)
		wantFinished(t, l.salvage(tr, true, scoped("./p", "p/a.go")), nil, map[string]string{"p/a.go": "5 of its results came"})
	})
	t.Run("a log shorter than the window", func(t *testing.T) {
		var l legLog
		l.start(1000, "./p")
		l.results("KILLED", a...)
		l.beat(1010)
		l.end(1015, "./p", 0, "yes")
		l.beat(1119)
		wantFinished(t, l.salvage(tr, true, scoped("./p", "p/a.go")), nil, map[string]string{"p/a.go": "5 of its results came"})
	})
}

// TestSalvageWindowIsTheFailedPackagesOwn, when the leg went on after it. A leg
// that ended early has one for everything.
func TestSalvageWindowIsTheFailedPackagesOwn(t *testing.T) {
	tr := tree{"a/early.go": fiveSites, "a/late.go": fiveSites, "b/f.go": fiveSites, "c/f.go": fiveSites}
	log := func(more bool) *legLog {
		var l legLog
		l.start(1000, "./a")
		l.results("KILLED", tr.sites(t, "./a", "early.go")...)
		l.beat(1010)
		l.beat(1500)
		l.results("KILLED", tr.sites(t, "./a", "late.go")...)
		l.beat(1510)
		l.end(1512, "./a", 137, "no")
		l.start(1513, "./b")
		l.results("KILLED", tr.sites(t, "./b", "f.go")...)
		l.beat(1520)
		if more {
			l.end(1521, "./b", 0, "yes")
			l.start(1522, "./c")
			l.results("LIVED", tr.sites(t, "./c", "f.go")...)
			l.end(1530, "./c", 0, "yes")
		}
		return &l
	}
	steps := []PackageStep{scoped("./a", "a/early.go", "a/late.go"), scoped("./b", "b/f.go"), scoped("./c", "c/f.go")}

	wantFinished(t, log(true).salvage(tr, false, steps...), []string{"a/early.go", "b/f.go", "c/f.go"},
		map[string]string{"a/late.go": "came in the last"})
	wantFinished(t, log(false).salvage(tr, true, steps...), []string{"a/early.go"},
		map[string]string{"a/late.go": "came in the last", "b/f.go": "came in the last", "c/f.go": "never started"})
}

// TestSalvageOfAPackageOverItsThreshold: gremlins exits non-zero after a full
// report when the score is under a configured threshold. Nothing failed.
func TestSalvageOfAPackageOverItsThreshold(t *testing.T) {
	tr := tree{"p/a.go": fiveSites}
	var l legLog
	l.start(1000, "./p")
	l.results("LIVED", tr.sites(t, "./p", "a.go")...)
	l.end(1010, "./p", 10, "yes")
	wantFinished(t, l.salvage(tr, false, scoped("./p", "p/a.go")), []string{"p/a.go"}, nil)
}

func TestSalvageWithAClockSetBack(t *testing.T) {
	tr := tree{"p/before.go": fiveSites, "p/after.go": fiveSites, "p/last.go": fiveSites}
	for _, back := range []int{0, 50, 300, 3000} {
		var l legLog
		l.start(5000, "./p")
		l.results("KILLED", tr.sites(t, "./p", "before.go")...)
		l.beat(5010)
		// The clock goes back here.
		l.beat(5020 - back)
		l.results("KILLED", tr.sites(t, "./p", "after.go")...)
		l.beat(5030 - back)
		l.beat(5150 - back)
		l.results("KILLED", tr.sites(t, "./p", "last.go")...)
		l.beat(5160 - back)
		got := l.salvage(tr, true, scoped("./p", "p/before.go", "p/after.go", "p/last.go"))
		// before.go is 150s before the end, and the clock says less.
		if back == 0 {
			wantFinished(t, got, []string{"p/before.go", "p/after.go"}, map[string]string{"p/last.go": "came in the last"})
		} else {
			wantFinished(t, got, []string{"p/after.go"}, map[string]string{"p/before.go": "came in the last", "p/last.go": "came in the last"})
		}
	}
}

func TestSalvageOfAnOddResultCostsItsFileOnly(t *testing.T) {
	tr := tree{"p/a.go": fiveSites, "p/b.go": fiveSites, "p/none.go": noSites}
	a := tr.sites(t, "./p", "a.go")
	moved := a[0]
	moved.Column++
	other := a[0]
	other.Op = "ARITHMETIC_BASE"
	stray := a[0]
	stray.File = "none.go"
	for _, tc := range []struct {
		name     string
		odd      Site
		file, is string
	}{
		{"no site there", moved, "p/a.go", "no such mutant"},
		{"another operator there", other, "p/a.go", "no such mutant"},
		{"the same mutant twice", a[0], "p/a.go", "two results"},
		{"in a file with no mutants", stray, "p/none.go", "no such mutant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var l legLog
			l.start(1000, "./p")
			l.results("KILLED", a...)
			l.results("KILLED", tc.odd)
			l.results("KILLED", tr.sites(t, "./p", "b.go")...)
			l.end(1010, "./p", 0, "yes")
			files := []string{"p/a.go", "p/b.go", "p/none.go"}
			got := l.salvage(tr, false, scoped("./p", files...))
			wantFinished(t, got, slices.DeleteFunc(files, func(f string) bool { return f == tc.file }), map[string]string{tc.file: tc.is})
		})
	}
}

func TestSalvageStopsAtAMutationError(t *testing.T) {
	tr := tree{"p/a.go": fiveSites, "p/b.go": fiveSites, "q/c.go": fiveSites}
	for _, what := range []string{"apply", "restore"} {
		var l legLog
		l.start(1000, "./p")
		l.results("KILLED", tr.sites(t, "./p", "a.go")...)
		// As gremlins prints it, with no newline at its end.
		l.WriteString("ERROR: failed to " + what + " mutation at b.go:3:24 - RUNNABLE\n\topen b.go: no space left on device")
		l.beat(1005)
		l.results("KILLED", tr.sites(t, "./p", "b.go")...)
		l.end(1010, "./p", 0, "yes")
		l.start(1011, "./q")
		l.results("KILLED", tr.sites(t, "./q", "c.go")...)
		l.end(1020, "./q", 0, "yes")
		wantFinished(t, l.salvage(tr, false, scoped("./p", "p/a.go", "p/b.go"), scoped("./q", "q/c.go")),
			[]string{"p/a.go", "q/c.go"}, map[string]string{"p/b.go": "5 of its 5 mutants have no result"})
	}
}

// summary is what gremlins ends a package with.
func summary(killed, lived int) string {
	return fmt.Sprintf("\nMutation testing completed in 3 seconds\nKilled: %d, Lived: %d, Not covered: 0\n"+
		"Timed out: 0, Not viable: 0, Skipped: 0\nTest efficacy: 100.00%%\nMutator coverage: 100.00%%\n", killed, lived)
}

func TestSalvageWithAProjectConfig(t *testing.T) {
	const disagrees, noReport = "not the ones gremlins counted", "did not end with a report"
	for _, tc := range []struct {
		name string
		lay  func(l *legLog, a, extra []Site)
		done bool
		why  string
	}{
		{"totals agree", func(l *legLog, a, extra []Site) {
			l.results("KILLED", a...)
			l.results("LIVED", extra...) // from an operator the config turned on
			l.WriteString(summary(5, 1))
			l.end(1010, "./p", 0, "yes")
		}, true, ""},
		{"the results of one status are not printed", func(l *legLog, a, extra []Site) {
			l.results("KILLED", a...)
			l.WriteString(summary(5, 1))
			l.end(1010, "./p", 0, "yes")
		}, false, disagrees},
		{"silent", func(l *legLog, a, extra []Site) { l.end(1010, "./p", 0, "yes") }, false, disagrees},
		{"no report", func(l *legLog, a, extra []Site) {
			l.results("KILLED", a...)
			l.WriteString(summary(5, 0))
			l.end(1010, "./p", 1, "no")
		}, false, noReport},
		{"never ended", func(l *legLog, a, extra []Site) {
			l.results("KILLED", a...)
			l.WriteString(summary(5, 0))
			l.beat(1010)
		}, false, noReport},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := tree{"p/a.go": fiveSites, "p/none.go": noSites, ".gremlins.yaml": "unleash: {}\n"}
			a := tr.sites(t, "./p", "a.go")
			extra := a[0]
			extra.Op, extra.Column = "INVERT_LOGICAL", 1
			var l legLog
			l.start(1000, "./p")
			tc.lay(&l, a, []Site{extra})
			got := l.salvage(tr, false, scoped("./p", "p/a.go", "p/none.go"))
			if tc.done {
				wantFinished(t, got, []string{"p/a.go", "p/none.go"}, nil)
				if row := got.Report.Files["p/a.go"]; row != (FileStat{Killed: 5, Survived: 1}) {
					t.Errorf("a.go = %+v, want 5 killed, 1 survived", row)
				}
			} else {
				wantFinished(t, got, nil, map[string]string{"p/a.go": tc.why, "p/none.go": tc.why})
			}
		})
	}
	t.Run("the config left the file out", func(t *testing.T) {
		tr := tree{"p/a.go": fiveSites, "p/b.go": fiveSites, ".gremlins.toml": ""}
		var l legLog
		l.start(1000, "./p")
		l.results("KILLED", tr.sites(t, "./p", "a.go")...)
		l.WriteString(summary(5, 0))
		l.end(1010, "./p", 0, "yes")
		wantFinished(t, l.salvage(tr, false, scoped("./p", "p/a.go", "p/b.go")), []string{"p/a.go"}, map[string]string{"p/b.go": "has no result"})
	})
}

// TestSalvageOfASilentLogIsNeverClean, whatever silenced it.
func TestSalvageOfASilentLogIsNeverClean(t *testing.T) {
	tr := tree{"p/a.go": fiveSites}
	var l legLog
	l.start(1000, "./p")
	l.end(1010, "./p", 0, "yes")
	got := l.salvage(tr, false, scoped("./p", "p/a.go"))
	wantFinished(t, got, nil, map[string]string{"p/a.go": "5 of its 5 mutants have no result"})
	if !reflect.DeepEqual(got.Report, &Report{Tool: "gremlins"}) {
		t.Errorf("report = %+v, want an empty one", got.Report)
	}
}

func TestSalvageOfAFileWithNoMutants(t *testing.T) {
	tr := tree{"p/none.go": noSites, "p/a.go": fiveSites}
	a := tr.sites(t, "./p", "a.go")
	for _, tc := range []struct {
		name     string
		cutShort bool
		lay      func(l *legLog)
		why      string // of none.go
	}{
		{"closed with 0", false, func(l *legLog) { l.start(1000, "./p"); l.end(1010, "./p", 0, "no") }, ""},
		{"a result that can be believed", true, func(l *legLog) {
			l.start(1000, "./p")
			l.results("KILLED", a[0])
			l.beat(1010)
			l.beat(1200)
		}, ""},
		{"only a late result", true, func(l *legLog) {
			l.start(1000, "./p")
			l.beat(1150)
			l.results("KILLED", a[0])
			l.beat(1200)
		}, "failed before any result"},
		{"failed", false, func(l *legLog) { l.start(1000, "./p"); l.end(1010, "./p", 1, "no") }, "failed before any result"},
		{"never ran", true, func(l *legLog) { l.beat(1000) }, "never started"},
		{"no log at all", true, func(l *legLog) {}, "never started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var l legLog
			tc.lay(&l)
			got := l.salvage(tr, tc.cutShort, scoped("./p", "p/none.go"))
			if tc.why == "" {
				wantFinished(t, got, []string{"p/none.go"}, nil)
			} else {
				wantFinished(t, got, nil, map[string]string{"p/none.go": tc.why})
			}
		})
	}
}

func TestSalvageNeedsTheMeasuredSource(t *testing.T) {
	tr := tree{"p/a.go": fiveSites, "p/broken.go": "package p\n\nfunc B( {\n"}
	var l legLog
	l.start(1000, "./p")
	for _, f := range []string{"a.go", "broken.go", "gone.go", "unread.go"} {
		for _, s := range tr.sites(t, "./p", "a.go") {
			s.File = f
			l.results("KILLED", s)
		}
	}
	l.end(1010, "./p", 0, "yes")
	got := SalvageLog(LogSalvage{
		Log:   ParseGremlinsLog([]byte(l.String()), salvageRun),
		Steps: []PackageStep{scoped("./p", "p/a.go", "p/broken.go", "p/gone.go", "p/unread.go")},
		Source: func(file string) ([]byte, bool, error) {
			if file == "p/unread.go" {
				return nil, false, errors.New("git says no")
			}
			return tr.read(file)
		},
	})
	wantFinished(t, got, []string{"p/a.go"}, map[string]string{
		"p/broken.go": "p/broken.go:3", "p/gone.go": "not in the measured tree", "p/unread.go": "git says no",
	})
}

// TestSalvageWhenTheConfigCannotBeLookedFor: it may be there, so the sources are
// not enough.
func TestSalvageWhenTheConfigCannotBeLookedFor(t *testing.T) {
	tr := tree{"p/a.go": fiveSites}
	var l legLog
	l.start(1000, "./p")
	l.results("KILLED", tr.sites(t, "./p", "a.go")...)
	l.end(1010, "./p", 0, "yes")
	got := SalvageLog(LogSalvage{
		Log: ParseGremlinsLog([]byte(l.String()), salvageRun), Steps: []PackageStep{scoped("./p", "p/a.go")},
		Source: func(file string) ([]byte, bool, error) {
			if slices.Contains(GremlinsConfigNames, file) {
				return nil, false, errors.New("git says no")
			}
			return tr.read(file)
		},
	})
	wantFinished(t, got, nil, map[string]string{"p/a.go": "not the ones gremlins counted"})
}

func TestSalvageOfAPackageLoggedTwice(t *testing.T) {
	tr := tree{"p/a.go": fiveSites}
	var l legLog
	for range 2 {
		l.start(1000, "./p")
		l.results("KILLED", tr.sites(t, "./p", "a.go")...)
		l.end(1010, "./p", 0, "yes")
	}
	wantFinished(t, l.salvage(tr, false, scoped("./p", "p/a.go")), nil, map[string]string{"p/a.go": "more than once"})
}

// TestSalvageOfAFileTwoPackagesMutate: a whole-package step takes in the
// packages below it. Its results are then what Collect makes of both reports.
func TestSalvageOfAFileTwoPackagesMutate(t *testing.T) {
	tr := tree{"a/x.go": fiveSites, "a/b/y.go": fiveSites, "ab/z.go": fiveSites}
	x, y, z := tr.sites(t, "./a", "x.go"), tr.sites(t, "./a", "b/y.go"), tr.sites(t, "./ab", "z.go")
	inner := tr.sites(t, "./a/b", "y.go")
	log := func(outer []Site) *legLog {
		var l legLog
		l.start(1000, "./a")
		l.results("KILLED", x...)
		l.results("LIVED", outer...)
		l.end(1010, "./a", 0, "yes")
		l.start(1011, "./a/b")
		l.results("KILLED", inner...)
		l.end(1020, "./a/b", 0, "yes")
		l.start(1021, "./ab")
		l.results("KILLED", z...)
		l.end(1030, "./ab", 0, "yes")
		return &l
	}
	steps := []PackageStep{whole("./a", "a/x.go"), whole("./a/b", "a/b/y.go"), whole("./ab", "ab/z.go")}

	wantFinished(t, log(y[:4]).salvage(tr, false, steps...), []string{"a/x.go", "ab/z.go"},
		map[string]string{"a/b/y.go": "1 of its 5 mutants have no result"})

	got := log(y).salvage(tr, false, steps...)
	wantFinished(t, got, []string{"a/x.go", "a/b/y.go", "ab/z.go"}, nil)

	reports := map[string]string{}
	for _, s := range []struct {
		pkg, status string
		sites       []Site
	}{{"./a", "KILLED", x}, {"./a", "LIVED", y}, {"./a/b", "KILLED", inner}, {"./ab", "KILLED", z}} {
		var rows []string
		for _, m := range s.sites {
			rows = append(rows, fmt.Sprintf(`{"type":%q,"status":%q,"line":%d,"column":%d}`, m.Op, s.status, m.Line, m.Column))
		}
		if reports[s.pkg] != "" {
			reports[s.pkg] += ","
		}
		reports[s.pkg] += fmt.Sprintf(`{"file_name":%q,"mutations":[%s]}`, s.sites[0].File, strings.Join(rows, ","))
	}
	root := writeSiteFiles(t, tr)
	for i := range steps {
		steps[i].ReportRel = filepath.Join("reports", sanitizePkg(steps[i].Package)+".json")
		if err := os.MkdirAll(filepath.Join(root, "reports"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, steps[i].ReportRel), []byte(`{"files":[`+reports[steps[i].Package]+`]}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := (&Gremlins{ProjectRoot: root, KeepUncovered: true}).Collect(steps, "h")
	if err != nil {
		t.Fatal(err)
	}
	if row := want.Files["a/b/y.go"]; row != (FileStat{Killed: 5, Survived: 5}) {
		t.Fatalf("Collect has %+v for the shared file", row)
	}
	if !reflect.DeepEqual(got.Report, want) {
		t.Errorf("salvaged %+v\ncollected %+v", got.Report, want)
	}
}

// TestSalvageLeavesOutFilesNobodyAskedFor: a whole-package step logs the results
// of files outside the phase too.
func TestSalvageLeavesOutFilesNobodyAskedFor(t *testing.T) {
	tr := tree{"a/x.go": fiveSites, "a/other.go": fiveSites}
	var l legLog
	l.start(1000, "./a")
	l.results("LIVED", tr.sites(t, "./a", "other.go")...)
	l.results("KILLED", tr.sites(t, "./a", "x.go")...)
	l.end(1010, "./a", 0, "yes")
	got := l.salvage(tr, false, whole("./a", "a/x.go"))
	wantFinished(t, got, []string{"a/x.go"}, nil)
	if got.Report.Killed != 5 || got.Report.Survived != 0 || len(got.Report.Surviving) != 0 {
		t.Errorf("report = %+v, want x.go's five and nothing else", got.Report)
	}
}

// TestSalvagedReportIsTheCollectedOne: gremlins wrote this log and this report in
// one run (sitecount_oracle_test.go says how).
func TestSalvagedReportIsTheCollectedOne(t *testing.T) {
	steps := scopeSteps(t, siteOracleDir, "edges/edges.go")
	report, err := os.ReadFile(filepath.Join(siteOracleDir, "edges-scoped.gremlins.json"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(siteOracleDir, "edges-scoped.gremlins.log"))
	if err != nil {
		t.Fatal(err)
	}
	source := func(file string) ([]byte, bool, error) {
		src, err := os.ReadFile(filepath.Join(siteOracleDir, file))
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return src, err == nil, err
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(steps[0].ReportRel)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, steps[0].ReportRel), report, 0o644); err != nil {
		t.Fatal(err)
	}
	g := &Gremlins{ProjectRoot: root, FileScoped: true, KeepUncovered: true, Source: func(file string) ([]byte, error) {
		src, _, err := source(file)
		return src, err
	}}
	want, err := g.Collect(steps, "h")
	if err != nil {
		t.Fatal(err)
	}
	// One of its four uncovered mutants is in a const, and is dropped.
	if want.Killed != 11 || want.NotCovered != 3 || !strings.Contains(string(log), "NOT COVERED ARITHMETIC_BASE at edges.go:12:18\n") {
		t.Fatalf("the recording is not the one this test is about: %+v", want)
	}

	var l legLog
	l.start(1000, steps[0].Package)
	l.Write(log)
	l.end(1010, steps[0].Package, 0, "yes")
	l.beat(2000)
	for _, cutShort := range []bool{false, true} {
		got := SalvageLog(LogSalvage{Log: ParseGremlinsLog([]byte(l.String()), salvageRun), Steps: steps, Source: source, CutShort: cutShort})
		wantFinished(t, got, []string{"edges/edges.go"}, nil)
		if !reflect.DeepEqual(got.Report, want) {
			t.Errorf("salvaged %+v\ncollected %+v", got.Report, want)
		}
	}
}
