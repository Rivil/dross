# Plan draft — lens: RISK

Failure modes drive the graph. Each task has an `owns:` line naming the failure it alone is responsible for; its contracts are that failure, written as a test. Pure logic lands first in its own small files, every cmd switch comes after the thing that makes it safe, and no intermediate commit can record a wrong result (it can only measure more than it needs to).

Companion files (path registries, goldens) are listed under `companions:` and are part of the task's `files`.

Phase reverify-changed-files — 20 tasks across 8 waves

## Wave 1

  t-1  Read and rebuild measured trees
       files:    internal/treefp/history.go (new), internal/treefp/history_test.go (new)
       companions: internal/cmd/taint_gitplumbing_test.go only if its spawn/marker inventory goes red
       covers:   c-4, c-5
       depends:  —
       owns:     the recorded tree is pruned, never reached this clone, or is a hostile string in a committed tests.json
       desc:     `Blob(dir, tree, path)` returns bytes, or a distinct "absent in that tree", or an error. `Ensure(dir, tree, commit)` proves the tree is readable; if it is not, it rebuilds the fingerprint from `commit` in the scratch index (commit tree minus measuredExempt) and accepts it only when the id matches. Every id is checked against the object-id shape before git sees it.
       contracts:
         - after the loose tree object is deleted, Ensure with the matching clean commit returns ok and Diff on that tree works again
         - if the run was measured on uncommitted edits, the rebuild yields another id and Ensure returns "gone", never the near-match tree
         - a fresh `git clone` of a repo whose verify ran on committed work reports the tree usable; the same clone without the commit reports it gone
         - `--upload-pack=x`, `HEAD` and a 39-char hex as tree or commit are refused with zero git calls recorded
         - Blob distinguishes "file did not exist in that tree" from "git failed": a broken object store must not read as a brand-new file
         - the real index is byte-identical before and after a rebuild

  t-2  Classify edits to Go test files
       files:    internal/verify/gotestdiff.go (new), internal/verify/gotestdiff_test.go (new)
       covers:   c-1
       depends:  —
       owns:     a test edit that can un-kill mutants is mistaken for a pure addition, so a stale kill is carried
       desc:     Pure `GoTestChange(old, new []byte, oldExists, newExists bool)` → AddedOnly | Edited. AddedOnly needs every old declaration byte-identical, the same package clause and build/go: directives, and new declarations that are only functions (plus added ordinary imports). Anything unparseable is Edited.
       contracts:
         - appending `func TestNew` with a new `"strings"` import → AddedOnly; inserting it between two untouched functions → AddedOnly
         - changing one character in an existing test body, a helper, a table literal, a t.Skip or a `//go:build` line → Edited
         - removing or renaming a test → Edited; a deleted test file → Edited
         - added `func init()`, `func TestMain`, a blank or dot import → Edited (they run around tests that already exist)
         - added package-level `var _ = setup()` → Edited
         - a brand-new _test.go holding only functions → AddedOnly; one holding a TestMain → Edited
         - a syntax error on either side → Edited, not an error and not AddedOnly

  t-3  Give gremlins a file-scoped mode
       files:    internal/mutation/gremlins_scope.go (new), internal/mutation/gremlins.go, internal/mutation/sitecount.go, internal/cmd/survivor_drain.go, internal/mutation/gremlins_scope_test.go (new)
       companions: internal/mutation/sitecount_test.go, internal/cmd/survivor_drain_test.go
       covers:   c-2
       depends:  —
       owns:     the exclusion regex silently drops an in-scope file, or a narrowed report is later read as a whole-package one
       desc:     New `Gremlins.FileScoped bool`, default off, so the drain (which hands Run fake `<pkg>/drain.go` names) is untouched. On, packages come only from mutable source files (not _test.go, not goIgnoredDir), and each package's argv gains one `--exclude-files` regex enumerating every other .go file the tool would walk, subdirectories included. gremlins v0.6.0 matches it unanchored against the path relative to the package dir and has no include flag, so it is anchored `^(?:…)$` with non-alphanumerics hex-escaped. Scoped reports and exit files use the stem `<pkg>.scoped`. Adds `CountFileSites(root, files)`. `drain --report` refuses a `.scoped.json`.
       contracts:
         - with `a.go` in scope beside `aa.go`, `a_go.go` and `sub/a.go`, the compiled regex matches exactly the other three and never `a.go`; a dropped `^` or `$` fails this
         - a sibling named `x,y.go` or `x+(1).go` is still excluded (the value survives viper's CSV read of a string array)
         - a package whose in-scope files are all _test.go yields no step in scoped mode and still yields one with the flag off
         - DetachSteps and Run build the same argv for the same files in scoped mode, and the flag-off argv is byte-identical to today's
         - in the root package `.` every subdirectory .go file is excluded
         - a project .gremlins.yaml naming `exclude-files` (our flag would override it), or the matching GREMLINS_ env var, keeps that package whole and prints why
         - `dross survivor drain --report reports/gremlins/internal_cmd.scoped.json` errors naming the file as partial, instead of printing "0 unclassified"
         - real-binary test (skips by name when gremlins is absent, fails under DROSS_REQUIRE_E2E): a two-file package scoped to one file reports rows for that file only

## Wave 2

  t-4  Vouch for each file a leg measured   (depends t-3)
       files:    internal/mutation/adapter.go, internal/mutation/gremlins.go, internal/mutation/stryker.go, internal/mutation/stryker_net.go, internal/mutation/measured_test.go (new)
       companions: internal/mutation/gremlins_test.go
       covers:   c-2, c-8
       depends:  t-3
       owns:     "no rows" read as "measured, zero mutants" — the false green every later carry would preserve
       desc:     `Report.Measured []string` (json "-") lists the dispatched files the adapter has positive evidence for, zero-mutant files included; `Report.Unmeasured` lists the rest. Scoped gremlins: a file with no row is vouched only when its predicted site count is 0 (or a gremlins config may disable operators and the run exited clean). Stryker: requested minus excluded, after checkInstrumented. Stryker.NET: files named in the raw report. In scoped mode the all-NOT-COVERED "blind spot" drop is off: judged over a subset of a package it would erase real survivors. `Gremlins.ReadSource` (nil = work tree) feeds the site count and DropInapplicable.
       contracts:
         - one in-scope file whose only mutants are NOT COVERED: scoped Run returns them as survivors; today's hasCoverage skip would return an empty clean report
         - whole-package mode keeps the blind-spot skip, and the drain's UnmeasuredUncovered path still works
         - "No results to report" (exit 0, no file) for a file with 0 sites → in Measured; for a file with 5 sites → in Unmeasured
         - two files dispatched, one absent from the report with sites > 0 → only the other is vouched
         - a package with an unreadable report vouches for none of its files, and another package's files are still vouched
         - a .d.ts stryker contributed no mutants for is in Measured; a config-excluded file is in neither list
         - Run and Collect give the same Measured and Unmeasured for the same reports

  t-5  Classify changed paths per leg   (depends t-2)
       files:    internal/verify/changeclass.go (new), internal/verify/changeclass_test.go (new), internal/mutation/stryker_testfiles.go
       companions: internal/mutation/stryker_testfiles_test.go
       covers:   c-1, c-4
       depends:  t-2
       owns:     a change that invalidates results is filed as "other" and carried past
       desc:     Pure. Takes the changed paths between two trees and a `TreeReader` (Diff + Blob), returns per leg: full (with the naming path), per-package or per-leg test change (added-only or edited), and the "other" paths to name. Precedence: testdata → full triggers → tests → other. Exports the Stryker test-file predicate rather than copying it, and adds a C# test-name rule (`*Test.cs`, `*Tests.cs`, or a path segment ending in Test/Tests) used only for this classification, never for choosing what to mutate.
       contracts:
         - go.mod, go.sum, go.work or .gremlins.yaml → Go leg full, TS leg untouched; pnpm-lock.yaml, package.json or stryker.config.mjs in any directory → TS leg full, Go untouched
         - `internal/mutation/testdata/ts-project/package.json` and `…/testdata/sitecount/go.mod` → edited test for package internal/mutation, not a full trigger for any leg
         - `pkg/testdata/deep/x.json` maps to `pkg`, never to `pkg/testdata`
         - added-only in `pkg/a_test.go` plus edited in `pkg/b_test.go` → pkg is edited (the worse of the two wins)
         - a test change in `internal/a` leaves `internal/ab` and `internal/a/sub` unclassified
         - a new foo.spec.ts → survivors-only; a changed or deleted one → whole leg
         - a deleted test file is edited, not "absent so ignore"
         - `App.Tests/FooTests.cs` changed → the stryker-net leg is edited; `App/Contest.cs` → not a test; *.csproj or stryker-config.json → stryker-net full
         - a Blob error on a changed test counts as edited
         - assets/prompts/x.md and an untouched-by-scope `internal/z/z.go` land in "other" by name

## Wave 3

  t-6  Add the per-file table to tests.json   (depends t-4)
       files:    internal/verify/filerecord.go (new), internal/verify/filerecord_test.go (new), internal/verify/verify.go, internal/cmd/verify.go
       companions: internal/cmd/testdata/pathfence_scan/not_paths.txt, internal/pathfence/fields.go, internal/pathfence/fields_test.go, internal/toolfence/fields.go if its walker asks
       covers:   c-3, c-4
       depends:  t-4
       owns:     the one-way record shape: a table that disagrees with its aggregates, breaks older files, or omits a zero-mutant file
       desc:     `LanguageRun.FileResults map[string]FileResult` (`file_results`: killed, survived, timeout, errors, not_covered, tree, commit, measured_at, carried), `LanguageRun.Unmeasured`, `SkippedFile.Tree`, `Tests.MutationSettings` (per tool digest), `Tests.LastMeasured`, `Tests.CarriedPast`. Table keys are normalised scope paths. One `NewLeg` constructor fills it for RunScoped and for the collect path's hand-built leg. Trees are not stamped yet, so nothing can carry from this commit's records.
       contracts:
         - the table's counts sum to the leg's aggregates for a report keyed `./a.go`, and the key written is `a.go`
         - a vouched file with zero mutants has an all-zero row; an unvouched one has no row and is listed in `unmeasured`
         - an unmeasured in-scope file raises a FLAG naming it, so a run that missed a file cannot read clean
         - a tests.json committed before this phase loads, re-saves without the new keys, and Skeleton renders it byte-identically
         - the table is absent (not `{}`) on a failed leg and on a leg with no rows
         - attached and collected legs from the same report have equal tables

  t-7  Scope verify's Go leg to in-scope files   (depends t-4)
       files:    internal/mutationcfg/mutationcfg.go, internal/cmd/verify_eta.go, internal/cmd/verify.go, internal/localstore/store.go, internal/cmd/verify_scoped_test.go (new)
       companions: internal/mutationcfg/mutationcfg_test.go, internal/cmd/verify_eta_test.go, internal/cmd/verify_eta_skip_test.go
       covers:   c-2, c-6
       depends:  t-4
       owns:     a run dispatched by the old binary is collected by the new one under the wrong report names
       desc:     `Configured` sets FileScoped on the gremlins adapter; `Tuning.Gremlins` (the drain's constructor) does not. Site counts and ETA use CountFileSites over the leg's files. `DetachedRun.FileScoped` (bool, omitzero) records how a run was dispatched and collect sets the adapter from it. Collect derives step names without walking the tree.
       contracts:
         - a first verify of a phase touching a.go in a package with b.go passes an argv excluding b.go, and b.go's survivor is in neither findings nor out_of_scope
         - `dross survivor drain` over the same package still builds an argv with no --exclude-files
         - the printed site total equals the in-scope files' sites, and a sibling that does not parse no longer turns the package "uncounted"
         - a record without file_scoped is collected from `internal_cmd.json`; one with it from `internal_cmd.scoped.json`; swapping either fails the fetch-path assertion
         - collecting after the package directory was deleted locally still names the right reports

  t-8  Collect against the tree that was measured   (depends t-1, t-4)
       files:    internal/cmd/verify.go, internal/cmd/verify_source.go (new), internal/mutation/inapplicable.go, internal/cmd/verify_source_test.go (new)
       companions: internal/mutation/inapplicable_test.go
       covers:   c-5
       depends:  t-1, t-4
       owns:     an edit between dispatch and collect shifts lines, so a survivor gets another survivor's key — and its acceptance
       desc:     A tree-backed Identifier (treefp.Blob + survivor.ResolveSource) and ReadSource for collect, bound to the record's measured tree. finishVerify takes the Identifier as a parameter; the attached path keeps the work-tree one. Falls back to the work tree, saying so, when the tree is unreadable.
       contracts:
         - dispatch, insert ten lines at the top of the file, collect: survivor keys equal those of an attached run on the dispatched tree
         - with an acceptance for the line now sitting at the survivor's old number, the survivor stays unclassified instead of being silenced
         - an ARITHMETIC_BASE survivor whose line becomes a const line after dispatch is not dropped
         - a run recorded with no measured tree collects exactly as before

## Wave 4

  t-9  Stamp tree, time and settings on results   (depends t-6)
       files:    internal/mutationcfg/settings.go (new), internal/mutationcfg/settings_test.go (new), internal/verify/filerecord.go, internal/cmd/verify.go, internal/cmd/verify_filerecord_test.go (new)
       covers:   c-3, c-4
       depends:  t-6
       owns:     a result stamped with a tree it was not measured at; a [mutation] edit nobody can see
       desc:     Rows get the tree, commit and time captured BEFORE the run (attached) or at dispatch (collected). `SettingsDigest(project, tool)` hashes the [mutation] settings that affect that tool; it is recorded because project.toml is under .dross/, which the measured tree leaves out, so no tree diff can show it. Rows from a `--reuse-report` leg get no tree: that report measured some earlier tree.
       contracts:
         - a file edited while the leg runs is stamped with the pre-run tree, so the next diff shows it changed
         - a collected run's rows carry the dispatch tree and dispatch time, not collect's
         - changing gremlins.timeout_coefficient changes the gremlins digest only; stryker.workdir changes the stryker digest only; reordering keys changes neither
         - outside git the rows carry an empty tree
         - `--reuse-report` rows have an empty tree while the Go leg's rows in the same run are stamped

  t-10 Read a carry baseline from a record   (depends t-6)
       files:    internal/verify/baseline.go (new), internal/verify/baseline_test.go (new)
       covers:   c-4, c-9
       depends:  t-6
       owns:     carrying from two halves of different runs, or losing the last good measurement under one that measured nothing
       desc:     Pure `BaselineOf(tests, verify)` → per-tool file results with survivors, ranges, exclusion skips, out-of-scope rows and settings digest, or a fixed reason none is usable. Per file the newest measurement wins between the run's own legs and `LastMeasured`. `Retain(next, baseline)` fills `LastMeasured` with every baseline result `next` neither measured nor carried.
       contracts:
         - generated_at differing between the two files → unusable, reason "from different runs"; same for differing measured_tree, and for a missing or unparseable verify.toml
         - a record with no measured tree, and one with no per-file table, give two different reasons
         - a leg with an Error contributes nothing itself, and its LastMeasured copy is used
         - good run → failed leg → skip → skip: the baseline still equals the first run's, trees included
         - Go leg good, TS leg failed: the Go rows come from this run and the TS rows from LastMeasured
         - files that left the phase's scope are not retained, so LastMeasured cannot grow without bound
         - a survivor whose file has no row in the table is not returned (no survivors without their counts)

  t-11 Close routed survivors only on newer measurements   (depends t-6)
       files:    internal/boardsync/disposition.go, internal/boardsync/disposition_test.go
       covers:   c-8
       depends:  t-6
       owns:     a re-verify re-dates a carried result, and a routed survivor's card is closed on it
       desc:     When the destination leg has a per-file table, evidence is the file's own row and `measured_at`, not the run's generated_at and leg.Files. The finding time is the source run's row for that file when present, else its generated_at. Records without a table keep today's rule.
       contracts:
         - destination measured the file at T1, survivor found at T2, destination re-verified at T3 with the file carried → not disposed
         - the same with the file re-measured at T3 and the key gone → disposed
         - the file is in leg.Files but has no row, or a row without measured_at → not disposed
         - the key is absent from the current legs because the leg failed, while LastMeasured still lists it → not disposed
         - the source phase is re-verified later with the file carried → the destination's genuine kill still counts
         - today's whole-run tests pass unchanged

  t-12 Judge stale acceptances by measured files   (depends t-6)
       files:    internal/survivor/stale.go, internal/survivor/stale_test.go, internal/cmd/survivor.go, internal/cmd/survivor_stale_test.go
       covers:   c-7, c-8
       depends:  t-6
       owns:     "nobody looked" listed as "no longer reported"; the structural/run-scoped line slipping either way
       desc:     StaleAcceptancesAgainst takes what was observed as keys plus measured files, and reports ReasonSurvivorGone only for an acceptance whose file some recorded run measured. The command builds that set from per-file tables, LastMeasured, and for older records the files of legs that did not fail. Pins IsStructural/StructuralOrphans in the survivor package (c-7, absorbs the deferred item).
       contracts:
         - an acceptance in a file no run measured is not listed; add a run that measured the file without the key and it is
         - a failed leg naming the file in `files` does not count as measuring it
         - a run that measured the file but reports an unkeyed survivor there under the same operator does not orphan the acceptance
         - a file only in LastMeasured counts as measured and its keys as observed
         - in internal/survivor: file-gone → in StructuralOrphans; text-gone → in it; survivor-gone with intact source → not in it; negating either `==` in IsStructural, or the `||`, fails a named subtest
         - no tests.json at all still prints the "checked source existence only" note

  t-13 Show what was measured and what was carried   (depends t-6)
       files:    internal/verify/verify.go, internal/verify/legsummary.go, internal/cmd/verify.go, internal/verify/carriedsummary_test.go (new), internal/cmd/verify_summary_test.go
       companions: internal/pathfence/fields.go, internal/pathfence/fields_test.go, internal/cmd/testdata/pathfence_scan/not_paths.txt
       covers:   c-3
       depends:  t-6
       owns:     a carried score that reads as a fresh one
       desc:     LegSummary gains `measured` and `carried` flat strings ("<file> — measured at <tree>"), omitted when nothing was carried. The terminal summary lists both sets per leg with short trees, and changed-but-not-re-measured paths. Those paths are one NOTE in verify.toml. Lands before anything carries, so no commit carries silently.
       contracts:
         - a leg with one carried and one fresh row prints each on the right line; swapping the carried flag fails it
         - verify.toml holds the full tree id for each carried file, the terminal the short one
         - more than scopeFileListCap files collapse to a count on the terminal and never in verify.toml
         - a run with nothing carried writes a verify.toml byte-identical to before
         - CarriedPast yields one NOTE naming every path; it adds no FLAG or BLOCKING
         - `dross verify rescore` on a record with carried rows leaves both lists and the NOTE as they were

## Wave 5

  t-14 Plan which files to re-measure   (depends t-5, t-10)
       files:    internal/verify/reverify.go (new), internal/verify/reverify_test.go (new)
       covers:   c-1, c-4
       depends:  t-5, t-10
       owns:     carrying a file whose result no longer answers for it
       desc:     Pure `PlanReverify(baseline, scope, legs, current tree, settings, TreeReader, full)` → per leg Measure/Carry, skips to carry, reasons, CarriedPast. Each file is diffed from ITS OWN recorded tree, one diff per distinct tree. A file is carried only when its blob is unchanged, its package's or leg's test change does not reach it, the settings digest matches, and its recorded ranges cover the current hunks. Non-mutable scope files (_test.go, docs) are never counted as either.
       contracts:
         - same tree as recorded → nothing to measure, everything carried, for pass, fail, partial and pending verdicts alike
         - a.go edited, b.go not → Measure={a.go}; a brand-new in-scope file → measured
         - added-only test: the package's files with survived > 0 (NOT COVERED included) are measured, the fully killed ones carried; edited test: all of them
         - two carried files with different trees T1 and T2: a test added between T1 and T2 re-measures only the one from T1
         - f measured at T1, edited at T2, reverted at T3 → carried from T1
         - T1 is unreadable for one file → only that file is measured, reason names the tree; unreadable for all → "measuring every in-scope file" with that reason
         - `--full` measures everything and gives "--full" as the reason even when a baseline exists
         - a digest mismatch or go.mod change forces the Go leg only
         - `--base` moved so a ranged .ts now has hunks outside its recorded ranges → re-measured; hunks inside them, or a whole-file record → carried
         - a file skipped last time as "excluded by stryker config", unchanged, carries its skip, so a leg of only such files launches nothing
         - a deleted in-scope file is in neither set
         - Stryker.NET: one changed .cs puts the whole leg in Measure, because that tool mutates the whole project whatever it is given

  t-15 Merge carried results into a run   (depends t-10)
       files:    internal/verify/merge.go (new), internal/verify/merge_test.go (new)
       covers:   c-1, c-3
       depends:  t-10
       owns:     double counting, lost survivors, and provenance rewritten on every repeat
       desc:     Pure `MergeCarried(fresh, baseline, carry set, scope)`. Exactly one source per file: fresh rows and survivors outside the measured set are dropped, carried ones keep tree, commit and measured_at. Aggregates and score are recomputed from the table. Ranges, whole-file reasons, skips and (for a leg not run) out-of-scope rows come along; Origin is re-tagged against today's hunks; MeasuredOn covers both sources.
       contracts:
         - merging partial results equals a full run's Tests (counts, score, survivors, ranges) for the same per-file outcomes; compared field by field
         - the fresh report also holds rows for a carried file → that file is counted once, from the carried side
         - merging the same baseline three times leaves every carried tree, commit and time unchanged
         - a leg that was not launched appears with carried rows only, named on the host that measured it and not on today's grant
         - a fresh leg that failed is not merged: it keeps its Error, has no Mutation, and the carry set stays in LastMeasured
         - a carried survivor whose line is now outside the phase's hunks turns from in-hunk to inherited
         - a file both measured and unmeasured (asked for, not vouched) is not backfilled from its old result

  t-16 Keep last measurements through runs that measured nothing   (depends t-9, t-10)
       files:    internal/cmd/verify.go, internal/cmd/verify_retain_test.go (new)
       covers:   c-9
       depends:  t-9, t-10
       owns:     --skip-mutation or a crashed leg overwriting the only copy of hours of results
       desc:     verify reads the baseline before any run and passes it to finishVerify, which calls Retain before the first save. The summary says when last measured results are being kept for a leg that has none of its own. mutation_status, score and findings ignore LastMeasured.
       contracts:
         - verify, then `--skip-mutation`: tests.json still yields the first run's rows and survivors, while mutation_status is "skipped" and the score is 0/0
         - verify, then a leg that errors: same, and `finalize` still refuses a pass over the failed leg
         - `--no-wait` on a busy host and a cancelled detached run leave tests.json and verify.toml byte-identical
         - LastMeasured survivors appear in no finding, no [[survivor]] record and no unclassified count
         - a baseline read error is printed and the run goes on; it never aborts a measurement

## Wave 6

  t-17 Carry unchanged files on an attached re-verify   (depends t-1, t-7, t-13, t-14, t-15, t-16)
       files:    internal/cmd/verify_carry.go (new), internal/cmd/verify.go, internal/cmd/verify_eta.go, internal/cmd/verify_carry_test.go (new)
       companions: cmd/dross/testdata/cli_tree.txt (--full), internal/cmd/verify_scoping_test.go and internal/cmd/verify_eta_skip_test.go where a test runs verify twice
       covers:   c-1, c-4, c-6, c-9
       depends:  t-1, t-7, t-13, t-14, t-15, t-16
       owns:     the plan and the run disagreeing about the tree; a tool launched for nothing
       desc:     Adds `--full`. Order: capture tree → plan against that capture → print the block ("will re-measure N, carry M" per leg, reason for a full run, then sites and ETA over N only) → RunScoped on the Measure set → merge → finishVerify. Nothing to measure launches no adapter, opens no run log, takes no host lock and records no timing, and still rewrites both files against the captured tree. `--skip-mutation` plans and prints the same block through its preview adapters. `--reuse-report` forces the Stryker leg full. --detach still dispatches everything until t-19.
       contracts:
         - verify twice with no edit: the adapter's Run is never called the second time, verify.toml's measured_tree is the current tree, counts are equal, and `verify rescore` afterwards reads it as fresh
         - edit a docs file only: no launch, the doc is named as not re-measured, and ship's freshness check passes
         - edit one of three files: the adapter receives exactly that one, and the summary's counts cover three
         - fix-then-re-verify: a new test in pkg re-measures only pkg's file holding the survivor
         - a tests.json rewritten by hand with another generated_at → every file dispatched and the reason printed
         - `--full` after a clean run dispatches every in-scope file
         - a re-measure whose leg fails, then a re-verify: the same changed file is measured again and the others still carry their first tree
         - the block's counts match what the adapter received, for a normal run and for `--skip-mutation`; with an unreachable host the skip run still prints them
         - a file edited between the capture and the launch is re-measured by the next re-verify
         - `--reuse-report` with one changed .ts hands Stryker every in-scope .ts

  t-18 Store each detached run's plan   (depends t-14)
       files:    internal/verify/runplan.go (new), internal/gatestate/runplan.go (new), internal/gatestate/runplan_test.go (new), internal/localstore/store.go, internal/secretscan/writers.go
       companions: internal/cmd/testdata/pathfence_scan/not_paths.txt, internal/pathfence/fields.go, internal/pathfence/fields_test.go, internal/localstore/detached_test.go
       covers:   c-5
       depends:  t-14
       owns:     a missing, torn, foreign or tracked plan file being merged as "nothing was carried"
       desc:     RunPlan = run id, phase, tree, scope, gone files, Measure set, carried baseline, skips, settings, CarriedPast. Saved atomically as .dross/gate/plan/<run-id>.json (already ignored and tamper-guarded with the gate dir). `DetachedRun.Planned` (bool) says a run has one, so a lost file differs from a run dispatched by an older dross.
       contracts:
         - save then load is deep-equal, carried survivors and trees included
         - truncated JSON, a run id or phase that does not match its name, and a git-tracked file are three named errors, never an empty plan
         - a run id of `../x` or `.x` is refused before any write
         - an existing local.toml without `planned` loads as unplanned; an unplanned record writes no new key
         - removing an absent plan is not an error

## Wave 7

  t-19 Dispatch and collect through the stored plan   (depends t-8, t-17, t-18)
       files:    internal/cmd/verify.go, internal/cmd/verify_carry.go, internal/cmd/verify_replace.go, internal/cmd/verify_detach_carry_test.go (new)
       companions: cmd/dross/testdata/cli_tree.txt (results --base wording), internal/cmd/verify_detach_test.go, internal/cmd/verify_results_test.go
       covers:   c-1, c-5, c-6, c-9
       depends:  t-8, t-17, t-18
       owns:     a collected run merged with whatever the repo looks like at collect time
       desc:     --detach plans on one captured tree and passes that same capture to the dispatch. The plan is written before the host is asked for anything and dropped on abandon, cancel, replace and collect. Nothing to measure writes the record locally, with no host needed and no record in local.toml. Collect of a planned run takes scope, files, gone and carried results from the plan only; `results --base` applies to unplanned runs and is refused on a planned one if it differs. Unplanned runs keep today's path.
       contracts:
         - attached and detached re-verify from one starting state give equal tests.json apart from times and host
         - between dispatch and collect: edit a carried file, commit a new in-scope file, and run an attached verify that rewrites tests.json → the collected record is the same as with none of them
         - only the changed file's package is in the spawned script, and its argv excludes the carried siblings
         - unchanged tree with --detach: no probe, push or spawn call, both files rewritten, exit 0, with no granted host configured
         - an existing in-flight run still refuses a new dispatch that has files to measure
         - the plan file deleted before collect → refused with the run id and the way out, nothing written, and `--detach` can replace the run
         - spawn fails, cancel, and replace each leave no plan file behind; a failed collect keeps it, so collecting again works
         - cancel leaves tests.json untouched, and the next re-verify carries from it
         - `--detach --full` dispatches every in-scope file and stores an empty carry set
         - a run dispatched before this phase is collected as a full one

## Wave 8

  t-20 Describe re-verify in prompts and README   (depends t-17, t-19)
       files:    assets/prompts/verify.md, assets/prompts/_verify.detached.md, assets/prompts/_verify.mutation-error.md, README.md, internal/cmd/verify_prompt_test.go
       companions: internal/cmd/prompt_expand_test.go if a size or partial pin moves
       covers:   c-3, c-6
       depends:  t-17, t-19
       owns:     an agent told that --skip-mutation "discards what the other legs measured", or that a carried score is a fresh one
       desc:     verify.md: a re-run measures only what changed, `--full`, how to read carried files and CarriedPast, survivors in untouched siblings are the drain's. mutation-error: skip no longer discards results. detached: the carry set is fixed at dispatch, and --base is not repeated at collect. Read prompts through the expandedPrompt helper only.
       contracts:
         - TestVerifyPromptDescribesCarry fails if verify.md names neither `--full` nor carried files
         - the mutation-error partial no longer contains "discards what the other legs measured"
         - README's verify rows name `--full` and no longer say the collect rebuilds its scope

## Coverage

| criterion | tasks |
| --- | --- |
| c-1 | t-2, t-5, t-14, t-15, t-17, t-19 |
| c-2 | t-3, t-4, t-7 |
| c-3 | t-6, t-9, t-13, t-15, t-20 |
| c-4 | t-1, t-5, t-6, t-9, t-10, t-14, t-17 |
| c-5 | t-1, t-8, t-18, t-19 |
| c-6 | t-7, t-17, t-19, t-20 |
| c-7 | t-12 (carries the absorbed deferred item 13472582a31b3b6e) |
| c-8 | t-4, t-11, t-12 |
| c-9 | t-10, t-16, t-17, t-19 |

9/9 covered.

## Judgment calls

- Diff each file from its own recorded tree; rejected diffing from the last run's tree. Skipped, failed and repeated partial runs then need no special case, and a test added in one run and edited in the next is judged correctly.
- Adapters vouch for measured files (`Report.Measured`); rejected "no rows means zero mutants". gremlins writes no report both when a file has no sites and when something went wrong, and a carry would keep the mistake for good.
- Scoped gremlins reports get their own `.scoped` file name; rejected reusing today's name. `drain --report` reads those files as whole-package evidence, and collect has to tell an old-binary dispatch from a new one.
- `FileScoped` defaults off and is set in `Configured` only; rejected setting it in `Tuning.Gremlins`. The drain shares that constructor and hands Run file names that do not exist, so narrowing would measure nothing.
- In file-scoped mode an all-NOT-COVERED report counts as survivors; rejected keeping the blind-spot skip. The cost is that a package with no tests now blocks its phase, where it used to pass with a stderr line.
- Failed and skipped runs keep old results in a separate `last_measured` block; rejected leaving them in the leg. Nothing that scores or gates reads the block, so a failed leg cannot borrow an old score.
- The run plan is a JSON file under .dross/gate, with a flag in local.toml; rejected embedding it in local.toml (hundreds of rows in a trust store) and rebuilding it at collect (the failure c-5 forbids).
- A missing plan refuses the collect; rejected falling back to measured files only, which would write a smaller record that looks complete.
- Added imports and functions are "added only"; init, TestMain, new package-level vars, types and consts are "edited". Rejected reading "adds new functions" to include init and TestMain, since those change how existing tests run.
- Hunks are compared with recorded ranges to validate a Stryker carry; rejected re-resolving constructs, which starts node before dross knows whether anything needs measuring.
- Adapters are still resolved before planning, so a granted host that answers with a failure aborts even when nothing needs measuring. Rejected a second host-free resolution; an unreachable host already falls back to local.
- Tasks in one wave that share internal/cmd/verify.go (t-6/t-7/t-8, then t-9/t-13) are logically independent but must be executed one after another; rejected adding fake dependencies.
- t-12 merges the c-7 pin with the stale-list change: same file, and alone it is a ten-minute task.

## Spec conflicts

1. **full_triggers, project.toml [mutation]**: the measured tree leaves out `.dross` (internal/treefp/treefp.go, `measuredExempt = {".dross", "ARCHITECTURE.md"}`), so a tree diff never shows this edit. Implementable only by recording a settings digest in tests.json (t-9), an added field the locked per_file_record does not list.
2. **c-8 vs per_file_record**: "carried from before it was found" needs an order in time. The locked row has counts and a tree, and tree ids have no order; `survivorDisposed` compares generated_at (internal/boardsync/disposition.go:77), which a re-verify refreshes. The plan adds `measured_at` per file. The record shape is one-way, so this addition and `commit` need confirming.
3. **per_file_record, "carrying also works from another clone"**: not true as it stands. The fingerprint is an unreferenced tree object without .dross, so it is never pushed, and gc prunes it locally (treefp.go package doc). It holds only when the run measured committed work and the commit is in the clone; t-1 rebuilds it then, and otherwise c-4's full run applies.
4. **c-1 for C#**: `StrykerNet.run` never passes its files to the tool (internal/mutation/stryker_net.go, args are `dotnet stryker --reporter json --output`), so it cannot mutate only the changed files. The plan re-measures the whole leg when any .cs file needs it. Adding `--mutate` globs would meet c-1 literally, but a glob that matches nothing looks like zero mutants. Nothing in this repo runs Stryker.NET to prove it.
5. **c-2 and a project's own gremlins exclusions**: gremlins v0.6.0 can only exclude (cmd/unleash.go:216), and a flag overrides the config's `exclude-files`. Where a project sets that key, t-3 keeps whole-package runs and says so, which misses c-2 for those projects. dross has no YAML dependency to merge the lists.
6. **go_test_change wording**: added types, consts and vars are neither "only adds new functions" nor "edited or removed". The plan treats them as edited. Its rationale ("a new test can only kill more mutants") also fails for a new init or TestMain, which the plan treats the same way.
7. **stryker_test_change for C#**: dross has no C# test-file rule; `isStrykerTestFile` knows only JS/TS names (internal/mutation/stryker_testfiles.go). The plan adds a name rule (`*Test.cs`, `*Tests.cs`, or a path segment ending in `Test`, `Tests`, `.Test` or `.Tests`) to t-5. A C# test outside it would be carried past and only named.
