# ship-loop-hygiene — RISK lens draft

Every task owns a named set of failure modes and is tested against them. Wherever a risk could be tested in two places, one task owns it and the other doesn't test it again.

```
Phase ship-loop-hygiene — 16 tasks across 4 waves

Wave 1
  t-1  Read gh JSON from stdout only
       files:    internal/ship/ghrun.go (new), internal/ship/ghrun_test.go (new),
                 internal/ship/headpr.go, internal/ship/basepr.go, internal/ship/merged.go
       covers:   c-1
       desc:     Add ghOutput(what, args...) on top of screenedGH: stdout and stderr go to separate
                 buffers, only stdout is decoded, and a failure prints stderr then stdout through
                 ghFailed and returns a *ghError that holds both streams (automerge classifies on it).
                 Convert the three JSON readers (pr list --head, pr list --base, pr view state). Add a
                 source guard that refuses `.CombinedOutput()` in any non-test internal/ship file that
                 also json.Unmarshals. automerge.go stays on the guard's allowlist until t-6.
                 Existing test names are kept, because TestNoTestLost / cli_surface/tests_before.txt
                 must not lose any.
       risks:    banner corrupts JSON; real failure goes silent once stderr is split off; seam bypassed
       contract: - fake gh that prints valid JSON on stdout plus gh 2.105's "Event subscriptions are in
                   preview" banner on stderr, exit 0 → gitHubOpenPRByHead, gitHubOpenPRsTargeting and
                   gitHubPRStatus each return the decoded value (red if any of them still parses merged
                   streams)
                 - fake gh that writes CANARY only to stderr and exits 1 → each reader's error names its
                   subcommand + "exit status 1"; CANARY shows up on ghStderr and never in the error
                   (red if stdout-only capture throws stderr away)
                 - the existing stubFailingGH (canary on stdout, exit 1) still puts the canary on ghStderr,
                   so TestGhFailureOutputGoesToStderr stays green unchanged
                 - adding `.CombinedOutput()` to merged.go makes TestGhJSONReadersNeverMergeStreams fail
                 - TestNoRawGhCommandCallOutsideTheSeam stays green (ghOutput calls screenedGH, never ghCommand)
       depends:  —

  t-2  Name the publish step when only publish fails
       files:    internal/cmd/phase_finalize.go, internal/cmd/phase_complete_board_test.go,
                 assets/prompts/_ship.recovery.md, internal/cmd/ship_prompt_test.go
       covers:   c-3
       desc:     finalizeBoard returns cards-vs-publish failures as separate types, with the
                 autoCommitDrossDirt commit and routeBaseChores both counted as publish.
                 boardNotFinalized becomes a classifier:
                   - cards failed → today's text
                   - only publish failed → "every card closed; publishing board.json failed: … —
                     re-run `dross issue phase finalize <id>`"
                   - both failed → both named
                 Add a "board record not published" mode to the ship recovery cookbook.
       risks:    misattribution (a publish failure blamed on the board, or the reverse); a
                 both-failed run hides one of its two causes
       contract: - complete against the HTTP board fake: every card closes and ship.OpenPRFunc (chore PR)
                   is stubbed to fail → the error contains "publish" and "dross issue phase finalize x"
                   and does NOT contain "board was not finalized"
                 - a card whose close is refused (taskCloseFake.refuse) with publish fine → the message
                   still says the board was not finalized (red if every failure is now called publish)
                 - card refused AND publish failing → the message names the card key and the publish step
                 - TestCompleteUnreachableBoardNamesRetry stays green (unreachable board = cards path)
                 - deleting "board record not published" from _ship.recovery.md fails ship_prompt_test's
                   recovery-mode list
       depends:  —

  t-3  Resolve complete-phase cards by board.json link
       files:    internal/boardsync/phase.go, internal/boardsync/task.go,
                 internal/boardsync/reap_catchup.go, internal/boardsync/card_identity_test.go (new)
       covers:   c-7
       desc:     For a phase whose changes.json reads complete:
                   - ResolvePhaseIssue and resolveTaskIssue return the board.json-linked key with no
                     label lookup
                   - a GetIssue transport error is returned as an error, never "re-resolve": the link is
                     not dropped and there is no fall back to label or title adoption
                   - missingFor skips its dross/phase: ListIssues when board.json links the phase card
                     and every plan task
                 Unlinked artefacts keep the label fallback.
       risks:    a transient tracker error mints a duplicate once the tags are gone; a link-first
                 shortcut wrongly blinds unlinked (still-tagged) artefacts
       contract: - complete phase, link present, faultBoard GetIssue returns 503 → FinalizePhase returns an
                   error, board.json still links the key, CreateIssue count == 0 (red under today's
                   DeletePhase + fallback)
                 - complete, fully linked phase with no identity labels on the tracker → FindMissing returns
                   nothing and makes 0 ListIssues calls
                 - complete phase whose phase card is linked but one plan task isn't → missingFor still
                   label-looks-up and finds the labelled card (no duplicate in the Missing list)
                 - in-flight phase with a dead link → existing re-resolve behaviour unchanged (current
                   phase.go tests stay green)
       depends:  —

  t-4  Never re-mint a collected identity tag
       files:    internal/boardsync/finalize.go, internal/boardsync/reap_undo.go,
                 internal/boardsync/remint_test.go (new)
       covers:   c-7, c-8
       desc:     finalizeCard / finalizePlanTask: for a card resolved via a board.json link, the `want`
                 set carries the marker + status only. Identity labels the card still has are kept by
                 mergeLabels, and none are added. A card created at finalize still gets its identity
                 labels. reap --undo strips dross/phase: and dross/task: labels of complete, linked
                 phases from PriorLabels before relabelling.
       risks:    re-finalize of a reopened card resurrects collected tags; reap --undo after a
                 collecting apply re-mints them; stripping too early breaks first-finalize discovery
       contract: - linked card, tags already collected, human reopened it → re-run FinalizePhase closes it
                   and the UpdateIssue label set holds no dross/phase:x or dross/task:x/* (red while want
                   still lists PhaseLabel/TaskLabel)
                 - linked card that still carries its tags (first finalize) → the tags survive the update
                 - card created during finalize → CreateIssue labels include PhaseLabel and TaskLabel
                 - undo of a ledger whose PriorLabels hold dross/phase:x for a complete, linked phase writes
                   labels without it; the same ledger for an in-flight phase restores them verbatim
       depends:  —

  t-5  Add LabelDeleter capability, forge REST backend
       files:    internal/forge/labels.go (new), internal/forge/forge.go,
                 internal/forge/labels_rest_test.go (new)
       covers:   c-5, c-6
       desc:     LabelDeleter is an optional capability like StateWriter, kept off BoardClient:
                   - ListLabelNames(prefix) ([]string, error) and DeleteLabel(name) (deleted bool, err error)
                   - a LabelsVanish marker for no-op backends
                 Implement it on the forgejo/gitea/gitlab Client:
                   - fully paged label listing (today's loadLabels is `?limit=100`, one page)
                   - delete by id (forgejo/gitea) or by escaped name (gitlab)
                   - 404 → (false, nil)
                   - the labelIDs cache entry is evicted
                   - resolveLabelIDs re-creates a label deleted after the cache loaded
       risks:    truncated listing reads "absent"; `/` in a name breaks the URL path; stale cache sends
                 a dead id; a non-idempotent re-delete errors
       contract: - forgejo stub with 250 labels over 3 pages → ListLabelNames("dross/phase:") includes the
                   page-3 match (red on a single-page listing)
                 - gitlab DeleteLabel("dross/task:foo/t-1") hits the label path with "/" encoded as %2F
                   (exact request path asserted)
                 - DELETE answering 404 → (false, nil); 403 → an error naming the label
                 - after DeleteLabel, CreateIssue with that label sends POST /labels again (no stale id)
                 - ListLabelNames("dross/task:foo/") never returns "dross/task:foo-bar/t-1"
       depends:  —

Wave 2
  t-6  Retry the chore-PR arm while not mergeable
       files:    internal/ship/automerge.go, internal/ship/automerge_test.go
       covers:   c-1, c-2, c-9
       desc:     arm, view and direct-merge go through ghOutput (t-1), and the guard allowlist drops
                 automerge.go. On "Pull Request is not mergeable" (read from stderr+stdout):
                   - re-read the PR: MERGED → Merged; autoMergeRequest set → AutoEnabled
                   - otherwise armSleep(backoff) and retry, up to armAttempts within armMaxWait
                 Running out of retries returns ErrArmNotMergeable{PR}. It is NOT wrapped in
                 ErrAutoMergeUnavailable. Any other refusal returns at once. Each gh arm/view call gets
                 a timeout through a seam.
       risks:    retry races a merge someone else did; exhaustion folded into "Manual" → complete exits 0;
                 a permanent conflict loops forever; a hung gh hangs complete; classification misses
                 stderr; sleeps slow the suite
       contract: - scripted: not-mergeable ×2, then arm OK + view armed → AutoEnabled, 3 arm calls, 2
                   fake sleeps, 0 real sleep
                 - not-mergeable, then view says MERGED → Merged and no further arm call
                 - not-mergeable every time → exactly armAttempts arm calls, then
                   errors.Is(err, ErrArmNotMergeable) && !errors.Is(err, ErrAutoMergeUnavailable);
                   the sum of fake sleeps ≤ armMaxWait
                 - "Auto merge is not allowed" → 1 call, ErrAutoMergeUnavailable (unchanged); "clean
                   status" → direct-merge path (unchanged); "Could not resolve to a PullRequest" →
                   1 call, plain error, no retry
                 - "not mergeable" only on stderr with empty stdout → still retried (red if
                   classification reads stdout only)
                 - a gh stub that sleeps past the shortened arm timeout → a timeout error comes back,
                   no hang
       depends:  t-1
       precond:  {run = "grep -c 'func ghOutput' internal/ship/ghrun.go", min = 1}

  t-7  Collect labels on YouTrack, no-op on Jira
       files:    internal/forge/youtrack.go, internal/forge/jira.go,
                 internal/forge/labels_youtrack_test.go (new), internal/forge/labels_jira_test.go (new)
       covers:   c-5, c-6
       desc:     YouTrack:
                   - ListLabelNames comes from the paged /issueTags index
                   - DeleteLabel → DELETE /api/issueTags/{id}; 404 → false; tagIDs evicted
                   - ensureTag/applyTags re-create a tag another client deleted after loadTags
                 Jira: DeleteLabel returns the LabelsVanish marker with zero HTTP requests.
       risks:    two machines: one collects while the other adds the tag via a cached id; wrong id
                 from an unpaged index; Jira quietly claims a delete it never did
       contract: - stub with tags over 2 pages → DeleteLabel of a page-2 name sends DELETE
                   /api/issueTags/<that id>
                 - tag deleted on the server after loadTags → CreateIssue carrying that tag re-creates it
                   (POST /issueTags) instead of failing on the 404'd id
                 - DELETE 404 → (false, nil); 403 → error
                 - Jira DeleteLabel: httptest request counter == 0, and the result is the LabelsVanish
                   marker naming free-text labels
       depends:  t-5

  t-8  Collect labels on GitHub and Azure Boards
       files:    internal/forge/github.go, internal/forge/azureboards_tags.go (new),
                 internal/forge/labels_github_test.go (new), internal/forge/azureboards_tags_test.go (new)
       covers:   c-5, c-6
       desc:     GitHub:
                   - paged label listing; this also replaces listLabelNames' single `per_page=100` page,
                     which ListIssues filters through
                   - DELETE /repos/o/r/labels/{PathEscape(name)}
                 Azure Boards:
                   - GET _apis/wit/tags
                   - DELETE _apis/wit/tags/{escaped name}?api-version=<configured>
                 404 → false on both.
       risks:    over 100 labels, a label lookup is dropped as "unknown" → reads "no card" → duplicate;
                 an unescaped "/" deletes or 404s the wrong path
       contract: - GitHub stub with 150 labels on 2 pages → ListIssues filtered by a page-2 identity label
                   returns its issue (red today: FilterKnownLabels drops it)
                 - DeleteLabel("dross/phase:x") sends a request path containing "dross%2Fphase"
                 - ADO DeleteLabel hits /_apis/wit/tags/dross%2Fphase… carrying the configured
                   api-version; 404 → (false, nil)
       depends:  t-5

  t-9  Add ship.AdoptPR with the GitHub backend
       files:    internal/ship/adopt.go (new), internal/ship/adopt_test.go (new)
       covers:   c-4
       desc:     AdoptPR(opts, n) → AdoptResult{BodyReplaced, MarkedReady, Reviewers}. On GitHub:
                   - `gh pr view --json isDraft -- n` through ghOutput
                   - `gh pr edit --title T --body B [--add-reviewer r]… -- n`
                   - `gh pr ready -- n` only when the PR is draft and !opts.Draft
                 A reviewer failure is a non-fatal error returned with the result. Providers not yet
                 wired return ErrAdoptUnsupported. Add the AdoptPRFunc seam.
       risks:    flag injection via the title/body; a ready-call on a non-draft PR fails a re-adopt; an
                 edit failure still marks the PR ready; secret in the body leaks to argv
       contract: - argv walk: title "--json" and body "--draft" stay in their value slots; the PR number
                   sits behind `--` (TestAdoptPRArgvWalk)
                 - draft PR + Draft=false → one `pr ready`; Draft=true → never called; already-ready PR →
                   never called (a re-adopt makes no failing call)
                 - Reviewers nil → no --add-reviewer; reviewer failure → title/body still applied, and the
                   warning is returned beside the result
                 - `pr edit` exits 1 → error "gh pr edit #n", and `pr ready` is never spawned
                 - body carrying a token → secretscan refuses it before any gh spawn
       depends:  t-1

  t-10 Collect a complete phase's tags safely
       files:    internal/boardsync/collect.go (new), internal/boardsync/collect_test.go (new),
                 internal/boardsync/doubles_test.go
       covers:   c-5, c-7
       desc:     CollectPhaseTags(ctx, phaseID, dryRun) → CollectReport{Deleted, Kept[{tag, card, why}],
                 Noop}. Steps:
                   - refuse unless changes.json reads complete
                   - tag set = PhaseLabel ∪ ListLabelNames(TaskLabel(id,"")) ∪ plan and board.json task tags
                   - for each tag present: ListIssues(State all, [tag])
                   - delete only when every carrier is board.json-linked as THIS phase's phase card or
                     one of its task cards; otherwise keep it and report the card
                   - a listing error or a page-full result → keep it, reported as "listing may be truncated"
                   - client without LabelDeleter → error; LabelsVanish → recorded no-op
                   - per-tag failures are recorded and the run continues
                 faultBoard gains a LabelDeleter that really strips the label from its cards.
       risks:    deleting a tag an unlinked duplicate still needs; slug-prefix collisions
                 (foo vs foo-bar); collecting an in-flight phase; DELETE spam for absent tags
       contract: - unlinked duplicate phase card carries dross/phase:x → tag kept, report names that
                   card, DeleteLabel not called for it
                 - carrier linked under phase y → tag kept
                 - listing returns exactly the page limit → kept "listing may be truncated"
                 - collecting phase foo never deletes dross/phase:foo-bar or dross/task:foo-bar/t-1
                 - phase not complete → error and 0 DeleteLabel calls
                 - tag absent from ListLabelNames / the index → 0 DeleteLabel calls for it
                 - one DeleteLabel error → the other tags are still deleted, and the error names the failed tag
                 - c-7 round trip on faultBoard: FinalizePhase → CollectPhaseTags → FindMissing is empty;
                   a second FinalizePhase makes 0 Create/Update/Close; Discover yields no candidate or
                   unclassifiable card for the phase
       depends:  t-3, t-4, t-5
       precond:  {run = "grep -c 'LabelDeleter interface' internal/forge/labels.go", min = 1}

Wave 3
  t-11 Adopt PRs on the REST ship providers
       files:    internal/ship/adopt_rest.go (new), internal/ship/adopt_rest_test.go (new)
       covers:   c-4
       desc:     AdoptPR per provider:
                   - forgejo/gitea: PATCH pulls/{n} title/body + requested_reviewers
                   - gitlab: PUT merge_requests/{iid} title/description/reviewer_ids
                   - bitbucket: PUT title/description/reviewers
                   - ADO: PATCH title/description/isDraft + one reviewer PUT per reviewer
                 Draft is a title prefix on forgejo/gitea/gitlab, so "Draft:"/"WIP:" is stripped
                 unless opts.Draft, and "Draft: " is applied when it is set.
       risks:    on title-prefix forges, "ready" silently stays draft; ship's body is lost to the
                 placeholder; one bad reviewer blocks the rest
       contract: - gitlab MR titled "Draft: placeholder", Draft=false → PUT title == generated title
                   with no prefix; Draft=true → "Draft: <generated>"
                 - forgejo "WIP: x" → PATCH title without the prefix
                 - ADO Draft=false → PATCH carries isDraft:false; Draft=true → no isDraft:false; a 2nd
                   reviewer is PUT even when the 1st fails
                 - every provider stub asserts the body/description it got == opts.Body (red if the
                   placeholder survives)
       depends:  t-9

  t-12 Fail complete naming the unarmed chore PR
       files:    internal/cmd/chorepr.go, internal/cmd/chorepr_test.go, internal/cmd/phase.go,
                 internal/cmd/phase_complete_arm_test.go (new)
       covers:   c-9
       desc:     publishChorePR maps ErrArmNotMergeable to an error naming chore PR #n + URL, "still
                 not mergeable after N tries", and the recovery command. It never sets AutoMerge, so
                 narrate() can't say "armed". Recovery per route in complete:
                   - early route and record route → `dross phase complete <id>`
                   - board route → `dross issue phase finalize <id>`
       risks:    exhaustion reported as success; recovery names the wrong command for the route
       contract: - AutoMergePRFunc stub returns ErrArmNotMergeable on the board route → complete exits
                   non-zero; the error contains "#<n>" and "dross issue phase finalize x"; stdout never
                   contains "auto-merge armed"
                 - same stub on the record route → the error names the chore PR and
                   `dross phase complete x`
                 - ErrAutoMergeUnavailable still succeeds with "merge it by hand" (red if exhaustion is
                   folded into Manual or vice versa)
       depends:  t-6
       precond:  {run = "grep -c 'ErrArmNotMergeable' internal/ship/automerge.go", min = 1}

  t-13 Collect tags at the end of finalize
       files:    internal/cmd/phase_finalize.go, internal/cmd/phase_complete_board_test.go,
                 internal/cmd/issue_task_close_test.go, internal/cmd/ado_board_fake_test.go
       covers:   c-5, c-8
       desc:     finalizeBoard runs CollectPhaseTags only after FinalizePhase AND the board.json publish
                 both succeeded, then prints "board tags: collected N, kept M (…)". A collect failure is
                 a third classified step that names `dross issue phase finalize <id>`. The HTTP board
                 fakes answer paged label listing and label/tag DELETE.
       risks:    collecting before links reach origin blinds other machines; a rerun makes writes; a
                 collect failure is mislabelled as a card failure
       contract: - complete against taskCloseFake (forgejo and gitlab dialects) → the fake holds no
                   dross/phase:x or dross/task:x/* label afterwards (c-5)
                 - publish forced to fail → 0 DELETE requests; a later `issue phase finalize x` collects
                   them
                 - TestCompleteRerunIsReadOnly extended: a second `phase complete x` AND
                   `issue phase finalize x` both exit 0 with 0 non-GET board requests (DELETE included),
                   HEAD unchanged, board.json byte-identical, OpenPRFunc/AutoMergePRFunc never called (c-8)
                 - ADO fake: tags removed via the tags API during complete
       depends:  t-2, t-10
       precond:  {run = "grep -c 'func CollectPhaseTags' internal/boardsync/collect.go", min = 1}

  t-14 Add the tag lane to issue reap
       files:    internal/boardsync/reap_tags.go (new), internal/boardsync/reap_tags_test.go (new),
                 internal/cmd/issue_reap_cmd.go, internal/cmd/issue_reap_cmd_test.go
       covers:   c-6
       desc:     FindCollectable walks every complete phase with CollectPhaseTags(dryRun). The plan
                 prints "Tags (N collectable, M kept)", and each tag shows the board.json link(s) that
                 justify it. --apply deletes after Apply, so after catch-up and the sweep. Scope matches
                 catch-up: no --namespace, or Phases/Tasks. The lane lives in the reap verb only, never
                 in Inventory (doctor/watch).
       risks:    the dry run writes; an in-flight phase's tags are drained; catch-up re-mints tags
                 after the collect; doctor/watch ticks start paying a label scan; one failure aborts
                 the drain
       contract: - dry run over 3 complete phases + 1 in-flight → lists only the complete phases' tags,
                   each with "board.json links <KEY>"; 0 DeleteLabel calls
                 - --apply deletes them; the next dry run prints no collectable tags
                 - --namespace Backlog → lane not run; --namespace phases → run
                 - --apply where catch-up creates phase P's cards → P's freshly minted tags are collected
                   in the same run (red if collect runs before Apply)
                 - Inventory (doctor/watch path) makes 0 ListLabelNames calls
                 - one DELETE failing → the rest are deleted; exit non-zero naming the tag
       depends:  t-10

  t-15 Normalize an adopted PR in ship
       files:    internal/cmd/ship.go, internal/cmd/ship_adopt_test.go (new)
       covers:   c-4
       desc:     Only in the provider-lookup branch (the record held no PR): call ship.AdoptPRFunc with
                 the title, the body (--body/--body-file win), Draft, and Reviewers as cleared by --auto,
                 BEFORE changes.SetPR. Then:
                   - narrate that the body was replaced
                   - an adoption error returns before the record is written
                   - a reviewer warning is non-fatal
                 ErrAdoptUnsupported is narrated as a skip.
       risks:    recording before adopting strands a half-adopted PR forever; a re-run re-edits a PR
                 the record already owns; --auto still requests reviewers
       contract: - FindOpenPRByHeadFunc → #9; the AdoptPRFunc stub sees Title == generated title, Body ==
                   ship.BuildPRBody output (no .dross/ path), Draft=false, Reviewers == configured
                 - --body X → Body "X"; --draft → Draft true; --auto → Reviewers empty
                 - AdoptPRFunc error → ship exits non-zero and changes.json PR stays 0 (red if the record
                   is written first)
                 - record already holds a PR (re-run) → AdoptPRFunc never called
                 - adoption narration contains "replaced"; a fresh-open run doesn't
       depends:  t-9
       precond:  {run = "grep -c 'AdoptPRFunc' internal/ship/adopt.go", min = 1}

Wave 4
  t-16 Document tag collection and PR adoption
       files:    README.md, ARCHITECTURE.md, internal/cmd/readme_board_finalize_test.go
       covers:   c-4, c-5, c-6
       desc:     README:
                   - issue row: complete collects the phase's dross/phase:/dross/task: tags; reap lists
                     and drains collectable tags
                   - ship row: an adopted PR is normalized
                 ARCHITECTURE:
                   - card_identity (link-first for complete phases)
                   - the collector's keep rule
                   - re-point file:line citations this phase moved (finalize.go, phase.go, task.go,
                     reap_catchup.go, reap_undo.go, automerge.go, chorepr.go, phase_finalize.go, ship.go)
       risks:    docs keep promising label-based identity; citations drift silently (no suite gate
                 on the real doc)
       contract: - readme_board_finalize_test pins a README sentence that reap collects completed phases'
                   tags; deleting it fails the test
                 - `dross architecture check` reports "0 moved" (the baseline is 0 moved; red if a line
                   shift here left a citation stale)
       depends:  t-12, t-13, t-14, t-15
       precond:  {run = "dross architecture check | grep -c '^0 moved'", min = 1}
```

## Coverage

| criterion | tasks |
|---|---|
| c-1 | t-1, t-6 |
| c-2 | t-6 |
| c-3 | t-2 |
| c-4 | t-9, t-11, t-15, t-16 |
| c-5 | t-5, t-7, t-8, t-10, t-13, t-16 |
| c-6 | t-5, t-7, t-8, t-14, t-16 |
| c-7 | t-3, t-4, t-10 |
| c-8 | t-4, t-13 |
| c-9 | t-6, t-12 |

9/9 covered.

## Judgment calls

- **When to collect tags.** Chose: collect only after board.json is published, so the links are on origin. Rejected: collect right after FinalizePhase. A failed publish would leave the links local-only while the tags were already gone, and another machine's catch-up would then mint duplicates.
- **Scope of card_identity.** Chose: the link wins per artefact; unlinked artefacts keep the label fallback. Rejected: skipping every label lookup for complete phases. The collector never deletes a tag while an unlinked carrier exists, so for unlinked artefacts the fallback is still the only identity.
- **Transient GetIssue errors on a complete phase.** Chose: return them as errors. Rejected: today's drop-link-and-re-resolve. Once the tags are gone, re-resolving by label finds nothing, and the next step is a duplicate.
- **"Every carrier linked" check.** Chose: one ListIssues per tag, and a page-full listing is treated as possibly truncated, so the tag is kept. Rejected: one query per phase with task carriers inferred from it. A card can carry a task tag without the phase tag, and the forge/GitHub listings are a single page of 50.
- **Label listing pagination.** Chose: fix it inside t-5 and t-8. Rejected: a separate pagination task. A truncated listing is exactly what makes a collected-or-present tag read "absent", so the task that deletes owns it.
- **Retry location.** Chose: the retry lives in ship.AutoMergePR. Rejected: putting it in publishChorePR. All three arm sites in complete (early, record, board) and ship's safety net go through AutoMergePR.
- **Exhaustion error type.** Chose: a distinct ErrArmNotMergeable. Rejected: wrapping it in ErrAutoMergeUnavailable. That would route it to Manual=true, and complete would exit 0 saying "merge it by hand", which c-9 forbids.
- **Stale cached ids (YouTrack tag index, forge label cache).** Chose: re-create a label deleted under a cached id, owned in t-5 and t-7. Rejected: treating it as out of scope. Two machines collecting and syncing at once is the realistic concurrency case.
- **reap --undo.** Chose: strip identity labels of complete, linked phases from PriorLabels (t-4). Rejected: journaling tag deletions so undo can reverse them. Card identity is board.json by the locked decision, and re-minting the tags would refill the pile.
- **Adoption providers.** Chose: all five ship providers (t-9 GitHub, t-11 REST/ADO). Rejected: GitHub-only plus ErrAdoptUnsupported. c-4 is provider-unqualified, and title-prefix drafts on forgejo/gitlab are their own risk.
- **Adoption order.** Chose: adopt before changes.SetPR. Rejected: record first. If the record is written and adoption then fails, every re-run takes the record path and never re-adopts, so the half-normalized PR stays that way permanently.
- **Tag lane scope.** Chose: catch-up-style scoping (Phases/Tasks or no filter), and the lane is not a ReapLanes entry. Rejected: a "Tags" namespace. It isn't a board.Board field, so it would fail ValidateReapNamespaces' reflection and the namespace-has-reap-path guard.
- **Collection progress marker.** Chose: no on-disk record that a phase was collected; the tracker's own label index is the state. Rejected: a board.json flag. Writing it after publish would need a second chore commit and a second arm, which is the very race c-2 fixes.
- **c-1 breadth.** Chose: convert the JSON readers and guard them by source, leaving open.go and comment.go (no JSON) on CombinedOutput. Rejected: converting every gh call. open.go already handles the banner when it parses the URL, and c-1 is scoped to JSON.
