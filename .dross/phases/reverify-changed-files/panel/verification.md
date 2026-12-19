# Planner draft: VERIFICATION lens

Method: each criterion's ideal contract was written first, then the smallest task that makes it satisfiable.

Conventions used below:
- "(new)" = the task creates the file. Every other path exists today.
- "guard" = a golden or ledger file that goes red if the task leaves it out. Listed so a files-confined writer can edit it.
- All test names are proposals; the contract is the behaviour named.

```
Phase reverify-changed-files — 23 tasks across 8 waves

Wave 1
  t-1  Add tree change, blob and rebuild readers
       files:    internal/treefp/changes.go (new), internal/treefp/changes_test.go (new)
       covers:   c-1, c-4, c-5
       desc:     Changed(dir,a,b) returns path + added/modified/deleted (no rename detection), relative to dir, with paths
                 outside dir marked. Blob(dir,tree,path) reads a file as a tree held it. Ensure(dir,commit,tree) reports
                 whether the tree is readable, rebuilding it from commit minus measuredExempt when that gives the same id.
       contract: - a rename a.go -> b.go is reported as deleted a.go plus added b.go; turning rename detection on drops
                   a.go and the test fails
                 - with the dross root in a subdirectory of the git repo, an edit to sub/a.go is reported as "a.go"; returning
                   the repo-top path (what Diff does today) fails
                 - Blob returns the committed-to-tree bytes after the work-tree file was edited, and an error for a path
                   absent from the tree, never empty bytes
                 - a path containing a tab, quote or newline survives the round trip
                 - in a fresh clone lacking the tree, Ensure rebuilds it from a clean measured commit and returns true; when
                   the measured tree held an uncommitted edit, the rebuilt id differs and Ensure returns false
       depends_on: none

  t-2  Report files an adapter could not measure
       files:    internal/mutation/adapter.go, internal/mutation/gremlins.go, internal/mutation/gremlins_measured_test.go (new)
       covers:   c-1, c-9
       desc:     Add Report.NotMeasured (json:"-"). Gremlins Run and Collect fill it with the handed files of any package
                 whose report is unreadable, excluded by the coverage rule, or missing without a known exit 0. A missing
                 report with exit 0 means zero mutants, so its files are measured.
       contract: - a package exiting 0 with no report leaves its files OUT of NotMeasured; the same package with no readable
                   exit file at Collect puts them IN. Treating the two alike fails one of the two cases
                 - an unreadable report lists exactly that package's handed files, and not a second package's
                 - Run and Collect over identical reports and exit codes produce equal NotMeasured lists
       depends_on: none

  t-3  Classify a Go test file's change
       files:    internal/verify/gotestdelta.go (new), internal/verify/gotestdelta_test.go (new)
       covers:   c-1
       desc:     Pure go/ast comparison of old and new source: Additive (new functions only, existing code untouched) or
                 Edited. Anything unparseable is Edited.
       contract: - appending func TestNew is Additive; changing one literal inside an existing TestOld in the same edit is Edited
                 - removing a helper, renaming a test, or deleting one statement is Edited
                 - a gofmt-only or comment-only change is Additive, except that a changed //go:build or //go:embed line is Edited
                 - a new TestMain, a new init, a new method on a type that already existed, a blank import, and a new package
                   var whose initialiser calls something are each Edited (they can change how existing tests run)
                 - a new file holding only tests, their imports, and new types or consts is Additive; a deleted file is Edited
                 - a syntax error on either side is Edited, never Additive
       depends_on: none

  t-4  Classify changed paths per mutation tool
       files:    internal/mutation/inputs.go (new), internal/mutation/inputs_test.go (new)
       covers:   c-1, c-4
       desc:     ClassifyInput(tool, path) returns full-trigger, test, testdata (with its owning package dir), source or other.
                 Reuses isStrykerTestFile, the lockfile list in deps.go and gremlinsConfigNames.
       contract: - go.mod, go.sum, go.work and .gremlins.yaml/.yml/.toml are full triggers for gremlins and "other" for stryker
                 - package.json, each lockfile deps.go knows, and stryker.config.{json,js,mjs,cjs} / stryker.conf.* are full
                   triggers for stryker at any directory depth, and "other" for gremlins
                 - internal/x/testdata/deep/in.json is testdata owned by internal/x; internal/testdatabase/a.go is source
                 - foo.test.svelte.ts and __tests__/a.ts are tests for stryker; contest.ts is source
                 - docs/readme.md is "other" for every tool
                 - for stryker-net every .cs file, plus *.csproj, *.sln, packages.lock.json and stryker-config.json, is a full
                   trigger (the tool cannot run per file, see Spec conflicts 6)
       depends_on: none

  t-5  Add verify --full flag
       files:    internal/cmd/verify.go, internal/cmd/verify_full_test.go (new),
                 cmd/dross/testdata/cli_tree.txt (guard), internal/cmd/verify_scoping_test.go (guard: flag allowlist)
       covers:   c-4
       desc:     Register --full and print "measuring every in-scope file: --full was passed". Refuse it with --reuse-report.
                 True from the first commit, since every run is still full until t-21.
       contract: - `verify --full` prints that reason and hands the adapter every in-scope file; with --detach the steps cover
                   every in-scope package and the same line is printed
                 - --full with --reuse-report is refused before any adapter is built, and tests.json is byte-identical after
                 - TestScopingHasNoOptOut fails if --full is registered without its allowlist entry saying it widens what is
                   re-measured and never the scope
       depends_on: none

  t-6  Store dispatch snapshots machine-locally
       files:    internal/gatestate/carrysnap.go (new), internal/gatestate/carrysnap_test.go (new),
                 internal/secretscan/writers.go (guard)
       covers:   c-5
       desc:     SaveCarry / LoadCarry / RemoveCarry keyed by run id, at .dross/gate/carry/<run>.json, through the existing
                 self-ignoring dir and atomic rename. Payload is opaque to the store.
       contract: - git check-ignore covers the file in a fresh repo, so a snapshot can never ride `git add .dross`
                 - run ids "../x", "a/b" and "" are refused, and nothing is written outside gate/carry
                 - a missing file is "no snapshot"; a truncated one is an error naming its path, never an empty snapshot
                 - a snapshot git reports tracked is refused unread
                 - two run ids hold independent payloads; removing one leaves the other
       depends_on: none

Wave 2
  t-7  Record per-file results on each leg
       files:    internal/verify/filerows.go (new), internal/verify/filerows_test.go (new), internal/verify/verify.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt (guard)
       covers:   c-3, c-4, c-8
       desc:     LanguageRun gains file_results: path -> killed, survived, timeout, errors, not_covered, tree, measured_at,
                 carried; plus a settings fingerprint field. RunScoped fills one row per leg file, zero rows included, minus
                 Report.NotMeasured. Adds StampMeasured(t, commit, tree, at) and MeasuredFiles(t).
       contract: - the five count columns summed over file_results equal the leg's killed/survived/timeout/errors/not_covered;
                   dropping any one column from the copy fails
                 - a file the tool ran over with no mutants gets an explicit all-zero row; a NotMeasured file gets no row
                 - a failed leg has no rows, and an out-of-scope file never gets one
                 - StampMeasured sets tree and measured_at on fresh rows only: a row marked carried keeps both
                 - MeasuredFiles returns row keys for a leg with rows, Files for a legacy non-error leg, nothing for a failed
                   or report-less leg
                 - a tests.json written before this field loads, and saves back byte-identical
       depends_on: t-2

  t-8  Resolve survivor lines against the measured tree
       files:    internal/cmd/verify_treeident.go (new), internal/cmd/verify_treeident_test.go (new), internal/cmd/verify.go
       covers:   c-5
       desc:     finishVerify identifies survivors with survivor.ResolveSource over treefp.Blob of t.MeasuredTree, falling back
                 to the work tree when the run has no readable tree.
       contract: - three lines inserted above a survivor between dispatch and collect: the collected key equals the key taken
                   before the edit, and an existing acceptance still applies. Today's workTreeIdentifier fails this
                 - deleting the file after dispatch does not turn its survivor into "identity unresolved"
                 - a run with no measured tree still classifies, from the work tree
       depends_on: t-1

  t-9  Scope gremlins runs to named files
       files:    internal/mutation/gremlins_scope.go (new), internal/mutation/gremlins_scope_test.go (new),
                 internal/mutation/gremlins.go
       covers:   c-2
       desc:     Opt-in Gremlins.ScopeToFiles. Run and DetachSteps pass one --exclude-files regexp built from the package
                 directory: every neighbour .go file and every subdirectory. A package with no measurable handed file gets
                 no step. In this mode a package whose mutants are all NOT COVERED is merged, not skipped.
       contract: - applying the emitted pattern to a package holding a.go, ab.go, a_go.go and sub/a.go, scoped to a.go, matches
                   every name but a.go; an unanchored or unquoted pattern leaks ab.go or swallows a.go and fails
                 - Run and DetachSteps emit identical argv for the same files
                 - a pattern containing $ and \ reaches the tool byte-identical through detachSequence's sh quoting and through
                   the attached remote launcher
                 - a new file whose only mutants are NOT COVERED keeps its survivors in the report. With today's hasCoverage
                   skip they vanish and the phase reads green; the test fails if that skip applies in scoped mode
                 - a package whose only handed file is x_test.go, or testdata/x.go, produces no step in scoped mode
                 - with ScopeToFiles unset argv carries no --exclude-files and the coverage skip still applies, so
                   `survivor drain` (which hands over a phantom drain.go per package) still mutates whole packages
                 - a package where every file is in scope and there is no subdirectory emits no --exclude-files at all
       depends_on: t-2

Wave 3
  t-10 Judge gone survivors by measured files
       files:    internal/survivor/stale.go, internal/survivor/stale_test.go, internal/cmd/survivor.go,
                 internal/cmd/survivor_stale_test.go
       covers:   c-7, c-8
       desc:     StaleAcceptancesAgainst also takes the set of measured files; "no longer reported" needs the key unobserved AND
                 the file measured by some recorded run (verify.MeasuredFiles). Adds the in-package IsStructural tests that
                 kill deferred survivor 13472582a31b3b6e.
       contract: - in package survivor, a table asserts IsStructural is true for file-gone, true for text-gone, false for
                   not-reported; negating either == in stale.go:50 fails it
                 - StructuralOrphans returns the deleted-file and vanished-text acceptances, and not the unreported one
                 - a recorded run that measured only b.go: `survivor list --stale` does not list an intact acceptance in a.go.
                   Add a recorded a.go row without the key and it is listed
                 - a run whose only leg failed, and one made with --skip-mutation, list no acceptance as no longer reported
                 - file-gone and text-gone entries are still listed when no run measured the file
                 - a key still reported under out_of_scope is never listed
       depends_on: t-7

  t-11 Close routed survivors on measured rows only
       files:    internal/boardsync/disposition.go, internal/boardsync/disposition_test.go
       covers:   c-8
       desc:     survivorDisposed compares the destination's per-file measured_at with the finding run's per-file measured_at,
                 falling back to GeneratedAt for a leg with no rows.
       contract: - destination run generated after the finding run but holding x.go as a row carried from before it: not disposed.
                   Comparing GeneratedAt, as today, disposes it and fails
                 - the same destination with x.go re-measured later and the key gone: disposed
                 - equal measured_at is not "after": not disposed
                 - the destination leg lists x.go in Files but has no row for it: not disposed
                 - every existing TestDisposedSurvivorByDestinationRun case holds for a legacy leg with no rows
       depends_on: t-7

  t-12 Keep last measured results across empty runs
       files:    internal/verify/lastmeasured.go (new), internal/verify/lastmeasured_test.go (new), internal/verify/verify.go
       covers:   c-9
       desc:     Tests gains last_measured (legs). KeepLastMeasured(next, prior) copies the prior measured leg for every tool
                 next did not measure; PriorLegs(t) returns the newest measured leg per tool from either place.
       contract: - prior measured, next skipped, next skipped again: PriorLegs still returns the first run's rows, with their
                   tree, measured_at, survivors and settings unchanged. Reading only prior.Languages fails on the second skip
                 - next has a failed go leg and a measured stryker leg: go comes from prior, stryker from next, and no
                   last_measured entry exists for stryker
                 - a kept leg contributes nothing to Skeleton: mutation_status stays skipped or failed, counts are zero
                 - a prior leg with no rows is not kept
       depends_on: t-7

  t-13 Prove scoped gremlins against the real tool
       files:    internal/mutation/gremlins_scope_oracle_test.go (new),
                 internal/mutation/testdata/sitecount/edges-scoped.gremlins.json (new, recorded from a real v0.6.0 run)
       covers:   c-2
       desc:     Recorded-oracle test in the style of sitecount_oracle_test.go: a real v0.6.0 report taken with the emitted
                 exclusion pattern over the existing sitecount/edges fixture scoped to edges.go, pinned by source hash and by the argv that produced it.
       contract: - the recorded report names only the in-scope file; a neighbour or subpackage row fails
                 - its mutant count equals CountSites for that one file
                 - changing the pattern builder's output for the fixture fails until the report is re-recorded, so the proof
                   cannot drift from the argv the adapter sends
       depends_on: t-9

Wave 4
  t-14 Stamp and preserve results in verify runs
       files:    internal/cmd/verify.go, internal/cmd/verify_filerows_test.go (new), internal/mutationcfg/mutationcfg.go,
                 internal/mutationcfg/mutationcfg_test.go
       covers:   c-3, c-4, c-9
       desc:     The attached and the collect path both call StampMeasured, build rows for the go leg and record each tool's
                 [mutation] fingerprint (mutationcfg.Settings(p, tool)). finishVerify calls KeepLastMeasured with the
                 tests.json it is about to overwrite.
       contract: - measure, then `verify --skip-mutation`: tests.json still holds every per-file row of the first run and
                   verify.toml says skipped. Same for a run whose adapter errors
                 - a collected run's rows equal an attached run's rows over the same reports; their measured_at is the dispatch
                   time and their tree the dispatched tree, not collect's
                 - changing gremlins timeout_coefficient changes only the gremlins fingerprint; changing stryker workdir changes
                   only stryker's
                 - a prior tests.json that does not parse does not fail the run: a warning is printed and the fresh record written
       depends_on: t-7, t-12

  t-15 Merge carried results into a leg
       files:    internal/verify/carrymerge.go (new), internal/verify/carrymerge_test.go (new), internal/verify/verify.go,
                 internal/pathfence/fields.go (guard), internal/pathfence/fields_test.go (guard)
       covers:   c-3, c-9
       desc:     MergeCarried(t, prior legs, files to keep per tool) adds carried rows, survivors, ranges, whole-file reasons and
                 config exclusions, and recomputes counts from rows. Tests gains not_remeasured; LegSummary gains remeasured and
                 carried ("file — tree"). SplitNotCovered and NotCoveredPackages leave carried survivors' placement alone.
       contract: - fresh a.go (3 killed, 1 survived) plus carried b.go (5 killed, 2 survived): the leg reads killed 8, survived 3,
                   score 8/11, three survivors, and verify.toml's in_scope and pooled score say the same
                 - carried rows keep their original tree and measured_at and are marked carried, even when that tree equals the
                   current one. Two merges in a row leave them identical
                 - a survivor from the old run in a re-measured file is dropped; one in a carried file keeps key and placement
                 - Origin is recomputed: a carried survivor whose line left the diff reads inherited, not in-hunk
                 - a leg with no fresh file is still recorded, with the prior leg's measured_on; a leg whose fresh and carried
                   files came from two hosts names both
                 - NotCoveredPackages omits a package whose NOT COVERED survivors are all carried, so no coverage run starts
                 - a file excluded by Stryker config stays in skipped with its reason
                 - a prior row for a file no longer in scope is not merged
       depends_on: t-12

  t-16 Turn on scoped legs and their counts
       files:    internal/mutationcfg/mutationcfg.go, internal/mutationcfg/mutationcfg_test.go, internal/cmd/verify_eta.go,
                 internal/cmd/verify_eta_test.go
       covers:   c-2, c-6
       desc:     Configured sets ScopeToFiles on verify's gremlins adapter; the Tuning.Gremlins constructor the drain uses does
                 not. buildGremlinsETA counts only sites in the handed files, and prints a note when a .gremlins config's own
                 exclude-files is overridden.
       contract: - Configured's gremlins has ScopeToFiles true and Tuning.Gremlins's has it false; flipping either fails
                 - a first attached verify, and a first --detach, of a package with one in-scope file and a neighbour sends argv
                   excluding the neighbour
                 - the printed site count and ETA for that package equal the in-scope file's sites alone, and adding sites to the
                   neighbour changes neither. The --skip-mutation preview prints the same figures
                 - a subpackage's sites are not counted under its parent
       depends_on: t-9, t-10, t-11, t-13

  t-17 Plan what to re-measure and carry
       files:    internal/verify/carry.go (new), internal/verify/carry_test.go (new)
       covers:   c-1, c-4, c-9
       desc:     Pure PlanCarry over an injected tree reader: prior record and verify.toml, current tree, scope, adapters,
                 settings, full. Returns per tool the files to re-measure with why, files to carry, not-re-measured paths and
                 the full-run reason. Each file is compared with its OWN row's tree.
       contract: - table, one case per reason: no prior run; no recorded tree; tree gone; tests.json and verify.toml disagreeing on
                   generated_at, or on measured_tree; leg with no per-file rows; --full; settings fingerprint changed; a full
                   trigger changed (named). Each yields every leg file plus that exact reason
                 - go.mod changed: go leg full, stryker leg still carried; package.json the other way round
                 - only b.go changed: re-measure [b.go], carry the rest. Nothing changed: re-measure is empty
                 - an additive Go test change re-measures only that package's files whose row has survivors; an edited or deleted
                   one, or a testdata change, re-measures all that package's files; other packages are carried
                 - a brand-new Stryker test re-measures rows with survivors in the leg; a changed or deleted one, all of it
                 - two files at trees T0 and T1: an edit made between T0 and T1 re-measures only the T0 file. Comparing both with
                   the last run's tree fails
                 - one of two row trees gone: only that tree's files are re-measured, with the reason
                 - a ranged Stryker file whose hunks differ from the recorded ones is re-measured; one with equal hunks is carried
                 - x_test.go, testdata and statically or config-excluded files never appear as files to re-measure
                 - docs/a.md and an out-of-scope source.go that changed are listed as not re-measured, once each
                 - an in-scope file with no row (new, or never measured) is re-measured and nothing else is
                 - prior run skipped or failed: planned from last_measured, not full
                 - a stryker-net leg is all or nothing
       depends_on: t-1, t-3, t-4, t-12

Wave 5
  t-18 Keep partial Stryker legs out of timing
       files:    internal/cmd/verify_eta.go, internal/cmd/verify_eta_stryker_test.go
       covers:   c-6
       desc:     recordStrykerLegs records no sample for a leg holding carried rows; the announcement for a partial leg says
                 "no ETA: re-measuring N of M files" instead of the whole-leg median.
       contract: - a leg with one fresh and nine carried rows adds no sample to mutation-timing.json; a fully fresh leg adds one
                 - with a recorded 20m median, a 1-of-10 announcement does not print 20m, and a 10-of-10 one does
       depends_on: t-15, t-16

  t-19 Report re-measured and carried files
       files:    internal/cmd/verify.go, internal/cmd/verifyscope.go, internal/verify/range_provenance.go,
                 internal/cmd/verify_carry_summary_test.go (new)
       covers:   c-3
       desc:     The run summary and `dross verify scope` (text and --json) list, per leg, files re-measured, files carried with
                 the tree each was measured at, and changed files not re-measured.
       contract: - a merged record with a.go fresh and b.go, c.go carried from two different trees prints a.go under re-measured
                   and each carried file beside its own tree; printing the run's tree for both fails
                 - not_remeasured paths are printed by name, and the line is absent when there are none
                 - scope --json carries the same three lists; a record with no carried rows prints what it prints today
       depends_on: t-15

  t-20 Freeze detached scope at dispatch
       files:    internal/cmd/verify_snapshot.go (new), internal/cmd/verify_snapshot_test.go (new), internal/cmd/verify.go
       covers:   c-5, c-9
       desc:     Dispatch saves a snapshot (a verify.Tests holding scope, dispatched files, gone files, tree, settings) before
                 the run is recorded. Collect takes scope, files and steps from it instead of rebuilding them. A run with no
                 snapshot (dispatched by an older binary) keeps the rebuild path. Collect, cancel and replace remove it.
       contract: - after dispatch, commit an edit to c.go and record it in changes.json: the collected scope and leg files equal
                   dispatch's. Today's rebuild pulls in c.go and fails
                 - deleting a dispatched package's only file before collect still fetches that package's report
                 - cancelling leaves tests.json and verify.toml byte-identical and removes the snapshot
                 - a dispatch that fails after saving leaves no snapshot; a replaced run's is removed and the new run's kept
                 - a corrupt snapshot refuses the collect, naming the file, with nothing written and the run record kept
                 - a detached run recorded without a snapshot still collects
       depends_on: t-6, t-8, t-14

Wave 6
  t-21 Carry unchanged results on attached re-verify
       files:    internal/cmd/verify_carry.go (new), internal/cmd/verify_carry_test.go (new), internal/cmd/verify.go, README.md
       covers:   c-1, c-3, c-4, c-6, c-9
       desc:     Plan before any host is probed, using adapters built from an empty mutationcfg.Source. Print the block (counts,
                 reason), then run only the files to re-measure, merge, finish. Nothing to re-measure: skip adapters entirely
                 and rewrite the record. --skip-mutation prints the block; --reuse-report makes the Stryker leg full and
                 leaves its rows without a tree.
       contract: - verify, edit b.go, verify: the adapter is handed exactly [b.go], and a.go's row keeps the first run's tree.
                   Repeated once for each earlier verdict: pass, partial, fail, pending
                 - verify twice with no edit: zero adapter Run calls, zero host probes (a selector that errors must not fail the
                   run), zero coverage-profile calls; generated_at and measured_tree are rewritten and freshness reads fresh
                 - a docs-only commit then verify: nothing is launched, freshness goes from stale to fresh, the doc is named
                 - three verifies editing b.go each time: a.go still carries the first run's tree
                 - verify, --skip-mutation, edit b.go, verify: only b.go is handed over. Same with an adapter failure in between,
                   and after a partial leg that failed
                 - the printed block says "re-measure 1, carry 2", appears before the first Run, and --skip-mutation prints the
                   same numbers with the same site count for that tree
                 - hand-changing verify.toml's generated_at makes the next run full, with that reason printed
                 - after --reuse-report the next run re-measures the Stryker leg in full
                 - --no-wait on a held host writes nothing: the previous record is byte-identical
                 - survivors in a neighbour file are absent from out_of_scope after a scoped run
       depends_on: t-5, t-8, t-14, t-15, t-16, t-17, t-18, t-19

Wave 7
  t-22 Dispatch and collect only re-measured files
       files:    internal/cmd/verify.go, internal/cmd/verify_snapshot.go, internal/cmd/verify_carry_detach_test.go (new), README.md
       covers:   c-1, c-5, c-6, c-9
       desc:     --detach plans first, dispatches steps for the files to re-measure only and snapshots the legs it carries.
                 Collect merges the fetched report with the snapshot. Nothing to re-measure dispatches nothing and needs no host.
                 Narrowing and merging land together, so no commit collects a partial run as a whole one.
       contract: - parity: the same edit and the same reports through attached and through detach + results give tests.json and
                   verify.toml equal apart from generated_at, measured_at and measured_on
                 - between dispatch and collect, (a) edit a carried file, (b) run an attached verify that rewrites tests.json,
                   (c) delete tests.json: the collected record is the same in all three cases as with no interference
                 - dispatched argv and the printed site count cover only b.go's sites
                 - nothing changed + --detach with no granted host: exit 0, no push, no detached record, record rewritten
                 - --detach --full dispatches every in-scope file and the snapshot carries nothing
                 - a collected run that failed (exit 12) or was cancelled leaves the earlier rows in tests.json, and the next
                   re-verify carries from them
                 - an unchanged Stryker leg is carried through a detached run; a changed Stryker file is in skipped with "not
                   measured by a detached run" and is re-measured by the next attached verify
                 - an edit made before collect is still reported as drift, and is re-measured by the next verify
       depends_on: t-20, t-21

Wave 8
  t-23 Teach the verify prompts about carried results
       files:    assets/prompts/verify.md, assets/prompts/_verify.detached.md, assets/prompts/_verify.mutation-error.md,
                 internal/cmd/verify_prompt_test.go
       covers:   c-2, c-3, c-4, c-9
       desc:     Say re-verify carries by default, when to pass --full, how to read carried rows and not-re-measured files, and
                 that neighbours need `survivor drain`. Drop the claim that --skip-mutation discards other legs' results.
                 verify.md is 14,986 bytes against a 15 KB budget, so the edit is net neutral there and detail goes in partials.
       contract: - the prompt test fails if verify.md loses `--full`, or the rule that a carried survivor still needs a
                   disposition and is judged like a fresh one
                 - it fails if _verify.mutation-error.md still says skipping discards what other legs measured
                 - it fails if _verify.detached.md does not say an edit before collect changes nothing in the merge
                 - the existing size pin fails if verify.md goes over budget
       depends_on: t-22
```

## Coverage

| criterion | tasks | task where it first holds end to end |
| --- | --- | --- |
| c-1 | t-1, t-2, t-3, t-4, t-17, t-21, t-22 | t-21 attached, t-22 detached |
| c-2 | t-9, t-13, t-16, t-23 | t-16 |
| c-3 | t-7, t-14, t-15, t-19, t-21, t-23 | t-21 |
| c-4 | t-1, t-4, t-5, t-7, t-14, t-17, t-21, t-23 | t-21 |
| c-5 | t-1, t-6, t-8, t-20, t-22 | t-22 |
| c-6 | t-16, t-18, t-21, t-22 | t-22 |
| c-7 (absorbs 13472582a31b3b6e) | t-10 | t-10 |
| c-8 | t-7, t-10, t-11 | t-10 for `--stale`, t-11 for routed |
| c-9 | t-2, t-12, t-14, t-15, t-17, t-20, t-21, t-22, t-23 | t-22 |

9/9 covered.

## Judgment calls

- Order: c-8 (t-10, t-11) lands before scoped legs go live (t-16). Rejected: criteria order, because narrowing first makes `survivor list --stale` call live neighbour acceptances gone in the commits between.
- Order: collect reads a frozen snapshot (t-20) before dispatch narrows (t-22). Rejected: one big detach task, and narrowing first, which would collect a partial run as a whole one.
- Scoped gremlins is opt-in on the adapter. Rejected: scoping by default, because the drain hands over phantom `drain.go` paths and would exclude every real file and report zero debt.
- Scoping uses `--exclude-files` over enumerated neighbours. Rejected: gremlins' `--diff` (line-level, wrong unit) and filtering the report afterwards (saves no time). v0.6.0 has no include flag.
- An all-NOT-COVERED package is merged in scoped mode. Rejected: keeping today's skip, which turns a new untested file into a green run.
- Each file is compared with its own row's tree. Rejected: the last run's tree, which silently forgets edits made before a carried file's last real measurement.
- Zero-mutant files get an explicit zero row. Rejected: leaving them absent, which relaunches the tool for them on every re-verify and breaks c-1's "nothing launched".
- An explicit `carried` marker. Rejected: inferring it from tree inequality, which is wrong whenever the tree did not move.
- Earlier results after a skip or a failure live in `last_measured` in tests.json. Rejected: a second file (it would not travel with the commit), and leaving the old legs in `languages` (the status would read measured).
- The snapshot is its own ignored file under .dross/gate. Rejected: local.toml, which is small, tamper-guarded and rewritten by every host command.
- The snapshot reuses the verify.Tests shape. Rejected: a new struct, which adds serialized path fields to file and a second schema to keep in step.
- Survivor identity resolves against the measured tree on both paths. Rejected: collect only, because the attached path has the same drift when someone edits during a long leg and c-5 asks for parity.
- `--full` with `--reuse-report` is refused. Rejected: letting one win silently, since one says measure and the other says do not.
- Partial Stryker legs print no ETA. Rejected: scaling the median by file count, which invents a number the history does not support.
- The real-tool proof (t-13) is a recorded oracle. Rejected: running gremlins in the suite, which is slow and needs the binary on every runner. Whoever does t-13 has to run gremlins once by hand to record it, so it suits the main loop, not a files-only writer.
- c-7's test is merged into t-10. Rejected: a task of its own, which would be one file and a few minutes.
- t-5, t-15 and t-7 carry guard files on top of their code files. Rejected: splitting guards out, because the suite is red without them in the same commit.
- Known drift left alone: at collect, DropInapplicable and the fresh survivors' NOT COVERED placement still read the work tree. Carried results are unaffected.

## Spec conflicts

1. full_triggers names project.toml's `[mutation]`, but the measured tree cannot see it: `measuredExempt` removes all of `.dross` (internal/treefp/treefp.go:86-89, applied at 98-122). Planned fix: record a per-tool settings fingerprint on the leg and compare that (t-7, t-14, t-17). Additive, so per_file_record still holds.
2. per_file_record says carrying "also works from another clone", but measured trees are loose objects written from a scratch index (treefp.go:98-122): never pushed, prunable by gc, and never equal to a commit's tree because `.dross` is removed. As written, another clone always hits c-4's "tree gone". Planned fix: rebuild from measured_commit and accept only an identical id (t-1). It works when the run was made on a clean tree; a run over uncommitted edits still goes full.
3. c-8's "carried from before it was found" needs an order, and the locked column list (counts + tree) has none. Today's test is run-level GeneratedAt (internal/boardsync/disposition.go:74), which a carried row defeats. Planned fix: an extra per-file measured_at (t-7, t-11).
4. c-4 says "tree gone" as if there were one tree, while c-9 gives each carried file its own. Read here as per file: re-measure the files whose tree is gone and print why; full only when all are gone.
5. go_test_change covers "only adds new functions" and "existing test or helper edited or removed", and leaves out new types, consts, vars, TestMain, init, and methods on existing types. Read here as: types, consts and call-free vars are additive; the rest count as edits, because the decision's reason (a new test can only kill more) does not hold for them.
6. c-1's per-file promise cannot hold for C#: Stryker.NET ignores the file list and runs the whole project (internal/mutation/stryker_net.go, doc on Run). Read here as all or nothing for that leg.
7. c-5's "same record an attached re-verify would" cannot hold for changed Stryker files: --detach runs gremlins only (internal/cmd/verify.go:703), and collect today drops any Stryker leg without saying so (verify.go:1059-1078). Planned: carry unchanged Stryker results, and name changed files in skipped. If the user prefers, --detach could refuse such a phase instead.
8. c-2 against a project's own gremlins config: passing `--exclude-files` replaces `exclude-files` from .gremlins.yaml (gremlins v0.6.0 internal/exclusion/rules.go:22, viper precedence), and dross has no YAML parser. An in-scope file the project excluded would be mutated. Planned: print a note (t-16). No such config exists in this repo.
