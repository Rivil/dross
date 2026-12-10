package verify

import (
	"slices"
	"time"
)

// SurvivorCounts are the two numbers a disposition can move. Nothing else a run
// recorded changes when a survivor is accepted or routed: the mutants were
// killed or survived whatever anybody decided about them afterwards.
type SurvivorCounts struct {
	// UnclassifiedInScope is the summary count of the same name.
	UnclassifiedInScope int
	// UndisposedOutOfScope counts the out-of-scope survivors with neither an
	// acceptance nor a route, one per file/line/op as verify.toml records them.
	UndisposedOutOfScope int
}

// Rescored is what Rescore found.
type Rescored struct {
	// Moved is true when a survivor count differs from the one on record, in
	// either file. Only then were the two records changed.
	Moved bool
	// DispositionsChanged is true when any survivor's state or note differs
	// from the recorded one. It can be true with Moved false: one survivor
	// accepted and another retired leave both counts where they were.
	DispositionsChanged bool
	// Before is what verify.toml said, After what the stores say now. They can
	// be equal with Moved true, when verify.toml was rescored and tests.json
	// was not: a rescore that died between its two writes.
	Before, After SurvivorCounts
}

// Rescore applies today's acceptances and routes to a run already on record, in
// place of measuring again to pick them up.
//
// When a count moved it restamps the survivors in t, and in v replaces dross's
// own survivor findings, the [[survivor]] records and unclassified_in_scope,
// and puts the verdict back to pending: it was given over numbers that no
// longer hold. Everything else stays as written, above all the criteria and any
// finding dross did not derive itself.
//
// When no count moved both records are left untouched, so a rescore with
// nothing to do never un-verifies a finished phase (the locked rescore_verdict
// decision).
//
// The old counts are read from both records because the caller writes two
// files. If it dies between them verify.toml already agrees with the stores, and
// only tests.json still shows there is work left.
func Rescore(t *Tests, v *Verify, accepted, routed map[string]string, id Identifier) Rescored {
	if t == nil || v == nil {
		return Rescored{}
	}
	next := cloneSurvivors(t)
	ApplyLifecycle(next, accepted, routed, id)

	was, now := survivorView(t), survivorView(next)
	res := Rescored{
		DispositionsChanged: dispositionsDiffer(t, next),
		Before: SurvivorCounts{
			UnclassifiedInScope:  v.Summary.UnclassifiedInScope,
			UndisposedOutOfScope: len(v.Survivors),
		},
		After: countsOf(now),
	}
	res.Moved = res.Before != res.After || countsOf(was) != res.After
	if !res.Moved {
		return res
	}

	v.Findings = replaceFindings(v.Findings, derivedTexts(t, next), now.Findings)
	v.Survivors = now.Survivors
	v.Summary.UnclassifiedInScope = now.Summary.UnclassifiedInScope
	v.Verify.Verdict = "pending"
	v.Verify.Finalized = false
	v.Verify.FinalizedAt = time.Time{}
	*t = *next
	return res
}

// cloneSurvivors copies t as deeply as ApplyLifecycle writes to it: the two
// survivor lists. The rest is shared, and nothing here changes it.
func cloneSurvivors(t *Tests) *Tests {
	c := *t
	c.Languages = slices.Clone(t.Languages)
	for i := range c.Languages {
		if c.Languages[i].Mutation == nil {
			continue
		}
		rep := *c.Languages[i].Mutation
		rep.Surviving = slices.Clone(rep.Surviving)
		c.Languages[i].Mutation = &rep
	}
	c.OutOfScope = slices.Clone(t.OutOfScope)
	return &c
}

// survivorView is what Skeleton says about a run's survivors and nothing else.
// Failed legs, skipped files and scope notes are left out of what it is shown,
// so every finding it returns is a survivor finding. Asking Skeleton, rather
// than restating its sentences here, is what keeps the texts exact.
func survivorView(t *Tests) *Verify {
	only := &Tests{OutOfScope: t.OutOfScope}
	for _, lr := range t.Languages {
		if lr.Mutation != nil {
			only.Languages = append(only.Languages, LanguageRun{Name: lr.Name, Tool: lr.Tool, Mutation: lr.Mutation})
		}
	}
	return Skeleton(only, nil)
}

func countsOf(v *Verify) SurvivorCounts {
	return SurvivorCounts{
		UnclassifiedInScope:  v.Summary.UnclassifiedInScope,
		UndisposedOutOfScope: len(v.Survivors),
	}
}

// derivedTexts is every survivor finding dross itself can have written into
// this run's verify.toml. A finding is dross's own only if its text is one of
// these exactly: one that merely mentions a survivor is somebody's judgement.
//
// Three dispositions are covered: the recorded one; the current one, which
// verify.toml already holds after a rescore that died before writing
// tests.json; and none at all, for a survivor whose disposition changed again
// after such a death. Each is covered with and without columns, because an
// older dross wrote its findings without them.
func derivedTexts(recorded, current *Tests) map[string]bool {
	none := cloneSurvivors(recorded)
	eachSurvivor(none, func(_ *int, state, note *string) { *state, *note = LifecycleUnclassified, "" })

	texts := map[string]bool{}
	for _, t := range []*Tests{recorded, current, none} {
		noColumns := cloneSurvivors(t)
		eachSurvivor(noColumns, func(column *int, _, _ *string) { *column = 0 })
		for _, view := range []*Tests{t, noColumns} {
			for _, f := range survivorView(view).Findings {
				texts[f.Text] = true
			}
		}
	}
	return texts
}

// eachSurvivor hands f the column, state and note of every survivor in t, in
// and out of scope, to rewrite.
func eachSurvivor(t *Tests, f func(column *int, state, note *string)) {
	for _, lr := range t.Languages {
		if lr.Mutation == nil {
			continue
		}
		for i := range lr.Mutation.Surviving {
			m := &lr.Mutation.Surviving[i]
			f(&m.Column, &m.Lifecycle, &m.Note)
		}
	}
	for i := range t.OutOfScope {
		o := &t.OutOfScope[i]
		f(&o.Column, &o.Lifecycle, &o.Note)
	}
}

// replaceFindings drops every finding whose text is in own and puts fresh where
// the first of them stood, or at the end when there was none. A second call on
// the result therefore changes nothing.
func replaceFindings(findings []Finding, own map[string]bool, fresh []Finding) []Finding {
	at := slices.IndexFunc(findings, func(f Finding) bool { return own[f.Text] })
	if at < 0 {
		at = len(findings)
	}
	kept := slices.DeleteFunc(slices.Clone(findings), func(f Finding) bool { return own[f.Text] })
	return slices.Insert(kept, at, fresh...)
}

// dispositionsDiffer compares two copies of one run survivor by survivor.
func dispositionsDiffer(a, b *Tests) bool {
	read := func(t *Tests) []string {
		var out []string
		eachSurvivor(t, func(_ *int, state, note *string) { out = append(out, *state+"\x00"+*note) })
		return out
	}
	return !slices.Equal(read(a), read(b))
}
