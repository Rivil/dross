package survivor

import (
	"errors"
	"fmt"
	"os"

	"github.com/Rivil/dross/internal/pathfence"
)

// The reasons an acceptance can go stale: two structural ones, and one the
// recorded runs decide. All are statements about the subject, never about time:
// the locked no_acceptance_ttl decision rules out expiry by age, which would
// re-flood the backlog this milestone exists to drain, on a timer, with no new
// information.
const (
	// ReasonFileGone — the file the acceptance names no longer exists.
	ReasonFileGone = "file no longer exists"
	// ReasonTextGone — the file is still there, but the exact source text the
	// acceptance was recorded against is nowhere in it, so the mutant it
	// silenced can no longer be produced.
	ReasonTextGone = "mutant no longer produced"
	// ReasonSurvivorGone — the source text is still there and a recorded run
	// measured the file, but none reports a survivor with this key. The mutant
	// is killed now, or the adapter stopped emitting it.
	//
	// This is the case the other two structurally cannot see: they ask whether
	// the SOURCE still exists, and here it does. An acceptance in this state
	// could previously only be retired by hand-supplied key, which meant the
	// verb that exists to find stale entries could not find them.
	ReasonSurvivorGone = "survivor no longer reported"
)

// Stale is one acceptance whose subject is gone, with why.
type Stale struct {
	Acceptance
	Reason string
}

// IsStructural reports whether a staleness reason is a fact about the SOURCE —
// the file is gone, or the text is no longer a whole line of it — rather than
// about the recorded runs.
//
// The distinction is what makes a structural orphan safe to block on. The key
// hashes the whole normalized line text, so a text that is no longer a line can
// never produce that key again: no future run can resurrect the entry, and it
// suppresses nothing from the moment it goes stale. ReasonSurvivorGone is the
// opposite case — the source is intact and a later run can report the survivor
// again — so it is run-scoped and never structural.
func IsStructural(reason string) bool {
	return reason == ReasonFileGone || reason == ReasonTextGone
}

// StructuralOrphans is the one predicate verify and its finalize gate share:
// every acceptance whose file is gone or whose stored text is no whole
// normalized line of it, resolved against root.
//
// It deliberately takes no Recorded. Passing an empty one to
// StaleAcceptancesAgainst is what keeps a run-scoped "survivor no longer
// reported" from ever escalating into a blocking orphan; the IsStructural filter
// restates that contract here so the two callers cannot drift apart.
// Unverifiable entries (no text, an unreadable file) are not orphans: "could not
// look" is not "gone".
func StructuralOrphans(root string, s *Store) []Stale {
	var out []Stale
	for _, st := range StaleAcceptancesAgainst(root, s, Recorded{}).Stale {
		if IsStructural(st.Reason) {
			out = append(out, st)
		}
	}
	return out
}

// Unverifiable is an acceptance whose subject could not be checked — an
// unreadable file, or an entry carrying no recorded text. Deliberately separate
// from Stale: "I could not look" is not "it is gone", and collapsing the two
// would let a permissions blip retire live acceptances.
type Unverifiable struct {
	Acceptance
	Err error
}

// Report is a staleness pass's result.
type Report struct {
	Stale        []Stale
	Unverifiable []Unverifiable
	// Unmeasured is the acceptances nothing is known against: the source is
	// intact, and no recorded run measured the file or reported the survivor.
	// Kept apart from Stale because "nobody looked" is not "it is gone".
	Unmeasured []Acceptance
}

// Recorded is what the verify runs on disk have to say about survivors. The zero
// value is no run at all, and judges nothing.
type Recorded struct {
	// Observed is the survivor keys the runs report.
	Observed map[string]bool
	// Measured is the repo-relative files they hold a measurement of. A key
	// missing from Observed counts as gone only when its file is in here: a run
	// that never mutated the file would not have reported it either way.
	Measured map[string]bool
}

// AcceptanceFile contains an acceptance's recorded file under root. The path is
// read back out of survivors.toml, which is hand-editable, so an entry naming
// `../outside` must be refused rather than read: it is a path the store holds,
// not one this process checked when it wrote it.
func AcceptanceFile(root string, a Acceptance) (pathfence.Contained, error) {
	return pathfence.Contain(root, StoreFile+" acceptance file", a.File)
}

// StaleAcceptances reports which of the store's acceptances have lost their
// subject, resolving each entry's file relative to root.
//
// It is read-only and clock-free by design (c-5): staleness is detected
// structurally, and the store is never touched. An acceptance whose text merely
// moved to a different line is NOT stale — that is the whole point of a
// text-derived key, and reporting it would make every unrelated edit look like
// a retirement.
//
// The signature deliberately takes no clock, deadline or TTL. If one ever
// appears here, the no_acceptance_ttl lock has been broken.
func StaleAcceptances(root string, s *Store) Report {
	return StaleAcceptancesAgainst(root, s, Recorded{})
}

// StaleAcceptancesAgainst is StaleAcceptances plus the survivor-gone check.
//
// An acceptance with its source intact is orphaned when a recorded run measured
// its file and none reports its survivor. One whose file no run measured is in
// Unmeasured instead: retiring the store because nobody has run verify lately,
// or because runs cover only the files a phase touched, is the worst possible
// reading of "stale". Callers say so out loud rather than reporting a confident
// zero.
func StaleAcceptancesAgainst(root string, s *Store, rec Recorded) Report {
	var rep Report
	if s == nil {
		return rep
	}
	// Acceptances cluster per file (a shared category usually means a shared
	// file), so read each file at most once per pass.
	type cached struct {
		src []byte
		err error
	}
	files := map[string]cached{}

	for _, a := range s.Accepted {
		if a.Text == "" {
			rep.Unverifiable = append(rep.Unverifiable, Unverifiable{
				Acceptance: a,
				Err:        errors.New("acceptance records no source text — its subject cannot be located"),
			})
			continue
		}
		c, ok := files[a.File]
		if !ok {
			var src []byte
			path, err := AcceptanceFile(root, a)
			if err == nil {
				src, err = pathfence.ReadFile(path)
			}
			c = cached{src: src, err: err}
			files[a.File] = c
		}
		switch {
		case c.err == nil:
			if Occurrences(c.src, a.Text) == 0 {
				rep.Stale = append(rep.Stale, Stale{Acceptance: a, Reason: ReasonTextGone})
				continue
			}
			// The source is intact, so the two structural reasons above have
			// nothing to say. Only a run can answer whether the survivor is
			// still there.
			switch {
			case rec.Observed[a.Key]:
			case rec.Measured[a.File]:
				rep.Stale = append(rep.Stale, Stale{Acceptance: a, Reason: ReasonSurvivorGone})
			default:
				rep.Unmeasured = append(rep.Unmeasured, a)
			}
		case errors.Is(c.err, os.ErrNotExist):
			rep.Stale = append(rep.Stale, Stale{Acceptance: a, Reason: ReasonFileGone})
		default:
			rep.Unverifiable = append(rep.Unverifiable, Unverifiable{
				Acceptance: a,
				Err:        fmt.Errorf("read %s: %w", a.File, c.err),
			})
		}
	}
	return rep
}
