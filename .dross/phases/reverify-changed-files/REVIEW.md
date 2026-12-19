# Plan Review — reverify-changed-files

Reviewed: 2026-12-19
Plan: 11 tasks across 7 waves

## BLOCKING
(none)

## FLAG
- [antipatterns / missing file] t-9 adds `--full` but lists only one of the two CLI goldens. `internal/cmd/testdata/cli_surface/verify.txt` pins every flag on the `verify` tree (`internal/cmd/cli_surface_test.go:186`) and will fail as soon as the flag exists. t-10 has the same gap: it names `results --base` wording as a reason to touch `cli_tree.txt`, and that usage string is also on line 19 of `verify.txt`.
  Suggestion: add `internal/cmd/testdata/cli_surface/verify.txt` to the files of t-9 and t-10.

- [antipatterns / missing file] t-10 lists `not_paths.txt` but not `internal/pathfence/fields.go`. The dispatch plan is JSON holding lists of paths (files dispatched, gone files, carry list). `pathfence_fields_test.go` enumerates every tagged string or []string field on a package-level struct, and path fields belong in `pathfence.Fields()`. The header of `not_paths.txt` says a value filed there that reaches the filesystem is a finding, "never" fixed by leaving it there. The collect opens files from these lists.
  Suggestion: add `internal/pathfence/fields.go` and `internal/pathfence/fields_test.go` to t-10, as t-5 already does.

- [test-contract] t-8 does not say what the site count and ETA cover in the whole-package fallback (a project gremlins config with `exclude-files`). The description says "Sites and ETA count the leg's files", but that run mutates the whole package, so the estimate would be too low. c-6 asks for the files the run "will mutate". The fallback contract checks only the argv, the printed line and the NOT COVERED survivors.
  Suggestion: state the fallback's count in t-8's description and pin it in the last contract line.

- [test-contract] No contract says how in-scope `_test.go` and testdata `.go` files are treated once rows exist. Today they are in the gremlins leg's `Files` (`Gremlins.Supports` accepts any `.go`). t-2 yields no step for them, t-3 gives "a measured file with no mutants" a zero row and FLAGs "an in-scope file the tool left unmeasured", and t-7 says they are never files to measure. Read literally, a test file could get a zero row, a FLAG on nearly every verify, or a place in the "re-measuring N, carrying M" count.
  Suggestion: add one t-3 contract: an in-scope `x_test.go` gets no row and no FLAG, and one in t-9 that it counts in neither N nor M.

- [test-contract] t-3 says a collected row has "no settings fingerprint until the dispatch records one (t-10)", but t-7's list of reasons covers only "settings changed", not "no fingerprint recorded". This outlives the phase: t-10 still collects a run record that has no plan "as today". If a missing fingerprint is read as a match, a changed `timeout_coefficient` is carried past silently, against the locked `full_triggers`.
  Suggestion: name the missing-fingerprint case as its own reason in t-7's contract.

- [test-contract] t-10 promises the same collected record after edits between dispatch and collect, but two collect-time reads of the work tree remain. NOT COVERED placement runs a coverage profile over the current tree (`notCoveredProfileFn(repoRoot, pkgs)` in `finishVerify`), so an edit in the same package can move the uncoverable / test-gap split written to both files. t-2's "exit 0 with no report" rule compares against `CountFileSites(root, files)`, which reads today's source. t-6 moves only survivor identity and the inapplicable filter to the measured tree. `panel/synthesis.md` accepts the first one ("as today"); the plan does not mention it.
  Suggestion: in t-6 or t-10, either cover both reads or write down the exception, so the "same collected record" test is not written to assert something the code does not do.

- [design risk] t-2's pattern names "every sibling .go file". `internal/cmd` has 596 of them, about 12 KB of names before escaping. `Gremlins.Run` puts the full invocation in its failure errors, and `RecordLegError` stores that text uncut in tests.json, the verify.toml finding and the printed output. One failed leg would bury its cause under the pattern. Gremlins v0.6.0 already skips `_test.go` files (`internal/engine/engine.go:105`), and only 160 of the 596 are non-test files.
  Suggestion: exclude only non-test siblings, and decide in t-2 whether the recorded error shortens the pattern.

- [test-contract] t-9 keeps partial Stryker legs out of the timing history but says nothing about gremlins. `packageRate` is the median mutants/min of a package's last 5 samples, and every attached or collected run adds one. A re-verify of a few mutants on many workers mostly measures the slowest mutant, so several in a row can push out the whole-file samples and skew later ETAs (c-6).
  Suggestion: say in t-8 or t-9 whether small gremlins samples are recorded, and pin it with a test.

- [granularity] Nine of eleven tasks touch 5 or more files: t-2 (6), t-3 (7), t-4 (6), t-5 (8), t-6 (6), t-8 (10), t-9 (9), t-10 (10), t-11 (6). Tests and guard files explain most of it. t-10 is the real split candidate: it holds the narrowed dispatch, a new persisted plan format in local.toml, the collect merge, the nothing-to-measure path, the non-Go refusal and the `--base` refusal.
  Suggestion: consider splitting t-10 between dispatch (plan record, refusals, nothing to measure) and collect (merge, corrupt plan, `--base`).

- [antipatterns / squashed] t-1 joins two unrelated pieces: git tree reading in `internal/treefp` and a Go AST comparison in `internal/verify`. They share no code, and t-6 needs only the first.
  Suggestion: split it, or accept it knowingly as two small leaves under one gate.

## NOTE
- [coverage] All nine criteria are covered, and c-7's deferred item is picked up by t-4's in-package tests.
- [locked decisions] No conflicts found. t-1 counting a new type, const, method, `init` or `TestMain` as Edited is the strict reading of `go_test_change`. `go.work` as a full trigger goes slightly beyond the files `full_triggers` names, on the safe side.
- [wave order] t-6 depends on t-3, but nothing in its description uses per-file rows; `MeasuredTree` already exists on `Tests` and `DetachedRun`. The real reason is that both edit `internal/cmd/verify.go`, so the order is right and there is no parallelism to win. No two tasks in the same wave share a file.
- [prose gates] None found. "t-4 must land before t-8" is enforced by t-8's `depends_on`.
- [fixture] t-2 asks for gremlins v0.6.0. The binary on this machine is built from module v0.6.0 but prints `version dev`, while `GREMLINS_VERSION` pins the release build (`0.6.0 linux/amd64`). Check it with `go version -m`, not `--version`.
- [strength] Stale judging (t-4) lands before any run is narrowed (t-8), and the dependency graph enforces it. This avoids a build in which `dross survivor list --stale` calls live acceptances gone.
- [strength] Contracts name concrete inputs and the wrong implementation they catch: the `a.go` / `ab.go` / `a_go.go` / `x+(1).go` siblings, three merges in a row keeping the first tree, and delete-tests.json-between-dispatch-and-collect.
- [strength] t-2 and t-5 add the new mode and the merge switched off or uncalled, so the behaviour changes are confined to t-8, t-9 and t-10.

## Summary
The plan is sound and can proceed with no blockers; fix the missing guard files in t-9 and t-10 first, then settle the unspecified cases (fallback counts, test files, missing fingerprint, collect-time work-tree reads) before those tasks run.
