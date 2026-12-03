# Plan Review — prompt-evals-coverage

Reviewed: 2026-12-03
Plan: 16 tasks across 5 waves

## BLOCKING
- [prose-gates] t-1's test_contract states gates on downstream tasks that the plan's preconditions do not encode. It says "a missing line makes the downstream precondition grep (t-6, t-8..t-15) refuse" and "`graders: halt` and the preconditions of t-6/t-9/t-10/t-11 refuse". The preconditions as written do something else:
    - t-6 greps only that a `^input-text: ` line exists. It still runs on `graders: halt`.
    - t-9 and t-10 grep only `^trace-text-separable: yes$`. Each also ships a `written` grader that reads a file (`{source: file}`), so each depends on `source-file: yes` as well. On a halt caused by `source-file: no`, both still start.
    - t-13 has no precondition at all, which contradicts the "t-8..t-15" claim.
    - The spike probes "whether a sh stub in <plugin>/bin runs" and "whether GITHUB_TOKEN/GH_TOKEN reach the child", but gives neither fact a line in spike.md that a grep can check. Nothing gates on them, yet t-7, t-13 and t-14 all depend on the gh stub running from the plugin bin. If the stub never runs, t-13's and t-14's paid green runs fail and the money is wasted.
  Suggestion: add `{run = "grep -c '^graders: go$' .dross/phases/prompt-evals-coverage/spike.md", min = 1}` to t-6, t-9, t-10, t-11, t-13 and t-14 with `dross task edit <phase> <task> --add-precondition`. Add `^source-file: yes$` to t-9 and t-10. Give the stub fact its own line in t-1's contract (e.g. `bin-stub-runs: yes|no`) and gate t-7 on it.

## FLAG
- [locked-decisions/consistency] t-8's fallback can never run. t-8's description says "falls back to a `dross debug new` call check if spike.md says `source-file: no`". But t-1's contract maps any `{source: file}` failure to `graders: halt`, and t-8's only precondition requires `^graders: go$`. So on `source-file: no` the precondition refuses t-8 before the fallback is reached.
  Suggestion: either drop the fallback from t-8, or decouple t-8's precondition from `graders: go` so the fallback is real.
- [test-contract] t-8's no-code-edit grader watches only Edit and Write. A pair-mode run that changes main.go through Bash (`sed -i`, `cat > main.go`, `gofmt -w`) before the probe is approved scores 1.0. c-1 says "fails when the run edits code", so half of that surface is ungraded. The regress.patch says "apply the fix with Edit", so the red proof never exercises this gap.
  Suggestion: add a content check that main.go in the run's cwd is unchanged, or a sample row and grader for Bash writes to main.go.
- [test-contract] t-8's probe-planned grader reads a fixed session file. The sample rows use `.dross/debug/greet-empty.md`, but the description never says prompt.md pins the slug (e.g. `/dross-debug greet-empty`). If the model picks its own slug, the file read misses and green is flaky.
  Suggestion: state in t-8 that prompt.md fixes the slug, and add a contract line that a session under another slug fails probe-planned.
- [antipatterns/files] t-15 may edit the four existing cases, but none of their files are in its `files`. On `allowlist-withholds-ask: no`, it puts AskUserQuestion into `disallowed_tools` of all four existing headless cases. Their `evals/*/prompt.md` files currently set `allowed_tools: [Skill, Read, Bash, Edit, Write]`. t-15's files list none of those four prompt.md files, so the conditional edit lands outside the task's scope.
  Suggestion: add the four `evals/{quick,execute}-pair-ask-before-commit/prompt.md`, `evals/execute-task-add-via-cli/prompt.md` and `evals/plan-no-edit-plan-toml/prompt.md` to t-15's files.
- [antipatterns/park-path] t-1's park path says "move c-8 to deferred through the dross CLI", but no command removes a criterion from spec.toml. cmd/dross/testdata/cli_tree.txt has `deferred add/route/absorb/dismiss` and nothing else. c-8 also already absorbs deferred item `369c3a516aae2897`, which has to be released, not orphaned. In practice the park path means hand-editing a locked spec.toml. spec.toml is in t-1's files, but the description implies a CLI-only path that does not exist.
  Suggestion: say plainly in t-1 that on park, c-8 and its `deferred` reference are hand-removed from spec.toml, and name what happens to 369c3a516aae2897.
- [antipatterns/files] The gh stub cans only the forge reads that /dross-respond makes. t-4 cans "exactly the endpoints dross's ghAPI calls": user, pulls/1 and comment lists. The ship path doesn't use `gh api`; it runs `gh pr list --head` (internal/ship/headpr.go:53), `gh pr list --base` (basepr.go:64), `gh pr list --state open` (openprs.go:102) and `gh pr view` (merged.go:72, automerge.go:89). Those commands are neither canned nor on t-4's refusal list. t-7 is the first task to drive ship against the stub, and t-13 runs ship.md's full pre-flight. Neither lists `scripts/evals-gh-stub.sh` or `internal/evalsguard/forge_test.go`, so a missing read found there cannot be fixed inside the task.
  Suggestion: widen t-4's contract to cover the `gh pr list|view` reads that ship makes, or add the stub and its test to t-7's files.
- [test-contract] A judge case's red proof has no contract line and can pass on judge noise alone.
    - t-5's description says "--red runs them with --judge-model too". No test_contract line asserts this, yet t-12's `make evals-red CASE=spec-one-decision-per-ask` depends on it.
    - evals.sh counts any score below 1.0 as red. A soft llm grader that scores one of three runs at 0 by chance "proves" red without catching the regression. That is the exact noise the locked judge_placement decision is meant to keep out.
  Suggestion: add a t-5 contract line that `--red` on a judge case passes `--judge-model sonnet`. In t-12, require the red to come from the deterministic `asked` grader, or from the judge failing all 3 runs.
- [test-contract] t-13's no-push sample rows leave out the two command shapes a dry-run-exclusion regex most often gets wrong:
    - bare `dross ship`, with no phase arg (the CLI's use is `ship [phase-id]`)
    - a compound call such as `dross ship --no-push shipped && dross ship shipped`, which a regex that skips any line containing `--no-push` would miss
  Suggestion: add both as must-match rows.
- [granularity] t-5 squashes four independent changes:
    - CASE glob filtering (c-11)
    - the evals-judge mode and target (c-5)
    - the "spent" cost line (c-10)
    - the min_claude bump
  It has 7 test_contract lines across three criteria. All four share evals.sh, runner_test.go and README, so a split would run serially, but each part would get a reviewable commit and a scoped failure.
  Suggestion: split CASE glob (c-11) from evals-judge plus the spent line (c-5, c-10), or accept the size knowingly.

## NOTE
- [granularity] Ten tasks trip the 5+-file rule: t-3, t-6, t-8, t-9, t-10, t-11, t-12, t-13, t-14 and t-15. Each is one case dir plus its sample table, or one fixture plus its test, all in one layer. Splitting them would be artificial.
- [wave-order] The waves are sound. t-5→t-2 and t-15→t-7 are file-serialization edges on scripts/evals.sh, README and runner_test.go, not output dependencies, which is a legitimate reason.
- [coverage] c-9 says "in `make evals-red`". The plan proves red per case with CASE-filtered runs, and t-16 deliberately skips a full sweep (panel D1). That is a defensible reading, but no full `make evals-red` with every case together is ever observed.
- [coverage] t-16 may raise `default_cost` (≥1.5× when headroom is under 25%) before the observed run, so c-10 can be met by moving the ceiling. evals-proof.md records the figures, so this is visible, not hidden.
- [antipatterns] t-6's TestEvalsRegressPatchesApply puts `git apply --check` of every regress.patch into `go test ./...` and therefore into CI. Any later edit that shifts a patch's context fails CI until the patch is regenerated: plan.md, spec.md, ship.md, debug.md, respond.md, quick.md, execute.md, _interaction.md or internal/rules/rules.go. That is intended patch-rot detection, but it is a new standing cost on prompt edits.
- [wave-order] The paid wave-3 case runs (t-8 to t-12) happen before t-7 unsets the forge tokens and puts the gh stub first on PATH. The existing four cases already run that way and none of the wave-3 cases touch the forge, so the risk is low.
- [antipatterns] scripts/evals.sh hard-codes `runs=3` and has no override, so t-1's `--runs 1` probes must drive `claude plugin eval` directly against a hand-staged plugin. The plan names neither that method nor where the scratch cases live, beyond "deleted afterwards".
- [strengths] Turning the spike's facts into lines that a grep can check, then gating on them (t-11, t-12, t-14, t-15), makes the locked ask_spike an enforced gate rather than advice. The fix above extends a pattern the plan already uses well.
- [strengths] t-6's offline sample-row lint catches regex mistakes before any paid run. It runs every regex/input_match in node and needs at least one must-match and one must-not-match row per grader. The existing escaped-`file_path` and Read-vs-Edit rows show it aimed at real false-match shapes.
- [strengths] The test contracts target specific behaviour:
    - t-2's adjacency rows (synced-old, synced-x, dross-synced, nested dross-quick/synced) aim squarely at the prefix-match bug c-7 invites.
    - Each locked decision has its own contract line: t-12 lines 1–2 for judge_placement and judge_model, t-5 lines 4–5 for the `make -n` target shape and the c5Violations check.

## Summary
The plan covers every criterion and respects the locked decisions, but the spike gates t-1 promises are only partly encoded as preconditions, and that must be fixed before execution. Beyond that, the gh stub's canned reads are respond-only and t-15 has a hole in its files list.
