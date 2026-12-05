package verify

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
)

// excludingAdapter is a ranging Stryker-shaped leg that can exclude files the
// two ways a real one does: statically from the path (delegated to static,
// when set) and through its report after the run (excluded).
type excludingAdapter struct {
	name     string
	exts     []string
	static   mutation.StaticExcluder // nil: nothing is excluded statically
	excluded []mutation.Exclusion    // returned on Report.Excluded
	report   mutation.Report         // the rest of the report
	runErr   error                   // returned in place of a report when set
	fileErr  map[string]error        // Constructs fails for that file

	asked    []string // files Constructs was called for
	given    []string // files handed to Run / RunRanges
	launched bool
}

var (
	_ mutation.RangeRunner       = (*excludingAdapter)(nil)
	_ mutation.ConstructResolver = (*excludingAdapter)(nil)
	_ mutation.StaticExcluder    = (*excludingAdapter)(nil)
)

func (e *excludingAdapter) Name() string { return e.name }

func (e *excludingAdapter) Supports(file string) bool {
	return slices.Contains(e.exts, filepath.Ext(file))
}

func (e *excludingAdapter) StaticExclusion(file string) (mutation.ExclusionReason, bool) {
	if e.static == nil {
		return "", false
	}
	return e.static.StaticExclusion(file)
}

func (e *excludingAdapter) Constructs(file string) ([]mutation.Construct, error) {
	e.asked = append(e.asked, file)
	return nil, e.fileErr[file]
}

func (e *excludingAdapter) Run(files []string) (*mutation.Report, error) {
	return e.answer(files)
}

func (e *excludingAdapter) RunRanges(files []string, _ map[string][]mutation.Range) (*mutation.Report, error) {
	return e.answer(files)
}

func (e *excludingAdapter) answer(files []string) (*mutation.Report, error) {
	e.launched = true
	e.given = append([]string(nil), files...)
	if e.runErr != nil {
		return nil, e.runErr
	}
	r := e.report
	r.Tool = e.name
	r.Excluded = e.excluded
	return &r, nil
}

// realStryker is the production predicate, so these tests exclude exactly
// what a real Stryker leg would.
var realStryker = &mutation.Stryker{}

func hunksOn(files ...string) map[string][]Range {
	h := map[string][]Range{}
	for _, f := range files {
		h[f] = []Range{{Start: 1, End: 2}}
	}
	return h
}

func skippedReasons(tests *Tests) map[string]string {
	out := map[string]string{}
	for _, s := range tests.Skipped {
		out[s.File] = s.Reason
	}
	return out
}

// skipNotes are the NOTEs naming a skipped file, sorted. Other NOTEs (a
// degraded test scope) are not what these tests are about.
func skipNotes(v *Verify) []string {
	var out []string
	for _, f := range findingsBySeverity(v, "NOTE") {
		if strings.HasPrefix(f.Text, "skipped ") {
			out = append(out, f.Text)
		}
	}
	sort.Strings(out)
	return out
}

// TestRunScopedNeverPlansTestFiles: a test file is excluded before the
// resolver is asked about it, before it is planned and before anything is
// dispatched — it reaches Skipped and nothing else.
func TestRunScopedNeverPlansTestFiles(t *testing.T) {
	files := []string{"src/a.ts", "src/a.test.ts"}
	a := &excludingAdapter{name: "stryker", exts: []string{".ts"}, static: realStryker,
		report: mutation.Report{Killed: 1}}
	tests, err := RunScoped("p", files, []mutation.Adapter{a}, scopeWithHunks(files, hunksOn(files...)))
	if err != nil {
		t.Fatalf("RunScoped: %v", err)
	}

	if slices.Contains(a.asked, "src/a.test.ts") {
		t.Errorf("the resolver was asked about a test file: %v", a.asked)
	}
	if !slices.Contains(a.asked, "src/a.ts") {
		t.Fatalf("the resolver was never asked about src/a.ts, so this test proves nothing: %v", a.asked)
	}
	if !reflect.DeepEqual(a.given, []string{"src/a.ts"}) {
		t.Errorf("the leg was handed %v, want only src/a.ts", a.given)
	}
	if got := skippedReasons(tests); !reflect.DeepEqual(got, map[string]string{"src/a.test.ts": "test file"}) {
		t.Errorf("skipped = %v, want src/a.test.ts as a test file", got)
	}
	leg := legByTool(t, tests, "stryker")
	if !reflect.DeepEqual(leg.Files, []string{"src/a.ts"}) {
		t.Errorf("leg files = %v, want [src/a.ts]", leg.Files)
	}
	if _, ok := leg.Ranges["src/a.test.ts"]; ok {
		t.Error("a test file carries a recorded range")
	}
	if _, ok := leg.WholeFile["src/a.test.ts"]; ok {
		t.Error("a test file carries a whole-file record")
	}
}

// TestRunScopedMovesExclusionsIntoSkipped: what the leg reports it excluded
// leaves the leg — files, ranges and whole-file record — and lands in Skipped
// with its label.
func TestRunScopedMovesExclusionsIntoSkipped(t *testing.T) {
	files := []string{"a.ts", "a.test.ts", "gen.ts"}
	a := &excludingAdapter{
		name: "stryker", exts: []string{".ts"},
		excluded: []mutation.Exclusion{
			{File: "a.test.ts", Reason: mutation.ExcludedTestFile},
			{File: "gen.ts", Reason: mutation.ExcludedByStrykerConfig},
		},
		// gen.ts falls back to whole-file, so the pruning of WholeFile is
		// exercised as well as that of Ranges.
		fileErr: map[string]error{"gen.ts": errors.New("parse failed")},
		report:  mutation.Report{Killed: 2},
	}
	tests, err := RunScoped("p", files, []mutation.Adapter{a}, scopeWithHunks(files, hunksOn(files...)))
	if err != nil {
		t.Fatalf("RunScoped: %v", err)
	}

	want := []SkippedFile{
		{File: "a.test.ts", Reason: "test file"},
		{File: "gen.ts", Reason: "excluded by stryker config"},
	}
	if !reflect.DeepEqual(tests.Skipped, want) {
		t.Errorf("skipped = %+v, want %+v", tests.Skipped, want)
	}
	leg := legByTool(t, tests, "stryker")
	if !reflect.DeepEqual(leg.Files, []string{"a.ts"}) {
		t.Errorf("leg files = %v, want [a.ts]", leg.Files)
	}
	if _, ok := leg.Ranges["a.ts"]; !ok {
		t.Errorf("the kept file lost its range: %v", leg.Ranges)
	}
	for _, f := range []string{"a.test.ts", "gen.ts"} {
		if _, ok := leg.Ranges[f]; ok {
			t.Errorf("excluded %s still carries a range", f)
		}
		if _, ok := leg.WholeFile[f]; ok {
			t.Errorf("excluded %s still carries a whole-file record", f)
		}
	}
	// Pruned to nothing reads as absent, as an unpruned empty map does.
	if leg.WholeFile != nil {
		t.Errorf("WholeFile pruned to empty must be nil, got %#v", leg.WholeFile)
	}
}

// TestRunScopedRecordsNoLegWhenEverythingExcluded (c-5): one file excluded
// statically, the other by the config. No leg is recorded, and the summary
// says nothing was measured and names both files — never a 1.0 score.
func TestRunScopedRecordsNoLegWhenEverythingExcluded(t *testing.T) {
	files := []string{"src/a.test.ts", "src/gen.ts"}
	a := &excludingAdapter{
		name: "stryker", exts: []string{".ts"}, static: realStryker,
		excluded: []mutation.Exclusion{{File: "src/gen.ts", Reason: mutation.ExcludedByStrykerConfig}},
		// A tool that mutated nothing can still claim a perfect score.
		report: mutation.Report{Score: 1.0},
	}
	tests, err := RunScoped("p", files, []mutation.Adapter{a}, scopeWithHunks(files, hunksOn(files...)))
	if err != nil {
		t.Fatalf("RunScoped: %v", err)
	}
	if len(tests.Languages) != 0 {
		t.Fatalf("an all-excluded leg was recorded: %+v", tests.Languages)
	}

	v := Skeleton(tests, nil)
	if v.Summary.MutationStatus != MutationSkipped {
		t.Errorf("status = %q, want %q", v.Summary.MutationStatus, MutationSkipped)
	}
	if v.Summary.MutationScore != 0 {
		t.Errorf("score = %v, want 0", v.Summary.MutationScore)
	}
	if v.Summary.MutantsInScope != 0 {
		t.Errorf("in-scope = %d, want 0", v.Summary.MutantsInScope)
	}
	if len(v.Summary.Legs) != 0 {
		t.Errorf("summary records %d leg(s), want none", len(v.Summary.Legs))
	}
	wantNotes := []string{
		"skipped src/a.test.ts: test file",
		"skipped src/gen.ts: excluded by stryker config",
	}
	if got := skipNotes(v); !reflect.DeepEqual(got, wantNotes) {
		t.Errorf("NOTEs = %q, want %q", got, wantNotes)
	}
}

// TestRunScopedNeverLaunchesAnAllStaticLeg (c-5): when the path alone
// excludes every file, the tool is never launched and nothing is resolved.
func TestRunScopedNeverLaunchesAnAllStaticLeg(t *testing.T) {
	files := []string{"src/a.test.ts", "src/b.spec.js"}
	a := &excludingAdapter{name: "stryker", exts: []string{".ts", ".js"}, static: realStryker}
	tests, err := RunScoped("p", files, []mutation.Adapter{a}, scopeWithHunks(files, hunksOn(files...)))
	if err != nil {
		t.Fatalf("RunScoped: %v", err)
	}
	if a.launched {
		t.Errorf("the leg was launched with %v though every file was a test file", a.given)
	}
	if len(a.asked) != 0 {
		t.Errorf("the resolver was asked about %v", a.asked)
	}
	if len(tests.Languages) != 0 {
		t.Errorf("an unlaunched leg was recorded: %+v", tests.Languages)
	}
	if got := len(tests.Skipped); got != 2 {
		t.Errorf("skipped %d file(s), want 2: %+v", got, tests.Skipped)
	}
}

// TestRunScopedMixedLegKeepsMeasuredStatus: an all-excluded Stryker leg
// beside a measured gremlins leg leaves the status measured, from gremlins
// alone.
func TestRunScopedMixedLegKeepsMeasuredStatus(t *testing.T) {
	gremlins := &fakeAdapter{
		name: "gremlins", supportsExt: []string{".go"},
		report: reportOf("gremlins", map[string]mutation.FileStat{"main.go": {Killed: 3}}),
	}
	stryker := &excludingAdapter{
		name: "stryker", exts: []string{".ts"}, static: realStryker,
		excluded: []mutation.Exclusion{{File: "gen.ts", Reason: mutation.ExcludedOutsideStrykerDefaults}},
	}
	tests, err := Run("p", []string{"main.go", "a.test.ts", "gen.ts"}, []mutation.Adapter{gremlins, stryker})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(tests.Languages) != 1 || tests.Languages[0].Tool != "gremlins" {
		t.Fatalf("legs = %+v, want gremlins alone", tests.Languages)
	}
	v := Skeleton(tests, nil)
	if v.Summary.MutationStatus != MutationMeasured {
		t.Errorf("status = %q, want %q", v.Summary.MutationStatus, MutationMeasured)
	}
	if v.Summary.MutantsInScope != 3 {
		t.Errorf("in-scope = %d, want gremlins' 3", v.Summary.MutantsInScope)
	}
	if len(v.Summary.Legs) != 1 || v.Summary.Legs[0].Tool != "gremlins" {
		t.Errorf("summary legs = %+v, want gremlins alone", v.Summary.Legs)
	}
}

// TestOtherAdaptersCandidateListsUnchanged (c-6): test-named Go and C# files
// still reach their own legs exactly as before. Only the Stryker leg, a
// StaticExcluder, drops its test file.
func TestOtherAdaptersCandidateListsUnchanged(t *testing.T) {
	gremlins := &recordingAdapter{fakeAdapter: fakeAdapter{name: "gremlins", supportsExt: []string{".go"}}}
	strykerNet := &recordingAdapter{fakeAdapter: fakeAdapter{name: "stryker-net", supportsExt: []string{".cs"}}}
	stryker := &excludingAdapter{name: "stryker", exts: []string{".ts"}, static: realStryker}

	files := []string{"pkg/x.go", "pkg/x_test.go", "Foo.cs", "Foo.test.cs", "a.ts", "a.test.ts"}
	tests, err := Run("p", files, []mutation.Adapter{gremlins, strykerNet, stryker})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if want := []string{"pkg/x.go", "pkg/x_test.go"}; !reflect.DeepEqual(gremlins.got, want) {
		t.Errorf("gremlins was handed %v, want %v", gremlins.got, want)
	}
	if want := []string{"Foo.cs", "Foo.test.cs"}; !reflect.DeepEqual(strykerNet.got, want) {
		t.Errorf("stryker-net was handed %v, want %v", strykerNet.got, want)
	}
	if want := []string{"a.ts"}; !reflect.DeepEqual(stryker.given, want) {
		t.Errorf("stryker was handed %v, want %v", stryker.given, want)
	}
	if got := skippedReasons(tests); !reflect.DeepEqual(got, map[string]string{"a.test.ts": "test file"}) {
		t.Errorf("skipped = %v, want only a.test.ts", got)
	}
	if want := []string{"Foo.cs", "Foo.test.cs"}; !reflect.DeepEqual(legByTool(t, tests, "stryker-net").Files, want) {
		t.Errorf("stryker-net leg files = %v, want %v", legByTool(t, tests, "stryker-net").Files, want)
	}
	if want := []string{"pkg/x.go", "pkg/x_test.go"}; !reflect.DeepEqual(legByTool(t, tests, "gremlins").Files, want) {
		t.Errorf("gremlins leg files = %v, want %v", legByTool(t, tests, "gremlins").Files, want)
	}
}

// TestForeignExclusionIgnored: a leg can only exclude files it was handed.
// An entry naming a file no leg was given, or one another leg owns, is
// ignored — neither skipped nor pruned from anyone's record.
func TestForeignExclusionIgnored(t *testing.T) {
	gremlins := &fakeAdapter{
		name: "gremlins", supportsExt: []string{".go"},
		report: reportOf("gremlins", map[string]mutation.FileStat{"main.go": {Killed: 1}}),
	}
	stryker := &excludingAdapter{
		name: "stryker", exts: []string{".ts"},
		excluded: []mutation.Exclusion{
			{File: "elsewhere.ts", Reason: mutation.ExcludedByStrykerConfig},
			{File: "main.go", Reason: mutation.ExcludedTestFile},
		},
	}
	tests, err := Run("p", []string{"a.ts", "main.go"}, []mutation.Adapter{gremlins, stryker})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(tests.Skipped) != 0 {
		t.Errorf("a foreign exclusion landed in Skipped: %+v", tests.Skipped)
	}
	if got := legByTool(t, tests, "stryker").Files; !reflect.DeepEqual(got, []string{"a.ts"}) {
		t.Errorf("stryker leg files = %v, want [a.ts]", got)
	}
	if got := legByTool(t, tests, "gremlins").Files; !reflect.DeepEqual(got, []string{"main.go"}) {
		t.Errorf("gremlins leg files = %v, want [main.go]", got)
	}
}

// TestRepeatedExclusionMovedOnce: a file the report names twice is one
// skipped entry, not two.
func TestRepeatedExclusionMovedOnce(t *testing.T) {
	stryker := &excludingAdapter{
		name: "stryker", exts: []string{".ts"},
		excluded: []mutation.Exclusion{
			{File: "gen.ts", Reason: mutation.ExcludedByStrykerConfig},
			{File: "gen.ts", Reason: mutation.ExcludedByStrykerConfig},
		},
	}
	tests, err := Run("p", []string{"a.ts", "gen.ts"}, []mutation.Adapter{stryker})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []SkippedFile{{File: "gen.ts", Reason: "excluded by stryker config"}}
	if !reflect.DeepEqual(tests.Skipped, want) {
		t.Errorf("skipped = %+v, want %+v", tests.Skipped, want)
	}
	if got := legByTool(t, tests, "stryker").Files; !reflect.DeepEqual(got, []string{"a.ts"}) {
		t.Errorf("leg files = %v, want [a.ts]", got)
	}
}

// TestErrorLegCarriesOnlyItsDispatchedFiles: a failed leg is still recorded,
// over the files it was actually handed — a statically excluded test file is
// in Skipped, not on the failed leg as well.
func TestErrorLegCarriesOnlyItsDispatchedFiles(t *testing.T) {
	stryker := &excludingAdapter{name: "stryker", exts: []string{".ts"}, static: realStryker, runErr: errExample{}}
	tests, err := Run("p", []string{"a.ts", "a.test.ts"}, []mutation.Adapter{stryker})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	leg := legByTool(t, tests, "stryker")
	if leg.Error != "boom" || leg.Mutation != nil {
		t.Errorf("the failed leg is not recorded as failed: %+v", leg)
	}
	if !reflect.DeepEqual(leg.Files, []string{"a.ts"}) {
		t.Errorf("failed leg files = %v, want [a.ts]", leg.Files)
	}
	if got := skippedReasons(tests); !reflect.DeepEqual(got, map[string]string{"a.test.ts": "test file"}) {
		t.Errorf("skipped = %v, want a.test.ts as a test file", got)
	}
}
