Phase ship-loop-hygiene — 10 tasks across 5 waves  (lens: MVP)

Wave 1
  t-1  Read gh JSON from stdout only
       files:    internal/ship/open.go, internal/ship/headpr.go, internal/ship/basepr.go,
                 internal/ship/merged.go, internal/ship/automerge.go, internal/ship/gh_failure_test.go
       desc:     Add one helper in open.go (ghJSON) that runs a screened gh cmd with separate stdout/stderr
                 buffers, decodes stdout only, and on a non-zero exit hands stderr (then stdout) to ghFailed.
                 Switch the four JSON readers to it: gitHubOpenPRByHead, gitHubOpenPRsTargeting,
                 gitHubPRStatus, autoMergeOutcome. Each //dross:taint-cleared marker stays on its decoded value.
                 The arm call (text-matched, not JSON) and ListOpenPRs' quiet exception are untouched.
       covers:   c-1
       contract: - a stub gh that prints valid JSON on stdout plus gh 2.105's "Event subscriptions are in
                   preview" banner on stderr, exit 0 → each of the four readers returns the decoded record and
                   no error (one subtest per reader; CombinedOutput left on any one fails its subtest)
                 - TestGhFailureOutputGoesToStderr gains a stderr-only canary (`echo CANARY >&2; exit 1`): for
                   all four readers the canary is on ghStderr and never in the error
                 - TestGhUnparseableOutputGoesToStderr gains the pr view (status) and autoMergeOutcome cases;
                   garbage on stdout is still "not the JSON it promises"
                 - TestNoSpawnOutputEscapes and TestGhMarkersAreLoadBearing (internal/cmd) still pass — a moved
                   or dropped taint marker in the refactor fails them

  t-3  Name the publish step in complete's error
       files:    internal/cmd/phase_finalize.go, internal/cmd/phase_complete_board_test.go
       desc:     finalizeBoard returns a typed boardPublishError when FinalizePhase succeeded but the
                 board.json commit/route failed; boardNotFinalized branches on it: "<id> is complete and every
                 board card is closed, but publishing board.json failed: <err>" + "Re-run `dross issue phase
                 finalize <id>` to publish it". A card failure keeps today's "board was not finalized" text.
       covers:   c-3, c-9
       contract: - forgejo board fake closes every card, ship.AutoMergePRFunc stubbed to return a
                   not-mergeable error → `dross phase complete` exits non-zero; the error contains
                   "publishing board.json failed" and "dross issue phase finalize <id>" and does NOT contain
                   "board was not finalized"
                 - same run: stderr carries publishChorePR's "chore PR: <url>" line and stdout has no
                   "auto-merge armed" narration (c-9: never reported as armed)
                 - a card the fake refuses to close still yields "its board was not finalized" — a branch that
                   reclassifies card failures as publish failures fails here

  t-4  Adopt an open PR as if ship opened it
       files:    internal/ship/adopt.go, internal/ship/adopt_test.go, internal/cmd/ship.go,
                 internal/cmd/ship_test.go, internal/cmd/hermetic_env_test.go
       desc:     New ship.AdoptPR(opts, n) + AdoptPRFunc seam. GitHub: `gh pr edit --title T --body B
                 [--add-reviewer R]... -- n`, then `gh pr ready -- n` unless opts.Draft; other providers return
                 ErrAdoptUnsupported. ship.go's provider-hit branch (record had no PR) calls it with the
                 already-resolved opts (explicit --body/--body-file win), narrates that it replaced the title
                 and body (+ reviewers line); ErrAdoptUnsupported narrates a warning; any other error fails ship
                 before the record is written. TestMain stubs AdoptPRFunc; the never-dials registry gains it.
       covers:   c-4
       contract: - TestAdoptPRArgv: argv by index is ["pr","edit","--title",T,"--body",B,"--add-reviewer",
                   "alice","--","17"] then ["pr","ready","--","17"]; a body of "--draft" stays in its value slot
                 - opts.Draft=true → no `pr ready` call (scripted gh fails the test on an extra call)
                 - ship test: FindOpenPRByHeadFunc returns #17, changes.json has no PR → AdoptPRFunc called once
                   with the generated title, a body with no `.dross/` lines, Draft=false and remote.reviewers;
                   output contains the "replaced" narration
                 - `--body-file x.md` → AdoptPRFunc receives x.md's content, not the generated body
                 - re-run with the PR already in changes.json → AdoptPRFunc never called (stub fails if it is)
                 - AdoptPRFunc error → ship exits non-zero and changes.json still records no PR, so a re-run
                   retries the adoption
                 - TestHermeticBranchProtection_NeverDials fails if AdoptPRFunc is left at its gh default;
                   TestNoRawGhCommandCallOutsideTheSeam still passes (adopt goes through screenedGH)

  t-5  Add LabelDeleter; YouTrack and Jira impls
       files:    internal/forge/forge.go, internal/forge/youtrack.go, internal/forge/jira.go,
                 internal/forge/youtrack_test.go, internal/forge/jira_test.go
       desc:     Optional capability `LabelDeleter { DeleteLabel(name string) (deleted bool, err error) }`
                 beside StateWriter, plus sentinel ErrFreeTextLabels. YouTrack: look the tag up in loadTags;
                 absent → (false, nil) with no write; present → DELETE /api/tags/{id} and drop it from the
                 cache. Jira: (false, ErrFreeTextLabels), no HTTP. Compile-time assertions for both.
       covers:   c-5, c-6
       contract: - YouTrack httptest: tag present in GET /api/tags → exactly one DELETE /api/tags/<id>, returns
                   true; a second DeleteLabel on the same client returns false with zero new requests
                 - tag absent from the index → (false, nil) and zero DELETE requests (c-8's "changes nothing")
                 - DELETE answering 500 → error naming the tag, deleted=false
                 - Jira httptest server records zero requests; errors.Is(err, forge.ErrFreeTextLabels)
                 - `var _ LabelDeleter = (*YouTrackClient)(nil)` / `(*JiraClient)(nil)` — dropping the method
                   fails the build

  t-7  Make board.json links the card identity
       files:    internal/boardsync/finalize.go, internal/boardsync/reap_catchup.go,
                 internal/boardsync/finalize_test.go, internal/boardsync/reap_catchup_test.go,
                 internal/boardsync/reap_discover_test.go
       desc:     Helper phaseFullyLinked(ctx, id, plan): plan present AND board.json links the phase card and
                 every plan task. When true, missingFor skips its ListIssues and FinalizePhase takes strays from
                 the phase's board.json task links instead of labelledTaskCards. Otherwise today's label lookup
                 runs (an unlinked card's tag is never collected, so it stays findable).
       covers:   c-7
       contract: - faultBoard whose cards carry no dross/phase: or dross/task: labels (post-collection) with
                   board.json linking all → FindMissing returns nothing and the fake saw zero ListIssues calls
                   filtered on an identity label
                 - FinalizePhase on that board: callsOf("CreateIssue") is empty — a lookup-then-create path
                   that mints a duplicate fails here
                 - Discover over the same board (linked cards, one still open) lists none unclassifiable
                 - a plan task with no board.json link still triggers the label lookup and links its labelled
                   card instead of creating one; TestFindMissingSkipsWhatExists and TestFinalizeWithoutPlan
                   stay green unchanged

Wave 2
  t-2  Retry the arm on 'not mergeable', bounded   (depends t-1)
       files:    internal/ship/automerge.go, internal/ship/automerge_test.go
       desc:     In AutoMergePR, a refusal mentioning "not mergeable" sleeps through a package seam
                 (armRetryDelays, ~1 min total, sleep var for tests) and re-arms; success → autoMergeOutcome;
                 "clean status" mid-retry → mergeDirectly; any other refusal stops at once. Past the last delay
                 → error wrapping new ErrArmNotMergeable naming PR #n and the attempt count; result zero-valued.
       covers:   c-2, c-9
       contract: - scripted gh: "not mergeable" ×2 then exit 0 + view {autoMergeRequest:{}} → AutoEnabled,
                   exactly 3 arm calls, sleep seam called twice, no real sleep
                 - "not mergeable" then view state MERGED after a successful arm → Merged
                 - "not mergeable" on every attempt → after len(armRetryDelays)+1 arm calls the error is
                   ErrArmNotMergeable naming #12, AutoEnabled=false, Merged=false; a further scripted reply
                   unconsumed proves no extra attempt
                 - "not mergeable" then "auto merge is not allowed" → ErrAutoMergeUnavailable, no third call
                 - a test pins sum(armRetryDelays) ≤ 2m — growing the bound into a hang fails it

  t-6  DeleteLabel on GitHub, forge Client, ADO   (depends t-5)
       files:    internal/forge/github.go, internal/forge/forge.go, internal/forge/azureboards_items.go,
                 internal/forge/github_test.go, internal/forge/forge_test.go,
                 internal/forge/azureboards_items_test.go
       desc:     GitHub: DELETE /repos/{o}/{r}/labels/{PathEscape(name)}, 404 → (false, nil). Forge Client:
                 paged label index (loadLabels today reads one ?limit=100 page) → forgejo/gitea DELETE
                 /repos/{o}/{r}/labels/{id}, gitlab DELETE /projects/{id}/labels/{id}; absent → (false, nil),
                 drop from labelIDs. ADO: DELETE {project}/_apis/wit/tags/{escaped}, 404 → (false, nil).
                 Compile-time LabelDeleter assertions for all three.
       covers:   c-5, c-6
       contract: - GitHub stub: the DELETE path is /repos/o/r/labels/dross%2Fphase%3Ap — an unescaped name
                   hits /labels/dross/phase:p and fails the path assertion; 404 → (false, nil)
                 - forgejo and gitea: id 7 from GET /labels → DELETE /repos/o/r/labels/7; gitlab →
                   DELETE /projects/<id>/labels/7; absent label → zero DELETEs
                 - a label first listed on page 2 of GET /labels is found and deleted (one-page index fails)
                 - ADO stub: DELETE .../_apis/wit/tags/<escaped>?api-version=…; 404 → (false, nil)
       precond:  {run = "grep -c 'type LabelDeleter interface' internal/forge/forge.go", min = 1}

Wave 3
  t-8  Collect a completed phase's minted tags   (depends t-5, t-6, t-7)
       files:    internal/boardsync/tags.go, internal/boardsync/tags_test.go, internal/boardsync/finalize.go,
                 internal/boardsync/doubles_test.go, internal/cmd/issue_task_close_test.go,
                 internal/cmd/ado_board_fake_test.go, internal/cmd/phase_complete_board_test.go
       desc:     CollectPhaseTags(ctx, id, apply) → TagReport{Collect, Kept []TagItem{Tag, Why}}. Candidates:
                 PhaseLabel + TaskLabel per plan task + task labels on cards from ONE ListIssues(all,
                 PhaseLabel). Collectable only when board.json links every card carrying the tag; else kept,
                 naming the unlinked keys. apply → LabelDeleter per tag; no LabelDeleter → error naming the
                 provider; ErrFreeTextLabels → one recorded no-op line. FinalizePhase runs it (apply) only when
                 every card reached terminal. faultBoard + both cmd HTTP fakes (forgejo taskCloseFake, ADO)
                 learn label DELETE so the cmd suite stays green in this same commit.
       covers:   c-5, c-8
       contract: - phase card + 2 linked task cards → after FinalizePhase, DeleteLabel called for exactly
                   dross/phase:p, dross/task:p/t-1, dross/task:p/t-2; a dross/phase:other tag survives
                 - one card carrying dross/task:p/t-2 absent from board.json → that tag and dross/phase:p are
                   kept and reported naming the card key; dross/task:p/t-1 is still collected
                 - FinalizePhase twice: the second run makes zero Create/Update/Close/DeleteLabel calls and
                   board.json is byte-identical (c-8)
                 - a card that fails to close → zero DeleteLabel calls (no collection after partial success)
                 - fake answering ErrFreeTextLabels → FinalizePhase returns nil and prints one free-text line
                 - TestCompleteFinalizesTheBoard: after `dross phase complete` the forgejo fake holds no
                   dross/phase:<id> or dross/task:<id>/ label (c-5)
                 - TestCompleteRerunIsReadOnly: the re-run sends zero DELETE/POST/PATCH requests and opens no
                   chore PR (OpenPRFunc stub fails if called) (c-8)
                 - phase_complete_board_ado_test's complete run fails on an unrouted DELETE _apis/wit/tags
                   unless the ADO fake answers it
       precond:  {run = "grep -c 'ErrFreeTextLabels' internal/forge/jira.go", min = 1}

Wave 4
  t-9  Add the tag lane to issue reap   (depends t-8)
       files:    internal/boardsync/tags.go, internal/boardsync/reap.go, internal/cmd/issue_reap_cmd.go,
                 internal/cmd/issue_reap_cmd_test.go
       desc:     ReapPlan.Tags; FindCollectableTags(ctx, namespaces) walks complete phases (scoped by
                 catchUpInScope) running CollectPhaseTags dry. printReapPlan prints "Tags (N collectable, M
                 kept)" with each tag's record ("phases/<id>/changes.json status=complete; board.json links
                 <keys>"); --apply deletes after Apply/ApplyMissing. Long help names the lane; Short and flags
                 unchanged, so cmd/dross/testdata/cli_tree.txt is untouched.
       covers:   c-6
       contract: - dry run over two complete, fully linked phases lists their tags each with "status=complete"
                   and the linked keys, and the fake records zero DeleteLabel calls
                 - --apply deletes exactly the listed tags; a second --apply lists none and deletes nothing
                 - an in-progress phase's tags are never listed
                 - --namespace Quicks lists no tags; --namespace tasks (any case) does
                 - the cli_tree.txt golden test fails if a flag or Short line was added
       precond:  {run = "grep -c 'func CollectPhaseTags' internal/boardsync/tags.go", min = 1}

Wave 5
  t-10 Drain DRO's tag pile via reap   (depends t-9)
       files:    (operational — no repo file; board.json only if catch-up writes links)
       desc:     After `make install`, run `dross issue reap` (dry) against DRO, show the user the tag section,
                 then `--apply` on their yes, then the dry run again. Kept tags are reported, not forced.
       covers:   c-6
       contract: - first dry run lists > 0 collectable tags; the post-apply dry run lists 0 collectable —
                   a lane that dry-runs but never deletes leaves the count unchanged and fails this
                 - YouTrack GET /api/tags?query=dross/ count drops by exactly the applied count; every
                   remaining dross/phase: or dross/task: tag is one the plan named as kept
       precond:  {run = "dross issue reap --help | grep -ci tag", min = 1}

## Coverage

| criterion | tasks |
|---|---|
| c-1 | t-1 |
| c-2 | t-2 |
| c-3 | t-3 |
| c-4 | t-4 |
| c-5 | t-5, t-6, t-8 |
| c-6 | t-5, t-6, t-9, t-10 |
| c-7 | t-7 |
| c-8 | t-8 (t-5/t-6 absent-tag no-write behaviour underpins it) |
| c-9 | t-2 (bound + typed error), t-3 (complete names PR + recovery, never "armed") |

All 9 criteria covered.

## Judgment calls

- c-1 scope = the four gh calls that json.Unmarshal (head/base lookups, PR status, autoMergeOutcome); rejected converting the arm/merge/comment/create calls, because they are text-matched or URL-scraped, not JSON, and the criterion names JSON parses.
- ListOpenPRs keeps its deliberate quiet exception (stderr discarded, pinned by an existing test); rejected surfacing its stderr, because it already reads stdout only and its watch-digest caller is designed silent — flagging for the judge as the one reading of c-1's "stderr surfaced" this plan does not change.
- c-9's recovery command is `dross issue phase finalize <id>` (re-routes the chore commits, joins the open PR, re-arms); rejected naming a raw `gh pr merge --auto`, because finalize is provider-neutral and is the proven heal for DRO-872.
- c-9's message lives in boardNotFinalized, not in publishChorePR, because publishChorePR is shared with ship/milestone and does not know the phase id; the chore PR URL keeps its existing stderr line rather than entering the error (gh-derived text stays out of errors, per the taint audit).
- Arm retry lives in ship.AutoMergePR (every caller benefits) with a sleep seam, not in chorepr.go; rejected "push both chore commits before one arm" from the deferred note, because it narrows the race without removing it.
- c-4 is GitHub-only, with ErrAdoptUnsupported narrated on the other providers; rejected per-provider PR-edit REST for forgejo/gitlab/bitbucket/ADO, because the defect and this repo are GitHub and four edit APIs is speculative scope — the judge should widen this if c-4 is read as provider-universal.
- Adopt failure fails ship before the record is written (re-run re-finds and re-adopts); rejected the non-fatal "Warning" path ship uses for reviewer failures, because once the PR is recorded no later run would ever adopt it again.
- card_identity applied as "skip the label lookup when board.json links the phase and every plan task"; rejected skipping lookups unconditionally for every complete phase, because a phase whose links died with its branch would then read as missing and catch-up would mint duplicates — exactly the decision's stated risk.
- Tag collection runs inside boardsync.FinalizePhase (so complete, finalize re-runs and reap catch-up all collect) only after a fully successful finalize; rejected a separate cmd-level step, which catch-up would bypass.
- DeleteLabel returns (deleted bool, err) and absent tags issue no write; that is what makes c-8's "changes nothing" hold without a separate idempotency layer.
- Jira's "recorded no-op" is a sentinel (ErrFreeTextLabels) that collection narrates once; rejected leaving Jira off the interface, because the locked decision wants it recorded and tested.
- Provider work split by wave, not by provider: t-5 (interface + YouTrack, the live pile, + Jira) then t-6 (GitHub + forge Client + ADO); rejected one task per provider (5 tasks) as speculative structure, and one task for all (11 files) as too large.
- t-8 carries the cmd HTTP fakes' label-DELETE routes (7 files, over the 5-file guide) because collection inside FinalizePhase reddens every cmd complete/finalize test the moment it lands; a separate fake task would be structure with no criterion of its own.
- Backfill is a reap plan section scoped by the existing Phases/Tasks namespaces, no new namespace value or flag, and not journaled in reap-log.json (like catch-up creations); rejected a "Tags" namespace, which would need a board.Board field to pass ValidateReapNamespaces.
- t-10 (live drain on DRO) kept as a task because c-6's text is the pile draining, not the lane existing; it is pair-gated on the user's yes before --apply.
- No README / prompt / cli_tree.txt edits: no flag, verb or Short line changes anywhere in the plan.
