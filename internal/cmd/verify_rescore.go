package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/verify"
)

// verifyRescore registers `dross verify rescore <phase>`: the accepts and
// routes made since a run, applied to what that run recorded. Without it the
// only way to pick them up is to measure the whole phase again.
//
// It asks for no exec consent because it runs none of the repo's code: it reads
// the two records, the stores and the source, and fingerprints the tree.
func verifyRescore() *cobra.Command {
	return &cobra.Command{
		Use:   "rescore <phase-id>",
		Short: "Re-apply current accepts and routes to the recorded run, without running a mutation tool",
		Long: "Reads the phase's tests.json and verify.toml, applies the acceptances and routes as " +
			"they stand now, and updates the survivor counts and findings in both files. No mutation " +
			"tool runs; criteria, notes and hand-written findings stay as written.\n\n" +
			"When a count moved the verdict goes back to pending and has to be finalized again. When " +
			"none did, nothing is written. It refuses when the code changed since the run, or when " +
			"the recorded results cannot be trusted.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			root, err := FindRoot()
			if err != nil {
				return err
			}
			return rescoreRecorded(root, args[0])
		},
	}
}

// rescoreSaveTests writes the rescored tests.json. A seam so a test can make
// the second of the two writes fail.
var rescoreSaveTests = func(t *verify.Tests, path string) error { return t.Save(path) }

// rescoreRecorded is the whole command against one dross root.
func rescoreRecorded(root, phaseID string) error {
	t, v, err := loadRescorable(root, phaseID)
	if err != nil {
		return fmt.Errorf("refusing to rescore %s, nothing was written: %w", phaseID, err)
	}
	store, accepted, routed, err := currentDispositions(root)
	if err != nil {
		return fmt.Errorf("refusing to rescore %s, nothing was written: %w", phaseID, err)
	}

	repoRoot := filepath.Dir(root)
	verdict := v.Verify.Verdict
	res := verify.Rescore(t, v, accepted, routed, workTreeIdentifier{repoRoot: repoRoot})
	staleChanged := refreshStalenessFindings(v, repoRoot, store)
	if !res.Moved {
		printUnmoved(phaseID, verdict, res, staleChanged)
		return nil
	}

	// verify.toml first: it is the file the gates read. If the second write
	// fails, tests.json still shows the old dispositions, which is how a
	// re-run sees the work is unfinished (verify.Rescore).
	testsPath, verifyPath := verify.FilePaths(root, phaseID)
	if err := replaceVerify(v, verifyPath); err != nil {
		return fmt.Errorf("write the rescored %s, nothing was changed: %w", verify.VerifyFile, err)
	}
	if err := rescoreSaveTests(t, testsPath); err != nil {
		return fmt.Errorf("%s is rescored but %s could not be written, so the two disagree — re-run `dross verify rescore %s` to finish: %w",
			verify.VerifyFile, verify.TestsFile, phaseID, err)
	}
	printRescored(phaseID, verdict, res)
	return nil
}

// loadRescorable loads a phase's two records, or says why they cannot stand for
// the code as it is now. A count restated from results that no longer describe
// the tree would be a verdict nobody measured.
func loadRescorable(root, phaseID string) (*verify.Tests, *verify.Verify, error) {
	testsPath, verifyPath := verify.FilePaths(root, phaseID)
	measure := fmt.Sprintf("run `dross verify %s` to measure it", phaseID)

	t, err := verify.LoadTests(testsPath)
	if err != nil {
		return nil, nil, fmt.Errorf("%s cannot be read: %w", testsPath, err)
	}
	if t == nil {
		return nil, nil, fmt.Errorf("no results are recorded, %s is missing — %s", testsPath, measure)
	}
	v, err := verify.LoadVerify(verifyPath)
	if err != nil {
		return nil, nil, fmt.Errorf("%s cannot be read: %w", verifyPath, err)
	}
	if v == nil {
		return nil, nil, fmt.Errorf("%s is missing — %s", verifyPath, measure)
	}

	// Stamped to the nanosecond, so two runs a moment apart are not refused as
	// different under two identical times.
	if !t.GeneratedAt.Equal(v.Verify.GeneratedAt) {
		return nil, nil, fmt.Errorf("%s and %s are from different runs (generated_at %s and %s) — %s",
			verify.TestsFile, verify.VerifyFile,
			t.GeneratedAt.Format(time.RFC3339Nano), v.Verify.GeneratedAt.Format(time.RFC3339Nano), measure)
	}
	// The freshness check reads verify.toml's tree, so a hand edit there must
	// not vouch for results tests.json says were measured on another one.
	if a, b := t.MeasuredTree, v.Verify.MeasuredTree; a != "" && b != "" && a != b {
		return nil, nil, fmt.Errorf("%s and %s are from different runs (measured_tree %s and %s) — %s",
			verify.TestsFile, verify.VerifyFile, a, b, measure)
	}
	if !slices.ContainsFunc(t.Languages, func(lr verify.LanguageRun) bool { return lr.Mutation != nil }) {
		return nil, nil, fmt.Errorf("the recorded run measured nothing: %s — %s", whyUnmeasured(t), measure)
	}

	r, err := verdictFreshness(root, filepath.Dir(root), phaseID)
	if err != nil {
		return nil, nil, fmt.Errorf("could not check whether the code changed since the run: %w", err)
	}
	switch r.State {
	case verify.Fresh:
		return t, v, nil
	case verify.Malformed:
		return nil, nil, fmt.Errorf("its %s is not an object id (%q) — %s", r.Field, recordedValue(r), measure)
	case verify.Stale:
		if r.ListErr != nil {
			return nil, nil, fmt.Errorf("the tree the run measured is not the current one, and is gone from this clone, so the files changed since could not be listed (%w) — %s", r.ListErr, measure)
		}
		return nil, nil, fmt.Errorf("%d file(s) changed since the run — %s:\n  %s", len(r.Changed), measure, strings.Join(r.Changed, "\n  "))
	default:
		return nil, nil, fmt.Errorf("the run recorded no tree, so whether the code changed since is unknown — %s", measure)
	}
}

// whyUnmeasured explains a recorded run in which no leg produced a report.
func whyUnmeasured(t *verify.Tests) string {
	var failed []string
	for _, lr := range t.Languages {
		if lr.Error != "" {
			failed = append(failed, fmt.Sprintf("%s failed (%s)", lr.Tool, lr.Error))
		}
	}
	if len(failed) == 0 {
		return "no mutation leg ran (--skip-mutation, or no file to mutate)"
	}
	return "every mutation leg failed: " + strings.Join(failed, "; ")
}

// replaceVerify swaps in a new verify.toml by rename, so a write that fails
// part-way leaves the old one, with its judgement, whole. Verify.Save still does
// the writing: it is the writer secretscan's registry declares for this file.
func replaceVerify(v *verify.Verify, path string) (err error) {
	tmp, err := os.MkdirTemp(filepath.Dir(path), ".rescore-*") // beside it, so the rename stays on one filesystem
	if err != nil {
		return err
	}
	defer func() {
		// A failed write reports what it could not clean up as well. After the
		// rename a failed cleanup is dropped: all it leaves is an empty directory
		// nothing reads, and an error would say verify.toml was not replaced.
		if rmErr := os.RemoveAll(tmp); err != nil {
			err = errors.Join(err, rmErr)
		}
	}()
	next := filepath.Join(tmp, verify.VerifyFile)
	if err := v.Save(next); err != nil {
		return err
	}
	return os.Rename(next, path)
}

// stalenessFinding matches the texts appendStalenessNotes writes, and only
// those: a hand-written finding that mentions a stale acceptance is kept.
var stalenessFinding = regexp.MustCompile(
	`^stale acceptance: .+ \(\S+\) — .+ — it suppresses nothing and no run can revive it; retire it: dross survivor retire \S+$` +
		`|^acceptance could not be checked: .+ \(\S+\) — `)

// refreshStalenessFindings replaces v's stale-acceptance findings with today's,
// where the first of them stood, and reports whether that changed anything. An
// acceptance retired since the run must not go on blocking it.
func refreshStalenessFindings(v *verify.Verify, repoRoot string, store *survivor.Store) bool {
	own := func(f verify.Finding) bool { return stalenessFinding.MatchString(f.Text) }
	at := slices.IndexFunc(v.Findings, own)
	if at < 0 {
		at = len(v.Findings)
	}
	fresh := &verify.Verify{}
	appendStalenessNotes(fresh, repoRoot, store)

	before := v.Findings
	v.Findings = slices.Insert(slices.DeleteFunc(slices.Clone(before), own), at, fresh.Findings...)
	return !slices.Equal(before, v.Findings)
}

// printRescored reports a rescore that moved a count.
func printRescored(phaseID, verdict string, res verify.Rescored) {
	Printf("verify rescore: %s — current accepts and routes applied to the recorded run, no mutation tool ran\n", phaseID)
	Printf("  undispositioned in scope:     %d → %d\n", res.Before.UnclassifiedInScope, res.After.UnclassifiedInScope)
	Printf("  undispositioned out of scope: %d → %d\n", res.Before.UndisposedOutOfScope, res.After.UndisposedOutOfScope)
	if res.Before == res.After {
		Printf("  %s already had these counts and %s did not — an earlier rescore had stopped between the two\n", verify.VerifyFile, verify.TestsFile)
	}
	Printf("  verdict: %s → pending — judge it again in %s, then `dross verify finalize %s`\n", verdict, verify.VerifyFile, phaseID)
}

// printUnmoved reports a rescore that left both files alone, naming anything in
// them that is out of date all the same.
func printUnmoved(phaseID, verdict string, res verify.Rescored, staleChanged bool) {
	Printf("verify rescore: %s — no survivor count moved (undispositioned: %d in scope, %d out of scope); nothing written, verdict=%s stands\n",
		phaseID, res.After.UnclassifiedInScope, res.After.UndisposedOutOfScope, verdict)
	if res.DispositionsChanged {
		Print("  Dispositions did change since the run, in ways that cancel out or move no count. The recorded findings still show the old ones.")
	}
	if staleChanged {
		Print("  The stale-acceptance findings changed since the run too. The recorded ones still show the old state.")
	}
}
