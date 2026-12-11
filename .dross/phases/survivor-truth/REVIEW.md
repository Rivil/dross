# Plan Review — survivor-truth

Reviewed: 2026-12-10
Plan: 14 tasks across 5 waves

## BLOCKING
(none)

## FLAG
- [files] Four tasks break a test file that is not in their `files`. A solo writer confined to the task's files would stop there.
  - t-7: the new `file:line (OP)` entry fails `TestVerifySummaryPrintsPackagesAndSurvivors`. `internal/cmd/verify_summary_test.go:43` expects `verify.go:77 NOT COVERED`. I confirmed this by changing the format in a scratch copy. The file is listed only in t-3.
  - t-8: giving `CoverageClassifier` a column stops `internal/verify/notcovered_test.go` compiling, because its `fakeCoverage` implements the three-argument method (line 13).
  - t-11: deleting `CoverageAt` stops `internal/survivor/drain_test.go` compiling (line 97, `TestCoverageWithoutGoIsUnknown`).
  - t-13: setting status only for the current phase fails `TestVerifyFinalizeOwnsTheVerifiedStatus` in `internal/cmd/verify_absorb_test.go`, whose fixture sets no current phase. Confirmed in the scratch copy.
    Suggestion: add each file to its task. For t-13, also decide what finalize does when state names no current phase.

- [rescore-scope] t-10 and t-13 hinge on whether "a survivor count moved", and neither says which counts. Every example is in-scope (`unclassified_in_scope`). The drain partial that t-14 repoints at rescore is mainly about the `unclassified` state, which is out-of-diff survivors. If only `unclassified_in_scope` counts, accepting or routing an out-of-scope survivor and then rescoring writes nothing: its FLAG, its `[[survivor]]` record and the "filtered N" NOTE all stay. That misses c-11 ("updates the survivor counts and findings") for the main drain case, and no contract line would catch it.
    Suggestion: list the counts that count as moved, including the out-of-scope undisposed total, and add a contract line that accepts one out-of-scope survivor and checks its FLAG and `[[survivor]]` record go away.

- [wave-order] t-10 depends only on t-7, but its contract asserts that `Placement` is unchanged. t-8 adds that field, in the same wave. If t-10 runs first or in parallel, its test does not compile.
    Suggestion: make t-10 depend on t-8 (which moves it, t-13 and t-14 down a wave), or move the Placement assertion to t-13.

- [fixture] t-6's fixture needs a one-line arm with a body (`case a == b: x = 1`). gofmt always splits that onto two lines, which I confirmed. A `.go` fixture therefore makes `gofmt -l .` (this repo's `format_command`, clean today) report a file, and any `gofmt -w` removes the case c-1 and c-2 are proven on.
    The common multi-line arm is checked only against recorded profiles, not the live run.
    Suggestion: have the test write that source to a temp module, or store it under a non-`.go` name, and add a multi-line arm to the live assertions.

- [spec-gap] c-5 says verify.toml records `failed` when the only leg crashes. `dross verify results` returns an error before `finishVerify` (the Collect refusal, or `exitResultsFailed`), so a detached run whose leg fails writes nothing. The panel synthesis lists this as one of three points needing the user's decision (disagreement 2). The plan neither covers it nor says it was ruled out.
    Suggestion: get the decision, then either extend t-3 to the collect path or state in t-3 that c-5 covers attached runs only.

- [test-contract] t-5 gives two messages to one error code. The helper returns `no-config` with or without a `stryker` key in package.json, but `strykerScopeErrorCauses` maps each code to one fixed cause, and `parseStrykerScope` never lets helper text into an error. Naming the file from `DEFAULT_CONFIG_FILE_NAMES.JSON` has the same problem: that value comes from the helper.
    Suggestion: say how the key's presence reaches Go (a second code or a boolean), and that the file name is a dross constant.

- [test-contract] t-6 does not say what DeriveAt does when `SitesOnLine` returns an error. t-1 makes an unparseable file an error, so this is reachable. Keeping the recorded column on an error can call a reachable mutant uncoverable, which c-9 exists to prevent.
    Suggestion: add a contract row for the error case, falling back to the line rule.

- [test-contract] t-14 checks that `failed` is in the status list and absent from the coverage-only branch. Nothing checks that verify.md says which verdict a `failed` run gets (partial or fail), or that the `measured` branch's `pass` rule excludes a run with one failed leg. The prompt could still lead the agent to write a pass that t-4 then refuses.
    Suggestion: name the verdict for both cases and assert it.

- [granularity] Ten of 14 tasks list 5 or more files: t-14 has 7, t-5, t-7 and t-8 have 6, and t-1, t-2, t-3, t-6, t-11 and t-13 have 5. Most are one change plus its tests and goldens. t-13 is the real split candidate: the `markVerified` fix changes `finalize` for every phase, no criterion asks for it, and it breaks an existing test.
    Suggestion: split the `markVerified` change out of t-13, or record why it rides there.

## NOTE
- [coverage] All 13 criteria are covered. I found no conflict with either locked decision, no forbidden action under rules.toml (no global rules file exists), and no gate stated only in prose.
- [wave-order] Same-wave tasks share files: t-1 and t-2 (`gremlins.go`), t-1 and t-5 (`stryker.go`), t-3 and t-4 (`internal/cmd/verify.go`), t-12 and t-13 (`cli_tree.txt`). This is safe in sequence, not in parallel.
- [docs] t-12 adds `<file>:<line>[:<column>]` to accept and route, but no task updates the drain partial or the hint in `printLifecycleSummary`, which still show `<file>:<line>`. The old form keeps working.
- [rules] r-01: the installed binary and prompts stay old until `make install`. Run it before verifying this phase with the new behaviour.
- [strengths] t-9's claims hold. Over the 572 entries I matched as claiming the ceiling, the only failures are the two it retires (`c8caaa5f181b2a1d` in a block, `a3a6f65c557890b7` on no line). The only in-block sites sharing an accepted line are its two `a == "--files"` sites. There are 15 closure-line entries, and all three named mutations fail the tests it names.
- [strengths] t-6's placement rule matches the tools. gremlins v0.6.0 does include the end column, and a live Go 1.27.4 profile gives the blocks the contract describes for one-line arms, empty arms and closures, with and without `-run=^$`.
- [strengths] Most contract lines name the wrong implementation that would fail them (best count on the line, string sort of columns, filtering by category), so they are hard to satisfy vacuously.

## Summary
The design is sound and its factual claims check out, but fix the missing test files, define which counts trigger a rescore, and settle the detached-run question before executing.
