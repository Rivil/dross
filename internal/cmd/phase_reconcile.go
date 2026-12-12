package cmd

import (
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/gitrun"
)

// `dross phase reconcile` — clear every merged-but-uncompleted phase in one
// verb.
//
// It exists because `dross status` and the watch digest were leaking a chore
// list: N lines of `dross phase complete <id>` for the user to hand-execute,
// one per phase whose PR had merged while nobody ran the completion. A tool
// that can name the work can do the work.
//
// It is a CONVENIENCE over the existing gate, never a way around it. Each phase
// goes through the same `dross phase complete` — same merge confirmation, same
// recorded-base resolution, same guarded branch switches — and a phase whose
// merge cannot be confirmed is reported and skipped rather than completed. A
// batch verb that relaxed the gate would be worse than the chore list it
// replaces, because it would do the unsafe thing at N times the rate.
func phaseReconcile() *cobra.Command {
	return &cobra.Command{
		Use:   "reconcile",
		Short: "Complete every merged-but-uncompleted phase",
		Long: `Run ` + "`dross phase complete`" + ` for each phase whose PR has merged.

A phase is a candidate when its phase/<id> branch still exists locally, the
branch is merged onto its recorded base as of the last fetch (merge commit or
squash), and no copy of its changes.json — in the work tree, on the phase
branch or on the base — carries a completion record. These are the phases
` + "`dross status`" + ` names as waiting on a completion. Whether each one is
actually finished is still decided by the merge gate a single completion
uses — this verb only saves you typing the ids.

A phase whose merge cannot be confirmed is reported and skipped; the rest
still complete. Exits 0 when there is nothing to do.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := FindRoot()
			if err != nil {
				return err
			}
			repoDir := filepath.Dir(root)

			ids := waitingPhases(root, repoDir, mainBranchName(root))
			if len(ids) == 0 {
				// The ordinary state of a tidy repo. Not a failure.
				Print("nothing to reconcile — no phase branch is waiting on a completion")
				return nil
			}

			Printf("%d phase(s) to reconcile: %s\n\n", len(ids), strings.Join(ids, ", "))
			completed, skipped := 0, 0
			for _, id := range ids {
				Printf("--- %s\n", id)
				// A fresh command per phase: completion reloads state and the
				// phase's own records, and the previous iteration moved HEAD.
				if err := runSubcommand(cmd, phaseComplete(), id); err != nil {
					// Reported and survived, not fatal. One phase whose PR is
					// still open would otherwise block the verb forever, which
					// is exactly the state that produces the chore list.
					Printf("    skipped: %v\n", err)
					skipped++
					continue
				}
				completed++
			}
			Printf("\nreconciled %d, skipped %d\n", completed, skipped)
			return nil
		},
	}
}

// runSubcommand executes a freshly built command with args, wired to the
// parent's streams. Kept as a seam so the reconcile loop's own behaviour —
// continue-past-failure, per-phase reporting — is testable without a live
// forge.
var runSubcommand = func(parent *cobra.Command, sub *cobra.Command, args ...string) error {
	sub.SetArgs(args)
	sub.SetOut(parent.OutOrStdout())
	sub.SetErr(parent.ErrOrStderr())
	sub.SilenceUsage = true
	sub.SilenceErrors = true
	return sub.Execute()
}

// waitingPhases lists the phases waiting on a completion: a local phase/<id>
// branch whose PR phaseMergeState's oracle reports merged, and no completion
// record anywhere it can look. In refname order. It is the one lookup behind
// `dross phase reconcile`'s candidates, `dross status` and `dross reentry`'s
// next: line and the watch digest's count, so none of them can name a phase
// another would not.
//
// Only merged counts. A scaffolded, in-progress or open-PR phase still has its
// branch, and counting branches is how status used to tell the user that work
// still in flight was waiting to be closed out. The final word on the merge
// stays with `dross phase complete`'s gate, which asks the forge; this is the
// local, network-free half, so "merged" means merged as of the last fetch.
//
// The branches are listed from refs rather than from .dross/phases, and each
// record is looked for in the work tree, then on phase/<id>, then on the
// recorded base (local and origin): status runs from main, where a phase's
// directory is not checked out, and from phase/y, whose tree may predate x's
// completion. A completion on any of them wins.
//
// It NEVER completes, fetches or checks out anything: status and the watch
// digest are what a user reaches for to find out where they stand, and one
// that mutated on a glance would be a trap.
//
// Anything it cannot read leaves that phase out, never in: an unreadable
// record, a corrupt ref, a missing origin/<base>, a base past the squash scan
// limit. A git failure listing the branches is an empty list. A status line is
// not worth failing a status call over, and a merge it could not confirm is not
// one it reports.
func waitingPhases(root, repoDir, mainBranch string) []string {
	listed, err := gitrun.Trim(repoDir, gitRefArgs("for-each-ref", []string{"--format=%(refname)"}, "refs/heads/phase/")...)
	if err != nil || listed == "" {
		return nil
	}
	var out []string
	for _, ref := range strings.Split(listed, "\n") {
		id, ok := strings.CutPrefix(ref, "refs/heads/phase/")
		// A nested name is not a phase: no .dross/phases/<id> path lines up
		// with it.
		if !ok || id == "" || strings.Contains(id, "/") {
			continue
		}
		rec, ok := lookupPhaseRecord(root, repoDir, id, mainBranch)
		if !ok || rec.complete {
			continue
		}
		if recordMergeState(repoDir, id, rec.pr, rec.base, mainBranch) == mergeMerged {
			out = append(out, id)
		}
	}
	return out
}

// phaseRecord is what waitingPhases needs out of a phase's changes.json,
// gathered across every copy of it: the first PR number and base any copy
// carries, and whether any copy says complete.
type phaseRecord struct {
	pr       int
	base     string
	complete bool
}

// lookupPhaseRecord reads a phase's record from the work tree, then from
// refs/heads/phase/<id>, then from the recorded base's local and origin refs.
// The base is the first one recorded in the work tree or on the phase branch,
// else mainBranch. ok is false when any copy that exists cannot be read, or the
// recorded base is not a ref name dross will hand to git.
//
// A copy a ref does not carry is not an error: a phase's directory is absent
// from main until its PR lands, and from a base that never had it.
func lookupPhaseRecord(root, repoDir, id, mainBranch string) (phaseRecord, bool) {
	var rec phaseRecord
	take := func(ch *changes.Changes) {
		if rec.pr == 0 {
			rec.pr = ch.PR
		}
		if rec.base == "" {
			//dross:taint-cleared the recorded base branch read out of a ref's committed changes.json; it reaches git only after validateGitRef, and nothing else from the blob is kept but a PR number and a status test
			rec.base = ch.Base
		}
		if ch.Complete() {
			rec.complete = true
		}
	}
	// changes.Load answers a missing file with an empty record.
	wt, err := changes.Load(changes.FilePath(root, id), id)
	if err != nil {
		return phaseRecord{}, false
	}
	take(wt)
	ch, ok := refPhaseRecord(repoDir, "refs/heads/phase/"+id, id)
	if !ok {
		return phaseRecord{}, false
	}
	if ch != nil {
		take(ch)
	}
	base := rec.base
	if base == "" {
		base = mainBranch
	}
	if validateGitRef("recorded base", base) != nil {
		return phaseRecord{}, false
	}
	for _, ref := range []string{"refs/heads/" + base, "refs/remotes/origin/" + base} {
		ch, ok := refPhaseRecord(repoDir, ref, id)
		if !ok {
			return phaseRecord{}, false
		}
		if ch != nil {
			take(ch)
		}
	}
	return rec, true
}

// refPhaseRecord reads phase id's changes.json out of ref's committed tree. A
// ref that does not exist, or a tree without the file, is (nil, true): no copy
// there. A copy that does not decode is (nil, false).
func refPhaseRecord(repoDir, ref, id string) (*changes.Changes, bool) {
	if gitrun.Quiet(repoDir, gitRefArgs("rev-parse", []string{"--verify", "--quiet"}, ref)...) != nil {
		return nil, true
	}
	path := RootDirName + "/phases/" + id + "/" + changes.File
	if gitrun.Quiet(repoDir, gitRefArgs("cat-file", []string{"-e"}, ref+":"+path)...) != nil {
		return nil, true
	}
	blob, err := gitrun.Read(repoDir, gitRefArgs("show", nil, ref+":"+path)...)
	if err != nil {
		return nil, false
	}
	ch, err := changes.Decode([]byte(blob))
	if err != nil {
		return nil, false
	}
	return ch, true
}
