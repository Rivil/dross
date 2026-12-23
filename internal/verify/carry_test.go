package verify

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/treefp"
)

// fakeTrees is a repository's recorded trees: originAt(n)'s tree holds
// files[n-1], path to content.
type fakeTrees struct {
	files []map[string]string
	gone  map[int]bool
	// ensureErr, changedErr and blobErr fail that call for every tree.
	ensureErr, changedErr, blobErr error

	calls   int
	commits []string // the commit of each Ensure
}

// history is a fakeTrees whose first tree is start, each later one the tree
// before it with edits applied. An edit to "" deletes the path.
func history(start map[string]string, edits ...map[string]string) *fakeTrees {
	h := &fakeTrees{files: []map[string]string{start}, gone: map[int]bool{}}
	for _, e := range edits {
		next := maps.Clone(h.files[len(h.files)-1])
		for f, text := range e {
			if text == "" {
				delete(next, f)
				continue
			}
			next[f] = text
		}
		h.files = append(h.files, next)
	}
	return h
}

func (h *fakeTrees) current() string { return originAt(len(h.files)).Tree }

func (h *fakeTrees) tree(id string) (int, map[string]string) {
	for i, files := range h.files {
		if originAt(i+1).Tree == id {
			return i + 1, files
		}
	}
	return 0, nil
}

func (h *fakeTrees) Ensure(tree, commit string) (bool, error) {
	h.calls++
	h.commits = append(h.commits, commit)
	n, files := h.tree(tree)
	return files != nil && !h.gone[n], h.ensureErr
}

func (h *fakeTrees) Changed(from, to string) ([]treefp.PathChange, error) {
	h.calls++
	_, a := h.tree(from)
	_, b := h.tree(to)
	var out []treefp.PathChange
	for f, text := range a {
		if now, ok := b[f]; !ok {
			out = append(out, treefp.PathChange{Path: f, Status: treefp.Deleted})
		} else if now != text {
			out = append(out, treefp.PathChange{Path: f, Status: treefp.Modified})
		}
	}
	for f := range b {
		if _, ok := a[f]; !ok {
			out = append(out, treefp.PathChange{Path: f, Status: treefp.Added})
		}
	}
	slices.SortFunc(out, func(x, y treefp.PathChange) int { return strings.Compare(x.Path, y.Path) })
	return out, h.changedErr
}

func (h *fakeTrees) Blob(tree, file string) ([]byte, bool, error) {
	h.calls++
	_, files := h.tree(tree)
	text, ok := files[file]
	return []byte(text), ok, h.blobErr
}

// tsAdapter and netAdapter are the other two legs; what they report is up to
// the test.
func tsAdapter(report *mutation.Report, excluded ...string) *excludingAdapter {
	a := &excludingAdapter{name: "stryker", exts: []string{".ts"}, static: realStryker, report: *report}
	for _, f := range excluded {
		a.excluded = append(a.excluded, mutation.Exclusion{File: f, Reason: mutation.ExcludedByStrykerConfig})
	}
	return a
}

func netAdapter(report *mutation.Report) *fakeAdapter {
	return &fakeAdapter{name: "stryker-net", supportsExt: []string{".cs"}, report: report}
}

var carryAdapters = []mutation.Adapter{
	goAdapter(reportOf("gremlins", nil)),
	tsAdapter(reportOf("stryker", nil)),
	netAdapter(reportOf("stryker-net", nil)),
}

// carryFixture is a phase of three packages and a web app. a/a.go and web/a.ts
// have survivors, a/zero.go only an uncovered one; the rest are clean.
var (
	carryFiles = []string{"a/a.go", "a/clean.go", "a/zero.go", "a/sub/s.go", "ab/b.go", "web/a.ts", "web/b.ts"}
	carryStart = map[string]string{
		"a/a.go": "1", "a/clean.go": "1", "a/zero.go": "1", "a/sub/s.go": "1", "ab/b.go": "1",
		"web/a.ts": "1", "web/b.ts": "1", "web/a.spec.ts": "1",
		"a/a_test.go": "package a\n\nfunc TestOld(t *T) { old() }\n", "a/testdata/in.json": "1",
		"go.mod": "1", "package.json": "1", "docs/a.md": "1", "z/z.go": "1",
	}
)

// carryPrior is the fixture measured at origin 1, as the next run reads it.
func carryPrior(t *testing.T, scope *Scope) *Tests {
	t.Helper()
	return reload(t, measureAt(t, 1, scope, carryFiles,
		goAdapter(reportOf("gremlins", map[string]mutation.FileStat{
			"a/a.go": {Killed: 2, Survived: 1}, "a/clean.go": {Killed: 2}, "a/zero.go": {Survived: 1, NotCovered: 1},
			"a/sub/s.go": {Survived: 1}, "ab/b.go": {Survived: 1},
		})),
		tsAdapter(reportOf("stryker", map[string]mutation.FileStat{
			"web/a.ts": {Survived: 1}, "web/b.ts": {Killed: 1},
		}))))
}

// carryInput is a re-verify of prior at h's newest tree, with nothing else
// moved.
func carryInput(prior *Tests, h *fakeTrees, scope *Scope, files ...string) CarryInput {
	in := CarryInput{
		Prior: prior, Tree: h.current(), Files: files, Scope: scope, Adapters: carryAdapters,
		Settings: map[string]string{"gremlins": "fp-go", "stryker": "fp-ts", "stryker-net": "fp-net"},
	}
	if prior != nil {
		in.Verdict = Skeleton(prior, nil)
	}
	return in
}

// measuring is the plan's files to measure, with the reason for each.
func measuring(plan CarryPlan) map[string]string {
	out := map[string]string{}
	for _, leg := range plan.Legs {
		for _, m := range leg.Measure {
			out[m.File] = m.Why
		}
	}
	return out
}

func carrying(plan CarryPlan) []string {
	var out []string
	for _, leg := range plan.Legs {
		out = append(out, leg.Carry...)
	}
	slices.Sort(out)
	return out
}

// checkPlan fails unless the plan measures exactly measure and carries the rest
// of files.
func checkPlan(t *testing.T, plan CarryPlan, files []string, measure ...string) {
	t.Helper()
	slices.Sort(measure)
	if got := slices.Sorted(maps.Keys(measuring(plan))); !slices.Equal(got, measure) {
		t.Errorf("measures %v, want %v\nreasons: %v", got, measure, measuring(plan))
	}
	var rest []string
	for _, f := range files {
		if !slices.Contains(measure, f) {
			rest = append(rest, f)
		}
	}
	slices.Sort(rest)
	if got := carrying(plan); !slices.Equal(got, rest) {
		t.Errorf("carries %v, want %v", got, rest)
	}
}

// TestPlanCarryComparesFiles: a file is measured when it changed or is new, and
// no verdict changes that.
func TestPlanCarryComparesFiles(t *testing.T) {
	scope := scopeOf(append([]string{"a/new.go"}, carryFiles...)...)
	prior := carryPrior(t, scope)

	same := history(carryStart)
	for _, verdict := range []string{"pass", "fail", "partial", "pending"} {
		in := carryInput(prior, same, scope, carryFiles...)
		in.Verdict.Verify.Verdict = verdict
		plan := PlanCarry(in, same)
		checkPlan(t, plan, carryFiles)
		if plan.NotRemeasured != nil {
			t.Errorf("%s: nothing changed, but %v is listed", verdict, plan.NotRemeasured)
		}
	}

	edited := history(carryStart, map[string]string{"a/a.go": "2"})
	plan := PlanCarry(carryInput(prior, edited, scope, carryFiles...), edited)
	checkPlan(t, plan, carryFiles, "a/a.go")
	if why := measuring(plan)["a/a.go"]; why != whyChanged {
		t.Errorf("a/a.go is measured because %q", why)
	}
	if want := []string{"gremlins", "stryker"}; len(plan.Legs) != 2 || plan.Legs[0].Tool != want[0] || plan.Legs[1].Tool != want[1] {
		t.Errorf("legs = %+v, want %v", plan.Legs, want)
	}

	// A result another tool recorded for the file is not this tool's to keep.
	other := carryPrior(t, scope)
	other.Languages[0].Tool = "retired"
	checkPlan(t, PlanCarry(carryInput(other, same, scope, carryFiles...), same), carryFiles, carryFiles[:5]...)

	added := history(carryStart, map[string]string{"a/new.go": "1"})
	files := append([]string{"a/new.go"}, carryFiles...)
	plan = PlanCarry(carryInput(prior, added, scope, files...), added)
	checkPlan(t, plan, files, "a/new.go")
	if why := measuring(plan)["a/new.go"]; why != whyNoResult {
		t.Errorf("a/new.go is measured because %q", why)
	}
}

// TestPlanCarryFullReasons: everything is measured, and each cause says which it
// was.
func TestPlanCarryFullReasons(t *testing.T) {
	seen := map[string]string{}
	for _, tc := range []struct {
		name   string
		mutate func(in *CarryInput, h *fakeTrees)
		want   string
		// asksGit is whether a tree may be read at all.
		asksGit bool
		// only limits the case to one leg's files.
		only string
	}{
		{name: "--full", want: whyFull, mutate: func(in *CarryInput, _ *fakeTrees) { in.Full = true }},
		{name: "no earlier run", want: whyNoPrior, mutate: func(in *CarryInput, _ *fakeTrees) { in.Prior, in.Verdict = nil, nil }},
		{name: "no verify.toml", want: whyNoVerdict, mutate: func(in *CarryInput, _ *fakeTrees) { in.Verdict = nil }},
		{name: "generated_at differs", want: whyOtherRun, mutate: func(in *CarryInput, _ *fakeTrees) {
			in.Verdict.Verify.GeneratedAt = in.Verdict.Verify.GeneratedAt.Add(time.Second)
		}},
		{name: "measured_tree differs", want: whyOtherTree, mutate: func(in *CarryInput, _ *fakeTrees) {
			in.Verdict.Verify.MeasuredTree = originAt(9).Tree
		}},
		{name: "no current tree", want: whyNoCurrentTree, mutate: func(in *CarryInput, _ *fakeTrees) { in.Tree = "" }},
		{name: "no recorded tree", want: whyNoTree, mutate: func(in *CarryInput, _ *fakeTrees) {
			eachRow(in.Prior, func(r *FileResult) { r.Tree, r.Commit = "", "" })
		}},
		{name: "malformed tree", want: whyBadTree, mutate: func(in *CarryInput, _ *fakeTrees) {
			eachRow(in.Prior, func(r *FileResult) { r.Tree = "--upload-pack=x" })
		}},
		{name: "malformed commit", want: whyBadTree, mutate: func(in *CarryInput, _ *fakeTrees) {
			eachRow(in.Prior, func(r *FileResult) { r.Commit = "HEAD" })
		}},
		{name: "tree gone", want: whyTreeGone, asksGit: true, mutate: func(_ *CarryInput, h *fakeTrees) { h.gone[1] = true }},
		{name: "no per-file rows", want: whyNoRows, mutate: func(in *CarryInput, _ *fakeTrees) {
			for i := range in.Prior.Languages {
				in.Prior.Languages[i].FileResults = nil
			}
		}},
		{name: "settings changed", want: whySettings, mutate: func(in *CarryInput, _ *fakeTrees) {
			in.Settings = map[string]string{"gremlins": "new", "stryker": "new"}
		}},
		{name: "settings unknown", want: whyNoSettings, mutate: func(in *CarryInput, _ *fakeTrees) {
			// Both sides unknown is the case a plain comparison takes for a match.
			in.Settings = nil
			for i := range in.Prior.Languages {
				in.Prior.Languages[i].Settings = ""
			}
		}},
		{name: "go.mod", only: "gremlins", asksGit: true, want: "go.mod changed, which can change every gremlins result",
			mutate: func(_ *CarryInput, h *fakeTrees) { h.files[1]["go.mod"] = "2" }},
		{name: "package.json", only: "stryker", asksGit: true, want: "package.json changed, which can change every stryker result",
			mutate: func(_ *CarryInput, h *fakeTrees) { h.files[1]["package.json"] = "2" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := scopeOf(carryFiles...)
			h := history(carryStart, nil)
			in := carryInput(carryPrior(t, scope), h, scope, carryFiles...)
			// Something moved, so a case that skips its check carries files.
			h.files[1]["docs/a.md"] = "2"
			tc.mutate(&in, h)

			plan := PlanCarry(in, h)
			forced := carryFiles
			if tc.only != "" {
				ext := map[string]string{"gremlins": ".go", "stryker": ".ts"}[tc.only]
				forced = slices.DeleteFunc(slices.Clone(carryFiles), func(f string) bool { return !strings.HasSuffix(f, ext) })
			}
			checkPlan(t, plan, carryFiles, slices.Clone(forced)...)
			for f, why := range measuring(plan) {
				if why != tc.want {
					t.Errorf("%s is measured because %q, want %q", f, why, tc.want)
				}
			}
			if !tc.asksGit && h.calls > 0 {
				t.Errorf("trees were read %d time(s)", h.calls)
			}
		})
		if was, dup := seen[tc.want]; dup && tc.want != whyBadTree {
			t.Errorf("%s and %s give the same reason", was, tc.name)
		}
		seen[tc.want] = tc.name
	}
}

// eachRow edits every per-file row of t in place.
func eachRow(t *Tests, edit func(*FileResult)) {
	for _, legs := range [][]LanguageRun{t.Languages, t.LastMeasured} {
		for _, lr := range legs {
			for f, row := range lr.FileResults {
				edit(&row)
				lr.FileResults[f] = row
			}
		}
	}
}

// TestPlanCarryHandEditedVerdict: a verify.toml that lost its tree is still this
// run's, as the freshness check has it.
func TestPlanCarryHandEditedVerdict(t *testing.T) {
	scope := scopeOf(carryFiles...)
	h := history(carryStart)
	in := carryInput(carryPrior(t, scope), h, scope, carryFiles...)
	in.Verdict.Verify.MeasuredTree = ""
	checkPlan(t, PlanCarry(in, h), carryFiles)
}

// TestPlanCarryGitFailure: a git that could not answer is not a "no change", and
// the reason says what it said.
func TestPlanCarryGitFailure(t *testing.T) {
	boom := errors.New("git is wedged")
	for name, fail := range map[string]func(*fakeTrees){
		"ensure":  func(h *fakeTrees) { h.ensureErr = boom },
		"changed": func(h *fakeTrees) { h.changedErr = boom },
		"blob":    func(h *fakeTrees) { h.blobErr = boom },
	} {
		scope := scopeOf(carryFiles...)
		h := history(carryStart, map[string]string{"docs/a.md": "2"})
		fail(h)
		plan := PlanCarry(carryInput(carryPrior(t, scope), h, scope, carryFiles...), h)
		checkPlan(t, plan, carryFiles, slices.Clone(carryFiles)...)
		for f, why := range measuring(plan) {
			if !strings.Contains(why, boom.Error()) {
				t.Errorf("%s: %s is measured because %q", name, f, why)
			}
		}
	}
}

// TestPlanCarryPerFileTree: a/a.go was last measured at tree 1 and the rest at
// tree 2, with go.mod edited between the two. Each file answers for its own tree.
func TestPlanCarryPerFileTree(t *testing.T) {
	files := []string{"a/a.go", "ab/b.go"}
	scope := scopeOf(files...)
	prior := reload(t, MergeCarried(
		goRun(t, 2, scope, map[string]mutation.FileStat{"ab/b.go": {Killed: 1}}),
		goRun(t, 1, scope, map[string]mutation.FileStat{"a/a.go": {Killed: 1}}),
		[]string{"a/a.go"}, scope))

	h := history(carryStart, map[string]string{"go.mod": "2"}, map[string]string{"docs/a.md": "2"})
	plan := PlanCarry(carryInput(prior, h, scope, files...), h)
	checkPlan(t, plan, files, "a/a.go")
	if want := []string{originAt(1).Commit, originAt(2).Commit}; !slices.Equal(h.commits, want) {
		t.Errorf("trees were looked for at commits %v, want each row's own %v", h.commits, want)
	}

	// The same with no edit between them, and tree 1 gone.
	h = history(carryStart, nil, map[string]string{"docs/a.md": "2"})
	h.gone[1] = true
	plan = PlanCarry(carryInput(prior, h, scope, files...), h)
	checkPlan(t, plan, files, "a/a.go")
	if why := measuring(plan)["a/a.go"]; why != whyTreeGone {
		t.Errorf("a/a.go is measured because %q", why)
	}
}

// TestPlanCarryGoTests: which of a package's files a test change reaches, by
// what the change was.
func TestPlanCarryGoTests(t *testing.T) {
	old := carryStart["a/a_test.go"]
	grown := old + "\nfunc TestNew(t *T) { fresh() }\n"
	edited := strings.Replace(old, "old()", "other()", 1)
	goFiles := carryFiles[:5]
	withSurvivors := []string{"a/a.go", "a/zero.go"}
	all := []string{"a/a.go", "a/clean.go", "a/zero.go"}

	for _, tc := range []struct {
		name string
		edit map[string]string
		want []string
		why  string
	}{
		{"a test was added", map[string]string{"a/a_test.go": grown}, withSurvivors, "a/a_test.go has new tests"},
		{"a new file of tests", map[string]string{"a/b_test.go": grown}, withSurvivors, "a/b_test.go has new tests"},
		{"a test was edited", map[string]string{"a/a_test.go": edited}, all, "existing tests in a/a_test.go changed"},
		{"a test file was deleted", map[string]string{"a/a_test.go": ""}, all, "the tests in a/a_test.go were deleted"},
		{"a fixture changed", map[string]string{"a/testdata/in.json": "2"}, all, "a/testdata/in.json changed"},
		{"a fixture manifest was added", map[string]string{"a/testdata/ts/package.json": "1"}, all, "a/testdata/ts/package.json changed"},
		{"the worst wins, listed last", map[string]string{"a/a_test.go": grown, "a/z_test.go": "package a\n\nvar x = 1\n"}, all, "existing tests in a/z_test.go changed"},
		{"the worst wins, listed first", map[string]string{"a/a_test.go": edited, "a/z_test.go": grown}, all, "existing tests in a/a_test.go changed"},
		{"another package's test", map[string]string{"z/z_test.go": grown}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := scopeOf(carryFiles...)
			h := history(carryStart, tc.edit)
			plan := PlanCarry(carryInput(carryPrior(t, scope), h, scope, goFiles...), h)
			checkPlan(t, plan, goFiles, slices.Clone(tc.want)...)
			for f, why := range measuring(plan) {
				if !strings.HasPrefix(why, tc.why) {
					t.Errorf("%s is measured because %q, want %q", f, why, tc.why)
				}
			}
		})
	}
}

// TestPlanCarryStrykerTests: a Stryker leg has no packages, and dross does not
// read its tests, so the kind of change is all there is to go on.
func TestPlanCarryStrykerTests(t *testing.T) {
	tsFiles := carryFiles[5:]
	for name, tc := range map[string]struct {
		edit map[string]string
		want []string
	}{
		"new":                 {map[string]string{"web/foo.spec.ts": "1"}, []string{"web/a.ts"}},
		"new, far away":       {map[string]string{"e2e/foo.spec.ts": "1"}, []string{"web/a.ts"}},
		"changed":             {map[string]string{"web/a.spec.ts": "2"}, []string{"web/a.ts", "web/b.ts"}},
		"deleted":             {map[string]string{"web/a.spec.ts": ""}, []string{"web/a.ts", "web/b.ts"}},
		"new and one deleted": {map[string]string{"web/a.spec.ts": "", "web/foo.spec.ts": "1"}, []string{"web/a.ts", "web/b.ts"}},
	} {
		t.Run(name, func(t *testing.T) {
			scope := scopeOf(carryFiles...)
			h := history(carryStart, tc.edit)
			plan := PlanCarry(carryInput(carryPrior(t, scope), h, scope, carryFiles...), h)
			checkPlan(t, plan, carryFiles, tc.want...)
			if len(plan.Legs) != 2 || plan.Legs[1].Tool != "stryker" || len(plan.Legs[1].Carry)+len(tc.want) != len(tsFiles) {
				t.Errorf("legs = %+v", plan.Legs)
			}
		})
	}
}

// TestPlanCarryRanges: the file is the same and the phase's lines in it moved,
// which is what a new base does.
func TestPlanCarryRanges(t *testing.T) {
	for name, tc := range map[string]struct {
		recorded []EffectiveRange
		hunks    []Range
		carried  bool
	}{
		"inside one range":         {[]EffectiveRange{{Start: 10, End: 20}}, []Range{{12, 20}}, true},
		"across adjacent ranges":   {[]EffectiveRange{{Start: 16, End: 20}, {Start: 10, End: 15}}, []Range{{12, 18}}, true},
		"across a gap":             {[]EffectiveRange{{Start: 10, End: 14}, {Start: 16, End: 20}}, []Range{{12, 18}}, false},
		"one line past the end":    {[]EffectiveRange{{Start: 10, End: 20}}, []Range{{20, 21}}, false},
		"before the start":         {[]EffectiveRange{{Start: 10, End: 20}}, []Range{{9, 12}}, false},
		"only the second hunk out": {[]EffectiveRange{{Start: 10, End: 20}}, []Range{{10, 11}, {30, 31}}, false},
		"no hunk left":             {[]EffectiveRange{{Start: 10, End: 20}}, nil, false},
		"a hunk no tool accepts":   {[]EffectiveRange{{Start: 10, End: 20}}, []Range{{15, 12}}, false},
		"measured whole":           {nil, []Range{{1, 500}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			scope := scopeWithHunks([]string{"web/a.ts"}, map[string][]Range{"web/a.ts": tc.hunks})
			prior := measureAt(t, 1, scope, []string{"web/a.ts"},
				tsAdapter(reportOf("stryker", map[string]mutation.FileStat{"web/a.ts": {Killed: 1}})))
			prior.Languages[0].Ranges = nil
			if tc.recorded != nil {
				prior.Languages[0].Ranges = map[string][]EffectiveRange{"web/a.ts": tc.recorded}
			}
			h := history(carryStart)
			plan := PlanCarry(carryInput(prior, h, scope, "web/a.ts"), h)
			if tc.carried {
				checkPlan(t, plan, []string{"web/a.ts"})
				return
			}
			checkPlan(t, plan, []string{"web/a.ts"}, "web/a.ts")
			if why := measuring(plan)["web/a.ts"]; why != whyRanges {
				t.Errorf("measured because %q", why)
			}
		})
	}
}

// TestPlanCarryNeverPlansUnmutable: files no tool can mutate are in neither
// list, whatever is recorded or changed, and a deleted one is too.
func TestPlanCarryNeverPlansUnmutable(t *testing.T) {
	inScope := append([]string{"a/a_test.go", "a/testdata/x.go", "web/a.spec.ts", "web/x,y.ts", "docs/a.md", "a/gone.go"}, carryFiles...)
	scope := scopeOf(inScope...)
	start := maps.Clone(carryStart)
	maps.Copy(start, map[string]string{"a/gone.go": "1", "a/testdata/x.go": "1", "web/x,y.ts": "1"})
	h := history(start, map[string]string{"a/gone.go": ""})

	prior := carryPrior(t, scope)
	prior.Languages[0].FileResults["a/gone.go"] = prior.Languages[0].FileResults["a/a.go"]
	onDisk := slices.DeleteFunc(slices.Clone(inScope), func(f string) bool { return f == "a/gone.go" })

	checkPlan(t, PlanCarry(carryInput(prior, h, scope, onDisk...), h), carryFiles)
	full := carryInput(prior, h, scope, onDisk...)
	full.Full = true
	checkPlan(t, PlanCarry(full, h), carryFiles, slices.Clone(carryFiles)...)

	// Nothing a tool can mutate: no leg, so nothing to launch.
	if plan := PlanCarry(carryInput(prior, h, scope, "a/a_test.go", "a/testdata/x.go", "web/a.spec.ts", "docs/a.md"), h); len(plan.Legs) != 0 {
		t.Errorf("legs = %+v, want none", plan.Legs)
	}
}

// TestPlanCarryToolSkips: web/gen.ts is excluded by Stryker's config. The skip
// is carried until the file, the config or the settings move.
func TestPlanCarryToolSkips(t *testing.T) {
	files := []string{"web/a.ts", "web/gen.ts"}
	scope := scopeOf(files...)
	start := maps.Clone(carryStart)
	start["web/gen.ts"] = "1"
	a := mutation.FileStat{Killed: 1}

	for name, tc := range map[string]struct {
		edit     map[string]string
		settings string
		want     []string
	}{
		"unchanged":          {nil, "fp-ts", nil},
		"docs changed":       {map[string]string{"docs/a.md": "2"}, "fp-ts", nil},
		"a test changed":     {map[string]string{"web/a.spec.ts": "2"}, "fp-ts", []string{"web/a.ts"}},
		"the file changed":   {map[string]string{"web/gen.ts": "2"}, "fp-ts", []string{"web/gen.ts"}},
		"the config changed": {map[string]string{"web/stryker.config.json": "1"}, "fp-ts", files},
		"settings changed":   {nil, "new", files},
	} {
		t.Run(name, func(t *testing.T) {
			prior := reload(t, measureAt(t, 1, scope, files,
				tsAdapter(reportOf("stryker", map[string]mutation.FileStat{"web/a.ts": a}), "web/gen.ts")))
			h := history(start, tc.edit)
			in := carryInput(prior, h, scope, files...)
			in.Settings["stryker"] = tc.settings
			checkPlan(t, PlanCarry(in, h), files, slices.Clone(tc.want)...)
		})
	}

	// The tool left out all it was given, so there is no leg beside the skip.
	// Nothing changed, so nothing is launched.
	prior := priorOfOneSkip(t, scope)
	h := history(start, map[string]string{"docs/a.md": "2"})
	checkPlan(t, PlanCarry(carryInput(prior, h, scope, "web/gen.ts"), h), []string{"web/gen.ts"})
	if want := []string{originAt(1).Commit}; !slices.Equal(h.commits, want) {
		t.Errorf("the skip's tree was looked for at commit %v, want the run's %v", h.commits, want)
	}
}

// priorOfOneSkip is a run whose one file, web/gen.ts, the tool left out: a skip
// and no leg.
func priorOfOneSkip(t *testing.T, scope *Scope) *Tests {
	t.Helper()
	prior := reload(t, measureAt(t, 1, scope, []string{"web/gen.ts"}, tsAdapter(reportOf("stryker", nil), "web/gen.ts")))
	if len(prior.Languages) != 0 || len(prior.Skipped) != 1 {
		t.Fatalf("legs = %+v, skipped = %+v, want no leg and one skip", prior.Languages, prior.Skipped)
	}
	return prior
}

// TestPlanCarrySkipSettings: no file moves here, so the settings decide alone. A
// skip is judged by its own, and by the leg's only when it was recorded without.
func TestPlanCarrySkipSettings(t *testing.T) {
	const none = "no leg"
	for _, tc := range []struct {
		name      string
		skip, leg string // the recorded fingerprints
		want      string
	}{
		{"its own, no leg", "fp-ts", none, ""},
		{"its own moved, no leg", "older", none, whySettings},
		{"none, no leg", "", none, whyNoSettings},
		{"none, the leg's stand", "", "fp-ts", ""},
		{"none, the leg's moved", "", "older", whySettings},
		{"none, nor has the leg", "", "", whyNoSettings},
		{"its own, the leg's moved", "fp-ts", "older", ""},
		{"its own, the leg has none", "fp-ts", "", ""},
		{"its own moved, the leg's stand", "older", "fp-ts", whySettings},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := scopeOf("web/gen.ts")
			prior := priorOfOneSkip(t, scope)
			prior.Skipped[0].Settings = tc.skip
			if tc.leg != none {
				prior.Languages = []LanguageRun{{Tool: "stryker", Settings: tc.leg, Mutation: &mutation.Report{}}}
			}
			h := history(map[string]string{"web/gen.ts": "1"})
			plan := PlanCarry(carryInput(prior, h, scope, "web/gen.ts"), h)
			if tc.want == "" {
				checkPlan(t, plan, []string{"web/gen.ts"})
				return
			}
			checkPlan(t, plan, []string{"web/gen.ts"}, "web/gen.ts")
			if why := measuring(plan)["web/gen.ts"]; why != tc.want {
				t.Errorf("measured because %q, want %q", why, tc.want)
			}
		})
	}
}

// TestPlanCarryAsksOnceAboutAnOldSkip: the run that asks again leaves a skip with
// its settings, and the one after it has nothing to ask.
func TestPlanCarryAsksOnceAboutAnOldSkip(t *testing.T) {
	scope := scopeOf("web/gen.ts")
	files := []string{"web/gen.ts"}
	old := priorOfOneSkip(t, scope)
	old.Skipped[0].Settings = ""
	h := history(map[string]string{"web/gen.ts": "1"}, nil)
	checkPlan(t, PlanCarry(carryInput(old, h, scope, files...), h), files, files...)

	next := measureAt(t, 2, scope, files, tsAdapter(reportOf("stryker", nil), files...))
	KeepLastMeasured(next, old, scope)
	checkPlan(t, PlanCarry(carryInput(reload(t, next), h, scope, files...), h), files)
}

// TestPlanCarryNotRemeasured: the changes the carried results do not answer for,
// and no others.
func TestPlanCarryNotRemeasured(t *testing.T) {
	newTest := "package a\n\nfunc TestNew(t *T) {}\n"
	for name, tc := range map[string]struct {
		edit map[string]string
		want []string
	}{
		"a doc and an untouched source": {map[string]string{"docs/a.md": "2", "z/z.go": "2"}, []string{"docs/a.md", "z/z.go"}},
		"a file that is measured":       {map[string]string{"a/a.go": "2", "docs/a.md": "2"}, []string{"docs/a.md"}},
		"a trigger for the other leg":   {map[string]string{"go.mod": "2"}, nil},
		"a test that was weighed":       {map[string]string{"a/a_test.go": "package a\n"}, nil},
		"a new test nothing needed":     {map[string]string{"a/sub/new_test.go": newTest, "web/a.ts": "2"}, nil},
		"a test of no planned package":  {map[string]string{"z/z_test.go": newTest}, []string{"z/z_test.go"}},
		"a fixture of no such package":  {map[string]string{"z/testdata/in.json": "1"}, []string{"z/testdata/in.json"}},
	} {
		t.Run(name, func(t *testing.T) {
			scope := scopeOf(carryFiles...)
			prior := carryPrior(t, scope)
			// Clean, so that a new test beside it measures nothing.
			prior.Languages[0].FileResults["a/sub/s.go"] = FileResult{Killed: 1, Tree: originAt(1).Tree, Commit: originAt(1).Commit}
			h := history(carryStart, tc.edit)
			got := PlanCarry(carryInput(prior, h, scope, carryFiles...), h).NotRemeasured
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("not re-measured: %v, want %v", got, tc.want)
			}
		})
	}

	// Two trees: ab/b.go changed after a/a.go's result and was measured again
	// then. Both are carried now, each up to date with its own tree, and only the
	// doc changed without anything being measured for it.
	files := []string{"a/a.go", "ab/b.go"}
	two := scopeOf(files...)
	prior := reload(t, MergeCarried(
		goRun(t, 2, two, map[string]mutation.FileStat{"ab/b.go": {Killed: 1}}),
		goRun(t, 1, two, map[string]mutation.FileStat{"a/a.go": {Killed: 1}}),
		[]string{"a/a.go"}, two))
	later := history(carryStart, map[string]string{"ab/b.go": "2", "docs/a.md": "2"}, map[string]string{"z/z.go": "2"})
	plan := PlanCarry(carryInput(prior, later, two, files...), later)
	checkPlan(t, plan, files)
	if want := []string{"docs/a.md", "z/z.go"}; !slices.Equal(plan.NotRemeasured, want) {
		t.Errorf("after a partial run, not re-measured: %v, want %v", plan.NotRemeasured, want)
	}

	// With nothing carried, no result is out of date.
	scope := scopeOf(carryFiles...)
	h := history(carryStart, map[string]string{"docs/a.md": "2"})
	in := carryInput(carryPrior(t, scope), h, scope, carryFiles...)
	in.Full = true
	if got := PlanCarry(in, h).NotRemeasured; got != nil {
		t.Errorf("a full run lists %v", got)
	}
}

// TestPlanCarryStrykerNet: the leg is measured whole or carried whole.
func TestPlanCarryStrykerNet(t *testing.T) {
	files := []string{"src/A.cs", "src/B.cs"}
	start := map[string]string{"src/A.cs": "1", "src/B.cs": "1", "src/Other.cs": "1", "src/App.csproj": "1", "docs/a.md": "1"}
	for name, tc := range map[string]struct {
		edit  map[string]string
		files []string
		whole bool
	}{
		"nothing":           {nil, files, false},
		"a doc":             {map[string]string{"docs/a.md": "2"}, files, false},
		"one of the files":  {map[string]string{"src/A.cs": "2"}, files, true},
		"an untouched .cs":  {map[string]string{"src/Other.cs": "2"}, files, true},
		"the project":       {map[string]string{"src/App.csproj": "2"}, files, true},
		"the tool's config": {map[string]string{"src/stryker-config.json": "1"}, files, true},
		// No trigger in the trees: only the file's missing row says so.
		"a file with no result": {map[string]string{"docs/a.md": "2"}, append([]string{"src/C.cs"}, files...), true},
	} {
		t.Run(name, func(t *testing.T) {
			scope := scopeOf(append([]string{"src/C.cs"}, files...)...)
			prior := measureAt(t, 1, scope, files, netAdapter(reportOf("stryker-net",
				map[string]mutation.FileStat{"src/A.cs": {Killed: 1}, "src/B.cs": {Killed: 1}})))
			prior.Languages[0].Settings = "fp-net"
			h := history(start, tc.edit)
			plan := PlanCarry(carryInput(prior, h, scope, tc.files...), h)
			if !tc.whole {
				checkPlan(t, plan, tc.files)
				return
			}
			checkPlan(t, plan, tc.files, slices.Clone(tc.files)...)
			if plan.NotRemeasured != nil {
				t.Errorf("the whole leg is measured, but %v is listed", plan.NotRemeasured)
			}
			if !slices.IsSortedFunc(plan.Legs[0].Measure, func(a, b PlannedFile) int { return strings.Compare(a.File, b.File) }) {
				t.Errorf("not sorted: %+v", plan.Legs[0].Measure)
			}
		})
	}
}

// TestPlanCarryFromLastMeasured: a run that measured nothing leaves the earlier
// results in last_measured, and the next plan is made from those.
func TestPlanCarryFromLastMeasured(t *testing.T) {
	scope := scopeOf(carryFiles...)
	first := carryPrior(t, scope)
	skipped := measureAt(t, 2, scope, carryFiles)
	failed := measureAt(t, 2, scope, carryFiles,
		&fakeAdapter{name: "gremlins", supportsExt: []string{".go"}, err: errAdapterBoom},
		&fakeAdapter{name: "stryker", supportsExt: []string{".ts"}, err: errAdapterBoom})

	h := history(carryStart, nil, map[string]string{"ab/b.go": "2"})
	for name, run := range map[string]*Tests{"skipped": skipped, "failed": failed} {
		KeepLastMeasured(run, first, scope)
		prior := reload(t, run)
		t.Run(name, func(t *testing.T) {
			checkPlan(t, PlanCarry(carryInput(prior, h, scope, carryFiles...), h), carryFiles, "ab/b.go")
		})
	}
}

// TestPlanCarryIgnoredFile: a file git ignores is in no tree, so a diff that
// does not name it proves nothing.
func TestPlanCarryIgnoredFile(t *testing.T) {
	scope := scopeOf(carryFiles...)
	start := maps.Clone(carryStart)
	delete(start, "ab/b.go")
	h := history(start, map[string]string{"docs/a.md": "2"})
	plan := PlanCarry(carryInput(carryPrior(t, scope), h, scope, carryFiles...), h)
	checkPlan(t, plan, carryFiles, "ab/b.go")
	if why := measuring(plan)["ab/b.go"]; why != whyUntracked {
		t.Errorf("measured because %q", why)
	}
}

// TestPlanCarryJudgesSalvagedRowsAlike: the same results, once in tests.json and
// once left by a dead run with no tests.json beside them, make the same plan.
func TestPlanCarryJudgesSalvagedRowsAlike(t *testing.T) {
	goFiles, inA := carryFiles[:5], []string{"a/a.go", "a/clean.go", "a/zero.go"}
	oldTest := carryStart["a/a_test.go"]
	scopeTo := func(end int) *Scope {
		return scopeWithHunks(carryFiles, map[string][]Range{"web/a.ts": {{Start: 12, End: end}}})
	}
	for _, tc := range []struct {
		name   string
		edit   map[string]string
		mutate func(in *CarryInput, h *fakeTrees)
		want   []string
		why    string
	}{
		{name: "nothing moved"},
		{name: "source edited", edit: map[string]string{"a/a.go": "2"}, want: []string{"a/a.go"}, why: whyChanged},
		{name: "test edited", edit: map[string]string{"a/a_test.go": strings.Replace(oldTest, "old()", "other()", 1)},
			want: inA, why: "existing tests in a/a_test.go changed"},
		// a/clean.go is in the same package and has no survivor.
		{name: "test added", edit: map[string]string{"a/a_test.go": oldTest + "\nfunc TestNew(t *T) {}\n"},
			want: []string{"a/a.go", "a/zero.go"}, why: "a/a_test.go has new tests, and this file has survivors they may kill"},
		{name: "testdata", edit: map[string]string{"a/testdata/in.json": "2"},
			want: inA, why: "a/testdata/in.json changed, and its package's tests may read it"},
		{name: "go.mod", edit: map[string]string{"go.mod": "2"},
			want: goFiles, why: "go.mod changed, which can change every gremlins result"},
		{name: "settings", mutate: func(in *CarryInput, _ *fakeTrees) { in.Settings["gremlins"] = "new" }, want: goFiles, why: whySettings},
		{name: "base moved", mutate: func(in *CarryInput, _ *fakeTrees) { in.Scope = scopeTo(21) }, want: []string{"web/a.ts"}, why: whyRanges},
		{name: "file ignored", mutate: func(_ *CarryInput, h *fakeTrees) {
			for _, files := range h.files {
				delete(files, "ab/b.go")
			}
		}, want: []string{"ab/b.go"}, why: whyUntracked},
		{name: "tree gone", mutate: func(_ *CarryInput, h *fakeTrees) { h.gone[1] = true }, want: carryFiles, why: whyTreeGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := func(salvaged bool) CarryPlan {
				scope := scopeTo(20)
				prior := carryPrior(t, scope)
				for i, lr := range prior.Languages {
					if lr.Tool == "stryker" {
						prior.Languages[i].Ranges = map[string][]EffectiveRange{"web/a.ts": {{Start: 10, End: 20}}}
					}
				}
				h := history(maps.Clone(carryStart), tc.edit)
				in := carryInput(prior, h, scope, carryFiles...)
				if salvaged {
					in.Prior, in.Verdict, in.Salvaged = nil, nil, prior.Languages
				}
				if tc.mutate != nil {
					tc.mutate(&in, h)
				}
				return PlanCarry(in, h)
			}
			recorded, salvaged := plan(false), plan(true)
			checkPlan(t, recorded, carryFiles, slices.Clone(tc.want)...)
			for f, why := range measuring(recorded) {
				if why != tc.why {
					t.Errorf("%s is measured because %q, want %q", f, why, tc.why)
				}
			}
			if !reflect.DeepEqual(salvaged, recorded) {
				t.Errorf("from a dead run: %+v\nfrom tests.json: %+v", salvaged, recorded)
			}
		})
	}
}

// TestPlanCarrySalvagedWithoutARecord: what the dead run finished is carried, and
// every other file is measured for the reason the record gives.
func TestPlanCarrySalvagedWithoutARecord(t *testing.T) {
	scope := scopeOf(carryFiles...)
	h := history(carryStart, nil)
	in := carryInput(nil, h, scope, carryFiles...)
	in.Salvaged = goRun(t, 1, scope, map[string]mutation.FileStat{"a/clean.go": {Killed: 2}, "ab/b.go": {Survived: 1}}).Languages

	plan := PlanCarry(in, h)
	checkPlan(t, plan, carryFiles, "a/a.go", "a/zero.go", "a/sub/s.go", "web/a.ts", "web/b.ts")
	for f, why := range measuring(plan) {
		if why != whyNoPrior {
			t.Errorf("%s is measured because %q, want %q", f, why, whyNoPrior)
		}
	}
}

// TestNewestOfRecordedAndSalvaged: a/a.go has a result in tests.json and one from
// a dead run. The plan judges, and both writers write, the same one of the two.
func TestNewestOfRecordedAndSalvaged(t *testing.T) {
	scope := scopeOf("a/a.go")
	files := []string{"a/a.go"}
	// Which of the two a row or a survivor is from shows in its number.
	const recorded, salvaged = 5, 7
	run := func(n, from int) *Tests {
		return goRun(t, n, scope, map[string]mutation.FileStat{"a/a.go": {Killed: from, Survived: 1}},
			mutation.Mutant{File: "a/a.go", Line: from, Op: "OP"})
	}
	// The file as it was at trees 1 and 2, and now.
	editedAfter1 := history(map[string]string{"a/a.go": "1"}, map[string]string{"a/a.go": "2"}, nil)
	putBack := history(map[string]string{"a/a.go": "1"}, map[string]string{"a/a.go": "2"}, map[string]string{"a/a.go": "1"})

	for _, tc := range []struct {
		name                   string
		recordedAt, salvagedAt int
		mutate                 func(record *Tests, dead []LanguageRun)
		trees                  *fakeTrees
		want                   int
		why                    string // "" when it is carried
	}{
		{"tests.json newer", 2, 1, nil, editedAfter1, recorded, ""},
		{"dead run newer", 1, 2, nil, editedAfter1, salvaged, ""},
		// The older result would do, and is not the one to go by.
		{"tests.json newer and stale", 2, 1, nil, putBack, recorded, whyChanged},
		{"dead run newer and stale", 1, 2, nil, putBack, salvaged, whyChanged},
		{"same time", 2, 2, func(_ *Tests, dead []LanguageRun) { dead[0].Settings = "older" }, editedAfter1, recorded, ""},
		{"no time in tests.json", 1, 2, func(record *Tests, _ []LanguageRun) {
			eachRow(record, func(r *FileResult) { r.MeasuredAt, r.Tree, r.Commit = time.Time{}, "", "" })
		}, editedAfter1, recorded, whyNoTree},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record, dead := run(tc.recordedAt, recorded), run(tc.salvagedAt, salvaged).Languages
			if tc.mutate != nil {
				tc.mutate(record, dead)
			}
			in := carryInput(record, tc.trees, scope, files...)
			in.Salvaged = dead
			plan := PlanCarry(in, tc.trees)
			if why := measuring(plan)["a/a.go"]; why != tc.why || (why == "") != slices.Equal(carrying(plan), files) {
				t.Errorf("carries %v and measures %v, want reason %q", carrying(plan), measuring(plan), tc.why)
			}

			combined := CombinedPrior(in.Prior, in.Verdict, dead, scope)
			kept := &Tests{}
			KeepLastMeasured(kept, combined, scope)
			for by, legs := range map[string][]LanguageRun{
				"MergeCarried":     MergeCarried(&Tests{}, combined, files, scope).Languages,
				"KeepLastMeasured": kept.LastMeasured,
			} {
				if len(legs) != 1 {
					t.Fatalf("%s wrote %d legs, want 1", by, len(legs))
				}
				row, survivors := legs[0].FileResults["a/a.go"], legs[0].Mutation.Surviving
				if row.Killed != tc.want || len(survivors) != 1 || survivors[0].Line != tc.want {
					t.Errorf("%s wrote %+v with survivors %+v, want result %d", by, row, survivors, tc.want)
				}
			}
		})
	}
}

// TestUnusableRecordStillOutdatesSalvage: tests.json has no verify.toml, so none
// of it is carried. Its result for a/a.go says all the same that the dead run's
// is out of date, when it is the newer one or nobody knows when it is from. One of
// the same time is the dead run's own, and says nothing against it.
func TestUnusableRecordStillOutdatesSalvage(t *testing.T) {
	files := []string{"a/a.go", "ab/b.go"}
	scope := scopeOf(files...)
	h := history(carryStart, nil, nil)
	one := mutation.FileStat{Killed: 1}
	for _, tc := range []struct {
		name                   string
		recordedAt, salvagedAt int
		untimed                bool // the record's row has no time
		measured               []string
	}{
		{"the record is newer", 2, 1, false, []string{"a/a.go"}},
		{"the dead run is newer", 1, 2, false, nil},
		{"same time", 2, 2, false, nil},
		{"no time in the record", 1, 2, true, []string{"a/a.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := carryInput(goRun(t, tc.recordedAt, scope, map[string]mutation.FileStat{"a/a.go": one}), h, scope, files...)
			in.Verdict = nil
			if tc.untimed {
				eachRow(in.Prior, func(r *FileResult) { r.MeasuredAt = time.Time{} })
			}
			in.Salvaged = goRun(t, tc.salvagedAt, scope, map[string]mutation.FileStat{"a/a.go": one, "ab/b.go": one}).Languages
			plan := PlanCarry(in, h)
			checkPlan(t, plan, files, slices.Clone(tc.measured)...)
			for f, why := range measuring(plan) {
				if why != whyNoVerdict {
					t.Errorf("%s is measured because %q, want %q", f, why, whyNoVerdict)
				}
			}

			// Nor does it come back beside a run that fails to measure the file.
			next := &Tests{}
			KeepLastMeasured(next, CombinedPrior(in.Prior, in.Verdict, in.Salvaged, scope), scope)
			var kept []string
			for f, r := range PriorResults(next) {
				kept = append(kept, f)
				if !r.Row.MeasuredAt.Equal(originAt(tc.salvagedAt).At) {
					t.Errorf("%s is kept from %v, which is not the dead run", f, r.Row.MeasuredAt)
				}
			}
			slices.Sort(kept)
			if !slices.Equal(kept, carrying(plan)) {
				t.Errorf("keeps %v, want %v", kept, carrying(plan))
			}
		})
	}
}

// TestPlanCarrySalvageRefused: the reasons a salvaged result is not carried
// whatever the record says.
func TestPlanCarrySalvageRefused(t *testing.T) {
	files := []string{"a/a.go", "ab/b.go"}
	scope := scopeOf(files...)
	h := history(carryStart, nil)
	rows := map[string]mutation.FileStat{"a/a.go": {Killed: 1}, "ab/b.go": {Killed: 1}}
	for name, record := range map[string]*Tests{"no record": nil, "a record": goRun(t, 1, scope, rows)} {
		for _, tc := range []struct {
			name   string
			mutate func(in *CarryInput)
			want   string
		}{
			{"--full", func(in *CarryInput) { in.Full = true }, whyFull},
			{"no current tree", func(in *CarryInput) { in.Tree = "" }, whyNoCurrentTree},
			{"no tree on the row", func(in *CarryInput) {
				eachRow(&Tests{Languages: in.Salvaged}, func(r *FileResult) { r.Tree, r.Commit = "", "" })
			}, whyNoTree},
		} {
			t.Run(name+", "+tc.name, func(t *testing.T) {
				in := carryInput(record, h, scope, files...)
				in.Salvaged = goRun(t, 2, scope, rows).Languages
				checkPlan(t, PlanCarry(in, h), files)
				tc.mutate(&in)
				plan := PlanCarry(in, h)
				checkPlan(t, plan, files, files...)
				for f, why := range measuring(plan) {
					if why != tc.want {
						t.Errorf("%s is measured because %q, want %q", f, why, tc.want)
					}
				}
			})
		}
	}
}

// TestCombinedPriorChangesNoInput, nor does anything done with what it returns.
func TestCombinedPriorChangesNoInput(t *testing.T) {
	files := []string{"a/a.go", "a/clean.go", "ab/b.go"}
	scope := scopeOf(files...)
	one := mutation.FileStat{Killed: 1, Survived: 1}
	record := goRun(t, 2, scope, map[string]mutation.FileStat{"a/a.go": one}, mutation.Mutant{File: "a/a.go", Line: 1})
	// Room behind the list is where a plain append would write.
	record.LastMeasured = append(make([]LanguageRun, 0, 4), goRun(t, 1, scope, map[string]mutation.FileStat{"a/clean.go": one}).Languages...)
	verdict := Skeleton(record, nil)
	dead := goRun(t, 3, scope, map[string]mutation.FileStat{"a/clean.go": one, "ab/b.go": one}, mutation.Mutant{File: "ab/b.go", Line: 1}).Languages
	// A row from before rows named their host is given one in the copy only.
	eachRow(&Tests{Languages: dead}, func(r *FileResult) { r.MeasuredOn = "" })
	recordWas, deadWas := asJSON(t, record), asJSON(t, dead)

	combined := CombinedPrior(record, verdict, dead, scope)
	if got := slices.Sorted(maps.Keys(PriorResults(combined))); !slices.Equal(got, files) {
		t.Errorf("combined holds %v, want %v", got, files)
	}
	MergeCarried(&Tests{}, combined, files, scope)
	KeepLastMeasured(&Tests{}, combined, scope)
	if got := asJSON(t, record); got != recordWas {
		t.Errorf("the record was written to:\n%s\nwas\n%s", got, recordWas)
	}
	if got := asJSON(t, dead); got != deadWas {
		t.Errorf("the salvaged legs were written to:\n%s\nwas\n%s", got, deadWas)
	}
	if behind := record.LastMeasured[:2][1]; behind.Tool != "" {
		t.Errorf("a leg was written behind the record's last_measured: %+v", behind)
	}

	if got := CombinedPrior(record, verdict, nil, scope); got != record {
		t.Errorf("with nothing salvaged: %+v, want the record itself", got)
	}
	failed := []LanguageRun{{Tool: "gremlins", Files: files, Error: "boom"}}
	if got := CombinedPrior(record, nil, failed, scope); got != nil {
		t.Errorf("with nothing that can be carried: %+v, want nil", got)
	}
}

// TestSalvagedFromTwoRuns: each row keeps the run that measured it, through the
// plan a next run would be dispatched with. a/clean.go is in both.
func TestSalvagedFromTwoRuns(t *testing.T) {
	files := []string{"a/a.go", "a/clean.go", "ab/b.go"}
	scope := scopeOf(append([]string{"a/zero.go"}, files...)...)
	one := mutation.FileStat{Killed: 1}
	h := history(carryStart, nil, nil)
	in := carryInput(nil, h, scope, files...)
	in.Salvaged = slices.Concat(
		goRunOn(t, 1, "helicon", scope, map[string]mutation.FileStat{"a/a.go": one, "a/clean.go": one}).Languages,
		goRunOn(t, 2, "anachryon", scope, map[string]mutation.FileStat{"a/clean.go": one, "ab/b.go": one}).Languages)
	checkPlan(t, PlanCarry(in, h), files)

	combined := reload(t, CombinedPrior(nil, nil, in.Salvaged, scope))
	fresh := goRunOn(t, 3, "gamma", scope, map[string]mutation.FileStat{"a/zero.go": one})
	rows := legByTool(t, MergeCarried(fresh, combined, files, scope), "gremlins").FileResults
	for f, want := range map[string]struct {
		run  int
		host string
	}{"a/a.go": {1, "helicon"}, "a/clean.go": {2, "anachryon"}, "ab/b.go": {2, "anachryon"}, "a/zero.go": {3, "gamma"}} {
		o := originAt(want.run)
		if row := rows[f]; row.Tree != o.Tree || row.Commit != o.Commit || !row.MeasuredAt.Equal(o.At) || row.MeasuredOn != want.host {
			t.Errorf("%s = %+v, want run %d on %s", f, row, want.run, want.host)
		}
	}
}

// TestSalvagedBesideARecordedSkip: the record's own answers count as they did,
// the skip's tree and commit among them.
func TestSalvagedBesideARecordedSkip(t *testing.T) {
	files := []string{"ab/b.go", "web/gen.ts"}
	scope := scopeOf(files...)
	start := maps.Clone(carryStart)
	start["web/gen.ts"] = "1"
	h := history(start, map[string]string{"docs/a.md": "2"}, map[string]string{"docs/a.md": "3"})
	in := carryInput(priorOfOneSkip(t, scope), h, scope, files...)
	in.Salvaged = goRun(t, 2, scope, map[string]mutation.FileStat{"ab/b.go": {Killed: 1}}).Languages

	checkPlan(t, PlanCarry(in, h), files)
	if want := []string{originAt(2).Commit, originAt(1).Commit}; !slices.Equal(h.commits, want) {
		t.Errorf("trees were looked for at commits %v, want %v", h.commits, want)
	}
	got := MergeCarried(&Tests{}, CombinedPrior(in.Prior, in.Verdict, in.Salvaged, scope), files, scope)
	if len(got.Skipped) != 1 || got.Skipped[0].File != "web/gen.ts" || len(got.Languages) != 1 {
		t.Errorf("skipped = %+v, legs = %+v, want the skip and the salvaged leg", got.Skipped, got.Languages)
	}
}
