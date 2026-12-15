# status-truth — verification-lens draft

Method: each criterion's contract was written first, as a fixture plus the line that must or must not print. Tasks are the smallest units that make those contracts satisfiable. A "silent" contract is always paired with a control in which the same fixture does print, so no silence can pass vacuously.

## What today's code says (checked, not assumed)

- c-3: still live. `reconcilablePhases` (`internal/cmd/phase_reconcile.go`) lists every `phase/<id>` branch with no completion record, and `suggestNext` uses it when the count is over 1. It never asks about the merge.
- c-3, second bug, in watch: `classifyPhase` counts a phase as shipped only when it is `state.CurrentPhase`. A merged phase that is not current drifts as `verified_unshipped`, so watch says `/dross-ship` for work that has landed.
- c-3, third bug: `phaseMergeState` reads `changes.json` from the work tree only. From a branch without the phase's directory it answers "no PR".
- c-7: still live. `staleVerdict` runs twice, once in `Status`'s RunE and once in `suggestNext`. `staleLine`'s malformed branch has no test. A stale pass whose PR has already merged prints `stale: … re-verify` above `next: dross phase complete`, a real disagreement.
- c-4: half fixed. `milestonePRBase` already retargets to main when origin lacks the recorded base (`TestMilestoneCompleteTargetsMainWhenParentDeletedOnOrigin`), so the report's "would have targeted a deleted branch" no longer holds. Nothing says so in status or show, and `milestone.base` is unsettable by design (`TestMilestoneGetBaseReadableNotSettable`).
- c-6: still live. `forkPhaseBranch` auto-commits `.dross` dirt and checks out with no look at verify.
- c-6: the existing verify lock is a lock on the remote host. No local marker of a foreground run exists.
- c-12: still live, and `complete --recover` makes it worse. `runDrossRecovery` restores the phase tip's whole `.dross/`, including its copy of the roadmap.

## Plan

```
Phase status-truth — 11 tasks across 3 waves

Wave 1
  t-1  Merge, diff and read roadmaps
       files:    internal/milestone/roadmap.go (new), internal/milestone/roadmap_test.go (new),
                 internal/cmd/milestone_roadmap.go (new), internal/cmd/milestone_roadmap_test.go (new)
       covers:   c-5, c-12
       desc:     Pure MergeRoadmap(base, ours, theirs) and DiffRoadmap(mine, other), plus Decode from bytes.
                 cmd's roadmapAt(repoDir, ref, version) reads a branch's copy through git show and
                 returns "unknown" for a missing ref, missing file or bad toml. Needs a taint-cleared note.
       contract: - base [a], ours [a,m], theirs [a,p] merges to a, m and p, each once; dropping either side's
                   addition fails TestMergeRoadmapKeepsBothSidesAdditions
                 - base [a,b,c], ours without b, theirs unchanged: b stays out; the same with the sides
                   swapped. A plain union fails TestMergeRoadmapDoesNotRevive
                 - base [a,b], ours renamed b to b2, theirs [a,b,p]: result has b2 and p, and no b
                 - an insert between a and b lands between a and b, not at the tail; a reorder made on one
                   side only survives the merge
                 - MergeRoadmap(x, x, x) and a merge with nothing added return the input order unchanged
                 - DiffRoadmap reports both directions separately; order-only differences report nothing
                 - roadmapAt on a ref without the toml, a ref holding garbled toml and a missing ref each
                   return unknown, never an empty roadmap (empty would read as "lacks every phase")

  t-2  Add self-clearing local verify marker
       files:    internal/gatestate/verifymark.go (new), internal/gatestate/flock_unix.go (new),
                 internal/gatestate/flock_windows.go (new), internal/gatestate/verifymark_test.go (new),
                 internal/secretscan/writers.go, go.mod
       covers:   c-6, c-9
       desc:     HoldVerify(root, phase) takes an OS file lock under .dross/gate/ and returns a release func.
                 VerifyHolders(root) lists phases whose lock is still held. Liveness is the lock, not a pid.
       contract: - a helper process holds the marker and is killed with SIGKILL: VerifyHolders lists the phase
                   before the kill and is empty after it, with nobody deleting the file. A pid-file or
                   file-exists implementation fails TestVerifyMarkClearsWhenHolderDies
                 - two holders for one phase: releasing the first still reports the phase
                 - holders for two phases are both named
                 - VerifyHolders on a repo with no .dross/gate creates no file or directory
                 - git status --porcelain is empty while a marker is held
                 - a phase id with a path separator is refused rather than written outside gate/
                 - the windows file compiles (GOOS=windows go build ./...), since .goreleaser ships it

  t-3  Settle one dead-base rule; make base settable
       files:    internal/cmd/milestone_base.go (new), internal/cmd/milestone_base_test.go (new),
                 internal/cmd/milestone.go, internal/cmd/milestone_test.go, assets/prompts/milestone.md
       covers:   c-11, c-4
       desc:     milestoneBaseState(repoDir, main, base) answers present / gone / unknown from local refs only.
                 milestonePRBase uses it after its own fetch; `milestone set milestone.base` uses it to validate.
                 Invert TestMilestoneGetBaseReadableNotSettable; fix the prompt line saying base has one writer.
       contract: - `milestone set v1.2 milestone.base main` and the bare `base` spelling both write it, and
                   `milestone get base` reads it back
                 - set to a branch that does not exist, to milestone/v1.2 itself, to `main~1`, to a tag, to a
                   commit sha and to `--output=x`: each errors and the toml is byte-identical afterwards
                 - set to a branch that exists only as origin/<b> is accepted
                 - with git unable to answer, set refuses, says it could not check, and writes nothing
                 - parity table (parent on origin; parent deleted on origin; parent gone everywhere; no
                   recorded base): "gone" is exactly the rows where milestonePRBase falls back to main for a
                   missing ref. A second existence rule in either caller fails TestBaseRuleMatchesPRTarget
                 - an origin that was never fetched, or a fetch refspec that does not cover the base
                   (single-branch clone), is "unknown", never "gone"
                 - every test in milestone_pr_base_test.go stays green unedited

  t-4  Report only merged phases as waiting
       files:    internal/cmd/phase_reconcile.go, internal/cmd/status.go,
                 internal/cmd/phase_reconcile_test.go, internal/cmd/status_reconcile_test.go,
                 internal/cmd/reentry_signal_truth_test.go
       covers:   c-3
       desc:     waitingPhases(root, repoDir, main) lists phases with no completion record whose phaseMergeState
                 is merged, over .dross/phases plus local phase/* branches. phaseMergeState falls back to the
                 record on phase/<id> itself. suggestNext names each one; reconcilableCount goes.
       contract: - one repo holding a scaffolded, an in-progress, an open-PR and a merged phase: `next:` names
                   only the merged one. Going back to branch-exists counting fails
                   TestWaitingCountsOnlyMergedPhases
                 - exactly one merged phase: status and reentry both say `dross phase complete <id>`, no batch verb
                 - two merged phases: both ids appear, with `dross phase reconcile`
                 - the same answer from main, where .dross/phases/<id> is not checked out
                 - squash-merged and merge-committed phases both count; a PR closed unmerged does not
                 - a completion record on a merged phase removes it, even with its branch still present
                 - a waiting phase outranks a different current phase's own step, and is still named when no
                   current milestone is set
                 - origin/<base> missing: the merged phase drops out, nothing is claimed, exit 0

  t-5  Judge the pass verdict once per run
       files:    internal/cmd/status.go, internal/cmd/reentry.go, internal/cmd/pause.go,
                 internal/cmd/status_stale_test.go, internal/cmd/status_test.go
       covers:   c-7, c-2
       desc:     Compute one verdict judgment (freshness, merge state, shipped) and hand it to the `stale:` line,
                 a new `verified:` line, spineIdle and suggestNext. A merged PR suppresses `stale:`.
                 spineIdle needs shipped, not just pass.
       contract: - counting measuredTreeFn calls over one `dross status` gives exactly 1; today it is 2
                 - measuredTreeFn returning a stale tree first and a fresh one second: the stale line and
                   /dross-verify still appear together
                 - table of fresh / stale / unlistable / malformed / no-tree against no PR / open / merged:
                   `stale:` is present exactly when `next:` is `/dross-verify <id>`. The merged row fails today
                 - malformed measured_tree prints "the verdict's verify.toml measured_tree is not an object id"
                   and next is /dross-verify; the same for measured_commit. Rewording staleLine's malformed
                   branch fails TestStatusMalformedTreeNamesField
                 - pass verdict with no PR: status says the phase is verified and not yet shipped, and prints
                   no `actions:` block (inverts TestStatusShowsActionsWhenVerifiedPass)
                 - pass verdict with a PR whose record push failed still reads not shipped, no `actions:`
                 - once shipped: the verified line is gone and `actions:` is back
                 - a pending, fail or partial verdict never prints the verified line
                 - the status footer stays byte-equal to the reentry line in every row

Wave 2
  t-6  Refuse insert and create during verify (depends t-2)
       files:    internal/cmd/verify_inflight.go (new), internal/cmd/verify_inflight_test.go (new),
                 internal/cmd/verify.go, internal/cmd/phase.go, internal/cmd/phase_lifecycle.go
       covers:   c-6, c-9
       depends:  t-2
       desc:     refuseVerifyInFlight runs before any write in both commands. It checks detached records for any
                 phase, live markers, and the current phase's verify.toml without `finalized`. `dross verify`
                 holds the marker from before its dispatch or tree capture until it returns.
       contract: - 2026-09-22 replay: current phase x with untracked tests.json and unfinalized verify.toml,
                   then insert. It errors naming x and `dross verify finalize x`; HEAD, branch list, porcelain
                   status, milestone toml, state.json and the phases listing are all unchanged
                 - the same snapshot for `phase create`, `create --adopt` and `create --no-branch`; insert's and
                   create's error texts are equal strings
                 - a detached run for a phase other than the current one refuses, naming that phase plus
                   `dross verify results <id>` and `dross verify status --cancel <id>`
                 - a live foreground marker refuses, naming the phase; after `dross verify` returns, with
                   success or with an error, VerifyHolders is empty
                 - the marker is already held when a detached dispatch pushes the tree, and when an attached run
                   calls its adapter; taking it later fails TestVerifyHoldsMarkerDuringRun
                 - a verdict of pass that is not finalized still refuses; finalizing it lets the same insert pass
                 - an unfinalized verify.toml on a phase that is not current does not refuse
                 - an unreadable local.toml or verify.toml refuses with its own reason, never "no run"
                 - --force is an unknown flag on both commands

  t-7  Name the milestone's real next step (depends t-1)
       files:    internal/cmd/milestone_next.go (new), internal/cmd/milestone_next_test.go (new),
                 internal/cmd/status.go
       covers:   c-1, c-8
       depends:  t-1
       desc:     milestoneNext(root, repoDir, version) replaces the two `/dross-spec --new` strings: the `phase:`
                 line and suggestNext's no-phase arm. Doneness is phase.Done here, or the record on
                 milestone/<version> when this branch lacks it.
       contract: - roadmap [a done, b, c], no current phase: status and reentry both contain `/dross-spec b`, and
                   the string `--new` appears nowhere in status's whole output, `phase:` line included
                 - roadmap order decides, not directory order: [z, a] both unfinished names z
                 - a listed slug with no directory is unfinished and can be the one named
                 - every phase done: both name `dross milestone complete <v>`, and no `--new`
                 - milestone status already "complete": the line points at /dross-milestone for the next scope,
                   not at closing it again
                 - empty phases array, or no milestone toml on any branch: `/dross-spec --new` (keeps
                   TestStatusWithMilestoneAndNoPhaseSuggestsPhaseCreate and the integration test green)
                 - on main, with a done only on milestone/<v>: names b, not a
                 - on a branch with no copy of the roadmap while milestone/<v> has one: never `--new`
                 - a phase done as shipped with no completion record: says merge its PR, not close the milestone

  t-8  Name waiting phases in watch (depends t-4)
       files:    internal/cmd/watch.go, internal/cmd/watch_test.go, internal/watch/drift.go,
                 internal/watch/drift_test.go, assets/prompts/watch.md
       covers:   c-3
       depends:  t-4
       desc:     The digest gains `waiting`, an omitempty list of phase ids, and a human line. suggestedCommand takes
                 the ids. classifyPhase reads the record's own shipped status, so a merged phase that is not
                 current stops drifting. File the new field in testdata/pathfence_scan/not_paths.txt if asked.
       contract: - one merged, one in-progress and one open-PR phase: JSON `waiting` is exactly the merged id and
                   the human output names it
                 - one waiting phase suggests `dross phase complete <id>` (inverts the "one outstanding phase is
                   not a pile" row); two suggest `dross phase reconcile`
                 - a merged phase that is not current, with a pass verdict, is not `verified_unshipped` and the
                   suggestion is not /dross-ship
                 - a shipped record with no PR number still drifts (TestDriftShippedRecordStillDrifts unedited)
                 - zero waiting phases: the key is absent from the JSON
                 - `waiting` is named in watch.md (TestWatchPromptNamesEveryDigestField)
                 - watch changes no branch, phase file or state.json

  t-9  Warn on dead base and diverged roadmap (depends t-1, t-3, t-4)
       files:    internal/cmd/milestone_warnings.go (new), internal/cmd/milestone_warnings_test.go (new),
                 internal/cmd/status.go, internal/cmd/milestone.go
       covers:   c-4, c-5
       depends:  t-1, t-3, t-4
       desc:     milestoneWarnings(root, repoDir, main, version) returns the warning lines. status prints them under
                 the milestone block; show prints them as `# warning:` lines, or on stderr with --json. It compares
                 the work-tree roadmap with milestone/<v>, origin/milestone/<v> and unfinished local phase/*.
       contract: - base milestone/v1.1 deleted everywhere: status and show both name milestone/v1.1 and
                   `dross milestone set v1.2 milestone.base main`; running that exact command clears both
                 - base still on origin: no warning
                 - phase/b lists b, this branch's copy does not: both commands name phase/b and b. The other way
                   round, with this copy listing c and phase/b lacking it, is worded as lacking c
                 - on phase/x with x absent from milestone/<v> and its origin copy: silent. The same repo seen from
                   milestone/<v>: reported. Seen from phase/y: reported
                 - on phase/x, a different phase y missing from milestone/<v> is still reported
                 - a completed or merged leftover phase branch with an old roadmap copy: silent, with a control
                   where removing the completion and merge evidence makes it report
                 - local milestone/<v> level but origin/milestone/<v> differing after a fetch: names origin's
                 - identical sets in a different order: silent
                 - `show --json` stdout still decodes as one document and the warning is on stderr; plain show
                   stdout still parses as toml
                 - a milestone with status "complete" prints neither warning
                 - a slug holding a newline or escape on another branch is printed quoted, on one line
                 - status and show run no `git fetch`, asserted through gitrun's argv tap

  t-10 Reconcile the roadmap on phase complete (depends t-1)
       files:    internal/cmd/phase_roadmap.go (new), internal/cmd/phase_roadmap_test.go (new),
                 internal/cmd/phase.go
       covers:   c-12
       depends:  t-1
       desc:     Capture the local base tip and the phase tip before the switch. After the ff or recovery, merge the
                 roadmap from the recorded fork point, the milestone side just before the phase landed, and the
                 phase tip; then fold in origin's later changes and local-only commits. Save before the
                 completion commit, so it rides that commit's publish route.
       contract: - milestone adds m after the fork, phase/x adds x, and the squash lands x's copy without m:
                   after complete, HEAD and origin/<base> list both m and x
                 - the same conflict resolved the other way, so the squash lost x: x is listed
                 - milestone merged into phase/x first, with m dropped in that conflict resolution: m is listed.
                   Using git merge-base instead of the recorded fork point fails
                   TestCompleteKeepsPhaseDroppedInUpdateMerge
                 - b removed, or renamed b to b2, on the milestone after the fork while phase/x still lists b:
                   b is not back. Removed on phase/x only: also not back
                 - origin removed a phase after the squash landed: it stays removed
                 - `complete --recover` on a diverged base keeps the milestone's own additions, though recovery
                   restored the phase tip's copy
                 - an insert-before on one side keeps its slot in the result
                 - with no divergence, complete makes no roadmap edit: the toml blob equals the squash's
                 - re-running complete adds no second commit and no duplicate slug
                 - fork point or roadmap unreadable: complete still finishes, leaves the file alone and says the
                   roadmap was not checked

Wave 3 (depends t-4, t-5, t-7, t-9)
  t-11 Prove silence when git fails
       files:    internal/cmd/status_truth_test.go (new), README.md
       covers:   c-10, c-3, c-4, c-5
       depends:  t-4, t-5, t-7, t-9
       desc:     One fixture in which the waiting, dead-base and divergence lines all fire, then the same fixture
                 with git broken in turn. Fix whatever fails. Update README's status, milestone and phase rows.
       contract: - control: with git working, status prints all three, show prints both milestone warnings and
                   reentry names the merged phase. If a line stops firing, the control fails first
                 - with git off PATH, with .git removed, with refs/remotes/origin gone, and with the base's and
                   another branch's object unreadable: status, reentry and show exit 0 and none prints a
                   warning that depends on the missing answer
                 - with origin's refs gone the local phase-branch divergence still prints: an outage drops only
                   what it cannot confirm
                 - with git off PATH the milestone bar, the phase line and the `next:` footer still print
                 - status, reentry and show leave the branch list, phase files, milestone toml and state.json
                   byte-identical in every row
                 - status and reentry agree on the last line in every row
```

Companion files: none of these tasks adds or changes a command, flag or usage string, so `cli_tree.txt` and the `cli_surface` files should not move. The exceptions are t-8 (possible `not_paths.txt` row) and t-2 (`writers.go`, already listed). t-6 touches `verify.go` without changing its flags.

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 | t-7 |
| c-2 | t-5 |
| c-3 | t-4 (status, reentry), t-8 (watch), t-11 |
| c-4 | t-3 (rule), t-9 (output), t-11 |
| c-5 | t-1 (diff), t-9 (output), t-11 |
| c-6 | t-2, t-6 |
| c-7 | t-5 |
| c-8 | t-7 |
| c-9 | t-2, t-6 |
| c-10 | t-11, with per-surface rows in t-3 and t-4 |
| c-11 | t-3 |
| c-12 | t-1 (merge), t-10 (wiring) |

All 12 criteria are covered. `c-10` sits last on purpose: its contract means nothing until every warning it silences exists.

## Judgment calls

- c-10 gets its own outage task. Rejected: only a "silent on error" line in each task. Per-task silence passes when the warning never fires at all; one fixture that first fires everything cannot.
- c-12 merges from the recorded fork point. Rejected: git's merge-base. GitHub makes you resolve the conflict by merging the base into the phase branch, which moves the merge-base past the dropped phase and hides the loss.
- c-12 uses the milestone roadmap from just before the landing commit (the parent of the first base commit to touch the phase's `changes.json`), falling back to the pre-switch local tip. Rejected: comparing only the final HEAD with the phase tip, since a bad squash has already erased the evidence there.
- The roadmap fix runs inside `phase complete`. Rejected: a custom merge driver, which forges do not run.
- The foreground marker is an OS file lock in `.dross/gate/`. Rejected: a pid file, which a SIGKILL leaves behind and a reused pid revives. Cost: one small Windows file, and `golang.org/x/sys` becomes a direct dependency.
- The marker covers detached dispatch too, not only attached runs. Rejected: relying on the detached record, which is written only after the push, leaving the push open to a branch switch.
- Unfinalized means no `finalized` marker, so a filled-in but unrecorded pass also refuses. Rejected: testing only for an empty or pending verdict, the narrower rule the `pending:` line uses.
- `dross phase reconcile` keeps its permissive candidate list. Rejected: limiting it to `waitingPhases`. The command asks the forge and can confirm merges local refs cannot; only the nudges needed narrowing.
- The merge evidence stays `phaseMergeState` (ancestry, then patch-id, capped at 40 commits). Rejected: treating the PR record's presence on `origin/<base>` as proof, which would misread a phase stacked on another. Cost: a merged phase far behind its base goes unreported, which c-10 allows.
- A merged PR suppresses `stale:`. Rejected: leaving it, because its "re-verify" advice contradicts `next: dross phase complete`, the disagreement c-7 forbids.
- Merged but uncompleted phase branches count as finished in the roadmap comparison. Rejected: comparing them, since the waiting line already names them and t-10 repairs their roadmap.
- Neither milestone warning prints for a milestone whose status is "complete". Rejected: the literal reading of c-4, which would flag old milestones for a base nobody will target again. Flag this one to the user if the judge reads c-4 strictly.
- c-2 and c-7 share one task. Rejected: splitting them, since both are about who reads the current phase's verdict and a split would thread the same value through `status.go` twice.
- Doneness for c-1 and c-8 also consults `milestone/<v>`. Rejected: the work tree alone, which from main names a finished phase as the next one. The milestone progress bar has the same blind spot and no criterion names it, so it is left alone.
- `status.go` is edited by t-4, t-5, t-7 and t-9. Waves here mean data dependency only; run the two wave-1 edits in id order.
