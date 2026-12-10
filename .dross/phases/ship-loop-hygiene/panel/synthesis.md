# ship-loop-hygiene — panel synthesis

Inputs: risk.md (16 tasks / 4 waves), mvp.md (10 / 5), verification.md (15 / 4). I checked the claims below against the source (read-only):

- **gh JSON readers.** There are exactly 4 `CombinedOutput` + `json.Unmarshal` gh sites: headpr.go:60, basepr.go:70, merged.go:78 and automerge.go:107 (`autoMergeOutcome`). `ghAPI` (rulesets.go/prcomments.go) and `gitHubOpenPRs` (openprs.go) already decode stdout only.
- **Label listings are single-page.** forge `loadLabels` is `?limit=100` (forge.go:499) and GitHub `listLabelNames` is `?per_page=100` (github.go:187), which feeds `FilterKnownLabels`. GitHub and forge `ListIssues` read one page of 50.
- **YouTrack tags.** The index is `/issueTags`, read through `ytPaged`, which is already paged (youtrack.go:711). **mvp's `/api/tags` endpoint is wrong.**
- **Link dropped on any read failure.** `ResolvePhaseIssue` drops the board.json link on any `GetIssue` failure and re-resolves by label (phase.go:31-36). A transient error after collection would therefore mint a duplicate.
- **`missingFor` already counts links.** It ORs board.json links with label hits (reap_catchup.go:110-121), so collection only makes its `ListIssues` wasted, not wrong.
- **`Discover` already skips linked cards.** It skips any card where `ctx.Board.IsLinked(key)` holds (reap_discover.go:121), so linked cards never become unclassifiable. The drafts' Discover contracts are regression pins, not new code.
- **Three chore-PR arm sites in complete.** They are phase.go:522 (early), phase.go:736 (record) and phase_finalize.go:39 (board). `publishChorePR` is shared with ship.go:338, milestone.go:1172 and ship_recover.go.
- **`FindOpenPRByHead` covers all 5 ship providers** (headpr.go:27-37), so adoption already *fires* on all 5.
- **Draft is a real boolean** on Bitbucket and ADO, and a title prefix on forgejo/gitea/gitlab.
- **`ReapPlan` lives in internal/boardsync/reap.go.** The tag lane needs a field there.
- **The hermetic seam registry exists:** `TestHermeticBranchProtection_NeverDials`, internal/cmd/hermetic_env_test.go:169.

## Scores

| draft | criteria coverage | test-contract specificity | granularity | wave correctness |
|---|---|---|---|---|
| risk | 9/9, deepest. c-9 is handled on all three complete routes. c-7 covers transient GetIssue errors and the re-mint on reopen. c-4 covers all 5 providers. It misses `labelledTaskCards` still label-querying a complete phase. | Very high. Every contract is a named fixture, an exact count and a red-if clause (gh timeout, %2F paths, page-3 labels, foo vs foo-bar). | Good. Max 5 files (t-1, of which 2 are new). Gitea has no explicit stub, though tag_providers wants one per provider. | One gap: t-13's ADO-fake contract needs t-8 (ADO DeleteLabel) but only depends on t-2/t-10. Otherwise correct, and 4 waves is tight. |
| mvp | 9/9 on paper, thin in practice. c-4 is GitHub-only, so it is false on 4 providers that do adopt. c-7 misses the transient-GetIssue duplicate and the finalizeCard re-mint. c-9 is handled on the board route only. | High where present (argv-by-index, sum(delays) ≤ 2m). Its YouTrack contract asserts the wrong endpoint (`/api/tags`). | Weak. t-8 is 7 files across boardsync and cmd. t-6 is 6 files. t-4 is 5 files across 2 layers. | Correct deps. 5 waves only because of the live drain. It collects inside FinalizePhase, *before* board.json is published. |
| verification | 9/9, strong. Its c-7 tests use a no-tag fixture, so c-7 is provable without deletion. It adds an apply-time recheck and a recovery that actually recovers. | Highest. AST guard naming the func, wall clock < 1s, apply-time recheck, a test that the `ListIssues` count equals the phase count, and a provider registry test. | Mixed. t-1 is 7 files (mechanical, justified). t-10 is 7 files across boardsync, reaplog and cmd testdata, which is over the limit. t-4 is 6 files. | Correct. Its collection step's order relative to the board.json publish is unstated. |

**Skeleton: risk.** It is the only draft that is correct on all three things that are expensive to get wrong:

- it collects tags only after board.json reaches origin;
- it reports arm exhaustion on every complete route;
- it closes both duplicate-mint paths in c-7 (a transient GetIssue error, and finalizeCard re-adding tags).

It also has the cleanest file spread. Verification is a close second and supplies most of the grafted contracts.

## Merged plan

```
Phase ship-loop-hygiene — 18 tasks across 5 waves

Wave 1
  t-1  Read gh JSON from stdout only                                         [risk; contracts +mvp+verification]
       files:    internal/ship/ghrun.go (new), internal/ship/ghrun_test.go (new),
                 internal/ship/headpr.go, internal/ship/basepr.go, internal/ship/merged.go
       covers:   c-1
       desc:     Add ghOutput(what, args...) on screenedGH. It keeps stdout and stderr in separate buffers and
                 decodes stdout only. On failure it sends stderr, then stdout, through ghFailed and returns a
                 *ghError holding both streams. Convert the 3 JSON readers: pr list --head, pr list --base and
                 pr view state. Add a source guard: no non-test internal/ship func may both call
                 CombinedOutput and json.Unmarshal. automerge.go stays allowlisted until t-6. Keep every existing
                 test name (TestNoTestLost / cli_surface/tests_before.txt). Each //dross:taint-cleared marker
                 stays on its decoded value.
       contract: - fake gh prints valid JSON on stdout plus gh 2.105's "Event subscriptions are in preview" banner
                   on stderr, exit 0 → gitHubOpenPRByHead, gitHubOpenPRsTargeting and gitHubPRStatus each decode
                   their value (one subtest per reader; one still parsing merged streams fails its subtest)
                 - fake gh writes CANARY to stderr only, exit 1 → each error names its subcommand + "exit status 1";
                   CANARY is on ghStderr and never in the error
                 - stubFailingGH (canary on stdout, exit 1) → TestGhFailureOutputGoesToStderr green unchanged
                 - garbage on stdout for gitHubPRStatus → still printed, and the error is the fixed "not the JSON it
                   promises" prose (verification)
                 - adding `.CombinedOutput()` + json.Unmarshal to merged.go → TestGhJSONReadersNeverMergeStreams
                   fails, naming the func (verification: func-level, not file-level)
                 - TestNoRawGhCommandCallOutsideTheSeam, TestNoSpawnOutputEscapes and TestGhMarkersAreLoadBearing
                   stay green (a moved or dropped taint marker fails them) (mvp+verification)
       depends:  —

  t-2  Name the failed finalize step                                         [risk+verification]
       files:    internal/cmd/phase_finalize.go, internal/cmd/phase_complete_board_test.go
       covers:   c-3
       desc:     finalizeBoard returns a typed finalizeStepError{Step, Err}. Steps: "close cards" (FinalizePhase),
                 "commit board.json" (autoCommitDrossDirt) and "publish board.json" (routeBaseChores). t-13 adds
                 "collect tags". boardNotFinalized becomes a classifier:
                   - cards failed → today's text
                   - only commit/publish failed → "<id> is complete and every board card is closed, but publish
                     board.json failed: … — re-run `dross issue phase finalize <id>`"
                   - both failed → both named
                 The recovery-cookbook entry moves to t-17.
       contract: - HTTP board fake closes every card; ship.OpenPRFunc (chore PR) stubbed to fail → the error contains
                   "publish board.json" and "dross issue phase finalize x", does NOT contain "was not finalized",
                   and the fake shows every card terminal
                 - a card refused (taskCloseFake.refuse) with publish fine → still "board was not finalized" (red if
                   every failure is now called publish)
                 - card refused AND publish failing → the message names the card key and the publish step
                 - TestCompleteBoardFailureKeepsCompletion and TestCompleteUnreachableBoardNamesRetry stay green
       depends:  —

  t-3  Resolve complete-phase cards by board.json link                       [risk; contract +verification]
       files:    internal/boardsync/phase.go, internal/boardsync/task.go,
                 internal/boardsync/reap_catchup.go, internal/boardsync/card_identity_test.go (new)
       covers:   c-7
       desc:     For a phase whose changes.json reads complete:
                   - ResolvePhaseIssue and resolveTaskIssue return the linked key with no label lookup
                   - a GetIssue transport error is returned as an error. Only a 404 drops the link; there is no
                     fallback to label or title adoption
                   - missingFor skips its ListIssues when board.json links the phase card and every plan task
                 Unlinked artefacts keep the label fallback. See the card_identity disagreement below.
       contract: - complete phase, link present, faultBoard GetIssue → 503 → FinalizePhase returns an error,
                   board.json still links the key, CreateIssue count == 0 (red under today's DeletePhase + fallback)
                 - complete, fully linked phase whose tracker cards carry no identity labels (the "already
                   collected" fixture) → FindMissing returns nothing and makes 0 ListIssues calls
                 - complete phase, phase card linked, one plan task unlinked → missingFor still label-looks-up and
                   finds the labelled card (no duplicate in Missing)
                 - in-flight phase with a dead link → today's re-resolve unchanged (existing phase.go tests green)
       depends:  —

  t-4  Never re-mint a collected identity tag                                [risk; +verification/mvp strays]
       files:    internal/boardsync/finalize.go, internal/boardsync/reap_undo.go,
                 internal/boardsync/remint_test.go (new)
       covers:   c-7, c-8
       desc:     - finalizeCard / finalizePlanTask: for a card resolved through a board.json link, `want` carries
                   only the marker and status. mergeLabels keeps the identity labels a card still has and adds
                   none. A card created at finalize still gets its identity labels.
                 - For a complete phase, labelledTaskCards is replaced by board.json task links the plan does not
                   list (verification t-4 / mvp t-7), so no dross/phase: ListIssues runs there.
                 - reap --undo strips dross/phase: and dross/task: labels of complete, linked phases from
                   PriorLabels before relabelling.
       contract: - linked card, tags already collected, reopened by a human → re-run FinalizePhase closes it and the
                   UpdateIssue label set holds no dross/phase:x or dross/task:x/* (red while want lists PhaseLabel)
                 - linked card still carrying its tags (first finalize) → the tags survive the update
                 - card created during finalize → CreateIssue labels include PhaseLabel and TaskLabel
                 - FinalizePhase re-run on the collected fixture → 0 CreateIssue and 0 ListIssues (verification)
                 - undo of a ledger whose PriorLabels hold dross/phase:x for a complete, linked phase → labels
                   written without it; the same ledger for an in-flight phase → restored verbatim
       depends:  —

  t-5  Add the LabelDeleter capability, forge REST backend                   [risk; +mvp asserts, +verification gitea]
       files:    internal/forge/labels.go (new), internal/forge/forge.go, internal/forge/labels_rest_test.go (new)
       covers:   c-5, c-6
       desc:     An optional capability beside StateWriter, kept off BoardClient:
                   - ListLabelNames(prefix) ([]string, error)
                   - DeleteLabel(name) (deleted bool, err error)
                   - a LabelsVanish marker for no-op backends
                 On forgejo/gitea/gitlab Client:
                   - loadLabels is fully paged (today it reads one `?limit=100` page)
                   - delete by id (forgejo/gitea) or by escaped name (gitlab)
                   - 404 → (false, nil)
                   - evict the labelIDs entry, and resolveLabelIDs re-creates a label deleted after the cache
                     loaded
                 Add a compile-time `var _ LabelDeleter = (*Client)(nil)`.
       contract: - forgejo stub with 250 labels on 3 pages → ListLabelNames("dross/phase:") includes the page-3
                   match (red on one page)
                 - gitea stub: DeleteLabel sends DELETE /repos/o/r/labels/<id>; gitlab: DeleteLabel("dross/task:
                   foo/t-1") hits the label path with "/" as %2F (exact paths asserted; one stub per dialect, as
                   locked tag_providers wants)
                 - DELETE 404 → (false, nil); 403 → error naming the label; absent label → 0 DELETEs
                 - after DeleteLabel, CreateIssue with that label POSTs /labels again (no stale id)
                 - ListLabelNames("dross/task:foo/") never returns "dross/task:foo-bar/t-1"
       depends:  —

Wave 2
  t-6  Retry the chore-PR arm while not mergeable, bounded                   [risk; +verification wall-clock]
       files:    internal/ship/automerge.go, internal/ship/automerge_test.go
       covers:   c-1, c-2, c-9
       desc:     arm, view and direct-merge go through ghOutput (t-1); autoMergeOutcome is the 4th JSON reader;
                 the guard allowlist drops automerge.go. On "Pull Request is not mergeable" (read from stderr and
                 stdout):
                   - re-read the PR: MERGED → Merged; autoMergeRequest set → AutoEnabled
                   - otherwise armSleep(backoff) and retry, up to armAttempts within armMaxWait
                 Exhaustion returns ErrArmNotMergeable{PR}: it carries the PR number, never gh text, and is NOT
                 ErrAutoMergeUnavailable. Any other refusal returns at once. Each gh arm or view call has a timeout
                 seam.
       contract: - not-mergeable ×2, then arm OK + view armed → AutoEnabled, 3 arm calls, 2 fake sleeps
                 - not-mergeable, then view MERGED → Merged and no further arm call
                 - always not-mergeable → exactly armAttempts arm calls, then errors.Is(err, ErrArmNotMergeable)
                   && !errors.Is(err, ErrAutoMergeUnavailable); zero-valued result; sum(fake sleeps) ≤ armMaxWait;
                   test wall clock < 1s (verification)
                 - "Auto merge is not allowed" → 1 call, ErrAutoMergeUnavailable; "clean status" → direct-merge;
                   "Could not resolve to a PullRequest" → 1 call, plain error, no retry
                 - "not mergeable" only on stderr, empty stdout → still retried
                 - gh stub sleeping past the shortened arm timeout → timeout error, no hang
                 - banner on stderr + valid view JSON → autoMergeOutcome decodes (c-1's 4th reader)
       depends:  t-1
       precond:  {run = "grep -c 'func ghOutput' internal/ship/ghrun.go", min = 1}

  t-7  Collect labels on YouTrack; record a no-op on Jira                    [risk; +mvp contract]
       files:    internal/forge/youtrack.go, internal/forge/jira.go,
                 internal/forge/labels_youtrack_test.go (new), internal/forge/labels_jira_test.go (new)
       covers:   c-5, c-6
       desc:     YouTrack:
                   - ListLabelNames from the paged /issueTags index (ytPaged)
                   - DeleteLabel → DELETE /api/issueTags/{id}; 404 → false; evict the tagIDs entry
                   - ensureTag/applyTags re-create a tag deleted after loadTags
                 Jira: DeleteLabel returns LabelsVanish with zero HTTP requests.
                 Compile-time assertions for both.
       contract: - stub with tags on 2 pages → DeleteLabel of a page-2 name sends DELETE /api/issueTags/<that id>
                 - a second DeleteLabel of the same name on the same client → (false, nil), 0 new requests (mvp)
                 - tag deleted server-side after loadTags → CreateIssue with that tag re-creates it via POST
                   /issueTags instead of failing on the dead id
                 - DELETE 404 → (false, nil); 403 → error
                 - Jira: httptest request counter == 0, and the result is the LabelsVanish marker
       depends:  t-5

  t-8  Collect labels on GitHub and Azure Boards                             [risk; +mvp asserts, +verification ledger]
       files:    internal/forge/github.go, internal/forge/azureboards_tags.go (new),
                 internal/forge/labels_github_test.go (new), internal/forge/azureboards_tags_test.go (new)
                 companion (lockstep, only if a package-level json-tagged type is added):
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       covers:   c-5, c-6
       desc:     GitHub:
                   - paged label listing; this also fixes listLabelNames' single page, which FilterKnownLabels
                     reads before ListIssues
                   - DELETE /repos/o/r/labels/{PathEscape(name)}
                 ADO:
                   - GET _apis/wit/tags
                   - DELETE _apis/wit/tags/{escaped}?api-version=<configured>
                 404 → false on both. Compile-time assertions. Prefer a function-local decode struct so no
                 not_paths row is needed.
       contract: - GitHub stub with 150 labels on 2 pages → ListIssues filtered by a page-2 identity label returns
                   its issue (red today: FilterKnownLabels drops it)
                 - DeleteLabel("dross/phase:x") sends a path containing "dross%2Fphase"; 404 → (false, nil); 500 →
                   error naming the tag
                 - ADO DeleteLabel hits /_apis/wit/tags/dross%2Fphase… with the configured api-version; 404 →
                   (false, nil)
                 - TestEveryPathShapedFieldIsDeclared stays green
       depends:  t-5

  t-9  Add ship.AdoptPR with the GitHub backend                              [risk; contract +mvp]
       files:    internal/ship/adopt.go (new), internal/ship/adopt_test.go (new)
       covers:   c-4
       desc:     AdoptPR(opts, n) → AdoptResult{BodyReplaced, MarkedReady, Reviewers}. On GitHub:
                   - `gh pr view --json isDraft -- n` through ghOutput
                   - `gh pr edit --title T --body B [--add-reviewer r]… -- n`
                   - `gh pr ready -- n` only when the PR is a draft and !opts.Draft
                 A reviewer failure is a non-fatal warning returned beside the result. Providers not yet wired
                 return ErrAdoptUnsupported until t-11. Adds the AdoptPRFunc seam.
       contract: - argv by index: ["pr","edit","--title",T,"--body",B,"--add-reviewer","alice","--","17"]; title
                   "--json" and body "--draft" stay in their value slots (mvp+risk)
                 - draft PR + Draft=false → one `pr ready`; Draft=true → never; already ready → never (a re-adopt
                   makes no failing call)
                 - Reviewers nil → no --add-reviewer; reviewer failure → title/body still applied, warning returned
                 - `pr edit` exits 1 → error "gh pr edit #n", gh stderr on ghStderr, `pr ready` never spawned
                 - body carrying a token → secretscan refuses before any gh spawn
       depends:  t-1

  t-10 Collect a complete phase's tags safely                                [risk; +verification recheck]
       files:    internal/boardsync/collect.go (new), internal/boardsync/collect_test.go (new),
                 internal/boardsync/doubles_test.go
       covers:   c-5, c-7
       desc:     CollectPhaseTags(ctx, phaseID, dryRun) → CollectReport{Deleted, Kept[{tag, card, why}], Noop}:
                   - refuse unless changes.json reads complete
                   - tag set = PhaseLabel ∪ ListLabelNames(TaskLabel(id,"")) ∪ plan and board.json task tags
                   - per present tag: ListIssues(State all, [tag])
                   - delete only when every carrier is board.json-linked as this phase's phase or task card;
                     otherwise keep it and name the card
                   - a listing error or a page-full result → keep, "listing may be truncated"
                   - re-check carriers right before each delete (verification)
                   - no LabelDeleter → error; LabelsVanish → recorded no-op
                   - record-and-continue on per-tag failures
                 faultBoard gains a LabelDeleter that strips the label from its cards.
       contract: - unlinked duplicate phase card carries dross/phase:x → kept, report names it, 0 DeleteLabel for it
                 - carrier linked under phase y → kept
                 - listing returns exactly the page limit → kept "listing may be truncated"
                 - collecting foo never deletes dross/phase:foo-bar or dross/task:foo-bar/t-1
                 - phase not complete → error, 0 DeleteLabel calls
                 - tag absent from the index → 0 DeleteLabel calls for it
                 - apply-time recheck: the fake adds an unlinked carrier after planning → that tag kept, 0 deletes
                   (verification)
                 - one DeleteLabel error → the others still deleted, and the error names the failed tag
                 - c-7 round trip on faultBoard: FinalizePhase → CollectPhaseTags → FindMissing empty; a second
                   FinalizePhase makes 0 Create/Update/Close; Discover yields no candidate or unclassifiable card
       depends:  t-3, t-4, t-5
       precond:  {run = "grep -c 'LabelDeleter interface' internal/forge/labels.go", min = 1}

Wave 3
  t-11 Adopt PRs on the REST ship providers                                  [risk; +verification bitbucket/all-5]
       files:    internal/ship/adopt_rest.go (new), internal/ship/adopt_rest_test.go (new)
       covers:   c-4
       desc:     - forgejo/gitea: PATCH pulls/{n} title/body, then requested_reviewers
                 - gitlab: PUT merge_requests/{iid} title/description/reviewer_ids (gitlabReviewerIDs)
                 - bitbucket: PUT title/description/draft/reviewers (draft is a real boolean)
                 - ADO: PATCH title/description/isDraft, then one adoAddReviewer per reviewer
                 On the title-prefix forges, strip "Draft:"/"WIP:" unless opts.Draft; prefix "Draft: " when set.
       contract: - gitlab MR "Draft: placeholder", Draft=false → PUT title == generated title, no prefix;
                   Draft=true → "Draft: <generated>"
                 - forgejo "WIP: x" → PATCH title without the prefix
                 - bitbucket draft PR, Draft=false → PUT carries draft:false (verification)
                 - ADO Draft=false → isDraft:false; Draft=true → no isDraft:false; 2nd reviewer PUT even when the
                   1st fails, and the warning names the rejected reviewer
                 - every stub asserts body/description == opts.Body (red if the placeholder survives)
                 - AdoptPR on each of the 5 providers no longer returns ErrAdoptUnsupported (verification)
       depends:  t-9

  t-12 Fail complete naming the unarmed chore PR                             [risk; +verification taint/recovery]
       files:    internal/cmd/chorepr.go, internal/cmd/chorepr_test.go, internal/cmd/phase.go,
                 internal/cmd/phase_complete_arm_test.go (new)
       covers:   c-9, c-2
       desc:     publishChorePR maps ErrArmNotMergeable to an error naming "chore PR #N" (number only, never the
                 gh-printed URL, to satisfy the taint audit; verification), "still not mergeable after N tries" and a
                 recovery command. It never sets AutoMerge, so narrate() cannot say "armed". Recovery per route in
                 complete:
                   - early and record routes (phase.go:522/736) → `dross phase complete <id>`
                   - board route → `dross issue phase finalize <id>` through t-2's publish step
                 See the c-9 recovery disagreement.
       contract: - AutoMergePRFunc stub returns ErrArmNotMergeable for #41 on the board route → complete exits
                   non-zero; the error contains "#41" and "dross issue phase finalize x"; stdout never contains
                   "auto-merge armed"
                 - same stub on the record route → the error names chore PR #41 and `dross phase complete x`
                 - recovery recovers: a second finalizeBoard with the stub now AutoEnabled exits 0, joins #41 and
                   opens no 2nd PR (verification)
                 - ErrAutoMergeUnavailable still succeeds with "merge it by hand" (red if exhaustion is folded into
                   Manual or the reverse)
       depends:  t-2, t-6
       precond:  {run = "grep -c 'ErrArmNotMergeable' internal/ship/automerge.go", min = 1}

  t-13 Collect tags at the end of finalize                                   [risk; +verification contracts]
       files:    internal/cmd/phase_finalize.go, internal/cmd/phase_complete_board_test.go,
                 internal/cmd/issue_task_close_test.go, internal/cmd/ado_board_fake_test.go
       covers:   c-5, c-7, c-8
       desc:     finalizeBoard runs CollectPhaseTags only after FinalizePhase AND the board.json publish both
                 succeeded, then prints "board tags: collected N, kept M (…)". A collect failure is the "collect
                 tags" finalizeStepError naming `dross issue phase finalize <id>`. The HTTP board fakes (forgejo,
                 gitlab and ADO dialects) answer paged label listing and label/tag DELETE.
       contract: - complete against taskCloseFake (forgejo and gitlab dialects) → no dross/phase:x or dross/task:x/*
                   label left on the fake (c-5)
                 - publish forced to fail → 0 DELETE requests; a later `issue phase finalize x` collects them
                 - label DELETE → 500 → exit non-zero naming "collect tags" and "dross issue phase finalize x";
                   every card closed; no "was not finalized" (verification)
                 - a foreign unlinked card carries dross/phase:x → exit 0; stdout names the kept tag and the card
                   (verification)
                 - TestCompleteRerunIsReadOnly extended: a second `phase complete x` AND `issue phase finalize x` both
                   exit 0 with 0 non-GET board requests (DELETE included), HEAD unchanged, board.json
                   byte-identical, OpenPRFunc and AutoMergePRFunc never called (c-8)
                 - c-7 end to end: after the collecting complete, `dross issue reap` (dry) prints no Missing line for
                   x and no Unclassifiable card (verification)
                 - ADO fake: tags removed through _apis/wit/tags during complete (an unrouted DELETE fails the run)
       depends:  t-2, t-8, t-10
       precond:  {run = "grep -c 'func CollectPhaseTags' internal/boardsync/collect.go", min = 1}

  t-14 Reap tag lane: core                                                   [risk+verification split; +verification orphan]
       files:    internal/boardsync/reap_tags.go (new), internal/boardsync/reap_tags_test.go (new),
                 internal/boardsync/reap.go
       covers:   c-6
       desc:     ReapPlan.Tags. FindCollectableTags(ctx, namespaces) walks every complete phase with
                 CollectPhaseTags(dryRun), scoped like catch-up (no --namespace, or Phases/Tasks). Not a ReapLanes
                 entry, and absent from Inventory (doctor/watch). A minted tag whose phase dir is gone is kept as
                 "no phase record". ApplyTags runs after Apply/ApplyMissing.
       contract: - 3 complete phases + 1 in-flight + 1 tag of a deleted phase dir → only the complete phases' tags
                   are collectable, each with "board.json links <KEY>"; the orphan is kept "no phase record"; the
                   in-flight phase is absent; 0 DeleteLabel calls on the dry path
                 - apply where catch-up creates phase P's cards → P's fresh tags are collected in the same run (red
                   if collect runs before ApplyMissing)
                 - --namespace Quicks/Backlog → 0 ListLabelNames calls; Phases or Tasks (any case) → lane runs
                 - Inventory makes 0 ListLabelNames calls
                 - one DELETE failing → the rest still deleted; the error names the tag
       depends:  t-10

  t-15 Normalize an adopted PR in ship                                       [risk; +mvp hermetic seam]
       files:    internal/cmd/ship.go, internal/cmd/ship_adopt_test.go (new), internal/cmd/hermetic_env_test.go
       covers:   c-4
       desc:     Only in the provider-lookup branch (the record held no PR), call ship.AdoptPRFunc before
                 changes.SetPR, with:
                   - the generated title
                   - the body (--body/--body-file win)
                   - Draft
                   - Reviewers (nil under --auto)
                 Narrate that it replaced the title and body. An adoption error returns before the record is
                 written. A reviewer warning is non-fatal. ErrAdoptUnsupported is narrated as a skip. TestMain
                 stubs AdoptPRFunc and the never-dials registry gains it (mvp).
       contract: - FindOpenPRByHeadFunc → #9; the AdoptPRFunc stub sees Title == generated title, Body == the
                   BuildPRBody output (no .dross/ path), Draft=false, Reviewers == configured
                 - --body-file f → Body == f's bytes; --draft → Draft true; --auto → Reviewers empty
                 - AdoptPRFunc error → ship exits non-zero, changes.json PR stays 0, and a re-run re-adopts
                 - record already holds a PR (re-run) → AdoptPRFunc never called
                 - adoption narration contains "replaced"; a fresh-open run's doesn't
                 - TestHermeticBranchProtection_NeverDials fails if AdoptPRFunc is left at its gh default (mvp)
       depends:  t-9
       precond:  {run = "grep -c 'AdoptPRFunc' internal/ship/adopt.go", min = 1}

Wave 4
  t-16 Reap tag lane: print and apply                                        [verification; +mvp golden/help]
       files:    internal/cmd/issue_reap_cmd.go, internal/cmd/issue_reap_cmd_test.go
       covers:   c-6
       desc:     RunE fills plan.Tags from FindCollectableTags, as it fills plan.Missing. printReapPlan prints
                 "Tags (N collectable, M kept)", one line per tag with its record ("phases/<id>/changes.json
                 status=complete; board.json links <keys>") and "[kept] <reason>" lines. "No stranded mirrors"
                 counts tags too. Long help names the lane. Short and flags are unchanged, so cli_tree.txt is
                 untouched.
       contract: - dry run → each tag printed with "status=complete" and the linked keys; 0 DELETE requests
                 - --apply deletes exactly the listed tags; a second dry run prints no Tags section and "no stranded
                   mirrors"; a second --apply deletes nothing
                 - a kept tag prints "[kept]" and is still on the fake after --apply
                 - the cmd/dross/testdata/cli_tree.txt golden test fails if a flag or Short line was added (mvp)
       depends:  t-14
       precond:  {run = "grep -c 'func FindCollectableTags' internal/boardsync/reap_tags.go", min = 1}

Wave 5
  t-17 Document tag collection, adoption and the recoveries                  [verification+risk]
       files:    README.md, ARCHITECTURE.md, assets/prompts/_ship.recovery.md,
                 internal/cmd/readme_board_finalize_test.go, internal/cmd/ship_prompt_test.go
       covers:   c-3, c-4, c-5, c-6, c-9
       desc:     - README: complete collects the phase's dross/phase: and dross/task: tags and names a publish-only
                   failure; reap lists and drains collectable tags; ship normalizes an adopted PR.
                 - ARCHITECTURE: the card_identity rule in the issue-board-sync section, the collector's keep rule,
                   codemap entries (ghOutput, AdoptPR, CollectPhaseTags, FindCollectableTags), and re-pointed
                   file:line citations for the files this phase moved.
                 - _ship.recovery.md: a "board record not published" mode and a "chore PR not armed" mode, each
                   with its command.
                 One docs layer with its paired phrase guards: 5 files, justified because splitting turns the guards
                 red mid-phase. r-01: `make install` before relying on the prompt edit.
       contract: - TestReadmeDocumentsBoardFinalize requires the tag collection at complete and the reap tag lane;
                   deleting either sentence fails it
                 - TestArchitectureDocumentsBoardFinalize requires "board.json's links are the card identity"
                 - ship_prompt_test's recovery-mode list requires "board record not published" with `dross issue
                   phase finalize <phase-id>` and the chore-PR arm mode; deleting either fails it
                 - `dross architecture check` reports 0 moved and exits 0 (red if a line shift left a stale
                   citation)
       depends:  t-11, t-12, t-13, t-15, t-16
       precond:  {run = "dross architecture check | grep -c '^0 moved'", min = 1}

  t-18 Drain DRO's tag pile via reap (operational, pair-gated)              [mvp]
       files:    (none: operational; board.json only if catch-up writes links)
       covers:   c-6
       desc:     After `make install` (r-01), run `dross issue reap` (dry) against DRO and show the user the Tags
                 section. Run `--apply` only on the user's explicit yes, then dry-run again. Kept tags are
                 reported, not forced. Never in --solo without an ask: tag deletion is one-way.
       contract: - the first dry run lists > 0 collectable tags; the post-apply dry run lists 0 (a lane that dry-runs
                   but never deletes leaves the count unchanged and fails)
                 - YouTrack GET /api/issueTags with a dross/ prefix: the count drops by exactly the applied count;
                   every remaining dross/phase: or dross/task: tag is one the plan named as kept
       depends:  t-16
       precond:  {run = "dross issue reap --help | grep -ci tag", min = 1}
```

### Coverage

| criterion | tasks |
|---|---|
| c-1 | t-1, t-6 |
| c-2 | t-6, t-12 |
| c-3 | t-2, t-17 |
| c-4 | t-9, t-11, t-15, t-17 |
| c-5 | t-5, t-7, t-8, t-10, t-13, t-17 |
| c-6 | t-5, t-7, t-8, t-14, t-16, t-17, t-18 |
| c-7 | t-3, t-4, t-10, t-13 |
| c-8 | t-4, t-13 |
| c-9 | t-6, t-12, t-17 |

9/9 covered. The plan adds no criteria and no task from outside the three drafts.

### Grafts at a glance

- **verification:**
  - t-1: a func-level AST guard and an unparseable-output case
  - t-4: labelledTaskCards → links (also in mvp)
  - t-5: a gitea stub
  - t-6: a wall-clock bound
  - t-10: an apply-time recheck
  - t-11: a Bitbucket draft boolean and the all-5 assertion
  - t-12: the PR number only (taint) and a recovery that recovers
  - t-13: the collect-500, foreign-carrier and reap end-to-end contracts
  - t-14/t-16: the core and cmd split, and the orphan "no phase record"
  - t-17: _ship.recovery.md and the ARCHITECTURE phrase guard
- **mvp:**
  - compile-time LabelDeleter assertions (t-5, t-7, t-8)
  - t-7: a second delete makes no requests
  - t-9: argv by index
  - t-15: the hermetic seam registry
  - t-16: the cli_tree golden and Long help
  - t-18: the live drain
- **Fixes to the skeleton:**
  - t-13 now depends on t-8; risk omitted it, though its ADO-fake contract needs the ADO DeleteLabel.
  - labelledTaskCards moved into t-4, so t-3 and t-4 do not both edit finalize.go in wave 1.
  - risk's single reap task (5 files over 2 layers once reap.go is added) is split per verification.

## Disagreements

1. **c-4 adoption: GitHub only, or every ship provider.**
   - **The drafts:**
     - mvp: GitHub only; the other providers return ErrAdoptUnsupported, which ship narrates as a warning. Its reason: the defect and the repo are GitHub, and four edit APIs is speculative.
     - risk (t-11) and verification (t-12): all five providers. c-4 has no provider qualifier.
   - **Default taken:** all five (t-11).
   - **Why it matters:** `FindOpenPRByHead` already adopts on all five providers (headpr.go:27-37). GitHub-only therefore leaves c-4 observably false wherever adoption fires, and on forgejo/gitlab a "ready" PR silently stays a draft through its title prefix.
   - **Cost:** one wave-3 task.

2. **c-1 breadth: ListOpenPRs' quiet stderr discard, and where autoMergeOutcome is converted.**
   - **The drafts:**
     - mvp explicitly keeps ListOpenPRs discarding stderr (exec wires it to /dev/null; pinned by an existing test; its watch-digest caller is designed to be silent) and flags it as the one reading of "stderr still surfaced" it does not satisfy.
     - risk and verification do not mention it. Risk's guard (CombinedOutput + Unmarshal) would not flag it, because it already reads stdout only.
   - **Default taken:** unchanged.
   - **Why it matters:** read literally, c-1 says "on a real gh failure its stderr is still surfaced", and ListOpenPRs violates that by design. Verify may FLAG it. The user should decide whether that sentence is scoped to the ship and complete paths or applies everywhere.
   - **Also unchanged:** `ghAPI` (rulesets.go/prcomments.go). It surfaces stderr only as classified prose (HTTP 401/403/404), not raw.
   - **Smaller split:**
     - mvp and verification convert autoMergeOutcome in t-1.
     - risk converts it in t-6 behind a guard allowlist, to keep t-1 at 5 files.
     - Default: risk's.

3. **The card_identity skip scope, and a tension with the locked decision.**
   - **The locked text:** "for a complete phase … label lookups are skipped."
   - **How all three drafts narrow it:**
     - risk and verification: per artefact, a link wins, and unlinked artefacts keep the label fallback.
     - mvp: per phase, all or nothing. The lookup is skipped only when board.json links the phase card and every plan task (`phaseFullyLinked`).
   - **None skips unconditionally.** The shared reason: a complete phase whose links died would read as missing and mint duplicates. That is the exact risk the decision cites, and it is safe because the collector never deletes a tag an unlinked carrier still holds.
   - **Default taken:** risk/verification's per-artefact reading (t-3, t-4).
   - **Why it matters:** this is a **one-way-door locked decision**, and the plan does not implement its literal text. Confirm the narrowing with the user at the lock ask, or amend the decision's wording. Silently diverging from a locked one-way decision is what the lock exists to prevent.
   - **mvp also misses two c-7 paths:**
     - a transient GetIssue error drops the link and re-resolves by label (phase.go:31-36), which finds nothing once the tags are gone and so mints a duplicate;
     - finalizeCard re-adds the collected tags to a reopened card.

4. **Whether the live `--apply` drain of DRO's tag pile is a task.**
   - **The drafts:**
     - mvp includes it as t-10. Its reason: c-6's text is the pile draining, not the lane existing.
     - risk and verification end at the lane plus fixture tests.
   - **Default taken:** included, as t-18 in the last wave, pair-gated on an explicit yes before `--apply` and never run solo.
   - **Why it matters:**
     - Without it, verify can prove c-6 only on fixtures, and "1243 on DRO drains" stays unobserved.
     - With it, a plan task makes one-way deletions on a live tracker from a branch build, before merge.
     - Until main carries t-3 and t-4, another machine on an older dross binary would re-mint tags on finalize, and could mint a duplicate on a transient GetIssue error.
   - **The alternative:** move the drain to after the ship/merge, as a verify or post-merge step.

5. **Who owns the pagination fixes.**
   - **The drafts:**
     - risk: inside the deleting tasks (t-5 forge `loadLabels`; t-8 GitHub `listLabelNames`, which also fixes `FilterKnownLabels` dropping page-2 identity labels from ListIssues today).
     - mvp: only the forge `loadLabels`, in t-6. GitHub `listLabelNames` stays one page.
     - verification: GitHub in t-3 and forge in t-5.
   - **Nobody fixes `ListIssues`' 50-per-page cap.** Risk treats a full page as "possibly truncated, keep the tag"; verification accepts the risk; mvp is silent.
   - **Default taken:** risk's (fix inside the deleting tasks; page-full → keep).
   - **Why it matters:** a truncated listing reads a present tag or carrier as absent. For a deleter, that is the difference between keeping a tag and stranding an unlinked duplicate.

6. **Collect tags only after the board.json publish succeeds.**
   - **The drafts:**
     - risk (t-13): collect in finalizeBoard after FinalizePhase AND the publish. A failed publish → 0 DELETEs.
     - mvp (t-8): collect inside `boardsync.FinalizePhase`, once every card is terminal. That is before the board.json commit and publish, so catch-up and finalize re-runs also collect.
     - verification (t-9): "after FinalizePhase succeeds", with the order relative to the publish unstated.
   - **Default taken:** risk's.
   - **Why it matters:** if collection runs first and the publish fails, the links exist only locally while the tags are already gone. Another machine's catch-up then finds no label and no link, and mints duplicates: the c-7 failure.
   - **What it costs:** mvp's catch-up collection. Risk's t-14 recovers that by ordering the lane after ApplyMissing.

7. **How carriers are queried: per tag or per phase.**
   - **The drafts:**
     - risk (t-10): one `ListIssues([tag])` per tag, with page-full → keep.
     - verification (t-8): one OR'd `ListIssues` per phase. About 82 queries instead of about 1243 on DRO, with the truncation risk accepted.
     - mvp: one `ListIssues(PhaseLabel)` per phase. That misses a card carrying a task tag without the phase tag.
   - **Default taken:** risk's per-tag query.
   - **Why it matters:** deletion is one-way, and only the per-tag query sees every carrier of a task tag. The cost is about 1243 tracker reads on the backfill dry run. If that proves too slow on DRO, verification's per-phase OR is the fallback, as long as it keeps the page-full → keep guard.

8. **The capability's shape and how candidate tags are found.**
   - **The drafts:**
     - risk: `LabelDeleter{ListLabelNames(prefix), DeleteLabel → (bool, error)}` plus a `LabelsVanish` marker.
     - verification: `TagCollector{ListTags, DeleteTag → error, Collects()}`.
     - mvp: `DeleteLabel` only, plus an `ErrFreeTextLabels` sentinel. Candidates come from plan tasks and card labels, with no prefix listing.
   - **Default taken:** risk's shape. Prefix listing is in 2 of the 3 drafts.
   - **Why it matters:** without an index listing, tags minted for tasks since removed from the plan, or for deleted phase dirs, are never found. The 1243-tag pile is exactly the kind of history that holds them.
   - **The `(deleted bool)` return** (risk and mvp) is what makes an absent tag a no-write, and so what lets c-8's "changes nothing" hold.

9. **c-9's recovery command, and whether the PR URL goes in the error.**
   - **The drafts:**
     - risk (t-12): the error names chore PR #n plus its URL, with a recovery per route: `dross phase complete <id>` on the early and record routes, `dross issue phase finalize <id>` on the board route.
     - mvp: the message lives in boardNotFinalized (board route only), and the URL stays on its existing stderr line, because gh-derived text must stay out of errors (taint audit).
     - verification (t-11): `publishChorePR` names `gh pr merge --auto --merge -- N` with the number only; the finalize wrapper adds `dross issue phase finalize`.
   - **Default taken:** risk's route-aware dross commands, with verification's number-only rule.
   - **Why it matters:**
     - A URL in the error risks failing TestNoSpawnOutputEscapes.
     - mvp leaves arm exhaustion on the early and record routes (phase.go:522/736) unnamed, which c-9 does not allow.
     - No draft checked that re-running `dross phase complete <id>` after a mid-complete arm failure actually re-arms instead of short-circuiting as "already complete". Verification's raw `gh pr merge --auto` is the provider-specific but certain alternative. t-12's record-route contract should be confirmed against complete's real re-run path at plan review.

10. **reap --undo and journaling tag deletions.**
    - **The drafts:**
      - risk (t-4): strip identity labels of complete, linked phases from PriorLabels, so an undo does not re-mint collected tags. No journal.
      - verification (t-10): journal tag deletions in reaplog `Run.Tags`, and have undo say it does not restore them. This adds reaplog.go and a not_paths row.
      - mvp: neither.
    - **Default taken:** risk's strip, no journal.
    - **Why it matters:** without the strip, undoing a reap run that also swept cards silently refills the pile. Without the journal, a reap log does not record which tags a run deleted; the `--apply` output is the only trace. Verification's journal is a clean extra task if that record is wanted.

11. **Draft handling on adoption.**
    - **The drafts:**
      - risk (t-9): a separate `gh pr view --json isDraft`; never re-drafts.
      - verification (t-7): reads isDraft through the head lookup (OpenResult.Draft, which edits headpr.go and open.go), and runs `gh pr ready --undo` when a ready PR is adopted under `--draft`.
      - mvp: `pr ready` unless `--draft`, without reading the draft state, so re-adopting a ready PR makes a failing call.
    - **Default taken:** risk's (one extra spawn, no cross-provider OpenResult change, no `--undo`).
    - **Why it matters:** c-4 asks only that a draft is "marked ready (unless --draft)". Re-drafting a ready PR under `--draft` is verification's extension of "same state as one ship opened", and is defensible. The user decides whether `--draft` on adoption should actively convert.

12. **Whether docs are a task.**
    - **The drafts:**
      - mvp: no README, prompt or cli_tree edits ("no flag, verb or Short line changes").
      - risk (t-16) and verification (t-15): a final docs task with phrase guards and `dross architecture check`.
    - **Default taken:** included (t-17).
    - **Why it matters:** complete now deletes board objects, reap gains a destructive lane, and ship rewrites PR bodies. All three are user-visible behaviour changes the README and ARCHITECTURE describe. This phase also moves many file:line citations, and with no task `dross architecture check` goes stale. The cost is a 5th wave and a 5-file task (justified as one docs layer plus its guards).

### Locked-decision check

- **card_identity (locked, one-way):** all three drafts narrow "label lookups are skipped". See disagreement 3. This is the one place the merged plan does not implement a locked decision's literal text, and it needs the user's confirmation.
- **tag_providers:** each provider needs a stubbed-API test.
  - risk had no explicit gitea stub; grafted into t-5.
  - mvp's Jira handling (a sentinel error) satisfies "recorded no-op".
  - All three cover ADO.
- **backfill_surface:** all comply (a reap lane, no new verb or flag; the cli_tree golden is pinned in t-16).
- **adopt_body:** all comply (overwrite; --body/--body-file win; narrate the replace). mvp's GitHub-only scope does not break the decision, but leaves c-4 unmet (disagreement 1).
- **Factual error, not a lock conflict:** mvp's YouTrack contract asserts `GET/DELETE /api/tags`. The real index is `/issueTags` (youtrack.go:711, 752). Corrected in t-7.
