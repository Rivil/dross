# Plan Review — detached-run-resume

Reviewed: 2026-12-21
Plan: 15 tasks across 6 waves

## BLOCKING
(none)

## FLAG
- [test-contract] No contract covers a mark landing on an unfinished line, and real gremlins makes one in every package whose coverage takes longer than a beat. gremlins v0.6.0 prints `Gathering coverage... ` with no newline (`internal/coverage/coverage.go:98`) and only adds `done in ...` when coverage ends. On internal/cmd that is 4-6 minutes, so the first beat always lands as `Gathering coverage... dross-log/1 <id> beat <epoch>`. A `collectHostLog` that filters by line prefix leaves that beat in the person's copy, which breaks t-6's own "has no beat line" promise. Its `log.Errorf` calls in `internal/engine/executor.go:178,187` also end without a newline, so a mark or a result can be glued behind an ERROR line. A stub gremlins that prints whole lines never shows either case.
  Suggestion: give t-1 a contract for a mark that starts mid-line (which mark is read, what happens to the text before it), and have t-6's 100-beat log start its beats behind an unterminated `Gathering coverage... `.

- [test-contract] A connection blip during `--detach` can discard the finished work, and nothing pins what happens. t-9 returns "no legs + a reason" for "connection lost after a good status" and "host unreachable". t-10 then falls back to the normal plan. `runToReplace` asks the host again later, inside `dispatchPlanned`. If it answers "dead" by then, the run is replaced and every file is dispatched. The replaced run is only `Retained`, and salvage reads only the recorded run, so its finished files are never reused. t-10's contract for an unreadable log or unreachable host is written for attached runs only. t-8's stamp makes it easier to hit: one good status followed by a failed log fetch counts as "already seen dead". On a leg of about 4 hours that undoes c-1.
  Suggestion: state in t-10 what `--detach` does when salvage failed for a transport reason but the dispatch-time status answers, and test it separately from "log missing" and "no marks".

- [locked-decision / coverage] t-9's contract "reports gone but log intact still salvages", and the header's "the retained reports are never read", disagree with c-5's text. c-5 lists "its log **or reports** are missing or unreadable" as a cause of falling back. The plan's behaviour is arguably better, but /dross-verify will judge against the criterion as written. The spec already has one uncommitted c-5 amendment that did not touch this phrase.
  Suggestion: get the user to reword c-5 to name the log only, or change t-9 to match c-5.

- [antipattern: missing file] t-15 edits README.md but does not list `internal/cmd/options_docs_test.go`. `TestReadmeSaysWhatASecondDetachDoes` (lines 922-923) pins two sentences that this phase makes wrong or incomplete: `--detach` is refused "on a host that does not answer" (t-8 adds the already-seen-dead exception), and a dead or failed run is "**replaced**" (it is now resumed). Under `--solo` the writer is held to the task's files, so this turns into an ask or a stale README.
  Suggestion: add the file to t-15.

- [antipattern: missing file] t-5 requires "log and JSON recorded from **one** real gremlins v0.6.0 run", but lists only the new `edges-scoped.gremlins.log`. `edges-scoped.gremlins.json` already exists from an earlier recording (#304), and no log was kept with it. As listed, the log can only come from a second run. The JSON is also read by `TestScopedReportHoldsOnlyTheScopedFile`, and the recording recipe in `sitecount_oracle_test.go` says nothing about a log.
  Suggestion: add the JSON to t-5's files so both are re-recorded together, or reword the contract. Either way, extend the recording recipe.

- [test-contract] t-14's allowed-difference list leaves out `out_of_scope`, and does not say which mode the stub runs in. In whole-package mode (a project gremlins config that sets `exclude-files`) an uninterrupted run records survivors in neighbour files, while `MergeCarried` leaves them behind on purpose (`internal/verify/merge.go:26-27`). A fully reused package therefore loses its `out_of_scope` rows. A file-scoped stub passes and hides this; a whole-package stub fails. c-2 promises "the same ... survivors".
  Suggestion: name the mode(s) the test runs in, and state whether missing `out_of_scope` rows are an accepted difference or a defect.

- [wave-order] The waves say t-10/t-11 (wave 4) and t-12/t-13 (wave 5) can run side by side, but all four edit `internal/cmd/verify.go`. Only a comment at the top of plan.toml says to write them one after another. `depends_on` and `wave` do not carry it, so anything reading the task graph sees them as parallel.
  Suggestion: put the order in `depends_on`, or accept that this plan is strictly sequential from wave 3 on.

- [granularity] t-10 covers 8 of the 11 criteria with 11 contracts: salvage wiring for both paths, the every-file-finished path, chained resumes, the user-facing messages, a replace-race guard and the timing rule. The guard ("A dispatch replaces only the run it planned from", in `verify_replace.go` and `dispatchPlanned`) is separate from the wiring, and is the piece most likely to be skimmed in review.
  Suggestion: consider splitting the replace guard out.

- [granularity] t-2 (7 files), t-13 (5) and t-15 (6) pass the 5-file line. t-2 and t-15 are one change each plus tests, ledgers and pins, so they read as fine. t-13 mixes the plan format, the path registry and the collect merge.
  Suggestion: no split needed for t-2 or t-15; look at t-13 again if its diff grows.

## NOTE
- [locked-decision] t-3 and most of t-8 build retention that no code reads. Reports are never read, and a retained run's log is not salvaged once the run has been replaced. `failed_run_retention` is locked, so the plan is right to build it. The only consumer is a person looking on the host, unless the retained run becomes a second salvage source, which would also close the blip gap above.
- [coverage] All 11 criteria are covered. The thinnest is c-2: only t-2 and t-14 claim it, and t-2 covers just the host field, so t-14 carries the equality promise alone.
- [evidence] The kill, reboot and resume behaviour is proven against stubs and a fake host throughout. No contract asks for a real run killed on a real host, so /dross-verify will have only stub evidence for c-1 and c-3.
- [forbidden-actions] No rule violations found. r-01 applies at t-15 (prompt edit), and to any use of this feature to verify this phase: run `make install` first. The global rules file does not exist.
- [prose-gates] No task states a start condition in prose without a precondition.
- [strengths] Contracts name the exact breakage and often the mutation that must fail: "dropping `9>&-` fails this", "setting the window to 0 fails this", "piping the tool fails this". The test names I looked up in the code all exist.
- [strengths] Every doubt is settled by measuring again: a duplicate or unknown position, a clock step, an ERROR line, a silent config or an unparseable source each lose reuse and never gain it.
- [strengths] Salvaged results go through the existing `PlanCarry` and `MergeCarried` rules instead of a second set. That is what makes c-4 ("the same as a normal re-verify") testable with one table run twice.

## Summary
Sound, unusually well-specified plan with full coverage and nothing blocking; before executing, settle the mid-line beat, the `--detach` connection-blip path and the c-5 wording, and add the missing files to t-5 and t-15.
