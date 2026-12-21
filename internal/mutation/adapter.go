// Package mutation runs language-specific mutation testing tools and
// normalises the output. v0 defines the interface and a no-op default.
//
// Adapter plan:
//   - TS/Svelte → Stryker  (npx stryker run --reporters json)
//   - C# .NET   → Stryker.NET
//   - Go        → Gremlins (go install github.com/go-gremlins/gremlins)
//   - GDScript  → no native tool; fallback to gut/gdUnit4 + LLM judge
//   - HTML/CSS  → not applicable; fallback to Playwright snapshot diff
//
// Each adapter consumes a list of source files (the files touched in the
// phase being verified) and produces a Report.
package mutation

import (
	"errors"
	"fmt"

	"github.com/Rivil/dross/internal/runlog"
)

// Report is the normalised result format consumed by verify.
type Report struct {
	Tool     string // "stryker" | "gremlins" | ...
	Killed   int    // mutants the tests caught — good
	Survived int    // mutants that escaped — theatrical tests (includes NotCovered)
	Timeout  int
	Errors   int
	// Score is killed / (killed + survived + timeout) — see PooledScore in
	// score.go, which is the one place the formula lives. The comment here
	// used to claim killed/(killed+survived), which no adapter computed.
	Score     float64
	Surviving []Mutant

	// NotCovered is the subset of Survived where tests never executed the
	// mutated line at all (gremlins' "NOT COVERED" status). Tracked
	// separately because high NotCovered + low LIVED usually means a
	// coverage-tool blind spot (e.g. Go's package-init code in top-level
	// `var` arrays) rather than weak assertions — actionable diagnosis
	// the score alone can't surface. Stryker (and Stryker.NET, which shares
	// the decoder) report it as NoCoverage; gremlins as "NOT COVERED".
	NotCovered int

	// Files attributes the same counters per source file: every mutant
	// counted in the aggregates above is counted in exactly one row here.
	// That is what lets verify recompute a score over a SUBSET of files —
	// the phase's own change set — without re-running the tool. An adapter
	// that populates the aggregates but not this map silently hands verify
	// a report it can only score whole-package.
	//
	// Not persisted: tests.json carries the filtered aggregates and the
	// out-of-scope survivor list, not the raw per-file table.
	Files map[string]FileStat `json:"-"`

	// Excluded names the files the leg was handed but deliberately did not
	// mutate, each with the fixed reason why: a test file, a path the
	// tool's own config or defaults leave out, a path the tool's argv
	// cannot express. Verify moves these into tests.json's skipped list, so
	// an excluded file is reported as skipped rather than silently absent —
	// or, worse, as a file whose zero mutants read as a clean score.
	//
	// Not persisted here: the skipped list is the record.
	Excluded []Exclusion `json:"-"`

	// NotMeasured names the files the leg was handed and could mutate, but
	// whose result this report cannot vouch for: the package left no readable
	// report, or the file holds mutants and has no result here. Such a file
	// looks exactly like a clean one in Files, so a caller about to read "no
	// survivors" as "survivors gone" has to ask here first.
	//
	// Filled by gremlins only. Not persisted.
	NotMeasured []string `json:"-"`
}

// ExclusionReason is why a leg left a file it was handed unmutated. It is a
// closed set of dross-authored labels, never text a tool or helper produced:
// the label lands in tests.json, and a free-text reason there would be a
// sink for whatever the tool printed.
type ExclusionReason string

// The four reasons a Stryker leg excludes a file. The strings are what
// tests.json's skipped list carries; TestExclusionReasonLabelsAreFixed pins
// them, so changing one is a deliberate edit of that test too.
const (
	// ExcludedTestFile: the file is test code. Mutating a test measures
	// nothing about the code under test, and its survivors would gate a
	// phase on assertions about assertions.
	ExcludedTestFile ExclusionReason = "test file"
	// ExcludedByStrykerConfig: the repo's Stryker config `mutate` globs do
	// not select the file, or a `!` negation removes it.
	ExcludedByStrykerConfig ExclusionReason = "excluded by stryker config"
	// ExcludedOutsideStrykerDefaults: there is no config `mutate`, and
	// Stryker's own default globs do not select the file.
	ExcludedOutsideStrykerDefaults ExclusionReason = "outside stryker default globs"
	// ExcludedCommaPath: Stryker splits --mutate on ',' before any glob
	// matching, so no escape can carry a path that contains one. Skipping
	// that one file beats failing the whole leg.
	ExcludedCommaPath ExclusionReason = "path contains a comma (stryker --mutate cannot express it)"
)

// ExclusionReasons lists every ExclusionReason, in declaration order.
func ExclusionReasons() []ExclusionReason {
	return []ExclusionReason{
		ExcludedTestFile,
		ExcludedByStrykerConfig,
		ExcludedOutsideStrykerDefaults,
		ExcludedCommaPath,
	}
}

// Valid reports whether r is one of the fixed labels.
func (r ExclusionReason) Valid() bool {
	for _, known := range ExclusionReasons() {
		if r == known {
			return true
		}
	}
	return false
}

// Exclusion is one file a leg was handed and deliberately did not mutate.
type Exclusion struct {
	File   string
	Reason ExclusionReason
}

// StaticExcluder is the OPTIONAL half of Adapter: an adapter that can tell,
// from a path alone, that a file it Supports must still never be mutated.
//
// It is a pure predicate — no process, no file read — so verify can apply it
// before planning ranges and a leg can apply it before launching anything.
// Exclusions that need the tool's own config (Stryker's `mutate` globs) are
// not static and are reported through Report.Excluded instead.
//
// Supports stays the dispatch question, unchanged: a test file still belongs
// to its adapter's language, so it is attributed to the right leg and
// reported as excluded there rather than as "no adapter".
type StaticExcluder interface {
	StaticExclusion(file string) (ExclusionReason, bool)
}

// FileStat is one file's slice of a Report — the same per-status counters,
// attributed to the file the mutant landed in.
type FileStat struct {
	Killed     int
	Survived   int
	Timeout    int
	Errors     int
	NotCovered int
}

// plus returns the element-wise sum of two rows. Used both to accumulate
// mutants into a row and to merge per-package reports.
func (f FileStat) plus(o FileStat) FileStat {
	return FileStat{
		Killed:     f.Killed + o.Killed,
		Survived:   f.Survived + o.Survived,
		Timeout:    f.Timeout + o.Timeout,
		Errors:     f.Errors + o.Errors,
		NotCovered: f.NotCovered + o.NotCovered,
	}
}

// addFile accumulates one row into r.Files, allocating the map on first use.
func (r *Report) addFile(file string, s FileStat) {
	if r.Files == nil {
		r.Files = map[string]FileStat{}
	}
	r.Files[file] = r.Files[file].plus(s)
}

// Origin tags record how a surviving mutant relates to the phase's diff.
// Set by verify's diff scoping, not by an adapter.
const (
	// OriginInHunk means the mutated line sits inside a hunk the phase changed.
	OriginInHunk = "in-hunk"
	// OriginInherited means the phase touched the file but not this line —
	// still in scope and still gating, just weaker evidence.
	OriginInherited = "inherited"
)

// Placement is where a go-cover profile puts a NOT COVERED survivor. It is a
// closed set of dross-authored labels; the zero value means unplaced and is
// left out of tests.json, so "nobody looked" is never written down as a place.
type Placement string

const (
	// Unplaced: no profile placed the survivor, or the profile shows its code
	// running. It counts as reachable: an unexamined mutant proves nothing.
	Unplaced Placement = ""
	// PlacementNoBlock: no coverage block holds the survivor. Uncoverable by
	// construction, because gremlins never builds the mutant.
	PlacementNoBlock Placement = "no-block"
	// PlacementTestGap: the survivor is reachable code no test ran.
	PlacementTestGap Placement = "test-gap"
)

// Mutant is one specific change that survived.
type Mutant struct {
	File string
	Line int
	// Column is where on Line the mutated token or expression starts, counted
	// from 1 as both gremlins and the Stryker schema count it. 0 means no
	// column is recorded — an older tests.json, or a tool that reports none —
	// and is left out of the JSON, so "unknown" is never written down as a
	// position.
	Column  int    `json:",omitempty"`
	Op      string // operator (e.g. "ConditionalNegation")
	Snippet string // the surviving mutated source slice

	// NotCovered marks a survivor no test ever executed (stryker NoCoverage,
	// gremlins NOT COVERED) as opposed to one the tests ran and missed. It
	// rides into tests.json's surviving rows so a reader can split the two
	// without going back to the tool's own report.
	NotCovered bool `json:",omitempty"`

	// Placement says which kind of NOT COVERED this survivor is. Stamped by
	// verify against a go-cover profile, never by an adapter; Unplaced for a
	// survivor the tests did run.
	Placement Placement `json:"Placement,omitempty"`

	// Origin is OriginInHunk or OriginInherited once diff scoping has
	// classified the mutant; empty as the adapter produces it. It lives on
	// Mutant rather than on a verify-side wrapper because kept survivors
	// reach tests.json through languages[].mutation.surviving, which
	// serialises []Mutant directly.
	Origin string

	// Key is the survivor's cross-run identity (internal/survivor), resolved
	// during verify rather than by an adapter. It is what lets an acceptance
	// recorded in one phase still match this mutant in a later phase's run
	// after unrelated edits have shifted its line.
	Key string

	// Lifecycle is the one state this survivor carries in a run — in-diff,
	// routed, accepted, or unclassified. Empty as the adapter produces it;
	// a survivor that reaches tests.json still empty is a classification bug,
	// not an unremarkable default.
	Lifecycle string

	// Note carries the reason a survivor's state needs explaining: the
	// destination of a routed survivor, the ambiguity that stopped an
	// acceptance from suppressing it, or the resolution error that left it
	// unclassified.
	Note string
}

// PosLabel is how a mutant's position is printed: file:line:column, or
// file:line when no column is recorded. A `:0` would read as a real position.
func PosLabel(file string, line, column int) string {
	if column <= 0 {
		return fmt.Sprintf("%s:%d", file, line)
	}
	return fmt.Sprintf("%s:%d:%d", file, line, column)
}

// Adapter runs mutation tests for one language family.
type Adapter interface {
	Name() string
	Supports(file string) bool
	Run(files []string) (*Report, error)
}

// Streamer is an adapter whose tool stream can go to a run log instead of the
// terminal. The parameter is the concrete *runlog.Log, never an io.Writer: the
// exec-taint gate treats that one named type as terminal, and a field set from
// a generic io.Writer parameter would not be. Nil restores the terminal.
type Streamer interface {
	SetStream(*runlog.Log)
}

// Range is an inclusive line range, both ends counted. It mirrors
// verify.Range, which is where these values come from — a phase's changed
// hunks, parsed out of `git diff -U0`.
type Range struct {
	Start int
	End   int
}

// Valid reports whether r is a range a tool could honour: lines are counted
// from 1 and the range must not run backwards. It is the ONE definition of
// well-formed shared by the adapter that emits ranges (stryker's argv builder)
// and the verify layer that plans them — two predicates would let verify
// dispatch a range stryker then refuses, and the refusal's whole-file fallback
// would be a fact the run record never learned.
func (r Range) Valid() bool {
	return r.Start >= 1 && r.End >= r.Start
}

// RangeRunner is the OPTIONAL half of Adapter: an adapter that can restrict
// mutation to a file's changed LINES rather than the whole file.
//
// WHY OPTIONAL. Not every tool can express it. Gremlins mutates Go packages
// and takes no line scope at all, and forcing the method onto the Adapter
// interface would mean every adapter growing a body it cannot honour — which
// is worse than a type assertion, because a stub that ignores its ranges
// measures the whole file while claiming it did not.
//
// WHY IT MATTERS. Without it a phase that edits one line of a 700-mutant file
// inherits all 700: they are instrumented, run, and reported as that phase's
// survivors. dross already knows better — it parses the hunks and uses them to
// TAG each survivor in-hunk or inherited — but it learns it too late, after
// the cost has been paid and the score diluted.
//
// FAIL-OPEN IS PART OF THE CONTRACT. A file with no entry in ranges is mutated
// WHOLE. A caller that cannot supply ranges passes nil and gets exactly
// today's behaviour. A scope that silently narrowed is the one outcome
// phaseScope refuses to produce, and this seam must not reintroduce it.
type RangeRunner interface {
	Adapter
	RunRanges(files []string, ranges map[string][]Range) (*Report, error)
}

// ErrNotImplemented is returned by stub adapters in v0.
var ErrNotImplemented = errors.New("mutation adapter not yet implemented")

// Supported keeps, in order, the files a can mutate. A leg's recorded file
// list must be what its tool was actually able to instrument: a scope that
// also carries README.md hands the gremlins leg a file it never mutates, and
// a whole-file count that includes it over-reads by exactly that file.
func Supported(a Adapter, files []string) []string {
	var out []string
	for _, f := range files {
		if a.Supports(f) {
			out = append(out, f)
		}
	}
	return out
}

// Dispatch picks an adapter for a file extension. Returns nil if none.
func Dispatch(file string, adapters []Adapter) Adapter {
	for _, a := range adapters {
		if a.Supports(file) {
			return a
		}
	}
	return nil
}
