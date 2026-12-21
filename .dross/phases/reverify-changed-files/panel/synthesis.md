# Synthesis: reverify-changed-files

## Scores

| Dimension | risk (20 tasks) | mvp (8 tasks) | verification (23 tasks) |
| --- | --- | --- | --- |
| Criteria coverage | 9/9. Only draft that protects `drain --report` from narrowed reports and files "exit 0, no report" honestly. Says nothing about what `--detach` does with a changed non-Go file. | 9/9. Only draft that closes the mixed-language detach hole. Leaves survivor keys resolved from the work tree at collect, which breaks c-5's "same record" after an edit. | 9/9. Most complete on guard files. Only draft that avoids the coverage run and the host probe when nothing changed. |
| Test-contract specificity | Best. One named failure per task, adversarial inputs. | Good, denser, a few contracts bundle three checks. | Best for ready-made cases ("reading only X fails"). |
| Granularity | Too fine for this owner: 20 gates and 20 reviews. | Right count, but t-4 and t-7 hold too much, and t-1 is 8 files. | Too fine: `--full` alone, a fixture alone, a timing filter alone. |
| Wave correctness | Three tasks in wave 3 and two in wave 4 edit `internal/cmd/verify.go`; the draft says so itself. | Clean on files. t-1 turns narrowing on before stale judging is fixed. | Best ordering (stale judging before narrowing), but two waves share a file: t-14 and t-16 both edit `mutationcfg.go`, t-19 and t-20 both edit `internal/cmd/verify.go`. |

Skeleton: **mvp**. Its shape (one row per file carrying its own tree, carried results as an ordinary `verify.Tests` value, the dispatch snapshot living in the run record) needs the fewest parts. Ordering and companion files come from verification, most of the hard contracts from risk.

## Merged plan

Phase reverify-changed-files: **11 tasks across 7 waves**

Why 11 and not 8: mvp's t-4 (plan and merge and triggers) is split in two, its t-1 is split so narrowing goes live only after stale judging is fixed, and c-5 needs the tree-backed survivor identity task mvp rejected. Everything else from the 20 and 23 is folded in. "guard" files are golden or ledger files and do not count toward size.

```
Wave 1
  t-1  Read old trees, classify Go test edits                      [mvp + risk + verification]
       files:    internal/treefp/history.go (new), internal/treefp/history_test.go (new),
                 internal/verify/gotestdiff.go (new), internal/verify/gotestdiff_test.go (new)
       covers:   c-1, c-4, c-5
       depends:  none
       desc:     treefp: Changed(dir,a,b) gives path + added/modified/deleted, relative to the dross root, no rename
                 pairing; Blob(dir,tree,path); Ensure(dir,tree,commit) proves a tree is readable or rebuilds it from the
                 commit minus measuredExempt and accepts only an identical id. verify: pure GoTestChange(old,new) returns
                 AddedOnly or Edited.
       contract:
         - an added, an edited and a deleted path come back with three different statuses; a rename is one delete plus one add
         - with the dross root in a subdirectory of the repo, an edit to sub/a.go comes back as a.go; Diff's repo-top path fails
         - Ensure is true after the loose tree is deleted but the matching clean commit exists, and in a fresh clone of it;
           false when the run measured uncommitted edits, never the near-match tree
         - `--upload-pack=x`, `HEAD` and a 39-char hex are refused with no git call made
         - Blob tells "absent in that tree" from "git failed"; the real index is byte-identical after a rebuild
         - appending or inserting `func TestNew`, with or without a new named import, is AddedOnly
         - one changed character in an existing test, helper, table, const or `//go:build` line is Edited; so is a removed or
           renamed test and a deleted file
         - an added init, TestMain, method, package var, type, const, blank or dot import is Edited (one subtest each)
         - a new file of plain functions is AddedOnly; a file that does not parse, on either side, is Edited

  t-2  Add file-scoped gremlins mode, off                          [risk + verification + mvp]
       files:    internal/mutation/gremlins_scope.go (new), internal/mutation/gremlins.go, internal/mutation/adapter.go,
                 internal/mutation/gremlins_scope_test.go (new)
                 guard: internal/mutation/testdata/sitecount/edges-scoped.gremlins.json (new, recorded from gremlins v0.6.0),
                 internal/mutation/gremlins_test.go
       covers:   c-2, c-8
       depends:  none
       desc:     New Gremlins.FileScoped, default off. On: packages come only from mutable files (.go, not _test.go, not in a
                 go-ignored dir), and each step gets one anchored, quoted --exclude-files regex naming every sibling .go file
                 plus every subdirectory. Reports use the stem <pkg>.scoped. An all-NOT-COVERED package is merged, not
                 skipped. Report.NotMeasured (json "-") lists handed files the run cannot vouch for. CountFileSites(root, files).
       contract:
         - scope a.go beside ab.go, a_go.go, a.go.go, x+(1).go and sub/a.go: the pattern matches every name but a.go;
           a dropped anchor or missing quoting fails
         - Run and DetachSteps build the same argv; with the flag off argv and the coverage skip are exactly today's
         - the pattern survives detachSequence's sh quoting and the attached remote launcher byte for byte
         - a scope of only x_test.go or testdata/x.go yields no step and spawns nothing
         - a file whose mutants are all NOT COVERED keeps them as survivors when scoped; today's skip returns an empty clean report
         - exit 0 with no report: a file with 0 predicted sites is measured, one with 5 is NotMeasured. No exit file, or an
           unreadable report: that package's files are NotMeasured and no other package's
         - the recorded real report for edges.go alone names no gen.go, tagged.go or sub/ row and matches CountFileSites;
           changing the pattern builder's output for that fixture fails until it is re-recorded
       note:     record the fixture by running gremlins once with --output in a scratch path, then Write the JSON.

Wave 2 (depends t-2)
  t-3  Record per-file results on every leg                        [verification + risk + mvp]
       files:    internal/verify/filerecord.go (new), internal/verify/verify.go, internal/cmd/verify.go,
                 internal/verify/filerecord_test.go (new), internal/cmd/verify_filerecord_test.go (new)
                 guard: internal/cmd/testdata/pathfence_scan/not_paths.txt, internal/toolfence/fields.go if its walker asks
       covers:   c-3, c-4, c-8
       depends:  t-2
       desc:     LanguageRun.file_results: path -> five counts, tree, commit, measured_at, carried; a per-tool [mutation]
                 settings fingerprint on the leg; Tests.last_measured (legs), declared here and filled by t-9; a tree on
                 skips the tool itself reported. One leg builder serves RunScoped and collect. Readers: MeasuredFiles(t) and
                 PriorResults(t) (newest row per file from the legs and last_measured).
       contract:
         - rows sum to the leg's five aggregates, for a report keyed ./a.go too, and the key written is a.go
         - a measured file with no mutants has an all-zero row; a NotMeasured, out-of-scope or failed-leg file has none
         - an in-scope file the tool left unmeasured raises a FLAG naming it, also when it was the only file
         - a file edited while the leg runs is stamped with the pre-run tree; a collected row has the dispatch tree and
           dispatch time, and no settings fingerprint until the dispatch records one (t-10)
         - --reuse-report rows carry no tree; the Go leg's rows in the same run do
         - changing gremlins timeout_coefficient moves only the gremlins fingerprint, stryker workdir only stryker's
         - a tests.json from before this phase loads and re-saves with none of the new keys
         - MeasuredFiles gives row keys, or Files for an older leg that did not fail, or nothing for a failed leg

Wave 3 (depends t-1, t-3)
  t-4  Judge survivors only on measured files                      [mvp + risk + verification]
       files:    internal/survivor/stale.go, internal/cmd/survivor.go, internal/boardsync/disposition.go,
                 internal/survivor/stale_test.go, internal/cmd/survivor_stale_test.go, internal/boardsync/disposition_test.go
       covers:   c-7, c-8 (absorbs 13472582a31b3b6e)
       depends:  t-3
       desc:     "No longer reported" needs the key unobserved and the file measured by some recorded run, last_measured
                 included. survivorDisposed compares the destination's row time for the file with the source's row time, and
                 falls back to generated_at for legs with no rows.
       contract:
         - package survivor: IsStructural is true for file-gone, true for text-gone, false for not-reported; StructuralOrphans
           returns the first two only. Negating either == at stale.go:50 fails
         - an acceptance in a.go is not listed when the only recorded run measured b.go, when the only leg failed, or after
           --skip-mutation alone; add a measured a.go row without the key and it is listed
         - a key present only in last_measured or out_of_scope counts as observed
         - destination re-verified after the find, with the file carried from before it: not disposed. Re-measured after it
           with the key gone: disposed. Equal times: not disposed
         - file in the leg's files with no row, or the leg failed: not disposed
         - source phase re-verified later with the file carried: the destination's real kill still counts
         - existing TestStaleFindsAnOrphanedAcceptance, TestOutOfScopeSurvivorsCountAsObserved and
           TestDisposedSurvivorByDestinationRun pass unedited

  t-5  Merge carried results and show them                         [risk + verification + mvp]
       files:    internal/verify/merge.go (new), internal/verify/verify.go, internal/verify/legsummary.go,
                 internal/verify/merge_test.go (new), internal/verify/carriedsummary_test.go (new)
                 guard: internal/pathfence/fields.go, internal/pathfence/fields_test.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       covers:   c-1, c-3, c-9
       depends:  t-3
       desc:     Pure MergeCarried(fresh, prior, files to carry, scope): one source per file, totals recomputed from rows,
                 survivors, ranges, whole-file reasons and tool skips brought along, origin re-tagged. KeepLastMeasured keeps
                 every in-scope prior row that ended neither fresh nor carried. LegSummary gains measured and carried
                 ("file — tree"); LegLines prints both; Tests.not_remeasured becomes one NOTE. Nothing is carried at this commit.
       contract:
         - fresh a.go (3 killed, 1 survived) plus carried b.go (5, 2): killed 8, survived 3, score 8/11, and verify.toml says
           the same; equal field by field to one full run with those outcomes
         - a fresh report that also holds rows for carried b.go counts b.go once, from the carried side
         - merging three times leaves b.go's tree, commit and measured_at unchanged
         - a carried survivor whose line left the diff becomes inherited
         - a leg that was not launched appears with its rows and the host that measured it; two hosts are both named
         - a failed fresh leg keeps its Error and no counts, and the prior rows land in last_measured; skip, then skip again
           still yields the first run's rows. A file no longer in scope is kept in neither
         - last_measured adds no finding, survivor record, count or status
         - NotCoveredPackages omits a package whose NOT COVERED survivors are all carried, and their placement survives
         - swapping the measured and carried lists, or printing the run's tree for both, fails; a run that carried nothing
           writes the same verify.toml as before
         - rescore of a merged record leaves both lists and the NOTE as they were

  t-6  Resolve survivors against the measured tree                 [risk + verification; mvp rejected it]
       files:    internal/cmd/verify_source.go (new), internal/cmd/verify.go, internal/mutation/inapplicable.go,
                 internal/mutation/gremlins.go, internal/cmd/verify_source_test.go (new)
                 guard: internal/mutation/inapplicable_test.go
       covers:   c-5
       depends:  t-1, t-3
       desc:     finishVerify identifies survivors with survivor.ResolveSource over treefp.Blob of t.MeasuredTree, on both
                 paths; collect's inapplicable filter reads the same source. No readable tree: the work tree, and it says so.
       contract:
         - insert ten lines above a survivor between dispatch and collect: the key equals one taken before the edit, and an
           acceptance recorded for the line now at that number does not silence it
         - an ARITHMETIC_BASE survivor whose line becomes a const line after dispatch is not dropped
         - deleting the file after dispatch does not leave the survivor without an identity
         - a run with no measured tree collects as today

  t-7  Plan what to re-measure and carry                           [mvp + risk + verification]
       files:    internal/verify/carry.go (new), internal/verify/carry_test.go (new),
                 internal/mutation/inputs.go (new), internal/mutation/inputs_test.go (new)
       covers:   c-1, c-4, c-9
       depends:  t-1, t-3
       desc:     mutation.ClassifyInput(tool, path): full trigger, test, testdata of a package, source or other, reusing
                 isStrykerTestFile, nodeLockfiles and gremlinsConfigNames. verify.PlanCarry, pure over an injected tree
                 reader: per leg the files to measure with why, the files to carry, the paths not re-measured. Each file is
                 compared from its own row's tree.
       contract:
         - same tree: nothing to measure, for pass, fail, partial and pending verdicts alike. a.go edited: [a.go] only.
           A new in-scope file is measured
         - one distinct reason each for: no earlier run, generated_at mismatch, measured_tree mismatch, no recorded tree,
           malformed tree id (git never asked), tree gone, no per-file rows, settings changed, a named trigger, --full
         - two rows at T0 and T1 with an edit between them: only the T0 file is measured. Only T0's tree gone: only its files
           are, with the reason
         - AddedOnly test: that package's files with survivors, NOT COVERED included; Edited test or testdata change: all of
           that package's files; internal/ab and internal/a/sub are untouched by a change in internal/a. The worst change wins
         - a new foo.spec.ts: the leg's files with survivors; a changed or deleted one: the whole leg
         - go.mod, go.sum, go.work and .gremlins.* force Go only; package.json, each lockfile and stryker config at any depth
           force Stryker only; internal/x/testdata/ts/package.json is testdata of internal/x and forces neither
         - a ranged Stryker file whose hunks now fall outside its recorded ranges is measured; inside them it is carried
         - x_test.go, testdata, deleted files and static exclusions are never files to measure; a file Stryker's config
           excluded carries its skip while unchanged, so it does not relaunch the tool
         - docs/a.md and an out-of-scope z.go are listed once each as not re-measured
         - a stryker-net leg is all or nothing: any .cs, .csproj or stryker-config.json change measures all of it
         - an earlier run that was skipped or failed plans from last_measured

Wave 4 (depends t-2, t-3, t-4)
  t-8  Turn on file scoping and its counts                         [verification ordering + risk + mvp]
       files:    internal/mutationcfg/mutationcfg.go, internal/cmd/verify_eta.go, internal/cmd/verify.go,
                 internal/localstore/store.go, internal/cmd/survivor_drain.go, internal/cmd/verify_scoped_test.go (new)
                 guard: internal/mutationcfg/mutationcfg_test.go, internal/cmd/verify_eta_test.go,
                 internal/cmd/verify_eta_skip_test.go, internal/cmd/survivor_drain_test.go
       covers:   c-2, c-6
       depends:  t-2, t-3, t-4
       desc:     Configured turns FileScoped on; Tuning.Gremlins (the drain's) does not. A project gremlins config that sets
                 exclude-files keeps whole-package runs and prints why. Sites and ETA count the leg's files. DetachedRun
                 records file_scoped so collect looks for the right report names. `drain --report` refuses a .scoped.json.
       contract:
         - a first attached verify and a first --detach of a.go beside b.go exclude b.go; b.go's survivor is in neither the
           findings nor out_of_scope
         - Configured has the flag on and Tuning.Gremlins off; flipping either fails. A drain argv has no --exclude-files
         - the printed sites and ETA are a.go's alone, on attached, --detach and --skip-mutation; a subpackage's sites are not
           counted under its parent
         - a record without file_scoped is collected from internal_cmd.json, one with it from internal_cmd.scoped.json, also
           after the package directory was deleted locally
         - `drain --report …/internal_cmd.scoped.json` is refused as partial instead of printing 0 unclassified
         - a .gremlins.yaml with exclude-files: whole-package argv, one printed line

Wave 5 (depends t-5, t-7, t-8)
  t-9  Re-verify only changed files, attached                      [mvp + risk + verification]
       files:    internal/cmd/verify_carry.go (new), internal/cmd/verify.go, internal/cmd/verify_eta.go,
                 internal/cmd/verify_carry_test.go (new), internal/cmd/verify_eta_stryker_test.go
                 guard: cmd/dross/testdata/cli_tree.txt, internal/cmd/verify_scoping_test.go (flag allowlist),
                 internal/cmd/verify_eta_skip_test.go, internal/cmd/verify_timing_test.go
       covers:   c-1, c-3, c-4, c-6, c-9
       depends:  t-5, t-7, t-8
       desc:     Adds --full. Capture the tree, plan against that capture before any host is probed, print "re-measuring N,
                 carrying M" with any reason, then sites and ETA over N; run, merge, keep last_measured, write. Nothing to
                 measure: no adapter, host probe, log or coverage run, and both files are rewritten. --skip-mutation prints
                 the same block. --reuse-report makes the Stryker leg full. A partial Stryker leg states no ETA and records no
                 time. --detach still dispatches every file until t-10.
       contract:
         - verify twice with no edit: zero adapter calls, zero coverage runs, a host selector that errors does not fail it;
           generated_at and measured_tree are new, counts equal, ship's freshness check passes
         - edit b.go, verify: the adapter gets [b.go] and a.go keeps the first run's tree; same after pass, partial, fail and
           pending. Three partial runs in a row: a.go's tree is still the first one
         - docs-only edit: nothing launched, the doc is named as not re-measured
         - a new test in pkg re-measures only pkg's file holding the survivor
         - verify, --skip-mutation, edit b.go, verify: only b.go is measured. Same with a failed leg in between, and after a
           partial leg that failed
         - the N/M block comes before the first Run, matches what the adapter received, and --skip-mutation prints the same
         - --full measures both files and prints why; a hand-changed generated_at does too; --full with --reuse-report is
           refused before anything is built
         - timeout_coefficient changed: both files measured although the tree did not move
         - 1 of 10 .ts files with a recorded 20m median: prints no ETA, not 20m, and stores no sample; 10 of 10 does both
         - --no-wait on a held host leaves both files byte-identical; an unreadable prior tests.json warns and the run goes on

Wave 6 (depends t-6, t-9)
  t-10 Dispatch and collect only changed files                     [mvp + risk + verification]
       files:    internal/cmd/verify.go, internal/cmd/verify_carry.go, internal/localstore/store.go,
                 internal/cmd/verify_carry_detach_test.go (new), internal/localstore/detached_test.go
                 guard: internal/cmd/testdata/pathfence_scan/not_paths.txt, cmd/dross/testdata/cli_tree.txt (results --base
                 wording), internal/cmd/verify_detach_test.go, internal/cmd/verify_detach_tree_test.go,
                 internal/cmd/verify_results_test.go
       covers:   c-1, c-4, c-5, c-6, c-9
       depends:  t-6, t-9
       desc:     --detach uses the same plan and the same captured tree. DetachedRun keeps the plan as one JSON string: scope,
                 files dispatched, gone files, prior results, carry list, settings. Collect takes all of it from there and
                 calls MergeCarried; a record without it is collected as today. Nothing to measure writes the record locally.
                 A changed non-Go file refuses the dispatch by name; unchanged non-Go files are carried.
       contract:
         - the same edit and reports through attached and through detach + results give equal tests.json and verify.toml apart
           from times, host and run id
         - between dispatch and collect: edit carried b.go, commit a new in-scope c.go, run an attached verify, delete
           tests.json. Each alone and all together give the same collected record
         - argv and printed sites cover a.go only; a dispatched package deleted locally is still collected
         - nothing changed: no probe, push or spawn, no granted host needed, no record in local.toml, exit 0, files rewritten
         - --detach --full dispatches every in-scope file and carries nothing
         - cancel and a failed collect (exit 12) leave tests.json byte-identical, and the next verify carries from it
         - a corrupt plan refuses the collect with nothing written and the run kept; a record with no plan collects as before;
           a path in it that climbs out of the repo is refused before any file is touched
         - `results --base` on a planned run is refused when it differs from the dispatched base
         - Go/TS phase: edited .ts refused, naming the Stryker leg; unchanged .ts collected with its rows carried

Wave 7 (depends t-10)
  t-11 Describe re-verify in prompts and README                    [all three]
       files:    assets/prompts/verify.md, assets/prompts/_verify.detached.md, assets/prompts/_verify.mutation-error.md,
                 README.md, internal/cmd/verify_prompt_test.go
                 guard: internal/cmd/prompt_expand_test.go if a partial pin moves
       covers:   c-2, c-3, c-4, c-9
       depends:  t-10
       desc:     Re-runs carry by default, --full, how to read measured / carried / not re-measured, neighbours come only from
                 `survivor drain`, the carry set is fixed at dispatch. verify.md has 14 bytes left under its cap, so its edit
                 must be size-neutral and detail goes to the partials.
       contract:
         - fails if verify.md names neither --full nor carried files, or drops the rule that a carried survivor still needs a
           disposition
         - fails if _verify.mutation-error.md still says skipping "discards what the other legs measured"
         - fails if _verify.detached.md does not say an edit before collect changes nothing in the merge
         - fails if README's `dross verify <phase>` row lacks --full
```

Checks done: every existing path above is on disk and every other one is marked (new). No file appears twice inside a wave; wave 3 is the only wave holding more than two tasks, and its four file sets are disjoint. Every `depends` points to a lower wave.

## Coverage

| Criterion | Tasks |
| --- | --- |
| c-1 | t-1, t-5, t-7, t-9, t-10 |
| c-2 | t-2, t-8, t-11 |
| c-3 | t-3, t-5, t-9, t-11 |
| c-4 | t-1, t-3, t-7, t-9, t-10, t-11 |
| c-5 | t-1, t-6, t-10 |
| c-6 | t-8, t-9, t-10 |
| c-7 | t-4 |
| c-8 | t-2, t-3, t-4 |
| c-9 | t-5, t-7, t-9, t-10, t-11 |

## Disagreements

1. **What `--detach` does when a non-Go file needs measuring.**
   - mvp: refuse the dispatch and name the leg. verification: dispatch the Go half, list the other files as skipped, let the next attached run measure them. risk: does not mention it.
   - Today the Stryker files vanish from a collected record without a word: collect builds one Go leg and adds nothing to `skipped` (internal/cmd/verify.go:1045-1078).
   - Default: refuse (t-10). Unchanged non-Go files are carried.
   - Why it matters: refusing means a Go + TypeScript phase cannot use `--detach` for its first verify, which works today with a partial answer. Skipping keeps it working, but the files show up only as NOTEs, so the phase could pass with them unmeasured.

2. **How much may change in a Go test file and still count as "only adds tests".**
   - risk and mvp: new plain functions and imports only; everything else is an edit. verification: also new types, constants, call-free vars, methods on new types, and comment or formatting changes.
   - Default: the strict reading, which is what the locked decision says (t-1).
   - Why it matters: adding a small stub type with a new test is common here. Under the strict reading it re-measures all of the package's in-scope files, which is hours for `internal/cmd`. The wider reading is also sound for types, constants and methods on new types, but it changes a locked decision.

3. **Whether narrowing may go live before stale judging is fixed.**
   - mvp: narrow in the first task. risk and verification: later; verification says explicitly that stale judging comes first.
   - Default: stale judging first (t-4 before t-8).
   - Why it matters: costs one extra task. In mvp's order, a build made between the two commits makes `dross survivor list --stale` call live acceptances in neighbour files gone.

4. **A project whose own gremlins config already excludes files.**
   - risk: keep whole-package runs there and print why. verification: override the project's list and print a note. mvp: override it and accept the limit.
   - Default: risk's (t-8).
   - Why it matters: overriding means files that project excluded on purpose get mutated and can block its phase. Falling back means no speed-up for that project. This repo has no such config.

5. **Whether `dross survivor drain --report` must refuse a narrowed report.**
   - risk only. The other two keep today's report file name and do not mention the drain reading it.
   - Default: refuse, using a separate `.scoped` report name (t-2, t-8).
   - Why it matters: the drain reads any recorded report as the whole package (internal/cmd/survivor_drain.go:396-415). After this phase it is also the only place neighbour survivors show up, so pointing it at the last verify's report would answer "0 unclassified" for files nobody measured. Costs one flag on the run record.

6. **Where a detached run's carried results are kept.**
   - mvp: inside the run's record in `.dross/local.toml`. risk and verification: a separate ignored file under `.dross/gate/`, and risk refuses the collect if that file is missing.
   - Default: inside the record (t-10). Cancel, replace and cleanup then need no new code, and the results cannot be lost separately from the run.
   - Why it matters: `local.toml` grows from under 1 KB to tens of KB while a run is out (the last phase's 131 survivors are about 140 KB as compact JSON, mostly note text that need not be kept). A separate file keeps it small but adds a state where a finished run of several hours cannot be collected.

## Settled quietly

- A file the tool "ran" without writing a report: cross-check the predicted site count (risk) instead of trusting exit 0 (mvp, verification). gremlins also exits 0 without a report when it gets SIGTERM (v0.6.0 cmd/unleash.go, `if cancelled { return nil }`).
- Proof against the real tool: a recorded report (verification), not a live run in the suite (risk), which would run again for every mutant of `internal/mutation`. I ran gremlins by hand: the pattern kept a.go and dropped b.go, k.go and sub/c.go.
- Nothing to measure needs no host on an attached run either (verification); risk would have aborted on a host that answers with a failure.
- Survivor identity reads the measured tree on both paths (verification), not only at collect (risk).
- Stryker hunk check: today's hunks against the recorded ranges (risk), so no raw hunks are stored per row (mvp).
- Results kept after a skip or failure: a `last_measured` block (risk, verification); same idea as mvp's `Retained`.
- `--full` with `--reuse-report` is refused (verification).
- `dross verify scope` is not extended with the new lists (verification only); c-3 does not name it.
- NOT COVERED placement at collect still reads the work tree, as today. It affects the "uncoverable" count only, never the score.

## Spec conflicts

**Needs the user**

1. **c-5 and phases with more than Go.** `--detach` dispatches gremlins only (internal/cmd/verify.go:703-713) and collect writes a Go leg only (1061-1078), so "the same record an attached re-verify would" is impossible when a .ts file changed.
   - Smallest change, add to c-5: "A phase with a changed file that a detached run cannot measure is refused at dispatch, naming it."
   - Same question as disagreement 1.

2. **per_file_record lists too few fields, and its clone claim is too broad.**
   - c-8 needs an order in time, but the locked columns are counts plus a tree. Routed closing compares run times (internal/boardsync/disposition.go:74), and a re-verify refreshes those.
   - full_triggers needs the `[mutation]` settings, but the measured tree leaves out `.dross` (internal/treefp/treefp.go:89), so no tree comparison can show a change there.
   - c-9 needs somewhere to keep results under a run that measured nothing.
   - The measured tree is a loose object that is never pushed, so another clone can rebuild it only when the run measured committed work.
   - Smallest change to the choice: "…plus the tree and commit the file was measured at and when; each leg also keeps a fingerprint of its [mutation] settings, and results a later run did not measure stay in a last_measured block." And to the why: "carrying also works from another clone when the run measured committed work".
   - The decision is one-way and confirmed by hash, so editing it needs a new confirmation.

3. **c-1 for C#.** The Stryker.NET adapter never passes its file list to the tool; its arguments are only `dotnet stryker --reporter json --output` (internal/mutation/stryker_net.go:94-103, 167-171). It always mutates the whole project.
   - Smallest change, add to c-1: "A Stryker.NET leg is re-measured whole or carried whole."

4. **c-2 makes untested packages block.** Today a package whose mutants are all NOT COVERED is dropped with a stderr line (internal/mutation/gremlins.go:362-370 and 665-668). With narrowing, that rule would turn a new untested file into a clean result, so all three drafts remove it for verify runs. A phase that touches a package with no tests then blocks on its survivors, where it used to pass.
   - Smallest change, add to c-2: "An in-scope file whose mutants are all not covered keeps them as survivors."

**Does not need the user unless they disagree**

5. **c-4 says "tree gone" as if there were one tree**, while c-9 gives each carried file its own. The plan reads it per file: only files whose own tree is gone are re-measured, with the reason; if all are gone the run is full. Ruling: confirm in the plan notes.
6. **c-2 and a project's own gremlins exclusions.** The `--exclude-files` flag replaces the config's list. I confirmed it with the installed binary: a config excluding a.go was ignored once the flag was passed. c-2 is missed on purpose for such projects. See disagreement 4.
7. **go_test_change does not say what a new type, constant, var, init or TestMain is.** The plan treats all of them as edits, the safe side. Wording changes only if the user picks the wider reading in disagreement 2.
8. **stryker_test_change has no test-file rule for C#.** It stops mattering once the C# leg is all or nothing.
