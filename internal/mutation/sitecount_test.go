package mutation

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// oracleSites is a recorded gremlins report's rows as Sites.
func oracleSites(t *testing.T, name string) []Site {
	t.Helper()
	var out []Site
	for _, f := range readOracleReport(t, name).Files {
		for _, m := range f.Mutations {
			out = append(out, Site{File: f.Name, Line: m.Line, Column: m.Column, Op: m.Type})
		}
	}
	return out
}

// siteDiff names every site one side has and the other lacks, counting
// duplicates — a dropped site and an extra one elsewhere both show, even when
// the totals agree.
func siteDiff(want, got []Site) []string {
	count := map[Site]int{}
	for _, s := range want {
		count[s]++
	}
	for _, s := range got {
		count[s]--
	}
	var diff []string
	for s, n := range count {
		switch {
		case n > 0:
			diff = append(diff, fmt.Sprintf("missing %s:%d:%d %s (gremlins reports it, the counter does not)", s.File, s.Line, s.Column, s.Op))
		case n < 0:
			diff = append(diff, fmt.Sprintf("extra %s:%d:%d %s (the counter finds it, gremlins does not)", s.File, s.Line, s.Column, s.Op))
		}
	}
	sort.Strings(diff)
	return diff
}

func TestCountSitesMatchesGremlinsTotal(t *testing.T) {
	got, err := CountSites(siteOracleDir, "./parity")
	if err != nil {
		t.Fatal(err)
	}
	if want := readOracleReport(t, "parity.gremlins.json").MutantsTotal; got.Sites != want {
		t.Errorf("CountSites(./parity) = %d, gremlins mutants_total = %d", got.Sites, want)
	}
	for _, d := range siteDiff(oracleSites(t, "parity.gremlins.json"), got.Positions) {
		t.Error(d)
	}
	// mutator_statistics keys are lower-case.
	folded := map[string]int{}
	for k, v := range got.PerOp {
		folded[strings.ToLower(k)] = v
	}
	if stats := readOracleReport(t, "parity.gremlins.json").MutatorStatistics; !reflect.DeepEqual(folded, stats) {
		t.Errorf("per-op counts %v, gremlins %v", folded, stats)
	}
}

func TestCountSitesMatchesGremlinsEdgeRows(t *testing.T) {
	got, err := CountSites(siteOracleDir, "./edges")
	if err != nil {
		t.Fatal(err)
	}
	want := oracleSites(t, "edges.gremlins.json")
	for _, d := range siteDiff(want, got.Positions) {
		t.Error(d)
	}
	if got.Sites != len(want) {
		t.Errorf("Sites = %d, gremlins reports %d rows", got.Sites, len(want))
	}
}

func TestSiteDiffNamesASwappedSite(t *testing.T) {
	want := []Site{
		{"a.go", 3, 5, "CONDITIONALS_BOUNDARY"},
		{"a.go", 3, 5, "CONDITIONALS_NEGATION"},
	}
	// Same total: the second site of `<` dropped, an unrelated one added.
	got := []Site{
		{"a.go", 3, 5, "CONDITIONALS_BOUNDARY"},
		{"a.go", 9, 2, "ARITHMETIC_BASE"},
	}
	diff := siteDiff(want, got)
	if len(diff) != 2 || !strings.Contains(strings.Join(diff, "\n"), "missing a.go:3:5 CONDITIONALS_NEGATION") {
		t.Errorf("diff = %v, want the dropped NEGATION and the extra site named", diff)
	}
	if d := siteDiff(want, want); len(d) != 0 {
		t.Errorf("identical sets differ: %v", d)
	}
}

func writeSiteFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCountSitesRefusesABrokenFile(t *testing.T) {
	root := writeSiteFiles(t, map[string]string{
		"pkg/ok.go":     "package pkg\n\nfunc A(x int) int { return x + 1 }\n",
		"pkg/broken.go": "package pkg\n\nfunc B( {\n",
	})
	got, err := CountSites(root, "./pkg")
	if err == nil {
		t.Fatalf("broken file counted: %+v", got)
	}
	if !strings.Contains(err.Error(), "pkg/broken.go:3") {
		t.Errorf("error %q does not name pkg/broken.go:3", err)
	}
	if got.Sites != 0 || got.Positions != nil {
		t.Errorf("partial count returned with the error: %+v", got)
	}
}

func TestCountSitesIgnoresTestFiles(t *testing.T) {
	root := writeSiteFiles(t, map[string]string{
		"pkg/x.go":      "package pkg\n",
		"pkg/x_test.go": "package pkg\n\nfunc f(a, b int) bool { a++; return a+b < a-b }\n",
	})
	got, err := CountSites(root, "./pkg")
	if err != nil || got.Sites != 0 {
		t.Errorf("CountSites = %+v, %v; want 0 sites — _test.go is never mutated", got, err)
	}
}

func TestCountSitesEmptyPackage(t *testing.T) {
	root := writeSiteFiles(t, map[string]string{
		"pkg/types.go": "package pkg\n\ntype T struct{ A, B int }\n\ntype U interface{ M() }\n",
		"empty/doc.go": "// Package empty is empty.\npackage empty\n",
	})
	for _, pkg := range []string{"./pkg", "./empty"} {
		got, err := CountSites(root, pkg)
		if err != nil || got.Sites != 0 {
			t.Errorf("CountSites(%s) = %+v, %v; want 0 sites, nil", pkg, got, err)
		}
	}
}

func TestCountSitesRefusesEscapingPackage(t *testing.T) {
	if _, err := CountSites(t.TempDir(), "../elsewhere"); err == nil {
		t.Error("a package outside the project was counted")
	}
}

func TestGremlinsPackagesMatchesDetachSteps(t *testing.T) {
	files := []string{"README.md", "assets/prompts/x.md", "a/x_test.go", "b/y.go"}
	g := &Gremlins{ProjectRoot: t.TempDir()}
	steps, err := g.DetachSteps(files)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, s := range steps {
		want = append(want, s.Package)
	}
	if got := GremlinsPackages(files); !reflect.DeepEqual(got, want) {
		t.Errorf("GremlinsPackages = %v, DetachSteps runs %v", got, want)
	}
	if got := GremlinsPackages(nil); got != nil {
		t.Errorf("GremlinsPackages(nil) = %v", got)
	}
}

func TestSiteCountConfigNote(t *testing.T) {
	root := t.TempDir()
	if n := SiteCountConfigNote(root); n != "" {
		t.Errorf("no config → note %q", n)
	}
	for _, name := range []string{".gremlins.yaml", ".gremlins.yml", ".gremlins.toml", ".gremlins.json", ".gremlins"} {
		dir := writeSiteFiles(t, map[string]string{name: "unleash:\n"})
		if n := SiteCountConfigNote(dir); !strings.Contains(n, "assumes gremlins default operators") || !strings.Contains(n, "("+name+" may") {
			t.Errorf("%s → note %q", name, n)
		}
	}
	// A root that cannot be looked into (here a file, so stat fails with
	// "not a directory") keeps the caveat instead of reading as no config.
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if n := SiteCountConfigNote(notDir); !strings.Contains(n, "cannot check .gremlins.yaml") {
		t.Errorf("unstattable config → note %q, want the caveat naming the failure", n)
	}
}
