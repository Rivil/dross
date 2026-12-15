package cmd

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/state"
	"github.com/Rivil/dross/internal/verify"
)

// refuseVerifyInFlight is the locked verify_in_flight decision made
// mechanical for the two commands that start a new phase: `phase insert` and
// `phase create`. Both switch branch and move current_phase, and a verify run
// caught in between measures one phase and records its verdict under another —
// the 2026-09-22 incident, where nothing was even running: the current phase's
// verdict had simply never been finalized.
//
// In flight is any of three things, and every one found is named, so a repo
// with two runs outstanding learns both from one refusal:
//
//   - a detached run recorded for ANY phase. The record alone decides; the
//     host is never asked, so a refusal costs no ssh and an unreachable host
//     cannot read as "nothing running".
//   - a foreground `dross verify` holding its marker right now. The marker is
//     an OS lock, so a killed run clears itself (gatestate.HoldVerify).
//   - the current phase's verify.toml without `finalized`, whatever its
//     verdict and whatever the phase's status: a complete phase can still
//     carry an unrecorded verdict.
//
// It runs before either command writes anything, so a refusal leaves no
// commit, directory, branch, roadmap entry or state behind. The text names no
// verb, so insert and create refuse with the same words. There is no override:
// the way out is to collect, finalize or cancel (locked in_flight_override).
//
// A store it cannot read is a refusal too, naming the file: "could not tell"
// must never resolve to "nothing in flight", which is the incident again.
func refuseVerifyInFlight(root string) error {
	found, err := verifiesInFlight(root)
	if err != nil {
		return fmt.Errorf("refusing to start a new phase: cannot tell whether a verify run is in flight: %w", err)
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("refusing to start a new phase: a verify run is in flight, and starting a phase "+
		"switches branch and moves the current phase out from under it.\n\n  %s\n\n"+
		"Collect, finalize or cancel each one, then re-run.", strings.Join(found, "\n  "))
}

// verifiesInFlight lists one line per verify run in flight, detached records
// first in the order they were dispatched, then live foreground markers by
// phase, then the current phase's unfinalized verdict.
func verifiesInFlight(root string) ([]string, error) {
	repoDir := filepath.Dir(root)
	var found []string

	runs, err := localstore.ReadDetachedRuns(root, repoDir)
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		found = append(found, fmt.Sprintf(
			"%s: detached run %s on %s — collect it with `dross verify results %s`, or cancel it with `dross verify status --cancel %s`",
			r.Phase, r.RunID, r.Host, r.Phase, r.Phase))
	}

	held, err := gatestate.VerifyHolders(repoDir)
	if err != nil {
		return nil, err
	}
	for _, p := range held {
		found = append(found, fmt.Sprintf(
			"%s: `dross verify` is running in this repo now — wait or interrupt it", p))
	}

	line, err := unfinalizedVerdict(root)
	if err != nil {
		return nil, err
	}
	if line != "" {
		found = append(found, line)
	}
	return found, nil
}

// unfinalizedVerdict returns the line naming the current phase's verify.toml
// when it exists without `finalized`, or "" when there is no current phase, no
// verify.toml, or a finalized one. Only the current phase counts: an older
// phase's unfinalized verdict is not what a branch switch would strand.
func unfinalizedVerdict(root string) (string, error) {
	s, err := state.Load(filepath.Join(root, state.File))
	if err != nil {
		return "", err
	}
	if s.CurrentPhase == "" {
		return "", nil
	}
	_, verifyPath := verify.FilePaths(root, s.CurrentPhase)
	v, err := verify.LoadVerify(verifyPath)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", verifyPath, err)
	}
	if v == nil || v.Verify.Finalized {
		return "", nil
	}
	switch v.Verify.Verdict {
	case "pass", "partial", "fail":
		return fmt.Sprintf("%s: verify.toml (verdict %s) is not finalized — run `dross verify finalize %s`",
			s.CurrentPhase, v.Verify.Verdict, s.CurrentPhase), nil
	default:
		// pending, empty or unknown: finalize would refuse it as it stands,
		// so the line names the step that settles the verdict first.
		return fmt.Sprintf("%s: verify.toml (verdict %q) is not finalized — settle the verdict with /dross-verify, then run `dross verify finalize %s`",
			s.CurrentPhase, v.Verify.Verdict, s.CurrentPhase), nil
	}
}
