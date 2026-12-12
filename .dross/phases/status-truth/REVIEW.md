# Plan Review — status-truth

Reviewed: 2026-12-12
Plan: 10 tasks across 2 waves

Re-review of the edited plan.toml (uncommitted diff against 91fbbb18). Both blocking findings from the first pass are resolved; see NOTE. spec.toml is unchanged, so the spec-fidelity flags still stand.

## BLOCKING
(none)

## FLAG
- [prose-gate] Two ordering claims are enforced only by document order, never by depends_on. These are t-5's "Runs after t-4 (both edit status.go)" and t-9's "Runs last in wave 2" (plus the header comment). Moving t-10 above t-9 makes the happy path match the prose. But `Plan.NextRunnable` (internal/phase/phase.go:472) skips any task that is not pending. So a failed t-4 lets t-5 rewrite suggestNext on top of a half-applied waiting arm, and a failed t-10 lets t-9 run without it. t-9 does not appear to need t-10's output: its README scope and outage fixture never touch `phase complete`. So the t-9 case is mostly harmless, unless the README fix below lands in t-9.
  Suggestion: accept knowingly (panel D12 avoided a third wave), or add `t-4` to t-5's depends_on and `t-10` to t-9's if t-9 is to document complete's new behaviour.
- [spec-fidelity] t-10 ships a known violation of c-12. c-12 says "a phase removed or renamed on one side is not brought back". t-10's own "Known limit" says that m synced into phase/x and then deliberately deleted on phase/x comes back. The limit was accepted at plan time, but spec.toml still makes the unqualified promise, so verify can produce a counterexample and mark c-12 partial.
  Suggestion: before execute, narrow c-12's wording or record the limit as a decision in spec.toml.
- [spec-fidelity] t-3 refuses a local-only branch when an origin remote exists, naming `git push`. c-11 lists only two refusals: a branch that doesn't exist, and the milestone's own branch. A local-only branch does "exist", so the refusal is a reasonable design that the spec text does not sanction. It prevents `TestBaseRuleMatchesPRTarget` from calling the branch gone immediately.
  Suggestion: amend c-11 (or add a decision) to name the local-only refusal so verify does not score it as a c-11 miss.
- [companion-files] t-3's prompt edit sits on a byte-budget cliff. assets/prompts/milestone.md is 14,974 bytes against `promptByteCap = 15000` (assets/budget_test.go:17), so there are 26 bytes of headroom. Line 41 ends "`create` is its only writer — there is no `milestone set base`." Any replacement that names `dross milestone set <version> milestone.base <branch>` is longer and fails TestPromptByteBudget unless something else is trimmed.
  Suggestion: tell t-3's description to keep the rewrite byte-neutral or trim elsewhere in milestone.md, or add a contract row saying TestPromptByteBudget stays green.
- [companion-files] internal/cmd/testdata/pathfence_scan/not_paths.txt is listed only in t-8. TestEveryPathShapedFieldIsDeclared fails on any new serialized string field anywhere in the module. t-1's "Pure Decode (bytes)" may define a slim phases-only struct, and t-2's marker file may carry an encoded record. Neither writer can add the ledger row, because the file is outside their task files. This is the plan companion-files gap recorded before.
  Suggestion: add not_paths.txt to t-1 and t-2's files, or state in their descriptions that they add no tagged string fields (Decode reuses `milestone.Milestone`; the marker has no encoded body).
- [file-coverage] t-4 and t-7 both change what `suggestNext(root, proj, st)` (internal/cmd/status.go:267) must compute. t-4 needs repoDir and main for waiting phases; t-7 needs repoDir and version for milestoneNext. Its other callers, internal/cmd/reentry.go:99 and internal/cmd/pause.go:117, are listed only in t-5. If either task changes the signature rather than deriving those values from root and proj, the build breaks in files that task's writer cannot touch.
  Suggestion: state in t-4 and t-7 that suggestNext's signature stays fixed, or add reentry.go and pause.go to their files.
- [file-coverage] t-10 changes `dross phase complete`'s observable behaviour: it merges the roadmap and adds a new "the roadmap was not checked" message. README.md:224 documents `complete` in detail. README.md is not in t-10's files, and t-9's README scope is "status, milestone and the t-6 refusal".
  Suggestion: add the `phase complete` sentence to t-9's README scope (and then add `t-10` to t-9's depends_on), or add README.md to t-10.
- [test-contract] t-2's row "GOOS=windows go build ./... succeeds" is a manual command, not a test. The row itself says no PR CI job builds Windows, and the solo writer runs only scoped tests. Verify has nothing to map this row to, and nobody is bound to run it.
  Suggestion: make it a test (for example, a `go build` subprocess with GOOS=windows over ./internal/gatestate), or move it into the description as a command the executor must run and record.
- [granularity] t-9 is a split candidate. It carries two independent warnings, dead base (c-4) and roadmap divergence (c-5), each on two surfaces with distinct stdout, `# warning:` and stderr formatting. It also carries the cross-surface outage fixture (c-10) and the README pass: 5 files, 12 contract rows. t-5 (5 files, three surfaces, 11 rows) is borderline; panel D11 already names splitting c-2 out as its fallback.
  Suggestion: consider splitting t-9 into a dead-base task and a divergence task, with the outage fixture in the later one. Keep t-5 whole unless it stalls.

## NOTE
- [resolved] The first-pass BLOCKING on t-6 vs locked `verify_in_flight` is fixed. The description now says "even when that phase is complete (locked verify_in_flight)", and the contract row now reads "on the current phase it refuses even when that phase is complete", which matches the locked choice.
- [resolved] The first-pass BLOCKING on t-9's run order is fixed for the happy path. t-10 now precedes t-9 in document order, so NextRunnable picks t-6, t-7, t-8, t-10, t-9, matching the header comment. The residual failed-task case is the prose-gate FLAG above.
- [format] t-6's description and test_contract were re-serialized as single-line strings, presumably by `dross task edit`. This is harmless, but they no longer match the other tasks' multi-line style.
- [coverage] All 12 criteria are covered: c-1 by t-7; c-2 by t-5; c-3 by t-4 and t-8; c-4 by t-3 and t-9; c-5 by t-1 and t-9; c-6 and c-9 by t-2 and t-6; c-7 by t-5; c-8 by t-7; c-10 by t-4, t-5, t-7 and t-9; c-11 by t-3; c-12 by t-1 and t-10.
- [wave-order] Every wave-2 dependency is real: t-6 needs HoldVerify (t-2); t-7 and t-10 need roadmapAt/MergeRoadmap (t-1); t-8 needs waitingPhases (t-4); t-9 needs t-1, t-3 and t-4. No wave-2 task could drop to wave 1.
- [file-existence] Every referenced file either exists or is created by its own task. The new ones are milestone/roadmap.go, cmd/milestone_roadmap.go, gatestate/flock_{unix,windows}.go and verifymark.go, cmd/milestone_base.go, verify_inflight.go, milestone_next.go, phase_roadmap.go and milestone_warnings.go. classifyPhase lives in internal/watch/drift.go:96, as t-8 assumes.
- [spec-reading] t-7 answers "merge its PR" when one phase is only shipped with its PR open. That makes status stricter than the close-out gate, which counts shipped as done via phase.Done. It is a defensible reading of c-8's "every roadmap phase done", but verify should read c-8 the same way.
- [forbidden-actions] No rule violation: runtime is native, and no forbidden tool is implied. Under r-01, the prompt edits in t-3 (milestone.md) and t-8 (watch.md) need `make install` before anyone relies on them live.
- [strength] The test contracts are unusually concrete. They name the guarding test (TestMergeRoadmapDoesNotRevive, TestBaseRuleMatchesPRTarget, TestVerifyMarkClearsWhenHolderDies), state the counterfactual that must fail ("a plain union fails...", "the merged row fails today", "today 2"), and pin no-side-effect snapshots (HEAD, branch list, porcelain, state.json bytes).
- [strength] The plan anticipates repo guard rails: secretscan writer registration, the not_paths row for t-8's `waiting`, TestWatchPromptNamesEveryDigestField, x/sys moving to a direct dependency, pinned tests inverted in place under their names (TestMilestoneGetBaseReadableNotSettable at milestone_test.go:232), and milestone_pr_base_test.go left unedited.
- [strength] The hybrid c-12 merge closes the revival case a plain three-way merge would miss. Milestone-side removals are judged against the pre-landing merge-base, phase-side removals against the fork point. Its residual gap is stated rather than hidden.

## Summary
No blockers remain after the edits. Before executing, the author should reconcile c-11/c-12's spec wording with the behaviour the plan knowingly ships and fix the milestone.md byte budget and not_paths companion-file gaps; the rest are judgement calls.
