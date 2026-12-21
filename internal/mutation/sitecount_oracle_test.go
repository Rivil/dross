package mutation

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// testdata/sitecount is the oracle behind the go/ast site counter: a standalone
// module whose two packages were run through REAL gremlins (the pinned release
// binary named in GREMLINS_VERSION) and whose reports are committed beside it.
// Nothing here states an expected count from memory — every number the counter
// is held to comes from those reports. These tests guard the oracle itself:
// that it is complete, fully covered where it must be, recorded by the pinned
// gremlins, and still describes the sources sitting next to it.
//
// To re-record after editing a fixture source: run the pinned gremlins
// release, from the fixture root, as
//
//	gremlins unleash --output <pkg>.gremlins.json --timeout-coefficient 30 --workers 8 --test-cpu 1 ./<pkg>
//
// for parity and edges. edges-scoped has a log beside its report, and the two are
// only evidence about each other when one run wrote both:
//
//	gremlins unleash --output edges-scoped.gremlins.json --timeout-coefficient 30 --workers 8 --test-cpu 1 \
//	  --exclude-files '<recordedScopePattern>' ./edges > edges-scoped.gremlins.log 2>&1
//
// Then regenerate SOURCES.sha256 with
//
//	find . -type f \( -name '*.go' -o -name go.mod \) | sed 's|^\./||' | LC_ALL=C sort | xargs shasum -a 256

var siteOracleDir = filepath.Join("testdata", "sitecount")

// oracleReport is the slice of a gremlins report the oracle reads, including
// mutator_statistics, which the adapter's own decoder has no use for.
type oracleReport struct {
	Files []struct {
		Name      string `json:"file_name"`
		Mutations []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Line   int    `json:"line"`
			Column int    `json:"column"`
		} `json:"mutations"`
	} `json:"files"`
	MutantsTotal      int            `json:"mutants_total"`
	MutantsNotViable  int            `json:"mutants_not_viable"`
	MutantsNotCovered int            `json:"mutants_not_covered"`
	MutatorStatistics map[string]int `json:"mutator_statistics"`
}

func (r oracleReport) rows() int {
	n := 0
	for _, f := range r.Files {
		n += len(f.Mutations)
	}
	return n
}

func readOracleReport(t *testing.T, name string) oracleReport {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(siteOracleDir, name))
	if err != nil {
		t.Fatal(err)
	}
	var r oracleReport
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatalf("%s is unparseable: %v", name, err)
	}
	return r
}

// readOracleOperators returns the operator names in OPERATORS, skipping
// comment lines.
func readOracleOperators(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(siteOracleDir, "OPERATORS"))
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		ops = append(ops, l)
	}
	return ops
}

// operatorCoverageProblems compares a report's mutator_statistics against the
// default-operator set: the key sets must match exactly and no count may be 0.
func operatorCoverageProblems(stats map[string]int, ops []string) []string {
	var problems []string
	want := map[string]bool{}
	for _, op := range ops {
		want[strings.ToLower(op)] = true
	}
	for op := range want {
		n, ok := stats[op]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("default operator %s has no mutator_statistics entry — the fixture does not exercise it", strings.ToUpper(op)))
		case n == 0:
			problems = append(problems, fmt.Sprintf("default operator %s has 0 sites in the fixture", strings.ToUpper(op)))
		}
	}
	for op := range stats {
		if !want[op] {
			problems = append(problems, fmt.Sprintf("mutator_statistics holds %s, which OPERATORS does not list as a default", strings.ToUpper(op)))
		}
	}
	sort.Strings(problems)
	return problems
}

func TestSiteOracleCoversEveryDefaultOperator(t *testing.T) {
	ops := readOracleOperators(t)
	if len(ops) == 0 {
		t.Fatal("OPERATORS lists no operators")
	}
	for _, p := range operatorCoverageProblems(readOracleReport(t, "parity.gremlins.json").MutatorStatistics, ops) {
		t.Error(p)
	}
}

func TestSiteOracleOperatorCheckCatchesGaps(t *testing.T) {
	ops := []string{"ARITHMETIC_BASE", "INVERT_NEGATIVES"}
	cases := map[string]map[string]int{
		"missing": {"arithmetic_base": 2},
		"zero":    {"arithmetic_base": 2, "invert_negatives": 0},
		"extra":   {"arithmetic_base": 2, "invert_negatives": 1, "invert_logical": 1},
	}
	for name, stats := range cases {
		if len(operatorCoverageProblems(stats, ops)) == 0 {
			t.Errorf("%s: no problem reported", name)
		}
	}
	if p := operatorCoverageProblems(map[string]int{"arithmetic_base": 2, "invert_negatives": 1}, ops); len(p) != 0 {
		t.Errorf("exact match reported %v", p)
	}
}

// parityCoverageProblems holds the parity report to the property that makes
// it an oracle for a site COUNT: every row is a covered, viable mutant, so
// mutants_total (covered mutants only) is the number of sites.
func parityCoverageProblems(r oracleReport) []string {
	var problems []string
	if r.MutantsNotCovered > 0 {
		problems = append(problems, fmt.Sprintf("mutants_not_covered = %d, want 0", r.MutantsNotCovered))
	}
	if r.MutantsNotViable > 0 {
		problems = append(problems, fmt.Sprintf("mutants_not_viable = %d, want 0", r.MutantsNotViable))
	}
	if rows := r.rows(); rows != r.MutantsTotal {
		problems = append(problems, fmt.Sprintf("report holds %d rows but mutants_total = %d", rows, r.MutantsTotal))
	}
	if r.MutantsTotal == 0 {
		problems = append(problems, "mutants_total = 0 — the fixture measures nothing")
	}
	return problems
}

func TestSiteOracleParityFullyCovered(t *testing.T) {
	for _, p := range parityCoverageProblems(readOracleReport(t, "parity.gremlins.json")) {
		t.Error(p)
	}
}

func TestSiteOracleParityCheckCatchesGaps(t *testing.T) {
	good := readOracleReport(t, "parity.gremlins.json")
	notCovered, notViable, short := good, good, good
	notCovered.MutantsNotCovered = 1
	notViable.MutantsNotViable = 1
	short.MutantsTotal = good.MutantsTotal - 1
	for name, r := range map[string]oracleReport{"not covered": notCovered, "not viable": notViable, "rows != total": short} {
		if len(parityCoverageProblems(r)) == 0 {
			t.Errorf("%s: no problem reported", name)
		}
	}
}

// fixtureSourceHashes returns sha256 per fixture source (.go and go.mod),
// keyed by slash path relative to dir.
func fixtureSourceHashes(dir string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if filepath.Ext(p) != ".go" && d.Name() != "go.mod" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	return out, err
}

func parseSourceManifest(data string) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(data))
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		sum, path, ok := strings.Cut(sc.Text(), "  ")
		if !ok || len(sum) != 64 {
			return nil, fmt.Errorf("malformed manifest line %q", sc.Text())
		}
		out[path] = sum
	}
	return out, sc.Err()
}

// sourceFreshnessProblems names every file whose bytes differ from what the
// reports were recorded against, plus files added or removed since.
func sourceFreshnessProblems(recorded, now map[string]string) []string {
	var problems []string
	for path, sum := range now {
		switch was, ok := recorded[path]; {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s is not in SOURCES.sha256 — added after the reports were recorded", path))
		case was != sum:
			problems = append(problems, fmt.Sprintf("%s changed since the reports were recorded — re-run gremlins and regenerate SOURCES.sha256", path))
		}
	}
	for path := range recorded {
		if _, ok := now[path]; !ok {
			problems = append(problems, fmt.Sprintf("%s is in SOURCES.sha256 but no longer exists", path))
		}
	}
	sort.Strings(problems)
	return problems
}

func TestSiteOracleFresh(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(siteOracleDir, "SOURCES.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := parseSourceManifest(string(b))
	if err != nil {
		t.Fatal(err)
	}
	now, err := fixtureSourceHashes(siteOracleDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(now) == 0 {
		t.Fatal("walk found no fixture sources")
	}
	for _, p := range sourceFreshnessProblems(recorded, now) {
		t.Error(p)
	}
}

func TestSiteOracleFreshnessNamesTheFile(t *testing.T) {
	recorded := map[string]string{"a.go": "aa", "gone.go": "cc"}
	now := map[string]string{"a.go": "ab", "new.go": "dd"}
	got := strings.Join(sourceFreshnessProblems(recorded, now), "\n")
	for _, name := range []string{"a.go changed", "new.go is not in", "gone.go is in"} {
		if !strings.Contains(got, name) {
			t.Errorf("problems do not name %q:\n%s", name, got)
		}
	}
}

// negativeLines returns, per slash path relative to pkgDir, the lines marked
// `// negative:` — those using only operators gremlins disables by default.
func negativeLines(pkgDir string) (map[string][]int, error) {
	out := map[string][]int{}
	err := filepath.WalkDir(pkgDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".go" {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(pkgDir, p)
		if err != nil {
			return err
		}
		for i, l := range strings.Split(string(b), "\n") {
			// A trailing marker on a code line; a comment line that merely
			// mentions the marker (the package doc) carries no operator.
			if strings.Contains(l, "// negative:") && !strings.HasPrefix(strings.TrimSpace(l), "//") {
				out[filepath.ToSlash(rel)] = append(out[filepath.ToSlash(rel)], i+1)
			}
		}
		return nil
	})
	return out, err
}

func negativeLineProblems(r oracleReport, negatives map[string][]int) []string {
	var problems []string
	for _, f := range r.Files {
		for _, m := range f.Mutations {
			for _, line := range negatives[f.Name] {
				if m.Line == line {
					problems = append(problems, fmt.Sprintf("%s:%d is marked negative (default-disabled operators only) but the report holds a %s row there", f.Name, m.Line, m.Type))
				}
			}
		}
	}
	return problems
}

func TestSiteOracleNoRowOnDisabledOperators(t *testing.T) {
	negatives, err := negativeLines(filepath.Join(siteOracleDir, "edges"))
	if err != nil {
		t.Fatal(err)
	}
	marked := 0
	for _, lines := range negatives {
		marked += len(lines)
	}
	// One per disabled-operator shape the fixture carries: x+=1, a&&b, !x, a&b, ^x.
	if marked < 5 {
		t.Fatalf("edges marks %d negative lines, want at least 5 — the negative half of the oracle has gone", marked)
	}
	for _, p := range negativeLineProblems(readOracleReport(t, "edges.gremlins.json"), negatives) {
		t.Error(p)
	}
}

func TestSiteOracleNegativeCheckCatchesARow(t *testing.T) {
	var r oracleReport
	if err := json.Unmarshal([]byte(`{"files":[{"file_name":"edges.go","mutations":[{"type":"INVERT_ASSIGNMENTS","line":49,"column":4}]}]}`), &r); err != nil {
		t.Fatal(err)
	}
	if len(negativeLineProblems(r, map[string][]int{"edges.go": {49}})) != 1 {
		t.Error("a row on a negative line was not reported")
	}
	if len(negativeLineProblems(r, map[string][]int{"edges.go": {50}})) != 0 {
		t.Error("a row off every negative line was reported")
	}
}

// pinnedGremlinsVersion is the gremlins release the oracle must be recorded
// with — the version the adapter is pinned to.
const pinnedGremlinsVersion = "0.6.0"

// recordedVersionProblem parses `gremlins --version` output ("gremlins
// version 0.6.0 linux/amd64"). A `go install` build prints "dev" whatever
// module version it is, so it cannot prove which gremlins recorded the oracle.
func recordedVersionProblem(out string) string {
	fields := strings.Fields(out)
	if len(fields) < 3 || fields[0] != "gremlins" || fields[1] != "version" {
		return fmt.Sprintf("GREMLINS_VERSION %q is not `gremlins --version` output", strings.TrimSpace(out))
	}
	if v := strings.TrimPrefix(fields[2], "v"); v != pinnedGremlinsVersion {
		return fmt.Sprintf("oracle recorded with gremlins %q, want the pinned %s release", fields[2], pinnedGremlinsVersion)
	}
	return ""
}

func TestSiteOracleRecordedWithPinnedGremlins(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(siteOracleDir, "GREMLINS_VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	if p := recordedVersionProblem(string(b)); p != "" {
		t.Error(p)
	}
}

func TestSiteOracleVersionCheckRefusesDev(t *testing.T) {
	for _, out := range []string{"gremlins version dev linux/amd64", "gremlins version 0.5.9 linux/amd64", "", "0.6.0"} {
		if recordedVersionProblem(out) == "" {
			t.Errorf("%q accepted", out)
		}
	}
	for _, out := range []string{"gremlins version 0.6.0 linux/amd64\n", "gremlins version v0.6.0 darwin/arm64"} {
		if p := recordedVersionProblem(out); p != "" {
			t.Errorf("%q refused: %s", out, p)
		}
	}
}
