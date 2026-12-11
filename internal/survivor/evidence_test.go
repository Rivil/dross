package survivor

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
)

// evidenceFixture writes a Go file whose lines cover every shape the deriver
// has to distinguish, and returns the repo root plus the file's relative path.
func evidenceFixture(t *testing.T) (root, rel string) {
	t.Helper()
	root = t.TempDir()
	rel = "pkg/sample.go"
	body := `package pkg

import "time"

const Deadline = 3 * time.Second

const Greeting = "hello" + ", " + "world"

func Describe(name string) string {
	return "name: " + name
}

func Total(a, b int) int {
	return a + b + 1
}

func Opaque(p, q int) int {
	return p + q
}
`
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, rel
}

// lineOfText finds the 1-based line holding substr, so the assertions below do
// not hardcode positions that a fixture edit would silently invalidate.
func lineOfText(t *testing.T, root, rel, substr string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	found, line := 0, 0
	for i, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, substr) {
			found++
			line = i + 1
		}
	}
	if found != 1 {
		t.Fatalf("fixture holds %d lines containing %q, want 1", found, substr)
	}
	return line
}

// siteOf finds the mutant site on the one line holding text: the column of
// token, which text must contain.
func siteOf(t *testing.T, root, rel, text, token string) (line, column int) {
	t.Helper()
	line = lineOfText(t, root, rel, text)
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	row := strings.Split(string(b), "\n")[line-1]
	at := strings.Index(text, token)
	if at < 0 {
		t.Fatalf("%q does not contain %q", text, token)
	}
	return line, strings.Index(row, text) + at + 1
}

// CoverageAt is the line rule DeriveAt falls back to without a column, kept
// callable for the tests only: placement_live_test.go uses it to show that a
// line rule would place its fixture wrongly.
func (p *Profile) CoverageAt(file string, line int) (Coverage, int) {
	return p.coverageOnLine(file, line)
}

// writeProfile renders a go-cover profile covering the given line ranges, each
// to the end of its last line.
func writeProfile(t *testing.T, dir, rel string, blocks [][3]int) string {
	t.Helper()
	body := "mode: set\n"
	for _, b := range blocks {
		body += "example.com/m/" + rel + ":" +
			strconv.Itoa(b[0]) + ".1," + strconv.Itoa(b[1]) + ".99 1 " + strconv.Itoa(b[2]) + "\n"
	}
	path := filepath.Join(dir, "cover.out")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestArithmeticOnStringConcatIsInapplicable is the split that ended
// bogus_arithmetic_class's original premise. gremlins swaps `+` for `-`, and
// `-` is undefined on strings, so a string-concatenation line's ARITHMETIC_BASE
// mutant cannot compile and no test can distinguish it. On numeric operands the
// same operator is a real change and the survivor must be killed.
func TestArithmeticOnStringConcatIsInapplicable(t *testing.T) {
	root, rel := evidenceFixture(t)

	cases := []struct {
		name string
		text string
		want Applicability
	}{
		{"string concatenation", `return "name: " + name`, Inapplicable},
		{"const string concatenation", `const Greeting =`, Inapplicable},
		{"integer arithmetic", `return a + b + 1`, Applicable},
		{"time.Duration multiplication", `const Deadline =`, Applicable},
		{"all-identifier operands are undecidable", `return p + q`, ApplicabilityUnknown},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			line := lineOfText(t, root, rel, tc.text)
			got, err := ApplicabilityAt(root, rel, line, "ARITHMETIC_BASE")
			if err != nil {
				t.Fatalf("ApplicabilityAt: %v", err)
			}
			if got != tc.want {
				t.Errorf("ApplicabilityAt(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}

	// A conditional operator always has something to negate — the analysis is
	// specific to ARITHMETIC_BASE and must not silently answer for the rest.
	line := lineOfText(t, root, rel, `return "name: " + name`)
	if got, _ := ApplicabilityAt(root, rel, line, "CONDITIONALS_NEGATION"); got != Applicable {
		t.Errorf("non-arithmetic op = %q, want %q", got, Applicable)
	}
}

// TestMissingProfileIsUnknownNotUncovered: absence of a profile is absence of
// evidence. If a missing profile read as "not covered", the cheapest way to
// justify an acceptance would be to not run coverage at all.
func TestMissingProfileIsUnknownNotUncovered(t *testing.T) {
	prof, err := ParseProfile(filepath.Join(t.TempDir(), "nope.out"))
	if err != nil {
		t.Fatalf("a missing profile must not be an error: %v", err)
	}
	if prof != nil {
		t.Fatalf("a missing profile must yield a nil Profile, got %+v", prof)
	}

	root, rel := evidenceFixture(t)
	line, column := siteOf(t, root, rel, `return a + b + 1`, "+")
	e := DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", prof, false)
	if e.Coverage != CoverageUnknown {
		t.Errorf("Coverage = %q, want %q — \"I did not look\" is not \"it never ran\"", e.Coverage, CoverageUnknown)
	}
	if e.Count != 0 {
		t.Errorf("Count = %d, want 0", e.Count)
	}
	if e.Killable {
		t.Error("an unknown-coverage line was reported killable")
	}
	if e.CeilingEligible {
		t.Error("an unknown-coverage line was reported ceiling-eligible")
	}
}

// TestCeilingEligibilityRequiresCoverage: the attribution ceiling is the
// DISAGREEMENT between go-cover (ran) and the mutation tool (NOT COVERED), at
// the mutant's own position. A position nothing executes is a plain coverage
// gap, whatever else ran on its line, and letting it claim the ceiling would
// turn the category into a blanket excuse for untested code.
func TestCeilingEligibilityRequiresCoverage(t *testing.T) {
	root, rel := evidenceFixture(t)
	line, column := siteOf(t, root, rel, `return a + b + 1`, "+")

	uncovered := mustProfile(t, writeProfile(t, t.TempDir(), rel, [][3]int{{line, line, 0}}))
	e := DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", uncovered, true)
	if e.Coverage != CoverageNotCovered {
		t.Fatalf("premise broken: Coverage = %q", e.Coverage)
	}
	if e.CeilingEligible {
		t.Error("a position with count 0 claimed the attribution ceiling — that is a coverage gap, not a ceiling")
	}

	// The same unrun block beside one that ran: the line has coverage, the
	// mutant has none.
	n := strconv.Itoa(line)
	beside := profileOf(t, "mode: set\nexample.com/m/"+rel+":"+n+".2,"+n+".8 1 3\n"+
		"example.com/m/"+rel+":"+n+".9,"+n+".18 1 0\n")
	e = DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", beside, true)
	if e.Coverage != CoverageNotCovered || e.CeilingEligible {
		t.Errorf("an unrun position borrowed its line's coverage: %+v", e)
	}

	covered := mustProfile(t, writeProfile(t, t.TempDir(), rel, [][3]int{{line, line, 3}}))
	e = DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", covered, true)
	if !e.CeilingEligible {
		t.Error("a covered position the tool reported NOT COVERED is exactly the ceiling shape")
	}
	// The ceiling DOMINATES killability. This position is covered and its operator
	// applies, so it looks killable — but the tool believes it never ran and so
	// never builds the mutant. Calling it killable would send someone to write
	// tests that cannot possibly move it.
	if e.Killable {
		t.Error("a ceiling-eligible survivor was reported killable — no test can kill it")
	}
	if !strings.Contains(e.Why, "ceiling category") {
		t.Errorf("Why = %q, must route a ceiling survivor to the category rather than to more tests", e.Why)
	}
	// And with no disagreement there is no ceiling.
	e = DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", covered, false)
	if e.CeilingEligible {
		t.Error("ceiling claimed with no disagreement between the two tools")
	}
	// Nor is there one without a position to disagree about.
	e = DeriveAt(root, rel, line, 0, "ARITHMETIC_BASE", covered, true)
	if e.CeilingEligible {
		t.Error("ceiling claimed by a mutant known only by its line")
	}
}

// TestCoveredAndApplicableIsKillable is the cell an acceptance must never
// claim: the line runs, the operator changes it, so a test can tell the mutant
// apart. Accepting one of these is the laundering c-3 forbids.
func TestCoveredAndApplicableIsKillable(t *testing.T) {
	root, rel := evidenceFixture(t)

	arith, arithCol := siteOf(t, root, rel, `return a + b + 1`, "+")
	concat, concatCol := siteOf(t, root, rel, `return "name: " + name`, "+")
	prof := mustProfile(t, writeProfile(t, t.TempDir(), rel, [][3]int{
		{arith, arith, 5},
		{concat, concat, 5},
	}))

	killable := DeriveAt(root, rel, arith, arithCol, "ARITHMETIC_BASE", prof, false)
	if !killable.Killable {
		t.Errorf("covered + applicable must be killable: %+v", killable)
	}
	if killable.Count != 5 {
		t.Errorf("Count = %d, want 5", killable.Count)
	}
	if !strings.Contains(killable.Why, "do not accept it") {
		t.Errorf("Why = %q, must say plainly that this one is not acceptable", killable.Why)
	}

	// Covered but inapplicable is NOT killable — same coverage, opposite verdict.
	inapplicable := DeriveAt(root, rel, concat, concatCol, "ARITHMETIC_BASE", prof, false)
	if inapplicable.Killable {
		t.Errorf("a string-concatenation line was reported killable: %+v", inapplicable)
	}
	if inapplicable.Coverage != CoverageCovered {
		t.Errorf("premise broken — the concat line should be covered: %+v", inapplicable)
	}
}

// TestProfileMatchesRepoRelativePath: profile keys are import paths and
// survivors are repo-relative, so the lookup matches on suffix. A lookup that
// required equality would report every line unknown and quietly disable the
// whole analysis.
func TestProfileMatchesRepoRelativePath(t *testing.T) {
	root, rel := evidenceFixture(t)
	line, column := siteOf(t, root, rel, `return a + b + 1`, "+")
	prof := mustProfile(t, writeProfile(t, t.TempDir(), rel, [][3]int{{line, line, 2}}))

	for _, column := range []int{column, 0} {
		if e := DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", prof, true); e.Coverage != CoverageCovered || e.Count != 2 {
			t.Errorf("%s column %d = %q/%d, want covered/2", rel, column, e.Coverage, e.Count)
		}
	}
	// A file the profile does not mention at all is not covered — nothing ran
	// it — which is distinct from the nil-profile unknown above.
	if e := DeriveAt(root, "other/pkg/z.go", 1, 0, "ARITHMETIC_BASE", prof, true); e.Coverage != CoverageNotCovered {
		t.Errorf("unmentioned file = %q, want %q", e.Coverage, CoverageNotCovered)
	}
}

func mustProfile(t *testing.T, path string) *Profile {
	t.Helper()
	p, err := ParseProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	if p == nil {
		t.Fatal("profile parsed to nil")
	}
	return p
}

// TestNoCoverageBlockIsNotACoverageGap is the const-initializer distinction,
// and it decides opposite actions. go-cover instruments STATEMENTS, so a const
// initializer belongs to no block at all — it is not merely untested, it is
// uninstrumentable. No test can make it covered, so the mutation tool never
// builds its mutant and no test can ever kill it.
//
// Collapsing this into "not covered" sends someone to write a test that cannot
// possibly work, which is exactly what happened to argfence/policy.go:33,
// stack/detect.go:260 and telemetry/telemetry.go:46 before this existed.
func TestNoCoverageBlockIsNotACoverageGap(t *testing.T) {
	root, rel := evidenceFixture(t)
	constLine, constCol := siteOf(t, root, rel, `const Deadline = 3 * time.Second`, "*")
	stmtLine, stmtCol := siteOf(t, root, rel, `return a + b + 1`, "+")

	// The file IS instrumented — a statement block exists — but the const line
	// falls in no block.
	prof := mustProfile(t, writeProfile(t, t.TempDir(), rel, [][3]int{{stmtLine, stmtLine, 4}}))

	e := DeriveAt(root, rel, constLine, constCol, "ARITHMETIC_BASE", prof, true)
	if e.Coverage != CoverageNoBlock {
		t.Errorf("const initializer coverage = %q, want %q", e.Coverage, CoverageNoBlock)
	}
	if e.Killable {
		t.Error("a const initializer was reported killable")
	}
	if !strings.Contains(e.Why, "accept it") {
		t.Errorf("Why = %q, must route a const initializer to acceptance rather than to a test", e.Why)
	}

	// A statement block that simply never ran is the OPPOSITE verdict: a real
	// coverage gap, and the advice must be to cover it.
	unrun := mustProfile(t, writeProfile(t, t.TempDir(), rel, [][3]int{{stmtLine, stmtLine, 0}}))
	gap := DeriveAt(root, rel, stmtLine, stmtCol, "ARITHMETIC_BASE", unrun, true)
	if gap.Coverage != CoverageNotCovered {
		t.Errorf("an unrun statement block = %q, want %q", gap.Coverage, CoverageNotCovered)
	}
	if !strings.Contains(gap.Why, "cover it") {
		t.Errorf("Why = %q, must send a real coverage gap to a test", gap.Why)
	}

	// A file the profile never mentions is not-covered, never no-block: its
	// package simply was not tested, and a test would fix that.
	if e := DeriveAt(root, "other/pkg/z.go", 1, 0, "ARITHMETIC_BASE", prof, true); e.Coverage != CoverageNotCovered {
		t.Errorf("unmentioned file = %q, want %q", e.Coverage, CoverageNotCovered)
	}
}

// profileOf parses a profile given as text.
func profileOf(t *testing.T, body string) *Profile {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cover.out")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return mustProfile(t, path)
}

// unlistedOp is an operator the source check knows nothing about, so its
// recorded column is taken as it stands.
const unlistedOp = "INVERT_LOGICAL"

// TestDeriveAtContainmentIsGremlins pins the edges of gremlins' own rule, end
// column included. A half-open block would call the last column uncoverable
// while gremlins builds a mutant there.
func TestDeriveAtContainmentIsGremlins(t *testing.T) {
	root, rel := evidenceFixture(t)
	prof := profileOf(t, "mode: set\nexample.com/m/"+rel+":10.5,10.9 1 0\nexample.com/m/"+rel+":14.8,16.3 1 0\n")

	for _, tc := range []struct {
		name         string
		line, column int
		in           bool
	}{
		{"one column before the start", 10, 4, false},
		{"the start column", 10, 5, true},
		{"the end column", 10, 9, true},
		{"one column after the end", 10, 10, false},
		{"multi-line: first line before the start", 14, 7, false},
		{"multi-line: first line past the start", 14, 40, true},
		{"multi-line: a middle line", 15, 1, true},
		{"multi-line: last line at the end", 16, 3, true},
		{"multi-line: last line past the end", 16, 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := CoverageNoBlock
			if tc.in {
				want = CoverageNotCovered
			}
			if e := DeriveAt(root, rel, tc.line, tc.column, unlistedOp, prof, true); e.Coverage != want {
				t.Errorf("%d:%d = %q, want %q", tc.line, tc.column, e.Coverage, want)
			}
		})
	}
}

// TestDeriveAtWithoutUsableColumn: when only the line is known, a line any
// block touches is reachable. Calling it uncoverable or a ceiling would excuse
// a mutant nobody placed.
func TestDeriveAtWithoutUsableColumn(t *testing.T) {
	root, rel := evidenceFixture(t)
	line := lineOfText(t, root, rel, `return p + q`)
	const op = "ARITHMETIC_BASE"
	plus := len("\treturn p ") + 1

	if err := os.WriteFile(filepath.Join(root, "pkg", "broken.go"), []byte("package pkg\n\nfunc {\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	span := func(file string, line int, cols string, count int) string {
		n := strconv.Itoa(line)
		from, to, _ := strings.Cut(cols, "-")
		return "mode: set\nexample.com/m/" + file + ":" + n + "." + from + "," + n + "." + to + " 1 " + strconv.Itoa(count) + "\n"
	}

	for _, tc := range []struct {
		name         string
		file         string
		line, column int
		op           string
		profile      string
		want         Coverage
	}{
		{"no column, unrun block on the line", rel, line, 0, op, span(rel, line, "2-5", 0), CoverageNotCovered},
		{"no column, run block on the line", rel, line, 0, op, span(rel, line, "2-5", 1), CoverageCovered},
		{"no column, zero-width block on the line", rel, line, 0, op, span(rel, line, "5-5", 0), CoverageNotCovered},
		{"no column, no block on the line", rel, line, 0, op, span(rel, 1, "1-5", 1), CoverageNoBlock},
		{"stale column, block elsewhere on the line", rel, line, plus + 1, op, span(rel, line, "2-5", 0), CoverageNotCovered},
		{"column of another operator", rel, line, plus, "CONDITIONALS_NEGATION", span(rel, line, "2-5", 1), CoverageCovered},
		{"file that does not parse", "pkg/broken.go", 3, 9, op, span("pkg/broken.go", 3, "2-5", 0), CoverageNotCovered},
		{"file that does not parse, unlisted operator", "pkg/broken.go", 3, 9, unlistedOp, span("pkg/broken.go", 3, "2-5", 0), CoverageNotCovered},
		{"file that is gone", "pkg/gone.go", 3, 9, op, span("pkg/gone.go", 3, "2-5", 1), CoverageCovered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := DeriveAt(root, tc.file, tc.line, tc.column, tc.op, profileOf(t, tc.profile), true)
			if e.Coverage != tc.want {
				t.Errorf("Coverage = %q, want %q", e.Coverage, tc.want)
			}
			if e.CeilingEligible {
				t.Error("a mutant placed only by its line was reported ceiling-eligible")
			}
			if e.Column != tc.column {
				t.Errorf("Column = %d, want the recorded %d", e.Column, tc.column)
			}
			if byLine := strings.Contains(e.Why, "placed by line only"); byLine != (tc.want != CoverageNoBlock) {
				t.Errorf("Why = %q, says by-line = %v", e.Why, byLine)
			}
		})
	}

	// The controls: the same line and block with a column the source confirms,
	// and one it has no opinion on, are placed by the column.
	prof := profileOf(t, span(rel, line, "2-5", 0))
	for _, op := range []string{op, unlistedOp} {
		if e := DeriveAt(root, rel, line, plus, op, prof, true); e.Coverage != CoverageNoBlock {
			t.Errorf("%s at its real column = %q, want %q", op, e.Coverage, CoverageNoBlock)
		}
	}
}

// TestDeriveAtCeilingNeedsThePosition: the ceiling stays available to a mutant
// whose own position ran, and Killable to one the tool built.
func TestDeriveAtCeilingNeedsThePosition(t *testing.T) {
	root, rel := evidenceFixture(t)
	line := lineOfText(t, root, rel, `return a + b + 1`)
	column := len("\treturn a ") + 1
	prof := profileOf(t, "mode: set\nexample.com/m/"+rel+":"+strconv.Itoa(line)+".2,"+strconv.Itoa(line)+".18 1 3\n")

	e := DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", prof, true)
	if !e.CeilingEligible || e.Killable || e.Count != 3 {
		t.Errorf("reported NOT COVERED at a position that ran 3 times: %+v", e)
	}
	e = DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", prof, false)
	if e.CeilingEligible || !e.Killable {
		t.Errorf("LIVED at a position that ran: %+v", e)
	}
}

// TestLivedMutantIsNeverUncoverable: LIVED means the tool built the mutant and
// ran tests against it. A profile with no block there contradicts the report;
// it does not make the mutant unkillable.
func TestLivedMutantIsNeverUncoverable(t *testing.T) {
	root, rel := evidenceFixture(t)
	line := lineOfText(t, root, rel, `return a + b + 1`)
	column := len("\treturn a ") + 1
	n := strconv.Itoa(line)

	elsewhere := profileOf(t, "mode: set\nexample.com/m/"+rel+":1.1,1.5 1 1\n")
	beside := profileOf(t, "mode: set\nexample.com/m/"+rel+":"+n+".2,"+n+".4 1 1\n")

	for _, column := range []int{0, column} {
		e := DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", elsewhere, false)
		if e.Coverage != CoverageUnknown || !strings.Contains(e.Why, "not uncoverable") {
			t.Errorf("column %d, no block on the line: %q — %s", column, e.Coverage, e.Why)
		}
	}
	if e := DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", beside, false); e.Coverage != CoverageCovered || !e.Killable {
		t.Errorf("a run block beside it on the line: %+v, want killable", e)
	}
	// The control: reported NOT COVERED at the same place, it is uncoverable.
	if e := DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", beside, true); e.Coverage != CoverageNoBlock {
		t.Errorf("NOT COVERED outside every block = %q, want %q", e.Coverage, CoverageNoBlock)
	}
}

// TestDeriveAtWithoutProfileIsUnknown: no profile is no evidence, with or
// without a column.
func TestDeriveAtWithoutProfileIsUnknown(t *testing.T) {
	root, rel := evidenceFixture(t)
	line := lineOfText(t, root, rel, `return a + b + 1`)
	for _, column := range []int{0, len("\treturn a ") + 1, 99} {
		for _, reported := range []bool{true, false} {
			e := DeriveAt(root, rel, line, column, "ARITHMETIC_BASE", nil, reported)
			if e.Coverage != CoverageUnknown || e.Killable || e.CeilingEligible {
				t.Errorf("column %d, reported %v: %+v, want unknown and nothing else", column, reported, e)
			}
		}
	}
}

// TestProfileRowWithBadColumnsIsSkipped: a row whose columns cannot be read is
// not a block starting at column 0, which would swallow the whole line.
func TestProfileRowWithBadColumnsIsSkipped(t *testing.T) {
	root := t.TempDir()
	for _, span := range []string{"3.x,3.9", "3.1,3.y", "3,3.9", "3.1,3", "3.,3.9"} {
		prof := profileOf(t, "mode: set\nexample.com/m/pkg/a.go:"+span+" 1 1\nexample.com/m/pkg/a.go:9.1,9.5 1 1\n")
		if e := DeriveAt(root, "pkg/a.go", 3, 0, unlistedOp, prof, true); e.Coverage != CoverageNoBlock {
			t.Errorf("row %q was read as a block: line 3 = %q", span, e.Coverage)
		}
		if e := DeriveAt(root, "pkg/a.go", 9, 0, unlistedOp, prof, true); e.Coverage != CoverageCovered {
			t.Errorf("the good row beside %q was lost: line 9 = %q", span, e.Coverage)
		}
	}
}

// TestSourceCheckedOpsMatchTheSiteFinder: an operator the site finder reports
// but this list omits would never have its column checked; one it cannot
// report but this list names would have every column called stale.
func TestSourceCheckedOpsMatchTheSiteFinder(t *testing.T) {
	root := t.TempDir()
	src := "package p\n\nfunc f(a, b int) bool {\n\ta++\n\tb--\n\ta = a + b - a*b/a%b\n\treturn a < b && a <= b || a > b || a >= b || a == b || a != b\n}\n"
	if err := os.WriteFile(filepath.Join(root, "p.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := mutation.CountSites(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	for op := range got.PerOp {
		if !sourceCheckedOps[op] {
			t.Errorf("the site finder reports %s, which sourceCheckedOps omits", op)
		}
	}
	for op := range sourceCheckedOps {
		if got.PerOp[op] == 0 {
			t.Errorf("sourceCheckedOps names %s, which the site finder never reports", op)
		}
	}
}
