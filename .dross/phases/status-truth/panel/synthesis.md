# status-truth — synthesis

## Scores

Scale 1–5, checked against the code at d1e5b2ff.

| Dimension | risk | mvp | verification |
|---|---|---|---|
| Criteria coverage | 4 — 12/12, but next-step doneness reads only the work tree, so from `main` (which has no v1.10.toml today) it still says `--new` | 3 — 12/12 on paper; c-3 also reads only the work tree, so a merged phase is invisible from any branch lacking its directory | 5 — 12/12, and the only draft to cover `main` and the push window of a detached dispatch |
| Contract specificity | 5 — names the wrong implementation each row would catch; best edge rows for c-6 and c-12 | 4 — clear "if X, the test fails" rows; fewer fixtures | 5 — fixture-first, every silence paired with a control that prints |
| Granularity | 4 — t-1 is 6 files, justified by build tags | 2 — t-5 bundles c-1, c-2 and c-8; t-6 is 8 files | 3 — t-11 is tests plus README with "fix whatever fails", but a writer cannot edit files outside its list; t-4 deletes `reconcilableCount` while `watch.go` still calls it and is not listed |
| Wave correctness | 3 — t-4 and t-7 wait on t-5 without needing its output | 4 — dependencies real; `status.go` overlap called out | 4 — dependencies real and overlap called out; wave 3 exists only for the test-only task |

**Skeleton: verification.** It has the widest true coverage, real dependencies and the most testable contracts. Its two structural faults (t-11, and the `reconcilableCount` compile break) are fixed below with pieces from risk and mvp.

## Merged plan

```
Phase status-truth — 10 tasks across 2 waves

Wave 1
  t-1  Merge, diff and read roadmaps                                   [verification + risk]
       files:    internal/milestone/roadmap.go (new), internal/milestone/roadmap_test.go (new),
                 internal/cmd/milestone_roadmap.go (new), internal/cmd/milestone_roadmap_test.go (new)
       covers:   c-5, c-12
       desc:     Pure Decode (bytes), DiffRoadmap(mine, other) and MergeRoadmap over phase lists. cmd may not
                 import the toml codec, so decoding stays in internal/milestone. roadmapAt(repoDir, ref,
                 version) reads a branch's copy through git show and answers present, absent or unknown.
                 Needs a taint-cleared note.
       contract: - base [a], ours [a,m], theirs [a,p] merges to a, m and p, each once; dropping either side's
                   addition fails TestMergeRoadmapKeepsBothSidesAdditions
                 - base [a,b,c], ours without b, theirs unchanged: b stays out; the same with sides swapped.
                   A plain union fails TestMergeRoadmapDoesNotRevive
                 - base [a,b], ours renamed b to b2, theirs [a,b,p]: result has b2 in b's slot and p, no b
                 - an insert between a and b lands between a and b, not at the tail; a reorder made on one
                   side only survives
                 - a phase added by the milestone, synced into the phase branch, then removed or renamed on the
                   milestone stays out — a merge using only the recorded fork point fails this  [risk]
                 - a merge with nothing added returns the input order unchanged, no duplicate slug
                 - DiffRoadmap reports both directions separately; order-only differences report nothing
                 - a ref that exists without the file reads absent; a missing ref, garbled toml or conflict
                   markers read unknown; neither ever returns an empty roadmap  [risk]

  t-2  Add self-clearing local verify marker                           [verification + risk]
       files:    internal/gatestate/verifymark.go (new), internal/gatestate/flock_unix.go (new),
                 internal/gatestate/flock_windows.go (new), internal/gatestate/verifymark_test.go (new),
                 internal/secretscan/writers.go, go.mod
       covers:   c-6, c-9
       desc:     HoldVerify(root, phase) takes a shared OS file lock on a per-phase file under .dross/gate/ and
                 returns a release func. VerifyHolders(root) lists phases whose lock is still held. Liveness is
                 the lock, never a pid or the file's existence. x/sys moves from indirect to direct.
       contract: - a helper process holds the marker and is SIGKILLed: VerifyHolders lists the phase before the
                   kill and is empty after it, with the file still on disk
                   (TestVerifyMarkClearsWhenHolderDies)
                 - two holders for one phase: releasing the first still reports the phase
                 - holders for two phases are both named
                 - a marker file that is empty or garbage while held still reads as running  [risk]
                 - VerifyHolders on a repo with no .dross/gate creates no file or directory
                 - git status --porcelain is empty while held, in a repo with no dross .gitignore lines
                 - a phase id with a path separator is refused, not written outside gate/
                 - GOOS=windows go build ./... succeeds (.goreleaser ships windows; no CI job builds it on PRs)

  t-3  Settle one dead-base rule; make base settable                   [verification + risk + mvp]
       files:    internal/cmd/milestone_base.go (new), internal/cmd/milestone_base_test.go (new),
                 internal/cmd/milestone.go, internal/cmd/milestone_test.go, assets/prompts/milestone.md
       covers:   c-11, c-4
       desc:     milestoneBaseState(repoDir, main, base) answers present, gone or unknown from local refs, no
                 fetch. milestonePRBase uses it after its own fetch, behaviour unchanged. Add milestone.base to
                 milestoneSettablePaths, validated before Save. Invert TestMilestoneGetBaseReadableNotSettable
                 in place, keeping its name. Fix milestone.md's "no `milestone set base`" line.
       contract: - `milestone set v1.2 milestone.base main`, the bare `base` spelling, and the version omitted
                   all write it; `milestone get base` reads it back; title, scope, phases and acks survive
                 - a branch that exists nowhere, milestone/v1.2 itself, `main~1`, a tag, a commit sha, "" and
                   `--output=x`: each errors and the toml is byte-identical afterwards. The own-branch check
                   uses the file's version, not the toml's version field
                 - a branch that exists only as origin/<b> is accepted
                 - a branch that exists only locally, in a repo with an origin, is refused naming `git push`;
                   with no origin remote, a local branch is accepted  [risk]
                 - no accepted base ever classifies as gone right afterwards  [risk]
                 - with git unable to answer, set refuses, says it could not check, and writes nothing
                 - parity table (parent on origin; deleted on origin; gone everywhere; none recorded): "gone" is
                   exactly the rows where milestonePRBase falls back to main for a missing ref
                   (TestBaseRuleMatchesPRTarget)
                 - no origin, no origin/<main> ref, a fetch refspec that does not cover the base, or rev-parse
                   exiting anything but 0 or 1: unknown, never gone
                 - every test in milestone_pr_base_test.go stays green unedited
                 - a prompt assertion fails if milestone.md still says base has one writer  [mvp]

  t-4  Report only merged phases as waiting                            [verification + risk]
       files:    internal/cmd/phase_reconcile.go, internal/cmd/status.go, internal/cmd/watch.go,
                 internal/cmd/phase_reconcile_test.go, internal/cmd/status_reconcile_test.go,
                 internal/cmd/reentry_signal_truth_test.go
       covers:   c-3, c-10
       desc:     waitingPhases(root, repoDir, main) lists local phase/* branches that phaseMergeState reports
                 merged and that carry no completion record. The record is read from the work tree, then
                 phase/<id>, then the recorded base (local and origin); complete in any of them wins.
                 suggestNext names every one. reconcilableCount goes; watch.go's one call site becomes
                 len(waitingPhases(...)). Rewrite the pinned reconcilable-count tests in place.
       contract: - one repo holding a scaffolded, an in-progress, an open-PR and a merged phase: status and
                   reentry name only the merged one; branch-exists counting fails
                   TestWaitingCountsOnlyMergedPhases
                 - exactly one merged phase: both say `dross phase complete <id>`, no batch verb; two merged:
                   both ids plus `dross phase reconcile`
                 - the same answer from main, where .dross/phases/<id> is not checked out
                 - run from phase/y, whose tree predates x: x completed on the base is not reported  [risk]
                 - squash-merged and merge-committed phases both count; a PR closed unmerged does not
                 - a waiting phase outranks a different current phase's own step
                 - every id `next:` names is also a candidate of `dross phase reconcile` run from the same tree
                   [judge: see "Gap no draft covers"]
                 - origin/<base> missing, more than 40 commits past the fork, an unreadable record, or a
                   corrupt phase ref: the phase is not named, exit 0
                 - state.json bytes, branch list and HEAD are unchanged by status

  t-5  Judge the pass verdict once per run                             [verification + risk]
       files:    internal/cmd/status.go, internal/cmd/reentry.go, internal/cmd/pause.go,
                 internal/cmd/status_stale_test.go, internal/cmd/status_test.go
       covers:   c-7, c-2, c-10
       desc:     Compute one judgment (freshness, merge state, shipped) at the top of status, reentry and the
                 pause snapshot, and hand it to the `stale:` line, a new `verified:` line, spineIdle and
                 suggestNext. A merged PR suppresses `stale:`. spineIdle needs shipped, not just pass. The
                 re-verify step takes its reason from the stale line's own arms. Invert
                 TestStatusShowsActionsWhenVerifiedPass in place, keeping its name.
       contract: - measuredTreeFn calls over one `dross status` count exactly 1; today it is 2
                 - measuredTreeFn returning a stale tree first and a fresh one second: the stale line and
                   /dross-verify still appear together
                 - table of fresh / stale / unlistable / malformed / no-tree against no PR / open / merged, with
                   all tasks done and no other phase waiting: `stale:` is present exactly when `next:` is
                   `/dross-verify <id>`. The merged row fails today
                 - malformed measured_tree prints "the verdict's verify.toml measured_tree is not an object id",
                   next is /dross-verify and does not claim files changed; the same for measured_commit
                   (TestStatusMalformedTreeNamesField)
                 - measuredTreeFn erroring: exit 0, no `stale:`, next does not ask for a re-verify  [risk]
                 - pass with no PR: status says verified and not yet shipped, and prints no `actions:`
                 - pass with a PR whose record push failed still reads not shipped, no `actions:`
                 - shipped in changes.json only (fresh clone), or in state.json only: the verified line is gone
                   and `actions:` is back  [risk]
                 - stale pass: `verified:` and `stale:` both print, and the verified line does not suggest
                   /dross-ship  [risk]
                 - a pending, fail or partial verdict never prints the verified line
                 - the status footer stays byte-equal to the reentry line in every row

Wave 2
  t-6  Refuse insert and create during verify                          [verification + risk]
       files:    internal/cmd/verify_inflight.go (new), internal/cmd/verify_inflight_test.go (new),
                 internal/cmd/verify.go, internal/cmd/phase.go, internal/cmd/phase_lifecycle.go
       covers:   c-6, c-9
       depends:  t-2
       desc:     refuseVerifyInFlight runs before any write in both commands. It checks detached records for any
                 phase (no host probe), live markers, and the current phase's verify.toml without `finalized`
                 unless that phase is complete, and names every run it finds. `dross verify` holds the marker
                 from before its dispatch or tree capture until it returns.
       contract: - 2026-09-22 replay: current phase x with untracked tests.json and unfinalized verify.toml,
                   then insert: errors naming x and `dross verify finalize x`; HEAD, branch list, porcelain
                   status, milestone toml, state.json and the phases listing are all unchanged
                 - the same snapshot for create, create --adopt and create --no-branch; insert's and create's
                   error texts are equal strings
                 - a detached run for a phase that is not current refuses, naming it plus
                   `dross verify results <id>` and `dross verify status --cancel <id>`; after the cancel, insert
                   succeeds
                 - a live foreground marker refuses, naming the phase and "wait or interrupt"; after
                   `dross verify` returns, success or error, VerifyHolders is empty
                 - the marker is already held when a detached dispatch pushes the tree and when an attached run
                   calls its adapter (TestVerifyHoldsMarkerDuringRun)
                 - two runs in flight are both named  [risk]
                 - pass, partial or fail that is not finalized refuses; finalizing it lets the same insert pass
                 - an unfinalized verify.toml on a phase that is not current does not refuse
                 - an unreadable or git-tracked local.toml, or an unreadable verify.toml, refuses naming the file
                 - a marker that cannot be created warns on stderr and the verify still runs  [risk + mvp]
                 - --force is an unknown flag on both commands

  t-7  Name the milestone's real next step                             [verification + risk]
       files:    internal/cmd/milestone_next.go (new), internal/cmd/milestone_next_test.go (new),
                 internal/cmd/status.go
       covers:   c-1, c-8, c-10
       depends:  t-1
       desc:     milestoneNext(root, repoDir, version) replaces both `/dross-spec --new` strings: the `phase:`
                 line and suggestNext's no-phase arm. Doneness is phase.Done here, or the record on
                 milestone/<version> when this branch lacks it. The roadmap falls back to that branch too.
       contract: - roadmap [a done, b, c], no current phase: status and reentry both contain `/dross-spec b`, and
                   `--new` appears nowhere in status's output, `phase:` line included
                 - roadmap order decides, not directory order: [z, a] both unfinished names z
                 - a listed slug with no directory is unfinished and can be the one named
                 - every phase done: both name `dross milestone complete <v>`, and no `--new`
                 - milestone status already "complete": points at /dross-milestone, not at closing it again
                 - empty phases array, or no milestone toml on any branch: `/dross-spec --new`, keeping
                   TestStatusWithMilestoneAndNoPhaseSuggestsPhaseCreate and the integration test green
                 - on main, with a done only on milestone/<v>: names b, not a
                 - on a branch with no copy of the roadmap while milestone/<v> has one: never `--new`
                 - a milestone toml that does not parse: names the file, no `--new`, no close-out, exit 0
                   [mvp + risk]
                 - everything done but one phase only shipped, PR open: says merge its PR, not close out

  t-8  Name waiting phases in watch                                    [verification + risk + mvp]
       files:    internal/cmd/watch.go, internal/cmd/watch_test.go, assets/prompts/watch.md,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       covers:   c-3
       depends:  t-4
       desc:     The digest gains `waiting`, an omitempty list of phase ids, and a human line. Waiting phases
                 leave `drift` before ranking. suggestedCommand takes the ids: one gives
                 `dross phase complete <id>`, several `dross phase reconcile`, same rank as today.
       contract: - one merged, one in-progress and one open-PR phase: JSON `waiting` is exactly the merged id and
                   the human output names it
                 - one waiting phase suggests `dross phase complete <id>` (inverts the "one outstanding phase is
                   not a pile" row of TestSuggestPrecedence); two suggest `dross phase reconcile`
                 - a merged phase that is not current, with a pass verdict, is not `verified_unshipped` and the
                   suggestion is not /dross-ship — today it is both
                 - complete_unverified and verified_unshipped phases still outrank a waiting one, and a waiting
                   one outranks new issues  [mvp]
                 - scaffolded, in-progress and open-PR branches only: no `waiting` key, output otherwise
                   unchanged
                 - git failing in the waiting check: the digest still prints, exit 0, no `waiting` key  [risk]
                 - `waiting` is named in watch.md (TestWatchPromptNamesEveryDigestField)
                 - watch changes no branch, phase file or state.json

  t-9  Warn on dead base and diverged roadmap                          [verification + risk + mvp]
       files:    internal/cmd/milestone_warnings.go (new), internal/cmd/milestone_warnings_test.go (new),
                 internal/cmd/status.go, internal/cmd/milestone.go, README.md
       covers:   c-4, c-5, c-10
       depends:  t-1, t-3, t-4
       desc:     milestoneWarnings(root, repoDir, main, version) returns the warning lines. status prints them
                 under the milestone block; show prints `# warning:` lines, or stderr with --json. It compares the
                 work-tree roadmap with milestone/<v>, origin/milestone/<v> and unfinished local phase/*. Holds
                 the cross-surface outage fixture. README rows: status, milestone, and the t-6 refusal.
       contract: - base milestone/v1.1 deleted on origin: status and show both name milestone/v1.1 and
                   `dross milestone set v1.2 milestone.base main`; running that exact command clears both
                 - base still on origin, base = main, or none recorded: no warning
                 - phase/b lists b, this branch's copy does not: both commands name phase/b and b. The other way
                   round is worded as phase/b lacking it
                 - on phase/x with x absent from milestone/<v> and its origin copy: silent. The same repo seen
                   from milestone/<v> or phase/y: reported. A different phase missing there: still reported
                 - a completed or merged leftover phase branch with an old copy: silent, with a control where
                   removing the completion and merge evidence makes it report
                 - local milestone/<v> level but origin/milestone/<v> differing: names origin's; both differing the
                   same way: one line
                 - identical sets in a different order: silent
                 - `show --json` stdout decodes as one document with the warning on stderr; plain show stdout
                   still parses as toml
                 - a slug holding a newline or escape on another branch is printed quoted, on one line
                 - status and show run no fetch, ls-remote or push, asserted through gitrun's argv tap
                 - outage control: one fixture where waiting, dead-base and divergence all print. Then git off
                   PATH, .git removed, refs/remotes/origin gone, and the base's and another branch's object
                   unreadable: status, reentry and show exit 0, none prints a claim that depends on the missing
                   answer, and the milestone bar, phase line and `next:` still print
                 - with only origin's refs gone, the local phase-branch divergence still prints

  t-10 Reconcile the roadmap on phase complete                         [verification + mvp + risk]
       files:    internal/cmd/phase_roadmap.go (new), internal/cmd/phase_roadmap_test.go (new),
                 internal/cmd/phase.go
       covers:   c-12
       depends:  t-1
       desc:     Capture the phase tip and local base tip before the switch. After the ff or recovery, merge the
                 roadmap from the recorded fork point, the milestone just before the phase landed (parent of the
                 first base commit to touch the phase's changes.json) and the phase tip, then fold in the
                 base's later changes. Set only `phases`, in origin/<base>'s copy after --recover, before the
                 completion commit, so it rides that commit and its publish route.
       contract: - milestone adds m after the fork, phase/x adds x, the squash lands x's copy without m (the
                   e884881 shape): after complete, HEAD and origin/<base> list both m and x, in order, tree clean
                 - the same conflict resolved the other way, so the squash lost x: x is listed
                 - milestone merged into phase/x first, with m dropped in that conflict resolution: m is listed
                   (TestCompleteKeepsPhaseDroppedInUpdateMerge)
                 - m synced into phase/x, then removed or renamed on the milestone before x lands: the old m does
                   not come back  [risk]
                 - b removed, or renamed to b2, on the milestone after the fork while phase/x still lists b: b is
                   not back. Removed on phase/x only: also not back
                 - a phase removed from the milestone after x landed stays removed
                 - `complete --recover` on a diverged base keeps the milestone's own additions, and its title,
                   base, scope and close-out acks  [risk]
                 - an insert-before on one side keeps its slot
                 - no divergence: the toml blob equals the squash's
                 - re-running complete adds no second commit and no duplicate slug
                 - a phase based on main: no milestone toml write  [risk + mvp]
                 - fork point, landing commit or roadmap unreadable: complete still finishes, leaves the file
                   alone and says the roadmap was not checked
```

**Same-wave edits to the same file. Run each wave one task at a time.**

| File | Tasks | Wave |
|---|---|---|
| internal/cmd/status.go | t-4, t-5 | 1 |
| internal/cmd/status.go | t-7, t-9 | 2 |
| internal/cmd/phase.go | t-6, t-10 | 2 |

Order: t-1, t-2, t-3, t-4, t-5, then t-6, t-7, t-8, t-10, t-9. t-9 goes last so its README rows and outage fixture see the finished output.

**Companion-file notes**

- No command, flag or usage text changes, so `cli_tree.txt` and `cli_surface/*.txt` should not move.
- These tests assert today's behaviour and their names are pinned in `cli_surface/tests_before.txt`. Rewrite the bodies and keep the names, or `TestNoTestLost` goes red: TestStatusShowsActionsWhenVerifiedPass, TestMilestoneGetBaseReadableNotSettable, TestReconcilableCountDoesNotReadState, TestReconcilableCountIgnoresAnUnreadablePhaseList, TestReconcileCountStillCountsAShippedPhase, TestSuggestPrecedence.
- t-2 and t-4 have six files. t-2 is one build-tagged marker plus two registrations. In t-4, three are tests and `watch.go` is a one-line call-site change.

**Coverage:** c-1 t-7 · c-2 t-5 · c-3 t-4, t-8 · c-4 t-3, t-9 · c-5 t-1, t-9 · c-6 t-2, t-6 · c-7 t-5 · c-8 t-7 · c-9 t-2, t-6 · c-10 t-4, t-5, t-7, t-9 · c-11 t-3 · c-12 t-1, t-10. All 12 covered.

## Disagreements

### User-relevant decisions

**D1. Does `milestone set milestone.base` accept a branch that exists only locally?** (observable behaviour)
- risk: refuse when an origin exists, and name `git push`. mvp: accept with a note. verification: does not say.
- Default: refuse (risk).
- Why it matters: c-11 says "a branch that exists", so mvp is the more literal reading. But close-out only targets bases on origin, so an accepted local-only base would be reported as gone straight away.

**D2. Does a closed milestone still warn about its missing base?** (observable behaviour)
- risk and mvp: yes, c-4 makes no exception. verification: no, nobody will target that base again.
- Default: warn. The spec's wording has no exception, and changing it belongs in the spec.
- Why it matters: `dross milestone show <old>` will warn for every closed milestone that was stacked on a deleted parent.

**D3. Every phase is done, but one is only shipped with its PR open. What is the next step?** (observable behaviour)
- risk and verification: merge that PR first. mvp: close the milestone, because `phase.Done` counts shipped as done.
- Default: merge the PR first.
- Why it matters: mvp matches the close-out gate, which does use `phase.Done`, so `milestone complete` would not stop you. Under the default, status is stricter than the gate.

**D4. Does the next-step check look at `milestone/<v>` as well as the current branch?** (observable behaviour)
- verification: yes. risk and mvp: work tree only.
- Default: yes.
- Why it matters: `main` has no `v1.10.toml` today, so a work-tree-only check run from `main` still prints `--new`, which c-1 forbids. The milestone progress bar keeps the same blind spot; no criterion names it.

**D5. How does `phase complete` tell a deliberate removal from a lost entry?** (observable behaviour)
- mvp and verification: three-way merge from the recorded fork point. risk: replay each side's edits, because that merge revives a phase that was synced into the phase branch and then removed on the milestone.
- Default: the three-way merge, with risk's case added as a required contract row in t-1 and t-10. One way to meet both: judge milestone-side removals against the merge-base just before landing, and phase-side removals against the recorded fork point.
- Why it matters: c-12 says a removed phase is "not brought back", and the plain three-way merge breaks that. One case remains: another phase's entry deliberately deleted on the phase branch after syncing is restored, because it looks the same as one lost in a conflict. Replay handles that case at the cost of walking history.

**D6. Does the "verify is running" marker cover the push of a detached run?** (observable behaviour)
- verification: yes. mvp: attached runs only. risk: from the tree capture on, attached path only.
- Default: yes.
- Why it matters: the detached record is written only after the tree push and the remote start, so without this a `phase insert` during the push switches branches under it.

**D7. Which unfinished branches count in the roadmap comparison?** (observable behaviour)
- mvp: skip any phase whose record says shipped. verification: skip only completed or merged ones. risk: skips completed ones and does not address shipped.
- Default: verification's rule, so a phase with an open PR is still compared.
- Why it matters: an open PR is when a diverged roadmap can still be fixed before it lands. The cost is a warning that lasts until the merge, and t-9 depending on t-4.

**D8. How does watch stop telling you to ship a merged phase?** (observable behaviour)
- risk and mvp: remove waiting phases from `drift`. verification: change `classifyPhase` in `internal/watch/drift.go` to read the record's own shipped status.
- Default: remove waiting phases from `drift`.
- Why it matters: the default also handles merged phases whose record never got a shipped status. It leaves one wrong hint: a shipped, open-PR phase that is not current still gets `/dross-ship`. Verification's change fixes that, but no criterion asks for it.

**D9. Can a merged phase be reported from a branch that lacks its directory?** (observable behaviour)
- mvp: no, it filters the work-tree phase list. verification: yes, falling back to the record on `phase/<id>`. risk: yes, and also reads the base so a completed phase is not reported again.
- Default: risk's lookup order inside verification's task.
- Why it matters: the session-start hook often runs from `main`, where phase directories are absent. The cost is a few extra git reads per leftover branch.

**D10. Is "stay quiet when git fails" (c-10) its own task?** (task boundary)
- verification: yes, a final task with one fixture that fires everything, then breaks git. risk and mvp: no, each check owns its failure rows.
- Default: no separate task. The fixture moves into t-9, which already depends on everything it needs, and t-4, t-5 and t-7 keep their own rows.
- Why it matters: a tests-only task cannot fix what it finds, because writers are confined to their listed files. It also costs a third wave.

**D11. Which task owns "verified, not yet shipped" (c-2)?** (task boundary)
- verification: with the single-judgment task (c-7). risk: its own task after it. mvp: with the next-step task.
- Default: with c-7 in t-5.
- Why it matters: both read the same judgment, so splitting them edits `status.go` twice. t-5 becomes the largest wave-1 task; splitting c-2 out is the fallback if it feels too big.

**D12. Waiting phases and verdict judgment: one task, or which first?** (wave order)
- mvp: one task. risk: judgment first, waiting depends on it. verification: independent, same wave.
- Default: independent in wave 1, run t-4 then t-5 because both edit `status.go`.
- Why it matters: neither needs the other's output, so a dependency would only add a wave.

### Executor details

**D13. Marker mechanism.** risk and verification lock a file in `.dross/gate/`. mvp locks the phase directory from a new `internal/verifylock` package, with no file and no new dependency. Default: `.dross/gate/`, which already ignores itself, with verification's one-file-per-phase shape. risk's single shared file could not name two foreground runs. Cost: `golang.org/x/sys` becomes a direct dependency.

**D14. Listing in-flight runs.** risk names every run found; mvp stops at the first. Default: name them all, so one refusal is not followed by another.

**D15. An unfinalized verdict on a current phase that is already complete.** risk exempts it; the others do not mention it. Default: exempt, since nothing is left to break.

**D16. Roadmap read results.** risk separates "absent" from "unknown"; verification returns "unknown" for both. Default: three answers, because t-7 may say `--new` only when no branch has the file.

**D17. Removing `reconcilableCount`.** verification removes it with the waiting task, mvp with the watch task, and risk keeps it as a length. Default: remove it in t-4 and add `watch.go` to that task's files; verification's version would not compile without that.

**D18. README.** risk and verification update it; mvp leaves it out. Default: t-9 updates the affected rows.

### Gap no draft covers

`dross phase reconcile` builds its candidates from the phase directories in the current work tree, and all three drafts leave that list as it is. Under D9's default, status on `main` can name two merged phases and suggest `dross phase reconcile`, which would then answer "nothing to reconcile". I added one contract row to t-4 requiring reconcile to accept every phase `next:` names. It needs no new task: `phase_reconcile.go` is already in t-4's files. If you reject the row, the suggestion for several phases should list `dross phase complete <id>` for each instead.

### Settled by reading the code

- **Unparseable milestone toml:** risk points the user at `dross validate`, but validate silently skips a milestone toml it cannot load (`deferredTargetSet`). mvp's version, naming the file, is used.
- **"Verify lock" in the brief:** all three are right that it is the remote host's lock. Nothing marks a local foreground run today.
- **Dead-base close-out harm:** already fixed. `milestonePRBase` falls back to main when origin lacks the base; only the reporting is missing.
- **Dead-base timing:** neither dross's fetch nor the new check prunes. A base deleted on origin from another machine reads as present until the local `origin/<base>` ref is pruned, for status and close-out alike. Test fixtures must remove the tracking ref.
