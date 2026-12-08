# ship-loop-hygiene — verification-lens draft

Lens: each criterion's ideal test contract was written first; every task below is the smallest change that makes its contract satisfiable. Where a criterion can be proven without the work it seems to need first, the task was moved to a lower wave so it can go red on its own. c-7 is the main case: its fixture is a tracker whose cards have no identity tags, so it does not need tag deletion to exist.

```
Phase ship-loop-hygiene — 15 tasks across 4 waves

Wave 1
  t-1  Read gh JSON from stdout only
       files:    internal/ship/ghjson.go (new), internal/ship/headpr.go, internal/ship/basepr.go,
                 internal/ship/merged.go, internal/ship/automerge.go, internal/ship/ghjson_test.go (new),
                 internal/ship/gh_failure_test.go
       covers:   c-1
       desc:     One helper, ghJSON(what, args...), runs screenedGH with separate stdout and stderr buffers.
                 On exit 0 it returns stdout only. On failure it sends stderr+stdout through ghFailed.
                 Switch the 4 CombinedOutput+json.Unmarshal sites to it: gitHubOpenPRByHead,
                 gitHubOpenPRsTargeting, gitHubPRStatus and autoMergeOutcome. Keep each
                 //dross:taint-cleared marker where it is; internal/cmd TestNoSpawnOutputEscapes and
                 TestGhMarkersAreLoadBearing must stay green.
       contract: - TestGhJSONIgnoresStderrBanner, a table over the 4 sites: stubGHOutput puts valid JSON on
                   stdout, gh 2.105's "Event subscriptions are in preview…" banner on stderr, and exits 0.
                   Each site decodes its value. A site that reverts to CombinedOutput gets the banner glued
                   to its JSON and its subtest fails.
                 - A stub that writes CANARY to stderr ONLY and exits 1: CANARY appears on ghStderr and
                   nowhere in the error. A helper that drops stderr on failure fails this. The existing
                   TestGhFailureOutputGoesToStderr stays green unchanged.
                 - TestGhUnparseableOutputGoesToStderr is extended to gitHubPRStatus and autoMergeOutcome:
                   garbage on stdout still prints, and the error stays fixed prose.
                 - AST guard TestNoGhJSONReadsCombinedOutput: no non-test func in internal/ship both calls
                   CombinedOutput and json.Unmarshal. A new site written the old way fails, naming the func.
       depends:  —
       precond:  go build ./internal/ship/

  t-2  Name the failed finalize step
       files:    internal/cmd/phase_finalize.go, internal/cmd/phase.go, internal/cmd/phase_complete_board_test.go
       covers:   c-3
       desc:     finalizeBoard returns a typed finalizeStepError{Step, Err}. The steps are "close cards"
                 (FinalizePhase), "commit board.json" and "publish board.json". boardNotFinalized becomes
                 boardFinalizeFailed. When only commit/publish failed it says "<id> is complete and every
                 board card is closed, but <step> failed: …" and names `dross issue phase finalize <id>`.
                 It never says "board was not finalized". A card failure keeps today's wording.
       contract: - TestCompletePublishOnlyFailureNamesPublish: the fake board closes every card while
                   routeBaseChores fails (the stubbed OpenPRFunc errors on a protected origin). Complete
                   exits non-zero. Its error contains "publish board.json" and "dross issue phase finalize x"
                   and does NOT contain "was not finalized", and the fake shows every card terminal.
                 - A card the fake refuses to close plus a publish failure: the error says "was not
                   finalized" (cards step first) and still names the publish step.
                 - TestCompleteBoardFailureKeepsCompletion and TestCompleteUnreachableBoardNamesRetry stay
                   green (card failures keep the old message and the retry).
       depends:  —
       precond:  grep -q "func boardNotFinalized" internal/cmd/phase_finalize.go

  t-3  Add TagCollector: YouTrack, GitHub, Jira no-op
       files:    internal/forge/tags.go (new), internal/forge/youtrack.go, internal/forge/github.go,
                 internal/forge/jira.go, internal/forge/tags_test.go (new)
       covers:   c-5, c-6
       desc:     Optional capability forge.TagCollector { ListTags(prefix) ([]string, error);
                 DeleteTag(name) error; Collects() bool }, kept off BoardClient (the IssueLinker
                 precedent). YouTrack uses DELETE /api/issueTags/{id} and drops the name from the tagIDs
                 cache. GitHub uses DELETE /repos/o/r/labels/{escaped}; its ListTags pages past 100.
                 On Jira, Collects()==false and DeleteTag is a no-op that sends no request.
                 A package-level json-tagged decode struct needs a not_paths.txt row
                 (internal/cmd/testdata/pathfence_scan/not_paths.txt).
       contract: - YouTrack httptest with 2 pages of /issueTags: ListTags("dross/phase:") returns the
                   prefix matches from BOTH pages. DeleteTag("dross/phase:x") sends exactly
                   DELETE /api/issueTags/<id>. A name not in the index sends no request and returns nil.
                   After DeleteTag, ensureTag on the same name POSTs again (stale-cache re-mint guard).
                 - GitHub: DeleteTag sends DELETE …/labels/dross%2Fphase%3Ax. A 404 returns nil
                   (idempotent). A 500 returns an error naming the tag. ListTags finds a label that only
                   page 2 holds.
                 - Prefix boundary: ListTags("dross/task:ship/") never returns "dross/task:ship-loop/t-1",
                   on either provider.
                 - Jira: Collects()==false, and DeleteTag on a server that fails the test on any request
                   returns nil.
       depends:  —
       precond:  ! grep -rq "TagCollector" internal/forge

  t-4  Make board.json the card identity for completed phases
       files:    internal/boardsync/phase.go, internal/boardsync/task.go, internal/boardsync/finalize.go,
                 internal/boardsync/reap_catchup.go, internal/boardsync/finalize_test.go,
                 internal/boardsync/reap_catchup_test.go
       covers:   c-7, c-8
       desc:     For a phase whose changes.json reads complete:
                 - A board.json link is the identity. A read ERROR on a linked card is returned and never
                   re-resolved by label. Only a 404 drops the link.
                 - labelledTaskCards is replaced by board.json task links that the plan does not list.
                 - missingFor makes no ListIssues call when the phase and every plan task are linked.
                 - finalizeCard adds no dross/phase: or dross/task: label to an existing card.
                 In-progress phases keep today's label fallback.
       contract: All fixtures are "already collected": linked cards with no identity tags.
                 - FindMissing for a complete phase whose board.json links the phase and every plan task
                   returns nothing, and the fake records 0 ListIssues calls.
                 - FinalizePhase re-run on that fixture: 0 CreateIssue, 0 ListIssues.
                 - FinalizePhase where GetIssue on the linked phase card answers 500: returns an error,
                   CreateIssue is never called, and the board.json link is kept. Today the link is deleted
                   and a duplicate card is minted.
                 - A linked task card a human reopened: FinalizePhase closes it, and its label set gains no
                   dross/phase: or dross/task: label. Today mergeLabels re-mints the collected tag.
                 - An in-progress phase with no link still resolves by label (existing
                   ResolvePhaseIssue tests stay green).
       depends:  —
       precond:  grep -q "func labelledTaskCards" internal/boardsync/finalize.go

Wave 2
  t-5  TagCollector for forgejo/gitea/gitlab and Azure Boards
       files:    internal/forge/forge.go, internal/forge/azureboards_tags.go (new), internal/forge/tags.go,
                 internal/forge/tags_forge_test.go (new)
       covers:   c-5, c-6
       desc:     Forge Client: forgejo/gitea DELETE /repos/o/r/labels/{id}; gitlab DELETE
                 /projects/:id/labels/:label_id. A paged ListTags replaces loadLabels' first-page-only
                 read, and the labelIDs cache is invalidated on delete. Azure Boards: ListTags reads
                 _apis/wit/tags; DeleteTag sends DELETE _apis/wit/tags/{name}. Compile-time TagCollector
                 assertions for all five clients go in tags.go.
       contract: - Forgejo, gitea and gitlab httptest, each: DeleteTag sends the provider's exact DELETE
                   path. 404 returns nil, 500 returns an error naming the tag. ListTags returns a label that
                   only page 2 holds (fails against today's limit=100 single read).
                 - ADO httptest: DELETE …/_apis/wit/tags/dross%2Fphase%3Ax?api-version=…; ListTags filters
                   by prefix.
                 - TestEveryBoardProviderCollectsTags: for each of youtrack, jira, github, azure-devops,
                   forgejo, gitea and gitlab, the client NewBoard returns satisfies forge.TagCollector.
                   A provider added without one fails by name.
       depends:  t-3
       precond:  grep -q "type TagCollector interface" internal/forge/tags.go

  t-6  Bounded retry on 'not mergeable' arm
       files:    internal/ship/automerge.go, internal/ship/automerge_test.go
       covers:   c-2, c-9
       desc:     AutoMergePR retries the GitHub arm while gh answers "is not mergeable". Between
                 attempts it reads `gh pr view` (stops on MERGED) and sleeps through a seam
                 (armSleep = time.Sleep), with a fixed attempt bound and a total wait budget. Past the
                 bound it returns ErrArmNotMergeable (it wraps the PR number, never gh text, and is NOT
                 ErrAutoMergeUnavailable). "clean status" on any attempt still takes mergeDirectly.
       contract: - Arm stub: not-mergeable, not-mergeable, then exit 0. View: autoMergeRequest set.
                   Result: AutoEnabled, 3 arm spawns, armSleep called twice.
                 - Not-mergeable, then the view reads MERGED: Merged=true, no 2nd arm spawn.
                 - "auto merge is not allowed" on attempt 2: ErrAutoMergeUnavailable at once, no attempt 3.
                   An unrelated refusal ("Resource not accessible") is a plain error after 1 spawn
                   (no retry on real refusals).
                 - c-9: always not-mergeable. The error wraps ErrArmNotMergeable after exactly armAttempts
                   spawns, errors.Is(err, ErrAutoMergeUnavailable)==false, the result is the zero value,
                   the summed stubbed sleeps are ≤ armRetryBudget, and the test's wall clock is < 1s (no
                   real sleep leaks).
       depends:  t-1
       precond:  grep -q "func autoMergeOutcome" internal/ship/automerge.go

  t-7  GitHub adoption: edit, ready, reviewers
       files:    internal/ship/adopt.go (new), internal/ship/adopt_test.go (new), internal/ship/headpr.go,
                 internal/ship/open.go
       covers:   c-4
       desc:     OpenResult gains Draft. gitHubOpenPRByHead asks --json number,url,isDraft (through t-1's
                 ghJSON). AdoptPR(opts, found) dispatches by provider and AdoptPRFunc is its seam. GitHub:
                 `gh pr edit --title T --body B [--add-reviewer r]… -- N`, then `gh pr ready -- N` when
                 found.Draft && !opts.Draft, or `gh pr ready --undo -- N` when !found.Draft && opts.Draft.
                 The other providers return ErrAdoptUnsupported until t-12.
       contract: - Lookup stub with isDraft:true gives OpenResult.Draft==true, and the argv's --json value
                   contains isDraft.
                 - Argv walk: title "--json" and body "--draft" each sit in their flag's value slot. N is
                   after "--", and no flag is after it.
                 - Draft PR, opts.Draft=false: spawns edit then ready. Ready PR, opts.Draft=true: edit then
                   ready --undo. Draft==Draft: edit only. No reviewers: argv has no --add-reviewer.
                 - A body with a fake token: screenedGH refuses and 0 spawns happen.
                 - gh pr edit exits 1: the error names "gh pr edit #N" and gh's stderr goes to ghStderr.
       depends:  t-1
       precond:  grep -q "func gitHubOpenPRByHead" internal/ship/headpr.go

  t-8  Boardsync tag-collection core
       files:    internal/boardsync/collect_tags.go (new), internal/boardsync/collect_tags_test.go (new),
                 internal/boardsync/doubles_test.go
       covers:   c-5, c-6, c-7
       desc:     PhaseTagVerdicts(ctx, phaseIDs) lists dross/phase:<id> and the dross/task:<id>/ prefix,
                 reads carriers with ONE OR'd ListIssues per phase, and marks each tag collectable only
                 when the phase is complete and board.json links every carrier. Otherwise the tag is kept,
                 with a reason. CollectTags(ctx, verdicts) re-checks carriers at apply time, deletes
                 record-and-continue, and records a no-op when Collects()==false.
       contract: - Complete phase x, board.json links PROJ-1 (phase) and PROJ-2/3 (t-1/t-2), and only they
                   carry the 3 tags: all 3 are deleted. Why names "phases/x/changes.json status=complete"
                   and the linked keys.
                 - An unlinked PROJ-9 carries dross/phase:x and dross/task:x/t-9: both are kept, the reason
                   names PROJ-9, and t-1/t-2 are deleted.
                 - An in-progress phase y never appears in the verdicts. Collecting "ship" never touches
                   dross/phase:ship-loop.
                 - Apply-time recheck: after the verdicts, the fake adds an unlinked carrier; CollectTags
                   keeps that tag and sends 0 deletes for it.
                 - Jira-like collector: 0 DeleteTag calls, verdict outcome "noop", no error.
                 - DeleteTag 500 on one tag: the others are still deleted, and the error names the failed
                   tag.
                 - ListIssues call count == number of phases with tags (not one per tag).
       depends:  t-3, t-4
       precond:  grep -q "type TagCollector interface" internal/forge/tags.go

Wave 3
  t-9  Collect the phase's tags in phase complete
       files:    internal/cmd/phase_finalize.go, internal/cmd/phase_complete_board_test.go,
                 internal/cmd/issue_task_close_test.go
       covers:   c-5, c-7, c-8
       desc:     finalizeBoard runs PhaseTagVerdicts and CollectTags for the phase after FinalizePhase
                 succeeds. It narrates "collected N tag(s); kept M: <tag> (<reason>)". A collection error
                 is a "collect tags" finalizeStepError (t-2) naming `dross issue phase finalize <id>`.
                 The forgejo-shaped taskCloseFake gains label listing and DELETE /labels/{id}.
       contract: - TestCompleteCollectsPhaseTags: after `phase complete x`, the fake's label index holds no
                   dross/phase:x and no dross/task:x/*, and stdout says "collected".
                 - c-8: the extended TestCompleteRerunIsReadOnly re-runs BOTH `phase complete x` and
                   `issue phase finalize x`. Result: 0 non-GET requests (DELETE counted), HEAD and
                   board.json unchanged, the OpenPRFunc and AutoMergePRFunc stubs never called, exit 0.
                 - The fake answers 500 to a label DELETE: complete exits non-zero, naming "collect tags"
                   and "dross issue phase finalize x"; every card is closed; no "was not finalized".
                 - A foreign unlinked card carries dross/phase:x: exit 0, and stdout names the kept tag and
                   the card.
                 - c-7 end-to-end: after the collecting complete, `dross issue reap` (dry run) prints no
                   Missing line for x and no Unclassifiable card.
       depends:  t-2, t-5, t-8
       precond:  grep -q "func CollectTags" internal/boardsync/collect_tags.go

  t-10 Reap tag lane: plan, apply, journal
       files:    internal/boardsync/reap_tags.go (new), internal/boardsync/reap.go,
                 internal/boardsync/reap_apply.go, internal/boardsync/reap_undo.go,
                 internal/reaplog/reaplog.go, internal/boardsync/reap_tags_test.go (new),
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       covers:   c-6
       desc:     FindCollectableTags(ctx, namespaces) belongs to reap only, like FindMissing (watch and
                 doctor don't pay for it), and is in scope for the Phases and Tasks namespaces. It lists
                 every minted phase/task tag and groups it by phase into t-8 verdicts. A tag whose phase
                 dir is gone is kept: "no phase record". ReapPlan.Tags carries the verdicts. Apply collects
                 them after ApplyMissing and journals reaplog Run.Tags {name, why, outcome}. Undo names
                 the tag deletions it cannot restore.
       contract: - Fixture with 3 complete phases, 1 in progress and 1 tag for a deleted phase dir:
                   collectable = the complete phases' tags only, each with its record. The orphan is kept
                   with "no phase record". The in-progress phase is absent.
                 - --namespace Quicks: 0 ListTags calls.
                 - Dry-run path (FindCollectableTags alone): 0 DeleteTag calls.
                 - Apply with a Missing card created by ApplyMissing for phase z: the t-8 recheck sees z's
                   new card linked and collects z's tag, so the order of catch-up before tags is pinned.
                 - reaplog: a Run with Tags round-trips, and a pre-existing log with no "tags" key still
                   loads.
                 - Undo after a tag-only run: exit 0, 0 card writes, stdout "N tag deletion(s) are not
                   undone".
                 - TestSerializedFieldsDeclared passes (not_paths rows for the new json string fields).
       depends:  t-8
       precond:  grep -q "func PhaseTagVerdicts" internal/boardsync/collect_tags.go

  t-11 Chore PR names itself when arm exhausts
       files:    internal/cmd/chorepr.go, internal/cmd/chorepr_test.go
       covers:   c-9, c-2
       desc:     publishChorePR maps ship.ErrArmNotMergeable to an error naming "chore PR #N" and the
                 recovery command `gh pr merge --auto --merge -- N`. It uses only the PR number, never the
                 gh-printed URL (taint). chorePR.AutoMerge stays false. Through finalizeBoard this becomes
                 t-2's "publish board.json" step, which adds `dross issue phase finalize <id>`.
       contract: - AutoMergePRFunc stub returning ErrArmNotMergeable for #41: the error contains
                   "chore PR #41" and "gh pr merge --auto --merge -- 41", AutoMerge==false, and nothing on
                   stdout says "auto-merge armed".
                 - finalizeBoard on the protected-origin fixture with the same stub: non-zero, naming
                   "publish board.json", "#41" and "dross issue phase finalize p".
                 - The recovery recovers: a second finalizeBoard with the stub now AutoEnabled exits 0,
                   joins #41 and opens no 2nd PR.
                 - ErrAutoMergeUnavailable still gives Manual and exit 0 (existing chorepr tests green).
       depends:  t-2, t-6
       precond:  grep -q "ErrArmNotMergeable" internal/ship/automerge.go

  t-12 Adoption for forgejo, gitlab, bitbucket, ADO
       files:    internal/ship/adopt_rest.go (new), internal/ship/adopt_rest_test.go (new), internal/ship/adopt.go
       covers:   c-4
       desc:     Forgejo/gitea PATCH pulls/N {title, body}, with the "Draft: " prefix iff opts.Draft, then
                 POST requested_reviewers. GitLab PUT merge_requests/N {title, description, reviewer_ids}
                 via gitlabReviewerIDs. Bitbucket PUT pullrequests/N {title, description, draft,
                 reviewers}. ADO PATCH pullrequests/N {title, description via adoDescription, isDraft},
                 then adoAddReviewer. Reviewer failure is a warning, matching the open path.
       contract: Per provider, httptest records the requests.
                 - A draft PR adopted with opts.Draft=false ends not draft (no "Draft:" title prefix, or
                   isDraft/draft false), with title and body equal to the opts values.
                 - With opts.Draft=true it ends draft.
                 - Every configured reviewer gets a request.
                 - A rejected reviewer: title and body are still applied, and the returned warning names
                   the reviewer.
                 - AdoptPR on each of the 5 providers no longer returns ErrAdoptUnsupported.
       depends:  t-7
       precond:  grep -q "ErrAdoptUnsupported" internal/ship/adopt.go

  t-13 Ship adopts a found PR before recording it
       files:    internal/cmd/ship.go, internal/cmd/ship_test.go
       covers:   c-4
       desc:     On the FindOpenPRByHeadFunc hit (record had no PR), call ship.AdoptPRFunc with ship's
                 opts before stage (d) records the number: generated title, .dross-filtered body or the
                 explicit --body/--body-file, Draft, and reviewers (nil under --auto). Narrate "adopted PR
                 #N — replaced its title and body with ship's; marked ready; reviewers requested: …".
                 Adoption failure aborts before the record, so a re-run re-adopts.
       contract: - Lookup hit, no flags: AdoptPRFunc is called once, with Title == the generated title and
                   Draft false. Body is ship's generated body with no ".dross/" path. Reviewers come from
                   remote.reviewers. stdout contains "replaced its title and body".
                 - --body-file f: AdoptPRFunc gets f's bytes. --auto: Reviewers is nil. --draft: Draft is
                   true.
                 - Record already holds PR 132 (re-run): AdoptPRFunc is never called (idempotency edge).
                 - AdoptPRFunc errors: ship exits non-zero and changes.json PR is still 0, so the next run
                   repeats lookup and adopt.
       depends:  t-7
       precond:  grep -q "AdoptPRFunc" internal/ship/adopt.go

Wave 4
  t-14 Print and apply the tag lane in issue reap
       files:    internal/cmd/issue_reap_cmd.go, internal/cmd/issue_reap_cmd_test.go
       covers:   c-6
       desc:     RunE fills plan.Tags from FindCollectableTags, the same way it fills plan.Missing.
                 printReapPlan gains "Tags (N collectable, M kept) -> deleted", one line per tag with its
                 record, and "[kept] <reason>" lines. The "no stranded mirrors" line counts tags too.
                 No new verb and no new flag, so the CLI tree golden is unchanged.
       contract: - Dry run on a fixture with collectable tags: prints each tag with
                   "phases/<id>/changes.json status=complete" and sends 0 DELETE requests.
                 - --apply deletes exactly the listed collectable tags. A second dry run prints no Tags
                   section and "no stranded mirrors".
                 - A kept tag is printed "[kept]" and is still on the fake after --apply.
                 - The CLI-tree golden test stays green (no flag added).
       depends:  t-10
       precond:  grep -q "func FindCollectableTags" internal/boardsync/reap_tags.go

  t-15 Document tag collection, adoption, recoveries
       files:    README.md, ARCHITECTURE.md, assets/prompts/_ship.recovery.md,
                 internal/cmd/readme_board_finalize_test.go, internal/cmd/ship_prompt_test.go
       covers:   c-3, c-6, c-9
       desc:     README: the `phase complete` text (tags collected; publish-only failure named) and the
                 `issue reap` tag lane in its issue row; ship adoption. ARCHITECTURE: the issue-board-sync
                 section states the card_identity rule, plus codemap entries for PhaseTagVerdicts,
                 CollectTags, FindCollectableTags, AdoptPR and ghJSON. _ship.recovery.md: the "publish
                 board.json failed" and "chore PR not armed" cases with their commands.
       contract: - TestReadmeDocumentsBoardFinalize requires "dross/phase:" tag collection at complete and
                   the reap tag lane. It fails if README drops either.
                 - TestArchitectureDocumentsBoardFinalize requires "board.json's links are the card
                   identity" in the issue board sync section.
                 - A ship_prompt_test case: _ship.recovery.md names "publish board.json" with
                   `dross issue phase finalize <phase-id>`, and the chore-PR arm recovery with
                   `gh pr merge --auto --merge`.
                 - `dross architecture check` exits 0 (every new or moved codemap citation resolves).
       depends:  t-9, t-11, t-13, t-14
       precond:  wc -c < assets/prompts/_ship.recovery.md   (max = 5000)
```

## Coverage

| Criterion | Tasks | Proving contract |
|---|---|---|
| c-1 | t-1 | stderr banner + valid stdout JSON decodes at all 4 sites; stderr-only failure still surfaced; AST guard |
| c-2 | t-6, t-11 | not-mergeable ×2 then armed gives AutoEnabled with no manual re-run; chore path joins and arms |
| c-3 | t-2, t-15 | publish-only failure says "publish board.json", names `dross issue phase finalize`, never "was not finalized" |
| c-4 | t-7, t-12, t-13 | adopted PR gets edit, ready (or --undo) and reviewers on all 5 providers; a re-run with a record never re-adopts |
| c-5 | t-3, t-5, t-8, t-9 | after `phase complete x`, the fake holds no dross/phase:x or dross/task:x/* |
| c-6 | t-3, t-5, t-8, t-10, t-14, t-15 | reap dry run lists tags with their record and deletes nothing; --apply drains them; the second dry run is clean |
| c-7 | t-4, t-8, t-9 | collected-state fixture: 0 ListIssues, 0 CreateIssue; a GetIssue 500 never mints; reap after complete shows no Missing or Unclassifiable for x |
| c-8 | t-9 (t-4 makes it possible) | re-running complete and finalize sends 0 non-GET requests; HEAD, board.json and the PR seams untouched |
| c-9 | t-6, t-11, t-15 | always not-mergeable: ErrArmNotMergeable after armAttempts, stubbed sleep within budget, never AutoEnabled; complete names chore PR #N and the recovery |

All 9 of 9 criteria are covered.

## Judgment calls

- **c-7 before tag deletion.** I put c-7's identity work (t-4) in wave 1, tested against fixture cards that carry no tags. I rejected ordering it after the collectors, because then c-7 could only be proven through deletion and a regression in either half would look the same.
- **"Label lookups are skipped".** I read the locked decision as: for a complete phase, a board.json link is never second-guessed by a label lookup. A read error on a linked card is an error, and strays come from links. Label lookups stay only for cards board.json does not link. I rejected skipping every lookup for complete phases: a phase with no recorded link would then always get a duplicate card, the exact c-7 failure.
- **finalizeCard stops re-adding identity labels for complete phases (t-4).** I rejected leaving it as is: a re-run on a reopened card would quietly re-mint a collected tag, and the c-8 "changes nothing" contract would then depend on cards never being reopened.
- **Arm retry lives in ship.AutoMergePR (t-6), not chorepr.** I rejected the deferred note's "push both chore commits before one arm" alternative: it narrows the race but does not close it, and c-2 is about the mergeability recompute, not the number of pushes.
- **c-9's recovery command.** publishChorePR names `gh pr merge --auto --merge -- N`, which works for every routeBaseChores caller. The finalize wrapper adds `dross issue phase finalize <id>`. I rejected a finalize-only message, because the record-route chore publishes inside complete (phase.go:522/736) would stay unnamed.
- **Exhausted arm is not ErrAutoMergeUnavailable.** I rejected reusing the sentinel: chorepr maps it to Manual with exit 0, which is exactly the "reports done" that c-9 forbids.
- **Tag lane modelled on catch-up.** The tag lane is a ReapPlan section scoped by the Phases and Tasks namespaces, like Missing. I rejected a new ReapLanes entry: lanes are board.Board field names validated by reflection (TestEveryBoardNamespaceHasAReapPath), and a "Tags" lane has no board.Board field.
- **Carriers read with one OR'd ListIssues per phase, not per tag.** On DRO's 1243 tags, about 82 queries replace about 1243. I accepted the remaining risk: GitHub's ListIssues reads only its first page of 50. A truncated carrier list could hide an unlinked carrier, but phases carry far fewer than 50 cards.
- **Adoption failure is fatal before the record (t-13).** I rejected a warning: once changes.json holds the number, the re-run takes the record path and never adopts again, so a soft failure would be permanent. A reviewer-only failure stays a warning, matching the open path.
- **c-4 covers all 5 ship providers (t-12).** The criterion has no provider scope. I rejected a GitHub-only scope, which would leave c-4 false on 4 providers.
- **Tag deletions are journalled but not undone.** Undo says so instead of recreating tag objects. I rejected recreating them, because restoring the object without re-attaching it to the same cards is a false undo.
- **t-1 and t-10 exceed the 5-file guideline.** Each is one layer of mechanical, same-shaped edits, and splitting them would separate an AST guard (t-1) or the journal (t-10) from the code it pins.
- **Doc edits are batched into one task (t-15) with guard-test contracts.** I rejected spreading them across feature tasks, because README and ARCHITECTURE phrase guards would then go red mid-phase as each feature landed.
