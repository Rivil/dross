package verify

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/Rivil/dross/internal/mutation"
)

// MergeCarried is fresh with the results prior holds for the files in carry
// added to it, as the record of one run. It reads nothing but its arguments and
// changes neither run.
//
// Every file has one source. A file that is carried takes its counts, survivors,
// ranges and whole-file reason from prior, whatever fresh says about it, and
// each leg's totals are added up again from its rows. A carried row keeps the
// tree, commit, time and host of its own measurement, so carrying it again does
// not make it look newer. Where its survivors sit relative to the diff is worked out
// again, because scope may have moved since.
//
// A file the tool itself left out of prior is carried as that skip.
//
// Nothing is merged into a leg that failed: counts on it would read as a result
// the run never had. Its files are KeepLastMeasured's. Survivors prior found
// outside the phase's files stay behind (locked neighbour_survivors).
func MergeCarried(fresh, prior *Tests, carry []string, scope *Scope) *Tests {
	out := *fresh
	wanted := map[string]bool{}
	for _, f := range carry {
		wanted[rowKey(scope, f)] = true
	}
	failed := map[string]bool{}
	for _, lr := range fresh.Languages {
		failed[lr.Tool] = lr.Error != "" || lr.Mutation == nil
	}

	carried := map[string]bool{}
	var skips []SkippedFile
	if prior != nil {
		for _, s := range prior.Skipped {
			key := rowKey(scope, s.File)
			if s.Tree != "" && wanted[key] && scope.Contains(key) {
				carried[key] = true
				skips = append(skips, s)
			}
		}
	}
	var legs []LanguageRun
	for _, leg := range priorLegs(prior, scope, func(f string) bool { return wanted[f] && !carried[f] }) {
		if failed[leg.Tool] {
			continue
		}
		for f, row := range leg.FileResults {
			row.Carried = true
			leg.FileResults[f] = row
			carried[f] = true
		}
		for i := range leg.Mutation.Surviving {
			m := &leg.Mutation.Surviving[i]
			m.Origin = scope.Origin(m.File, m.Line)
		}
		legs = append(legs, leg)
	}
	if len(carried) == 0 {
		return &out
	}

	notCarried := func(f string) bool { return !carried[f] }
	out.Languages = slices.Clone(fresh.Languages)
	for i, lr := range out.Languages {
		if !failed[lr.Tool] {
			out.Languages[i] = cutLeg(lr, scope, notCarried)
		}
	}
	for _, leg := range legs {
		at := slices.IndexFunc(out.Languages, func(lr LanguageRun) bool { return lr.Tool == leg.Tool })
		if at < 0 {
			out.Languages = append(out.Languages, leg)
			continue
		}
		out.Languages[at] = joinLegs(out.Languages[at], leg)
	}
	// The order a run records its legs in.
	slices.SortStableFunc(out.Languages, func(a, b LanguageRun) int { return cmp.Compare(a.Tool, b.Tool) })

	out.Skipped = append(filter(fresh.Skipped, func(s SkippedFile) bool { return notCarried(rowKey(scope, s.File)) }), skips...)
	return &out
}

// KeepLastMeasured sets next.LastMeasured to every result prior holds for a file
// that is still in scope and that next has no result for, measured or carried.
// Each stays as it was recorded, so any number of runs that measure nothing leave
// it alone, and the next one that can may still carry from it. All that is added
// is its host, to a row from before rows had one (nameHost).
//
// A file the tool itself left out of prior keeps that skip, reason and tree, in
// next.Skipped. It has no row to keep, and without the skip the next run would
// launch the tool only to be told the same again.
//
// That skip is dropped when a leg of next finished and left the file unmeasured.
// That leg had the file and did not say it leaves it out, so the old answer would
// only hide from the next run that there is no result.
func KeepLastMeasured(next, prior *Tests, scope *Scope) {
	next.LastMeasured = nil
	has := MeasuredFiles(next)
	next.LastMeasured = priorLegs(prior, scope, func(f string) bool { return !has[f] })
	if prior == nil {
		return
	}
	unmeasured := map[string]bool{}
	for _, lr := range next.Languages {
		// Empty on a leg that failed: NewLeg fills it in, for finished ones.
		for _, f := range lr.NotMeasured {
			unmeasured[f] = true
		}
	}
	for _, s := range prior.Skipped {
		if key := rowKey(scope, s.File); s.Tree != "" && scope.Contains(key) && !has[key] && !unmeasured[key] {
			next.Skipped = keepSkip(next.Skipped, s, scope)
		}
	}
}

// keepSkip is skipped with s standing for its file, unless an adapter of this run
// has said itself why it left the file out. Any other entry says only that the
// file had no adapter, which is what every file has in a run that skips mutation.
func keepSkip(skipped []SkippedFile, s SkippedFile, scope *Scope) []SkippedFile {
	at := slices.IndexFunc(skipped, func(have SkippedFile) bool { return rowKey(scope, have.File) == rowKey(scope, s.File) })
	switch {
	case at < 0:
		return append(slices.Clone(skipped), s)
	case mutation.ExclusionReason(skipped[at].Reason).Valid():
		return skipped
	}
	kept := slices.Clone(skipped)
	kept[at] = s
	return kept
}

// UsablePrior is prior when verdict shows it to be the phase's last recorded run,
// and nil when nothing in it may be carried: the two files are from different
// runs, or one is missing. KeepLastMeasured takes no other. A record PlanCarry
// refuses would come back in last_measured, under a generated_at that matches.
func UsablePrior(prior *Tests, verdict *Verify) *Tests {
	// With no current tree given, that is the refusal left once every question
	// about the two files is settled.
	if (CarryInput{Prior: prior, Verdict: verdict}).refusal() != whyNoCurrentTree {
		return nil
	}
	return prior
}

// priorLegs is what prior holds for the in-scope files want asks for, as the legs
// those results are in, each cut down to them. A file two legs hold is in the one
// with the newest result only.
func priorLegs(prior *Tests, scope *Scope, want func(file string) bool) []LanguageRun {
	newest := PriorResults(prior)
	var out []LanguageRun
	eachMeasuredLeg(prior, func(lr *LanguageRun) {
		leg := cutLeg(*lr, scope, func(f string) bool {
			return newest[f].Leg == lr && scope.Contains(f) && want(f)
		})
		if len(leg.FileResults) > 0 {
			out = append(out, leg)
		}
	})
	return out
}

// cutLeg is a leg that has a report, reduced to the files keep accepts by row
// key. The copy shares no list or table with lr.
func cutLeg(lr LanguageRun, scope *Scope, keep func(file string) bool) LanguageRun {
	keeps := func(file string) bool { return keep(rowKey(scope, file)) }
	lr.Files = filter(lr.Files, keeps)
	lr.NotMeasured = filter(lr.NotMeasured, keeps)
	lr.Ranges = filterKeys(lr.Ranges, keeps)
	lr.WholeFile = filterKeys(lr.WholeFile, keeps)
	if lr.FileResults = filterKeys(lr.FileResults, keeps); lr.FileResults == nil {
		// Empty and not nil, which would say the leg has no rows to read.
		lr.FileResults = map[string]FileResult{}
	}
	nameHost(lr)
	lr.Mutation = reportFromRows(lr.Mutation.Tool, lr.FileResults,
		filter(lr.Mutation.Surviving, func(m mutation.Mutant) bool { return keeps(m.File) }))
	return lr
}

// nameHost writes lr's host on its rows from before rows had one. It has to
// happen before the leg is joined to another, which leaves lr naming both hosts.
// A leg that names several already, or none, cannot say which a row is from.
//
// A row without a time is a reused report's, which nobody knows the host of.
func nameHost(lr LanguageRun) {
	if lr.MeasuredOn == "" || strings.Contains(lr.MeasuredOn, ", ") {
		return
	}
	for f, row := range lr.FileResults {
		if row.MeasuredOn == "" && !row.MeasuredAt.IsZero() {
			row.MeasuredOn = lr.MeasuredOn
			lr.FileResults[f] = row
		}
	}
}

// joinLegs adds b's files to a. They are two legs of one tool that share no file,
// both from cutLeg, so a's own lists may be written to.
func joinLegs(a, b LanguageRun) LanguageRun {
	a.Files = append(a.Files, b.Files...)
	slices.Sort(a.Files)
	a.FileResults = union(a.FileResults, b.FileResults)
	a.Ranges = union(a.Ranges, b.Ranges)
	a.WholeFile = union(a.WholeFile, b.WholeFile)
	// Every machine either part was measured on. A part may name several already.
	// Which of them measured a file is for its row to say.
	a.MeasuredOn = MeasuredAcross(append(strings.Split(a.MeasuredOn, ", "), strings.Split(b.MeasuredOn, ", ")...))
	// One fingerprint cannot stand for two settings. Unknown makes the next run
	// measure the leg again, where a wrong one would let it carry.
	if a.Settings != b.Settings {
		a.Settings = ""
	}
	surviving := append(a.Mutation.Surviving, b.Mutation.Surviving...)
	slices.SortStableFunc(surviving, func(x, y mutation.Mutant) int { return cmp.Compare(x.File, y.File) })
	a.Mutation = reportFromRows(a.Mutation.Tool, a.FileResults, surviving)
	return a
}

// reportFromRows is the report whose totals are the sums of rows. Its per-file
// table comes from them too: that one is not written to tests.json, so a leg
// read back from there has none.
func reportFromRows(tool string, rows map[string]FileResult, surviving []mutation.Mutant) *mutation.Report {
	r := &mutation.Report{Tool: tool, Surviving: surviving}
	for f, row := range rows {
		r.Killed += row.Killed
		r.Survived += row.Survived
		r.Timeout += row.Timeout
		r.Errors += row.Errors
		r.NotCovered += row.NotCovered
		if r.Files == nil {
			r.Files = map[string]mutation.FileStat{}
		}
		r.Files[f] = mutation.FileStat{
			Killed:     row.Killed,
			Survived:   row.Survived,
			Timeout:    row.Timeout,
			Errors:     row.Errors,
			NotCovered: row.NotCovered,
		}
	}
	r.Score = mutation.PooledScore(r.Killed, r.Survived, r.Timeout)
	return r
}

// filter is a new slice of the elements keep accepts, nil when there are none.
func filter[T any](in []T, keep func(T) bool) []T {
	var out []T
	for _, v := range in {
		if keep(v) {
			out = append(out, v)
		}
	}
	return out
}

// filterKeys is a new map of the entries whose key keep accepts, nil when there
// are none.
func filterKeys[V any](in map[string]V, keep func(string) bool) map[string]V {
	var out map[string]V
	for k, v := range in {
		if !keep(k) {
			continue
		}
		if out == nil {
			out = map[string]V{}
		}
		out[k] = v
	}
	return out
}

// union adds b to a, and is b when a is nil.
func union[V any](a, b map[string]V) map[string]V {
	if a == nil {
		return b
	}
	maps.Copy(a, b)
	return a
}
