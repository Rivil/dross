package verify

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/treefp"
)

// This file decides, before anything runs, which files a re-verify has to
// measure and which keep the result an earlier run recorded for them.
//
// Carrying a result claims that measuring the file again would give the same
// one, so every doubt is settled by measuring. Two gaps in that are locked
// (full_triggers): a changed file no rule covers is carried past, and the plan
// names it.

// TreeReader answers the questions a plan has about recorded trees. It is
// internal/treefp bound to one repository. No method is handed an id that is not
// a full git object id.
type TreeReader interface {
	// Ensure reports whether tree, measured at commit ("" when not known), can
	// still be read in full.
	Ensure(tree, commit string) (bool, error)
	// Changed lists the paths that differ from one tree to another, without
	// pairing renames.
	Changed(from, to string) ([]treefp.PathChange, error)
	// Blob is file as tree holds it, and ok is false when it holds none.
	Blob(tree, file string) (content []byte, ok bool, err error)
}

// CarryInput is everything PlanCarry decides from.
type CarryInput struct {
	// Prior and Verdict are the phase's tests.json and verify.toml as they
	// stand, nil when there is none.
	Prior   *Tests
	Verdict *Verify
	// Salvaged is what the phase's detached runs that died or failed left, as the
	// legs a collect would have recorded: the files a run finished and the ones it
	// was told to reuse. It counts whether or not Prior and Verdict are usable.
	Salvaged []LanguageRun
	// Tree is the tree this run measures, "" when it could not be taken.
	Tree string
	// Files are the candidates for mutation, repo-relative, each of them in the
	// work tree. A file that is not listed is never planned, whatever Prior
	// holds for it: that is how a deleted file stays out.
	Files []string
	Scope *Scope
	// Adapters are the ones this run would use. A file none of them supports is
	// in no leg.
	Adapters []mutation.Adapter
	// Settings is SettingsFingerprints as of now.
	Settings map[string]string
	// Full is --full: measure everything.
	Full bool
}

// CarryPlan is what a re-verify measures and what it carries.
type CarryPlan struct {
	// Legs has one entry for each tool with a file to answer for, by tool name.
	Legs []LegPlan
	// NotRemeasured is the changed files the carried results say nothing about,
	// sorted: changed since one of those results was measured, not measured now,
	// and covered by no rule that looked at what the change could affect.
	NotRemeasured []string
}

// LegPlan is one tool's share of the plan. Its two lists are sorted, share no
// file and together hold every file of the leg the tool can mutate. A test, a
// fixture or a statically excluded file is in neither.
type LegPlan struct {
	Tool    string
	Measure []PlannedFile
	// Carry includes the files the tool itself left out last time: the skip is
	// what is carried then.
	Carry []string
}

// PlannedFile is one file to measure, and the reason as it can be printed.
type PlannedFile struct {
	File string
	Why  string
}

// The reasons a file is measured that name no other file.
const (
	whyFull          = "--full was passed"
	whyNoPrior       = "no earlier run is recorded"
	whyNoVerdict     = "there is no verify.toml beside tests.json"
	whyOtherRun      = "tests.json and verify.toml are from different runs"
	whyOtherTree     = "tests.json and verify.toml name different measured trees"
	whyNoCurrentTree = "the tree this run measures could not be recorded, so nothing can be compared with it"
	whyNoResult      = "it has no earlier result"
	whyNoRows        = "the earlier run recorded no per-file results"
	whyNoSettings    = "the earlier run's [mutation] settings are not known"
	whySettings      = "the [mutation] settings changed"
	whyNoTree        = "the run that measured it recorded no tree"
	whyBadTree       = "the tree or commit recorded for it is not a git object id"
	whyTreeGone      = "the tree it was measured at is gone from this clone"
	whyChanged       = "it changed since it was measured"
	whyRanges        = "it was measured by line range, and the phase's changed lines now reach outside those ranges"
	whyUntracked     = "git ignores it, so a change to it cannot be seen"
)

// PlanCarry works out what a verify of in has to measure. It launches nothing
// and reads only its argument and trees.
//
// Every file is compared from the tree its own result was measured at, not from
// the last run's: after a partial run the two differ, and an edit made between
// them would be missed. A tree that is gone therefore costs only the files
// measured at it.
func PlanCarry(in CarryInput, trees TreeReader) CarryPlan {
	prior := CombinedPrior(in.Prior, in.Verdict, in.Salvaged, in.Scope)
	p := &carryPlanner{
		in:        in,
		trees:     trees,
		refusal:   in.refusal(),
		prior:     prior,
		newest:    PriorResults(prior),
		diffs:     map[TreeRef]treeDiff{},
		testEdits: map[testEdit]string{},
	}
	plan := CarryPlan{}
	for _, leg := range legFiles(in) {
		plan.Legs = append(plan.Legs, p.planLeg(leg.tool, leg.files))
	}
	plan.NotRemeasured = p.notRemeasured(plan.Legs)
	return plan
}

// CombinedPrior is the earlier results a run may carry: prior, when verdict shows
// it to be usable (UsablePrior), and beside it the legs salvaged from dead and
// failed runs. It is nil when there are none, and changes none of its arguments.
//
// The newest result of a file stands. It is prior's when that has no time, because
// an unknown time is not an old one. A salvaged result that loses is left out here,
// not only passed over by the reader: when prior is unusable its newer result
// cannot be carried, and the file has to be measured rather than go back to an
// older one.
//
// On equal times prior's stands while prior is usable, and the salvaged one when it
// is not. The two are one measurement then, recorded by a verify that failed before
// its verify.toml was written, and only the salvaged copy can still be carried.
//
// The salvaged legs go in LastMeasured, behind the ones there: like those, they
// are results the recorded run neither measured nor carried.
func CombinedPrior(prior *Tests, verdict *Verify, salvaged []LanguageRun, scope *Scope) *Tests {
	recorded, usable := PriorResults(prior), UsablePrior(prior, verdict)
	var newer []LanguageRun
	eachMeasuredLeg(&Tests{Languages: salvaged}, func(lr *LanguageRun) {
		leg := cutLeg(*lr, scope, func(f string) bool {
			row, measured := lr.FileResults[f]
			was, known := recorded[f]
			if !measured || !known {
				return measured
			}
			at, wasAt := row.MeasuredAt, was.Row.MeasuredAt
			return !wasAt.IsZero() && (at.After(wasAt) || usable == nil && at.Equal(wasAt))
		})
		if len(leg.FileResults) > 0 {
			newer = append(newer, leg)
		}
	})
	if len(newer) == 0 {
		return usable
	}
	var out Tests
	if usable != nil {
		out = *usable
	}
	out.LastMeasured = slices.Concat(out.LastMeasured, newer)
	return &out
}

// refusal is why nothing in Prior can be carried, "" when that is judged file by
// file. Only Full and a missing Tree rule out what is in Salvaged as well.
func (in CarryInput) refusal() string {
	switch {
	case in.Full:
		return whyFull
	case in.Prior == nil:
		return whyNoPrior
	case in.Verdict == nil:
		return whyNoVerdict
	case !in.Prior.GeneratedAt.Equal(in.Verdict.Verify.GeneratedAt):
		return whyOtherRun
	case in.Verdict.Verify.MeasuredTree != "" && in.Verdict.Verify.MeasuredTree != in.Prior.MeasuredTree:
		// A verify.toml with no tree is one a hand edit dropped it from, as
		// ClassifyFreshness reads it. generated_at has vouched for that one.
		return whyOtherTree
	case in.Tree == "":
		return whyNoCurrentTree
	}
	return ""
}

// plannedLeg is a tool and the files it can mutate, sorted.
type plannedLeg struct {
	tool  string
	files []string
}

// legFiles groups the files as a run would hand them out, less the ones the
// tool could never measure.
func legFiles(in CarryInput) []plannedLeg {
	byTool := map[string][]string{}
	adapters := map[string]mutation.Adapter{}
	for _, f := range in.Files {
		if a := mutation.Dispatch(f, in.Adapters); a != nil {
			byTool[a.Name()] = append(byTool[a.Name()], f)
			adapters[a.Name()] = a
		}
	}
	var out []plannedLeg
	for _, tool := range sortedKeys(byTool) {
		// Into a throwaway record: the run itself records these exclusions.
		files := applyStaticExclusions(&Tests{}, adapters[tool], byTool[tool])
		if files = slices.Compact(mutableFiles(tool, files, in.Scope)); len(files) > 0 {
			out = append(out, plannedLeg{tool, files})
		}
	}
	return out
}

// carryPlanner is one PlanCarry. It keeps every answer from git, because the
// files of a leg mostly share one tree.
type carryPlanner struct {
	in      CarryInput
	trees   TreeReader
	refusal string
	// prior is the results that may be carried, and newest the one of each file.
	prior     *Tests
	newest    map[string]PriorResult
	diffs     map[TreeRef]treeDiff
	testEdits map[testEdit]string
	// since holds the tree each carried file was last measured at.
	since []TreeRef
}

// treeDiff is what changed from a recorded tree to the current one, or why that
// cannot be said.
type treeDiff struct {
	changes []treefp.PathChange
	why     string
}

func (p *carryPlanner) planLeg(tool string, files []string) LegPlan {
	leg := LegPlan{Tool: tool}
	var since []TreeRef
	for _, f := range files {
		ref, why := p.judge(tool, f)
		if why != "" {
			leg.Measure = append(leg.Measure, PlannedFile{File: f, Why: why})
			continue
		}
		leg.Carry = append(leg.Carry, f)
		since = append(since, ref)
	}
	if tool == "stryker-net" && len(leg.Measure) > 0 && len(leg.Carry) > 0 {
		// Stryker.NET takes no file list, so it measures these whether or not
		// they are asked for, and one leg cannot hold two results for a file.
		first := leg.Measure[0]
		why := fmt.Sprintf("%s measures its whole project, and %s has to be measured: %s", tool, first.File, first.Why)
		for _, f := range leg.Carry {
			leg.Measure = append(leg.Measure, PlannedFile{File: f, Why: why})
		}
		slices.SortFunc(leg.Measure, func(a, b PlannedFile) int { return cmp.Compare(a.File, b.File) })
		leg.Carry, since = nil, nil
	}
	p.since = append(p.since, since...)
	return leg
}

// judge is why tool has to measure file, or "" and the tree file's result was
// measured at when that result can be carried.
func (p *carryPlanner) judge(tool, file string) (TreeRef, string) {
	prior, ok := p.newest[file]
	ok = ok && prior.Leg.Tool == tool
	switch {
	case !ok && p.refusal != "":
		return TreeRef{}, p.refusal
	// With a result in hand, a record that is absent or unusable is no reason:
	// the result is a salvaged one.
	case p.in.Full:
		return TreeRef{}, whyFull
	case p.in.Tree == "":
		return TreeRef{}, whyNoCurrentTree
	}
	if s, leg, ok := p.priorSkip(tool, file); ok {
		return p.judgeSkip(tool, file, s, leg)
	}
	if !ok {
		if p.recordedWithoutRows(tool) {
			return TreeRef{}, whyNoRows
		}
		return TreeRef{}, whyNoResult
	}
	if why := p.settingsMoved(tool, prior.Leg.Settings); why != "" {
		return TreeRef{}, why
	}
	ref := TreeRef{Commit: prior.Row.Commit, Tree: prior.Row.Tree}
	diff := p.diff(ref)
	if diff.why != "" {
		return TreeRef{}, diff.why
	}
	if why := inputMoved(tool, file, diff.changes); why != "" {
		return TreeRef{}, why
	}
	if why := p.testsMoved(tool, file, prior.Row, ref, diff.changes); why != "" {
		return TreeRef{}, why
	}
	if !rangesCover(prior.Leg, p.in.Scope, file) {
		return TreeRef{}, whyRanges
	}
	return ref, p.unseen(file)
}

// priorSkip is the earlier run's record that tool itself left file out, and the
// leg of that run, nil when the tool left out all it was given. Only the tool's
// own answer has a tree; every other skip is worked out again by each run.
func (p *carryPlanner) priorSkip(tool, file string) (SkippedFile, *LanguageRun, bool) {
	for _, s := range p.prior.Skipped {
		if s.Tree == "" || rowKey(p.in.Scope, s.File) != file {
			continue
		}
		for i := range p.prior.Languages {
			if lr := &p.prior.Languages[i]; lr.Tool == tool && lr.Error == "" {
				return s, lr, true
			}
		}
		return s, nil, true
	}
	return SkippedFile{}, nil, false
}

// judgeSkip is judge for a file the tool left out. Its config decided that, so
// tests and line ranges have no say in it.
//
// The settings are the skip's own. One recorded before skips had them goes by its
// leg's, and with no leg either they are unknown and the tool is asked again. It
// is asked once: the answer is recorded with its settings.
func (p *carryPlanner) judgeSkip(tool, file string, s SkippedFile, leg *LanguageRun) (TreeRef, string) {
	settings := s.Settings
	if settings == "" && leg != nil {
		settings = leg.Settings
	}
	if why := p.settingsMoved(tool, settings); why != "" {
		return TreeRef{}, why
	}
	ref := TreeRef{Tree: s.Tree}
	if s.Tree == p.prior.MeasuredTree {
		ref.Commit = p.prior.MeasuredCommit
	}
	diff := p.diff(ref)
	if diff.why != "" {
		return TreeRef{}, diff.why
	}
	if why := inputMoved(tool, file, diff.changes); why != "" {
		return TreeRef{}, why
	}
	return ref, p.unseen(file)
}

// recordedWithoutRows reports whether the earlier record holds a finished leg of
// tool from before there were per-file results.
func (p *carryPlanner) recordedWithoutRows(tool string) bool {
	found := false
	eachMeasuredLeg(p.prior, func(lr *LanguageRun) {
		found = found || lr.Tool == tool && lr.FileResults == nil
	})
	return found
}

// settingsMoved is why a result recorded with the fingerprint recorded does not
// stand under the settings tool has now. Settings nobody recorded are not taken
// to be the same ones.
func (p *carryPlanner) settingsMoved(tool, recorded string) string {
	switch recorded {
	case "":
		return whyNoSettings
	case p.in.Settings[tool]:
		return ""
	}
	return whySettings
}

// diff is what changed since ref.
func (p *carryPlanner) diff(ref TreeRef) treeDiff {
	d, ok := p.diffs[ref]
	if !ok {
		d = p.readDiff(ref)
		p.diffs[ref] = d
	}
	return d
}

func (p *carryPlanner) readDiff(ref TreeRef) treeDiff {
	switch {
	case ref.Tree == "":
		return treeDiff{why: whyNoTree}
	case !objectID.MatchString(ref.Tree), ref.Commit != "" && !objectID.MatchString(ref.Commit):
		return treeDiff{why: whyBadTree}
	case ref.Tree == p.in.Tree:
		return treeDiff{}
	}
	ok, err := p.trees.Ensure(ref.Tree, ref.Commit)
	if err != nil {
		return treeDiff{why: fmt.Sprintf("the tree it was measured at could not be read: %v", err)}
	}
	if !ok {
		return treeDiff{why: whyTreeGone}
	}
	changes, err := p.trees.Changed(ref.Tree, p.in.Tree)
	if err != nil {
		return treeDiff{why: fmt.Sprintf("the tree it was measured at could not be compared with this one: %v", err)}
	}
	return treeDiff{changes: changes}
}

// inputMoved is why changes rule file's result out by themselves: file is one of
// them, or one of them can change every result of tool.
func inputMoved(tool, file string, changes []treefp.PathChange) string {
	trigger := ""
	for _, c := range changes {
		if c.Path == file {
			return whyChanged
		}
		if trigger == "" && mutation.ClassifyInput(tool, c.Path).Kind == mutation.InputFullTrigger {
			trigger = c.Path
		}
	}
	if trigger != "" {
		return fmt.Sprintf("%s changed, which can change every %s result", trigger, tool)
	}
	return ""
}

// testsMoved is why changes to tests rule file's result out. Tests that were
// edited can let a killed mutant live, so any result is out. Tests that were
// only added can kill more and nothing else, so a result with no survivor
// stands. With several changes the worst one decides.
//
// For Go only the tests in file's own package run against it. A Stryker leg has
// no such line, and every test of it counts.
func (p *carryPlanner) testsMoved(tool, file string, row FileResult, since TreeRef, changes []treefp.PathChange) string {
	pkg := mutation.ClassifyInput(tool, file).Dir
	added := ""
	for _, c := range changes {
		in := mutation.ClassifyInput(tool, c.Path)
		if in.Dir != pkg {
			continue
		}
		switch in.Kind {
		case mutation.InputTestdata:
			return fmt.Sprintf("%s changed, and its package's tests may read it", c.Path)
		case mutation.InputTest:
			if why := p.testEdited(tool, since, c); why != "" {
				return why
			}
			added = c.Path
		}
	}
	if added != "" && (row.Survived > 0 || row.NotCovered > 0) {
		return fmt.Sprintf("%s has new tests, and this file has survivors they may kill", added)
	}
	return ""
}

// testEdit is one changed test file, as it moved from one tree to the current.
type testEdit struct {
	tool, from, path string
}

// testEdited is why the change c to a test file is more than new tests, or "".
func (p *carryPlanner) testEdited(tool string, since TreeRef, c treefp.PathChange) string {
	key := testEdit{tool, since.Tree, c.Path}
	why, ok := p.testEdits[key]
	if !ok {
		why = p.readTestEdit(tool, since, c)
		p.testEdits[key] = why
	}
	return why
}

func (p *carryPlanner) readTestEdit(tool string, since TreeRef, c treefp.PathChange) string {
	edited := fmt.Sprintf("existing tests in %s changed", c.Path)
	switch {
	case c.Status == treefp.Deleted:
		return fmt.Sprintf("the tests in %s were deleted", c.Path)
	case tool != "gremlins" && c.Status == treefp.Added:
		return ""
	case tool != "gremlins":
		// dross does not parse the language, so an edit to a test file is taken
		// to have changed the tests that were there.
		return edited
	}
	read := func(tree string) ([]byte, error) {
		src, ok, err := p.trees.Blob(tree, c.Path)
		if err == nil && !ok {
			err = fmt.Errorf("it is not a file in tree %s", tree)
		}
		return src, err
	}
	var before []byte
	if c.Status != treefp.Added {
		var err error
		if before, err = read(since.Tree); err != nil {
			return fmt.Sprintf("%s changed, and its earlier text could not be read: %v", c.Path, err)
		}
	}
	after, err := read(p.in.Tree)
	if err != nil {
		return fmt.Sprintf("%s changed, and its text could not be read: %v", c.Path, err)
	}
	if GoTestChange(before, after) == AddedOnly {
		return ""
	}
	return edited
}

// rangesCover reports whether the lines leg measured of file take in every line
// a run would measure now. Scope can move without the file changing, when the
// phase's base does. A file measured whole covers anything; one measured by range
// does not cover a run that has no usable hunk for it, because that run would
// take the whole file.
func rangesCover(leg *LanguageRun, scope *Scope, file string) bool {
	var ranges []EffectiveRange
	for f, rs := range leg.Ranges {
		if rowKey(scope, f) == file {
			ranges = append(ranges, rs...)
		}
	}
	if len(ranges) == 0 {
		return true
	}
	if scope == nil || len(scope.Hunks[file]) == 0 {
		return false
	}
	hunks := scope.Hunks[file]
	if _, malformed := firstMalformed(hunks); malformed {
		return false
	}
	slices.SortFunc(ranges, func(a, b EffectiveRange) int { return a.Start - b.Start })
	for _, h := range hunks {
		// Adjacent ranges cover a hunk between them, so the walk goes on from
		// the end of one to the next.
		next := h.Start
		for _, r := range ranges {
			if r.Start <= next && next <= r.End {
				next = r.End + 1
			}
		}
		if next <= h.End {
			return false
		}
	}
	return true
}

// unseen is why a file no comparison named may have changed all the same. The
// trees hold what `git add -A` would stage, so a file git ignores is in none of
// them and an edit to it shows up in no diff.
func (p *carryPlanner) unseen(file string) string {
	_, ok, err := p.trees.Blob(p.in.Tree, file)
	if err != nil {
		return fmt.Sprintf("it could not be looked up in the tree this run measures: %v", err)
	}
	if !ok {
		return whyUntracked
	}
	return ""
}

// notRemeasured is CarryPlan.NotRemeasured for legs. A file that changed before
// the oldest carried result was measured is in none of the diffs looked at here.
//
// No planned file is ever one of them. One to measure is about to be, and one
// to carry has not changed since its own result: it can still show up in the diff
// of a file measured before it, when an earlier partial run took only the one.
func (p *carryPlanner) notRemeasured(legs []LegPlan) []string {
	planned := map[string]bool{}
	for _, leg := range legs {
		for _, m := range leg.Measure {
			planned[m.File] = true
		}
		for _, f := range leg.Carry {
			planned[f] = true
		}
	}
	missed := map[string]bool{}
	for _, ref := range p.since {
		for _, c := range p.diff(ref).changes {
			if !planned[c.Path] && !accountedFor(c.Path, legs) {
				missed[c.Path] = true
			}
		}
	}
	return sortedKeys(missed)
}

// accountedFor reports whether a rule weighed a change to path against the
// results it could affect. New tests that no file needed measuring for are
// accounted for: the carried results hold with them there.
func accountedFor(path string, legs []LegPlan) bool {
	for _, leg := range legs {
		in := mutation.ClassifyInput(leg.Tool, path)
		switch in.Kind {
		case mutation.InputFullTrigger:
			return true
		case mutation.InputTest, mutation.InputTestdata:
			files := slices.Clone(leg.Carry)
			for _, m := range leg.Measure {
				files = append(files, m.File)
			}
			for _, f := range files {
				if mutation.ClassifyInput(leg.Tool, f).Dir == in.Dir {
					return true
				}
			}
		}
	}
	return false
}

// sortedKeys is m's keys in order, nil when it has none. It stands in for
// slices.Sorted(maps.Keys(m)), which hands the library an iterator: a func value
// the exec-consent audit cannot trace.
func sortedKeys[V any](m map[string]V) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
