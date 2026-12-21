package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationcfg"
	"github.com/Rivil/dross/internal/project"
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
	// prior is the earlier run's record, nil when nothing of it may be carried.
	prior *verify.Tests
}

// planMeasureRun works out the run in describes, which has everything but the
// earlier record and the adapters. It contacts no host and launches no tool.
func planMeasureRun(proj *project.Project, root, phaseID string, in verify.CarryInput, reuseReport bool) (*measureRun, error) {
	adapters, _, err := mutationcfg.Configured(proj, root, false, mutationcfg.Source{})
	if err != nil {
		return nil, err
	}
	in.Adapters = adapters
	prior, verdict, unreadable := loadEarlierRun(root, phaseID)
	in.Prior, in.Verdict = withKeptLegs(prior), verdict

	r := &measureRun{adapters: adapters, prior: verify.UsablePrior(prior, verdict)}
	r.plan = verify.PlanCarry(in, recordedTrees{dir: filepath.Dir(root)})
	if unreadable != "" && !in.Full {
		// A file that is there and cannot be read is planned for like one that is
		// missing, and that is not what to tell the user.
		r.remeasureAll("", unreadable)
	}
	if reuseReport {
		// The report on disk answers for the whole leg, whatever is recorded.
		r.remeasureAll("stryker", "--reuse-report was passed")
	}
	r.files = r.handed(in.Files)
	return r, nil
}

// loadEarlierRun reads the phase's record as it stands. One that cannot be read
// is a warning: the run goes on without it, and unreadable is the reason to give
// for measuring every file.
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

// remeasureAll has every file of tool's leg measured, or of every leg when tool
// is "", for the reason why.
func (r *measureRun) remeasureAll(tool, why string) {
	for i, leg := range r.plan.Legs {
		if tool != "" && leg.Tool != tool {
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
// edit, not a commit that widens the scope, not another verify of the phase.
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
	out := slices.Concat(p.Scope.Files, sortedMapKeys(p.Scope.Hunks), p.Files, p.Gone, p.Carry, p.NotRemeasured, sortedMapKeys(p.Sites))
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
			prior: p.Prior,
		},
	}, nil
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
