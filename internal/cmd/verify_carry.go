package cmd

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationcfg"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/treefp"
	"github.com/Rivil/dross/internal/verify"
)

// Re-verifying only what changed. verify.PlanCarry decides which files have to be
// measured and which keep the result an earlier run recorded, and
// verify.MergeCarried puts the two together. This file hands them what they work
// on, and says what was decided.

// measureRun is what one verify of a phase measures, and what it has from the
// runs before it.
type measureRun struct {
	plan verify.CarryPlan
	// adapters are the project's, built without asking for a host. They sort
	// files into legs, and are never run.
	adapters []mutation.Adapter
	// files is what the run is handed: the files to measure, and the ones it has
	// to record as skipped, which no adapter is launched for. Not among them are
	// the carried files, and the tests and fixtures, which would launch a tool
	// that has nothing to mutate.
	files []string
	// prior is the results the run may carry, nil when there are none: the earlier
	// run's record and what the phase's recorded detached run finished
	// (verify.CombinedPrior).
	prior *verify.Tests
	// reused is the carried files whose result the recorded run holds, and resumes
	// is whether one of them has it from there alone. Otherwise the run adds nothing
	// to the earlier record, and none of its results is counted on.
	reused  []string
	resumes bool
	// deadRuns is the Go files among them that no usable record has the result of,
	// so that only a run nobody collected vouches for it. Another tool's file is
	// never one: no detached run measures it, only passes on what a record had.
	deadRuns []string
	// recorded is that detached run, nil when it was not looked at or there is none.
	recorded *recordedRun
}

// recordedRun is the detached run that a verify found on record for its phase, and
// what can be done with it.
type recordedRun struct {
	salvagedRun
	rec localstore.DetachedRun
	// old and refusal are what a dispatch does about it: take its place, or not go
	// ahead. An attached verify has no use for either.
	old     *replacedRun
	refusal error
}

// readRecordedRun looks up the detached run phaseID has on record and reads what it
// finished. It is nil when there is none. A record that cannot be read is a warning,
// since a verify can do without it. A dispatch cannot, and refuses it later
// (requirePlannedRun).
//
// The host is asked for the run's state once, and that answer decides everything,
// whether a dispatch may replace the run included. full is --full, which uses no
// result, so then the state is read only when detach says that there is a dispatch
// to decide about.
func readRecordedRun(root, phaseID string, detach, full bool) *recordedRun {
	repoDir := filepath.Dir(root)
	rec, err := localstore.FindDetachedRun(root, repoDir, phaseID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not look for a detached run of %s to resume: %v\n", phaseID, err)
		return nil
	}
	if rec == nil {
		return nil
	}
	r := &recordedRun{rec: *rec}
	if full {
		r.reason = "--full was passed"
		if !detach {
			return r
		}
	}
	st, statusErr := detachStatus(remote.Target{Host: rec.Host, Workdir: rec.Workdir}, rec.RunDir)
	if statusErr == nil {
		// For the commands after this one. r.rec stays as it was found: that this
		// command saw the run over does not say so for a host it cannot reach.
		noteRunOver(root, *rec, st)
	}
	if !full {
		r.salvagedRun = salvageRun(repoDir, *rec, st, statusErr)
	}
	if !detach {
		return r
	}
	r.old, r.refusal = judgeReplace(*rec, st, statusErr)
	if r.refusal == nil && statusErr == nil && r.connectionLost {
		// The host is there and the run has more to give, perhaps hours of it. A
		// dispatch would replace the run without it.
		r.old = nil
		r.refusal = fmt.Errorf("the results of run %s could not be read: %s.\n"+
			"Nothing was dispatched, and the run is kept. Run `dross verify %s --detach` again to resume it, "+
			"or pass `--full` to measure every file without its results", rec.RunID, r.reason, phaseID)
	}
	return r
}

// results is the legs r's run left, none when there is no run.
func (r *recordedRun) results() []verify.LanguageRun {
	if r == nil {
		return nil
	}
	return r.legs
}

// replaces is the run that a dispatch takes the place of, nil when there is none,
// or the refusal of the dispatch.
func (r *recordedRun) replaces() (*replacedRun, error) {
	if r == nil {
		return nil, nil
	}
	return r.old, r.refusal
}

// planMeasureRun works out the run in describes, which has everything but the
// earlier record and the adapters. It contacts no host and launches no tool: what
// the phase's detached run finished is read before (readRecordedRun).
func planMeasureRun(proj *project.Project, root, phaseID string, in verify.CarryInput, reuseReport bool) (*measureRun, error) {
	adapters, _, err := mutationcfg.Configured(proj, root, false, mutationcfg.Source{})
	if err != nil {
		return nil, err
	}
	in.Adapters = adapters
	prior, verdict, unreadable := loadEarlierRun(root, phaseID)
	in.Prior, in.Verdict = withKeptLegs(prior), verdict

	// The one that plans the run is also the one its results are merged from.
	r := &measureRun{adapters: adapters, prior: verify.CombinedPrior(prior, verdict, in.Salvaged, in.Scope)}
	r.plan = verify.PlanCarry(in, recordedTrees{dir: filepath.Dir(root)})
	if unreadable != "" && !in.Full {
		// A file that is there and cannot be read is planned for like one that is
		// missing, and that is not what to tell the user.
		r.explainMissing(unreadable)
	}
	if reuseReport {
		// The report on disk answers for the whole leg, whatever is recorded.
		r.remeasureAll("stryker", "--reuse-report was passed")
	}
	r.files = r.handed(in.Files)
	r.noteReused(in)
	return r, nil
}

// noteReused fills in reused, resumes and deadRuns. Which result of a file stands
// was decided by verify.CombinedPrior, and is only read off here.
func (r *measureRun) noteReused(in verify.CarryInput) {
	held := verify.PriorResults(&verify.Tests{Languages: in.Salvaged})
	standing, recorded := verify.PriorResults(r.prior), verify.PriorResults(verify.UsablePrior(in.Prior, in.Verdict))
	for _, f := range r.carry() {
		h, ok := held[f]
		if !ok || !h.Row.MeasuredAt.Equal(standing[f].Row.MeasuredAt) {
			continue
		}
		r.reused = append(r.reused, f)
		// On equal times a usable record's stands, so a time of its own is what tells
		// a result that only the run has. An unusable record has none to stand.
		if was, ok := recorded[f]; !ok || !was.Row.MeasuredAt.Equal(standing[f].Row.MeasuredAt) {
			r.resumes = true
			if h.Leg.Tool == etaLegName {
				r.deadRuns = append(r.deadRuns, f)
			}
		}
	}
}

// loadEarlierRun reads the phase's record as it stands. One that cannot be read
// is a warning: the run goes on without it, and unreadable is the reason to give
// for measuring a file that has no other result.
func loadEarlierRun(root, phaseID string) (prior *verify.Tests, verdict *verify.Verify, unreadable string) {
	testsPath, verifyPath := verify.FilePaths(root, phaseID)
	failed := func(name string, err error) {
		unreadable = fmt.Sprintf("the earlier run's %s could not be read", name)
		fmt.Fprintf(os.Stderr, "warning: %s, so nothing is carried from it: %v\n", unreadable, err)
	}
	prior, err := verify.LoadTests(testsPath)
	if err != nil {
		failed(verify.TestsFile, err)
	}
	verdict, err = verify.LoadVerify(verifyPath)
	if err != nil {
		failed(verify.VerifyFile, err)
	}
	return prior, verdict, unreadable
}

// withKeptLegs is prior with the legs in last_measured beside its own, which go
// first. A run that measured nothing has only those. A tool's skip says itself
// which settings it was made under, and the planner reads them off a leg only for
// a record from before skips had them.
func withKeptLegs(prior *verify.Tests) *verify.Tests {
	if prior == nil {
		return nil
	}
	view := *prior
	view.Languages = append(slices.Clone(prior.Languages), prior.LastMeasured...)
	view.LastMeasured = nil
	return &view
}

// explainMissing gives why as the reason for each file that is measured and has no
// result in prior.
func (r *measureRun) explainMissing(why string) {
	have := verify.PriorResults(r.prior)
	for _, leg := range r.plan.Legs {
		for i, m := range leg.Measure {
			if _, ok := have[m.File]; !ok {
				leg.Measure[i].Why = why
			}
		}
	}
}

// remeasureAll has every file of tool's leg measured, for the reason why.
func (r *measureRun) remeasureAll(tool, why string) {
	for i, leg := range r.plan.Legs {
		if leg.Tool != tool {
			continue
		}
		files := slices.Clone(leg.Carry)
		for _, m := range leg.Measure {
			files = append(files, m.File)
		}
		slices.Sort(files)
		r.plan.Legs[i] = verify.LegPlan{Tool: leg.Tool}
		for _, f := range files {
			r.plan.Legs[i].Measure = append(r.plan.Legs[i].Measure, verify.PlannedFile{File: f, Why: why})
		}
	}
	if len(r.carry()) == 0 {
		// It lists what the carried results do not account for.
		r.plan.NotRemeasured = nil
	}
}

// handed is measureRun.files out of candidates, in their order.
func (r *measureRun) handed(candidates []string) []string {
	measure := map[string]bool{}
	for _, f := range r.measure() {
		measure[f] = true
	}
	var out []string
	for _, f := range candidates {
		if measure[f] || r.skippedByPath(f) {
			out = append(out, f)
		}
	}
	return out
}

// skippedByPath reports whether a run records file as skipped without launching
// anything: no adapter takes it, or its adapter rules it out from the path.
func (r *measureRun) skippedByPath(file string) bool {
	a := mutation.Dispatch(file, r.adapters)
	if a == nil {
		return true
	}
	se, ok := a.(mutation.StaticExcluder)
	if !ok {
		return false
	}
	_, excluded := se.StaticExclusion(file)
	return excluded
}

// measure is the files to measure, leg by leg.
func (r *measureRun) measure() []string {
	var out []string
	for _, leg := range r.plan.Legs {
		for _, m := range leg.Measure {
			out = append(out, m.File)
		}
	}
	return out
}

// carry is the files that keep an earlier result, leg by leg.
func (r *measureRun) carry() []string {
	var out []string
	for _, leg := range r.plan.Legs {
		out = append(out, leg.Carry...)
	}
	return out
}

// print says what the run measures and why, and what it does not measure.
func (r *measureRun) print() {
	r.printRecorded()
	Printf("verify: re-measuring %d file(s), carrying %d\n", len(r.measure()), len(r.carry()))
	var reasons []string
	files := map[string][]string{}
	for _, leg := range r.plan.Legs {
		for _, m := range leg.Measure {
			if files[m.Why] == nil {
				reasons = append(reasons, m.Why)
			}
			files[m.Why] = append(files[m.Why], m.File)
		}
	}
	for _, why := range reasons {
		Printf("  re-measuring %s: %s\n", cappedNames(files[why]), why)
	}
	if missed := r.plan.NotRemeasured; len(missed) > 0 {
		Printf("  changed, but not re-measured: %s\n", cappedNames(missed))
	}
}

// printRecorded says that the phase's detached run is resumed, or why it is not.
// Resuming one that gave no result of its own, only what it was told to reuse,
// takes both.
func (r *measureRun) printRecorded() {
	if r.recorded == nil {
		return
	}
	run, reason := r.recorded.rec, r.recorded.reason
	if !r.resumes {
		if reason == "" {
			reason = "no result of the files it finished can be carried, or each has one as new on record"
		}
		Printf("verify: not resuming run %s: %s\n", run.RunID, reason)
		return
	}
	Printf("verify: resuming run %s on %s: reusing %d file(s), measuring %d\n", run.RunID, run.Host, len(r.reused), len(r.measure()))
	if reason != "" {
		Printf("  %s\n", reason)
	}
}

// cappedNames lists names, or the first scopeFileListCap of them and a count.
func cappedNames(names []string) string {
	if len(names) <= scopeFileListCap {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s (+%d more)", strings.Join(names[:scopeFileListCap], ", "), len(names)-scopeFileListCap)
}

// partialLegs is "N of M files" for each tool whose leg measures N and carries
// the rest.
func (r *measureRun) partialLegs() map[string]string {
	out := map[string]string{}
	for _, leg := range r.plan.Legs {
		if n, m := len(leg.Measure), len(leg.Carry); n > 0 && m > 0 {
			out[leg.Tool] = fmt.Sprintf("%d of %d files", n, n+m)
		}
	}
	return out
}

// recordTimings records what the run cost, for the next estimate. What a part of
// a leg took says nothing about the whole: a Stryker leg that carried a file
// records no time, and a gremlins package that did records no rate.
func (r *measureRun) recordTimings(repoDir string, adapters []mutation.Adapter, t *verify.Tests) {
	partial := r.partialLegs()
	var whole []mutation.Adapter
	for _, a := range adapters {
		if g, ok := a.(*mutation.Gremlins); ok {
			g.Timings = wholePackageTimings(g.Timings, r.carry())
		}
		if partial[a.Name()] == "" {
			whole = append(whole, a)
		}
	}
	recordAttachedTimings(repoDir, adapters)
	recordStrykerLegs(repoDir, whole, t)
}

// wholePackageTimings is timings without the packages a file in carried is in.
func wholePackageTimings(timings []mutation.PackageTiming, carried []string) []mutation.PackageTiming {
	part := map[string]bool{}
	for _, p := range mutation.GremlinsPackages(carried) {
		part[p] = true
	}
	return slices.DeleteFunc(slices.Clone(timings), func(tm mutation.PackageTiming) bool { return part[tm.Package] })
}

// merge is the record of the run: t with the carried results added, and beside
// them the last results of the files that have none now.
func (r *measureRun) merge(t *verify.Tests, scope *verify.Scope) *verify.Tests {
	out := verify.MergeCarried(t, r.prior, r.carry(), scope)
	out.NotRemeasured = r.plan.NotRemeasured
	verify.KeepLastMeasured(out, r.prior, scope)
	return out
}

// measuredOn is the provenance of t, the merged record: where the adapters that
// ran measured, and then every machine a carried result came from. ran is nil
// when nothing was launched.
func (r *measureRun) measuredOn(ran []mutation.Adapter, tuning mutationTuning, t *verify.Tests) string {
	var hosts []string
	fellBack := tuning.FellBackFrom != ""
	if fellBack {
		hosts = []string{measuredOnOf(ran, tuning)}
	} else {
		for _, a := range ran {
			hosts = append(hosts, verify.AdapterHost(a))
		}
	}
	carried := map[string]string{}
	earlier := verify.PriorResults(r.prior)
	for _, leg := range t.Languages {
		for f, row := range leg.FileResults {
			if row.Carried {
				carried[f] = earlier[f].MeasuredOn()
			}
		}
	}
	for _, f := range sortedMapKeys(carried) {
		// Several, for a row that names no host in a leg that was joined before.
		for _, h := range strings.Split(carried[f], ", ") {
			// A fallback's entry names this machine already.
			if fellBack && verify.MeasuredOnHost(h) == verify.MeasuredLocally() {
				continue
			}
			hosts = append(hosts, h)
		}
	}
	return verify.MeasuredAcross(hosts)
}

// refuseOtherLegs refuses to detach a run that has files for any tool but
// gremlins to measure. Only that one can be started on a host and left, and a run
// collected without the others would pass for the whole phase. Files that are
// carried are no reason to refuse, whatever measured them.
func (r *measureRun) refuseOtherLegs(phaseID string) error {
	var legs []string
	for _, leg := range r.plan.Legs {
		if leg.Tool == etaLegName || len(leg.Measure) == 0 {
			continue
		}
		var files []string
		for _, m := range leg.Measure {
			files = append(files, m.File)
		}
		legs = append(legs, fmt.Sprintf("the %s leg has to measure %s", leg.Tool, cappedNames(files)))
	}
	if len(legs) == 0 {
		return nil
	}
	return fmt.Errorf("--detach runs the gremlins (Go) leg only, and %s.\n"+
		"Run `dross verify %s` without --detach: once those files are measured, a later --detach carries them while they are unchanged",
		strings.Join(legs, "; "), phaseID)
}

// detachPlan is what a detached run measures and what it keeps from earlier
// runs, as its dispatch record holds it. The collect takes all of it from here,
// so nothing that moves in between can change what the run's record says: not an
// edit, not a commit that widens the scope, not another verify of the phase. The
// one exception is a file in Reused (measureRun.takeNewer).
type detachPlan struct {
	Scope *verify.Scope `json:"scope"`
	// Files is what was dispatched.
	Files []string `json:"files"`
	// Skipped is the files the run left out because of what they are.
	Skipped []verify.SkippedFile `json:"skipped,omitempty"`
	// Gone is the in-scope files that were deleted by then.
	Gone []string `json:"gone,omitempty"`
	// Prior is the earlier record, as keptPrior cuts it down.
	Prior *verify.Tests `json:"prior,omitempty"`
	// Carry and NotRemeasured are the run's verify.CarryPlan, legs put together.
	Carry         []string `json:"carry,omitempty"`
	NotRemeasured []string `json:"not_remeasured,omitempty"`
	// Reused is the files in Carry whose result is from a run that died or failed
	// (measureRun.deadRuns). The phase's record never had it, so a verify made
	// while this run is out can put a newer one there.
	Reused []string `json:"reused,omitempty"`
	// Settings is verify.SettingsFingerprints.
	Settings map[string]string `json:"settings,omitempty"`
	// Sites is how many mutants each of Files could have. It is what tells a file
	// with nothing to mutate from one the run missed, and the file may have been
	// edited or deleted by the collect. One that could not be counted is left out.
	Sites map[string]int `json:"sites"`
}

// detachPlan is r as the record of its dispatch keeps it.
func (r *measureRun) detachPlan(repoDir, phaseID string, with dispatchedWith) (*detachPlan, error) {
	p := &detachPlan{
		Scope:         with.scope,
		Files:         r.measure(),
		Gone:          with.gone,
		Prior:         keptPrior(r.prior),
		Carry:         r.carry(),
		NotRemeasured: r.plan.NotRemeasured,
		Reused:        r.deadRuns,
		Settings:      with.settings,
		Sites:         map[string]int{},
	}
	var skipped []string
	for _, f := range r.files {
		if r.skippedByPath(f) {
			skipped = append(skipped, f)
		}
	}
	// An attached run records these on its way to the tools. With nothing else
	// handed over it reaches none.
	t, err := verify.RunMeasured(phaseID, skipped, r.adapters, with.scope, verify.Origin{})
	if err != nil {
		return nil, err
	}
	p.Skipped = t.Skipped
	for _, f := range p.Files {
		c, err := mutation.CountFileSites(repoDir, []string{f})
		if err != nil {
			// Dropped on purpose, and not printed: the count is only needed if
			// the run gives this file no result. The collect then lists it as not
			// measured because it is missing here, and never takes it for a file
			// with nothing to mutate.
			continue
		}
		p.Sites[f] = c.Sites
	}
	// A path the collect would refuse is refused before the run is paid for.
	if err := p.check(repoDir); err != nil {
		return nil, fmt.Errorf("the plan for this run can't be recorded: %w", err)
	}
	return p, nil
}

// keptPrior is prior with what a collect has no use for left out, to keep
// local.toml small: the failed legs, the survivors outside the phase, and the
// note on each survivor. A survivor that ends up in a leg gets a new note.
func keptPrior(prior *verify.Tests) *verify.Tests {
	if prior == nil {
		return nil
	}
	legs := func(in []verify.LanguageRun) []verify.LanguageRun {
		var out []verify.LanguageRun
		for _, leg := range in {
			if leg.Error != "" || leg.Mutation == nil {
				continue
			}
			rep := *leg.Mutation
			rep.Surviving = slices.Clone(rep.Surviving)
			for i := range rep.Surviving {
				rep.Surviving[i].Note = ""
			}
			leg.Mutation = &rep
			out = append(out, leg)
		}
		return out
	}
	kept := *prior
	kept.Languages, kept.LastMeasured = legs(prior.Languages), legs(prior.LastMeasured)
	kept.OutOfScope, kept.Scope, kept.NotRemeasured = nil, nil, nil
	return &kept
}

// openDetachPlan reads the plan in rec back. It refuses one that cannot be
// trusted to say what the run was for, and a base override that is not the base
// the run was dispatched with. It opens nothing a path in the plan names.
func openDetachPlan(repoDir string, rec localstore.DetachedRun, baseOverride string) (*detachPlan, error) {
	p := &detachPlan{}
	err := rec.ReadPlan(p)
	if err == nil {
		err = p.check(repoDir)
	}
	if err != nil {
		return nil, fmt.Errorf("the plan recorded for run %s can't be used: %w.\n"+
			"Nothing was collected, and the run is kept. Give it up with `dross verify status --cancel %s`, and dispatch again",
			rec.RunID, err, rec.Phase)
	}
	// Not in the encoded form, where it would name a directory of one machine.
	p.Scope.Root = repoDir
	if p.Sites == nil {
		// Nil would have the files counted as they are now.
		p.Sites = map[string]int{}
	}
	if strings.TrimSpace(baseOverride) == "" {
		return p, nil
	}
	base, _, err := resolveScopeBase(repoDir, scopeBase{Override: baseOverride})
	if err != nil {
		return nil, err
	}
	if base != p.Scope.Base {
		was := "with no base"
		if p.Scope.Base != "" {
			was = "from " + short(p.Scope.Base)
		}
		return nil, fmt.Errorf("--base %s is %s, but run %s was dispatched %s, and that is the base its results are for.\n"+
			"Collect it without --base", baseOverride, short(base), rec.RunID, was)
	}
	return p, nil
}

// check refuses a plan that does not say what was dispatched, or that names a
// path outside repoDir.
func (p *detachPlan) check(repoDir string) error {
	switch {
	case p.Scope == nil || len(p.Scope.Files) == 0:
		return errors.New("it has no scope")
	case len(p.Files) == 0:
		return errors.New("it names no file that was dispatched")
	case len(p.Carry) > 0 && p.Prior == nil:
		return errors.New("it carries files and holds no earlier results")
	}
	for _, f := range p.paths() {
		if _, ok := verify.NormalizePath(repoDir, f); !ok {
			return fmt.Errorf("it names %q, which is not a path inside the repo", f)
		}
	}
	for _, f := range p.Reused {
		if !slices.Contains(p.Carry, f) {
			return fmt.Errorf("it reuses %q, which it does not carry", f)
		}
	}
	// These two are held to more, since the collect works on them: the files that
	// were dispatched name the reports to fetch and read.
	_, err := repoPaths(repoDir, slices.Concat(p.Files, p.Carry))
	return err
}

// repoPaths is files, each one through the containment check.
func repoPaths(repoDir string, files []string) ([]string, error) {
	contained, err := containScope(repoDir, &verify.Scope{Files: files})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range contained {
		out = append(out, c.Rel())
	}
	return out, nil
}

// paths is every path in p.
func (p *detachPlan) paths() []string {
	out := slices.Concat(p.Scope.Files, sortedMapKeys(p.Scope.Hunks), p.Files, p.Gone, p.Carry, p.NotRemeasured, p.Reused, sortedMapKeys(p.Sites))
	skips := p.Skipped
	if p.Prior != nil {
		skips = slices.Concat(skips, p.Prior.Skipped)
		for _, leg := range slices.Concat(p.Prior.Languages, p.Prior.LastMeasured) {
			out = slices.Concat(out, leg.Files, sortedMapKeys(leg.FileResults), sortedMapKeys(leg.Ranges), sortedMapKeys(leg.WholeFile))
			if leg.Mutation != nil {
				for _, m := range leg.Mutation.Surviving {
					out = append(out, m.File)
				}
			}
		}
	}
	for _, s := range skips {
		out = append(out, s.File)
	}
	return out
}

// collection is the collection of the run p was made for. Nothing in it is read
// from the project or the phase as they are now.
func (p *detachPlan) collection(repoDir string) (*collection, error) {
	files, err := repoPaths(repoDir, p.Files)
	if err != nil {
		return nil, err
	}
	carry, err := repoPaths(repoDir, p.Carry)
	if err != nil {
		return nil, err
	}
	reused, err := repoPaths(repoDir, p.Reused)
	if err != nil {
		return nil, err
	}
	return &collection{
		// KeepUncovered as every leg a project configures has it.
		g:        &mutation.Gremlins{ProjectRoot: repoDir, KeepUncovered: true, PredictedSites: p.Sites},
		scope:    p.Scope,
		files:    files,
		gone:     p.Gone,
		skipped:  p.Skipped,
		settings: p.Settings,
		run: &measureRun{
			plan: verify.CarryPlan{
				// Which tool measured a carried file is in the earlier results.
				Legs:          []verify.LegPlan{{Carry: carry}},
				NotRemeasured: p.NotRemeasured,
			},
			prior:    p.Prior,
			deadRuns: reused,
		},
	}, nil
}

// takeNewer readies r, a detached run's, for its collect: in prior, each file in
// deadRuns gives way to a newer result the phase's record holds by now.
// verify.CombinedPrior decides which one is newer. Without such files the phase's
// record is not even read.
//
// It returns the files that are left with no result: the record has a newer one, but
// cannot be used. The older one must not take its place, so they have to be recorded
// as not measured.
func (r *measureRun) takeNewer(root, phaseID string, scope *verify.Scope) (lost []string) {
	if len(r.deadRuns) == 0 {
		return nil
	}
	// Into an empty record, which leaves the results of these files alone.
	only := func(from *verify.Tests) *verify.Tests {
		return verify.MergeCarried(&verify.Tests{}, from, r.deadRuns, scope)
	}
	reused := only(r.prior)
	recorded, verdict, _ := loadEarlierRun(root, phaseID)
	standing := only(verify.CombinedPrior(recorded, verdict, reused.Languages, scope))

	had, has := verify.MeasuredFiles(reused), verify.MeasuredFiles(standing)
	for _, f := range r.deadRuns {
		if had[f] && !has[f] {
			lost = append(lost, f)
		}
	}
	prior := *r.prior
	prior.Languages = slices.Concat(withoutRows(r.prior.Languages, r.deadRuns), standing.Languages)
	prior.LastMeasured = withoutRows(r.prior.LastMeasured, r.deadRuns)
	r.prior = &prior
	return lost
}

// collectedSource reads the files behind t, the record of a detached run with the
// earlier results merged in: from the tree the run measured, except that a file in
// deadRuns is read from the tree its own result is from. That one can be newer than
// the run's, and line numbers mean something only in the tree they were taken from.
func (r *measureRun) collectedSource(repoDir string, t *verify.Tests) *measuredSource {
	src := openMeasuredSource(repoDir, treefp.Measured{Commit: t.MeasuredCommit, Tree: t.MeasuredTree})
	results := verify.PriorResults(t)
	for _, f := range r.deadRuns {
		row := results[f].Row
		if row.Survived+row.NotCovered == 0 || row.Tree == t.MeasuredTree {
			continue // no line of it is looked up, or it is the same tree
		}
		own := openMeasuredSource(repoDir, treefp.Measured{Commit: row.Commit, Tree: row.Tree})
		// An error is kept with the file, for whoever looks it up.
		_, _ = own.Read(f)
		for name, read := range own.files {
			src.files[name] = read
		}
	}
	return src
}

// withoutRows is legs with no result for files. The row is what makes a file's
// result count, so the rest of what a leg says of it may stay.
func withoutRows(legs []verify.LanguageRun, files []string) []verify.LanguageRun {
	out := slices.Clone(legs)
	for i := range out {
		out[i].FileResults = maps.Clone(out[i].FileResults)
		for _, f := range files {
			delete(out[i].FileResults, f)
		}
	}
	return out
}

// recordedTrees reads the trees earlier runs recorded in one repository, for
// verify.PlanCarry.
type recordedTrees struct{ dir string }

func (t recordedTrees) Ensure(tree, commit string) (bool, error) {
	return treefp.Ensure(t.dir, tree, commit)
}

func (t recordedTrees) Changed(from, to string) ([]treefp.PathChange, error) {
	return treefp.Changed(t.dir, from, to)
}

func (t recordedTrees) Blob(tree, file string) ([]byte, bool, error) {
	return treefp.Blob(t.dir, tree, file)
}
