package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/verify"
)

// notCoveredFixtureProfile is a go-cover profile for internal/fake/f.go with a
// count-0 block over lines 10-12 and a covered one over 20-22. Line 30 holds
// only the count-0 body of a one-line case arm, and line 40 a statement that
// ran around a closure that never did (notCoveredFixtureSource). Every other
// line of that file sits in no block; any other file is absent.
func notCoveredFixtureProfile(t *testing.T) *survivor.Profile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cover.out")
	body := "mode: set\n" +
		"github.com/x/y/internal/fake/f.go:10.1,12.2 1 0\n" +
		"github.com/x/y/internal/fake/f.go:20.1,22.2 1 1\n" +
		"github.com/x/y/internal/fake/f.go:30.15,30.27 1 0\n" +
		"github.com/x/y/internal/fake/f.go:40.2,40.26 1 1\n" +
		"github.com/x/y/internal/fake/f.go:40.28,40.43 1 0\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	prof, err := survivor.ParseProfile(path)
	if err != nil || prof == nil {
		t.Fatalf("parse fixture profile: %v", err)
	}
	return prof
}

// notCoveredFixtureSource writes the internal/fake/f.go that profile's lines 30
// and 40 describe. A recorded column only counts where the source has that
// operator, so the columns below need real operators under them.
func notCoveredFixtureSource(t *testing.T, repoRoot string) {
	t.Helper()
	lines := make([]string, 41)
	lines[0] = "package fake"
	lines[27] = "func arms(n int) string {"
	lines[28] = "\tswitch {"
	lines[29] = "\tcase n == 1: return \"one\"" // == at 9, the body from 15
	lines[30] = "\t}"
	lines[31] = "\treturn \"other\""
	lines[32] = "}"
	lines[38] = "func closure(a, b, c int) int {"
	lines[39] = "\treturn skip(func() bool { return a <= b }) + c" // <= at 37, + at 45
	lines[40] = "}"
	path := filepath.Join(repoRoot, "internal", "fake", "f.go")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestNotCoveredSplitAgreesWithDrainDerive: verify's split is the drain's
// classifier, not a second one that could drift from it. For every fixture
// position, no-block and count-0 land exactly where survivor.DeriveAt puts them.
func TestNotCoveredSplitAgreesWithDrainDerive(t *testing.T) {
	prof := notCoveredFixtureProfile(t)
	repoRoot := t.TempDir()
	notCoveredFixtureSource(t, repoRoot)
	c := profileClassifier{repoRoot: repoRoot, prof: prof}

	const neg, boundary = "CONDITIONALS_NEGATION", "CONDITIONALS_BOUNDARY"
	cases := []struct {
		file         string
		line, column int
		op           string
		want         mutation.Placement
	}{
		{"internal/fake/f.go", 5, 0, neg, mutation.PlacementNoBlock},   // no block
		{"internal/fake/f.go", 10, 0, neg, mutation.PlacementTestGap},  // count-0 block, first line
		{"internal/fake/f.go", 12, 0, neg, mutation.PlacementTestGap},  // count-0 block, last line
		{"internal/fake/f.go", 21, 0, neg, mutation.Unplaced},          // runs: the ceiling, not a gap
		{"internal/other/g.go", 3, 0, neg, mutation.PlacementTestGap},  // package never tested
		{"internal/fake/f.go", 30, 9, neg, mutation.PlacementNoBlock},  // the arm's condition, beside its body
		{"internal/fake/f.go", 30, 0, neg, mutation.PlacementTestGap},  // no column, and a count-0 block touches the line
		{"internal/fake/f.go", 30, 11, neg, mutation.PlacementTestGap}, // a column with no such operator
		{"internal/fake/f.go", 40, 37, boundary, mutation.PlacementTestGap},
		{"internal/fake/f.go", 40, 45, "ARITHMETIC_BASE", mutation.PlacementNoBlock},
		{"internal/fake/f.go", 40, 0, boundary, mutation.Unplaced}, // no column, and the line's best block ran
	}
	for _, tc := range cases {
		at := mutation.PosLabel(tc.file, tc.line, tc.column)
		got := c.ClassifyNotCovered(tc.file, tc.line, tc.column, tc.op)
		if got != tc.want {
			t.Errorf("%s = %q, want %q", at, got, tc.want)
		}
		d := survivor.DeriveAt(repoRoot, tc.file, tc.line, tc.column, tc.op, prof, true)
		if (got == mutation.PlacementNoBlock) != (d.Coverage == survivor.CoverageNoBlock) ||
			(got == mutation.PlacementTestGap) != (d.Coverage == survivor.CoverageNotCovered) {
			t.Errorf("%s: verify says %q, DeriveAt says %q", at, got, d.Coverage)
		}
	}

	none := profileClassifier{repoRoot: repoRoot}
	if got := none.ClassifyNotCovered("internal/fake/f.go", 5, 0, neg); got != mutation.Unplaced {
		t.Errorf("with no profile a no-block line = %q, want unplaced — no evidence is not uncoverable", got)
	}
	if got := c.ClassifyNotCovered("web/app.ts", 3, 0, neg); got != mutation.Unplaced {
		t.Errorf("a TypeScript survivor = %q, want unplaced — a Go profile says nothing about it", got)
	}
	if !c.Holds("internal/fake/f.go") || c.Holds("internal/other/g.go") || none.Holds("internal/fake/f.go") {
		t.Errorf("Holds: profiled=%v absent=%v without a profile=%v, want true, false and false",
			c.Holds("internal/fake/f.go"), c.Holds("internal/other/g.go"), none.Holds("internal/fake/f.go"))
	}
}

// placementFixture copies the survivor package's placement fixture from dir
// into a module at repoRoot and returns a finished run in which every mutant
// gremlins would build there was NOT COVERED.
func placementFixture(t *testing.T, dir, repoRoot, phaseID string) *verify.Tests {
	t.Helper()
	write := func(name string, body []byte) {
		if err := os.WriteFile(filepath.Join(repoRoot, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"placement.go", "placement_test.go"} {
		src, err := os.ReadFile(filepath.Join(dir, name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		write(name, src)
	}
	write("go.mod", []byte("module example.com/placement\n\ngo 1.21\n"))

	sites, err := mutation.CountSites(repoRoot, ".")
	if err != nil {
		t.Fatal(err)
	}
	rep := &mutation.Report{Tool: "gremlins", Survived: sites.Sites, NotCovered: sites.Sites}
	for _, s := range sites.Positions {
		rep.Surviving = append(rep.Surviving, mutation.Mutant{
			File: s.File, Line: s.Line, Column: s.Column, Op: s.Op, NotCovered: true,
		})
	}
	return &verify.Tests{
		Phase:       phaseID,
		GeneratedAt: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
		Languages: []verify.LanguageRun{{
			Name: "go", Tool: "gremlins", Files: []string{"placement.go"}, Mutation: rep,
		}},
	}
}

// TestFinishVerifyPlacesTheFixtureAgainstLiveGoCover is the split end to end,
// over the real profile function: each shape's mutant lands in its own count,
// is recorded in tests.json and is printed with the reason, or without one.
func TestFinishVerifyPlacesTheFixtureAgainstLiveGoCover(t *testing.T) {
	const id = "placement-live"
	fixture := filepath.Join(repoRootFromTest(t), "internal", "survivor", "testdata", "placement") // before the chdir below
	root := finishFixture(t, id)
	ts := placementFixture(t, fixture, filepath.Dir(root), id)
	// TestMain's throwaway HOME would give the real `go test` a cold build cache.
	env, err := loaderEnv()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOPROXY"} {
		val, _ := envValue(env, key)
		t.Setenv(key, val)
	}

	out := captureStdout(t, func() {
		if err := finishVerify(root, id, finishSpec(id, "c-1"), ts, "local", nil); err != nil {
			t.Fatalf("finishVerify: %v", err)
		}
	})

	src, err := os.ReadFile(filepath.Join(filepath.Dir(root), "placement.go"))
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(string(src), "\n")
	// Every shape, by the text from its operator on, with how many mutants sit
	// there: a comparison with < or > has a boundary and a negation one.
	shapes := []struct {
		name, text string
		mutants    int
		want       mutation.Placement
	}{
		{"one-line arm condition", `== 1: return "one"`, 1, mutation.PlacementNoBlock},
		{"empty arm condition", `< 0:`, 2, mutation.PlacementNoBlock},
		{"multi-line arm condition", `> 10:`, 2, mutation.PlacementNoBlock},
		{"closure body", `<= b }) + c`, 2, mutation.PlacementTestGap},
		{"after the closure", `+ c`, 1, mutation.PlacementNoBlock},
	}

	testsPath, verifyPath := verify.FilePaths(root, id)
	saved, err := verify.LoadTests(testsPath)
	if err != nil || saved == nil {
		t.Fatalf("tests.json: %v, %v", saved, err)
	}
	wantCount := map[mutation.Placement]int{}
	for _, s := range shapes {
		wantCount[s.want] += s.mutants
		found := 0
		for _, m := range saved.Languages[0].Mutation.Surviving {
			if rows[m.Line-1][m.Column-1:] != s.text {
				continue
			}
			found++
			if m.Placement != s.want {
				t.Errorf("%s (%s): tests.json records placement %q, want %q", s.name, m.Op, m.Placement, s.want)
			}
			label := mutation.PosLabel(m.File, m.Line, m.Column) + " (" + m.Op + ")"
			entry := ""
			for _, l := range strings.Split(out, "\n") {
				if strings.HasPrefix(strings.TrimSpace(l), label) {
					entry = l
				}
			}
			if entry == "" {
				t.Errorf("%s: no printed entry for %s:\n%s", s.name, label, out)
			} else if says := strings.Contains(entry, "no coverage block"); says != (s.want == mutation.PlacementNoBlock) {
				t.Errorf("%s: entry %q says no coverage block = %v", s.name, entry, says)
			}
		}
		if found != s.mutants {
			t.Errorf("%s: %d recorded mutant(s) at %q, want %d", s.name, found, s.text, s.mutants)
		}
	}

	v, err := verify.LoadVerify(verifyPath)
	if err != nil {
		t.Fatal(err)
	}
	if v.Summary.MutantsNoBlock != wantCount[mutation.PlacementNoBlock] || v.Summary.MutantsTestGap != wantCount[mutation.PlacementTestGap] {
		t.Errorf("verify.toml records no-block=%d test-gap=%d, want %d and %d",
			v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap,
			wantCount[mutation.PlacementNoBlock], wantCount[mutation.PlacementTestGap])
	}
}

// TestFinishVerifySavesTheRunBeforeTheSplit: the profile build is the one step
// that can die after an hours-long leg, so the whole run is on disk before it.
func TestFinishVerifySavesTheRunBeforeTheSplit(t *testing.T) {
	const id = "split-panics"
	root := finishFixture(t, id)
	orig := notCoveredProfileFn
	notCoveredProfileFn = func(string, []string) *survivor.Profile { panic("profile build died") }
	t.Cleanup(func() { notCoveredProfileFn = orig })

	var died any
	captureStdout(t, func() {
		defer func() { died = recover() }()
		_ = finishVerify(root, id, finishSpec(id, "c-1"), notCoveredTests(id, 10, 11), "helicon", nil)
	})
	if died == nil {
		t.Fatal("the profile seam was never reached")
	}

	testsPath, _ := verify.FilePaths(root, id)
	saved, err := verify.LoadTests(testsPath)
	if err != nil || saved == nil {
		t.Fatalf("tests.json after the split died: %v, %v", saved, err)
	}
	if saved.MeasuredOn != "helicon" || len(saved.Languages) != 1 {
		t.Fatalf("tests.json is incomplete: %+v", saved)
	}
	m := saved.Languages[0].Mutation
	if m == nil || m.Killed != 26 || len(m.Surviving) != 2 || m.Surviving[0].Lifecycle == "" {
		t.Errorf("tests.json lost part of the leg: %+v", m)
	}
}

// TestFinishVerifyStampsOutOfScopeOnDisk: the out-of-scope rows of tests.json
// carry their placement, move neither summary count, and stay unplaced where
// the in-scope profile does not reach.
func TestFinishVerifyStampsOutOfScopeOnDisk(t *testing.T) {
	const id = "out-of-scope-placed"
	root := finishFixture(t, id)
	stubNotCoveredProfile(t, notCoveredFixtureProfile(t))
	ts := notCoveredTests(id, 10)
	want := []mutation.Placement{mutation.PlacementNoBlock, mutation.PlacementTestGap, mutation.Unplaced}
	for _, o := range []verify.OutOfScopeMutant{
		{File: "internal/fake/f.go", Line: 5},
		{File: "internal/fake/f.go", Line: 11},
		{File: "internal/other/g.go", Line: 3},
	} {
		o.Op, o.Language, o.NotCovered = "CONDITIONALS_NEGATION", "go", true
		ts.OutOfScope = append(ts.OutOfScope, o)
	}

	captureStdout(t, func() {
		if err := finishVerify(root, id, finishSpec(id, "c-1"), ts, "helicon", nil); err != nil {
			t.Fatalf("finishVerify: %v", err)
		}
	})

	testsPath, verifyPath := verify.FilePaths(root, id)
	saved, err := verify.LoadTests(testsPath)
	if err != nil || saved == nil {
		t.Fatalf("tests.json: %v, %v", saved, err)
	}
	var got []mutation.Placement
	for _, o := range saved.OutOfScope {
		got = append(got, o.Placement)
	}
	if !slices.Equal(got, want) {
		t.Errorf("out-of-scope placements = %q, want %q", got, want)
	}
	v, err := verify.LoadVerify(verifyPath)
	if err != nil {
		t.Fatal(err)
	}
	if v.Summary.MutantsNoBlock != 0 || v.Summary.MutantsTestGap != 1 {
		t.Errorf("no-block=%d test-gap=%d, want 0 and 1 — only the in-scope survivor counts",
			v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap)
	}
}

// notCoveredTests is a finished run: 26 killed and 6 NOT COVERED survivors on
// the given lines of internal/fake/f.go.
func notCoveredTests(phaseID string, lines ...int) *verify.Tests {
	var surviving []mutation.Mutant
	for _, l := range lines {
		surviving = append(surviving, mutation.Mutant{
			File: "internal/fake/f.go", Line: l, Op: "CONDITIONALS_NEGATION", NotCovered: true,
		})
	}
	return &verify.Tests{
		Phase:       phaseID,
		GeneratedAt: time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC),
		Languages: []verify.LanguageRun{{
			Name:  "go",
			Tool:  "gremlins",
			Files: []string{"internal/fake/f.go"},
			Mutation: &mutation.Report{
				Tool: "gremlins", Killed: 26, Survived: len(lines), NotCovered: len(lines),
				Surviving: surviving,
			},
		}},
	}
}

// stubNotCoveredProfile swaps the profile seam for one returning prof, and
// records the packages each call asked for.
func stubNotCoveredProfile(t *testing.T, prof *survivor.Profile) *[][]string {
	t.Helper()
	var calls [][]string
	orig := notCoveredProfileFn
	notCoveredProfileFn = func(_ string, pkgs []string) *survivor.Profile {
		calls = append(calls, pkgs)
		return prof
	}
	t.Cleanup(func() { notCoveredProfileFn = orig })
	return &calls
}

// TestFinishVerifySplitsNotCoveredAgainstTheProfile is c-5 end to end: the
// summary a verify run prints and persists comes from the profile, so 6
// count-0 mutants are a test gap and 2 no-block ones of 6 are the only
// uncoverable ones.
func TestFinishVerifySplitsNotCoveredAgainstTheProfile(t *testing.T) {
	for _, tc := range []struct {
		name             string
		lines            []int
		noBlock, testGap int
		want, never      string
	}{
		{"all count-0", []int{10, 10, 11, 11, 12, 12}, 0, 6,
			"of which 6 NOT COVERED in a coverage block no test ran — a test gap", "uncoverable"},
		{"no column beside a one-line arm", []int{30}, 0, 1,
			"of which 1 NOT COVERED in a coverage block no test ran — a test gap", "uncoverable"},
		{"2 no-block, 4 count-0", []int{5, 6, 10, 11, 12, 12}, 2, 4,
			"of which 2 uncoverable by construction (no go-cover block holds them) — efficacy over the 30 reachable = 0.87", "unplaced"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "not-covered-split"
			root := finishFixture(t, id)
			calls := stubNotCoveredProfile(t, notCoveredFixtureProfile(t))

			out := captureStdout(t, func() {
				if err := finishVerify(root, id, finishSpec(id, "c-5"), notCoveredTests(id, tc.lines...), "helicon", nil); err != nil {
					t.Fatalf("finishVerify: %v", err)
				}
			})

			if len(*calls) != 1 || !slices.Equal((*calls)[0], []string{"./internal/fake"}) {
				t.Errorf("profile built for %q, want once for ./internal/fake", *calls)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("summary is missing %q:\n%s", tc.want, out)
			}
			if strings.Contains(out, tc.never) {
				t.Errorf("summary says %q, which this split must not:\n%s", tc.never, out)
			}
			_, verifyPath := verify.FilePaths(root, id)
			v, err := verify.LoadVerify(verifyPath)
			if err != nil {
				t.Fatal(err)
			}
			if v.Summary.MutantsNoBlock != tc.noBlock || v.Summary.MutantsTestGap != tc.testGap {
				t.Errorf("verify.toml records no-block=%d test-gap=%d, want %d and %d",
					v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap, tc.noBlock, tc.testGap)
			}
		})
	}
}

// TestFinishVerifyBuildsNoProfileWithoutGoNotCovered: the profile compiles test
// binaries, so it is built only when a Go NOT COVERED survivor needs placing.
// A run with none, or with only non-Go ones, never pays for it — and the
// non-Go ones stay reachable, unplaced.
func TestFinishVerifyBuildsNoProfileWithoutGoNotCovered(t *testing.T) {
	const id = "not-covered-none"
	root := finishFixture(t, id)
	calls := stubNotCoveredProfile(t, notCoveredFixtureProfile(t))

	captureStdout(t, func() {
		if err := finishVerify(root, id, finishSpec(id, "c-5"), finishTests(id), "helicon", nil); err != nil {
			t.Fatalf("finishVerify: %v", err)
		}
	})
	ts := notCoveredTests(id, 5)
	ts.Languages[0].Mutation.Surviving[0].File = "web/app.ts"
	out := captureStdout(t, func() {
		if err := finishVerify(root, id, finishSpec(id, "c-5"), ts, "helicon", nil); err != nil {
			t.Fatalf("finishVerify: %v", err)
		}
	})

	if len(*calls) != 0 {
		t.Errorf("a profile was built for %q with no Go NOT COVERED survivor to place", *calls)
	}
	if !strings.Contains(out, "of which 1 NOT COVERED unplaced") {
		t.Errorf("the non-Go NOT COVERED survivor is not named as unplaced:\n%s", out)
	}
}

// TestFinishVerifyPlacesCarriedSurvivorsOnce: carried survivors with no
// placement get a profile and are placed on disk. The next run carries them
// placed, so it builds no profile and records the same counts.
func TestFinishVerifyPlacesCarriedSurvivorsOnce(t *testing.T) {
	const id = "carried-unplaced"
	root := finishFixture(t, id)
	calls := stubNotCoveredProfile(t, notCoveredFixtureProfile(t))
	testsPath, verifyPath := verify.FilePaths(root, id)
	ts := notCoveredTests(id, 5, 10)
	ts.Languages[0].FileResults = map[string]verify.FileResult{"internal/fake/f.go": {Carried: true}}

	for _, run := range []string{"first", "second"} {
		captureStdout(t, func() {
			if err := finishVerify(root, id, finishSpec(id, "c-1"), ts, "helicon", nil); err != nil {
				t.Fatalf("%s run: finishVerify: %v", run, err)
			}
		})
		if len(*calls) != 1 || !slices.Equal((*calls)[0], []string{"./internal/fake"}) {
			t.Errorf("after the %s run, profiles built for %q, want one for ./internal/fake", run, *calls)
		}
		saved, err := verify.LoadTests(testsPath)
		if err != nil || saved == nil {
			t.Fatalf("%s run: tests.json: %v, %v", run, saved, err)
		}
		var got []mutation.Placement
		for _, m := range saved.Languages[0].Mutation.Surviving {
			got = append(got, m.Placement)
		}
		if want := []mutation.Placement{mutation.PlacementNoBlock, mutation.PlacementTestGap}; !slices.Equal(got, want) {
			t.Errorf("%s run: placements on disk = %q, want %q", run, got, want)
		}
		v, err := verify.LoadVerify(verifyPath)
		if err != nil {
			t.Fatal(err)
		}
		if v.Summary.MutantsNoBlock != 1 || v.Summary.MutantsTestGap != 1 {
			t.Errorf("%s run: no-block=%d test-gap=%d, want 1 and 1", run, v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap)
		}
		ts = saved
	}
}
