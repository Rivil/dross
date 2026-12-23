package verify

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/mutation"
)

// originAt is the origin of a test's nth run, with a tree and commit spelled in
// that digit so a row shows which run it is from.
func originAt(n int) Origin {
	digits := strings.Repeat(string(rune('0'+n)), 39)
	return Origin{
		Commit:   digits + "c",
		Tree:     digits + "a",
		At:       time.Date(2026, 3, n, 9, 0, 0, 0, time.UTC),
		Settings: map[string]string{"gremlins": "fp-go", "stryker": "fp-ts"},
	}
}

func measureAt(t *testing.T, n int, scope *Scope, files []string, adapters ...mutation.Adapter) *Tests {
	t.Helper()
	got, err := RunMeasured("p", files, adapters, scope, originAt(n))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// goRun is a run of gremlins alone over the files rows names.
func goRun(t *testing.T, n int, scope *Scope, rows map[string]mutation.FileStat, surviving ...mutation.Mutant) *Tests {
	t.Helper()
	return measureAt(t, n, scope, slices.Sorted(maps.Keys(rows)), goAdapter(reportOf("gremlins", rows, surviving...)))
}

// goRunOn is goRun on host, as a leg that ran there is recorded.
func goRunOn(t *testing.T, n int, host string, scope *Scope, rows map[string]mutation.FileStat) *Tests {
	t.Helper()
	lr, _ := NewLeg(LegResult{
		Tool: "gremlins", Host: host, Files: slices.Sorted(maps.Keys(rows)), Report: reportOf("gremlins", rows),
	}, scope, originAt(n))
	return &Tests{Phase: "p", Scope: scope, GeneratedAt: originAt(n).At, Languages: []LanguageRun{lr}}
}

// rowHosts is the host each row of lr names.
func rowHosts(lr LanguageRun) map[string]string {
	out := map[string]string{}
	for f, row := range lr.FileResults {
		out[f] = row.MeasuredOn
	}
	return out
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestMergeEqualsOneFullRun: re-measuring a.go and carrying the rest is, field
// by field, the one run that would have found the same outcomes. Only the rows
// that were carried, and the skip that was, name the earlier tree.
func TestMergeEqualsOneFullRun(t *testing.T) {
	files := []string{"a.go", "b.go", "web/c.ts", "web/gen.ts"}
	hunks := map[string][]Range{}
	for _, f := range files {
		hunks[f] = []Range{{Start: 1, End: 9}}
	}
	scope := scopeWithHunks(files, hunks)
	newA := mutation.FileStat{Killed: 3, Survived: 1}
	sameB := mutation.FileStat{Killed: 5, Survived: 2, NotCovered: 1, Errors: 4}
	survivorA := mutation.Mutant{File: "a.go", Line: 2, Op: "OP"}
	survivorsB := []mutation.Mutant{{File: "b.go", Line: 20, Op: "OP", NotCovered: true}, {File: "b.go", Line: 3, Op: "OP"}}
	ts := func() *excludingAdapter {
		return &excludingAdapter{
			name: "stryker", exts: []string{".ts"}, static: realStryker,
			excluded: []mutation.Exclusion{{File: "web/gen.ts", Reason: mutation.ExcludedByStrykerConfig}},
			report: *reportOf("stryker", map[string]mutation.FileStat{"web/c.ts": {Killed: 1, Survived: 1, Timeout: 1}},
				mutation.Mutant{File: "web/c.ts", Line: 4, Op: "Block"}),
		}
	}

	prior := reload(t, measureAt(t, 1, scope, files, ts(), goAdapter(reportOf("gremlins",
		map[string]mutation.FileStat{"a.go": {Survived: 4}, "b.go": sameB},
		append([]mutation.Mutant{{File: "a.go", Line: 1, Op: "OLD"}}, survivorsB...)...))))
	fresh := goRun(t, 2, scope, map[string]mutation.FileStat{"a.go": newA}, survivorA)
	priorWas, freshWas := asJSON(t, prior), asJSON(t, fresh)

	got := MergeCarried(fresh, prior, []string{"b.go", "web/c.ts", "web/gen.ts"}, scope)
	if asJSON(t, prior) != priorWas || asJSON(t, fresh) != freshWas {
		t.Error("the merge changed a run it was given")
	}

	full := measureAt(t, 2, scope, files, ts(), goAdapter(reportOf("gremlins",
		map[string]mutation.FileStat{"a.go": newA, "b.go": sameB}, append([]mutation.Mutant{survivorA}, survivorsB...)...)))
	full.GeneratedAt = got.GeneratedAt
	was := originAt(1)
	for _, lr := range full.Languages {
		for f, row := range lr.FileResults {
			if f != "a.go" {
				row.Tree, row.Commit, row.MeasuredAt, row.Carried = was.Tree, was.Commit, was.At, true
				lr.FileResults[f] = row
			}
		}
	}
	full.Skipped[0].Tree = was.Tree
	if !reflect.DeepEqual(got, full) {
		t.Errorf("merged:\n%s\nwant the full run:\n%s", asJSON(t, got), asJSON(t, full))
	}

	_, v := skeletonBytes(t, got)
	leg := v.Summary.Legs[0]
	if leg.Killed != 8 || leg.Survived != 3 || leg.Score != 8.0/11 || got.Languages[0].Mutation.Score != 8.0/11 {
		t.Errorf("go leg = %+v, want 8 killed, 3 survived, scored 8/11", leg)
	}
	_, want := skeletonBytes(t, full)
	if !reflect.DeepEqual(v, want) {
		t.Errorf("verify.toml = %+v\nwant %+v", v, want)
	}
}

// TestCarriedFileHasOneSource: a run that came back with something about a file
// it was meant to carry, under whatever spelling, does not add to it. What it
// says about its own files stands.
func TestCarriedFileHasOneSource(t *testing.T) {
	scope := scopeOf("a.go", "b.go", "lost.go")
	prior := goRun(t, 1, scope, map[string]mutation.FileStat{"b.go": {Killed: 5, Survived: 1}},
		mutation.Mutant{File: "b.go", Line: 7, Op: "OP"})
	report := reportOf("gremlins", map[string]mutation.FileStat{"a.go": {Killed: 1}, "./b.go": {Killed: 90, Survived: 1}},
		mutation.Mutant{File: "./b.go", Line: 8, Op: "OP"})
	report.NotMeasured = []string{"lost.go"}
	fresh := measureAt(t, 2, scope, []string{"a.go", "./b.go", "lost.go"}, goAdapter(report))
	fresh.Skipped = []SkippedFile{
		{File: "b.go", Reason: "no mutation adapter for .go"},
		{File: "README.md", Reason: "no mutation adapter for .md"},
	}

	got := MergeCarried(fresh, prior, []string{"./b.go"}, scope)
	lr := legByTool(t, got, "gremlins")
	if row := lr.FileResults["b.go"]; row.Killed != 5 || row.Tree != originAt(1).Tree || !row.Carried {
		t.Errorf("b.go = %+v, want the earlier run's row, carried", row)
	}
	if m := lr.Mutation; m.Killed != 6 || m.Survived != 1 || len(m.Surviving) != 1 || m.Surviving[0].Line != 7 {
		t.Errorf("report = %+v, want 6 killed and the one survivor on line 7", m)
	}
	if want := []string{"a.go", "b.go", "lost.go"}; !slices.Equal(lr.Files, want) {
		t.Errorf("files = %v, want %v", lr.Files, want)
	}
	if len(lr.WholeFile) != 3 {
		t.Errorf("whole files = %v, want one entry for each file", lr.WholeFile)
	}
	if len(got.Skipped) != 1 || got.Skipped[0].File != "README.md" {
		t.Errorf("skipped = %+v, want README.md alone", got.Skipped)
	}
	if flags := unmeasuredFlags(got); len(flags) != 1 || !strings.Contains(flags[0], "lost.go") {
		t.Errorf("FLAGs = %q, want the one about lost.go", flags)
	}
}

// TestCarryingAgainKeepsTheFirstMeasurement: each run in a row carries b.go from
// the record of the one before, and its row stays the first run's. So does the
// list of hosts, which names each once however often it is joined.
func TestCarryingAgainKeepsTheFirstMeasurement(t *testing.T) {
	scope := scopeOf("a.go", "b.go")
	last := goRunOn(t, 1, "beta", scope, map[string]mutation.FileStat{"a.go": {Killed: 1}, "b.go": {Killed: 5, Survived: 2}})
	want := last.Languages[0].FileResults["b.go"]
	want.Carried = true

	for n := 2; n <= 4; n++ {
		fresh := goRunOn(t, n, "alpha", scope, map[string]mutation.FileStat{"a.go": {Killed: n}})
		last = reload(t, MergeCarried(fresh, last, []string{"b.go"}, scope))
		lr := legByTool(t, last, "gremlins")
		if lr.FileResults["b.go"] != want {
			t.Errorf("run %d: b.go = %+v, want the first run's %+v", n, lr.FileResults["b.go"], want)
		}
		if row := lr.FileResults["a.go"]; row.Carried || row.Tree != originAt(n).Tree {
			t.Errorf("run %d: a.go = %+v, want it measured at this run's tree", n, row)
		}
		if lr.MeasuredOn != "alpha, beta" {
			t.Errorf("run %d: measured on %q, want both hosts, once each", n, lr.MeasuredOn)
		}
	}
}

// TestEachRowKeepsItsOwnHost through two joins, the second with a third host: the
// leg names every machine, and each row only the one that measured it.
func TestEachRowKeepsItsOwnHost(t *testing.T) {
	scope := scopeOf("a.go", "b.go", "c.go")
	one := mutation.FileStat{Killed: 1}
	check := func(tests *Tests, on string, want map[string]string) {
		t.Helper()
		lr := legByTool(t, tests, "gremlins")
		if got := rowHosts(lr); lr.MeasuredOn != on || !maps.Equal(got, want) {
			t.Errorf("the leg is on %q with rows from %v, want %q and %v", lr.MeasuredOn, got, on, want)
		}
	}
	first := goRunOn(t, 1, "helicon", scope, map[string]mutation.FileStat{"a.go": one, "b.go": one, "c.go": one})

	second := MergeCarried(goRunOn(t, 2, "anachryon", scope, map[string]mutation.FileStat{"a.go": one}), first, []string{"b.go", "c.go"}, scope)
	check(second, "anachryon, helicon", map[string]string{"a.go": "anachryon", "b.go": "helicon", "c.go": "helicon"})

	third := MergeCarried(goRunOn(t, 3, "gamma", scope, map[string]mutation.FileStat{"b.go": one}), reload(t, second), []string{"a.go", "c.go"}, scope)
	check(third, "gamma, anachryon, helicon", map[string]string{"a.go": "anachryon", "b.go": "gamma", "c.go": "helicon"})
}

// TestRowFromBeforeHostsTakesItsLegs, where that is one machine, both when it is
// carried beside another host's and when it is kept. The record it comes from is
// left as it was, and any other row stays without a host.
func TestRowFromBeforeHostsTakesItsLegs(t *testing.T) {
	scope := scopeOf("a.go", "b.go")
	for _, tc := range []struct {
		name, leg string
		at        time.Time
		want      string
	}{
		{"one host", "helicon", originAt(1).At, "helicon"},
		{"this machine", "local", originAt(1).At, "local"},
		{"two hosts", "anachryon, helicon", originAt(1).At, ""},
		{"no host", "", originAt(1).At, ""},
		{"a reused report's row", "local", time.Time{}, ""},
	} {
		prior := goRunOn(t, 1, "", scope, map[string]mutation.FileStat{"b.go": {Killed: 5}})
		lr := &prior.Languages[0]
		lr.MeasuredOn = tc.leg
		row := lr.FileResults["b.go"]
		row.MeasuredOn, row.MeasuredAt = "", tc.at
		lr.FileResults["b.go"] = row
		prior = reload(t, prior)
		was := asJSON(t, prior)
		if got := PriorResults(prior)["b.go"].MeasuredOn(); got != tc.leg {
			t.Errorf("%s: reads as measured on %q, want the leg's %q", tc.name, got, tc.leg)
		}

		row.MeasuredOn = tc.want
		kept := &Tests{}
		KeepLastMeasured(kept, prior, scope)
		if got := kept.LastMeasured[0].FileResults["b.go"]; got != row {
			t.Errorf("%s: kept as %+v, want %+v", tc.name, got, row)
		}
		row.Carried = true
		merged := MergeCarried(goRunOn(t, 2, "gamma", scope, map[string]mutation.FileStat{"a.go": {Killed: 1}}), prior, []string{"b.go"}, scope)
		if got := legByTool(t, merged, "gremlins").FileResults["b.go"]; got != row {
			t.Errorf("%s: carried as %+v, want %+v", tc.name, got, row)
		}
		if asJSON(t, prior) != was {
			t.Errorf("%s: the earlier record was written to", tc.name)
		}
	}
}

// TestReusedRowsNameNoHostBesideCarriedOnes: the merge goes over every leg of the
// run, and the reused one is on this machine only in that its report was here.
func TestReusedRowsNameNoHostBesideCarriedOnes(t *testing.T) {
	scope := scopeOf("a.go", "web/c.ts")
	prior := goRunOn(t, 1, "helicon", scope, map[string]mutation.FileStat{"a.go": {Killed: 1}})
	reused, _ := NewLeg(LegResult{
		Tool: "stryker", Files: []string{"web/c.ts"}, Reused: true,
		Report: reportOf("stryker", map[string]mutation.FileStat{"web/c.ts": {Killed: 2}}),
	}, scope, originAt(2))

	got := MergeCarried(&Tests{Languages: []LanguageRun{reused}}, prior, []string{"a.go"}, scope)
	if row := legByTool(t, got, "stryker").FileResults["web/c.ts"]; row != (FileResult{Killed: 2}) {
		t.Errorf("the reused row = %+v, want its count alone", row)
	}
	if on := legByTool(t, got, "gremlins").FileResults["a.go"].MeasuredOn; on != "helicon" {
		t.Errorf("the carried row is on %q, want helicon", on)
	}
}

// TestCarriedSurvivorIsTaggedAgainstTodaysDiff: where a survivor sits in the
// diff is this run's to say, both ways. The rest of it is not touched.
func TestCarriedSurvivorIsTaggedAgainstTodaysDiff(t *testing.T) {
	b := []string{"b.go"}
	before := scopeWithHunks(b, map[string][]Range{"b.go": {{Start: 5, End: 5}}})
	after := scopeWithHunks(b, map[string][]Range{"b.go": {{Start: 50, End: 50}}})
	prior := goRun(t, 1, before, map[string]mutation.FileStat{"b.go": {Survived: 2}},
		mutation.Mutant{File: "b.go", Line: 5, Op: "OP"}, mutation.Mutant{File: "b.go", Line: 50, Op: "OP"})
	ms := prior.Languages[0].Mutation.Surviving
	if ms[0].Origin != mutation.OriginInHunk || ms[1].Origin != mutation.OriginInherited {
		t.Fatalf("premise broken: %+v", ms)
	}
	ms[0].Key, ms[0].Lifecycle, ms[0].Placement = "k", LifecycleRouted, mutation.PlacementNoBlock

	got := MergeCarried(&Tests{}, prior, b, after).Languages[0].Mutation.Surviving
	want := slices.Clone(ms)
	want[0].Origin, want[1].Origin = mutation.OriginInherited, mutation.OriginInHunk
	if !slices.Equal(got, want) {
		t.Errorf("survivors = %+v\nwant        %+v", got, want)
	}
}

// TestUnlaunchedLegIsRecorded: a leg with nothing to measure is still in the
// record, in its usual place, under the host that measured it.
func TestUnlaunchedLegIsRecorded(t *testing.T) {
	scope := scopeOf("a.go", "web/c.ts")
	ts := func() mutation.Adapter {
		return &fakeAdapter{name: "stryker", supportsExt: []string{".ts"},
			report: reportOf("stryker", map[string]mutation.FileStat{"web/c.ts": {Killed: 2}})}
	}
	prior := measureAt(t, 1, scope, []string{"a.go", "web/c.ts"}, ts(),
		goAdapter(reportOf("gremlins", map[string]mutation.FileStat{"a.go": {Killed: 7}})))
	prior.Languages[0].MeasuredOn = "beta"

	got := MergeCarried(measureAt(t, 2, scope, []string{"web/c.ts"}, ts()), prior, []string{"a.go"}, scope)
	if len(got.Languages) != 2 || got.Languages[0].Tool != "gremlins" || got.Languages[1].Tool != "stryker" {
		t.Fatalf("legs = %+v, want gremlins then stryker", got.Languages)
	}
	lr := got.Languages[0]
	if lr.Name != "go" || lr.MeasuredOn != "beta" || lr.Settings != "fp-go" || lr.Mutation.Killed != 7 || !lr.FileResults["a.go"].Carried {
		t.Errorf("the carried leg = %+v, want it as measured on beta", lr)
	}
	if on := got.Languages[1].MeasuredOn; on != "local" {
		t.Errorf("the leg that ran is on %q, want local: it shares nothing with the carried one", on)
	}
}

// TestLegWithTwoSettingsClaimsNeither: a fingerprint on the joined leg vouches for
// every file in it.
func TestLegWithTwoSettingsClaimsNeither(t *testing.T) {
	scope := scopeOf("a.go", "b.go")
	fresh := goRun(t, 2, scope, map[string]mutation.FileStat{"a.go": {Killed: 1}})
	prior := goRun(t, 1, scope, map[string]mutation.FileStat{"b.go": {Killed: 1}})
	for recorded, want := range map[string]string{"fp-go": "fp-go", "older": "", "": ""} {
		prior.Languages[0].Settings = recorded
		if got := MergeCarried(fresh, prior, []string{"b.go"}, scope).Languages[0].Settings; got != want {
			t.Errorf("settings = %q carrying a leg with %q, want %q", got, recorded, want)
		}
	}
}

// TestNothingToCarryIsTheFreshRun: no carry list, no earlier run, a file that
// left the scope and one never measured each leave the run as it was.
func TestNothingToCarryIsTheFreshRun(t *testing.T) {
	both := scopeOf("a.go", "b.go", "gen.ts")
	prior := goRun(t, 1, both, map[string]mutation.FileStat{"b.go": {Killed: 1}})
	prior.Skipped = []SkippedFile{{File: "gen.ts", Reason: string(mutation.ExcludedByStrykerConfig), Tree: originAt(1).Tree}}
	fresh := goRun(t, 2, both, map[string]mutation.FileStat{"a.go": {Killed: 1}})
	for _, tc := range []struct {
		name  string
		prior *Tests
		carry []string
		scope *Scope
	}{
		{"no carry list", prior, nil, both},
		{"no earlier run", nil, []string{"b.go"}, both},
		{"left the scope", prior, []string{"b.go", "gen.ts"}, scopeOf("a.go")},
		{"never measured", prior, []string{"c.go"}, scopeOf("a.go", "c.go")},
	} {
		if got := MergeCarried(fresh, tc.prior, tc.carry, tc.scope); !reflect.DeepEqual(got, fresh) {
			t.Errorf("%s: merged = %s\nwant the fresh run", tc.name, asJSON(t, got))
		}
	}
}

// TestOnlyTheToolsOwnSkipIsCarried: the tool's skip came out of its config and
// comes along with its tree, ahead of an older result for the file. Any other
// skip is this run's to work out.
func TestOnlyTheToolsOwnSkipIsCarried(t *testing.T) {
	scope := scopeOf("gen.ts", "x.test.ts")
	prior := &Tests{
		Skipped: []SkippedFile{
			{File: "x.test.ts", Reason: string(mutation.ExcludedTestFile)},
			{File: "gen.ts", Reason: string(mutation.ExcludedByStrykerConfig), Tree: originAt(2).Tree},
		},
		LastMeasured: []LanguageRun{{
			Tool: "stryker", Files: []string{"gen.ts"}, Mutation: &mutation.Report{},
			FileResults: map[string]FileResult{"gen.ts": {Killed: 1}},
		}},
	}
	got := MergeCarried(&Tests{}, prior, []string{"gen.ts", "x.test.ts"}, scope)
	if !slices.Equal(got.Skipped, prior.Skipped[1:]) || len(got.Languages) != 0 {
		t.Errorf("merged = %+v, want the one skip and no leg", got)
	}
}

// TestRunsThatMeasureNothingKeepTheLastResults follows one record through a
// failed leg and two skips, with a file that left the scope, and then carries
// from it.
func TestRunsThatMeasureNothingKeepTheLastResults(t *testing.T) {
	prior := goRun(t, 1, scopeOf("a.go", "b.go", "gone.go"),
		map[string]mutation.FileStat{"a.go": {Killed: 1}, "b.go": {Killed: 5, Survived: 1}, "gone.go": {Killed: 9, Survived: 9}},
		mutation.Mutant{File: "b.go", Line: 3, Op: "OP"}, mutation.Mutant{File: "gone.go", Line: 4, Op: "OP"})
	prior.Languages[0].MeasuredOn = "beta"
	first := maps.Clone(prior.Languages[0].FileResults)
	delete(first, "gone.go")
	scope := scopeOf("a.go", "b.go")

	// a.go was to be measured, and b.go carried, when the tool died.
	dead := &fakeAdapter{name: "gremlins", supportsExt: []string{".go"}, err: errAdapterBoom}
	next := MergeCarried(measureAt(t, 2, scope, []string{"a.go"}, dead), prior, []string{"b.go"}, scope)
	KeepLastMeasured(next, prior, scope)
	if lr := legByTool(t, next, "gremlins"); lr.Error == "" || lr.Mutation != nil || lr.FileResults != nil || !slices.Equal(lr.Files, []string{"a.go"}) {
		t.Errorf("the failed leg = %+v, want its error, no counts and the file it was given", lr)
	}

	for _, run := range []string{"failed", "skipped", "skipped again"} {
		if run != "failed" {
			last := reload(t, next)
			next = &Tests{Phase: "p", Scope: scope}
			KeepLastMeasured(next, last, scope)
		}
		if len(next.LastMeasured) != 1 {
			t.Fatalf("%s: last_measured has %d legs, want 1", run, len(next.LastMeasured))
		}
		lr := next.LastMeasured[0]
		if !maps.Equal(lr.FileResults, first) {
			t.Errorf("%s: rows = %+v\nwant the first run's %+v", run, lr.FileResults, first)
		}
		if m := lr.Mutation; m.Killed != 6 || m.Survived != 1 || len(m.Surviving) != 1 || m.Surviving[0].File != "b.go" {
			t.Errorf("%s: report = %+v, want the counts and survivor of a.go and b.go alone", run, m)
		}
		if lr.MeasuredOn != "beta" || lr.Settings != "fp-go" || !slices.Equal(lr.Files, []string{"a.go", "b.go"}) {
			t.Errorf("%s: leg = %+v, want it as recorded, without gone.go", run, lr)
		}
	}

	// The tool works again: what it measures and what is carried leave nothing
	// to keep.
	got := MergeCarried(goRun(t, 5, scope, map[string]mutation.FileStat{"a.go": {Killed: 2}}), reload(t, next), []string{"b.go"}, scope)
	KeepLastMeasured(got, next, scope)
	row := first["b.go"]
	row.Carried = true
	if lr := legByTool(t, got, "gremlins"); lr.FileResults["b.go"] != row || lr.Mutation.Killed != 7 {
		t.Errorf("the leg = %+v, want b.go carried from the first run", lr)
	}
	if len(got.LastMeasured) != 0 {
		t.Errorf("last_measured = %+v, want nothing: both files have a result", got.LastMeasured)
	}
}

// TestKeepLastMeasuredKeepsLegsApart: results from two legs stay under the host
// and settings each was measured with, and a file both hold is kept once, newest.
func TestKeepLastMeasuredKeepsLegsApart(t *testing.T) {
	leg := func(n int, from string, files ...string) LanguageRun {
		rows := map[string]FileResult{}
		for _, f := range files {
			rows[f] = FileResult{Killed: n, MeasuredAt: originAt(n).At}
		}
		return LanguageRun{Tool: "gremlins", Files: files, MeasuredOn: from, Settings: from, Mutation: &mutation.Report{}, FileResults: rows}
	}
	next := &Tests{LastMeasured: []LanguageRun{leg(9, "left over", "a.go")}}
	KeepLastMeasured(next, &Tests{
		Languages:    []LanguageRun{leg(2, "new", "a.go")},
		LastMeasured: []LanguageRun{leg(1, "old", "a.go", "b.go")},
	}, scopeOf("a.go", "b.go"))
	got := map[string]string{}
	for _, lr := range next.LastMeasured {
		if lr.Settings != lr.MeasuredOn {
			t.Errorf("the leg measured on %s has settings %s", lr.MeasuredOn, lr.Settings)
		}
		got[lr.MeasuredOn] = strings.Join(lr.Files, " ")
	}
	if want := map[string]string{"new": "a.go", "old": "b.go"}; !maps.Equal(got, want) {
		t.Errorf("kept %v, want %v", got, want)
	}
}

// TestKeepLastMeasuredKeepsTheToolsOwnSkips: in place of "no adapter", and beside
// a leg that failed or never had the file, but not over what this run found out,
// and not for a file that left the scope.
func TestKeepLastMeasuredKeepsTheToolsOwnSkips(t *testing.T) {
	scope := scopeOf("gen.ts", "x.test.ts", "c.ts")
	byConfig := string(mutation.ExcludedByStrykerConfig)
	was := SkippedFile{File: "gen.ts", Reason: byConfig, Tree: originAt(1).Tree, Settings: "fp-ts"}
	prior := &Tests{Skipped: []SkippedFile{
		{File: "x.test.ts", Reason: string(mutation.ExcludedTestFile)},
		was,
		{File: "left.ts", Reason: byConfig, Tree: originAt(1).Tree},
	}}
	noAdapter := func(file string) SkippedFile {
		return SkippedFile{File: file, Reason: "no mutation adapter for .ts"}
	}
	again := SkippedFile{File: "gen.ts", Reason: byConfig, Tree: originAt(2).Tree}
	measured := &mutation.Report{Files: map[string]mutation.FileStat{}}
	for _, tc := range []struct {
		name string
		next Tests
		want []SkippedFile
	}{
		{"mutation skipped", Tests{Skipped: []SkippedFile{noAdapter("c.ts"), noAdapter("./gen.ts"), noAdapter("x.test.ts")}},
			[]SkippedFile{noAdapter("c.ts"), was, noAdapter("x.test.ts")}},
		{"the leg failed", Tests{Languages: []LanguageRun{{Tool: "stryker", Files: []string{"gen.ts"}, Error: "died"}}}, []SkippedFile{was}},
		{"skipped again", Tests{Skipped: []SkippedFile{again}}, []SkippedFile{again}},
		{"measured", Tests{Languages: []LanguageRun{{Tool: "stryker", Mutation: measured, FileResults: map[string]FileResult{"gen.ts": {}}}}}, nil},
		{"left unmeasured", Tests{Languages: []LanguageRun{{Tool: "stryker", Mutation: measured, FileResults: map[string]FileResult{"c.ts": {}}, NotMeasured: []string{"gen.ts"}}}}, nil},
		{"left unmeasured, as another file was", Tests{Languages: []LanguageRun{{Tool: "stryker", Mutation: measured, FileResults: map[string]FileResult{}, NotMeasured: []string{"c.ts"}}}}, []SkippedFile{was}},
	} {
		was := slices.Clone(tc.next.Skipped)
		next := tc.next
		KeepLastMeasured(&next, prior, scope)
		if !slices.Equal(next.Skipped, tc.want) {
			t.Errorf("%s: skipped = %+v\nwant %+v", tc.name, next.Skipped, tc.want)
		}
		if !slices.Equal(tc.next.Skipped, was) {
			t.Errorf("%s: the list the run came with was written to", tc.name)
		}
	}
}

// TestUnmeasuredFileIsAskedAboutAgain: Stryker used to leave gen.ts out, and a
// later run was handed it and got nothing. That run flags the file, and the one
// after it measures it instead of carrying the old skip.
func TestUnmeasuredFileIsAskedAboutAgain(t *testing.T) {
	scope := scopeOf("c.ts", "gen.ts")
	files := []string{"c.ts", "gen.ts"}
	rows := map[string]mutation.FileStat{"c.ts": {Killed: 1}}
	prior := reload(t, measureAt(t, 1, scope, files, tsAdapter(reportOf("stryker", rows), "gen.ts")))
	report := reportOf("stryker", rows)
	report.NotMeasured = []string{"./gen.ts"}

	next := MergeCarried(measureAt(t, 2, scope, []string{"gen.ts"}, tsAdapter(report)), prior, []string{"c.ts"}, scope)
	KeepLastMeasured(next, prior, scope)
	if flags := unmeasuredFlags(next); len(flags) != 1 || !strings.Contains(flags[0], "gen.ts") || len(next.Skipped) != 0 {
		t.Errorf("FLAGs = %q, skipped = %+v, want gen.ts flagged and no skip", flags, next.Skipped)
	}

	h := history(map[string]string{"c.ts": "1", "gen.ts": "1"}, nil)
	checkPlan(t, PlanCarry(carryInput(reload(t, next), h, scope, files...), h), files, "gen.ts")
}

// TestUsablePrior: only a tests.json that verify.toml is the other half of.
func TestUsablePrior(t *testing.T) {
	at := originAt(1).At
	prior := &Tests{GeneratedAt: at, MeasuredTree: originAt(1).Tree}
	verdict := func(at time.Time, tree string) *Verify {
		return &Verify{Verify: VerifyMeta{GeneratedAt: at, MeasuredTree: tree}}
	}
	for _, tc := range []struct {
		name    string
		prior   *Tests
		verdict *Verify
		usable  bool
	}{
		{"one run", prior, verdict(at, originAt(1).Tree), true},
		{"a verify.toml without its tree", prior, verdict(at, ""), true},
		{"no tests.json", nil, verdict(at, ""), false},
		{"no verify.toml", prior, nil, false},
		{"two runs", prior, verdict(at.Add(time.Second), originAt(1).Tree), false},
		{"two trees", prior, verdict(at, originAt(2).Tree), false},
	} {
		if got := UsablePrior(tc.prior, tc.verdict); (got != nil) != tc.usable || got != nil && got != tc.prior {
			t.Errorf("%s: usable = %v, want %v", tc.name, got != nil, tc.usable)
		}
	}
}
