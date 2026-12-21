package boardsync

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/deferred"
	"github.com/Rivil/dross/internal/phase"
	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/verify"
)

// Disposed reports whether a routed item has a disposition record on disk, and
// names the record when it does. It is the one rule backlog sync and reap close
// a routed mirror on (c-6): never on the destination finishing alone — a route
// can land on a phase that already shipped, or a target can be rescoped away
// from an item, and both left feastahead with 527 cards closed on no evidence
// (47a5c93).
//
// It reads disk only and takes no board client, so no verdict can come from a
// card's own state. Anything it cannot read is "not disposed": an unreadable
// record is not evidence.
//
// A routed survivor is disposed when survivors.toml accepts its key, or when the
// destination's own verify run measured its file and no longer lists it — the
// run finalized, its leg free of error, the file inside its scope and measured
// after the survivor was found, and the key in neither its survivors nor its
// out-of-scope list. Mutation runs are diff-scoped, so plain absence from a run
// that never mutated the file proves nothing. Nor does a result the run carried
// from before the find: what is compared is when the file was measured, not when
// the run was.
//
// Any other routed item is disposed when its destination is complete and one of
// that destination's criteria absorbed it (locked absorption_record).
func Disposed(root string, e deferred.Entry) (bool, string) {
	if e.Survivor != "" {
		return survivorDisposed(root, e)
	}
	return absorbedDisposed(root, e)
}

// survivorText is the text `dross survivor route` files a routed survivor with.
var survivorText = regexp.MustCompile(`^survivor (.+):(\d+) \(([^)]+)\)$`)

func survivorDisposed(root string, e deferred.Entry) (bool, string) {
	if store, err := survivor.Load(survivor.Path(root)); err == nil {
		if _, ok := store.Get(e.Survivor); ok {
			return true, fmt.Sprintf("%s accepts survivor %s", survivor.StoreFile, e.Survivor)
		}
	}
	if e.Target == "" {
		return false, ""
	}
	m := survivorText.FindStringSubmatch(e.Text)
	if m == nil {
		return false, ""
	}
	file, op := m[1], m[3]

	targetDir := phase.Dir(root, e.Target)
	run, err := verify.LoadTests(filepath.Join(targetDir, verify.TestsFile))
	if err != nil || run == nil {
		return false, ""
	}
	v, err := verify.LoadVerify(filepath.Join(targetDir, verify.VerifyFile))
	if err != nil || v == nil || !v.Verify.Finalized {
		return false, ""
	}
	if run.Scope == nil || !slices.Contains(run.Scope.Files, file) {
		return false, ""
	}
	leg, measuredAt := measuringLeg(run, file)
	if leg == nil {
		return false, ""
	}
	// The run that found the survivor: a measurement from before it cannot
	// speak for a survivor it never saw. With no such run on disk the order
	// cannot be shown, and what cannot be shown is not evidence.
	found, err := verify.LoadTests(filepath.Join(phase.Dir(root, e.Source), verify.TestsFile))
	if err != nil || found == nil || !measuredAt.After(findTime(found, file)) {
		return false, ""
	}
	for _, s := range leg.Mutation.Surviving {
		// A survivor whose identity did not resolve carries no key. One in
		// the same file under the same operator may be this very mutant, so
		// it counts as still surviving rather than as gone.
		if s.Key == e.Survivor || (s.Key == "" && s.File == file && s.Op == op) {
			return false, ""
		}
	}
	for _, s := range run.OutOfScope {
		if s.Key == e.Survivor {
			return false, ""
		}
	}
	return true, fmt.Sprintf("phases/%s/%s measured %s and no longer lists survivor %s", e.Target, verify.TestsFile, file, e.Survivor)
}

// measuringLeg is the leg of run that measured file, and when it did; nil when
// none did. A leg that failed, or that was handed the file and has no result for
// it, measured nothing.
//
// Only the run's own legs count. What it keeps in LastMeasured was not part of
// the run that was finalized.
func measuringLeg(run *verify.Tests, file string) (*verify.LanguageRun, time.Time) {
	for i := range run.Languages {
		l := &run.Languages[i]
		row, measured := l.FileResults[file]
		if !measured && !slices.Contains(l.Files, file) {
			continue
		}
		switch {
		case l.Error != "" || l.Mutation == nil:
			return nil, time.Time{}
		case l.FileResults == nil:
			// Recorded before there were per-file results: the whole leg is as
			// old as its run.
			return l, run.GeneratedAt
		case !measured || row.MeasuredAt.IsZero():
			// A row with no time was measured at some earlier moment nobody wrote
			// down, so it cannot be shown to follow the find.
			return nil, time.Time{}
		}
		return l, row.MeasuredAt
	}
	return nil, time.Time{}
}

// findTime is when the run that found a survivor in file measured it. Re-running
// that phase with the file carried, skipped or failed does not move it. Without
// a recorded time it is the run's own, which is never earlier than the
// measurement: an older leg, or a survivor found outside the phase's scope.
func findTime(found *verify.Tests, file string) time.Time {
	if prior, ok := verify.PriorResults(found)[file]; ok && !prior.Row.MeasuredAt.IsZero() {
		return prior.Row.MeasuredAt
	}
	return found.GeneratedAt
}

func absorbedDisposed(root string, e deferred.Entry) (bool, string) {
	if e.ID == "" || e.Target == "" || !changes.Complete(root, e.Target) {
		return false, ""
	}
	spec, err := phase.LoadSpec(filepath.Join(phase.Dir(root, e.Target), "spec.toml"))
	if err != nil {
		return false, ""
	}
	for _, c := range spec.Criteria {
		if slices.Contains(c.Deferred, e.ID) {
			return true, fmt.Sprintf("phases/%s/spec.toml criterion %s absorbed it", e.Target, c.ID)
		}
	}
	return false, ""
}
