# survivor-truth — judge synthesis

## Scores

Scale 1-5.

| Draft | Criteria coverage | Test-contract specificity | Granularity | Wave correctness |
| --- | --- | --- | --- | --- |
| risk | 5 — 13/13; only draft to consider detached runs (c-5) and finalizing a phase that is not current | 5 — densest failure modes; one contract is false today ("all 712" keys resolve: 711 do), and three "kill this mutant" tests already exist | 3 — t-4 and t-14 list 9 files each; printing is split from classification | 4 — correct, but the extra classify/print split pushes the rescore to wave 4 |
| mvp | 4 — 13/13 on paper; its c-1 proof and its c-10 selection both have holes (below) | 3 — the c-1 "by line" contract passes before the fix if `case r >= 10:` has its body on the next line; the prompt-status contract passes already | 2 — t-1 lists 13 files, t-5 9, t-7 8 across three packages | 4 — shortest graph; rescore can start in wave 1 |
| verification | 5 — 13/13 | 5 — every line is a mutation plus the test that catches it; the fixture asserts its own premise | 4 — 14 tasks, at most 6 files, each one layer | 4 — correct; prompt and README work is alone in wave 5 |

**Skeleton: verification.** Its contracts are the sharpest, its tasks the most even, and its evidence held up on every conflict I checked. Risk supplies most of the grafts.

### Facts checked

Run on go1.27.4 (the repo's toolchain) against a scratch copy of fc9a2400, with go1.26.5 for comparison.

- **Multi-line arm:** on 1.27.4 `case r >= 10:` with its body on the next line is already in no block (`6.3,6.15`). On 1.26.5 the block starts at the colon (`5.15,6.15`). Only a one-line arm (`7.15,7.27`) and an empty arm (`8.14,8.14`, zero statements) reproduce c-1 and c-2. Verification and risk are right.
- **Containment:** gremlins v0.6.0 `profile.go` treats the end column as inside the block. Risk and verification are right, mvp's half-open rule is not what gremlins does. No operator in the fixture sits on an end column, so the two rules give the same answers there.
- **Closure mutants already die:** changing `==` to `!=` at writerfence.go:266 fails TestWriterBashAllowlist, and at :356 fails TestMainLoopWaitsForWriter. Inverting hooks.go:166 fails TestUserSettingsPathFallsBackToHome. Verification is right: no new tests are needed. Risk and mvp planned them.
- **Closure-line acceptances:** 15 entries sit on a line that opens or closes a function literal. 12 have category `gremlins-attribution-ceiling`. Two claim the ceiling only in their free-text `reason` (`008c0fea3880b3e3`, `22e08a96f7fed133`), so a category filter misses them. One is `tty-secret-entry` (`25a2bee296c5727a`). All 15 still hold a no-block mutant.
- **False or dead entries:** `c8caaa5f181b2a1d` (hooks.go:166) is wholly in a block. `a3a6f65c557890b7` (doctor.go) is produced by no line.
- **Pinned test name:** `tests_before.txt` pins TestLocalReportlessFailureIsUnchanged. Earlier phases renamed pinned tests by editing the row.
- **Prompt check:** TestVerifyPromptNamesEveryMutationStatus does a plain substring match, and verify.md already contains `mutation=failed`. Adding the constant to its list proves nothing.
- **Out-of-scope rows:** `OutOfScopeMutant` has no NotCovered flag today. Verification's plan to place those survivors needs one, and did not say so.
- **Accept parsing:** `survivor accept f.go:12:9` parses today as file `f.go:12`, line 9. Once verify prints columns, a pasted location breaks. Risk and mvp fix this, verification missed it.
- **Stryker `package.json` key:** the fixture's Stryker 9.6.1 looks only for the 16 config file names. It never reads a `stryker` key in package.json. See disagreement 1.

## Merged plan

```
Phase survivor-truth — 14 tasks across 5 waves

Wave 1
  t-1  Carry mutant columns from every adapter            [verification+risk]
       files:    internal/mutation/adapter.go, internal/mutation/gremlins.go,
                 internal/mutation/stryker.go, internal/mutation/sitecount.go,
                 internal/mutation/column_test.go (new)
       desc:     Add Mutant.Column (omitted when 0), filled from gremlins' `column` and Stryker's
                 `location.start.column` (Stryker.NET shares the decoder). Add one label helper:
                 file:line:column, or file:line when the column is 0. Export
                 SitesOnLine(root, file, line): one file's operator sites with columns, reusing
                 CountSites' token rules.
       covers:   c-4, c-9
       contract: - if toReport drops `column`, a report with two CONDITIONALS_NEGATION rows at 20:9 and
                   20:21 no longer yields Surviving columns 9 and 21, and the test fails
                 - if the Stryker decoder drops location.start.column, a Survived and a NoCoverage
                   mutant on one line lose their distinct columns and the test fails (one subtest each
                   for Stryker and Stryker.NET)
                 - mergeInto, RePrefixGremlinsFiles, DropInapplicable and rePrefixFiles each keep the
                   column (one subtest each)
                 - a tests.json row with no Column loads as 0 and is labelled `a.go:12`; a label of
                   `a.go:12:0` fails, and so does writing a Column key for a 0
                 - SitesOnLine on `a < b && c < d` returns two CONDITIONALS_BOUNDARY columns; an
                   unparseable file or a ../ path is an error, never an empty "no sites"
       depends:  —

  t-2  Fail local gremlins runs that write nothing         [verification+risk+mvp]
       files:    internal/mutation/launcher.go, internal/mutation/gremlins.go,
                 internal/mutation/gremlins_failure_test.go, internal/mutation/remote_failure_test.go,
                 internal/cmd/testdata/cli_surface/tests_before.txt
       desc:     Apply the reportless-exit rule to local runs, with local wording: gremlins, the package
                 and the exit code, no host, not remote.ErrRemoteCommand. A signal death says killed.
                 The remote error names the package too. Rename
                 TestLocalReportlessFailureIsUnchanged, invert it, and edit its tests_before.txt row.
       covers:   c-7
       contract: - local fake gremlins exits 1 and writes no report for ./internal/x: Run returns an error
                   containing `./internal/x` and `exited 1`; skipping the package instead fails the test
                 - two packages, the first scores and the second exits 2 with no report: Run still
                   errors; returning the first package's clean report fails the test
                 - exit 0 with no report: nil error and one UnmeasuredMissing entry
                   (TestGremlinsRunToleratesMissingReport stays green unedited)
                 - exit 1 WITH a readable report is still parsed as a normal bad result
                 - killed by SIGKILL with no report: an error that says killed, not "exited -1"
                 - the remote error still satisfies errors.Is(remote.ErrRemoteCommand) and now names the
                   package; the local error satisfies neither ErrRemoteCommand nor ErrTransport
                 - a canary string on the tool's stdout reaches stderr and never the error text
       depends:  —

  t-3  Record a crashed-only run as failed                 [verification+risk]
       files:    internal/verify/verify.go, internal/verify/verify_test.go, internal/cmd/verify.go,
                 internal/cmd/verify_summary_test.go, internal/cmd/score_surface_test.go
       desc:     Add MutationFailed = "failed". Skeleton sets it when a leg errored and no leg has an
                 in-scope mutant: measured > failed > out-of-scope > unmeasurable > skipped.
                 printVerifySummary gets a `failed` line naming each failed tool, without the
                 "criterion coverage alone" advice.
       covers:   c-5
       contract: - one errored stryker leg and nothing else: mutation_status = "failed"; "skipped" fails
                   the test
                 - errored leg beside a 0-mutant leg, and beside an all-out-of-scope leg: "failed", not
                   "unmeasurable" or "out-of-scope"
                 - errored leg beside a leg with in-scope mutants: still "measured", and the errored leg
                   keeps its Error in [[summary.leg]]
                 - no leg at all (--skip-mutation, docs-only, every file excluded): still "skipped"
                 - the printed summary for the crashed-only run names `stryker` on the mutation status
                   line and contains neither "skipped" nor "no adapter ran", and prints no score line
                 - the verified history line for a failed run reads "mutation failed"
       depends:  —

  t-4  Refuse a pass when a leg failed                     [verification+risk]
       files:    internal/cmd/verify_finalize_gate.go (new),
                 internal/cmd/verify_finalize_gate_test.go (new), internal/cmd/verify.go
       desc:     finalizeVerify calls refuseFailedLegs beside refuseOrphanedAcceptances, for pass only,
                 before anything is recorded. Failed legs are the union of verify.toml's
                 [[summary.leg]] errors and tests.json's leg errors, the latter only when both files
                 carry the same generated_at. ship and phase complete inherit it through auto-heal.
       covers:   c-6
       contract: - verdict=pass, gremlins leg measured clean, stryker leg errored: finalize errors naming
                   `stryker` and its error text; verify.toml is byte-identical after and no telemetry
                   event is written
                 - deleting the leg's error from verify.toml by hand does not unlock pass while
                   tests.json of the same run records it; with tests.json absent, verify.toml's leg
                   error alone still refuses
                 - tests.json from another run (different generated_at) with an error, verify.toml clean:
                   not refused
                 - tests.json present but unparseable: pass refused, naming the file (today the load
                   error is dropped)
                 - partial and fail finalize normally over the same failed leg
                 - a pass already finalized before this change stays a no-op, not a refusal
                 - `dross ship` auto-heal over a pass with a failed leg exits non-zero and pushes nothing
       depends:  —

  t-5  Fail the TS leg without Stryker config              [verification+risk]
       files:    internal/mutation/strykerscope_script.go, internal/mutation/strykerscope.go,
                 internal/mutation/stryker.go, internal/mutation/strykerscope_test.go,
                 internal/mutation/strykerscope_js_e2e_test.go,
                 internal/mutation/stryker_partition_test.go
       desc:     The scope helper, running where stryker will run, answers `no-config` when its cwd holds
                 no name in the installed Stryker's SUPPORTED_CONFIG_FILE_NAMES (a fixed list when core
                 does not export it) and package.json has no own `stryker` key. The cause is
                 dross-authored and says to run `npx stryker init` or add stryker.config.json.
                 scopePartition asks the helper even when every file lies outside the Workdir (an empty
                 list, marshalled [] not null).
       covers:   c-13
       contract: - helper answers {"error":"no-config"}: RunRanges errors, and the fake command seam
                   records zero `stryker run` spawns; launching the tool fails the test
                 - that error says no Stryker config was found and how to add one; dropping either half
                   fails the test
                 - e2e, no config and no key: exit 2 with code no-config; falling back to default globs
                   fails the test
                 - e2e, one subtest per supported name (all 16, dotted ones included) plus the
                   package.json key: each still yields verdicts; a package.json without the key does not
                 - e2e, config {"testRunner":"command"} and an empty {} config both still yield verdicts
                 - config at the repo root while Workdir is web/: refused, since Stryker reads only its cwd
                 - a leg whose every file is outside the Workdir, with no config: refused, not passed
                   unasked; TestOutsideWorkdirPassesThrough stays green
                 - a malformed config is still "config-load", never "no-config"
       depends:  —
       note:     TestStrykerScopeHelperFallsBackToStrykerDefaults, …DefaultsComeFromStryker and
                 …EmptyDefaultIsAnError run with no config today: give them a config without `mutate`.
                 strykerscope_test.go pins the number of error codes at six.

Wave 2 (depends t-1)
  t-6  Place mutants against go-cover by column            [verification+risk]
       files:    internal/survivor/evidence.go, internal/survivor/evidence_test.go,
                 internal/survivor/placement_live_test.go (new),
                 internal/survivor/testdata/placement/placement.go (new),
                 internal/survivor/testdata/placement/placement_test.go (new)
       desc:     Keep block columns in ParseProfile. Add DeriveAt with a column: the block holding that
                 position decides, by gremlins' own containment rule (end column inclusive). Without a
                 column the line decides, and is never uncoverable or ceiling-eligible if a block
                 touches it. A column where the current source has no such operator (SitesOnLine) is
                 stale and falls back to the line rule. Only a mutant the tool called NOT COVERED can be
                 uncoverable. The no-block Why names case conditions too. Line-only Derive stays until
                 t-11.
       covers:   c-1, c-2, c-3, c-9
       contract: - live `go test -coverprofile` over the fixture: the condition of a one-line arm with a
                   body, whose test runs it, is "no coverage block"; placing it by line (covered) fails
                 - same live run: the condition of an empty `case X:` arm is "no coverage block"; letting
                   the zero-width block at the colon claim the line fails the test
                 - same live run: an operator inside a one-line closure whose body never ran is
                   "not covered", not killable, not ceiling-eligible, and its Why says cover it, although
                   the enclosing call on that line has count 1; taking the line's best count fails
                 - same live run: an operator after that closure on the same line is "no coverage block";
                   merging the line's blocks into one span fails the test
                 - the fixture asserts its premise: a block touches the one-line and empty arms' lines,
                   so a later layout change fails loudly instead of passing vacuously
                 - the same placements hold for a profile built with -run=^$, the one verify uses
                 - table over recorded 1.26-style (arm block from the colon) and 1.27-style (from the
                   body) profiles: both place the multi-line arm's condition in no block
                 - containment edges, one row each: StartCol-1 out, StartCol in, EndCol in, EndCol+1 out;
                   first line of a multi-line block past StartCol in; last line past EndCol out
                 - column 0 on a line any block touches (count 0, count 1 or zero-width): not uncoverable,
                   not ceiling-eligible; column 0 on a line no block touches stays "no coverage block"
                 - a recorded column holding no such operator, on a line a block touches: reachable, not
                   uncoverable; an operator outside siteOps keeps its recorded column
                 - a LIVED mutant positioned outside every block is never called uncoverable
                 - a nil profile is unknown at any column; a profile row with unparseable columns is
                   skipped, never read as column 0
       depends:  t-1

  t-7  Keep same-line survivors distinct                   [verification+mvp]
       files:    internal/verify/lifecycle.go, internal/verify/verify.go, internal/verify/legsummary.go,
                 internal/verify/lifecycle_test.go, internal/verify/legsummary_test.go,
                 internal/survivor/identity_test.go
       desc:     Add Column to verify.Survivor and OutOfScopeMutant, and NotCovered to OutOfScopeMutant,
                 carried through FilterReport, Classify and posKey. LegLines lists one
                 file:line:column (OP) entry per survivor with NOT COVERED judged per mutant; rows equal
                 in file, line, column and operator fold to one with ×N. Skeleton's survivor findings
                 use the same label, one per mutant as today. undisposedSurvivors still dedupes on
                 file/line/op. identity.go is not touched.
       covers:   c-4, c-8, c-9
       contract: - same file, line and operator at columns 9 and 21: LegLines prints two entries and
                   `survivors (2):`; one collapsed `x.go:20` line fails the test
                 - the same pair gives two BLOCKING findings with different text, and two distinguishable
                   FLAGs when out of scope
                 - one NOT COVERED and one LIVED survivor on one line: only the first entry says
                   NOT COVERED
                 - one accepted key covers both columns: both Accepted, unclassified_in_scope 0; keying
                   the lookup by column fails the test; one routed key marks both routed
                 - column 0 prints `x.go:12 (OP)`, and duplicate column-0 rows still collapse in Classify
                   (TestClassifyDedupsIdenticalRows)
                 - two Stryker mutants at one line:column:operator print one entry marked ×2
                 - columns 9 and 21 sort as numbers; a string sort puts 21 first and fails
                 - frozen hex literals minted at fc9a2400 (one unscoped key, one scoped key with ordinal 2)
                   still equal ResolveSource's output; adding the column to the hashed payload fails
                 - verify.toml's [[survivor]] keeps one record per file/line/op, not one per column, so a
                   keyless record's recorded close-out ack still clears it
       depends:  t-1

Wave 3
  t-8  Verify places by column and records it (depends t-6, t-7)    [verification+risk]
       files:    internal/verify/verify.go, internal/verify/legsummary.go, internal/mutation/adapter.go,
                 internal/cmd/verify.go, internal/cmd/verify_notcovered_test.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       desc:     CoverageClassifier takes the column; profileClassifier calls DeriveAt. SplitNotCovered
                 stamps Placement (no-block | test-gap, empty when unplaced) on in-scope and out-of-scope
                 survivors, counting only in-scope ones. finishVerify keeps its tests.json save before
                 the profile build and saves again after stamping. Survivor entries say why one is
                 uncoverable. New not_paths.txt rows: mutation.Mutant.Placement and
                 verify.OutOfScopeMutant.Placement.
       covers:   c-1, c-2, c-3, c-9
       contract: - finishVerify over a temp module copied from t-6's fixture (mutants taken from
                   mutation.CountSites, all NOT COVERED), with the real profile function: one-line and
                   empty arm conditions count in mutants_no_block, the unrun closure's mutant in
                   mutants_test_gap; swapping any one fails the test
                 - the printed entry for each arm condition says no coverage block, and the closure's
                   entry does not
                 - tests.json on disk holds each Placement after the run; dropping the second save fails
                 - a profile seam that panics leaves a complete, loadable tests.json on disk: an
                   hours-long leg must not be lost to the split
                 - column 0 on a line a count-0 block touches is never counted in mutants_no_block
                 - an out-of-scope NOT COVERED survivor is stamped but moves neither summary count; one
                   whose package the profile does not hold stays unplaced, never test-gap
                 - verify and DeriveAt agree on every row of TestNotCoveredSplitAgreesWithDrainDerive,
                   extended by column
                 - TestFinishVerifyBuildsNoProfileWithoutGoNotCovered still holds
       depends:  t-6, t-7

  t-9  Re-check ceiling acceptances by column (depends t-6)          [verification+risk+mvp]
       files:    .dross/survivors.toml, internal/survivor/ceiling_repo_test.go (new)
       desc:     Repo ratchet over every acceptance on a line that opens or closes a function literal,
                 whatever its category, plus every ceiling-category acceptance. An entry that claims the
                 ceiling, by category or in its own reason, must have a same-operator site in no block
                 (`go tool cover` per file, then t-6's placement). Retire c8caaa5f181b2a1d (in a block,
                 already killed by a test) and a3a6f65c557890b7 (no line produces it). Correct the
                 gremlins-attribution-ceiling prose: closure bodies are not a ceiling.
       covers:   c-10
       contract: - an entry claiming the ceiling with every same-operator site in a block fails the
                   ratchet, naming key and file:line:column; restoring c8caaa5f181b2a1d fails it
                 - the ratchet checks at least the 15 closure-line entries recorded today, including
                   008c0fea3880b3e3 and 22e08a96f7fed133, which claim the ceiling only in `reason`;
                   filtering by category alone fails the test, and so does an empty walk
                 - the ratchet names each in-block closure mutant sharing an accepted line, and fails
                   unless that site is in a short list giving the test that kills it; the list starts as
                   writerfence.go's two `a == "--files"` sites
                 - changing `==` to `!=` at writerfence.go:266:85 fails TestWriterBashAllowlist
                 - changing `==` to `!=` at writerfence.go:356:105 fails TestMainLoopWaitsForWriter
                 - inverting hooks.go:166 fails TestUserSettingsPathFallsBackToHome
                 - a synthetic store whose only site is a closure body fails, so the ratchet can fail
                 - every key other than the two retired ones is still in the store, and
                   TestRepoAcceptanceReasonsCiteRealTests stays green
       depends:  t-6

  t-10 Re-score recorded results without a tool (depends t-7)        [verification+risk]
       files:    internal/verify/rescore.go (new), internal/verify/rescore_test.go (new)
       desc:     Pure Rescore(tests, verify, accepted, routed, identifier): re-runs ApplyLifecycle over
                 the recorded survivors, replaces dross's own survivor findings, the [[survivor]] records
                 and unclassified_in_scope, and reports whether a survivor count moved, reading the old
                 counts from verify.toml as well as tests.json. Moved → verdict pending, finalized
                 cleared. dross's own findings are the exact texts Skeleton derives from the recorded
                 run.
       covers:   c-11
       contract: - two unclassified in-scope survivors, then one accepted and one routed:
                   unclassified_in_scope goes 2 → 0, the accepted BLOCKING is gone, the routed one is a
                   NOTE naming its target
                 - an acceptance retired since the run: the count goes back up and its BLOCKING returns
                 - criterion status, tests and notes, and a hand-written finding (one that mentions
                   "survived" included) survive unchanged; rebuilding from Skeleton alone fails the test
                 - score, killed, survived, no-block and test-gap counts, Placement and every leg are
                   unchanged; a failed leg keeps its error, its finding and mutation_status
                 - counts moved on a finalized pass: verdict pending, finalized false, finalized_at zero
                 - counts not moved: reports no change and leaves both values deep-equal to input,
                   verdict and finalized included
                 - findings written by an older dross ("f.go:12 (OP)", no column) are replaced, not
                   duplicated
                 - verify.toml already rescored and tests.json not yet (a crash between the two writes):
                   a second call converges on the same pair of files
       depends:  t-7

Wave 4
  t-11 Drain places and prints by column (depends t-8)               [verification+risk]
       files:    internal/survivor/drain.go, internal/survivor/evidence.go,
                 internal/survivor/evidence_test.go, internal/cmd/survivor_drain.go,
                 internal/cmd/survivor_drain_test.go
       desc:     RawMutant carries the column; the per-mutant status is keyed by
                 file:line:column:operator. The drain prints file:line:column (OP) and derives with
                 DeriveAt. Delete line-only Derive and CoverageAt and move their tests onto DeriveAt.
       covers:   c-1, c-2, c-3, c-4, c-9
       contract: - drain --report over the same temp module as t-8, real coverage run: both arm conditions
                   print "no coverage block" and are not in the killable tally; the closure mutant prints
                   as a coverage gap ("cover it") with no ceiling-eligible tag
                 - for every mutant in that fixture the drain and verify give the same placement; pointing
                   either at a different rule fails the test
                 - one line, one operator, LIVED at column 9 and NOT COVERED at column 21: each entry
                   prints its own status; today's file:line status map gives both the last one
                 - same line and column, two operators, one LIVED and one NOT COVERED: statuses are not
                   swapped (red today: the key has no operator)
                 - a report row with no column prints file:line and is never uncoverable or
                   ceiling-eligible when a block touches the line
                 - outstanding entries on one line sort by column, so output is deterministic
                 - TestDrainCeilingIsPerMutantNotPerFile and TestCeilingEligibilityRequiresCoverage keep
                   their names (tests_before.txt pins them) and assert the new rule
       depends:  t-8

  t-12 Accept names every column it covers (depends t-8)             [verification+risk+mvp]
       files:    internal/cmd/survivor.go, internal/cmd/survivor_accept_columns_test.go (new),
                 internal/cmd/survivor_test.go, cmd/dross/testdata/cli_tree.txt
       desc:     accept and route take <file>:<line>[:<column>], the form verify now prints; the column
                 narrows nothing. After recording, accept prints each same-operator mutant on the line
                 with its placement, from the current phase's tests.json rows holding that key, else from
                 SitesOnLine as "placement unknown — no recorded run". No toolchain runs and the store
                 format is unchanged.
       covers:   c-8, c-9
       contract: - recorded run with the key at columns 14 (no-block) and 85 (test-gap): both columns print,
                   and 85 is described as reachable by a test, not uncoverable; one [[accepted]] entry is
                   written; printing only the first column fails
                 - a recorded LIVED mutant prints as reached by tests, not killed
                 - accept f.go:12:9 and accept f.go:12 write byte-identical survivors.toml entries (red
                   today: the first parses as file "f.go:12", line 9)
                 - route f.go:12:9 finds the entry route f.go:12 made and adds no second one
                 - f.go:12:x and f.go:12:0: usage error, nothing written
                 - no tests.json, or no row with that key: the source's columns are listed as placement
                   unknown, never uncoverable; for a file SitesOnLine cannot read it says every
                   same-operator mutant on the line is covered; silence fails the test
                 - a recorded row with no column prints "column not recorded"
                 - survivors.toml after the accept has exactly today's fields, so no column is stored
                 - the exec-consent audit stays green: accept reaches no spawn
       depends:  t-8

  t-13 Add `dross verify rescore` (depends t-10)                     [verification+risk+mvp]
       files:    internal/cmd/verify_rescore.go (new), internal/cmd/verify_rescore_test.go (new),
                 internal/cmd/verify.go, cmd/dross/testdata/cli_tree.txt,
                 internal/cmd/testdata/cli_surface/verify.txt
       desc:     Load tests.json and verify.toml, check freshness with verdictFreshness, call Rescore,
                 refresh the stale-acceptance findings, and write only when a count moved: verify.toml
                 first, then tests.json, each by temp file and rename. Print the before and after counts.
                 Refuse, writing nothing, when the record cannot be trusted. markVerified sets
                 current_phase_status only when the finalized phase is the current one.
       covers:   c-11, c-12
       contract: - accept, then rescore: verify.toml and tests.json both carry the new count, and a
                   following finalize with verdict=pass records
                 - the profile, drain, detach and adapter seams all fail the test if called
                 - a source file edited since the run: refuses naming that file; both artefacts are
                   byte-identical after
                 - only .dross/survivors.toml or a spec.toml route changed: not stale, rescore runs
                 - refuses, naming the reason and writing nothing, for each of: no tests.json; no
                   verify.toml; a tests.json with no measured leg (--skip-mutation, or every leg failed);
                   no recorded tree; a measured tree pruned from the clone; tests.json and verify.toml
                   from different runs
                 - no count moved: exit 0, both files byte-identical, verdict and finalized kept; if a
                   disposition moved anyway (one accepted, one retired) the output says so
                 - the tests.json rename fails after verify.toml landed: non-zero exit, and a re-run
                   converges
                 - a pass rescored to pending is refused by `dross ship` until finalized again
                 - rescore and finalize shipped phase A while B is current and executing: B's
                   current_phase_status is unchanged (red today: markVerified sets it unconditionally)
                 - a stale cli_tree.txt or cli_surface/verify.txt fails its golden test
       depends:  t-10

Wave 5
  t-14 Teach the prompts, README and man page (depends t-3, t-4, t-13)   [verification+risk]
       files:    assets/prompts/verify.md, assets/prompts/_verify.drain.md,
                 assets/prompts/_verify.mutation-error.md, README.md, docs/dross.1,
                 assets/testdata/prompt_instructions.txt, internal/cmd/verify_prompt_test.go
       desc:     Drain partial: accept or route, then `dross verify rescore`, not a re-run.
                 Mutation-error partial: `failed` is never a pass. README: a rescore row, `failed` among
                 the statuses, survivors shown as file:line:column. Man page: the rescore synopsis.
                 verify.md has 11 bytes spare, so detail goes in the partials and anything added to it
                 is paid for by a trim.
       covers:   c-5, c-6, c-11
       contract: - the status list in verify.md includes `failed` as a mutation_status value; the existing
                   check matches the word in `mutation=failed` and passes without it, so the new test
                   anchors on the list itself
                 - the branch that bases a verdict on criterion coverage alone does not include `failed`;
                   adding it there fails the test
                 - the drain partial names `dross verify rescore <phase>` and no longer tells the reader to
                   re-run `dross verify` after a drain
                 - README has a `dross verify rescore <phase>` row saying it runs no mutation tool and
                   refuses when code changed
                 - TestPromptByteBudget and the instruction-conservation test stay green
       depends:  t-3, t-4, t-13
```

Preconditions: none. All three drafts agree that no task waits on state outside the tree.

Same-wave file overlaps, for anyone running tasks in parallel: t-1 and t-2 share gremlins.go, t-1 and t-5 share stryker.go, t-3 and t-4 share internal/cmd/verify.go, and t-12 and t-13 share cli_tree.txt.

Three contract lines are judge corrections rather than any draft's text: t-9 selecting by closure line instead of by category, and in t-6 and t-8 the operator-outside-siteOps and package-missing-from-profile cases.

### Coverage

| Criterion | Tasks |
| --- | --- |
| c-1 | t-6, t-8, t-11 |
| c-2 | t-6, t-8, t-11 |
| c-3 | t-6, t-8, t-11 |
| c-4 | t-1, t-7, t-11 |
| c-5 | t-3, t-14 |
| c-6 | t-4, t-14 |
| c-7 | t-2 |
| c-8 | t-7, t-12 |
| c-9 | t-1, t-6, t-7, t-8, t-11, t-12 |
| c-10 | t-9 |
| c-11 | t-10, t-13, t-14 |
| c-12 | t-13 |
| c-13 | t-5 |

Locked decisions: acceptance_granularity → t-7, t-12. rescore_verdict → t-10, t-13.

## Disagreements

Ordered by how much the answer changes what gets built. The first three need a decision from you.

### 1. c-13: a `stryker` key in package.json that Stryker ignores
- **What diverged:** whether to recommend the key as a fix. Verification's error text offers it. Risk and mvp recommend only a config file or `npx stryker init`.
- **What I found:** the fixture's Stryker 9.6.1 never reads that key. A repo with only the key still gets the silent command-runner run that c-13 exists to stop, and c-13's wording exempts it. No draft noticed.
- **Default:** follow the spec, so a key means not refused, but never recommend it in the message.
- **Why it matters:** as written, c-13 leaves a hole. Closing it means editing the criterion, which a judge may not do.

### 2. c-5 and a detached run whose leg fails at collect
- **Risk:** leave it alone. Collect refuses with its own exit code and writes nothing, so a good earlier record is not overwritten. Risk flagged this for the judge.
- **mvp, verification:** silent.
- **Default:** risk's, not covered.
- **Why it matters:** c-5 says verify.toml "records" failed and does not limit itself to attached runs. If detached runs count, t-3 grows to cover `collectDetachedFrom`.

### 3. A rescore where dispositions moved but the counts did not
- **Risk:** rewrite the findings and keep the verdict, since c-11 wants findings current.
- **mvp, verification:** write nothing. The lock says "otherwise the verdict stands and the rescore is a no-op".
- **Default:** write nothing, and print that dispositions moved.
- **Why it matters:** re-routing a survivor, swapping one accept for another, or retiring a stale acceptance leaves old finding text in verify.toml until the next full run. Risk's version reads better but breaks the lock's wording.

### 4. Which findings a rescore may replace
- **Risk:** any finding with a dross-owned prefix.
- **mvp, verification:** only texts that match exactly what Skeleton derives from the recorded run.
- **Default:** exact text.
- **Why it matters:** prefix matching can delete a finding a person wrote. Exact matching leaves a seeded BLOCKING that someone reworded, which then blocks pass until it is removed by hand.

### 5. A NOT COVERED mutant whose own column sits in a block that ran
- **mvp:** keep it ceiling-eligible, as the one real disagreement left between tool and profile. Risk implies the same by keeping the drain's ceiling test with columns added.
- **Verification:** reachable. gremlins reads the same blocks, so a mismatch means a stale report.
- **Default:** verification's. c-10 ties the ceiling to "a mutant the new placement calls uncoverable", and this one is not.
- **Why it matters:** the tag tells people to accept the survivor. The default removes the last case that sets it, so two existing tests change what they assert.

### 6. Placing out-of-scope survivors
- **Verification:** place them too, uncounted. They are what people most often accept.
- **Risk, mvp:** in scope only.
- **Default:** verification's, with a NotCovered flag added to OutOfScopeMutant in t-7, which verification had not noticed it needs.
- **Why it matters:** the locked decision says accept prints how each column is placed. Without this, accept says "placement unknown" for every out-of-scope survivor. Dropping it saves two fields and a ledger row.

### 7. When tests.json is saved
- **Risk:** twice, before the profile build and after stamping.
- **mvp, verification:** once, moved to after the split.
- **Default:** twice. Today's save already comes first.
- **Why it matters:** the profile build compiles the test packages. If that hangs or is interrupted after a single late save, an hours-long attached run is lost.

### 8. Where the Stryker config check runs
- **mvp:** a Go file check before the launcher. No host lock, no sync, no node needed.
- **Risk, verification:** inside the scope helper, where stryker itself will run.
- **Default:** the helper.
- **Why it matters:** a config that rsync filters out, or that differs inside a container, would pass a laptop-side check and still give the command runner. The cost is that a missing config on a remote leg is found only after the lock and the sync.

### 9. Trusting a recorded column when the source has moved
- **Risk:** check that the operator really is at that column, else fall back to the line rule.
- **mvp, verification:** trust the column.
- **Default:** risk's, except that an operator dross does not model keeps its column.
- **Why it matters:** `drain --report` reads old reports against today's tree, and a shifted column could call a killable mutant uncoverable. The cost is one extra parse per survivor, and test reports must use real columns.

### 10. How wide the acceptance re-check goes
- **mvp:** ceiling categories on closure lines.
- **Risk:** closure lines plus the one false hooks.go entry.
- **Verification:** every ceiling-category entry, also retiring `a3a6f65c557890b7`.
- **Default:** verification's scope, plus closure-line entries in any category.
- **Why it matters:** c-10 names closure lines only, so the hooks.go and doctor.go retirements are extra. To hold strictly to c-10, drop both and filter the ratchet to closure lines.

### 11. New kill tests for the closure mutants
- **Risk, mvp:** write new tests in writerfence_test.go. Risk adds one in hooks_test.go.
- **Verification:** the named existing tests already kill them.
- **Default:** no new tests, settled by running the three mutations.
- **Why it matters:** it removes work, and t-9 does not touch internal/gate.

### 12. Profile source for the re-check
- **Risk, mvp:** a compile-only `go test -run=^$` profile.
- **Verification:** `go tool cover` per file.
- **Default:** `go tool cover`.
- **Why it matters:** it needs no package build, so the ratchet stays cheap in every suite run. It does need a small parser for the tool's output.

### 13. Placement source for `accept`
- **Risk, mvp:** the current phase's recorded rows.
- **Verification:** the newest tests.json in any phase that holds the key.
- **Default:** current phase, then risk's fallback to columns read from the source.
- **Why it matters:** another phase's columns were measured on another tree. The default is honest but says "placement unknown" more often.

### 14. Columns in `[[survivor]]` close-out records
- **Risk:** one record per column.
- **mvp, verification:** one per file, line and operator, as today.
- **Default:** as today.
- **Why it matters:** one acceptance clears the whole line, so extra records add nothing. The close-out list will not show columns.

### 15. Identical survivors (same line, column and operator)
- **Risk, verification:** fold to one entry marked ×N.
- **mvp:** one row per mutant.
- **Default:** fold in the printed list, keep one finding per mutant.
- **Why it matters:** Stryker's true and false replacements share a position. Leaving the findings unfolded lets a rescore match texts written before this phase.

### 16. Finalizing a phase that is not current
- **Risk:** make markVerified leave `current_phase_status` alone unless the finalized phase is current.
- **mvp, verification:** silent.
- **Default:** include it in t-13.
- **Why it matters:** rescore makes it normal to re-finalize an older phase, which today would mark the current phase verified. No criterion asks for the fix.

### 17. What finalize reads to find a failed leg
- **Risk:** both files, with tests.json counted only when it is from the same run, and refused when unreadable.
- **mvp:** tests.json first, verify.toml only when it is missing.
- **Verification:** either file, no same-run check.
- **Default:** risk's.
- **Why it matters:** it decides whether a hand edit or a leftover file can unlock or block a pass.

### 18. Task shape
- **Status and finalize gate:** mvp merges them. Risk and verification split. Default: split, with the gate in its own file.
- **Classify and print:** risk splits them across two waves. mvp and verification keep them together. Default: together, so the rescore starts a wave earlier. The task lists six files, three of them tests.
- **Rescore:** mvp writes one command file. Risk and verification write a pure function plus a command. Default: two tasks, since the verdict rule is locked and is easier to test without a repo.
- **Prompts:** risk and mvp edit them alongside the code. Verification has one final task. Default: one final task, because verify.md has 11 spare bytes and should be trimmed once. Until t-14 lands, the prompts do not mention `failed` or rescore.
- **Derive:** mvp changes its signature with callers passing 0. Risk and verification add DeriveAt and delete Derive later. Default: DeriveAt, so t-6 stays in one package.

### 19. Checking every stored key
- **Risk:** test that all 712 recorded keys still resolve.
- **mvp, verification:** a few frozen key values.
- **Default:** frozen values.
- **Why it matters:** risk's test is red today, because one entry resolves nowhere. Kept permanently, it would also fail on later edits that renumber repeated lines. The frozen values prove c-8's claim, that the key formula did not change.

### 20. The pinned test name in t-2
- **Risk:** rename TestLocalReportlessFailureIsUnchanged and edit its tests_before.txt row.
- **mvp:** rewrite it, without mentioning the pinned row.
- **Verification:** keep the name and invert the assertion.
- **Default:** rename.
- **Why it matters:** a test called "IsUnchanged" that asserts the change misleads. Earlier phases edited the row the same way.
