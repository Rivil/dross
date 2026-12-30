package cmd

import (
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/remote"
)

// resolveRemoteHost answers "which machine is the remote" for every surface
// that is not itself a run — doctor, `dross remote status`, `dross remote
// bootstrap`, `dross test lane install`.
//
// It is the ONLY answer (locked resolution_has_one_implementation). The
// scalar-only reader those four used to call is gone: four callers each doing
// their own resolution is how the divergence arose, and the failure is silent —
// the surfaces simply disagree, so doctor blesses a host the next run does not
// use. A second correct implementation is one refactor away from being a second
// wrong one.
//
// The scalar grant stays candidate zero inside localstore.ReadRemoteGrants, so
// a repo with only the old pair resolves exactly as it always did.
//
// It PROBES, which the scalar reader did not. That is the point: with a pool
// declared and the first host down, the machine the next run uses is not the
// one config names, and a surface that reported the config value would name a
// machine nothing is going to touch. tools is what the caller needs on the far
// side, asked as part of this same probe — nil when the caller only wants the
// host. also is asked in that same probe and changes nothing else: a host without
// one of them is still an answer, and the walk does not go on to look for it.
//
// The whole pool comes back beside the chosen target, because "the host" is no
// longer the whole answer for a caller that acts per lane: an install decides
// against the candidate that would actually run the lane, not against the first
// one that answered.
//
// A chosen target of nil means one of two different things, and callers must
// keep them apart: pool.Fallback reports a grant that exists and could not be
// reached, while a nil target with no fallback is simply no grant at all.
func resolveRemoteHost(root, repoDir string, tools []string, also ...string) (*remote.Target, remotePool, error) {
	targets, err := localstore.ReadRemoteGrants(root, repoDir)
	if err != nil {
		return nil, remotePool{}, err
	}
	pool, err := probeRemotePool(targets, tools, also...)
	if err != nil {
		// The failing candidate comes back so the caller can name the machine;
		// the walk bailed there rather than at the end.
		return pool.Failed, pool, err
	}
	if len(pool.Candidates) == 0 {
		return nil, pool, nil
	}
	return pool.Candidates[0].Target, pool, nil
}

// poolCandidate is one authorized host that ANSWERED a probe, and what it said.
//
// Ready is that host's own Readiness — its core count and which of the probed
// tools it lacks. A candidate that could not be reached is not one of these at
// all: it told us nothing about its toolchain, and an empty Missing must never
// be read as "it has everything".
type poolCandidate struct {
	Target *remote.Target
	Ready  remote.Readiness
}

// remotePool is what the single pre-sync probe learned about the whole pool.
//
// It exists because "which host does this run use" stopped being one question
// the moment lanes route by toolchain: a run with a `go` lane and a `pnpm` lane
// may legitimately need two answers. So the walk reports every reachable
// candidate's readiness rather than only the one it would have chosen, and the
// per-lane decision is made from this set (c-1).
type remotePool struct {
	// Candidates is every host that answered, in the order the user declared
	// them. Declared order is the preference: earlier is better, all else
	// equal.
	Candidates []poolCandidate
	// Notices is the narration for what the walk did — every skipped host, in
	// probe order. Data rather than stdout, because `dross test lane preview
	// --json` asks this exact question and must still emit a bare document; a
	// Printf here would put "remote: ..." on the first line of the payload.
	Notices []string
	// Fallback reports that NO candidate answered, so the run comes home. Why
	// is the last candidate's transport failure, which is the reason the caller
	// prints — a pool where nothing is reachable reads the same as a single
	// host that was not.
	Fallback bool
	Why      string
	// Unreached is every candidate that did not answer, with the reason, in
	// declared order.
	//
	// Notices renders these for a transcript; this keeps them addressable by
	// HOST, which a caller acting on the whole pool needs — `dross remote
	// bootstrap` reports per candidate, and "which machines could I not reach"
	// is not answerable from a list of sentences.
	Unreached []poolMiss
	// Failed is the candidate whose probe returned an answer that was a
	// failure, set only alongside a non-nil error. The walk bails there rather
	// than at the end, so a caller that wants to name the machine cannot
	// recover it from the slice.
	Failed *remote.Target
}

// poolMiss is one candidate that could not be reached, and why.
type poolMiss struct {
	Target *remote.Target
	Why    string
}

// probeRemotePool probes the authorized candidates for tools, in the order the
// user declared them, and prints NOTHING.
//
// The rule is the single-host rule, applied down a list: a candidate that
// cannot be REACHED is skipped, and anything else is that host's answer. A
// reachable machine missing its toolchain is deliberately NOT skipped — that is
// a fixable configuration hole, `dross remote bootstrap` exists to fix it in
// place, and dropping it would lose the one candidate a later lane may still be
// able to use.
//
// It walks PAST the first host that answers, because the first host answering
// is no longer the end of the question: a pool whose second machine alone has
// `pnpm` must report that machine, or the lane needing it comes home for a tool
// the pool actually holds. But it stops as soon as the answer is complete —
// once some reachable candidate covers every probed tool, a further round trip
// could not change any lane's destination, and a run that asks for nothing (the
// whole-suite case, tools nil) still costs exactly one probe as it always did.
//
// Every skip is still announced, by the caller. Two runs measured on different
// machines are not interchangeable evidence — different core counts, different
// toolchain versions — so a pool that quietly moved would make that invisible
// at exactly the moment it matters (locked routing_is_announced_never_silent).
//
// One probe per candidate, for the UNION of every matched lane's toolchain, and
// before the tree is pushed (locked one_probe_not_per_lane_probes). Probing per
// lane would multiply ssh round trips by the lane count on every gate run for
// information that is the same either way.
//
// also is asked with the tools and never counts towards that complete answer.
func probeRemotePool(targets []*remote.Target, tools []string, also ...string) (remotePool, error) {
	return walkRemotePool(targets, tools, also, true)
}

// probeEveryCandidate is the walk without the early stop: every granted host is
// probed, whether or not an earlier one already covers the tools.
//
// It is for callers acting on the POOL rather than choosing from it. `dross
// remote bootstrap` provisions every candidate, so a walk that stopped once one
// host held everything would leave the rest exactly as unprovisioned as before
// — and would report them as though they had been considered.
//
// The same function, one flag apart, deliberately: the skip rules, the
// remote-command abort and the fallback reason are all the same rules, and a
// second walk would drift on the first one either gained.
func probeEveryCandidate(targets []*remote.Target, tools []string) (remotePool, error) {
	return walkRemotePool(targets, tools, nil, false)
}

// walkRemotePool is the walk both entry points share. stopWhenCovered ends it
// as soon as some reachable candidate accounts for every one of tools. also is
// asked of each host in the same probe, but a host lacking one of those does not
// keep the walk going.
func walkRemotePool(targets []*remote.Target, tools, also []string, stopWhenCovered bool) (remotePool, error) {
	var pool remotePool
	if len(targets) == 0 {
		return pool, nil
	}
	// The tools no reachable candidate has accounted for yet. It starts as the
	// whole union and shrinks as hosts answer; empty means a further probe
	// cannot move a lane, so the walk is done.
	unmet := map[string]bool{}
	for _, tool := range tools {
		unmet[tool] = true
	}
	ask := tools
	if len(also) > 0 {
		ask = dedupeTools(append(append([]string{}, tools...), also...))
	}
	for _, t := range targets {
		pf, err := preflightRemote(*t, ask)
		if err != nil {
			// The host answered and the answer was a failure. Re-trying
			// elsewhere in the hope of a different one is how a real failure
			// gets laundered into a pass.
			pool.Failed = t
			return pool, err
		}
		if pf.Fallback {
			// Recorded per candidate rather than only at the end: "tried A,
			// using B" is the fact that makes two runs' numbers comparable or
			// not.
			pool.Notices = append(pool.Notices, pf.Why)
			pool.Unreached = append(pool.Unreached, poolMiss{Target: t, Why: pf.Why})
			pool.Fallback = true
			pool.Why = pf.Why
			continue
		}
		pool.Candidates = append(pool.Candidates, poolCandidate{Target: t, Ready: pf.Ready})
		for _, tool := range tools {
			if !containsTool(pf.Ready.Missing, tool) {
				delete(unmet, tool)
			}
		}
		if stopWhenCovered && len(unmet) == 0 {
			// Every probed tool is on some reachable candidate. Another round
			// trip cannot change where any lane lands.
			break
		}
	}
	if len(pool.Candidates) > 0 {
		// Something answered, so the run is not coming home. The last skip's
		// reason stays in Notices, where it reads as the skip it was rather
		// than as a whole-run fallback that did not happen.
		pool.Fallback = false
		pool.Why = ""
		return pool, nil
	}
	// Nothing answered. The final failure is the fallback reason the caller
	// prints, so it must not ALSO be narrated as a skip — a single unreachable
	// host would otherwise say the same thing twice.
	if n := len(pool.Notices); n > 0 {
		pool.Notices = pool.Notices[:n-1]
	}
	return pool, nil
}

// containsTool reports whether tool is in list. Linear on purpose: a lane's
// toolchain is two or three binaries, and a map here would cost more to build
// than the scan it replaces.
func containsTool(list []string, tool string) bool {
	for _, t := range list {
		if t == tool {
			return true
		}
	}
	return false
}

// pickRemoteTarget picks the host a run would use from the authorized
// candidates, and prints NOTHING.
//
// It is the whole-run view of the pool above: the first candidate that
// answered, in declared order. A run with no lanes — or one whose lanes all
// share the chosen host's toolchain — needs no more than this, and it is the
// host every non-lane surface reports.
//
// The announcements come back as data rather than going to stdout, because
// `dross test lane preview --json` has to be able to ask this exact question
// and still emit a bare document.
func pickRemoteTarget(targets []*remote.Target, tools []string) (*remote.Target, preflight, []string, error) {
	pool, err := probeRemotePool(targets, tools)
	if err != nil {
		return pool.Failed, preflight{}, pool.Notices, err
	}
	if len(pool.Candidates) == 0 {
		if pool.Fallback {
			return nil, preflight{Fallback: true, Why: pool.Why}, pool.Notices, nil
		}
		return nil, preflight{}, pool.Notices, nil
	}
	chosen := pool.Candidates[0]
	notices := pool.Notices
	if chosen.Target != targets[0] {
		// The swap must be visible, or two runs' numbers are silently
		// incomparable.
		notices = append(notices, "using "+chosen.Target.Host)
	}
	return chosen.Target, preflight{Ready: chosen.Ready}, notices, nil
}

// selectRemoteTarget is pickRemoteTarget with the announcements printed. It is
// what the RUN calls: a run's transcript is the only record of which machine
// produced its numbers, so the skips reach stdout in the order they happened.
//
// The whole POOL comes back beside the chosen target, not just that host's
// readiness: a run routes each lane across the candidates, so "which host did
// the run pick" is only the first line of the answer. Callers that want one
// host read the target and ignore the rest.
func selectRemoteTarget(targets []*remote.Target, tools []string) (*remote.Target, remotePool, error) {
	pool, err := probeRemotePool(targets, tools)
	for _, n := range pool.Notices {
		Printf("remote: %s\n", n)
	}
	if err != nil {
		return pool.Failed, pool, err
	}
	if len(pool.Candidates) == 0 {
		return nil, pool, nil
	}
	chosen := pool.Candidates[0]
	if chosen.Target != targets[0] {
		// The swap must be visible, or two runs' numbers are silently
		// incomparable.
		Printf("remote: using %s\n", chosen.Target.Host)
	}
	return chosen.Target, pool, nil
}
