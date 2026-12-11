# survivor-truth — verification lens

Every task below was derived from its contract: the failing test first, then the smallest change that turns it green.

## Evidence this plan rests on

Measured at fc9a2400 in a private scratch folder, under the repo's pinned go1.27.4, and compared with go1.26.5.

- **The toolchain changed the block layout.** Under 1.26.5 a `case` arm's block starts at the colon. Under 1.27.4 it starts at the arm body. So on 1.27.4 a *multi-line* arm's condition line is already in no block, by line alone. Only a *one-line* arm (`case r == 6: return "six"`, block 8.15-8.27) and an *empty* arm (`case r == 5:`, zero-width block 7.14-7.14) still reproduce c-1 and c-2. A fixture with only multi-line arms passes today and proves nothing.
- A one-line closure's body has its own block (`21.33,21.47 … 0`) beside the enclosing call's (`21.2,21.31 … 1`). Best-count-on-the-line reads that as covered. That is c-3.
- Code *after* a closure on the same line (`}, a > 3) + a*2`) is in no block at all. gremlins can never build it, so it is genuinely uncoverable.
- `go test -run=^$ -coverprofile` gives the same block spans as a full run with every count 0, so verify's no-run profile is enough to place by column.
- gremlins v0.6.0 decides NOT COVERED by line:column of the operator token, with the block end inclusive. Placement must use the same rule.
- Every acceptance was scanned by column (identical result under both toolchains). The 12 on a closure line all rest on the ceiling reason, and every one still has at least one no-block mutant. Two are mixed: `internal/gate/writerfence.go:266` (column 85) and `:356` (column 105) also hold a closure-body mutant that is in a block. Off the closure lines, one is false: `c8caaa5f181b2a1d` (`internal/cmd/hooks.go:166`, `if err != nil {`) is wholly in a block.
- 711 of 712 recorded keys re-derive from the tree. `a3a6f65c557890b7` (`internal/cmd/doctor.go`, `case err != nil:`) is produced by no line any more.
- `assets/prompts/verify.md` is 14,989 bytes against a 15,000-byte cap.

## Plan

```
Phase survivor-truth — 14 tasks across 5 waves

Wave 1
  t-1  Carry mutant columns from every adapter
       files:    internal/mutation/adapter.go, internal/mutation/gremlins.go,
                 internal/mutation/stryker.go, internal/mutation/gremlins_test.go,
                 internal/mutation/stryker_test.go
       desc:     Add Mutant.Column (omitted when 0), filled from gremlins' `column` and
                 Stryker's `location.start.column`. Add one shared label helper:
                 file:line:column when the column is known, file:line when it is 0.
       covers:   c-4, c-9
       contract: - if toReport drops `column`, a report with two CONDITIONALS_NEGATION rows at
                   20:9 and 20:21 no longer yields Surviving columns 9 and 21, and the test fails
                 - if the Stryker decoder drops location.start.column, a Survived and a NoCoverage
                   mutant on one line lose their distinct columns and the test fails
                 - a pre-phase tests.json row with no Column loads as 0 and is labelled `a.go:12`;
                   a label of `a.go:12:0` fails the test
       depends:  —

  t-2  Place mutants against go-cover by column
       files:    internal/survivor/evidence.go, internal/survivor/evidence_test.go,
                 internal/survivor/placement_live_test.go (new),
                 internal/survivor/testdata/placement/placement.go (new),
                 internal/survivor/testdata/placement/placement_test.go (new),
                 internal/survivor/identity_test.go
       desc:     Keep block columns in ParseProfile. Add DeriveAt(root, file, line, column, …):
                 with a column, the block holding that position decides (end inclusive, as
                 gremlins); without one, the line decides and is never uncoverable if a block
                 touches it. Only a mutant the tool called NOT COVERED can be uncoverable.
                 Line-only Derive stays until t-11. identity.go is not touched.
       covers:   c-1, c-2, c-3, c-8, c-9
       contract: - live `go test -coverprofile` over the fixture: the condition of a one-line arm
                   with a body, whose test runs it, is "no coverage block"; placing it by line
                   (covered) fails the test
                 - same live run: the condition of an empty `case X:` arm is "no coverage block";
                   letting the zero-width block at the colon claim the line fails the test
                 - same live run: an operator inside a one-line closure whose body never ran is
                   "not covered", not killable and not ceiling-eligible, although the enclosing
                   call on that line has count 1; taking the line's best count fails the test
                 - same live run: an operator after that closure on the same line is "no coverage
                   block"; merging the line's blocks into one span fails the test
                 - the fixture asserts its premise: the one-line and empty arms' lines ARE touched
                   by a block, so a later layout change fails loudly instead of passing vacuously
                 - table over recorded 1.26-style (arm block from the colon) and 1.27-style (from
                   the body) profiles: both place the multi-line arm's condition in no block
                 - column 0 on a line a ran block touches: not uncoverable, not ceiling-eligible;
                   column 0 on a line no block touches stays "no coverage block"
                 - a LIVED mutant positioned outside every block is never called uncoverable
                 - frozen hex literals minted at fc9a2400 (one unscoped key, one scoped key with
                   ordinal 2) still equal ResolveSource's output; adding the column to the hashed
                   payload fails the test
       depends:  —

  t-3  Fail local gremlins runs that write nothing
       files:    internal/mutation/launcher.go, internal/mutation/gremlins.go,
                 internal/mutation/gremlins_test.go, internal/mutation/remote_failure_test.go
       desc:     Apply the reportless-exit rule to local runs, with local wording (no host, not
                 remote.ErrRemoteCommand). Name the package and exit code on both local and
                 remote paths. TestLocalReportlessFailureIsUnchanged keeps its name and has its
                 assertion inverted.
       covers:   c-7
       contract: - local fake gremlins exits 1 and writes no report for ./internal/x: Run returns
                   an error containing `./internal/x` and `exited 1`; skipping the package instead
                   fails the test
                 - two packages, the first scores and the second exits 2 with no report: Run still
                   errors; returning the first package's clean report fails the test
                 - exit 0 with no report: nil error and one UnmeasuredMissing entry
                   (TestGremlinsRunToleratesMissingReport and TestReportlessExitZeroStaysASkip)
                 - exit 1 WITH a readable report is still parsed as a normal bad result
                 - the remote error still satisfies errors.Is(remote.ErrRemoteCommand) and now also
                   names the package; the local error does not satisfy it
       depends:  —

  t-4  Record a crashed-only run as failed
       files:    internal/verify/verify.go, internal/verify/verify_test.go,
                 internal/cmd/verify.go, internal/cmd/verify_test.go
       desc:     Add MutationFailed = "failed". Skeleton sets it when a leg errored and no leg has
                 an in-scope mutant. printVerifySummary gets a `failed` line naming each failed
                 tool, with no "Score is 0/0 … criterion coverage alone" advice.
       covers:   c-5
       contract: - one errored stryker leg and nothing else: mutation_status = "failed"; "skipped"
                   fails the test
                 - errored leg beside a 0-mutant leg, and beside an all-out-of-scope leg: "failed",
                   not "unmeasurable" or "out-of-scope"
                 - errored leg beside a leg with in-scope mutants: still "measured", and the errored
                   leg keeps its Error in [[summary.leg]]
                 - no leg at all (--skip-mutation, docs-only, every file excluded): still "skipped"
                 - printed summary for the crashed-only run names `stryker` on the mutation status
                   line and contains neither "skipped" nor "no adapter ran"
       depends:  —

  t-5  Refuse a pass when a leg failed
       files:    internal/cmd/verify.go, internal/cmd/verify_test.go
       desc:     finalizeVerify refuses verdict=pass while tests.json or verify.toml's
                 [[summary.leg]] holds a leg error, before anything is recorded. ship and
                 phase complete inherit it through their finalize auto-heal.
       covers:   c-6
       contract: - verdict=pass, gremlins leg measured clean, stryker leg errored: finalize errors
                   naming `stryker` and its error text, and verify.toml is byte-identical after
                 - deleting the leg's error from verify.toml by hand does not unlock pass while
                   tests.json still records it; with tests.json absent, verify.toml's leg error
                   alone still refuses
                 - partial and fail finalize normally over the same failed leg
                 - a pass already finalized before this change stays a no-op, not a refusal
       depends:  —

  t-6  Fail the TS leg without Stryker config
       files:    internal/mutation/strykerscope_script.go, internal/mutation/strykerscope.go,
                 internal/mutation/strykerscope_test.go,
                 internal/mutation/strykerscope_js_e2e_test.go,
                 internal/mutation/stryker_partition_test.go
       desc:     The scope helper answers `no-config` when no supported config file exists in the
                 leg's workdir and package.json has no `stryker` key. The cause is dross-authored
                 and says how to add one. It runs before --mutate is built.
       covers:   c-13
       contract: - helper answers {"error":"no-config"}: RunRanges errors, and the fake command seam
                   records zero `stryker run` spawns; launching the tool fails the test
                 - that error says no Stryker config was found and names both remedies
                   (stryker.config.json and a package.json `stryker` key)
                 - e2e, no config and no key: exit 2 with code no-config; falling back to default
                   globs fails the test
                 - e2e, one subtest per supported name plus the package.json key: each still yields
                   verdicts
                 - e2e, config {"testRunner":"command"} and an empty {} config both still yield
                   verdicts: a config that exists is a choice, whatever it says
       depends:  —
       note:     TestStrykerScopeHelperFallsBackToStrykerDefaults, …DefaultsComeFromStryker and
                 …EmptyDefaultIsAnError run with no config today; give them a config without
                 `mutate` so they keep testing the default globs.

Wave 2
  t-7  Re-check ceiling acceptances by column (depends t-2)
       files:    .dross/survivors.toml, internal/survivor/ceiling_repo_test.go (new)
       desc:     Repo ratchet: each ceiling-category acceptance must have a same-operator site
                 (mutation.CountSites) in no block (`go tool cover` per file, then t-2's placement).
                 Retire c8caaa5f181b2a1d (in a block, killable) and a3a6f65c557890b7 (no line
                 produces it). Correct the category prose: "closure bodies" are not a ceiling.
       covers:   c-10
       contract: - an acceptance under a ceiling category with every same-operator site in a block
                   fails the ratchet, naming key and file:line:column; restoring c8caaa5f181b2a1d
                   fails it
                 - the ratchet names each in-block closure mutant sharing an accepted line, and
                   fails unless that site is in a short list giving the test that kills it; the
                   list starts as writerfence.go's two `a == "--files"` sites
                 - changing `==` to `!=` at writerfence.go:266:85 fails TestWriterBashAllowlist
                   (a writer's bare `dross test` becomes admitted)
                 - changing `==` to `!=` at writerfence.go:356:105 fails TestMainLoopWaitsForWriter
                   (the main loop's bare `dross test` becomes admitted beside a live writer)
                 - changing `!=` to `==` at hooks.go:166 fails the userSettingsPath subtests
                 - a synthetic store whose only site is a closure body fails, so the ratchet can fail
       depends:  t-2

  t-8  Keep same-line survivors distinct (depends t-1)
       files:    internal/verify/lifecycle.go, internal/verify/verify.go,
                 internal/verify/legsummary.go, internal/verify/lifecycle_test.go,
                 internal/verify/legsummary_test.go, internal/verify/verify_test.go
       desc:     Add Column to verify.Survivor and OutOfScopeMutant and carry it through
                 FilterReport and Classify. LegLines and Skeleton's findings print one
                 file:line:column (OP) entry per survivor; exact duplicates collapse to one entry
                 with ×N. Identity lookup never sees the column.
       covers:   c-4, c-8, c-9
       contract: - same file, line and operator at columns 9 and 21: LegLines prints two entries and
                   `survivors (2):`; one collapsed `x.go:20` line fails the test
                 - the same pair gives two BLOCKING findings with different text, and two
                   distinguishable FLAGs when out of scope
                 - one accepted key covers both columns: both Accepted, unclassified_in_scope 0;
                   keying the lookup by column fails the test
                 - one routed key marks both columns routed with the same target
                 - column 0: prints `x.go:12 (OP)`, and duplicate column-0 rows still collapse
                   (TestClassifyDedupsIdenticalRows)
                 - two Stryker mutants at one line:column:operator print one entry marked ×2
                 - verify.toml's [[survivor]] keeps one record per key, not one per column
       depends:  t-1

Wave 3
  t-9  Verify places by column and records it (depends t-2, t-8)
       files:    internal/verify/verify.go, internal/verify/legsummary.go,
                 internal/mutation/adapter.go, internal/cmd/verify.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt,
                 internal/cmd/verify_notcovered_test.go
       desc:     CoverageClassifier takes the column; profileClassifier calls DeriveAt.
                 SplitNotCovered stamps Placement (no-block | in-block, empty when unplaced) on
                 in-scope and out-of-scope survivors, counting only in-scope ones. finishVerify
                 splits before saving tests.json. Survivor lines say why an entry is uncoverable.
       covers:   c-1, c-2, c-3, c-9
       contract: - finishVerify over a temp module copied from t-2's fixture (mutants taken from
                   mutation.CountSites, all NOT COVERED), with the real profile function: one-line and empty arm conditions count in mutants_no_block, the
                   unrun closure's mutant in mutants_test_gap; swapping any one fails the test
                 - the printed entry for each arm condition says no coverage block, and the
                   closure's entry does not
                 - tests.json on disk holds each Placement; saving before the split fails the test
                 - column 0 on a line a count-0 block touches is never counted in mutants_no_block
                 - an out-of-scope NOT COVERED survivor is stamped but moves neither summary count
                 - TestFinishVerifyBuildsNoProfileWithoutGoNotCovered still holds
       depends:  t-2, t-8
       guards:   new rows mutation.Mutant.Placement and verify.OutOfScopeMutant.Placement

  t-10 Re-score recorded results without a tool (depends t-8)
       files:    internal/verify/rescore.go (new), internal/verify/rescore_test.go (new)
       desc:     Pure Rescore(tests, verify, accepted, routed, identifier): re-runs ApplyLifecycle
                 over the recorded survivors, replaces dross's own survivor findings,
                 [[survivor]] records and unclassified_in_scope, and reports whether a survivor
                 count moved. Moved → verdict pending, finalized cleared.
       covers:   c-11
       contract: - two unclassified in-scope survivors, then one accepted and one routed:
                   unclassified_in_scope goes 2 → 0, the accepted BLOCKING is gone, the routed one
                   is a NOTE naming its target
                 - an acceptance retired since the run: the count goes back up and its BLOCKING
                   returns
                 - criterion status, tests and notes, and a hand-written finding, survive unchanged;
                   rebuilding from Skeleton alone fails the test
                 - score, killed, survived, no-block and test-gap counts and every leg are unchanged
                 - counts moved on a finalized pass: verdict pending, finalized false
                 - counts not moved: reports no change and leaves both values deep-equal to input,
                   verdict and finalized included
       depends:  t-8

Wave 4
  t-11 Drain places and prints by column (depends t-9)
       files:    internal/survivor/drain.go, internal/survivor/evidence.go,
                 internal/survivor/evidence_test.go, internal/cmd/survivor_drain.go,
                 internal/cmd/survivor_drain_test.go
       desc:     RawMutant carries the column; the per-mutant status is keyed by
                 file:line:column:operator. The drain prints file:line:column (OP) and derives
                 with DeriveAt. Delete line-only Derive and move its tests onto DeriveAt.
       covers:   c-1, c-2, c-3, c-4, c-9
       contract: - drain --report over the same temp module as t-9, real coverage run: both arm
                   conditions print "no coverage block" and are not in the killable tally; the
                   closure mutant prints as a coverage gap with no ceiling-eligible tag
                 - for every mutant in that fixture the drain and verify give the same placement;
                   pointing either at a different rule fails the test
                 - one line, one operator, LIVED at column 9 and NOT COVERED at column 21: each
                   entry prints its own status; today's file:line status map gives both the last one
                 - a report row with no column prints file:line and is never uncoverable when a
                   block touches the line
                 - outstanding entries on one line sort by column, so output is deterministic
       depends:  t-9

  t-12 Accept names every column it covers (depends t-9)
       files:    internal/cmd/survivor.go, internal/cmd/survivor_test.go
       desc:     After recording, `survivor accept` prints each same-operator mutant on the line
                 from the newest tests.json holding that key, with its placement. No toolchain
                 runs and the store format is unchanged.
       covers:   c-8
       contract: - recorded run with the key at columns 14 (no-block) and 85 (in-block): both
                   columns print, and 85 is described as reachable by a test, not uncoverable
                 - two phases hold the key: the newest generated_at wins
                 - no recorded run holds the key: says the columns are unknown and that every
                   same-operator mutant on the line is covered; silence fails the test
                 - survivors.toml after the accept has exactly today's fields, so no column is stored
       depends:  t-9

  t-13 Add `dross verify rescore` (depends t-10)
       files:    internal/cmd/verify_rescore.go (new), internal/cmd/verify_rescore_test.go (new),
                 internal/cmd/verify.go, cmd/dross/testdata/cli_tree.txt,
                 internal/cmd/testdata/cli_surface/verify.txt
       desc:     Load tests.json and verify.toml, check freshness with verdictFreshness, call
                 Rescore, write both files only when a count moved, print the before and after
                 counts. Refuse, writing nothing, when the record cannot be trusted.
       covers:   c-11, c-12
       contract: - accept, then rescore: verify.toml and tests.json both carry the new count, and a
                   following finalize with verdict=pass records
                 - the profile, drain and adapter seams all fail the test if called, so a rescore
                   that runs any tool fails
                 - a source file edited since the run: refuses naming that file; both artefacts are
                   byte-identical after
                 - only .dross/survivors.toml or a spec.toml route changed: not stale, rescore runs
                 - refuses, naming the reason and writing nothing, for each of: no tests.json; a
                   tests.json with no measured leg (--skip-mutation, or every leg failed); no
                   recorded tree; tests.json and verify.toml from different runs
                 - nothing moved: exit 0, both files byte-identical, verdict and finalized kept
       depends:  t-10

Wave 5
  t-14 Teach the prompts and README (depends t-4, t-5, t-13)
       files:    assets/prompts/verify.md, assets/prompts/_verify.drain.md,
                 assets/prompts/_verify.mutation-error.md, README.md,
                 assets/testdata/prompt_instructions.txt, internal/cmd/verify_prompt_test.go
       desc:     Drain partial: accept or route, then `dross verify rescore`, not a re-run. Mutation
                 -error partial: `failed` is never a pass. README: a rescore row, and `failed` among
                 the statuses. verify.md has 11 bytes spare, so detail goes in the partials and
                 anything added to it is paid for by a trim.
       covers:   c-5, c-6, c-11
       contract: - the status list in verify.md includes `failed` as a mutation_status value; the
                   existing check matches the word in `mutation=failed` and passes without it, so
                   the new test anchors on the list itself
                 - the branch that bases a verdict on criterion coverage alone does not include
                   `failed`; adding it there fails the test
                 - the drain partial names `dross verify rescore <phase>` and no longer tells the
                   reader to re-run `dross verify` after a drain
                 - README has a `dross verify rescore <phase>` row saying it runs no mutation tool
                   and refuses when code changed
                 - TestPromptByteBudget and the instruction-conservation test stay green
       depends:  t-4, t-5, t-13
```

No task has a "before X, check Y" gate, so none carries a precondition.

## Coverage

| Criterion | Tasks |
| --- | --- |
| c-1 | t-2 (rule, live go-cover), t-9 (verify), t-11 (drain) |
| c-2 | t-2 (rule, live go-cover), t-9 (verify counts), t-11 (drain) |
| c-3 | t-2 (rule, live go-cover), t-9 (verify), t-11 (drain) |
| c-4 | t-1 (data), t-8 (verify output), t-11 (drain output) |
| c-5 | t-4 (status and summary), t-14 (prompt) |
| c-6 | t-5 (gate), t-14 (prompt) |
| c-7 | t-3 |
| c-8 | t-2 (frozen keys), t-8 (accept and route match both columns), t-12 (accept states its reach) |
| c-9 | t-1 (label), t-2 (rule), t-8 (verify print), t-9 (verify counts), t-11 (drain) |
| c-10 | t-7 |
| c-11 | t-10 (re-scoring), t-13 (command), t-14 (docs) |
| c-12 | t-13 |
| c-13 | t-6 |

Locked decisions: `acceptance_granularity` → t-8, t-12. `rescore_verdict` → t-10, t-13.

## Judgment calls

- **Fixture shape.** Chose one-line and empty arms, and asserted that a block touches their lines. Rejected reusing the existing `ceiling` fixture: its multi-line arms already read as no-block on go1.27.4, so c-1's test would be green before the fix.
- **Layouts under test.** Chose a live run plus recorded profiles in both block layouts. Rejected live only: dross verifies repos on older toolchains, and a live run proves just the pinned one.
- **Block end.** Chose an inclusive end, matching gremlins. Rejected go-cover's exclusive end: the question is whether gremlins will build the mutant, so its rule is the one that matters.
- **Ran-block contradiction.** A NOT COVERED mutant whose own column is in a block that ran counts as reachable. Rejected keeping it ceiling-eligible: gremlins reads the same blocks, so a mismatch means a stale report, not an unkillable mutant.
- **Line-only `Derive`.** Chose to add DeriveAt and delete Derive in t-11. Rejected changing the signature in t-2: it would pull verify, the drain and their tests into one oversized task.
- **Persisting placement.** Chose a Placement field in tests.json, so accept and rescore need no toolchain. Rejected recomputing it on each accept, which would compile the package's tests and need exec consent.
- **Out-of-scope survivors.** Chose to place them too, uncounted. Rejected in-scope only: out-of-scope FLAGs are what people most often accept, and accept would have nothing to show.
- **Identical Stryker mutants.** Chose one entry with ×N when line, column and operator all match. Rejected printing the replacement text: it is tool output, and the criterion asks for position and operator.
- **`failed` precedence.** Chose `failed` over `unmeasurable` and `out-of-scope`. Rejected ranking it below them: neither of those legs measured anything about this phase, so the crash is the fact to report.
- **Failed-leg severity.** Chose to keep the existing FLAG and gate in finalize. Rejected raising it to BLOCKING: an existing test pins FLAG, and c-6 asks only for the refusal.
- **Config detection.** Chose the installed Stryker's own list of config names, with a fixed fallback. Rejected a Go-side file check: it would read the laptop's tree for a leg that runs on the host.
- **Ratchet scope.** Chose every ceiling-category acceptance, not only closure lines. Rejected the narrower scan: the wider one costs the same and found the false `hooks.go` entry. If that is judged out of scope, drop that retirement and filter the ratchet to closure lines.
- **Unknown freshness.** Chose to refuse a rescore when no measured tree is recorded. Rejected ship's warn-and-proceed rule: rescore rewrites the record, and re-verifying is the remedy.
- **Rescore with equal counts.** Followed the lock literally: if one survivor is accepted and another retired so the counts match, nothing is written. Rejected comparing dispositions, which the locked choice does not allow. The command should print that dispositions moved, so the gap is visible.
- **Findings on rescore.** Chose to drop only findings whose text dross itself generated for the recorded run. Rejected clearing all findings: /dross-verify adds its own to the same list.
- **Six-file tasks.** t-2, t-8, t-9 and t-14 list six files because guard, golden and test files are named up front. Rejected splitting them: each half would leave a contract no task can satisfy alone.
- **Prompt timing.** Chose one final prompt and README task. Rejected spreading edits across t-4, t-5 and t-13: verify.md has 11 spare bytes, so its trims should be made once.
