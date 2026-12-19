package cmd

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationcfg"
	"github.com/Rivil/dross/internal/mutationtiming"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// The pre-dispatch estimate for the gremlins leg: before a leg that can run
// for hours starts, verify prints what it is about to mutate — each package
// with the go/ast mutant sites of the files the leg will mutate there, a total —
// and how long that should take on the machine it runs on, with the basis of the
// figure stated beside it.
//
// The estimate is advice, never a gate. A package that will not parse, a
// timing history that cannot be read, a project config that may change the
// operator set: each is one `note:` line, and the leg dispatches exactly as it
// would have without the block.

// timingHostLocal is the host key for a leg that runs on this machine, both
// when its estimate is read and when its timings are recorded.
const timingHostLocal = "local"

// etaLegName is the leg the block describes, matched by name because that is
// how RunScoped groups files into legs.
const etaLegName = "gremlins"

// workerCounter is the leg's --workers value. *mutation.Gremlins answers it
// with the number its argv carries, so the estimate names the parallelism the
// run will actually use.
type workerCounter interface{ EffectiveWorkers() int }

// timingHost is the history key for the machine a leg runs on: its adapter's
// host, or local. Read off the adapter rather than the grant, so a run that
// fell back from an unreachable host is estimated, and later recorded, as the
// local run it is.
func timingHost(a mutation.Adapter) string {
	if h := verify.AdapterHost(a); h != "" {
		return h
	}
	return timingHostLocal
}

// gremlinsETA is a gremlins leg's estimate and the degradations met building
// it, one line each.
type gremlinsETA struct {
	Block mutationtiming.Block
	Notes []string
}

// buildGremlinsETA estimates the gremlins leg over files. ok is false when the
// run has no gremlins leg, or the leg has no Go package to mutate.
//
// The leg's files are picked out with mutation.Dispatch, as RunScoped does, and
// its packages derived as the run itself derives them, so the block names
// exactly the packages the leg will mutate. A leg held to its files is counted
// over those files alone. Any other is counted over each whole package,
// subpackages included, because that is what gremlins walks.
func buildGremlinsETA(repoDir string, files []string, adapters []mutation.Adapter) (gremlinsETA, bool) {
	var leg mutation.Adapter
	var legFiles []string
	for _, f := range files {
		if a := mutation.Dispatch(f, adapters); a != nil && a.Name() == etaLegName {
			leg = a
			legFiles = append(legFiles, f)
		}
	}
	if leg == nil {
		return gremlinsETA{}, false
	}

	var notes []string
	var sites []mutationtiming.PackageSites
	add := func(pkg string, c mutation.SiteCount, err error) {
		ps := mutationtiming.PackageSites{Package: pkg, Sites: c.Sites}
		if err != nil {
			// The package line says only that it is uncounted; the cause is
			// the note, so it is printed once.
			ps.Err = errUncounted
			notes = append(notes, err.Error()+" (still mutated; left out of the ETA)")
		}
		sites = append(sites, ps)
	}
	if legFileScoped(leg) {
		// A zero adapter derives the steps from the paths alone. It refuses only a
		// package that looks like a flag, and the leg then refuses it too.
		steps, _ := (&mutation.Gremlins{}).DetachSteps(legFiles)
		for _, s := range steps {
			if len(s.Files) == 0 {
				continue // nothing but tests: the leg has no step for it
			}
			c, err := mutation.CountFileSites(repoDir, s.Files)
			add(s.Package, c, err)
		}
	} else {
		for _, p := range mutation.GremlinsPackages(legFiles) {
			c, err := mutation.CountSites(repoDir, p)
			add(p, c, err)
		}
		if why := mutationcfg.WholePackagesWhy(repoDir); why != "" && len(sites) > 0 {
			notes = append(notes, "gremlins runs over whole packages, not only the phase's files: "+why)
		}
	}
	if len(sites) == 0 {
		return gremlinsETA{}, false
	}
	workers := 0
	if w, ok := leg.(workerCounter); ok {
		workers = w.EffectiveWorkers()
	}
	if n := mutation.SiteCountConfigNote(repoDir); n != "" {
		notes = append(notes, n)
	}
	history, cond := mutationtiming.Load(repoDir)
	if n := cond.Note(); n != "" {
		notes = append(notes, n)
	}
	return gremlinsETA{
		Block: mutationtiming.EstimateGremlins(timingHost(leg), workers, sites, history),
		Notes: notes,
	}, true
}

// legFileScoped reports whether the leg mutates only the files it is handed.
func legFileScoped(a mutation.Adapter) bool {
	switch v := a.(type) {
	case *mutation.Gremlins:
		return v.FileScoped
	case unresolvedGremlins:
		return v.fileScoped
	}
	return false
}

// errUncounted stands in a package line for a count that failed; the note
// beside the block carries the error itself.
var errUncounted = errors.New("see note")

// print writes the block under a header naming the leg's host and workers,
// verb saying what the leg is about to do ("will mutate").
func (e gremlinsETA) print(verb string) {
	workers := ""
	if e.Block.Workers > 0 {
		workers = fmt.Sprintf(" (%d workers)", e.Block.Workers)
	}
	Printf("gremlins %s on %s%s:\n", verb, e.Block.Host, workers)
	Printf("%s", e.Block.Render())
	for _, n := range e.Notes {
		Printf("note: %s\n", strings.ReplaceAll(n, "\n", "; "))
	}
}

// announceGremlinsETA prints the gremlins leg's block before it dispatches and
// returns the estimate, or nil when the run has no gremlins leg to estimate.
func announceGremlinsETA(repoDir string, files []string, adapters []mutation.Adapter) *gremlinsETA {
	e, ok := buildGremlinsETA(repoDir, files, adapters)
	if !ok {
		return nil
	}
	e.print("will mutate")
	return &e
}

// unresolvedGremlins stands in for the gremlins leg when its adapters could
// not be resolved: it picks out the leg's files as gremlins would, and nothing
// more. It wraps the adapter as the bare interface, so it carries no host (the
// block reads local) and no worker count (the header names none, and no
// worker mismatch is claimed against a number nobody resolved). fileScoped is
// known all the same: the project's own files decide it, not the resolution.
type unresolvedGremlins struct {
	mutation.Adapter
	fileScoped bool
}

// previewGremlinsETA is --skip-mutation's block: what the gremlins leg would
// mutate and how long it would take, printed and nothing dispatched.
//
// The skip run's own adapters are none at all, so the leg is resolved here a
// second time, as an unskipped run would resolve it, only to name the host and
// workers the estimate is for. Those adapters are read and dropped — never
// Run. A resolution that fails is one note and an estimate on local: a skip
// run has never needed a reachable host, and the block must not start to.
//
// The local stand-in is gremlins only when the project would run a gremlins
// leg at all. A project whose [mutation] adapters leave gremlins out gets the
// resolve note alone and no block: estimating a leg it never dispatches would
// be advice about nothing.
func previewGremlinsETA(proj *project.Project, root, phaseID string, wait remote.WaitPolicy, files []string) {
	repoDir := filepath.Dir(root)
	adapters, _, err := configuredAdaptersFn(proj, root, false, phaseID, wait)
	var resolveNote string
	if err != nil {
		if !runsGremlins(proj) {
			Printf("note: could not resolve the mutation adapters (%s)\n", strings.ReplaceAll(err.Error(), "\n", "; "))
			return
		}
		adapters = []mutation.Adapter{unresolvedGremlins{
			Adapter:    &mutation.Gremlins{ProjectRoot: repoDir},
			fileScoped: mutationcfg.WholePackagesWhy(repoDir) == "",
		}}
		resolveNote = fmt.Sprintf("could not resolve the mutation adapters (%v); estimated on %s", err, timingHostLocal)
	}
	e, ok := buildGremlinsETA(repoDir, files, adapters)
	if !ok {
		return
	}
	if resolveNote != "" {
		e.Notes = append([]string{resolveNote}, e.Notes...)
	}
	e.print("would mutate")
}

// runsGremlins reports whether the project's [mutation] adapters allowlist
// keeps the gremlins leg, by the one allowlist rule Configured itself applies.
func runsGremlins(proj *project.Project) bool {
	for _, name := range mutationcfg.Selected(proj) {
		if name == etaLegName {
			return true
		}
	}
	return false
}

// stamp copies the estimate printed at dispatch onto the run's record: the
// rounded minutes and the basis when an ETA was stated, otherwise the reason
// none was ("first run on helicon"). An ETA without a basis is never printed,
// so it is never recorded either.
func (e gremlinsETA) stamp(rec *localstore.DetachedRun) {
	b := e.Block
	rec.Workers = b.Workers
	if b.HasETA && b.Basis != "" {
		rec.ETAMinutes = b.ETAMinutes
		rec.ETABasis = b.Basis
		return
	}
	rec.ETABasis = b.NoETA
}

// The Stryker legs' lines. Stryker mutants cannot be counted before a run, so
// each leg gets a duration-only line instead of a block: the median of the
// wall times recorded for the same tool and project dir on the host it runs
// on (the locked stryker_legs decision), or "no ETA" when there are none.
// Recording is the other half: each leg that finished is one sample.

// strykerTools are the legs estimated by recorded wall time, matched by name
// because that is how RunScoped groups files into legs.
var strykerTools = map[string]bool{"stryker": true, "stryker-net": true}

// strykerLegDir is the project dir a Stryker-family leg runs in, repo-relative
// and slash-separated: its Workdir, or "." for the repo root and for an
// adapter that carries no Workdir at all.
func strykerLegDir(a mutation.Adapter) string {
	w := ""
	switch v := a.(type) {
	case *mutation.Stryker:
		w = v.Workdir
	case *mutation.StrykerNet:
		w = v.Workdir
	}
	return path.Clean(filepath.ToSlash(w))
}

// strykerLegKey is the leg's history key, "<tool>:<dir>". The tool is part of
// it, so a Stryker.NET leg and a Stryker leg in the same dir never read each
// other's wall times.
func strykerLegKey(a mutation.Adapter) string {
	return a.Name() + ":" + strykerLegDir(a)
}

// reusesReport reports whether the leg will parse a report already on disk
// rather than launch a run: its wall time is not a run's, so it is neither
// estimated nor recorded.
func reusesReport(a mutation.Adapter) bool {
	s, ok := a.(*mutation.Stryker)
	return ok && s.ReuseReport
}

// strykerLegs is every Stryker-family leg the run dispatches files to, picked
// out with mutation.Dispatch as RunScoped does, in the sorted-name order it
// runs them.
//
// A file the leg's adapter excludes from its path alone (a StaticExcluder:
// test files, comma paths) is dropped first, as RunScoped drops it before
// dispatch. A leg left with nothing is never launched, so it announces no ETA.
func strykerLegs(files []string, adapters []mutation.Adapter) []mutation.Adapter {
	byName := map[string]mutation.Adapter{}
	for _, f := range files {
		a := mutation.Dispatch(f, adapters)
		if a == nil || !strykerTools[a.Name()] {
			continue
		}
		if se, ok := a.(mutation.StaticExcluder); ok {
			if _, excluded := se.StaticExclusion(f); excluded {
				continue
			}
		}
		byName[a.Name()] = a
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	legs := make([]mutation.Adapter, len(names))
	for i, n := range names {
		legs[i] = byName[n]
	}
	return legs
}

// strykerETALine is one leg's line, labelled with its tool, dir and the host
// it runs on — read off the adapter, as the gremlins block's is.
func strykerETALine(a mutation.Adapter, h mutationtiming.History) string {
	if reusesReport(a) {
		return strykerLabel(a) + ": no ETA - reuses the report on disk, nothing is launched\n"
	}
	return mutationtiming.EstimateLeg(timingHost(a), strykerLegKey(a), h).Render(strykerLabel(a))
}

func strykerLabel(a mutation.Adapter) string {
	return fmt.Sprintf("%s (%s) on %s", a.Name(), strykerLegDir(a), timingHost(a))
}

// announceStrykerETAs prints one line per Stryker leg before the run
// dispatches. partial says, by tool, how much of a leg is measured when that is
// not all of it: such a leg gets no ETA, because the times recorded for it are a
// whole leg's. historyNoted says the gremlins block above already printed the
// store's condition note, so an unreadable history is noted once per run.
func announceStrykerETAs(repoDir string, files []string, adapters []mutation.Adapter, partial map[string]string, historyNoted bool) {
	legs := strykerLegs(files, adapters)
	if len(legs) == 0 {
		return
	}
	history, cond := mutationtiming.Load(repoDir)
	for _, a := range legs {
		if of := partial[a.Name()]; of != "" {
			Printf("%s: no ETA - re-measures %s, and the times on record are for a whole leg\n", strykerLabel(a), of)
			continue
		}
		Printf("%s", strykerETALine(a, history))
	}
	if n := cond.Note(); n != "" && !historyNoted {
		Printf("note: %s\n", strings.ReplaceAll(n, "\n", "; "))
	}
}

// recordStrykerLegs records each finished Stryker leg's wall time under the
// host it ran on and its "<tool>:<dir>" key. A leg that failed, reused a
// report, or could not time itself has no Wall worth keeping: a leg that
// measured nothing is not a leg time. An attached run has no dispatch record,
// so it is given a run id of its own.
func recordStrykerLegs(repoDir string, adapters []mutation.Adapter, t *verify.Tests) {
	byName := map[string]mutation.Adapter{}
	for _, a := range adapters {
		if strykerTools[a.Name()] {
			byName[a.Name()] = a
		}
	}
	now := time.Now()
	run := newRunID(now)
	for _, l := range t.Languages {
		a, ok := byName[l.Tool]
		if !ok || l.Wall <= 0 || l.Error != "" || reusesReport(a) {
			continue
		}
		s := mutationtiming.LegSample{Run: run, At: now.UTC(), WallSec: l.Wall.Seconds()}
		if note := mutationtiming.RecordLeg(repoDir, timingHost(a), strykerLegKey(a), s); note != "" {
			Printf("note: %s\n", strings.ReplaceAll(note, "\n", "; "))
		}
	}
}
