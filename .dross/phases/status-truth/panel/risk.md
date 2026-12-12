# status-truth — RISK lens

Failure modes first. Each row is owned and tested by exactly one task.

| Risk | Owner |
|---|---|
| In-flight marker wedges every later `phase create` (stale file, reused pid); there is no `--force` | t-1 |
| `milestone set` accepts a base that the dead-base check then reports as dead | t-2 |
| "Roadmap file absent on that branch" or "unreadable" read as "lists no phases" | t-3 |
| Removed or renamed phase resurrected; phase dropped by a squash taken for a deliberate removal | t-3 |
| `stale:` and `next:` judge the tree twice and disagree | t-5 |
| Refusal lands after `autoCommitDrossDirt` or `mkdir` has already run | t-6 |
| Working-tree record is older than the base's, so a completed phase reads "waiting" or a merged one is missed | t-4 |
| A merged phase still drifts as `verified_unshipped`, so watch says `/dross-ship` | t-9 |
| Unreadable milestone toml read as an empty roadmap, so `--new` comes back | t-7 |
| Status fetches over the network (reusing `milestonePRBase` would) | t-10 |
| `--recover` overwrites the milestone toml before the two sides have been read | t-11 |

## Claims checked against today's code

- **The "verify lock" is not a local marker.** `verify_lock_test.go` covers the remote host's flock (`remote.LockSpec`). Nothing records a foreground verify on this machine, so t-1 is new code.
- **`dross verify status --cancel` exists** and works as c-6's way out for a detached run.
- **The dead-base close-out harm is already fixed.** `milestonePRBase` falls back to main when `origin/<base>` is missing. Only the reporting is missing. That function also runs `git fetch`, so status may share its predicate but must not call it.
- **`stale:` already handles a malformed tree**, but no status test drives it. `next:` says "predates files changed since its run", which is wrong for malformed. With a merged PR, `stale:` says re-verify while `next:` says complete.
- **`reconcilableCount` is gated at `> 1`** in both `suggestNext` and `suggestedCommand`, so one waiting phase is silent in watch. In status it shows only when it is the current phase.
- **`--new` appears twice in status**: in `suggestNext` and on the `phase:     (none — try ...)` line. Fixing only the first leaves c-1 broken.
- **Two existing tests pin the opposite of the spec** and must be inverted, not worked around: `milestone_test.go` ("base must not be settable") and `TestStatusShowsActionsWhenVerifiedPass`. `prompts/milestone.md` also says "there is no `milestone set base`".

## Plan

```
Phase status-truth — 11 tasks across 3 waves

Wave 1
  t-1  Add self-clearing foreground verify marker
       files:    internal/gatestate/verifymark.go (new), internal/gatestate/verifymark_unix.go (new),
                 internal/gatestate/verifymark_windows.go (new), internal/gatestate/verifymark_test.go (new),
                 internal/secretscan/writers.go, go.mod
       covers:   c-6, c-9
       desc:     HoldVerify(root, phase) takes a shared OS file lock on .dross/gate/verify.lock and writes
                 phase + start time. VerifyRunning(root) tries an exclusive non-blocking lock: refused means
                 running, granted means not. The kernel drops the lock on exit, so the leftover file means
                 nothing. The gate dir already ignores itself. Windows uses LockFileEx (x/sys, now direct).
       contract: a child process that holds the marker and is SIGKILLed reads as not running, with the file
                 still on disk — a pid- or existence-based marker fails this
       contract: while a child holds the marker, VerifyRunning returns its phase; after a normal release it
                 returns none
       contract: two holders at once are allowed, and releasing one still reads as running — an exclusive
                 hold would block a second verify
       contract: a marker file that is empty or garbage while held still reads as running (phase unknown),
                 never as "not running"
       contract: after a hold in a repo with no dross .gitignore lines, `git status --porcelain` is empty —
                 otherwise the marker rides autoCommitDrossDirt into a commit

  t-2  Classify bases; make milestone.base settable
       files:    internal/cmd/milestone_base.go (new), internal/cmd/milestone_base_test.go (new),
                 internal/cmd/milestone.go, internal/cmd/milestone_test.go, assets/prompts/milestone.md
       covers:   c-11, c-4
       desc:     Extract milestonePRBase's existence test into one no-fetch classifier returning present,
                 gone or unknown; milestonePRBase uses it with its behaviour unchanged. Add milestone.base
                 to milestoneSettablePaths, validated by the classifier before Save.
                 Correct the "no `milestone set base`" prompt line in place.
       contract: `milestone set v1.2 milestone.base <existing>` (and bare `base`, and with the version
                 omitted) rewrites only base; title, scope, phases and acks survive
       contract: a missing branch, milestone/v1.2 itself, "-x", "main~1" and "" are each refused and the
                 toml is byte-identical afterwards — the own-branch check uses the file's version, not the
                 toml's version field
       contract: every base `set` accepts classifies as present, so set can never store a base that status
                 flags at once; a branch that exists only locally while origin exists is refused, naming
                 `git push`
       contract: with no origin, or no origin/<main> ref, or rev-parse exiting anything but 0 or 1, the
                 classifier returns unknown, never gone
       contract: milestonePRBase still targets main for a base missing on origin and still targets an
                 unmerged stacked parent (milestone_pr_base_test cases unchanged)

  t-3  Roadmap reader, diff and merge rules
       files:    internal/milestone/roadmap.go (new), internal/milestone/roadmap_test.go (new),
                 internal/cmd/roadmap_refs.go (new), internal/cmd/roadmap_refs_test.go (new)
       covers:   c-5, c-12
       desc:     Pure functions: Decode bytes, Diff two roadmaps as sets, and Reconcile(fork, edits, current),
                 which keeps every phase in either side's history minus those deliberately removed, and places
                 each restored one after its nearest surviving predecessor. roadmapAt(ref, version) reads a
                 milestone toml from a git ref as present, absent or unknown.
       contract: fork [a b], milestone adds c, phase adds d → [a b c d]; the same edits in the other order
                 give the same set
       contract: fork [a b c], phase removes b, milestone untouched → b stays out; the mirror case too
       contract: rename b→b2 on one side yields b2 and no b, in b's slot
       contract: a phase added on one side, copied to the other, then removed on the first is not brought
                 back — a plain three-way merge against the fork fails this
       contract: a phase inserted mid-roadmap on the phase branch is restored to that position, not the tail
       contract: an existing ref without the file → absent; a missing ref, unparseable toml or conflict
                 markers → unknown; neither ever returns an empty roadmap

  t-5  Judge verdict freshness once per status run
       files:    internal/cmd/status.go, internal/cmd/reentry.go, internal/cmd/pause.go,
                 internal/cmd/status_stale_test.go, internal/cmd/status_test.go
       covers:   c-7, c-10
       desc:     One snapshot (freshness report, stale flag, the phase's PR merge state) is built at the top
                 of Status, Reentry and the pause snapshot, and passed to the stale line, reentryLine and
                 suggestNext. Nothing below re-derives it. The next-step text distinguishes stale from
                 malformed. A merged PR suppresses stale:. phaseMergeState takes an already-loaded record.
       contract: measuredTreeFn is called exactly once in a `dross status` run on a stale phase branch
       contract: with a seam that answers stale on call 1 and fresh on call 2, stale: and next: still agree
       contract: measured_tree = "not-a-sha" prints stale: naming measured_tree, and next: names
                 /dross-verify without claiming that files changed
       contract: stale pass with its PR merged → no stale: line, and next: is `dross phase complete x`
       contract: measuredTreeFn erroring → exit 0, no stale: line, and next: does not ask for a re-verify

Wave 2
  t-6  Refuse insert/create while a verify is in flight
       files:    internal/cmd/verify_inflight.go (new), internal/cmd/verify_inflight_test.go (new),
                 internal/cmd/verify.go, internal/cmd/phase.go, internal/cmd/phase_lifecycle.go
       covers:   c-6, c-9
       depends:  t-1
       desc:     refuseIfVerifying(root) lists every in-flight run: any recorded detached run (any phase,
                 no host probe), a held foreground marker, and the current phase's verify.toml with
                 finalized=false unless that phase is complete. phaseInsert and phaseCreate call it right
                 after FindRoot. `dross verify` holds the marker from before the tree capture until
                 finishVerify returns.
       contract: for insert and create (including --no-branch and --adopt), under each of the three kinds:
                 exit non-zero, and HEAD, the branch list, `git status`, the phases/ listing, milestone toml
                 bytes and state.json bytes are all unchanged, with untracked tests.json and verify.toml
                 present (the 2026-09-22 shape) — fails if the guard moves below autoCommitDrossDirt
       contract: both verbs print the same text. Detached names `dross verify results <p>` and
                 `dross verify status --cancel <p>`; pending verdict names `dross verify finalize <p>`;
                 foreground says wait or interrupt. Two runs in flight are both named
       contract: a detached run for a phase other than the current one still refuses
       contract: verdict = "pass" with finalized=false refuses; after `verify finalize`, or with a finalized
                 partial or fail, create succeeds
       contract: an unparseable or git-tracked local.toml, or an unparseable verify.toml, refuses naming
                 that file, never "nothing in flight"
       contract: a stub adapter that runs `phase create` from inside Run is refused; after verify returns an
                 error the marker is released
       contract: a marker that cannot be created warns on stderr and the verify still runs

  t-4  Count only merged, uncompleted phases
       files:    internal/cmd/phase_waiting.go (new), internal/cmd/phase_waiting_test.go (new),
                 internal/cmd/status.go, internal/cmd/status_reconcile_test.go,
                 internal/cmd/phase_reconcile_test.go
       covers:   c-3, c-10
       depends:  t-5
       desc:     waitingPhases walks local phase/* branches and returns those phaseMergeState reports merged
                 with no completion record. It reads the record from the working tree, then the phase ref,
                 then the recorded base (local and origin); complete in any of them wins. suggestNext names
                 every one, from a count of 1. reconcilableCount becomes its length. `dross phase reconcile`
                 keeps its wider candidate list.
       contract: four branches — scaffolded with no commits, in progress, open PR, squash-merged: status and
                 reentry name only the last
       contract: one waiting phase → next: is `dross phase complete <id>` naming it; two → both ids and
                 `dross phase reconcile`; either outranks the current phase's own step
       contract: run from phase/y, whose tree predates x: merged x is still reported from phase/x's own
                 record, and x completed on the base is not — a working-tree-only read fails both
       contract: origin/<base> missing, more than 40 commits past the fork, or an unreadable record →
                 phase not named, exit 0
       contract: state.json bytes, branch list and HEAD are unchanged by status (existing read-only guard
                 kept)

  t-7  Name the real next step between phases
       files:    internal/cmd/next_phase.go (new), internal/cmd/next_phase_test.go (new),
                 internal/cmd/status.go
       covers:   c-1, c-8
       depends:  t-5
       desc:     With no current phase, suggestNext and the `phase: (none ...)` line read one helper over the
                 milestone's phases and phase.Done: first unfinished → /dross-spec <slug>; all complete →
                 `dross milestone complete <v>`; empty or no toml → /dross-spec --new.
       contract: roadmap [a done, b, c] → status and reentry name /dross-spec b, and "--new" appears nowhere
                 in either output, including the phase: line
       contract: an unscaffolded first slug is still the one named; roadmap order decides, not directory order
       contract: all phases complete → both name `dross milestone complete v1`; neither contains "--new"
       contract: an unparseable milestone toml → points at `dross validate`, never --new and never close-out
       contract: all done but one only shipped (PR open) → waits on that merge, not the close-out; milestone
                 already status=complete → /dross-milestone, not a second close-out
       contract: current_milestone set with no toml, and phases = [] → still /dross-spec --new

  t-8  Say verified-but-unshipped; hold back action areas
       files:    internal/cmd/status.go, internal/cmd/status_test.go
       covers:   c-2
       depends:  t-5
       desc:     Print `verified:  <phase> — verdict pass, not yet shipped` from the snapshot. spineIdle
                 returns true on a pass only once the record or state reads shipped or complete, or the PR
                 is merged.
       contract: pass + no PR → the verified: line is present and the actions: block absent (inverts
                 TestStatusShowsActionsWhenVerifiedPass)
       contract: pass + status shipped in changes.json only (fresh clone) → no verified: line, actions: shown;
                 the same with state.json only
       contract: pass + PR number recorded but record not pushed (recordPending) → still not shipped, no
                 actions:
       contract: stale pass → verified: and stale: both print, and the verified: line does not suggest
                 /dross-ship
       contract: partial, fail or pending → no verified: line and no actions:

  t-10 Warn on missing base and diverged roadmap
       files:    internal/cmd/milestone_warnings.go (new), internal/cmd/milestone_warnings_test.go (new),
                 internal/cmd/status.go, internal/cmd/milestone.go, README.md
       covers:   c-4, c-5, c-10
       depends:  t-2, t-3
       desc:     milestoneWarnings(root, version) returns the base-gone and divergence lines. Status prints
                 them for the current milestone; `milestone show` prints `# warning:` lines, or stderr under
                 --json. Divergence compares the working copy with milestone/<v> (local and origin) and each
                 unfinished local phase branch, with the decision's phase/x exemption. README rows: `dross status`,
                 `dross milestone`, and the insert/create refusal from t-6.
       contract: base milestone/v1.1 with no origin ref → both commands name milestone/v1.1 and
                 `dross milestone set <v> milestone.base <main>`; running that command clears the warning
       contract: the milestone branch lists z and this branch doesn't, and the reverse → each names the
                 branch and z; local and origin copies that differ the same way give one line
       contract: on phase/x, x missing from milestone/<v> is silent; the same repo viewed from main reports
                 it; a phase other than x missing there is still reported on phase/x
       contract: a completed phase's leftover branch, a branch with no copy of this toml and an unparseable
                 copy → no line
       contract: for each of git absent from PATH, a corrupt .git/HEAD, no origin, and a directory that is
                 not a repo: status, reentry and `milestone show` exit 0 with no merge, base or divergence
                 claim, and the rest of their output is intact
       contract: `milestone show --json` stdout parses and show's toml stdout decodes with warnings present
       contract: gitrun.ArgvRecorder sees no fetch, ls-remote or push during status and show

  t-11 Reconcile the roadmap on phase complete
       files:    internal/cmd/phase_roadmap.go (new), internal/cmd/phase_roadmap_test.go (new),
                 internal/cmd/phase.go
       covers:   c-12
       depends:  t-3
       desc:     After the merge gate and before any checkout, replay the toml's edits from non-merge commits
                 reachable from the phase tip or the milestone branch (local + origin) since the recorded
                 fork point. Ignore removals made by this phase's own landing commit: the oldest first-parent
                 commit that touches its changes.json. After the ff or recovery, set only `phases` in the
                 milestone toml, before the completion auto-commit, so it rides that commit and its routing.
       contract: the e884881 shape — milestone adds z after x forked, and x's squash lands x's older copy →
                 after complete, the milestone branch on origin lists both x and z, in order, tree clean
       contract: z dropped when the user merged the milestone into phase/x and took x's side → z is restored
       contract: w removed, or renamed to w2, in an ordinary commit on either side → w stays out
       contract: the same result with --recover, whose restore commit writes the phase tip's toml over the
                 milestone's
       contract: title, base, scope and closeout acks on the milestone branch are kept; only phases change
       contract: re-running complete after a failed teardown adds no second commit; with the phase branch or
                 landing commit unfindable it completes, changes nothing and says the roadmap was not checked
       contract: a phase based on main → no milestone toml write

Wave 3
  t-9  Name waiting phases in the watch digest
       files:    internal/cmd/watch.go, internal/cmd/watch_test.go, assets/prompts/watch.md,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       covers:   c-3
       depends:  t-4
       desc:     Add `waiting` (ids, omitted when empty) to the JSON digest plus one human line. Drop waiting
                 phases from drift before ranking. One waiting phase suggests `dross phase complete <id>`,
                 more suggest `dross phase reconcile`. Document the field and its rank in the prompt.
       contract: one merged, uncompleted phase → waiting = ["x"] and suggested_command is
                 `dross phase complete x`, not /dross-status (replaces "one outstanding phase is not a pile")
       contract: a merged phase with a pass verdict that is not current gives no verified_unshipped drift and
                 no /dross-ship — today it gives both
       contract: scaffolded, in-progress and open-PR branches → no waiting key, existing watch_json golden
                 byte-equal
       contract: git failing in the waiting check → the digest still prints, exit 0, no waiting key
```

Build and commit order: t-1, t-2, t-3, t-5, t-6, t-4, t-7, t-8, t-10, t-11, t-9. In wave 2, t-4, t-7, t-8 and t-10 all edit `status.go`, and t-6 and t-11 both edit `phase.go`, so run the wave in sequence.

Files to stage with `git add -N` before gating: every `(new)` file above. No CLI flag or usage text changes, so `cli_tree.txt` should stay untouched; a diff there is a mistake.

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 | t-7 |
| c-2 | t-8 |
| c-3 | t-4 (status, reentry), t-9 (watch) |
| c-4 | t-2 (rule), t-10 (output) |
| c-5 | t-3 (reader, diff), t-10 (output) |
| c-6 | t-1 (marker), t-6 (refusal) |
| c-7 | t-5 |
| c-8 | t-7 |
| c-9 | t-1 (marker), t-6 (refusal) |
| c-10 | t-5 (freshness), t-4 (merge), t-10 (base, divergence, whole-command fault injection) |
| c-11 | t-2 |
| c-12 | t-3 (rules), t-11 (complete) |

12 of 12 covered.

## Judgment calls

- **Marker mechanism:** chose an OS file lock over pid + liveness check. A reused pid would refuse `phase create` with no override. Cost: a Windows variant.
- **t-1 spans six files:** kept whole. Three are one build-tagged marker, two are one-line registrations, and splitting them leaves a task that does not build on Windows.
- **Marker location:** chose `.dross/gate/` over a new directory. It already ignores itself in every onboarded repo, so no new ignore seed.
- **Guard reads fail closed:** an unreadable `local.toml` or `verify.toml` refuses, rather than reading as "nothing in flight". Status checks do the opposite and go quiet (c-10): a wrong refusal is fixable, while a wrong go-ahead repeats the 2026-09-22 incident.
- **Unfinalized means `finalized = false`,** not only a pending verdict. A pass that was never finalized is still uncommitted verify output. Rejected reusing `pendingVerdicts`' predicate.
- **Detached runs count without asking the host.** Rejected a liveness probe: it needs the network, and a finished run is still uncollected.
- **Dead base = `origin/<base>` missing,** the existence half of `milestonePRBase`. Rejected also counting a merged base that still exists, since c-4 says "no longer exists".
- **`set` refuses a local-only branch when origin exists.** Rejected accepting it: status would flag it at once and the close-out would target main. This is the one reading of c-11 worth confirming with the user.
- **Dead-base warning also prints for completed milestones** in `milestone show <old>`. Rejected suppressing it, because c-4 makes no exception.
- **`phase reconcile` keeps its wide candidate list.** Rejected narrowing it: its provider gate can confirm merges the local check cannot.
- **Completion read from several refs,** not only the working tree. Rejected the cheaper read: every long-lived phase branch carries old records of its siblings.
- **Merged PR beats stale,** so `stale:` is suppressed. Rejected printing both, since that is the disagreement c-7 forbids.
- **Roadmap merge replays edits** rather than doing a three-way merge. Three-way against the recorded fork revives a phase that was synced and then removed. Three-way against `git merge-base` loses one dropped in a conflict resolution.
- **Landing commit found by first touch of the phase's `changes.json`.** Rejected `resolveSquashCommit`: its patch-id match fails on the conflict-resolved squashes this criterion exists for.
- **Unverifiable roadmap merge narrates and continues.** Rejected refusing: the PR is already merged, and complete must not be blocked by bookkeeping.
- **All phases done but one only shipped:** next step is that merge, not the close-out. Rejected plain `phase.Done`, which counts shipped as done.
- **c-10 has no standalone test task.** Each check owns its unknown path, and t-10 owns the whole-command fault injection. A test-only task would land after the code it should gate.
