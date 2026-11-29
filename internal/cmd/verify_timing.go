package cmd

import (
	"strings"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationtiming"
)

// Recording what a gremlins run cost, so the next estimate on the same host
// has a rate to read. The attached path records when RunScoped returns; the
// detached path records when `verify results` has a run it will collect.
//
// Like the estimate, recording is advice and never a gate: a store that cannot
// be written — written by a newer dross, unreadable, in a read-only directory —
// is one `note:` line, and the run is collected exactly as it would have been.

// timedLeg is a leg that reports what each package cost in its latest run.
// *mutation.Gremlins keeps its timings in a field and is read directly; any
// other leg that measures per package answers through this method.
type timedLeg interface {
	PackageTimings() []mutation.PackageTiming
}

// legTimings is what a's latest run measured per package; nil for a leg that
// does not measure per package, or measured nothing.
func legTimings(a mutation.Adapter) []mutation.PackageTiming {
	switch v := a.(type) {
	case *mutation.Gremlins:
		return v.Timings
	case timedLeg:
		return v.PackageTimings()
	}
	return nil
}

// timingSamples turns one run's per-package timings into store samples, keyed
// by package. Mutants is the report's row count — every row gremlins wrote,
// before any scoring filter — because that is the work the elapsed time paid
// for, and the same unit the site count estimates.
func timingSamples(timings []mutation.PackageTiming, run string, at time.Time, workers int) map[string]mutationtiming.Sample {
	samples := make(map[string]mutationtiming.Sample, len(timings))
	for _, tm := range timings {
		samples[tm.Package] = mutationtiming.Sample{
			Run:        run,
			At:         at,
			ElapsedSec: tm.ElapsedSec,
			Mutants:    tm.Rows,
			Workers:    workers,
		}
	}
	return samples
}

// recordTimings writes samples under host, printing the store's refusal as
// one note. Nothing to record writes nothing: an empty run must not create
// the store, or prove its ignore, for no sample.
func recordTimings(repoDir, host string, samples map[string]mutationtiming.Sample) {
	if len(samples) == 0 {
		return
	}
	if note := mutationtiming.RecordPackages(repoDir, host, samples); note != "" {
		Printf("note: %s\n", strings.ReplaceAll(note, "\n", "; "))
	}
}

// recordAttachedTimings records an attached run's per-package timings, each
// leg under the host it ran on — read off the adapter, as the estimate is, so
// a run that fell back from an unreachable host is recorded as the local run
// it was. An attached run has no dispatch record, so it is given a run id of
// its own; the worker count is the one the leg's argv carried.
func recordAttachedTimings(repoDir string, adapters []mutation.Adapter) {
	now := time.Now()
	run := newRunID(now)
	for _, a := range adapters {
		workers := 0
		if w, ok := a.(workerCounter); ok {
			workers = w.EffectiveWorkers()
		}
		recordTimings(repoDir, timingHost(a), timingSamples(legTimings(a), run, now.UTC(), workers))
	}
}

// recordCollectedTimings records a collected detached run's timings. Host,
// run id and workers all come from the dispatch record, never from today's
// grant: the numbers were measured on the machine the record names, with the
// workers its argv carried, however the pool resolves now. Keyed by the
// record's run id, so collecting the same run twice records it once.
func recordCollectedTimings(repoDir string, rec localstore.DetachedRun, timings []mutation.PackageTiming) {
	recordTimings(repoDir, rec.Host, timingSamples(timings, rec.RunID, time.Now().UTC(), rec.Workers))
}
