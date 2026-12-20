// Package verify aggregates per-language mutation reports into
// .dross/phases/<id>/tests.json and writes a verdict skeleton to
// verify.toml. The criterion-to-test mapping (the actual judgement
// of "does this test cover this acceptance criterion?") is filled
// in by the LLM via /dross-verify; the Go side handles the
// mechanical aggregation only.
package verify

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/pathfence"
	"github.com/Rivil/dross/internal/remote"
)

const (
	TestsFile  = "tests.json"
	VerifyFile = "verify.toml"
)

// MutationStatus values describe whether the phase's changes could be
// mutation-tested at all. Distinct from the score so a zero score on an
// unmeasurable phase doesn't trip the < 0.60 fail threshold.
const (
	// MutationMeasured — adapter ran and instrumented at least one mutant.
	// Score is meaningful, apply thresholds.
	MutationMeasured = "measured"
	// MutationUnmeasurable — adapter ran over files it kept and instrumented
	// zero mutants in them (e.g. the changes are purely non-code). Score is
	// 0/0; don't apply thresholds.
	MutationUnmeasurable = "unmeasurable"
	// MutationSkipped — no leg was recorded. Either `--skip-mutation` was
	// passed, none of the touched files matched any configured adapter, or
	// every file each leg was handed was excluded (test files, the tool's
	// own config or default globs) — such a leg is not recorded at all, so
	// a leg that mutated nothing can never read as a clean score. The
	// excluded files are in Tests.Skipped, each with its fixed reason.
	MutationSkipped = "skipped"
	// MutationOutOfScope — adapters ran and found mutants, but every one of
	// them landed in a file this phase never touched. Distinct from
	// unmeasurable (nothing to measure) and from measured-at-0.00 (a real
	// score): the tool worked, the phase simply owns none of the result.
	// Collapsing it into either of those is what makes a vacuous pass look
	// like a clean one.
	MutationOutOfScope = "out-of-scope"
	// MutationFailed — a leg was attempted and errored, and no leg has an
	// in-scope mutant. It wins over out-of-scope and unmeasurable: a leg that
	// measured nothing of this phase does not answer for the one that died.
	// Unlike the other unmeasured statuses it is not a settled result — the
	// failed leg, named with its Error in Legs, may hold survivors nobody saw.
	MutationFailed = "failed"
)

// Tests is the machine-written aggregation of mutation/coverage results.
type Tests struct {
	Phase       string        `json:"phase"`
	GeneratedAt time.Time     `json:"generated_at"`
	Languages   []LanguageRun `json:"languages"`
	Skipped     []SkippedFile `json:"skipped,omitempty"`

	// OutOfScope collects every survivor filtered out for landing in a file
	// this phase never touched, across all legs. Top-level rather than
	// per-language because it is read as one list; each entry carries its own
	// language so a merged read still says which adapter produced it.
	OutOfScope []OutOfScopeMutant `json:"out_of_scope,omitempty"`

	// Scope records exactly what the run scoped to: the file set, the
	// resolved base, which sources contributed, and any reason the view was
	// incomplete. Persisted so a mis-scoped run is diagnosable after the fact
	// — without it, a scope that silently narrowed is indistinguishable from
	// a phase that genuinely had little to measure.
	Scope *Scope `json:"scope,omitempty"`

	// MeasuredOn names the machine the mutation run executed on. See
	// MeasuredLocally / MeasuredOnHost / MeasuredAfterFallback for the shapes
	// it takes; Skeleton copies it onto the summary so it survives into
	// verify.toml. Empty on a record written before the field existed.
	MeasuredOn string `json:"measured_on,omitempty"`

	// MeasuredCommit and MeasuredTree are the tree the run measured
	// (treefp.MeasuredTree): the HEAD it was taken at and its fingerprint.
	// Skeleton copies them onto verify.toml's [verify] table; this copy is the
	// fallback ClassifyFreshness reads when that one was dropped by a hand
	// edit. Empty on a run written before the fields existed.
	MeasuredCommit string `json:"measured_commit,omitempty"`
	MeasuredTree   string `json:"measured_tree,omitempty"`

	// LastMeasured holds the results of in-scope files this run neither measured
	// nor carried, as the legs of the run that did: a skipped or failed run must
	// not cost the next one the results it could have kept. Nothing in it counts
	// towards this run's score, survivors or status.
	LastMeasured []LanguageRun `json:"last_measured,omitempty"`

	// NotRemeasured is the files that changed since the carried results were
	// measured, where the change led this run to measure neither the file nor any
	// other. Skeleton names them in one NOTE.
	NotRemeasured []string `json:"not_remeasured,omitempty"`
}

// The measurement-provenance strings live here, in one place, because they are
// read by a human comparing two runs and written by a caller that knows only
// the target. A caller composing its own phrasing would drift from the one the
// last run wrote, and the field's whole job is to make two runs comparable.
const measuredLocal = "local"

// MeasuredLocally is the provenance of a run that never involved a host.
func MeasuredLocally() string { return measuredLocal }

// MeasuredOnHost is the provenance of a run that executed on host.
func MeasuredOnHost(host string) string {
	if strings.TrimSpace(host) == "" {
		return measuredLocal
	}
	return host
}

// MeasuredAfterFallback is the provenance of a run that meant to use host,
// could not reach it, and measured here instead.
//
// It names BOTH machines deliberately. Recording it as a plain local run would
// lose the fact that a remote measurement was expected and did not happen,
// which is the state board-task-mirror hit: helicon was down for hours, the
// workaround was to revoke the grant, and nothing in the resulting numbers said
// they came from a different machine than the run before.
func MeasuredAfterFallback(host, why string) string {
	if strings.TrimSpace(host) == "" {
		return measuredLocal
	}
	s := measuredLocal + " (fell back from " + host
	if w := strings.TrimSpace(why); w != "" {
		s += ": " + w
	}
	return s + ")"
}

// MeasuredAcross is the provenance of a run whose legs did NOT all land on the
// same machine, naming each in the order they ran.
//
// A single machine keeps its bare name, unchanged — the overwhelmingly common
// shape, and a run that started rendering "alpha" as "across alpha" would make
// every existing record read as though something had changed. It is only when
// there are two that the field has to stop pretending there is one answer:
// collapsing to the first leg's host would attribute the second leg's numbers
// to a machine that never saw them, which is worse than saying nothing.
//
// Duplicates are folded, so three legs on one host still read as one host.
func MeasuredAcross(hosts []string) string {
	seen := map[string]bool{}
	var out []string
	for _, h := range hosts {
		h = MeasuredOnHost(h)
		if seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	if len(out) == 0 {
		return measuredLocal
	}
	return strings.Join(out, ", ")
}

// AdapterHost is the machine an adapter was pointed at, or "" for one that runs
// here.
//
// ONE type switch, here, rather than one at every site that wants to know. The
// question is asked by the run's provenance stamp and by the summary that
// carries it into verify.toml, and two switches would drift the moment an
// adapter is added — silently, because the second one would simply report
// "local" for it.
func AdapterHost(a mutation.Adapter) string {
	switch v := a.(type) {
	case *mutation.Gremlins:
		if v.Remote != nil {
			return v.Remote.Host
		}
	case *mutation.Stryker:
		if v.Remote != nil {
			return v.Remote.Host
		}
	case *mutation.StrykerNet:
		if v.Remote != nil {
			return v.Remote.Host
		}
	}
	return ""
}

// MeasuredOnAdapters reads a run's provenance off the adapters it is about to
// use, rather than off the grant on disk.
//
// The distinction is the whole point of the field. A grant answers "is a host
// authorized", which is not the same question as "where did these numbers come
// from": a run can hold a grant it was told to ignore, or one it could not
// reach. Only the adapters know which machine they were pointed at.
//
// EVERY adapter is asked, not just the first. Reading one and stopping is how a
// run measured across two candidates records only one of them — and the record
// is then indistinguishable from a run that used a single host.
//
// No adapters at all is a skipped mutation leg, which reports local: nothing
// ran anywhere, and claiming a host would be worse than saying nothing.
func MeasuredOnAdapters(adapters []mutation.Adapter) string {
	hosts := make([]string, 0, len(adapters))
	for _, a := range adapters {
		hosts = append(hosts, AdapterHost(a))
	}
	return MeasuredAcross(hosts)
}

type LanguageRun struct {
	Name     string           `json:"name"` // "typescript" | "go" | ...
	Tool     string           `json:"tool"` // "stryker" | "gremlins" | ...
	Files    []string         `json:"files"`
	Mutation *mutation.Report `json:"mutation,omitempty"`
	// FileResults is each measured file's share of Mutation, by repo-relative
	// path. Nil on a failed leg and on one recorded before the field existed.
	// Empty, and written as {}, on a leg that ran and measured none of its
	// files, which is why the tag is omitzero and not omitempty.
	FileResults map[string]FileResult `json:"file_results,omitzero"`
	// NotMeasured is the in-scope files the tool was handed, could have mutated
	// and gave no result for. Skeleton flags each one. Not persisted: in the
	// file, such a path is one of Files with no row in FileResults.
	NotMeasured []string `json:"-"`
	// Settings is the fingerprint of the [mutation] settings the tool ran under
	// (SettingsFingerprints). Empty when they are not known.
	Settings string `json:"settings,omitempty"`
	// MeasuredOn names the machine THIS leg ran on — the host its adapter was
	// pointed at, or "local".
	//
	// Per leg rather than only per run, because the run-level string cannot
	// hold two answers: once legs can land on different candidates, a single
	// field either names one of them (and silently drops the other) or names
	// both (and stops saying which numbers came from where). Two runs of the
	// same phase measured across different hosts are only distinguishable
	// after the fact if each leg says where it was measured.
	MeasuredOn string `json:"measured_on,omitempty"`
	// Error records an adapter failure for this language leg. One broken
	// adapter must not discard the other legs' finished reports — the run
	// is recorded with Mutation nil and the error text, and Skeleton
	// surfaces it as a FLAG finding.
	Error string `json:"error,omitempty"`
	// RemoteTransport marks an Error that was the remote never running at all —
	// an unreachable host, a failed sync, a dead connection.
	//
	// It is captured HERE, at the moment the error value is still live, because
	// Error is a string and errors.Is cannot be re-run against a string. The
	// distinction is worth carrying: a misconfigured stryker is a FLAG someone
	// reads and fixes, while a leg that never ran means this phase has no
	// evidence about that language at all — which must not be verifiable past.
	RemoteTransport bool `json:"remote_transport,omitempty"`

	// Ranges records, per file, the effective line ranges this leg's adapter
	// was actually told to mutate — widened to the enclosing top-level
	// construct, which each range names. Scope.Hunks keeps the raw diff; this keeps what the tool
	// was told, so a run's claimed scope is provable from its own record. It
	// lives on the leg rather than the Scope because ranges are adapter-
	// specific (gremlins has none): the leg is the honest owner of its own
	// output, and the Scope stays the pure pre-run input. Absent on a leg
	// that ranged nothing.
	Ranges map[string][]EffectiveRange `json:"ranges,omitempty"`
	// WholeFile names every file this leg mutated WHOLE rather than by range,
	// with the reason from the closed set in range_provenance.go. A leg that
	// measured whole files must never read as a ranged one, so the fallback
	// is a named fact here, not an absence in Ranges.
	WholeFile map[string]string `json:"whole_file,omitempty"`
	// Wall is how long this leg's tool worked, net of any wait for the host
	// lock, as its adapter's mutation.LegTimer reported it. It is carried for
	// the caller to record as a timing sample, never persisted: tests.json is
	// a record of what was measured, and a leg time is a fact about the
	// machine, not the phase. Zero on a failed leg and on any leg whose
	// adapter cannot time itself or had nothing honest to report.
	Wall time.Duration `json:"-"`
}

type SkippedFile struct {
	File string `json:"file"`
	// Reason is why no adapter mutated the file: no adapter for its
	// extension, or a mutation.ExclusionReason label from the leg it was
	// dispatched to. Always dross's own text, never a tool's.
	Reason string `json:"reason"`
	// Tree is the measured tree the decision was made in, kept only for a file
	// the tool itself said it leaves out. That answer comes from the tool's
	// config and holds while neither changes; every other reason is worked out
	// again by each run.
	Tree string `json:"tree,omitempty"`
	// Settings is the fingerprint of the [mutation] settings the tool gave that
	// answer under (SettingsFingerprints), recorded where Tree is. It is here as
	// well as on the leg because a tool that left out every file it was handed
	// has no leg. Empty when they are not known.
	Settings string `json:"settings,omitempty"`
}

// OutOfScopeMutant is a survivor the tool found in a file this phase never
// touched. It is filtered out of the score and out of the phase's findings —
// but kept, in full, so the filtering is auditable and a later survivor-
// lifecycle pass can route it somewhere. Discarding them would trade one
// silent mis-attribution for another.
// The lifecycle fields mirror mutation.Mutant's, so an out-of-scope survivor
// carries the same state as an in-scope one — c-7's "same lifecycle" is a
// property of the data, not of a report-time special case. Their json tags are
// lowercase here and absent (hence capitalised) on mutation.Mutant; that split
// is pre-existing on these two types and is pinned by tests at both ends rather
// than left to drift.
type OutOfScopeMutant struct {
	File string `json:"file"`
	Line int    `json:"line"`
	// Column is the mutant's column, 0 and left out when none is recorded.
	Column   int    `json:"column,omitempty"`
	Op       string `json:"op,omitempty"`
	Language string `json:"language,omitempty"`
	// NotCovered is the tool's own verdict that no test executed this mutant.
	NotCovered bool `json:"not_covered,omitempty"`
	// Placement is where a go-cover profile puts a NOT COVERED mutant, as on
	// mutation.Mutant. Empty whenever this run's profile does not hold the file.
	Placement mutation.Placement `json:"placement,omitempty"`

	// Key is the survivor's cross-run identity (internal/survivor).
	Key string `json:"key,omitempty"`
	// Lifecycle is one of the four states; see lifecycle.go.
	Lifecycle string `json:"lifecycle,omitempty"`
	// Note explains a state that needs explaining — destination, ambiguity,
	// or the reason identity could not be resolved.
	Note string `json:"note,omitempty"`
	// Ambiguous is set when an acceptance matched this survivor's key but was
	// withheld because the key is not unique in its file.
	Ambiguous bool `json:"ambiguous,omitempty"`
}

// FilterReport splits a mutation report against the phase's scope: the mutants
// in files the phase touched, and the survivors in files it didn't.
//
// The counts and the score are recomputed from the in-scope per-file rows
// alone. Pruning only the Surviving slice would look right in the findings and
// still leave a neighbour's kills inflating the numerator — the failure mode
// where a phase passes on code it never wrote.
//
// Score follows mutation.Report's live convention, killed/(killed+survived+
// timeout). The struct doc at adapter.go's Score field claims
// killed/(killed+survived) and is simply wrong; a recomputation written from
// that comment scores a timeout-carrying report too high.
//
// A nil scope means scoping is not configured and the report passes through
// untouched — the seam that lets this land before its call site is wired up.
// Scoping being unconditional is enforced where verify is invoked, not here.
//
// r is never mutated; the kept report is a new value.
func FilterReport(r *mutation.Report, s *Scope, language string) (*mutation.Report, []OutOfScopeMutant) {
	if r == nil || s == nil {
		return r, nil
	}

	kept := &mutation.Report{Tool: r.Tool}
	// Counts come from the per-file table, not the aggregates: it is the only
	// view that can be split by file. An adapter that populates aggregates but
	// no rows therefore contributes nothing to the score — visibly zero rather
	// than silently whole-package. mutation's drift tests keep adapters honest.
	for file, st := range r.Files {
		if IsTestdataPath(file) || !s.Contains(file) {
			continue
		}
		kept.Killed += st.Killed
		kept.Survived += st.Survived
		kept.Timeout += st.Timeout
		kept.Errors += st.Errors
		kept.NotCovered += st.NotCovered
		if kept.Files == nil {
			kept.Files = map[string]mutation.FileStat{}
		}
		// Keys are already unique in the source map, so this copies rather
		// than accumulates — and it keeps the tool's own spelling of the path
		// rather than the scope's normalised form, so the kept report still
		// reads as the tool wrote it.
		kept.Files[file] = st
	}
	if denom := kept.Killed + kept.Survived + kept.Timeout; denom > 0 {
		kept.Score = float64(kept.Killed) / float64(denom)
	}

	var dropped []OutOfScopeMutant
	for _, m := range r.Surviving {
		// A testdata fixture is nobody's debt, so it leaves through neither
		// exit: not kept (it is not this phase's to answer for) and not
		// dropped (an OutOfScopeMutant is backlog — it resurfaces as an
		// unclassified FLAG for someone to accept or route, and there is
		// nothing to accept). `dross survivor drain` already skips these at
		// readRawReport; the two commands must read the same repo state the
		// same way, which is the whole reason IsTestdataPath is shared.
		if IsTestdataPath(m.File) {
			continue
		}
		if !s.Contains(m.File) {
			dropped = append(dropped, OutOfScopeMutant{
				File:       m.File,
				Line:       m.Line,
				Column:     m.Column,
				Op:         m.Op,
				Language:   language,
				NotCovered: m.NotCovered,
			})
			continue
		}
		// Every kept survivor carries how it relates to the diff. Both tags
		// stay in the denominator and in Surviving — the tag weights the
		// evidence, it does not gate (the scope_granularity lock).
		m.Origin = s.Origin(m.File, m.Line)
		kept.Surviving = append(kept.Surviving, m)
	}
	return kept, dropped
}

// IsTestdataPath reports whether a path lies under a testdata/ directory.
//
// Gremlins walks the package DIRECTORY, not the Go package, so a fixture under
// testdata/ lands in its parent's report — and it is always reported NOT
// COVERED there, because the parent's tests do not run it. That is not debt: Go
// excludes testdata from `./...` by construction, the code is never compiled
// into the binary, and a fixture exists to be measured by its own recorded run
// rather than covered by its neighbour's tests.
//
// This is a SCOPE rule — which files a run answers for — not a mutant-class
// filter. The adapter still emits these mutants; filtering mutants out of the
// report itself remains mutation-score-truth's contract to change, not this
// one's.
//
// It lives here rather than beside either caller because it is the ONE
// implementation: `dross survivor drain` and `dross verify` classified the same
// repo state differently while each owned a copy (the drain read 0 unclassified
// where verify read 24, all of them this repo's own ceiling fixture). A second
// copy is the bug, not a convenience.
//
// The match is on a path SEGMENT: "internal/testdatabase/store.go" and
// "internal/mytestdata.go" are ordinary code and stay in scope.
func IsTestdataPath(file string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(file), "/") {
		if seg == "testdata" {
			return true
		}
	}
	return false
}

// Verify is the human-readable + LLM-mappable verdict.
type Verify struct {
	Verify   VerifyMeta        `toml:"verify"`
	Summary  VerifySummary     `toml:"summary"`
	Criteria []CriterionResult `toml:"criterion,omitempty"`
	Findings []Finding         `toml:"finding,omitempty"`
	// Survivors are the out-of-scope survivors this run left undisposed —
	// neither accepted nor routed. They are structured rather than read back
	// out of the FLAG text so milestone close-out can re-classify them against
	// the acceptance and routing stores as they stand at close-out, without
	// re-running mutation. A verify.toml from before this field has none, and
	// that reads as nothing to answer for (locked survivor_source).
	Survivors []SurvivorRecord `toml:"survivor,omitempty"`
}

// SurvivorRecord is one undisposed out-of-scope survivor as verify.toml keeps
// it. Key is empty when identity could not be resolved: the survivor is still
// recorded, because an unreadable survivor dropping out of the record is the
// silent inheritance the drain rule forbids.
type SurvivorRecord struct {
	Key  string `toml:"key,omitempty"`
	File string `toml:"file"`
	Line int    `toml:"line"`
	Op   string `toml:"op,omitempty"`
	// Ambiguous carries the run's verdict that an acceptance for Key could not
	// be attributed to this survivor, so a later reader must not let one
	// settle it either.
	Ambiguous bool `toml:"ambiguous,omitempty"`
}

type VerifyMeta struct {
	Phase       string    `toml:"phase"`
	GeneratedAt time.Time `toml:"generated_at"`
	Verdict     string    `toml:"verdict"` // pass | fail | partial | pending
	// Finalized marks that the resolved verdict has been recorded as a
	// telemetry outcome event (by `dross verify finalize` or a
	// downstream gate's auto-heal). It makes finalization idempotent
	// without scanning the telemetry log — which may be opted out of or
	// rotated away.
	Finalized   bool      `toml:"finalized,omitempty"`
	FinalizedAt time.Time `toml:"finalized_at,omitempty"`
	// MeasuredCommit is the HEAD the run measured, "" on an unborn HEAD. It
	// is a record for the reader: freshness compares MeasuredTree, so a
	// commit that only moves HEAD leaves the verdict fresh.
	MeasuredCommit string `toml:"measured_commit,omitempty"`
	// MeasuredTree fingerprints the work tree the run measured. A verdict
	// whose tree no longer matches the tree it would ship is stale; one
	// written before the field existed carries none, and its freshness is
	// unknown (locked legacy_freshness).
	MeasuredTree string `toml:"measured_tree,omitempty"`
}

// LegSummary is one language leg's own result, as measured.
//
// A leg that produced no report is recorded with its Error rather than omitted:
// a two-leg phase where one leg died must not read afterwards as a clean
// single-leg run, which is precisely what dropping it would look like.
type LegSummary struct {
	Language string `toml:"language"`
	Tool     string `toml:"tool,omitempty"`
	// Error is set when the leg failed. Its counts are then all zero, and its
	// Score is meaningless — read this first, exactly as MutationStatus is read
	// before the pooled score.
	Error     string  `toml:"error,omitempty"`
	Killed    int     `toml:"killed"`
	Survived  int     `toml:"survived"`
	Timeout   int     `toml:"timeout,omitempty"`
	InScope   int     `toml:"in_scope"`
	Score     float64 `toml:"score"`
	FileCount int     `toml:"file_count,omitempty"`
	// MeasuredOn names the machine this leg's numbers came from. Omitted when
	// empty, so a verify.toml written before per-leg provenance existed round-
	// trips unchanged.
	//
	// The summary's own MeasuredOn names every machine the run used; this says
	// which of them produced THIS leg. Without it a split run records that two
	// hosts were involved and leaves the reader to guess which score belongs to
	// which — and the guess is exactly what makes two runs comparable or not.
	MeasuredOn string `toml:"measured_on,omitempty"`

	// Ranges and WholeFile restate the leg's range provenance in a shape an
	// agent or a human reads without opening tests.json: Ranges is one
	// "file:start-end (construct)" per effective range, WholeFile one
	// "file — reason" per file the leg mutated whole, both sorted. Flat
	// strings rather than tables on purpose — verify.toml is the readable
	// summary and tests.json / `dross verify scope --json` are the machine
	// record. Both are omitted when empty, so a verify.toml written before
	// they existed round-trips unchanged.
	Ranges    []string `toml:"ranges,omitempty"`
	WholeFile []string `toml:"whole_file,omitempty"`

	// Measured and Carried split the leg's files by whether this run measured
	// them or kept an earlier result, one "file — tree" each with the tree that
	// file was measured at, sorted. The counts above cover both. Every leg has
	// them once any leg of the run carried a file, and none does otherwise: a run
	// that carried nothing measured all it lists.
	Measured []string `toml:"measured,omitempty"`
	Carried  []string `toml:"carried,omitempty"`
}

// legProvenance flattens a leg's recorded ranges and whole-file reasons into
// the LegSummary strings. Each range carries the construct it was widened
// to, so the summary states not just what was measured but why the range
// is the size it is.
func legProvenance(lr LanguageRun) (ranges, whole []string) {
	for f, rs := range lr.Ranges {
		for _, r := range rs {
			ranges = append(ranges, fmt.Sprintf("%s:%d-%d (%s)", f, r.Start, r.End, r.Construct))
		}
	}
	for f, reason := range lr.WholeFile {
		whole = append(whole, f+" — "+reason)
	}
	sort.Strings(ranges)
	sort.Strings(whole)
	return ranges, whole
}

type VerifySummary struct {
	// MutationStatus is measured | failed | out-of-scope | unmeasurable |
	// skipped. Read this before the score: when status != measured the
	// score is a 0/0 artifact, not a signal. The verdict is then derived
	// from criterion coverage alone, except for failed: there a leg died
	// before it could answer, and coverage does not stand in for it.
	MutationStatus string `toml:"mutation_status"`
	// MeasuredOn names the machine that produced these numbers — a host for a
	// remote run, "local" for one that ran here, and both when a run meant for
	// a host fell back. Omitted when empty so a verify.toml written before the
	// field round-trips unchanged.
	//
	// Without it a local score and a remote one are indistinguishable after the
	// fact, and the two are not interchangeable evidence: they run different
	// toolchain versions on different core counts.
	MeasuredOn string `toml:"measured_on,omitempty"`
	// Legs is what each language leg scored on its own.
	//
	// The pooled figures below are the verdict-relevant ones and stay exactly
	// as they were — pooling raw counts across legs is already weighted by leg
	// size, and averaging the legs' percentages (the thing "weighting" is
	// usually reached for) is the unweighted answer this package rejects. See
	// the comment at the top of internal/mutation/score.go.
	//
	// What the pooled number cannot show is a small leg scoring badly inside a
	// large leg's good result. Every adapter already computes its own counts
	// and the CLI already prints them at run time; they were simply lost on the
	// way to disk, so anything re-reading a phase afterwards — the verify
	// prompt, the review lens, the PR body — saw one flat figure. Recorded, not
	// gated: the mutation gate is an absolute count of unclassified in-scope
	// survivors, and a per-leg threshold would need an arbitrary number the
	// gate was designed to avoid.
	Legs            []LegSummary `toml:"leg,omitempty"`
	MutationScore   float64      `toml:"mutation_score"`
	MutantsKilled   int          `toml:"mutants_killed"`
	MutantsSurvived int          `toml:"mutants_survived"`
	// MutantsNotCovered is a subset of MutantsSurvived: mutants the test
	// suite never even executed. Surfaced for /dross-verify so the LLM
	// can distinguish weak assertions ("test ran, didn't catch") from
	// coverage blind spots ("test never ran the line"). Omitted when
	// zero — only gremlins currently reports this status.
	MutantsNotCovered int `toml:"mutants_not_covered,omitempty"`
	// MutantsNoBlock and MutantsTestGap split MutantsNotCovered by where a
	// go-cover profile puts each survivor (SplitNotCovered). Only one in no
	// block is uncoverable by construction: go-cover instruments no statement
	// there, so the mutant is never built and no test can kill it. One inside
	// a block is reachable code no test ran — a test gap, which stays in the
	// reachable denominator. NOT COVERED survivors in neither count had no
	// profile to place them and are reachable too: "not looked at" must never
	// read as uncoverable. Omitted when zero.
	MutantsNoBlock int `toml:"mutants_no_block,omitempty"`
	MutantsTestGap int `toml:"mutants_test_gap,omitempty"`
	// MutantsInScope is the denominator the score was computed over:
	// killed + survived + timeout, counting only mutants in files this phase
	// touched. Always written, including as 0, because it is the sample size
	// — a 0.50 over 2 mutants and a 0.50 over 200 are the same number and not
	// the same evidence. It is the signal the small_denominator_gate lock
	// requires in place of moving the threshold.
	MutantsInScope int `toml:"mutants_in_scope"`
	// UnclassifiedInScope counts in-scope survivors carrying no disposition:
	// neither accepted with a reason nor routed to a destination. It is the
	// mutation leg's fail lever, in place of the score.
	//
	// A ratio cannot express "this phase left debt behind" — a phase that adds
	// 200 killed mutants can bury a live one and still clear any cutoff, and
	// the cutoff itself re-opens the arbitrary-number argument every phase. The
	// absolute threshold is zero, with no tolerance band (the locked
	// unclassified_gate decision): the score stays reported as evidence, but a
	// single unclassified survivor inside the phase's own diff fails it.
	//
	// Out-of-scope survivors are deliberately excluded — counting the standing
	// backlog here would fail every phase in the repo for debt it did not
	// create. They stay individually FLAGged for draining.
	UnclassifiedInScope int `toml:"unclassified_in_scope"`
	CriteriaTotal       int `toml:"criteria_total"`
	CriteriaCovered     int `toml:"criteria_covered"`
	CriteriaUncovered   int `toml:"criteria_uncovered"`
}

type CriterionResult struct {
	ID     string   `toml:"id"`
	Status string   `toml:"status"` // covered | weak | uncovered | unknown
	Tests  []string `toml:"tests,omitempty"`
	Notes  string   `toml:"notes,omitempty"`
}

type Finding struct {
	Severity string `toml:"severity"` // BLOCKING | FLAG | NOTE
	Text     string `toml:"text"`
}

// FilePaths returns canonical paths for tests.json and verify.toml. The phase
// id is contained under phases/; one that would escape resolves to the refused
// segment (phase.RefusedSegment), where neither file exists.
func FilePaths(root, phaseID string) (tests, verify string) {
	dir := filepath.Join(root, "phases", refusedPhaseSegment)
	if c, err := pathfence.Contain(filepath.Join(root, "phases"), "phase id", phaseID); err == nil {
		dir = c.String()
	}
	return filepath.Join(dir, TestsFile), filepath.Join(dir, VerifyFile)
}

// refusedPhaseSegment mirrors phase.RefusedSegment.
const refusedPhaseSegment = "_refused"

// Run executes the configured adapters against the given files, grouped
// by language, and returns the aggregated Tests struct. It does NOT
// write to disk — caller decides when/where to persist.
//
// adapters is a list of mutation.Adapter implementations; the first
// matching adapter (by Supports()) is used for each file. Files with
// no matching adapter end up in Skipped.
func Run(phaseID string, files []string, adapters []mutation.Adapter) (*Tests, error) {
	return RunScoped(phaseID, files, adapters, nil)
}

// resolveConstructs asks a range-capable adapter for the top-level
// constructs of every file it could range, BEFORE PlanRanges runs — so the
// planner stays pure and the record is authored from what was resolved here,
// on this machine, not inferred from the remote (the planning_locus lock).
//
// Only files the planner would range are resolved: a hunk-less scope, a file
// absent from the hunks and a malformed raw hunk each fall open on their own
// reason without a spawn. A RangeRunner that is not a ConstructResolver
// gets an error per file rather than a bare-hunk range — narrowing to the
// raw hunk is the ungenerated-mutant hole this exists to close.
//
// Every resolver error is recorded, never returned: a parser that is missing
// or a file it refuses costs that file its precision (whole-file, degraded),
// not the leg its run.
func resolveConstructs(a mutation.Adapter, files []string, scope *Scope) ASTIndex {
	if scope == nil || len(scope.Hunks) == 0 {
		return nil
	}
	if _, ok := a.(mutation.RangeRunner); !ok {
		return nil
	}
	cr, hasResolver := a.(mutation.ConstructResolver)
	idx := make(ASTIndex, len(files))
	for _, f := range files {
		hunks := scope.Hunks[f]
		if len(hunks) == 0 {
			continue
		}
		if _, malformed := firstMalformed(hunks); malformed {
			continue
		}
		if !hasResolver {
			idx[f] = ASTResult{Err: fmt.Errorf("%w: adapter has no construct resolver", mutation.ErrASTUnavailable)}
			continue
		}
		cs, err := cr.Constructs(f)
		idx[f] = ASTResult{Constructs: cs, Err: err}
	}
	return idx
}

// runPlanned dispatches one adapter's leg the way its RangePlan says: by
// range when the adapter can express it AND the plan found something to
// narrow, whole otherwise. The plan is what gets recorded, and this is the
// only place it is executed — so the record and the dispatch cannot disagree.
//
// Both guards are load-bearing. Asserting RangeRunner without checking would
// stop the Go leg running at all; an empty Dispatch is every file falling
// open (no hunks, all absent, all malformed), and narrowing to an empty set
// would mutate nothing where the record says whole.
func runPlanned(a mutation.Adapter, files []string, plan RangePlan) (*mutation.Report, error) {
	if rr, ok := a.(mutation.RangeRunner); ok && len(plan.Dispatch) > 0 {
		return rr.RunRanges(files, plan.Dispatch)
	}
	return a.Run(files)
}

// appendDegraded adds a plan's Degraded lines to the scope, nil-safe and
// deduped: a nil scope has nowhere to record them (and nothing to degrade),
// and a line already present would print the same warning twice.
func appendDegraded(scope *Scope, lines []string) {
	if scope == nil {
		return
	}
	for _, l := range lines {
		if !slices.Contains(scope.Degraded, l) {
			scope.Degraded = append(scope.Degraded, l)
		}
	}
}

// applyStaticExclusions removes from one leg's files every file its adapter
// says, from the path alone, it must never mutate, and records each in
// t.Skipped with the adapter's fixed label. It runs BEFORE resolveConstructs
// and PlanRanges, so an excluded file is never parsed, never planned and
// never dispatched.
//
// An adapter that is not a StaticExcluder gets its files back untouched —
// the same slice — so gremlins and Stryker.NET legs see exactly the
// candidate list they always did, test-named files included.
func applyStaticExclusions(t *Tests, a mutation.Adapter, files []string) []string {
	se, ok := a.(mutation.StaticExcluder)
	if !ok {
		return files
	}
	kept := make([]string, 0, len(files))
	for _, f := range files {
		if reason, excluded := se.StaticExclusion(f); excluded {
			t.Skipped = append(t.Skipped, SkippedFile{File: f, Reason: string(reason)})
			continue
		}
		kept = append(kept, f)
	}
	return kept
}

// moveReportedExclusions moves the files a finished leg says it was handed
// and did not mutate (Report.Excluded) into t.Skipped, and prunes them from
// the leg's files and from the plan's recorded Ranges and WholeFile. It
// returns the files the leg actually kept.
//
// Only a file this leg was dispatched is moved. An entry naming anything else
// — a file another leg owns, or one no leg was given — is ignored: a leg
// cannot speak for files it never saw, and honouring it would let one leg
// silently empty another's record. A file named twice is moved once.
//
// The reason recorded is the ExclusionReason label itself, a dross constant;
// whatever the tool or its helper printed never reaches it. tree is the tree
// the leg measured and settings the fingerprint it ran under, each "" when it is
// not known.
func moveReportedExclusions(t *Tests, report *mutation.Report, files []string, plan *RangePlan, tree, settings string) []string {
	if report == nil || len(report.Excluded) == 0 {
		return files
	}
	dispatched := make(map[string]bool, len(files))
	for _, f := range files {
		dispatched[f] = true
	}
	moved := map[string]bool{}
	for _, e := range report.Excluded {
		if !dispatched[e.File] || moved[e.File] {
			continue
		}
		moved[e.File] = true
		t.Skipped = append(t.Skipped, SkippedFile{File: e.File, Reason: string(e.Reason), Tree: tree, Settings: settings})
		delete(plan.Ranges, e.File)
		delete(plan.WholeFile, e.File)
	}
	if len(moved) == 0 {
		return files
	}
	// Absent rather than empty, for the same round-trip reason RunScoped
	// nils an empty WholeFile: omitempty drops an empty map on the way out.
	if len(plan.Ranges) == 0 {
		plan.Ranges = nil
	}
	if len(plan.WholeFile) == 0 {
		plan.WholeFile = nil
	}
	kept := make([]string, 0, len(files)-len(moved))
	for _, f := range files {
		if !moved[f] {
			kept = append(kept, f)
		}
	}
	return kept
}

// RunScoped is Run with diff scoping applied to each leg's report. A nil scope
// is the unscoped behaviour, which is what Run passes.
//
// Filtering happens AFTER each adapter returns. What the adapter was
// DISPATCHED to mutate is narrowed too, when the adapter can range and the
// scope knows its hunks (PlanRanges) — and that decision is recorded on the
// leg before the tool runs, so a failed leg still says what it was told.
//
// Files a leg excludes — statically before planning, or through its report
// after the run — are recorded in Skipped and leave the leg. A leg left with
// no files is not recorded at all: it measured nothing, and a recorded leg
// with zero mutants would promote the run off `skipped` as if it had.
func RunScoped(phaseID string, files []string, adapters []mutation.Adapter, scope *Scope) (*Tests, error) {
	return RunMeasured(phaseID, files, adapters, scope, Origin{})
}

// RunMeasured is RunScoped with the run's origin recorded: o's tree on the run,
// and o on every result its tools produce. The caller takes o before calling.
func RunMeasured(phaseID string, files []string, adapters []mutation.Adapter, scope *Scope, o Origin) (*Tests, error) {
	t := &Tests{
		Phase:          phaseID,
		GeneratedAt:    time.Now().UTC(),
		Scope:          scope,
		MeasuredCommit: o.Commit,
		MeasuredTree:   o.Tree,
	}
	if o.At.IsZero() {
		o.At = t.GeneratedAt
	}

	// Group files by adapter.
	byAdapter := map[string][]string{}
	adapterByName := map[string]mutation.Adapter{}
	for _, f := range files {
		a := mutation.Dispatch(f, adapters)
		if a == nil {
			t.Skipped = append(t.Skipped, SkippedFile{
				File:   f,
				Reason: "no mutation adapter for " + filepath.Ext(f),
			})
			continue
		}
		byAdapter[a.Name()] = append(byAdapter[a.Name()], f)
		adapterByName[a.Name()] = a
	}

	// Stable order for output.
	names := make([]string, 0, len(byAdapter))
	for n := range byAdapter {
		names = append(names, n)
	}
	sort.Strings(names)

	for _, name := range names {
		a := adapterByName[name]
		// Static exclusions first, so a test file is never resolved, planned
		// or dispatched. A leg they empty is never launched.
		legFiles := applyStaticExclusions(t, a, byAdapter[name])
		if len(legFiles) == 0 {
			continue
		}
		// Resolved, then planned once, recorded on whichever leg results,
		// and executed from the same value: provenance is known before the
		// tool runs, and the resolver is asked before anything is dispatched.
		asts := resolveConstructs(a, legFiles, scope)
		plan := PlanRanges(a, legFiles, scope, asts)
		appendDegraded(scope, plan.Degraded)
		// Recorded as ABSENT when empty, never as an empty object: omitempty
		// drops it on the way out, so the loaded record would otherwise
		// differ from the one that was saved.
		if len(plan.WholeFile) == 0 {
			plan.WholeFile = nil
		}
		report, err := runPlanned(a, legFiles, plan)
		if err != nil {
			if errors.Is(err, remote.ErrHostBusy) {
				// Not a leg result: the host is held and this run was told
				// not to wait. Every remote leg takes the same lock, so no
				// later adapter could run either, and a tests.json recording
				// "busy" against each leg would be a run that never happened
				// written down as one that did. The caller maps this to its
				// own exit code and writes nothing.
				return nil, err
			}
			// Record-and-continue: adapters run in sorted-name order, so a
			// failing early adapter (e.g. stryker misconfigured) must not
			// throw away a finished gremlins report.
			t.Languages = append(t.Languages, LanguageRun{
				Name: adapterLanguage(name),
				Tool: name,
				// Stamped even on a failure: "which machine did this leg fail
				// on" is the first question a transport error raises, and a
				// leg with no provenance sends the reader to the wrong box.
				MeasuredOn: MeasuredOnHost(AdapterHost(a)),
				Files:      legFiles,
				// Through the carrier, never err.Error() directly. The named
				// type is what the toolfence walker keys on: a Recorded field
				// accepts an assignment only when the recorder produced the
				// value, and a bare string gives the guard nothing to see.
				// The carrier does not rewrite the error — an adapter that
				// failed on a dross-authored diagnostic must keep saying so.
				Error: mutation.RecordLegError(err).String(),
				// Classified while the error VALUE is still live. Everything
				// downstream sees only Error, a string, and errors.Is cannot be
				// re-run against prose.
				RemoteTransport: errors.Is(err, remote.ErrTransport),
				// Stamped on the failure too: what the tool was TOLD is known
				// whether or not it answered, and a failed ranged leg that
				// forgot its ranges would be re-read as a whole-file one.
				Ranges:    plan.Ranges,
				WholeFile: plan.WholeFile,
			})
			continue
		}
		reused := reusedReport(a)
		skipTree, skipSettings := o.Tree, o.Settings[name]
		if reused {
			skipTree, skipSettings = "", ""
		}
		legFiles = moveReportedExclusions(t, report, legFiles, &plan, skipTree, skipSettings)
		leg, dropped := NewLeg(LegResult{
			Tool: name,
			// From the adapter that actually ran, never from the run-level
			// string: with legs able to land on different candidates, the
			// run-level answer is a summary of these, not a source for them.
			Host:   AdapterHost(a),
			Files:  legFiles,
			Plan:   plan,
			Report: report,
			Reused: reused,
			Wall:   legWall(a),
		}, scope, o)
		// Kept even when the leg is not recorded below: a survivor the tool
		// reported in an untouched file is a fact about the repo, and
		// dropping it with the leg would hide it rather than disown it.
		t.OutOfScope = append(t.OutOfScope, dropped...)
		if len(legFiles) == 0 {
			// The tool excluded every file it was handed. Recording the leg
			// would put a zero-mutant run on the record and lift the run off
			// `skipped`; the files are already in Skipped with their reasons.
			continue
		}
		t.Languages = append(t.Languages, leg)
	}

	return t, nil
}

// reusedReport reports whether a read the report already on disk rather than
// launching its tool.
func reusedReport(a mutation.Adapter) bool {
	s, ok := a.(*mutation.Stryker)
	return ok && s.ReuseReport
}

// legWall is a successful leg's wall time, read from its adapter when that
// adapter is a mutation.LegTimer. Only the success arm asks: a failed leg's
// clock is cleared by the adapter anyway, and a time for a run that produced
// no report would be a sample of nothing.
func legWall(a mutation.Adapter) time.Duration {
	lt, ok := a.(mutation.LegTimer)
	if !ok {
		return 0
	}
	if d, ok := lt.LegWall(); ok {
		return d
	}
	return 0
}

// adapterLanguage maps adapter names to the language label users see.
func adapterLanguage(name string) string {
	switch name {
	case "stryker":
		return "typescript"
	case "stryker-net":
		return "csharp"
	case "gremlins":
		return "go"
	}
	return name
}

// Save writes Tests as JSON, creating parent dir if needed.
//
// By temp file and rename: verify saves a run twice, and a second write that
// truncated first and then failed would lose the hours the first one kept.
func (t *Tests) Save(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tests-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // nothing left to remove once renamed
	_, err = tmp.Write(b)
	if err := errors.Join(err, tmp.Chmod(0o644), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// LoadTests reads tests.json. Missing file = nil, no error (verify
// hasn't run yet).
func LoadTests(path string) (*Tests, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var t Tests
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// Save writes verify.toml.
func (v *Verify) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := toml.NewEncoder(f)
	enc.Indent = "  "
	return enc.Encode(v)
}

func LoadVerify(path string) (*Verify, error) {
	var v Verify
	_, err := toml.DecodeFile(path, &v)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// Skeleton builds a verify.toml seeded from machine results, leaving
// the criterion-to-test mapping for the LLM to fill in. Verdict is
// "pending" until the LLM marks it.
func Skeleton(t *Tests, criteriaIDs []string) *Verify {
	v := &Verify{
		Verify: VerifyMeta{
			Phase:          t.Phase,
			GeneratedAt:    t.GeneratedAt,
			Verdict:        "pending",
			MeasuredCommit: t.MeasuredCommit,
			MeasuredTree:   t.MeasuredTree,
		},
		Summary: VerifySummary{
			CriteriaTotal:  len(criteriaIDs),
			MutationStatus: MutationSkipped, // upgraded below if any adapter ran
			// Carried through from the run rather than re-derived from config:
			// what matters is where the numbers actually came from, which a
			// grant on disk does not answer (a --local run has one and ignores
			// it, and a fallback has one it could not use).
			MeasuredOn: t.MeasuredOn,
		},
	}
	// Totals across legs, POOLED — the score is computed once from them rather
	// than averaged leg by leg. A mean over legs of unequal size hands the
	// smaller leg the louder vote: 1/1 beside 0/9 is a suite that killed one
	// mutant in ten, and the mean called it 0.50.
	var timeouts int
	legFailed := false
	anyCarried := slices.ContainsFunc(t.Languages, hasCarried)
	for _, lr := range t.Languages {
		if lr.Error != "" {
			legFailed = true
		}
		// Stated for the error leg too: what the tool was told is known
		// whether or not it answered.
		ranges, whole := legProvenance(lr)
		if lr.Mutation == nil {
			// Recorded, not skipped: a leg that failed is a leg that measured
			// nothing, and leaving it out would make the run look like it only
			// ever had the legs that worked.
			v.Summary.Legs = append(v.Summary.Legs, LegSummary{
				Language:   lr.Name,
				Tool:       lr.Tool,
				Error:      lr.Error,
				FileCount:  len(lr.Files),
				MeasuredOn: lr.MeasuredOn,
				Ranges:     ranges,
				WholeFile:  whole,
			})
			continue
		}
		v.Summary.MutantsKilled += lr.Mutation.Killed
		v.Summary.MutantsSurvived += lr.Mutation.Survived
		v.Summary.MutantsNotCovered += lr.Mutation.NotCovered
		timeouts += lr.Mutation.Timeout
		// Any adapter that produced a report bumps us off `skipped`. We
		// downgrade to `unmeasurable` until we see a non-zero mutant
		// count, then we promote to `measured`.
		if v.Summary.MutationStatus == MutationSkipped {
			v.Summary.MutationStatus = MutationUnmeasurable
		}
		inScope := lr.Mutation.Killed + lr.Mutation.Survived + lr.Mutation.Timeout
		v.Summary.MutantsInScope += inScope
		if inScope > 0 {
			v.Summary.MutationStatus = MutationMeasured
		}
		var measured, carried []string
		if anyCarried {
			measured, carried = fileSources(lr)
		}
		// The leg's own score, computed the same way the pooled one is, so the
		// two are read on the same terms — timeouts in the denominator, and a
		// leg that measured nothing scores 0 rather than NaN.
		v.Summary.Legs = append(v.Summary.Legs, LegSummary{
			Language:   lr.Name,
			Tool:       lr.Tool,
			Killed:     lr.Mutation.Killed,
			Survived:   lr.Mutation.Survived,
			Timeout:    lr.Mutation.Timeout,
			InScope:    inScope,
			Score:      mutation.PooledScore(lr.Mutation.Killed, lr.Mutation.Survived, lr.Mutation.Timeout),
			FileCount:  len(lr.Files),
			MeasuredOn: lr.MeasuredOn,
			Ranges:     ranges,
			WholeFile:  whole,
			Measured:   measured,
			Carried:    carried,
		})
	}
	v.Summary.MutationScore = mutation.PooledScore(v.Summary.MutantsKilled, v.Summary.MutantsSurvived, timeouts)
	switch {
	case v.Summary.MutantsInScope > 0:
		// Measured: one in-scope mutant from any leg is a score. A leg that
		// failed beside it keeps its Error in Legs.
	case legFailed:
		// Checked before out-of-scope: a neighbour's mutants from a leg that
		// worked say nothing about the files the failed leg never measured.
		v.Summary.MutationStatus = MutationFailed
	case len(t.OutOfScope) > 0:
		// Every mutant the tools produced landed outside this phase's files.
		// The adapters worked and found plenty; none of it is this phase's to
		// answer for. Reporting that as unmeasurable would claim there was
		// nothing to measure, and as measured-0.00 would fail the phase for a
		// neighbour's debt — both read as a settled result where the honest
		// answer is that this run measured nothing about these changes.
		v.Summary.MutationStatus = MutationOutOfScope
	}
	for _, id := range criteriaIDs {
		v.Criteria = append(v.Criteria, CriterionResult{
			ID:     id,
			Status: "unknown", // LLM fills this in
		})
	}
	for _, lr := range t.Languages {
		if lr.Error != "" {
			// A leg whose REMOTE never ran is BLOCKING, not a FLAG. The two
			// look the same from here — an adapter returned an error — but they
			// mean opposite things about what this run knows. A misconfigured
			// stryker is a problem with the tool, and its FLAG is read and
			// fixed. An unreachable mutation host means nothing was measured
			// for that language at all: there are no survivors to gate on
			// precisely because nothing looked, and a phase must not be
			// verifiable past a leg that never ran.
			//
			// lr.Error is carried into the text whole because it already names
			// the host — every transport error from internal/remote does.
			severity := "FLAG"
			if lr.RemoteTransport {
				severity = "BLOCKING"
			}
			v.Findings = append(v.Findings, Finding{
				Severity: severity,
				Text:     fmt.Sprintf("mutation adapter %s failed: %s", lr.Tool, lr.Error),
			})
		}
		v.Findings = append(v.Findings, notMeasuredFindings(lr)...)
		if lr.Mutation == nil {
			continue
		}
		for _, m := range lr.Mutation.Surviving {
			// An accepted survivor is the only one that earns silence. A
			// routed one keeps a NOTE naming where it went — debt with a
			// home stays visible.
			//
			// Everything else is an IN-SCOPE survivor with no disposition:
			// this phase's own diff, no reason, nowhere to go. That is
			// BLOCKING, not a FLAG, and it is counted — including a survivor
			// whose identity failed to resolve, which must not be able to fall
			// out of the count by being unreadable, and one with no state at
			// all (a run from before lifecycle classification).
			switch m.Lifecycle {
			case LifecycleAccepted:
				continue
			case LifecycleRouted:
				v.Findings = append(v.Findings, Finding{
					Severity: "NOTE",
					Text: fmt.Sprintf("%s mutant survived: %s — %s",
						lr.Tool, survivorLabel(m.File, m.Line, m.Column, m.Op), m.Note),
				})
				continue
			}
			v.Summary.UnclassifiedInScope++
			text := fmt.Sprintf("%s mutant survived: %s",
				lr.Tool, survivorLabel(m.File, m.Line, m.Column, m.Op))
			if m.Note != "" {
				text += " — " + m.Note
			}
			v.Findings = append(v.Findings, Finding{Severity: "BLOCKING", Text: text})
		}
	}
	for _, s := range t.Skipped {
		v.Findings = append(v.Findings, Finding{
			Severity: "NOTE",
			Text:     fmt.Sprintf("skipped %s: %s", s.File, s.Reason),
		})
	}
	// Out-of-scope survivors get the same lifecycle as in-scope ones (c-7).
	// An accepted one is silent, a routed one is a NOTE naming its
	// destination, and one with no state is an individually-actionable FLAG:
	// there are exactly two ways to clear it, and naming both is what turns a
	// write-only audit list into a backlog that drains.
	remainder := 0
	for _, o := range t.OutOfScope {
		switch o.Lifecycle {
		case LifecycleAccepted:
			continue
		case LifecycleRouted:
			remainder++
			v.Findings = append(v.Findings, Finding{
				Severity: "NOTE",
				Text: fmt.Sprintf("out-of-scope mutant survived: %s — %s",
					survivorLabel(o.File, o.Line, o.Column, o.Op), o.Note),
			})
			continue
		case LifecycleUnclassified:
			remainder++
			v.Findings = append(v.Findings, Finding{
				Severity: "FLAG",
				Text: fmt.Sprintf("unclassified out-of-scope survivor: %s — accept it with "+
					"`dross survivor accept` or route it with `dross survivor route --target`",
					survivorLabel(o.File, o.Line, o.Column, o.Op)),
			})
			continue
		default:
			// No classification ran (pre-lifecycle run, or identity
			// unavailable): keep the pre-phase behaviour of counting it into
			// the one-line summary rather than inventing a state for it.
			remainder++
		}
	}
	// The FLAGs above are for the reader; these records are for close-out.
	v.Survivors = undisposedSurvivors(t.OutOfScope)
	// ONE line for the whole remaining filtered set. The count is the
	// post-lifecycle remainder — accepted survivors are gone from it, which is
	// what makes the number shrink as the backlog is drained instead of
	// standing still forever.
	if remainder > 0 {
		v.Findings = append(v.Findings, Finding{
			Severity: "NOTE",
			Text: fmt.Sprintf("filtered %d out-of-scope survivor(s) in files this phase did not touch "+
				"— listed under `out_of_scope` in tests.json, not counted in the score", remainder),
		})
	}
	// A degraded scope is a NOTE, never a FLAG: the run may have measured
	// less than it should have, but a missing base or an unrecorded task is a
	// bookkeeping gap, and failing a phase for one would punish the wrong
	// thing. Recording it is what keeps a narrowed run from reading as clean.
	if t.Scope != nil && len(t.Scope.Degraded) > 0 {
		v.Findings = append(v.Findings, Finding{
			Severity: "NOTE",
			Text: fmt.Sprintf("mutation scope is degraded (source: %s) — %s",
				t.Scope.Source, strings.Join(t.Scope.Degraded, "; ")),
		})
	}
	if len(t.NotRemeasured) > 0 {
		v.Findings = append(v.Findings, Finding{
			Severity: "NOTE",
			Text: fmt.Sprintf("%d changed file(s) were not re-measured, and the carried results do not account for them: %s",
				len(t.NotRemeasured), strings.Join(t.NotRemeasured, ", ")),
		})
	}
	return v
}

// undisposedSurvivors lists the out-of-scope survivors with no disposition,
// one record per file/line/op, in the run's order. "No disposition" is every
// state but accepted and routed — unclassified, and also a row no
// classification ever stamped: a run that could not classify has not disposed
// of anything.
//
// Columns are folded on purpose. An accept, a route and a close-out ack each
// answer for the whole file/line/op, and a keyless record is acked by exactly
// that, so a record per column would ask for one decision several times over.
func undisposedSurvivors(rows []OutOfScopeMutant) []SurvivorRecord {
	var out []SurvivorRecord
	seen := map[string]bool{}
	for _, o := range rows {
		if o.Lifecycle == LifecycleAccepted || o.Lifecycle == LifecycleRouted {
			continue
		}
		pos := posKey(o.File, o.Line, 0, o.Op)
		if seen[pos] {
			continue
		}
		seen[pos] = true
		out = append(out, SurvivorRecord{Key: o.Key, File: o.File, Line: o.Line, Op: o.Op, Ambiguous: o.Ambiguous})
	}
	return out
}

// CoverageClassifier places a NOT COVERED survivor against a go-cover profile.
// An interface for the same reason Identifier is one: the real classifier is
// the survivor drain's, over a profile the caller had to build, and the split
// itself stays pure and fakeable.
type CoverageClassifier interface {
	// ClassifyNotCovered places the mutant at line and column; a column of 0
	// is one the report did not record.
	ClassifyNotCovered(file string, line, column int, op string) mutation.Placement
	// Holds reports whether the profile has the file at all.
	Holds(file string) bool
}

// SplitNotCovered stamps every NOT COVERED survivor with its Placement, and
// counts the in-scope ones into MutantsNoBlock and MutantsTestGap.
//
// NOT COVERED used to be printed whole as "uncoverable by construction" and
// dropped from the reachable denominator. It also holds code in a count-0
// block — a test could run it and none did — so a real test gap read as
// efficacy 1.00 over everything reachable. Only the no-block half is
// uncoverable; the split is what lets the summary say so.
//
// A carried survivor keeps the placement it came with, and is counted by it:
// its package may not be in the profile at all (NotCoveredPackages). One that
// came with none is placed like a fresh one (needsPlacing).
//
// Out-of-scope survivors are stamped for whoever drains them and never
// counted. The profile is built for the in-scope packages alone, so one
// elsewhere stays unplaced: a file nobody profiled is not a test gap.
func SplitNotCovered(v *Verify, t *Tests, c CoverageClassifier) {
	v.Summary.MutantsNoBlock, v.Summary.MutantsTestGap = 0, 0
	// Listed before anything is stamped: a carried survivor placed below no
	// longer asks for its package, which the profile holds all the same.
	profiled := NotCoveredPackages(t)
	for _, lr := range t.Languages {
		if lr.Mutation == nil {
			continue
		}
		for i := range lr.Mutation.Surviving {
			m := &lr.Mutation.Surviving[i]
			switch {
			case lr.needsPlacing(t.Scope, *m):
				m.Placement = c.ClassifyNotCovered(m.File, m.Line, m.Column, m.Op)
			case !lr.carries(t.Scope, m.File):
				m.Placement = mutation.Unplaced
			}
			switch m.Placement {
			case mutation.PlacementNoBlock:
				v.Summary.MutantsNoBlock++
			case mutation.PlacementTestGap:
				v.Summary.MutantsTestGap++
			}
		}
	}

	// The package is checked as well as the profile: a profile matches files by
	// path suffix, so one holding internal/fake/f.go would answer for fake/f.go.
	for i := range t.OutOfScope {
		o := &t.OutOfScope[i]
		o.Placement = mutation.Unplaced
		pkg, ok := goPackage(o.File)
		if o.NotCovered && ok && slices.Contains(profiled, pkg) && c.Holds(o.File) {
			o.Placement = c.ClassifyNotCovered(o.File, o.Line, o.Column, o.Op)
		}
	}
}

// needsPlacing reports whether this run has to place the survivor: it is NOT
// COVERED, and was either measured by this run or carried without a placement.
// The run that measured a carried one may have ended before its profile was
// built, and nothing else would ever place it. It is the one rule for both the
// packages to profile and the survivors to classify against them.
func (lr LanguageRun) needsPlacing(scope *Scope, m mutation.Mutant) bool {
	return m.NotCovered && (m.Placement == mutation.Unplaced || !lr.carries(scope, m.File))
}

// NotCoveredPackages lists the Go packages holding the in-scope survivors this
// run has to place (needsPlacing), sorted and deduped, for the profile
// SplitNotCovered is classified against. A carried survivor that came with a
// placement asks for none.
func NotCoveredPackages(t *Tests) []string {
	seen := map[string]bool{}
	var pkgs []string
	for _, lr := range t.Languages {
		if lr.Mutation == nil {
			continue
		}
		for _, m := range lr.Mutation.Surviving {
			pkg, ok := goPackage(m.File)
			if !ok || !lr.needsPlacing(t.Scope, m) {
				continue
			}
			if !seen[pkg] {
				seen[pkg] = true
				pkgs = append(pkgs, pkg)
			}
		}
	}
	sort.Strings(pkgs)
	return pkgs
}

// goPackage is the package argument holding a Go file.
//
// It is "./"-rooted so `go test` reads it as a directory and never as a flag,
// and a path that is not local to the repo — absolute, or climbing out with
// ".." — has none rather than being handed to the toolchain.
func goPackage(file string) (string, bool) {
	if filepath.Ext(file) != ".go" || !filepath.IsLocal(file) {
		return "", false
	}
	return "./" + filepath.ToSlash(filepath.Dir(file)), true
}

// FilesFromChanges flattens changes.json's per-task file lists into
// a deduped, sorted slice. Used by `dross verify` to know what to
// mutation-test.
func FilesFromChanges(filesByTask map[string][]string) []string {
	seen := map[string]bool{}
	for _, fs := range filesByTask {
		for _, f := range fs {
			seen[f] = true
		}
	}
	out := make([]string, 0, len(seen))
	for f := range seen {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// SplitFiles separates files Stryker handles from "other" files
// (HTML/CSS/etc). Useful for the prompt to surface what was
// mutation-tested vs what was just snapshot-checked.
func SplitFiles(files []string) (mutable, snapshot []string) {
	for _, f := range files {
		ext := strings.ToLower(filepath.Ext(f))
		switch ext {
		case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".svelte",
			".go", ".cs":
			mutable = append(mutable, f)
		default:
			snapshot = append(snapshot, f)
		}
	}
	return
}
