package cmd

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/phase"
	"github.com/Rivil/dross/internal/treefp"
	"github.com/Rivil/dross/internal/verify"
)

// verifyReclassify registers `dross verify reclassify <phase>`.
//
// Draining an unclassified survivor (`survivor accept` / `survivor route`)
// changes nothing about the mutants — only which lifecycle state each one
// lands in. Re-measuring to pick that up costs a full mutation run, hours on
// the larger phases, to reproduce numbers that cannot have moved. Reclassify
// re-reads the last run's tests.json and runs only the classification half of
// the pipeline against today's acceptance and route records.
func verifyReclassify() *cobra.Command {
	return &cobra.Command{
		Use:   "reclassify <phase-id>",
		Short: "Re-run survivor lifecycle classification on the last run's tests.json against current acceptances and routes, without a mutation run",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			// First, before any I/O: the NOT COVERED split compiles a coverage
			// profile, which runs the repo's toolchain.
			if err := requireExecConsent(); err != nil {
				return err
			}
			root, err := FindRoot()
			if err != nil {
				return err
			}
			return reclassifyVerify(root, args[0])
		},
	}
}

// reclassifyVerify re-classifies a phase's last verify run in place.
//
// It refuses, writing nothing, when:
//   - there is no run (tests.json or verify.toml absent) — nothing to reclassify;
//   - the verdict is finalized — rewriting the skeleton would discard it;
//   - the work tree has moved since the run measured it, or the run recorded
//     no tree at all. Survivor keys resolve from work-tree lines, so a moved
//     tree would key survivors against text the run never mutated.
//
// What it writes is a skeleton built exactly as a fresh run builds one, with
// the judgement step's work carried forward: every criterion row already
// judged, and every finding the skeleton did not seed. The verdict goes back
// to pending — the survivor picture under it changed, so the old one is a
// judgement of a different file.
func reclassifyVerify(root, phaseID string) error {
	spec, err := phase.LoadSpec(filepath.Join(phase.Dir(root, phaseID), "spec.toml"))
	if err != nil {
		return fmt.Errorf("read spec: %w", err)
	}
	testsPath, verifyPath := verify.FilePaths(root, phaseID)
	t, err := verify.LoadTests(testsPath)
	if err != nil {
		return fmt.Errorf("read tests.json: %w", err)
	}
	old, err := verify.LoadVerify(verifyPath)
	if err != nil {
		return fmt.Errorf("read verify.toml: %w", err)
	}
	if t == nil || old == nil {
		return fmt.Errorf("%s has no verify run to reclassify — run `dross verify %s` first", phaseID, phaseID)
	}
	if old.Verify.Finalized {
		return fmt.Errorf("%s's verify is finalized (verdict %s) — reclassify rewrites the skeleton and would discard it; a new verdict needs `dross verify %s`",
			phaseID, old.Verify.Verdict, phaseID)
	}
	if err := refuseMovedTree(filepath.Dir(root), phaseID, t.MeasuredTree); err != nil {
		return err
	}

	ids := criterionIDs(spec)
	// The findings this run's skeleton seeded, rebuilt from the record as it
	// stands — before the reclassify changes it. Whatever verify.toml holds
	// beyond these, the judgement step wrote.
	seeded := map[string]bool{}
	for _, f := range verify.Skeleton(t, ids).Findings {
		seeded[f.Text] = true
	}

	clearLifecycle(t)
	lc, v, err := classifyAndSkeleton(root, phaseID, spec, t)
	if err != nil {
		return err
	}
	v.Criteria = carryJudgedCriteria(v.Criteria, old.Criteria)
	v.Summary.CriteriaCovered = old.Summary.CriteriaCovered
	v.Summary.CriteriaUncovered = old.Summary.CriteriaUncovered
	v.Findings = append(v.Findings, judgedFindings(old.Findings, seeded)...)
	if err := v.Save(verifyPath); err != nil {
		return err
	}

	Printf("reclassified %s against the current acceptances and routes — no mutation run; verdict reset to pending\n", phaseID)
	printLifecycleSummary(lc, v.Summary.UnclassifiedInScope)
	return nil
}

// refuseMovedTree refuses a reclassify whose work tree is not the one the run
// measured, naming what moved.
func refuseMovedTree(repoDir, phaseID, measured string) error {
	if measured == "" {
		return fmt.Errorf("%s's tests.json records no measured tree, so the work tree cannot be matched to the run — run `dross verify %s`", phaseID, phaseID)
	}
	now, err := measuredTreeFn(repoDir)
	if err != nil {
		return fmt.Errorf("could not take the work tree to compare with the run: %w", err)
	}
	if now.Tree == measured {
		return nil
	}
	msg := fmt.Sprintf("the work tree changed since %s's run measured it — survivor keys resolve from work-tree lines, so reclassifying would key them against text the run never mutated; run `dross verify %s`", phaseID, phaseID)
	if paths, derr := treefp.Diff(repoDir, measured, now.Tree); derr == nil && len(paths) > 0 {
		msg += "\n  changed: " + strings.Join(paths, "\n  changed: ")
	}
	return fmt.Errorf("%s", msg)
}

// clearLifecycle drops every survivor's resolved identity and state, so the
// reclassify starts from the measurement alone rather than from the
// classification it is replacing.
func clearLifecycle(t *verify.Tests) {
	for _, lr := range t.Languages {
		if lr.Mutation == nil {
			continue
		}
		for i := range lr.Mutation.Surviving {
			m := &lr.Mutation.Surviving[i]
			m.Key, m.Lifecycle, m.Note = "", "", ""
		}
	}
	for i := range t.OutOfScope {
		o := &t.OutOfScope[i]
		o.Key, o.Lifecycle, o.Note, o.Ambiguous = "", "", "", false
	}
}

// carryJudgedCriteria keeps each fresh row unless the old file already judged
// it (any status but the skeleton's "unknown"), in which case the judged row
// stands. Rows follow the spec: a criterion the spec no longer has is dropped.
func carryJudgedCriteria(fresh, old []verify.CriterionResult) []verify.CriterionResult {
	judged := map[string]verify.CriterionResult{}
	for _, c := range old {
		if c.Status != "" && c.Status != "unknown" {
			judged[c.ID] = c
		}
	}
	out := make([]verify.CriterionResult, 0, len(fresh))
	for _, c := range fresh {
		if j, ok := judged[c.ID]; ok {
			c = j
		}
		out = append(out, c)
	}
	return out
}

// judgedFindings returns the old findings the skeleton did not seed: the ones
// the judgement step wrote. Staleness findings are seeded outside Skeleton (by
// appendStalenessNotes, against the store as it was), so they are recognised
// by their fixed prefixes — the fresh skeleton re-states whichever still hold.
func judgedFindings(old []verify.Finding, seeded map[string]bool) []verify.Finding {
	var out []verify.Finding
	for _, f := range old {
		if seeded[f.Text] ||
			strings.HasPrefix(f.Text, "stale acceptance: ") ||
			strings.HasPrefix(f.Text, "acceptance could not be checked: ") {
			continue
		}
		out = append(out, f)
	}
	return out
}
