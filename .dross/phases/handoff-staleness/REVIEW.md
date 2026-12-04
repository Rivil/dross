# Plan Review — handoff-staleness

Reviewed: 2026-11-30
Plan: 3 tasks across 3 waves

## BLOCKING
(none)

## FLAG
- [test-contract] t-1 deliberately writes `- head: (no git)` into the auto-snapshot (and an unborn-HEAD repo makes `git rev-parse HEAD` fail the same way), but t-2's resolution order feeds whatever value it parsed straight into `cat-file -e <sha>^{commit}`. A `(no git)` or otherwise non-hex value therefore renders "recorded commit not found" instead of the pre-phase line that c-5 requires when there is no recorded SHA. No t-2 contract row covers a malformed or placeholder `head:` value. The only "outside a git repo" row tests status running outside git, not a `(no git)` value read inside a repo.
  Suggestion: add a t-2 contract row: auto-snapshot `- head: (no git)` (or a non-40-hex value) inside a repo → handoff: line byte-identical to the no-SHA golden. Also state in the description that only a 40-hex value counts as a recorded SHA.
- [test-contract] t-2's description says to parse "the header `head:` outside `## Auto-snapshot`". Read literally, that matches a `head:` token anywhere in `## Thread`, `## Next` or `## Open loops` prose, such as "detached head: …". Free-text matching like that would produce a false "not found" or off-lineage note. No contract row pins the parse to the header line (line 2, `·`-delimited).
  Suggestion: scope the parse to the second header line in the description, and add a contract row where body prose contains `head:` and the header has none, so the result falls through to the auto SHA or no-SHA.
- [test-contract] c-7 names "the branch it was recorded on". t-2 reads only the header `branch:`. When the SHA comes from the auto-snapshot fallback (header has no `head:`), it is unspecified whether the off-lineage note uses the auto-snapshot `- branch:` or omits the branch. The off-lineage contract row exercises only the header-branch and no-branch cases.
  Suggestion: state which `branch:` pairs with which SHA source (the branch from the same place the SHA was read is the natural choice), and add the auto-fallback off-lineage case to the contract.
- [wave-order] t-2 (wave 2) does not strictly need t-1's output. The `head:` format it parses is fixed in the plan text (header `· head: <sha> ·`, auto-snapshot `- head: <sha>`), and every t-2 contract row builds its handoff fixture by hand. t-2 could run in wave 1 alongside t-1. The t-3 → t-2 dependency is justified because t-3 quotes t-2's note wording, which the plan does not fix.
  Suggestion: drop t-2's `depends_on = ["t-1"]` and move it to wave 1, or keep the order and accept the serialisation as deliberate.

## NOTE
- [coverage] All 8 criteria are covered: c-1/c-2 → t-1; c-3/c-4/c-5/c-7/c-8 → t-2; c-6 → t-3. Both locked decisions are honoured. t-2's description cites sha_source and stale_threshold, the threshold is a constant at >= 10, and nothing touches project.toml.
- [strengths] t-2's contract is strong. The 0/9/10 boundary row names the specific mutations it kills (threshold at 9 or 11, `>` vs `>=`). The pause-SHA-wins row tests the locked sha_source in both directions. The c-5 row pins the exact pre-phase golden string.
- [strengths] t-3 adds a `head:` refresh to resume's §2 header-line Edit. That closes a loop the spec does not spell out: without it, a reconciled handoff with kept items would keep reading stale on every later status.
- [strengths] t-1 matches the existing degrade pattern: `(no git)`, like the branch and dirty lines. It also reuses the existing merge byte-stability test (TestPauseAutoIdempotentMerge) rather than inventing a new invariant.
- [granularity] t-1 bundles a Go change (c-2, autoSnapshot) with a prompt change (c-1, pause.md) under one commit. It stays at 4 files and the shared `head:` format justifies keeping them together. Not a split demand.
- [rules] r-01 (make install after prompt/Go edits) is not violated, but c-1 and c-6 are LLM-prompt behaviours. The contracts can only prove the prompt text, not that /dross-pause and /dross-resume behave correctly once installed. That ceiling is expected for prompt criteria, and verify should map them to the prompt-test rows explicitly.
- [execution] t-2 creates a new test file, internal/cmd/status_handoff_test.go. Existing handoff tests live in status_test.go. Per the tracked-only ratchet convention, `git add -N` it before the pre-gate so TestNoTestLost and the secret self-scan see it.

## Summary
The plan is sound and fully covered with sharp contracts. The real gap is t-2's handling of a non-SHA `head:` value (notably t-1's own `(no git)` placeholder), which as written breaks c-5. Tighten t-2's parse scope and contracts before executing.
