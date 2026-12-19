package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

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
// first. A run that measured nothing has only those, and the planner reads the
// settings a tool's skip was made under off a leg of the run itself.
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
	partPackage := map[string]bool{}
	for _, leg := range r.plan.Legs {
		if leg.Tool == etaLegName {
			for _, p := range mutation.GremlinsPackages(leg.Carry) {
				partPackage[p] = true
			}
		}
	}
	partial := r.partialLegs()
	var whole []mutation.Adapter
	for _, a := range adapters {
		if g, ok := a.(*mutation.Gremlins); ok {
			g.Timings = slices.DeleteFunc(slices.Clone(g.Timings), func(tm mutation.PackageTiming) bool { return partPackage[tm.Package] })
		}
		if partial[a.Name()] == "" {
			whole = append(whole, a)
		}
	}
	recordAttachedTimings(repoDir, adapters)
	recordStrykerLegs(repoDir, whole, t)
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
				carried[f] = earlier[f].Leg.MeasuredOn
			}
		}
	}
	for _, f := range sortedMapKeys(carried) {
		// A leg that was joined before names several.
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
