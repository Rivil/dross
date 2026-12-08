# Plan Review — ship-loop-hygiene

Reviewed: 2026-12-08
Plan: 18 tasks across 5 waves

## BLOCKING
- [prose-gates] t-18's description opens with a start condition in prose: "After `make install` (r-01), run `dross issue reap`…" and "never under --solo without an ask". The task has no `preconditions` entry. A stale installed binary has no tag lane, so the "first dry run lists > 0 collectable tags" contract would go red for the wrong reason, or a pre-lane `reap --apply` would run against live DRO. Memory records this exact failure ("stale binary bites ship"). The human "yes" before `--apply` can't be a precondition, but the binary-freshness gate can.
  Suggestion: encode it the way one-way-door-decisions t-8 did, e.g. `dross task edit ship-loop-hygiene t-18 --precondition '{run = "strings $(command -v dross) | grep -q \"collectable\""}'`. Use whichever string t-16 adds to the reap output.

## FLAG
- [files] t-6 says "automerge.go leaves the guard allowlist". That allowlist lives in t-1's guard test (`internal/ship/ghrun_test.go`), which is not in t-6's `files`. A --solo writer scoped to task files can't make the edit.
  Suggestion: add `internal/ship/ghrun_test.go` to t-6's files.
- [files] t-9 makes `AdoptPR` (adopt.go) return ErrAdoptUnsupported for every non-GitHub provider "until t-11". To wire the REST providers in, t-11 has to edit the dispatch in `internal/ship/adopt.go`, but its files list only `adopt_rest.go` and `adopt_rest_test.go`.
  Suggestion: add `internal/ship/adopt.go` to t-11's files.
- [files] t-14 promises "ApplyTags runs after Apply/ApplyMissing", and its contract is "red if collect runs before ApplyMissing". `boardsync.Apply` is the only apply entry point (issue_reap_cmd.go:76) and calls `ApplyMissing` at `internal/boardsync/reap_apply.go:197`. That file is not in t-14's files, so the ordering t-14 tests can only be wired from there or from t-16's RunE.
  Suggestion: add `internal/boardsync/reap_apply.go` to t-14, or move the ordering contract to t-16.
- [locked-decision-adjacent] t-14 and t-16 disagree on what `--apply` deletes. t-14 wants catch-up's freshly minted tags for phase P "collected in the same run". Those tags don't exist when the dry-run plan is built, so the preview can't list them. t-16 asserts "--apply deletes exactly the listed tags". The locked backfill_surface decision makes the dry run the record-justified list that --apply deletes. Deleting tags the dry run never showed breaks that.
  Suggestion: decide one rule and state it in both tasks' contracts. Either the plan lists P's to-be-minted tags, or fresh catch-up tags are left for the next run.
- [files] t-8 says "if a package-level json-tagged type is added, update internal/cmd/testdata/pathfence_scan/not_paths.txt in lockstep", but that file is not in t-8's files. This is the companion-file gap recorded from milestone-closeout-check, where it cost 5 asks.
  Suggestion: list `not_paths.txt` in t-8's files, or make the function-local decode struct mandatory and drop the conditional.
- [wave-order] t-18 drains DRO, which is a YouTrack board (project.toml `[board] provider = "youtrack"`). Its depends_on is only t-16, and the t-16 → t-14 → t-10 → t-5 chain never reaches t-7, which adds the YouTrack `DeleteLabel`/`ListLabelNames`. The wave number hides the gap, but anything that reads depends_on would start t-18 without the backend it runs on.
  Suggestion: add t-7 to t-18's depends_on.
- [coverage-fidelity] c-1 says "Every gh call dross parses as JSON … on a real gh failure its stderr is still surfaced". t-1 narrows this to "the four ship/complete JSON readers" and keeps ListOpenPRs' stderr discard (openprs.go:114) as a "user decision". That decision exists only in plan prose. spec.toml has no decision or amended criterion for it, so /dross-verify will read c-1 literally and find a gh JSON reader that swallows stderr.
  Suggestion: amend c-1's text, or record the ListOpenPRs carve-out as a spec decision, before execution.
- [test-contract] t-10 applies the `ListLabelNames` prefix boundary to every backend ("collecting foo never deletes dross/task:foo-bar/t-1"), but only t-5 pins it per backend, and only for REST. t-7 (YouTrack, the backend the c-6 drain actually runs on) has no `ListLabelNames` contract at all: no paging result and no foo vs foo-bar check. t-8 has none for ADO's `_apis/wit/tags` listing. t-10's boundary test runs on faultBoard, so a YouTrack listing that over-matches would pass every contract.
  Suggestion: give t-7 and t-8 the same `ListLabelNames("dross/task:foo/")` never-returns-`foo-bar` contract that t-5 has.
- [test-contract] `--draft` on an adopted PR that is already ready behaves differently by provider. On GitHub, t-9 "never re-drafts". On GitLab and Forgejo, t-11 prefixes "Draft: " when Draft=true, which does re-draft a ready MR. ADO only asserts "no isDraft:false", and Bitbucket's Draft=true case is unspecified. c-4 asks for "the same state as one ship opened", which ship can't deliver uniformly while this is undecided.
  Suggestion: pick one behaviour for Draft=true on a ready PR and assert it in both t-9 and t-11.
- [wave-order] t-12 and t-13 are both in wave 3 and both change `finalizeBoard`'s observable behaviour. t-12's board-route recovery test runs a second `finalizeBoard`. t-13 adds `CollectPhaseTags` after publish, and with it label-listing and DELETE traffic that t-12's fake (phase_complete_arm_test.go) won't route. Whichever task lands second inherits a red test it didn't plan for.
  Suggestion: make t-12 depend on t-13 (both stay in wave 3 by ordinal), or have t-12's fixture use t-13's extended `taskCloseFake`.
- [granularity] t-3's and t-4's contracts both use an "already-collected" / "collected" fixture: linked cards that carry no identity labels. Both are in wave 1, in the same `boardsync` test package, with separate new test files. Neither owns the fixture, and `doubles_test.go` belongs to t-10 in wave 2. Two writers defining the same helper is a package-level duplicate-symbol compile break.
  Suggestion: name which task builds the fixture, and where, or give each its own distinctly named local fixture.
- [granularity] t-1 (5 files: ghrun.go/_test plus three reader conversions) and t-17 (5 files: README, ARCHITECTURE, a prompt partial and two guard tests) are at the 5-file threshold. Both stay inside one layer, so splitting is optional.
  Suggestion: leave t-1 as is. Consider splitting t-17's prompt partial (`_ship.recovery.md` + ship_prompt_test.go) from the README/ARCHITECTURE pair, because the prompt edit carries the r-01 install step and the doc edits don't.

## NOTE
- [coverage] All 9 criteria are covered: c-1 (t-1, t-6), c-2 (t-6, t-12), c-3 (t-2, t-17), c-4 (t-9, t-11, t-15, t-17), c-5 (t-5, t-7, t-8, t-10, t-13, t-17), c-6 (t-5, t-7, t-8, t-14, t-16, t-17, t-18), c-7 (t-3, t-4, t-10, t-13), c-8 (t-4, t-13), c-9 (t-6, t-12, t-17).
- [files] Every missing path (ghrun.go, labels.go, collect.go, reap_tags.go, adopt*.go, azureboards_tags*.go, the new test files) is created by the task that lists it. Every referenced existing symbol resolves: boardNotFinalized, routeBaseChores, labelledTaskCards, mergeLabels, missingFor, PriorLabels, taskCloseFake, faultBoard, TestCompleteRerunIsReadOnly, gitlabReviewerIDs, adoAddReviewer.
- [scope-check] `reap_discover.go` needs no change. `Discover` skips board.json-linked cards before classifying them by identity label, and collection only deletes tags whose carriers are all linked. The plan's omission of that file is correct. The `_ship.recovery.md` edit is exempt from TestPromptByteBudget (partials are excluded), and cli_tree.txt records only use/short/flags, so t-16's "Long only" claim holds.
- [operational] t-10's algorithm makes one `ListIssues(State all, [tag])` per tag plus a recheck before each delete. With ~1243 tags on DRO, t-18's `--apply` is roughly 2.5k+ YouTrack requests. t-18 has no duration estimate, so warn the user before the apply.
- [strengths] The contracts are written red-first and say what fails: "red under today's DeletePhase + label fallback", "red if collect runs before ApplyMissing", "red if exhaustion is folded into Manual". Each pins the regression it guards, not just the happy path.
- [strengths] The locked card_identity decision is carried through consistently. t-3 makes the board.json link the resolution, t-4 stops re-minting and undo restoring tags, and t-10 runs the delete-only-when-every-carrier-is-linked rule with an apply-time recheck. The c-7 round trip (finalize → collect → FindMissing empty → second finalize makes no writes → Discover clean) proves it end to end.
- [strengths] c-8 extends the existing TestCompleteRerunIsReadOnly (no non-GET requests including DELETE, HEAD and board.json unchanged, OpenPRFunc/AutoMergePRFunc never called) instead of adding a parallel test. The one-way live drain (t-18) is isolated as its own pair-gated task.

## Summary
The plan is well-specified and fully covers the criteria. It should not proceed until t-18's binary-freshness gate is encoded as a precondition. Fix four companion-file gaps (t-6, t-8, t-11, t-14) and the t-14/t-16 dry-run-vs-apply contradiction before execution.
