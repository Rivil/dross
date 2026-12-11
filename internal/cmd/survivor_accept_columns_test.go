package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/verify"
)

// Line 4 of columnsGo holds three mutants of CONDITIONALS_NEGATION and one of
// CONDITIONALS_BOUNDARY.
const columnsGo = `package y

func g(a, b int) bool {
	return a == 1 || b == 2 || a < 3
}
`

// columnsFixture is setupSurvivorFixture plus internal/y.go. It returns the repo
// dir and the key an acceptance of y.go:4 gets for CONDITIONALS_NEGATION.
func columnsFixture(t *testing.T) (dir, key string) {
	t.Helper()
	dir = setupSurvivorFixture(t)
	mustWrite(t, filepath.Join(dir, "internal", "y.go"), columnsGo)
	return dir, keyAt(t, dir, "internal/y.go", 4, "CONDITIONALS_NEGATION")
}

func keyAt(t *testing.T, dir, file string, line int, op string) string {
	t.Helper()
	res, err := survivor.ResolveAt(dir, file, line, op)
	if err != nil {
		t.Fatal(err)
	}
	return res.Key
}

// recordRun writes alpha's tests.json, the recorded run of the current phase.
func recordRun(t *testing.T, dir string, inScope []mutation.Mutant, outOfScope ...verify.OutOfScopeMutant) {
	t.Helper()
	path, _ := verify.FilePaths(filepath.Join(dir, ".dross"), "alpha")
	run := &verify.Tests{
		Phase:      "alpha",
		Languages:  []verify.LanguageRun{{Name: "typescript"}, {Name: "go", Mutation: &mutation.Report{Surviving: inScope}}},
		OutOfScope: outOfScope,
	}
	if err := run.Save(path); err != nil {
		t.Fatal(err)
	}
}

// acceptOut accepts loc for op and returns what accept printed beneath its own
// "accepted" line.
func acceptOut(t *testing.T, loc, op string) []string {
	t.Helper()
	var out string
	if err := runCmdCapturing(t, &out, Survivor(), "accept", loc, "--op", op, "--reason", "equivalent here"); err != nil {
		t.Fatalf("accept %s: %v\n%s", loc, err, out)
	}
	_, covered, ok := strings.Cut(out, "accepted ")
	if !ok {
		t.Fatalf("accept %s did not say it accepted anything:\n%s", loc, out)
	}
	return strings.Split(strings.TrimRight(covered, "\n"), "\n")[1:]
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("accept printed\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestAcceptPrintsEveryRecordedColumn: one acceptance covers a mutant no test
// can reach and, further along the same line, one a test could kill. Both are
// named, and the second is not excused.
func TestAcceptPrintsEveryRecordedColumn(t *testing.T) {
	dir, key := columnsFixture(t)
	recordRun(t, dir, []mutation.Mutant{
		{File: "internal/y.go", Line: 4, Column: 85, Op: "CONDITIONALS_NEGATION", NotCovered: true, Placement: mutation.PlacementTestGap, Key: key},
		{File: "internal/y.go", Line: 4, Column: 31, Op: "CONDITIONALS_BOUNDARY", NotCovered: true, Key: "another-survivor"},
		{File: "internal/y.go", Line: 4, Column: 14, Op: "CONDITIONALS_NEGATION", NotCovered: true, Placement: mutation.PlacementNoBlock, Key: key},
	})

	wantLines(t, acceptOut(t, "internal/y.go:4:14", "CONDITIONALS_NEGATION"),
		"  covers every CONDITIONALS_NEGATION mutant on that line; alpha's recorded run left these alive:",
		"    internal/y.go:4:14: NOT COVERED — no coverage block, so no test can kill it",
		"    internal/y.go:4:85: NOT COVERED — a coverage gap, reachable by a test",
	)

	store, err := survivor.Load(storeFileOf(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Accepted) != 1 || store.Accepted[0].Key != key {
		t.Errorf("store holds %+v, want one entry keyed %s", store.Accepted, key)
	}
}

// TestAcceptDescribesEachRecordedRow covers what a recorded row can say about
// itself, in and out of the phase's scope. What it does not say is printed as
// missing, never as out of reach.
func TestAcceptDescribesEachRecordedRow(t *testing.T) {
	const op = "CONDITIONALS_NEGATION"
	for _, tc := range []struct {
		name string
		in   []mutation.Mutant
		out  []verify.OutOfScopeMutant
		want []string
	}{
		{
			name: "lived",
			in:   []mutation.Mutant{{Column: 11}},
			want: []string{"    internal/y.go:4:11: reached by tests, not killed"},
		},
		{
			name: "not covered, never placed",
			in:   []mutation.Mutant{{Column: 11, NotCovered: true}},
			want: []string{"    internal/y.go:4:11: NOT COVERED — placement not recorded, so it counts as reachable by a test"},
		},
		{
			name: "no column",
			in:   []mutation.Mutant{{NotCovered: true, Placement: mutation.PlacementTestGap}},
			want: []string{"    internal/y.go:4 (column not recorded): NOT COVERED — a coverage gap, reachable by a test"},
		},
		{
			name: "several replacements at one position",
			in:   []mutation.Mutant{{Column: 21}, {Column: 11}, {Column: 21}},
			want: []string{
				"    internal/y.go:4:11: reached by tests, not killed",
				"    internal/y.go:4:21: reached by tests, not killed ×2",
			},
		},
		{
			name: "out of scope",
			out: []verify.OutOfScopeMutant{
				{Column: 21},
				{Column: 11, NotCovered: true, Placement: mutation.PlacementNoBlock},
			},
			want: []string{
				"    internal/y.go:4:11: NOT COVERED — no coverage block, so no test can kill it",
				"    internal/y.go:4:21: reached by tests, not killed",
			},
		},
		{
			name: "out of scope, recorded before columns and NOT COVERED were",
			out:  []verify.OutOfScopeMutant{{}},
			want: []string{"    internal/y.go:4 (column not recorded): not recorded whether a test reaches it"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, key := columnsFixture(t)
			for i := range tc.in {
				m := &tc.in[i]
				m.File, m.Line, m.Op, m.Key = "internal/y.go", 4, op, key
			}
			for i := range tc.out {
				m := &tc.out[i]
				m.File, m.Line, m.Op, m.Key = "internal/y.go", 4, op, key
			}
			recordRun(t, dir, tc.in, tc.out...)

			want := append([]string{"  covers every " + op + " mutant on that line; alpha's recorded run left these alive:"}, tc.want...)
			wantLines(t, acceptOut(t, "internal/y.go:4", op), want...)
		})
	}
}

// TestAcceptWithoutARecordedRowListsTheSource: with nothing recorded for the
// survivor, the source still shows how many mutants the acceptance covers, and
// nothing is claimed about whether a test reaches them.
func TestAcceptWithoutARecordedRowListsTheSource(t *testing.T) {
	const op = "CONDITIONALS_NEGATION"
	fromSource := func(why string) []string {
		return []string{
			"  covers every " + op + " mutant on that line:",
			"    internal/y.go:4:11: placement unknown — " + why,
			"    internal/y.go:4:21: placement unknown — " + why,
			"    internal/y.go:4:31: placement unknown — " + why,
		}
	}

	t.Run("no tests.json", func(t *testing.T) {
		columnsFixture(t)
		wantLines(t, acceptOut(t, "internal/y.go:4", op), fromSource("no recorded run")...)
	})
	t.Run("no current phase", func(t *testing.T) {
		columnsFixture(t)
		setCurrent(t, "")
		wantLines(t, acceptOut(t, "internal/y.go:4", op), fromSource("no recorded run")...)
	})
	t.Run("no row with the key", func(t *testing.T) {
		dir, _ := columnsFixture(t)
		recordRun(t, dir,
			[]mutation.Mutant{{File: "internal/y.go", Line: 4, Column: 11, Op: op, Key: "another-survivor"}},
			verify.OutOfScopeMutant{File: "internal/y.go", Line: 4, Column: 21, Op: op})
		wantLines(t, acceptOut(t, "internal/y.go:4", op), fromSource("no recorded run holds this survivor")...)
	})
	t.Run("unreadable tests.json", func(t *testing.T) {
		dir, _ := columnsFixture(t)
		mustWrite(t, filepath.Join(dir, ".dross", "phases", "alpha", verify.TestsFile), "{")
		wantLines(t, acceptOut(t, "internal/y.go:4", op),
			fromSource("the recorded run cannot be read: unexpected end of JSON input")...)
	})
}

// TestAcceptIsNeverSilentAboutUnlistedColumns: a file the source reader cannot
// parse, or an operator it does not look for, still gets told that the whole
// line is covered.
func TestAcceptIsNeverSilentAboutUnlistedColumns(t *testing.T) {
	dir, _ := columnsFixture(t)
	mustWrite(t, filepath.Join(dir, "src", "z.ts"), "export const z = (a: number) => a === 1 || a === 2\n")

	for _, tc := range []struct{ loc, op string }{
		{"src/z.ts:1:33", "EqualityOperator"},
		{"internal/y.go:4", "INVERT_LOGICAL"},
	} {
		wantLines(t, acceptOut(t, tc.loc, tc.op),
			"  covers every "+tc.op+" mutant on that line; the source does not show their columns (placement unknown — no recorded run)")
	}
}

// TestAcceptStoresNoColumn: naming a column records exactly what naming the line
// does, in the fields the store has always had. An acceptance made before
// columns were printed and one made after are the same entry.
func TestAcceptStoresNoColumn(t *testing.T) {
	dir, key := columnsFixture(t)
	acceptOut(t, "internal/y.go:4", "CONDITIONALS_NEGATION")
	byLine := mustRead(t, storeFileOf(dir))
	if err := os.Remove(storeFileOf(dir)); err != nil {
		t.Fatal(err)
	}
	acceptOut(t, "internal/y.go:4:21", "CONDITIONALS_NEGATION")
	byColumn := mustRead(t, storeFileOf(dir))
	if byLine != byColumn {
		t.Errorf("naming the column changed what was stored:\nby line:\n%s\nby column:\n%s", byLine, byColumn)
	}

	var raw struct {
		Accepted []map[string]any `toml:"accepted"`
	}
	if _, err := toml.Decode(byColumn, &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Accepted) != 1 {
		t.Fatalf("%d entries stored, want 1:\n%s", len(raw.Accepted), byColumn)
	}
	want := map[string]any{
		"key": key, "file": "internal/y.go", "op": "CONDITIONALS_NEGATION",
		"text": "return a == 1 || b == 2 || a < 3", "line": int64(4),
		"reason": "equivalent here", "accepted_in": "alpha",
	}
	got := raw.Accepted[0]
	for k, v := range want {
		if got[k] != v {
			t.Errorf("stored %s = %v, want %v", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("stored entry has %d fields, want %d:\n%s", len(got), len(want), byColumn)
	}
}

// TestRouteByColumnFindsTheEntryRoutedByLine: the two spellings are one
// survivor, so the second route moves the first one's entry.
func TestRouteByColumnFindsTheEntryRoutedByLine(t *testing.T) {
	dir := rerouteFixture(t)
	routeX(t, "gamma")
	first := survivorEntries(t, dir)

	if err := runCmd(t, Survivor(), "route", "internal/x.go:4:11", "--op", "CONDITIONALS_BOUNDARY", "--target", "delta"); err != nil {
		t.Fatalf("route by column: %v", err)
	}
	got := survivorEntries(t, dir)
	if len(got) != 1 || got[0].ID != first[0].ID || got[0].Target != "delta" {
		t.Errorf("entries = %+v, want only %s, now targeting delta", got, first[0].ID)
	}
	if want := "survivor internal/x.go:4 (CONDITIONALS_BOUNDARY)"; got[0].Text != want {
		t.Errorf("entry text = %q, want %q", got[0].Text, want)
	}
}

// TestSurvivorLocationRefusesABadColumn: a column that is not a position is a
// usage error naming the form, and nothing is written.
func TestSurvivorLocationRefusesABadColumn(t *testing.T) {
	dir, _ := columnsFixture(t)
	for _, column := range []string{"0", "-1", "x", ""} {
		for verb, flags := range map[string][]string{
			"accept": {"--reason", "equivalent here"},
			"route":  {"--target", "beta"},
		} {
			loc := "internal/y.go:4:" + column
			before := drossTreeHash(t, dir)
			err := runCmd(t, Survivor(), append([]string{verb, loc, "--op", "CONDITIONALS_NEGATION"}, flags...)...)
			if err == nil || !strings.Contains(err.Error(), "expected <file>:<line>[:<column>]") {
				t.Errorf("%s %s: err = %v, want a usage error naming the form", verb, loc, err)
			}
			if drossTreeHash(t, dir) != before {
				t.Errorf("%s %s wrote under .dross", verb, loc)
			}
		}
	}
}

// TestAcceptAndRouteReachNoSpawn: recording a survivor needs no exec consent
// because it runs nothing, and what accept prints has to keep it that way.
//
// The commands are looked up by name first. The audit reads Use only from a
// plain string literal, so a computed one drops its command out of the graph,
// and a spawn added to it would then be judged by its other callers alone.
func TestAcceptAndRouteReachNoSpawn(t *testing.T) {
	g := repoExecGraph(t)
	reachedBy := func(path string) []string {
		var sites []string
		for _, s := range g.sites {
			if s.reaches(path) {
				sites = append(sites, s.pos.String())
			}
		}
		return sites
	}
	if len(reachedBy("survivor drain")) == 0 {
		t.Fatal("the graph shows `survivor drain` reaching no spawn, so it can prove nothing about accept")
	}

	for path, via := range map[string]string{
		"survivor accept": "cmd.printCovered",
		"survivor route":  "cmd.parseLocation",
	} {
		t.Run(path, func(t *testing.T) {
			c := g.commandNamed(t, path)
			if !c.reach[via] {
				t.Errorf("%s does not reach %s: the graph is not following its RunE", path, via)
			}
			for _, pos := range reachedBy(path) {
				t.Errorf("%s reaches the spawn at %s", path, pos)
			}
		})
	}
}
