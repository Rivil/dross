package verify

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/project"
)

// recordOrigin is an origin no default could produce: every field is set, and
// the time is not the run's own.
var recordOrigin = Origin{
	Commit:   strings.Repeat("c", 40),
	Tree:     strings.Repeat("a", 40),
	At:       time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC),
	Settings: map[string]string{"gremlins": "fp-go", "stryker": "fp-ts"},
}

func goAdapter(report *mutation.Report) *fakeAdapter {
	return &fakeAdapter{name: "gremlins", supportsExt: []string{".go"}, report: report}
}

// recordRun runs the adapters over files, all of them in scope, as a run
// measured at recordOrigin.
func recordRun(t *testing.T, files []string, adapters ...mutation.Adapter) *Tests {
	t.Helper()
	got, err := RunMeasured("p", files, adapters, scopeOf(files...), recordOrigin)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func rowFiles(lr LanguageRun) []string { return slices.Sorted(maps.Keys(lr.FileResults)) }

// unmeasuredFlags are the FLAGs about files no result was recorded for.
func unmeasuredFlags(tests *Tests) []string {
	var out []string
	for _, f := range findingsBySeverity(Skeleton(tests, nil), "FLAG") {
		if strings.Contains(f.Text, "did not measure") {
			out = append(out, f.Text)
		}
	}
	return out
}

// reload is tests as the next run finds it on disk.
func reload(t *testing.T, tests *Tests) *Tests {
	t.Helper()
	p := filepath.Join(t.TempDir(), TestsFile)
	if err := tests.Save(p); err != nil {
		t.Fatal(err)
	}
	got, err := LoadTests(p)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// TestFileResultRowsSumToTheLeg: the rows are the aggregates split by file,
// each of the five counts on its own, under the scope's spelling of the path
// whatever the tool's was.
func TestFileResultRowsSumToTheLeg(t *testing.T) {
	got := recordRun(t, []string{"a.go", "internal/b.go"}, goAdapter(reportOf("gremlins", map[string]mutation.FileStat{
		"./a.go":        {Killed: 5, Survived: 3, Timeout: 2, Errors: 1, NotCovered: 1},
		"a.go":          {Killed: 10, Survived: 20, Timeout: 30, Errors: 40, NotCovered: 15},
		"internal/b.go": {Killed: 100, Survived: 200, Timeout: 300, Errors: 400, NotCovered: 150},
		"c.go":          {Killed: 1000, Survived: 1000, Timeout: 1000, Errors: 1000, NotCovered: 1000},
	})))
	lr := legByTool(t, got, "gremlins")

	stamped := func(r FileResult) FileResult {
		r.Tree, r.Commit, r.MeasuredAt, r.MeasuredOn = recordOrigin.Tree, recordOrigin.Commit, recordOrigin.At, "local"
		return r
	}
	want := map[string]FileResult{
		"a.go":          stamped(FileResult{Killed: 15, Survived: 23, Timeout: 32, Errors: 41, NotCovered: 16}),
		"internal/b.go": stamped(FileResult{Killed: 100, Survived: 200, Timeout: 300, Errors: 400, NotCovered: 150}),
	}
	if !reflect.DeepEqual(lr.FileResults, want) {
		t.Errorf("rows = %+v\nwant   %+v", lr.FileResults, want)
	}
	var sum mutation.FileStat
	for _, r := range lr.FileResults {
		sum.Killed += r.Killed
		sum.Survived += r.Survived
		sum.Timeout += r.Timeout
		sum.Errors += r.Errors
		sum.NotCovered += r.NotCovered
	}
	m := lr.Mutation
	if leg := (mutation.FileStat{Killed: m.Killed, Survived: m.Survived, Timeout: m.Timeout, Errors: m.Errors, NotCovered: m.NotCovered}); sum != leg {
		t.Errorf("rows sum to %+v, the leg says %+v", sum, leg)
	}
	if back := legByTool(t, reload(t, got), "gremlins").FileResults; !reflect.DeepEqual(back, want) {
		t.Errorf("the rows did not survive the file: %+v", back)
	}
}

// TestFileResultRowMeansMeasured: a row of zeros is for a file that was
// measured and had nothing to mutate. Every other file without counts has no
// row at all.
func TestFileResultRowMeansMeasured(t *testing.T) {
	report := reportOf("gremlins", map[string]mutation.FileStat{"a.go": {Killed: 1}, "neighbour.go": {Killed: 1}})
	report.NotMeasured = []string{"./lost.go"}
	failing := &fakeAdapter{name: "stryker", supportsExt: []string{".ts"}, err: errAdapterBoom}

	// unscoped.go is handed to the tool without being in the phase's scope.
	scope := scopeOf("a.go", "empty.go", "lost.go", "web/app.ts")
	got, err := RunMeasured("p", []string{"a.go", "empty.go", "lost.go", "unscoped.go", "web/app.ts"},
		[]mutation.Adapter{goAdapter(report), failing}, scope, recordOrigin)
	if err != nil {
		t.Fatal(err)
	}
	lr := legByTool(t, got, "gremlins")
	if want := []string{"a.go", "empty.go"}; !slices.Equal(rowFiles(lr), want) {
		t.Fatalf("rows for %v, want %v", rowFiles(lr), want)
	}
	want := FileResult{Tree: recordOrigin.Tree, Commit: recordOrigin.Commit, MeasuredAt: recordOrigin.At, MeasuredOn: "local"}
	if lr.FileResults["empty.go"] != want {
		t.Errorf("empty.go = %+v, want zero counts at the run's tree %+v", lr.FileResults["empty.go"], want)
	}
	if failed := legByTool(t, got, "stryker"); failed.FileResults != nil || failed.Settings != "" {
		t.Errorf("a failed leg recorded results: %+v, settings %q", failed.FileResults, failed.Settings)
	}
	if flags := unmeasuredFlags(got); len(flags) != 1 || !strings.Contains(flags[0], "lost.go") {
		t.Errorf("FLAGs = %q, want one, naming lost.go", flags)
	}
}

// TestUnmeasuredFileIsFlagged: the tool leaving a file out is said once per
// file, and still said when that left the leg with nothing at all. Such a leg
// must not read, here or back from disk, as one from before rows existed.
func TestUnmeasuredFileIsFlagged(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []string
		rows  map[string]mutation.FileStat
	}{
		{"beside a measured one", []string{"a.go", "pkg/lost.go"}, map[string]mutation.FileStat{"a.go": {Killed: 1}}},
		{"the only file", []string{"pkg/lost.go"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := reportOf("gremlins", tc.rows)
			report.NotMeasured = []string{"pkg/lost.go"}
			got := recordRun(t, tc.files, goAdapter(report))
			flags := unmeasuredFlags(got)
			if len(flags) != 1 || !strings.Contains(flags[0], "gremlins did not measure pkg/lost.go") {
				t.Errorf("FLAGs = %q, want one, naming pkg/lost.go", flags)
			}
			for where, tests := range map[string]*Tests{"in memory": got, "reloaded": reload(t, got)} {
				if MeasuredFiles(tests)["pkg/lost.go"] {
					t.Errorf("%s: MeasuredFiles vouches for a file the tool left out", where)
				}
			}
		})
	}
}

// TestUnmutableGoFilesGetNoRowAndNoFlag: files gremlins never mutates are in
// the leg's list, and their having no result is not a gap. A fixture under
// testdata is nobody's on the other tools either.
func TestUnmutableGoFilesGetNoRowAndNoFlag(t *testing.T) {
	files := []string{"a.go", "x_test.go", "testdata/x.go", "pkg/testdata/deep/y.go", "only/z_test.go"}
	got := recordRun(t, append(files, "web/testdata/f.ts", "web/b.ts"),
		goAdapter(reportOf("gremlins", map[string]mutation.FileStat{"a.go": {Killed: 1}, "testdata/x.go": {Survived: 4}})),
		&fakeAdapter{name: "stryker", supportsExt: []string{".ts"}, report: reportOf("stryker", nil)})
	lr := legByTool(t, got, "gremlins")
	if !slices.Equal(lr.Files, files) {
		t.Fatalf("leg files = %v, want all of %v: the case this is about needs them handed in", lr.Files, files)
	}
	if rows := rowFiles(lr); !slices.Equal(rows, []string{"a.go"}) {
		t.Errorf("gremlins rows for %v, want a.go alone", rows)
	}
	if rows := rowFiles(legByTool(t, got, "stryker")); !slices.Equal(rows, []string{"web/b.ts"}) {
		t.Errorf("stryker rows for %v, want web/b.ts alone", rows)
	}
	if flags := unmeasuredFlags(got); len(flags) != 0 {
		t.Errorf("files that cannot be mutated were flagged: %q", flags)
	}
}

// TestRunStampsItsOwnStartWithoutATime: an origin with no time, which is what
// an attached run gives, is stamped with when the run started.
func TestRunStampsItsOwnStartWithoutATime(t *testing.T) {
	o := recordOrigin
	o.At = time.Time{}
	got, err := RunMeasured("p", []string{"a.go"}, []mutation.Adapter{goAdapter(reportOf("gremlins", nil))}, scopeOf("a.go"), o)
	if err != nil {
		t.Fatal(err)
	}
	if at := got.Languages[0].FileResults["a.go"].MeasuredAt; at.IsZero() || !at.Equal(got.GeneratedAt) {
		t.Errorf("measured_at = %v, want the run's start %v", at, got.GeneratedAt)
	}
	if got.MeasuredTree != o.Tree || got.MeasuredCommit != o.Commit {
		t.Errorf("the run records %s@%s, want %s@%s", got.MeasuredTree, got.MeasuredCommit, o.Tree, o.Commit)
	}
	if got.Languages[0].Settings != "fp-go" {
		t.Errorf("settings = %q, want the gremlins fingerprint", got.Languages[0].Settings)
	}
}

// TestReusedReportRowsCarryNoTree: a report that was on disk already measured
// some other tree, so its rows claim none, nor a time, a host or settings. A file it
// does not name was not vouched for by it. The Go leg of the same run did run.
func TestReusedReportRowsCarryNoTree(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "reports", "mutation", "mutation.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"files":{"src/a.ts":{"mutants":[{"id":"1","status":"Killed","location":{"start":{"line":3}}}]}}}`
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got := recordRun(t, []string{"a.go", "src/a.ts", "src/new.ts"},
		&mutation.Stryker{ProjectRoot: root, ReuseReport: true},
		goAdapter(reportOf("gremlins", map[string]mutation.FileStat{"a.go": {Killed: 2}})))

	reused := legByTool(t, got, "stryker")
	if want := map[string]FileResult{"src/a.ts": {Killed: 1}}; !reflect.DeepEqual(reused.FileResults, want) {
		t.Errorf("reused rows = %+v, want %+v", reused.FileResults, want)
	}
	if reused.Settings != "" {
		t.Errorf("a reused leg claims settings %q", reused.Settings)
	}
	if flags := unmeasuredFlags(got); len(flags) != 1 || !strings.Contains(flags[0], "src/new.ts") {
		t.Errorf("FLAGs = %q, want one, naming src/new.ts", flags)
	}
	b, err := json.Marshal(reused.FileResults)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"tree", "commit", "measured_at", "measured_on", "carried"} {
		if strings.Contains(string(b), key) {
			t.Errorf("a reused row writes %s: %s", key, b)
		}
	}
	if ran := legByTool(t, got, "gremlins").FileResults["a.go"]; ran.Tree != recordOrigin.Tree || ran.Commit != recordOrigin.Commit || !ran.MeasuredAt.Equal(recordOrigin.At) {
		t.Errorf("the Go leg's row = %+v, want it at the run's tree", ran)
	}
}

// TestRowNamesTheHostOfItsLeg: each row of a finished leg, a file with nothing to
// mutate included, and the host is there under its key once the file is written.
func TestRowNamesTheHostOfItsLeg(t *testing.T) {
	files := []string{"a.go", "empty.go"}
	for host, want := range map[string]string{"helicon": "helicon", "": "local"} {
		lr, _ := NewLeg(LegResult{
			Tool: "gremlins", Host: host, Files: files,
			Report: reportOf("gremlins", map[string]mutation.FileStat{"a.go": {Killed: 1}}),
		}, scopeOf(files...), recordOrigin)
		back := reload(t, &Tests{Languages: []LanguageRun{lr}}).Languages[0]
		for _, f := range files {
			if got := back.FileResults[f].MeasuredOn; got != want {
				t.Errorf("a leg on %q: %s is measured on %q, want %q", host, f, got, want)
			}
		}
		if s := asJSON(t, back.FileResults["a.go"]); !strings.Contains(s, `"measured_on": "`+want+`"`) {
			t.Errorf("a leg on %q: the row is written as %s", host, s)
		}
	}
}

// TestPriorResultSaysWhichHost: the row's own answer first, and the leg's for a
// row that has none.
func TestPriorResultSaysWhichHost(t *testing.T) {
	for _, tc := range []struct{ row, leg, want string }{
		{"helicon", "anachryon, helicon", "helicon"},
		{"", "helicon", "helicon"},
		{"", "anachryon, helicon", "anachryon, helicon"},
		{"", "", ""},
	} {
		r := PriorResult{Row: FileResult{MeasuredOn: tc.row}, Leg: &LanguageRun{MeasuredOn: tc.leg}}
		if got := r.MeasuredOn(); got != tc.want {
			t.Errorf("row %q in leg %q: measured on %q, want %q", tc.row, tc.leg, got, tc.want)
		}
	}
}

// TestSkipsTheToolReportedCarryTheTree, and the tool's own settings: only its own
// answer depends on them. A static exclusion and a missing adapter are settled by
// the path.
func TestSkipsTheToolReportedCarryTheTree(t *testing.T) {
	a := &excludingAdapter{name: "stryker", exts: []string{".ts"}, static: realStryker,
		excluded: []mutation.Exclusion{{File: "gen.ts", Reason: mutation.ExcludedByStrykerConfig}}}
	got := recordRun(t, []string{"a.ts", "a.test.ts", "gen.ts", "README.md"}, a)
	trees, settings := map[string]string{}, map[string]string{}
	for _, s := range reload(t, got).Skipped {
		trees[s.File], settings[s.File] = s.Tree, s.Settings
	}
	if want := map[string]string{"gen.ts": recordOrigin.Tree, "a.test.ts": "", "README.md": ""}; !maps.Equal(trees, want) {
		t.Errorf("skip trees = %v, want %v", trees, want)
	}
	if want := map[string]string{"gen.ts": "fp-ts", "a.test.ts": "", "README.md": ""}; !maps.Equal(settings, want) {
		t.Errorf("skip settings = %v, want %v", settings, want)
	}
}

// TestSettingsFingerprintsArePerTool: a setting moves its own tool's
// fingerprint and no other, and every tool has one to compare.
func TestSettingsFingerprintsArePerTool(t *testing.T) {
	base := project.Mutation{
		Gremlins: project.MutationGremlins{TimeoutCoefficient: 30},
		Stryker:  project.MutationStryker{Workdir: "web"},
	}
	was := SettingsFingerprints(base)
	for _, tc := range []struct {
		name  string
		edit  func(*project.Mutation)
		moved []string
	}{
		{"nothing", func(*project.Mutation) {}, nil},
		{"gremlins timeout_coefficient", func(m *project.Mutation) { m.Gremlins.TimeoutCoefficient = 31 }, []string{"gremlins"}},
		{"stryker workdir", func(m *project.Mutation) { m.Stryker.Workdir = "app" }, []string{"stryker"}},
		{"the adapters allowlist", func(m *project.Mutation) { m.Adapters = []string{"gremlins"} }, nil},
	} {
		m := base
		tc.edit(&m)
		now := SettingsFingerprints(m)
		var moved []string
		for _, tool := range []string{"gremlins", "stryker", "stryker-net"} {
			if now[tool] == "" {
				t.Errorf("%s: %s has no fingerprint", tc.name, tool)
			}
			if now[tool] != was[tool] {
				moved = append(moved, tool)
			}
		}
		if !slices.Equal(moved, tc.moved) {
			t.Errorf("changing %s moved %v, want %v", tc.name, moved, tc.moved)
		}
	}
}

// legacyTests is a record from before per-file results: one leg that measured,
// one that failed, and a skip.
const legacyTests = `{
  "phase": "p",
  "generated_at": "2026-03-01T09:30:00Z",
  "languages": [
    {
      "name": "go",
      "tool": "gremlins",
      "files": [
        "a.go",
        "./pkg/b.go"
      ],
      "mutation": {
        "Tool": "gremlins",
        "Killed": 2,
        "Survived": 0,
        "Timeout": 0,
        "Errors": 0,
        "Score": 1,
        "Surviving": null,
        "NotCovered": 0
      },
      "measured_on": "local"
    },
    {
      "name": "typescript",
      "tool": "stryker",
      "files": [
        "web/app.ts"
      ],
      "measured_on": "local",
      "error": "boom"
    }
  ],
  "skipped": [
    {
      "file": "README.md",
      "reason": "no mutation adapter for .md"
    }
  ]
}`

// hostlessTests is a record from before rows named their host, with every other
// key a leg and a row can have.
const hostlessTests = `{
  "phase": "p",
  "generated_at": "2026-03-01T09:30:00Z",
  "languages": [
    {
      "name": "go",
      "tool": "gremlins",
      "files": [
        "a.go"
      ],
      "mutation": {
        "Tool": "gremlins",
        "Killed": 1,
        "Survived": 2,
        "Timeout": 3,
        "Errors": 4,
        "Score": 0.5,
        "Surviving": null,
        "NotCovered": 5
      },
      "file_results": {
        "a.go": {
          "killed": 1,
          "survived": 2,
          "timeout": 3,
          "errors": 4,
          "not_covered": 5,
          "tree": "aaaa",
          "commit": "cccc",
          "measured_at": "2026-03-01T09:00:00Z",
          "carried": true
        }
      },
      "settings": "fp-go",
      "measured_on": "helicon",
      "error": "boom",
      "remote_transport": true,
      "ranges": {
        "a.go": [
          {
            "start": 1,
            "end": 9,
            "construct": "func A"
          }
        ]
      },
      "whole_file": {
        "a.go": "why"
      }
    }
  ]
}`

// TestLegacyTestsJSONRoundTrips: a file from before this record, or from before
// its rows named a host, loads and saves back byte for byte. The first is neither
// flagged nor read as having measured nothing.
func TestLegacyTestsJSONRoundTrips(t *testing.T) {
	roundTrip := func(body string) *Tests {
		t.Helper()
		p := filepath.Join(t.TempDir(), TestsFile)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		tests, err := LoadTests(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := tests.Save(p); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != body {
			t.Errorf("an older record changed on the way through:\n%s\nwant\n%s", b, body)
		}
		return tests
	}
	roundTrip(hostlessTests)
	old := roundTrip(legacyTests)
	if flags := unmeasuredFlags(old); len(flags) != 0 {
		t.Errorf("an older record was flagged: %q", flags)
	}
	if got, want := MeasuredFiles(old), map[string]bool{"a.go": true, "pkg/b.go": true}; !maps.Equal(got, want) {
		t.Errorf("MeasuredFiles = %v, want %v: the older leg's files and none of the failed one's", got, want)
	}
	if got := PriorResults(old); len(got) != 0 {
		t.Errorf("PriorResults = %v from a record with no per-file counts", got)
	}
}

// TestMeasuredFilesReadsRows: a leg with rows answers with them and not with
// its file list, a failed leg with nothing, and what earlier runs left behind
// counts as measured.
func TestMeasuredFilesReadsRows(t *testing.T) {
	rep := &mutation.Report{}
	got := MeasuredFiles(&Tests{
		Languages: []LanguageRun{
			{Tool: "gremlins", Files: []string{"a.go", "lost.go"}, Mutation: rep, FileResults: map[string]FileResult{"a.go": {}}},
			{Tool: "stryker", Files: []string{"b.ts"}, Error: "boom"},
		},
		LastMeasured: []LanguageRun{
			{Tool: "stryker", Files: []string{"b.ts", "c.ts"}, Mutation: rep, FileResults: map[string]FileResult{"c.ts": {}}},
		},
	})
	if want := map[string]bool{"a.go": true, "c.ts": true}; !maps.Equal(got, want) {
		t.Errorf("MeasuredFiles = %v, want %v", got, want)
	}
	if got := MeasuredFiles(nil); len(got) != 0 {
		t.Errorf("MeasuredFiles(nil) = %v", got)
	}
}

// TestPriorResultsTakesTheNewestRow: the newest row wins wherever it is kept,
// each comes with the leg that holds it, and a failed leg offers nothing.
func TestPriorResultsTakesTheNewestRow(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 3, 1, h, 0, 0, 0, time.UTC) }
	rep := &mutation.Report{}
	tests := &Tests{
		Languages: []LanguageRun{
			{Tool: "gremlins", MeasuredOn: "run", Mutation: rep, FileResults: map[string]FileResult{
				"newer-here.go": {Killed: 1, MeasuredAt: at(3)},
				"older-here.go": {Killed: 1, MeasuredAt: at(1)},
				"same.go":       {Killed: 1, MeasuredAt: at(2)},
			}},
			{Tool: "stryker", Error: "boom", FileResults: map[string]FileResult{"failed.ts": {MeasuredAt: at(9)}}},
		},
		LastMeasured: []LanguageRun{
			{Tool: "gremlins", MeasuredOn: "kept", Mutation: rep, FileResults: map[string]FileResult{
				"newer-here.go": {Killed: 2, MeasuredAt: at(2)},
				"older-here.go": {Killed: 2, MeasuredAt: at(2)},
				"same.go":       {Killed: 2, MeasuredAt: at(2)},
				"only-kept.go":  {Killed: 2, MeasuredAt: at(1)},
			}},
		},
	}
	got := map[string]string{}
	for f, r := range PriorResults(tests) {
		got[f] = r.Leg.MeasuredOn
		if want := map[string]int{"run": 1, "kept": 2}[r.Leg.MeasuredOn]; r.Row.Killed != want {
			t.Errorf("%s: the row has %d killed and its leg is %q", f, r.Row.Killed, r.Leg.MeasuredOn)
		}
	}
	want := map[string]string{"newer-here.go": "run", "older-here.go": "kept", "same.go": "run", "only-kept.go": "kept"}
	if !maps.Equal(got, want) {
		t.Errorf("PriorResults = %v, want %v", got, want)
	}
}

// TestRunMeasuredKeepsItsTreeWhenALegFails: the run still says which tree it
// was over, and the files of the failed leg are covered by its one finding.
func TestRunMeasuredKeepsItsTreeWhenALegFails(t *testing.T) {
	got := recordRun(t, []string{"a.go"}, &fakeAdapter{name: "gremlins", supportsExt: []string{".go"}, err: errors.New("boom")})
	if got.MeasuredTree != recordOrigin.Tree || got.MeasuredCommit != recordOrigin.Commit {
		t.Errorf("a run whose leg failed records %s@%s", got.MeasuredTree, got.MeasuredCommit)
	}
	if flags := unmeasuredFlags(got); len(flags) != 0 {
		t.Errorf("a failed leg already has its finding, and was flagged per file too: %q", flags)
	}
}
