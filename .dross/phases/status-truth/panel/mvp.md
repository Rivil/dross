# status-truth — MVP draft

## Plan

```
Phase status-truth — 8 tasks across 2 waves

Wave 1
  t-1  Compute status's merge and freshness facts once
       files:    internal/cmd/status.go, internal/cmd/reentry.go,
                 internal/cmd/status_reconcile_test.go, internal/cmd/status_stale_test.go,
                 internal/cmd/reentry_signal_truth_test.go
       covers:   c-3, c-7, c-10
       does:     One small struct {waiting []string, stale report, isStale} gathered once per run. `status`
                 builds it and hands it to the stale: line and to the footer; suggestNext and reentryLine keep
                 their signatures as wrappers that gather it (pause.go and existing tests call them).
                 waitingPhases = reconcilablePhases filtered to phaseMergeState == mergeMerged. next: names
                 every one: one → `dross phase complete <id>`, several → all ids + `dross phase reconcile`.
                 A phase in `waiting` prints no stale: line (the footer says complete it, and re-measuring
                 landed work changes nothing). The re-verify step takes its reason from staleLine's own arms,
                 so a malformed tree is not described as "predates files changed". reconcilableCount stays
                 for watch until t-6 removes it.
       contract: - with HEAD on main, phases alpha (scaffolded branch, no PR), beta (commits, no PR) and gamma
                   (PR recorded, branch not on origin/main): if any is counted as waiting, the test finding
                   "waiting on a completion", "phase reconcile" or "phase complete" in status's next: fails
                 - exactly one phase whose recorded PR's branch was squash-merged on origin, no completion
                   record: if next: in status or reentry omits that slug or `dross phase complete <slug>`,
                   the test fails; with two merged, both slugs and `dross phase reconcile` must appear
                 - if status fingerprints the tree twice, a measuredTreeFn stub counting calls reports 2, want 1;
                   the same stub returning a different tree on call 2 must leave stale: and next: in agreement
                 - measured_tree = "not-a-sha": if the stale: line stops naming "verify.toml measured_tree is
                   not an object id", or next: says /dross-ship or "predates files changed", the test fails
                 - PR squash-merged and the pass stale: if a stale: line prints beside a `phase complete` next
                   step, the test fails
                 - origin/main ref deleted, or a corrupt refs/heads/phase/<id>: if either command exits
                   non-zero or calls the phase merged, the test fails

  t-2  Mark a running foreground verify
       files:    internal/verifylock/verifylock.go (new), internal/verifylock/lock_unix.go (new),
                 internal/verifylock/lock_windows.go (new), internal/verifylock/verifylock_test.go (new),
                 internal/cmd/verify.go
       covers:   c-6, c-9
       does:     verifylock.Hold(phaseDir) takes a shared OS lock on the phase DIRECTORY and returns a release;
                 Held(phaseDir) answers by trying for the exclusive one. unix = flock on the dir handle,
                 windows = a dir handle opened without delete sharing (std syscall). The kernel drops it when
                 the process dies, and no file is written. The attached path of `dross verify` holds it from
                 after the --detach branch until finishVerify returns. A hold that fails warns on stderr and
                 the run goes on.
       contract: - a re-exec'd child takes Hold and is SIGKILLed: if Held still answers true afterwards, the
                   self-clearing test fails; before the kill it must answer true
                 - if `dross verify x` stops holding the lock while measuring, a stub mutation adapter that
                   calls Held(phases/x) from inside Run sees false and the test fails; after the command
                   returns — success and adapter error both — Held must be false
                 - two concurrent Holds on one phase, one released: Held must stay true
                 - if a file appears under .dross/ from holding, the before/after listing in the test differs
                 - lock_windows.go must compile: `GOOS=windows go vet ./internal/verifylock` is red otherwise

  t-3  Make milestone.base settable
       files:    internal/cmd/milestone.go, internal/cmd/milestone_test.go, assets/prompts/milestone.md
       covers:   c-11
       does:     Add milestone.base to milestoneSettablePaths and give milestoneSet a base arm: validateGitRef,
                 refuse milestone/<that version>, refuse a branch with neither a local nor an origin ref, then
                 Save. A branch that is only local is accepted with a note that `milestone complete` targets
                 the main branch until it is pushed. Pull milestonePRBase's "not on origin" test out as
                 baseMissingOnOrigin(repoDir, mainBranch, branch) (missing, known bool) — known is false when
                 git answered anything but exit 0/1, or origin/<main> itself is absent. milestonePRBase uses
                 it. Correct milestone.md §1's "create is its only writer" line.
       contract: - `milestone set v1.2 milestone.base main` (and bare `base`, and with no version argument): if
                   the toml's base is not "main" after it, the test fails
                 - base = a branch that exists nowhere, `milestone/v1.2` on v1.2 itself, or "--upload-pack=x":
                   each must error naming the value; if the toml's bytes change, the test fails
                 - existing TestMilestone…base assertions at milestone_test.go:263 ("must not be settable") are
                   inverted, not deleted: the get half still reads the recorded base back verbatim
                 - if milestonePRBase stops falling back to main when origin lacks the recorded base, the
                   existing milestone_pr_base_test.go cases fail
                 - if milestone.md still says there is no way to set base, a prompt assertion in
                   milestone_test.go fails

  t-4  Merge the roadmap on phase complete
       files:    internal/cmd/roadmap.go (new), internal/cmd/roadmap_test.go (new), internal/cmd/phase.go,
                 internal/milestone/milestone.go
       covers:   c-12
       does:     milestone.Decode([]byte) (cmd may not import the toml codec), roadmapAt(repoDir, ref, version)
                 reading the array with `git show`, and a pure merge3(base, ours, theirs) over phase lists:
                 one side unchanged → the other verbatim; else ours minus what theirs removed, plus theirs'
                 additions placed after their nearest surviving predecessor (at the tail when nothing follows
                 them). phaseComplete, right before the "recording phase completion" auto-commit and only when
                 the reconcile branch is milestone/<v>, finds the landing commit L — the first-parent commit on
                 origin/<base> that added phases/<id>/changes.json — and saves
                 merge3(L, merge3(fork point, L^1, phase tip), current). The fork point is the recorded
                 base_commit, else merge-base(L^1, phase tip); `current` is the working copy, or
                 origin/<base>'s after --recover (which restores the phase's old copy over .dross/). Anything
                 unreadable: one warning line, roadmap untouched, completion still succeeds.
       contract: - the e884881a shape: fork [a,x], milestone gains c → [a,c,x], phase/x squash lands [a,x]. If
                   `phase complete x` leaves milestone/<v> without c, or not [a,c,x], the real-git test fails;
                   the same with --recover from a diverged base
                 - phase/x added y while the milestone added c and the landed copy kept only c: y must be
                   listed after its predecessor, not lost
                 - a phase the milestone removed (b) or renamed (b→b2) after the fork, with the phase's old copy
                   landing: if b is listed again, or b2 is missing, the test fails; mirrored with the phase
                   branch doing the removal
                 - a phase removed from the milestone AFTER x landed must stay removed on completion
                 - the corrected toml must be inside the completion commit: if the tree is dirty after
                   complete, or a second `phase complete x` changes the toml, the test fails
                 - base = main, or no landing commit found: the toml's bytes must not change and exit is 0

Wave 2
  t-5  Name the roadmap's real next step
       files:    internal/cmd/status.go, internal/cmd/status_test.go
       depends:  t-1
       covers:   c-1, c-2, c-8
       does:     With no current phase, suggestNext and the `phase: (none …)` line share one helper over the
                 milestone's phases and phase.Done: first unfinished → `/dross-spec <slug>`; all done →
                 `dross milestone complete <v>` (a milestone already status=complete → `/dross-milestone`, scope
                 the next); no phases or no toml → `/dross-spec --new`; unparseable toml → names the file, no
                 --new. With a pass verdict on a current phase that is not shipped (not phase.Done, not
                 stateShipped, not in t-1's waiting list), status prints
                 `verified:  <phase> passed verify and is not yet shipped`, and spineIdle returns true for a
                 pass only once shipped.
       contract: - roadmap [a(done), b, c], no current phase: if status or reentry says anything but
                   `/dross-spec b`, or the string "--new" appears anywhere in status's output, the test fails;
                   b unscaffolded and b scaffolded both
                 - all of [a, b] done: next: must name `dross milestone complete v1` and no /dross-spec; with
                   `phases = []` it must name `/dross-spec --new`
                 - a milestone toml that does not parse: "--new" in the output fails the test, and exit is 0
                 - pass verdict, no PR: if the verified/not-shipped line is missing or "actions:" prints, the
                   test fails — TestStatusShowsActionsWhenVerifiedPass is inverted to this
                 - status "shipped" in changes.json, or current_phase_status shipped: the not-shipped line must
                   be gone and "actions:" back; PR recorded without shipped status (record pending) still
                   reads as not shipped

  t-6  Name waiting phases in watch
       files:    internal/cmd/watch.go, internal/cmd/watch_test.go, internal/cmd/status.go,
                 internal/cmd/phase_reconcile_test.go, internal/cmd/status_reconcile_test.go,
                 internal/cmd/reentry_signal_truth_test.go, assets/prompts/watch.md,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       depends:  t-1
       covers:   c-3
       does:     The digest gains `waiting` (omitted when empty) from t-1's waitingPhases and one human line
                 per phase; those phases leave `drift`, where a non-current one reads verified_unshipped and
                 earns a false /dross-ship. suggestedCommand takes the list: one → `dross phase complete <id>`,
                 several → `dross phase reconcile`, same rank as today. Delete reconcilableCount; its tests
                 move onto waitingPhases (phase reconcile's own candidate list is unchanged). watch.md
                 documents the field and the missing rank.
       contract: - one merged, uncompleted phase: if `watch --json` omits it from `waiting`, or the human digest
                   does not name it, or suggested_command is not `dross phase complete <id>`, the test fails
                   (today one outstanding phase reads "/dross-status")
                 - if that phase also stays in `drift` as verified_unshipped, the test fails
                 - scaffolded, in-progress and open-PR branches only: a `waiting` key in the JSON or a
                   reconcile/complete suggestion fails the test
                 - TestSuggestPrecedence: complete_unverified and verified_unshipped still outrank a waiting
                   phase, and a waiting phase outranks new issues
                 - if watch.md does not document `waiting`, a prompt assertion in watch_test.go fails

  t-7  Refuse new phases while verify is in flight
       files:    internal/cmd/verify_inflight.go (new), internal/cmd/verify_inflight_test.go (new),
                 internal/cmd/phase.go, internal/cmd/phase_lifecycle.go
       depends:  t-2
       covers:   c-6, c-9
       does:     refuseDuringVerify(root, repoDir) checks, in order: a localstore detached run for any phase;
                 verifylock.Held on any phase dir; the current phase's verify.toml present and not Finalized.
                 Each refusal names the phase and its way out (`dross verify results <p>` /
                 `dross verify status --cancel <p>`; wait or stop that run; fill the verdict, then
                 `dross verify finalize <p>`). A local.toml or verify.toml it cannot read refuses too, naming
                 the file. phaseInsert and phaseCreate (also --no-branch and --adopt) call it before any
                 mkdir, auto-commit or fork. No --force.
       contract: - table over {detached run for a phase that is not current, held foreground lock, current
                   phase's verdict "" / "pending" / "pass" unfinalized} × {insert, create, create --no-branch,
                   create --adopt}: if any proceeds, or the error lacks the verified phase's slug and its
                   exact command, or insert and create word it differently, the row fails
                 - the same table snapshots HEAD, `git branch --list`, `git status --porcelain`, phases/, the
                   milestone toml and state.json before and after: any difference fails — with untracked
                   tests.json + verify.toml present, the 2026-09-22 auto-commit shape
                 - finalized pass/partial/fail, a killed foreground run, and another phase's unfinalized
                   verify.toml must NOT refuse
                 - after `verify status --cancel <p>` on an otherwise idle repo, insert succeeds

  t-8  Warn on a dead base and diverged roadmap
       files:    internal/cmd/milestone_warnings.go (new), internal/cmd/milestone_warnings_test.go (new),
                 internal/cmd/status.go, internal/cmd/milestone.go
       depends:  t-3, t-4
       covers:   c-4, c-5, c-10
       does:     milestoneWarnings(root, repoDir, mainBranch, version) []string, local refs only, no fetch.
                 Base: t-3's baseMissingOnOrigin on a recorded base that is not the main branch, naming the
                 branch and `dross milestone set <v> milestone.base <main>`. Divergence: the working copy's
                 phases against t-4's roadmapAt on milestone/<v>, origin/milestone/<v> and each local
                 phase/<id> that is done neither here nor in its own changes.json; HEAD's own branch is
                 skipped, and on phase/x a missing x is dropped for the two milestone refs only. One line per
                 branch listing the phases only here and only there. Any git or decode failure drops that
                 warning. status prints them under the milestone block; `milestone show` as `# warning:`
                 lines, or on stderr with --json.
       contract: - base = milestone/v1.7 deleted on origin: if status or show omits the branch name or the exact
                   `dross milestone set v1.8 milestone.base main`, the test fails; running that command must
                   then make the warning go away. Base = main, none recorded, or still on origin: no warning
                 - milestone/v1.8 lists c, the copy on phase/x lacks it: the line must name milestone/v1.8 and c;
                   the mirror — phase/y (unfinished) lists y, the milestone checkout lacks it — names phase/y, y
                 - on phase/x with x only on its own copy: naming x against milestone/v1.8 or its origin ref
                   fails; from milestone/v1.8, and from phase/z, x on phase/x must be reported
                 - a phase/d branch whose own record says shipped or complete, holding an old copy: no line
                 - no .git, no origin/main ref, a branch whose toml is garbage, git absent from PATH: status,
                   reentry and milestone show exit 0 with no "warning" — and `show --json` stdout must still
                   parse as JSON when there IS a warning
                 - if status or show fetches, a test with origin's URL made unreachable and a stale tracking
                   ref sees output change or the ref move
```

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 | t-5 |
| c-2 | t-5 |
| c-3 | t-1 (status, reentry), t-6 (watch) |
| c-4 | t-8 (the command it names: t-3) |
| c-5 | t-8 |
| c-6 | t-2, t-7 |
| c-7 | t-1 |
| c-8 | t-5 |
| c-9 | t-2, t-7 |
| c-10 | t-1 (merge), t-8 (base, divergence) |
| c-11 | t-3 |
| c-12 | t-4 |

12/12 covered.

### Checked against today's code
- c-3: status already needs two candidates before it says "reconcile", so one scaffolded branch is silent today;
  two are enough to trigger the false nudge. The merge oracle (`phaseMergeState`) exists and is network-free —
  nothing new is needed, only a filter. `watch` uses the same count.
- c-7: confirmed. `staleVerdict` runs in both the stale: line and `suggestNext`. They also disagree today when
  the PR has merged (stale: prints, next: says complete), and the footer gives a malformed tree the wrong reason.
- c-6: the existing "verify lock" is the HOST's flock (internal/remote); nothing local marks an attached run.
- c-11: `milestone.base` is refused on purpose today, with a test and a prompt line that say so; both change.
- c-8: `phase.Done` counts shipped as done, the same rule the milestone close-out gate uses.

## Judgment calls

- Foreground marker: lock on the phase directory, over a PID file or a lock file — no new artifact, so no
  writers.go entry, ignore seed or stale-PID logic, and spec.toml's inode is not used because a save replaces it.
  Cost: the Windows half can only be compile-checked here.
- Merged-phase test: filter through `phaseMergeState`, over asking the forge — status must not touch the network.
  Cost: a merge more than 40 commits back on the base, or not yet fetched, stays silent (c-10 prefers that).
- `phase reconcile` keeps its permissive candidate list; only the three reporting surfaces narrow. Its gate
  already skips unmerged phases, and it is the fallback when local refs cannot show the merge.
- One merged phase suggests `dross phase complete <id>`, several `reconcile` — kept today's one/many split over
  always naming the batch verb.
- Watch keeps its locked precedence (verify, ship, then waiting); waiting_phases_rank speaks of `next:` only.
- "Base gone" = absent from origin's tracking refs, the second half of milestonePRBase's rule. Rejected adding its
  "already merged" half: that branch still exists, and the half needs a fetch.
- `milestone set milestone.base` accepts a local-only branch with a note, over refusing it: c-11 says "a branch
  that exists". status then reports it as missing from origin, which is true.
- The base warning also shows for a closed milestone (`milestone show v1.8`), over suppressing it: c-4 has no
  exception.
- "Unfinalized" = verify.toml present and `finalized` not set, over reusing pendingVerdicts' empty/pending test:
  a written but unrecorded pass is still an open verify.
- Unreadable local.toml/verify.toml refuses insert/create, over letting it through: proceeding is the incident.
- c-12 uses the recorded fork point, over today's merge-base: if the phase merged the milestone in and lost an
  entry resolving the conflict, the newer base would read that as a deliberate removal. Cost: deleting another
  phase's entry on purpose after such a merge is undone.
- c-12 finds the landing by "the commit that added phases/<id>/changes.json", over patch-id matching — a conflict
  resolution breaks the patch-id, and that is exactly when roadmaps get dropped.
- c-12 failures warn and let completion finish, over refusing: the PR has already merged.
- t-1, t-5, t-6 and t-8 all edit status.go. t-5, t-6 and t-8 stay in wave 2 because none needs another's output;
  run them one at a time, not in parallel.
- t-2 and t-7 are separate, over one task: together they span 9 files and a new package.
- t-6 lists 8 files, six of them tests, prompt or the not_paths guard (the new `waiting` json field), over leaving reconcilableCount behind as dead code.
- No task for README/ARCHITECTURE or telemetry: no criterion names them; ship folds in landmarks.
