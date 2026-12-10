package cmd

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Rivil/dross/internal/verify"
)

// failedLeg is one mutation leg that errored, as either record of the run
// states it.
type failedLeg struct {
	language, tool, err string
}

// refuseFailedLegs refuses a pass verdict over a run in which any mutation leg
// failed, naming each leg and its error. A leg that died measured nothing, so
// a clean leg beside it says nothing about the files it was given.
//
// testsErr is what loading tests.json returned. It refuses too: tests.json is
// what catches a leg error dropped from verify.toml by hand, so one that is
// there and cannot be read leaves that question open. An absent file is no
// error, and verify.toml then answers alone.
//
// Like refuseOrphanedAcceptances it gates pass only, and ship and phase
// complete inherit it through their finalize auto-heal.
func refuseFailedLegs(phaseID string, v *verify.Verify, t *verify.Tests, testsPath string, testsErr error) error {
	var refusals []error
	if legs := failedLegs(v, t); len(legs) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "verdict=pass refused: %d mutation leg(s) failed, so nothing measured the files they were given — fix the failure and re-run `dross verify %s`, or record partial or fail:",
			len(legs), phaseID)
		for _, l := range legs {
			fmt.Fprintf(&b, "\n  %s (%s) — %s", l.language, l.tool, l.err)
		}
		refusals = append(refusals, errors.New(b.String()))
	}
	if testsErr != nil {
		refusals = append(refusals, fmt.Errorf("verdict=pass refused: %s could not be read, so whether every mutation leg finished is unknown — re-run `dross verify %s`: %w",
			testsPath, phaseID, testsErr))
	}
	return errors.Join(refusals...)
}

// failedLegs is the union of the leg errors verify.toml and tests.json record,
// each distinct failure once. tests.json counts only when it carries
// verify.toml's generated_at, the rule verify.ClassifyFreshness applies: one
// from another run says nothing about this verdict.
func failedLegs(v *verify.Verify, t *verify.Tests) []failedLeg {
	var legs []failedLeg
	seen := map[failedLeg]bool{}
	add := func(l failedLeg) {
		if l.err == "" || seen[l] {
			return
		}
		seen[l] = true
		legs = append(legs, l)
	}
	for _, l := range v.Summary.Legs {
		add(failedLeg{language: l.Language, tool: l.Tool, err: l.Error})
	}
	if t != nil && t.GeneratedAt.Equal(v.Verify.GeneratedAt) {
		for _, lr := range t.Languages {
			add(failedLeg{language: lr.Name, tool: lr.Tool, err: lr.Error})
		}
	}
	return legs
}
