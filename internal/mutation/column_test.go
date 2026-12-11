package mutation

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/pathfence"
)

// survivorColumns is the surviving mutants' columns, ascending: the Stryker
// decoder walks a map, so slice order is not part of any contract here.
func survivorColumns(r *Report) []int {
	var out []int
	for _, m := range r.Surviving {
		out = append(out, m.Column)
	}
	sort.Ints(out)
	return out
}

// TestGremlinsReportKeepsColumns: two mutants with one file, line and operator
// differ in nothing but their column.
func TestGremlinsReportKeepsColumns(t *testing.T) {
	r, err := ParseGremlinsJSON([]byte(`{"files":[{"file_name":"a.go","mutations":[
		{"type":"CONDITIONALS_NEGATION","status":"LIVED","line":20,"column":9},
		{"type":"CONDITIONALS_NEGATION","status":"NOT COVERED","line":20,"column":21}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []Mutant{
		{File: "a.go", Line: 20, Column: 9, Op: "CONDITIONALS_NEGATION"},
		{File: "a.go", Line: 20, Column: 21, Op: "CONDITIONALS_NEGATION", NotCovered: true},
	}
	if !reflect.DeepEqual(r.Surviving, want) {
		t.Errorf("surviving:\n got %+v\nwant %+v", r.Surviving, want)
	}
}

// TestStrykerReportsKeepColumns runs each Stryker adapter over a report whose
// survivors share one line. The start column is the one kept; the end columns
// differ from it, so a decoder reading the wrong end fails too.
func TestStrykerReportsKeepColumns(t *testing.T) {
	const mutants = `{"mutants":[
		{"id":"1","mutatorName":"EqualityOperator","status":"Survived","location":{"start":{"line":7,"column":9},"end":{"line":7,"column":14}}},
		{"id":"2","mutatorName":"EqualityOperator","status":"NoCoverage","location":{"start":{"line":7,"column":21},"end":{"line":7,"column":26}}}]}`

	check := func(t *testing.T, r *Report, err error, file string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Surviving) != 2 {
			t.Fatalf("surviving = %+v, want 2 mutants", r.Surviving)
		}
		for _, m := range r.Surviving {
			want := 9
			if m.NotCovered {
				want = 21
			}
			if m.File != file || m.Line != 7 || m.Column != want {
				t.Errorf("mutant at %s (not covered %t), want %s", PosLabel(m.File, m.Line, m.Column), m.NotCovered, PosLabel(file, 7, want))
			}
		}
		if got := survivorColumns(r); !reflect.DeepEqual(got, []int{9, 21}) {
			t.Errorf("columns = %v, want 9 and 21", got)
		}
	}

	t.Run("stryker", func(t *testing.T) {
		root := writeSiteFiles(t, map[string]string{
			"web/reports/mutation/mutation.json": `{"files":{"src/a.ts":` + mutants + `}}`,
		})
		s := &Stryker{ProjectRoot: root, Workdir: "web", ReuseReport: true}
		_, r, err := captureStderr(t, func() (*Report, error) { return s.Run([]string{"web/src/a.ts"}) })
		check(t, r, err, "web/src/a.ts")
	})

	t.Run("stryker-net", func(t *testing.T) {
		out := t.TempDir()
		payload := `{"projectRoot":"/home/dev/repo/src","files":{"/home/dev/repo/src/A.cs":` + mutants + `}}`
		defer fakeStrykerNet(t, out, []byte(payload))()
		s := &StrykerNet{ProjectRoot: "/home/dev/repo", OutputDir: out}
		r, err := s.Run([]string{"src/A.cs"})
		check(t, r, err, "src/A.cs")
	})
}

// TestReportRewritesKeepColumns: each step between the decoder and tests.json
// that rebuilds or rewrites the survivor list leaves the columns alone.
func TestReportRewritesKeepColumns(t *testing.T) {
	pair := func(file string, line int) *Report {
		return &Report{
			Tool: "gremlins", Survived: 2,
			Files: map[string]FileStat{file: {Survived: 2}},
			Surviving: []Mutant{
				{File: file, Line: line, Column: 9, Op: "CONDITIONALS_NEGATION"},
				{File: file, Line: line, Column: 21, Op: "CONDITIONALS_NEGATION"},
			},
		}
	}
	check := func(t *testing.T, r *Report, file string) {
		t.Helper()
		if got := survivorColumns(r); !reflect.DeepEqual(got, []int{9, 21}) {
			t.Errorf("columns = %v, want 9 and 21", got)
		}
		for _, m := range r.Surviving {
			if m.File != file {
				t.Errorf("file = %q, want %q: the step under test did not run", m.File, file)
			}
		}
	}

	t.Run("mergeInto", func(t *testing.T) {
		dst := &Report{Tool: "gremlins"}
		mergeInto(dst, pair("a.go", 20))
		check(t, dst, "a.go")
	})

	t.Run("RePrefixGremlinsFiles", func(t *testing.T) {
		r := pair("a.go", 20)
		RePrefixGremlinsFiles(r, "./internal/x")
		check(t, r, "internal/x/a.go")
	})

	t.Run("DropInapplicable", func(t *testing.T) {
		dir := inapplicableFixture(t)
		r := pair("x.go", lineOf(t, dir, `"name: " + name`))
		// The const mutant is first, so dropping it shifts both survivors down.
		r.Surviving = append([]Mutant{{
			File: "x.go", Line: lineOf(t, dir, "offset = base + 5"), Column: 16, Op: "ARITHMETIC_BASE", NotCovered: true,
		}}, r.Surviving...)
		r.Survived, r.NotCovered = 3, 1
		DropInapplicable(r, dir)
		if len(r.Surviving) != 2 {
			t.Fatalf("surviving = %+v, want the const mutant dropped and two kept", r.Surviving)
		}
		check(t, r, "x.go")
	})

	t.Run("rePrefixFiles", func(t *testing.T) {
		js := pair("a.ts", 20)
		(&Stryker{Workdir: "web"}).rePrefixFiles(js)
		check(t, js, "web/a.ts")

		net := pair("A.cs", 20)
		(&StrykerNet{Workdir: "src"}).rePrefixFiles(net, "")
		check(t, net, "src/A.cs")
	})
}

// TestMutantWithoutColumn: a tests.json row written before columns existed
// reads back as "no column", prints as file:line, and is not given a position
// when it is written again.
func TestMutantWithoutColumn(t *testing.T) {
	var m Mutant
	if err := json.Unmarshal([]byte(`{"File":"a.go","Line":20,"Op":"CONDITIONALS_NEGATION","Snippet":"","Origin":"","Key":"","Lifecycle":"","Note":""}`), &m); err != nil {
		t.Fatal(err)
	}
	if m.Column != 0 {
		t.Errorf("Column = %d, want 0", m.Column)
	}
	if got := PosLabel(m.File, m.Line, m.Column); got != "a.go:20" {
		t.Errorf("label = %q, want a.go:20", got)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "Column") {
		t.Errorf("an unknown column was written down: %s", b)
	}

	m.Column = 9
	if got := PosLabel(m.File, m.Line, m.Column); got != "a.go:20:9" {
		t.Errorf("label = %q, want a.go:20:9", got)
	}
	if b, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	var back Mutant
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back != m {
		t.Errorf("round trip through tests.json:\n got %+v\nwant %+v", back, m)
	}
}

func TestSitesOnLine(t *testing.T) {
	root := writeSiteFiles(t, map[string]string{
		"pkg/x.go": "package pkg\n\nfunc F(a, b, c, d int) bool {\n\ta++\n\treturn a < b && c < d\n}\n",
	})
	got, err := SitesOnLine(root, "pkg/x.go", 5)
	if err != nil {
		t.Fatal(err)
	}
	want := []Site{
		{File: "pkg/x.go", Line: 5, Column: 11, Op: "CONDITIONALS_BOUNDARY"},
		{File: "pkg/x.go", Line: 5, Column: 11, Op: "CONDITIONALS_NEGATION"},
		{File: "pkg/x.go", Line: 5, Column: 20, Op: "CONDITIONALS_BOUNDARY"},
		{File: "pkg/x.go", Line: 5, Column: 20, Op: "CONDITIONALS_NEGATION"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("sites:\n got %+v\nwant %+v", got, want)
	}

	// A line that was read and holds no operator is an empty list, not an error.
	if got, err := SitesOnLine(root, "pkg/x.go", 1); err != nil || len(got) != 0 {
		t.Errorf("SitesOnLine(line 1) = %+v, %v; want none, nil", got, err)
	}
}

// TestSitesOnLineRefusesWhatItCannotRead: "no sites" must mean the line was
// looked at. The escaping file exists and has a site on that line, so only the
// containment check can refuse it.
func TestSitesOnLineRefusesWhatItCannotRead(t *testing.T) {
	dir := writeSiteFiles(t, map[string]string{
		"outside.go":     "package outside\n\nfunc F(a, b int) bool { return a < b }\n",
		"repo/broken.go": "package repo\n\nfunc F(a, b int) bool { return a < b }\n\nfunc B( {\n",
	})
	root := filepath.Join(dir, "repo")
	for _, tc := range []struct {
		name, file string
		check      func(error) bool
	}{
		{"unparseable", "broken.go", func(err error) bool { return strings.Contains(err.Error(), "broken.go:5") }},
		{"escaping", "../outside.go", func(err error) bool { return errors.Is(err, pathfence.ErrEscapes) }},
		{"missing", "gone.go", func(err error) bool { return errors.Is(err, os.ErrNotExist) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SitesOnLine(root, tc.file, 3)
			if err == nil {
				t.Fatalf("SitesOnLine(%s) = %+v, nil; want an error", tc.file, got)
			}
			if got != nil {
				t.Errorf("sites returned with the error: %+v", got)
			}
			if !tc.check(err) {
				t.Errorf("error %q does not say what went wrong", err)
			}
		})
	}
}
