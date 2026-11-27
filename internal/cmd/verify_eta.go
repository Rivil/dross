package cmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationtiming"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// The pre-dispatch estimate for the gremlins leg: before a leg that can run
// for hours starts, verify prints what it is about to mutate — each package
// with its go/ast mutant-site count, a total — and how long that should take
// on the machine it runs on, with the basis of the figure stated beside it.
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
// The leg's files are picked out with mutation.Dispatch, as RunScoped does,
// and its packages derived by mutation.GremlinsPackages, as the run itself
// does — so the block names exactly the packages the leg will mutate.
func buildGremlinsETA(repoDir string, files []string, adapters []mutation.Adapter) (gremlinsETA, bool) {
	var leg mutation.Adapter
	var legFiles []string
	for _, f := range files {
		if a := mutation.Dispatch(f, adapters); a != nil && a.Name() == etaLegName {
			leg = a
			legFiles = append(legFiles, f)
		}
	}
	pkgs := mutation.GremlinsPackages(legFiles)
	if leg == nil || len(pkgs) == 0 {
		return gremlinsETA{}, false
	}
	workers := 0
	if w, ok := leg.(workerCounter); ok {
		workers = w.EffectiveWorkers()
	}

	var notes []string
	sites := make([]mutationtiming.PackageSites, 0, len(pkgs))
	for _, p := range pkgs {
		c, err := mutation.CountSites(repoDir, p)
		ps := mutationtiming.PackageSites{Package: p, Sites: c.Sites}
		if err != nil {
			// The package line says only that it is uncounted; the cause is
			// the note, so it is printed once.
			ps.Err = errUncounted
			notes = append(notes, err.Error()+" (still mutated; left out of the ETA)")
		}
		sites = append(sites, ps)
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
// worker mismatch is claimed against a number nobody resolved).
type unresolvedGremlins struct{ mutation.Adapter }

// previewGremlinsETA is --skip-mutation's block: what the gremlins leg would
// mutate and how long it would take, printed and nothing dispatched.
//
// The skip run's own adapters are none at all, so the leg is resolved here a
// second time, as an unskipped run would resolve it, only to name the host and
// workers the estimate is for. Those adapters are read and dropped — never
// Run. A resolution that fails is one note and an estimate on local: a skip
// run has never needed a reachable host, and the block must not start to.
func previewGremlinsETA(proj *project.Project, root, phaseID string, wait remote.WaitPolicy, files []string) {
	repoDir := filepath.Dir(root)
	adapters, _, err := configuredAdaptersFn(proj, root, false, phaseID, wait)
	var resolveNote string
	if err != nil {
		adapters = []mutation.Adapter{unresolvedGremlins{&mutation.Gremlins{ProjectRoot: repoDir}}}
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
