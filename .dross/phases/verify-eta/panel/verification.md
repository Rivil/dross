# verify-eta — verification-lens draft

Lens: every task is the smallest change that makes one or more criterion test
contracts satisfiable. The contracts came first (one per criterion, below each
task); file lists are what those tests need to exist and pass.

Grounding facts read from the tree (they shape the contracts):

- `internal/cmd` may NOT import `go/ast` or `encoding/json`
  (`forbiddenInCmd`, internal/cmd/boundary_test.go:49). The site counter therefore
  lives in `internal/mutation`, the JSON store in a new `internal/eta`; cmd only wires.
- `mutationcfg.Configured(skip=true)` returns no adapters and a zero Tuning
  (internal/mutationcfg/mutationcfg.go:218), so `--skip-mutation` knows no host today.
- Gremlins' `mutants_total` EXCLUDES NOT COVERED rows (testdata/ceiling report:
  total 4, killed 4, not_covered 10, 14 rows). c-5's fixture must therefore be
  fully covered, with no switch-case conditions and no const initializers
  (both land NOT COVERED — the attribution ceiling).
- `ParseGremlinsJSON` drops `elapsed_time`/`mutants_total`, and `mergeInto` loses
  per-package identity; per-package timing must be captured in the per-package
  loop of both `Run` and `Collect` (the same place `Unmeasured` is).
- `RunScoped` times nothing; Stryker wall time has no source today.
- `collectDetachedFrom` clears the `[[detached_run]]` record only after
  `finishVerify`, so a board failure / retry re-collects the same RunID — the
  real-world c-9 path.
- No `.gremlins.yaml`, and `buildUnleashArgs` passes no operator flags, so
  "every gremlins-enabled operator" = gremlins v0.6.0 defaults:
  ARITHMETIC_BASE, CONDITIONALS_BOUNDARY, CONDITIONALS_NEGATION,
  INCREMENT_DECREMENT, INVERT_NEGATIVES.

```
Phase verify-eta — 10 tasks across 5 waves

Wave 1
  t-1  Count gremlins mutant sites with go/ast
       files:    internal/mutation/sites.go, internal/mutation/sites_test.go,
                 internal/mutation/testdata/sitecount/sitecount.go,
                 internal/mutation/testdata/sitecount/sitecount_test.go,
                 internal/mutation/testdata/sitecount/gremlins-report.json
       desc:     CountPackageSites(dir) parses a package's non-_test .go files and
                 returns []Site{File, Line, Column, Op} + per-op totals for the five
                 default operators; parse failure returns an error naming the file.
                 Fixture package (fully covered, no switch-case, no const arithmetic)
                 exercises all five; its gremlins report is recorded from a live run.
       covers:   c-5, c-1, c-10
       contract: TestSiteCountMatchesRecordedGremlinsReport — the multiset of
                 (line, column, op) from CountPackageSites(testdata/sitecount) equals the
                 multiset of (line, column, type) rows in the recorded report, and
                 len(sites) == report.mutants_total; dropping the second site a `<`
                 yields (BOUNDARY+NEGATION) fails it even if totals happen to match
       contract: TestSiteCountFixtureIsValidEvidence — the recorded report has
                 mutants_not_covered == 0, mutants_not_viable == 0, rows == mutants_total,
                 and mutator_statistics keys == exactly the five default operators, each > 0;
                 a fixture edit that lets a row go NOT COVERED fails here, not silently in the parity test
       contract: TestSiteCountPerConstruct table — `a+b` 1, `a%b` 1, `a<b` 2, `a>=b` 2,
                 `a==b` 1, `a!=b` 1, `i++` 1, `i--` 1, `-x` 1, and 0 for `x+=1`, `a&&b`,
                 `!x`, `a&b`, `^x`, `break` (disabled-by-default operators never counted)
       contract: TestSiteCountExcludesTestFiles — a dir whose only operator sits in
                 x_test.go counts 0; TestSiteCountZeroSitePackage — a package of only
                 type decls returns 0 sites and nil error (c-10)
       contract: TestSiteCountParseErrorNamesFile — a dir holding `func (` returns a
                 non-nil error whose text names the broken file and no partial count
       precond:  `gremlins --version` reports v0.6.0 (the pinned version) before the
                 report is recorded; `go test -cover ./internal/mutation/testdata/sitecount`
                 reports 100.0% before recording (else mutants_total excludes rows)
       depends:  —

  t-2  Add per-host timing store package
       files:    internal/eta/store.go, internal/eta/store_test.go
       desc:     New package eta: File = "mutation-timing.json"; Load(path) (missing ->
                 empty, corrupt -> error), atomic Save; schema host -> package -> []Sample
                 {RunID, At, Mutants, ElapsedSeconds, Workers} and host -> "<tool>:<dir>" ->
                 []LegSample{RunID, At, WallSeconds}. AddPackage/AddLeg are no-ops when the
                 (host, key, RunID) is already present; per key retains the newest 20.
       covers:   c-3, c-9, c-11
       contract: TestStoreAddPackageTwiceSameRunKeepsOne — AddPackage(h, pkg, run r-1)
                 twice, Save, Load: exactly one sample for pkg; with r-2 added: two (c-9)
       contract: TestStoreDedupSurvivesReload — r-1 saved, store reloaded from disk,
                 r-1 added again: still one sample (dedup is not an in-memory accident)
       contract: TestStoreRoundTripKeepsWorkersAndHost — samples for helicon and local
                 round-trip with Workers/Mutants/ElapsedSeconds intact and do not bleed
                 across hosts
       contract: TestStoreMissingFileIsEmpty (nil error) vs TestStoreCorruptFileErrors —
                 `{"hosts":` truncated returns an error naming the path, never an empty store
       contract: TestStoreLegSamplesKeyedByToolAndDir — a stryker leg for "web" is not
                 returned for "." or for stryker-net:"web"
       contract: TestStoreSaveIsAtomic — a Save whose rename target dir is read-only leaves
                 the previous file byte-identical
       depends:  —

  t-3  Capture per-package gremlins timings
       files:    internal/mutation/gremlins.go, internal/mutation/gremlins_timing_test.go
       desc:     ParseGremlinsTiming(data) -> (rows, elapsed); Run and Collect append a
                 PackageTiming{Package, Mutants, Elapsed} to g.Timings for every package
                 whose report parsed (cleared at start, like Unmeasured). Export
                 ResolvedWorkers(workers, target) — the value buildUnleashArgs passes.
       covers:   c-3
       contract: TestCollectRecordsPerPackageTimings — two package reports on disk with
                 elapsed_time 61.5 and 3.0 and 14/2 rows: g.Timings holds both packages
                 with those exact Elapsed and Mutants; a package with no report has no entry
       contract: TestRunAndCollectAgreeOnTimings — same reports through Run (stubbed
                 gremlinsBuildCmd) and Collect give identical Timings
       contract: TestTimingsClearedBetweenRuns — a second Collect over one package does
                 not keep the first call's other package
       contract: TestResolvedWorkersMatchesArgv — for Workers 0 + Cores 16, and Workers 5,
                 ResolvedWorkers equals the `--workers` value in buildUnleashArgs' argv
       depends:  —

  t-4  Time each mutation leg in RunScoped
       files:    internal/verify/verify.go, internal/verify/legwall_test.go
       desc:     RunScoped measures each adapter's runPlanned call through a nowFn seam and
                 stores it on LanguageRun.Wall (time.Duration, json:"-") for success and
                 failure legs alike; tests.json schema unchanged.
       covers:   c-11
       contract: TestRunScopedStampsLegWall — with nowFn stepping 0s -> 754s across a stub
                 stryker leg, that leg's Wall == 754s; a second (gremlins) leg gets its own
       contract: TestLegWallNotSerialized — Save/Load of the Tests round-trips with no
                 "wall" key in the JSON (tests.json stays byte-compatible)
       depends:  —

Wave 2 (depends t-2)
  t-5  Estimate ETA and render the block
       files:    internal/eta/estimate.go, internal/eta/estimate_test.go,
                 internal/eta/render.go, internal/eta/render_test.go
       desc:     Rate = median mutants/min of a package's last 5 usable samples (Mutants>0,
                 Elapsed>0). Estimate(store, host, sites map, workers) -> per-package source
                 (history | host-wide fallback), total rounded to 5 min, prior-run count
                 (distinct RunIDs used), worker-mismatch note; host without history -> no
                 ETA. StrykerEstimate(store, host, tool, dir) = median of last 5 leg walls.
                 Render(Block) emits the text block; an ETA without basis cannot render.
       covers:   c-2, c-4, c-10, c-11
       contract: TestRateIsMedianOfLastFive — 6 samples, oldest a 1000/min outlier: rate
                 is the median of the newest 5; one 1/min outlier among 5 leaves the median
                 unmoved (rate_model)
       contract: TestRateSkipsZeroSamples — samples with Elapsed 0 or Mutants 0 are never
                 used: a package whose only samples are zero is "no history" and falls back (c-10)
       contract: TestEstimateFallsBackToHostPooledRate — pkg B unseen on helicon, pkg A
                 has history: B is estimated at the pooled rate and its basis text is exactly
                 "host-wide rate, no history for ./b" (no_history_fallback, c-4)
       contract: TestEstimateFirstRunOnHost — empty host: no minutes, text
                 "no ETA - first run on helicon"; another host's samples are not borrowed (c-4)
       contract: TestEstimateZeroSitePackageAddsZero — adding a 0-site package leaves the
                 total unchanged (c-10)
       contract: TestEstimateRoundsToFiveMinutes — 12.4 -> 10, 12.6 -> 15, 61 -> 60; a
                 nonzero estimate under 2.5 min shows 5, zero sites shows 0 (eta_display)
       contract: TestEstimateBasisCountsPriorRuns — samples from runs r-1..r-3 across two
                 packages report "3 prior runs", not the sample count
       contract: TestEstimateNamesWorkerMismatch — samples at 8 workers, this run 6: basis
                 note names 8 and 6 and the minutes equal the unscaled estimate; equal
                 workers -> no mismatch note (worker_mismatch)
       contract: TestStrykerEstimateFromLegWalls — 3 legs (40m, 44m, 90m) for stryker:web on
                 helicon -> 45m (median, rounded), basis "3 prior legs, no site count";
                 none for that dir -> "no ETA" (c-11)
       contract: TestRenderNeverPrintsETAWithoutBasis — a Block with Minutes 30 and empty
                 basis renders no "ETA ~" line (c-4, structural)
       contract: TestRenderListsEveryPackageAndTotal — golden: one line per package
                 "  ./internal/x  412 sites", a "total  1,003 sites" line, then
                 "ETA ~1h05m — basis: helicon, per-package history, 4 prior runs" (c-1, c-2)
       depends:  t-2

  t-6  Seed gitignore for mutation-timing.json
       files:    internal/cmd/gitignore.go, internal/cmd/gitignore_test.go, .gitignore
       desc:     Add an ignoreEntry for ".dross/" + eta.File to drossIgnoreEntries and the
                 repo's own .gitignore (locked throughput_store: gitignored, machine-local).
       covers:   c-3
       contract: TestEnsureGitignoreCoversMutationTiming — ensureDrossGitignore on a fresh
                 repo makes `git check-ignore .dross/mutation-timing.json` succeed
       contract: TestRepoGitignoreCoversMutationTiming — this repo's .gitignore ignores it
       contract: TestTimingIgnoreEntryMatchesStoreFile — the entry path equals
                 ".dross/" + eta.File, so renaming the store without the ignore fails
       depends:  t-2

Wave 3 (depends t-1, t-3, t-5)
  t-7  Build the pre-dispatch ETA block
       files:    internal/cmd/verify_eta.go, internal/cmd/verify_eta_test.go
       desc:     buildETABlock(root, repoDir, files, adapters, host, workers) groups files by
                 mutation.Dispatch; for a gremlins leg counts each package's sites (parse
                 error -> one-line note, package excluded from the ETA), loads the store
                 (error -> one-line note, counts still printed), estimates; for stryker /
                 stryker-net legs adds the leg-wall estimate. Returns the rendered lines plus
                 the ETA minutes/basis for the dispatch record. Never returns an error.
       covers:   c-1, c-2, c-4, c-6, c-10, c-11
       contract: TestETABlockCountsEachPackage — two packages in a temp repo with 3 and 0
                 operators: lines name both with 3 and 0 sites and total 3 (c-1, c-10)
       contract: TestETABlockParseFailureIsOneLineNote — one package holds a syntax error:
                 exactly one note line names it, the other package still counts, no error
                 returned (c-6)
       contract: TestETABlockCorruptStoreIsOneLineNote — mutation-timing.json is "{" :
                 counts printed, one note line naming the file, no "ETA ~" line, no error (c-6)
       contract: TestETABlockReadsHostHistory — store seeded for helicon: block for host
                 helicon prints the history basis; same store, host "local": "no ETA - first
                 run on local" (c-2, c-4 — host keying is live, not just in eta)
       contract: TestETABlockStrykerLegUsesDir — stryker adapter with Workdir "web" and
                 legs recorded for "web" prints "N prior legs, no site count"; Workdir "app"
                 prints "no ETA" (c-11)
       depends:  t-1, t-3, t-5

Wave 4 (depends t-7)
  t-8  Print the block before every dispatch
       files:    internal/cmd/verify.go, internal/cmd/verify_eta_wiring_test.go,
                 internal/localstore/store.go, internal/localstore/detached_test.go
       desc:     Verify RunE prints buildETABlock before RunScoped (attached), before
                 dispatchDetached (--detach), and under --skip-mutation (adapters resolved via
                 configuredAdaptersFn(skip=false) purely to name host/workers; error -> note).
                 dispatchDetached stamps ETAMinutes, ETABasis, Workers on DetachedRun
                 (toml omitempty).
       covers:   c-1, c-2, c-6, c-7, c-8, c-11
       contract: TestVerifyDetachPrintsBlockBeforeSpawn — detachCmdRepo + detachRecorder
                 whose spawn stub snapshots captured stdout: the snapshot already contains the
                 site line for "." and the ETA/basis line (c-1, c-2 ordering)
       contract: TestVerifyAttachedPrintsBlockBeforeLegRuns — stub "gremlins" adapter whose
                 Run Prints a marker: the block's total line indexes before the marker (c-1)
       contract: TestVerifyStrykerLegPrintsETABeforeRun — stub stryker adapter with 2
                 recorded legs: "2 prior legs, no site count" precedes its Run marker (c-11)
       contract: TestVerifySkipMutationPrintsSameBlock — the block lines from --skip-mutation
                 equal those from the --detach dry dispatch on the same repo/store, and
                 detachSpawn is never called (c-8)
       contract: TestVerifyCorruptTimingKeepsExitCode — corrupt store + parse-broken package:
                 --skip-mutation returns nil and writes verify.toml; --detach still calls the
                 spawn stub and returns nil (c-6)
       contract: TestDispatchStampsETAOnRecord — after a stubbed dispatch, FindDetachedRun
                 has ETAMinutes/ETABasis equal to the printed ones and Workers == the argv's
                 --workers (c-7 write half)
       contract: TestDetachedRunETAFieldsRoundTrip (localstore) — fields survive
                 Record/Find; a pre-existing record without them still loads (zero values)
       depends:  t-7

Wave 5 (depends t-8)
  t-9  Record timings after a run is collected
       files:    internal/cmd/verify_timing.go, internal/cmd/verify_timing_test.go,
                 internal/cmd/verify.go
       desc:     recordRunTimings(root, host, runID, workers, gremlins timings, legs) writes
                 samples via eta; called after a successful attached RunScoped (fresh run id,
                 host from MeasuredOnHost(AdapterHost)) and in collectDetachedFrom after
                 Collect (rec.RunID, rec.Host, rec.Workers). Finished stryker/stryker-net legs
                 (Error == "", not ReuseReport) record Wall per tool:dir. Store failure is a
                 one-line note, never an exit change.
       covers:   c-3, c-9, c-11, c-6
       contract: TestCollectRecordsTimingsUnderRecordedHost — verify results with fixture
                 reports (elapsed 120s, 240 rows) for run r-7 on helicon: store has one helicon
                 sample for that package, Mutants 240, Elapsed 120, Workers from the record (c-3)
       contract: TestNextEstimateReadsCollectedSamples — after that collect,
                 buildETABlock for helicon shows "per-package history, 1 prior run" and
                 2 min/120 rows math for the package (c-3 read-back, end to end)
       contract: TestCollectSameRunTwiceRecordsOnce — re-record the DetachedRun with the same
                 RunID and collect again: exactly one sample per package (c-9)
       contract: TestAttachedRunRecordsTimings — stub gremlins adapter exposing Timings via a
                 real *mutation.Gremlins over on-disk reports: after Verify, the store holds
                 the samples under "local" (c-3 attached half)
       contract: TestStrykerLegWallRecorded — finished stryker leg with Wall 30m, Workdir "web":
                 one leg sample under stryker:web; a failed leg and a --reuse-report leg record
                 nothing (c-11)
       contract: TestTimingWriteFailureIsNote — store path is a directory: one note line,
                 Verify/collect returns the same error value as without the failure (c-6)
       depends:  t-2, t-3, t-4, t-8

  t-10 Show elapsed beside dispatch ETA
       files:    internal/cmd/verify.go, internal/cmd/verify_status_eta_test.go
       desc:     printDetachedStatus, for a running run, prints "elapsed <d> of ETA ~<m> (<basis>)"
                 from the record, elapsed measured from max(DispatchedAt, ScheduledFor) via a
                 nowFn seam; a no-ETA record prints its stated no-ETA basis; a pre-phase record
                 says "no ETA recorded at dispatch".
       covers:   c-7
       contract: TestStatusPrintsElapsedBesideDispatchETA — record ETAMinutes 90, basis
                 "helicon, per-package history, 3 prior runs", dispatched 40m before nowFn,
                 status running: output holds "elapsed 40m of ETA ~1h30m" and the basis
       contract: TestStatusElapsedWithoutETANamesWhy — record with basis "no ETA - first run on
                 helicon" prints elapsed and that text, never a number; zero-field record prints
                 "no ETA recorded at dispatch"
       contract: TestStatusScheduledRunHasNoElapsed — state scheduled: no "elapsed" line
       depends:  t-8
```

## Coverage

| criterion | tasks |
|---|---|
| c-1 (per-package site counts + total before attached/--detach dispatch) | t-1, t-5, t-7, t-8 |
| c-2 (ETA with host, rate source, prior-run count) | t-5, t-7, t-8 |
| c-3 (record per-package elapsed+mutants by host; next estimate reads back) | t-2, t-3, t-6, t-9 |
| c-4 (no-history fallback named; never ETA without basis) | t-5, t-7 |
| c-5 (go/ast count == gremlins mutants_total on all-operator fixture) | t-1 |
| c-6 (parse failure / corrupt history -> one-line note, exit unchanged) | t-1, t-7, t-8, t-9 |
| c-7 (status prints elapsed beside dispatch ETA) | t-8 (stamp), t-10 (print) |
| c-8 (--skip-mutation prints same block, no dispatch) | t-8 |
| c-9 (same run collected twice -> one sample) | t-2, t-9 |
| c-10 (zero-site = 0; zero-elapsed/zero-mutant sample never a rate) | t-1, t-5, t-7 |
| c-11 (Stryker duration-only ETA per host+dir; leg wall recorded) | t-2, t-4, t-5, t-7, t-8, t-9 |

11/11 covered.

## Judgment calls

- c-5 asserts per-site (line, column, op) multiset equality against a recorded report, not just totals; rejected totals-only because offsetting over/under-counts pass it — and the memory note already says the hand count "runs slightly low for internal/cmd".
- Fixture report is RECORDED once from live gremlins v0.6.0 and checked in (the ceiling_test pattern); rejected a live-gremlins test in `go test ./...` because CI and the laptop would need gremlins and a multi-second run per test.
- Sample "mutants" = all report rows (every status), not `mutants_total`; rejected mutants_total because it excludes NOT COVERED rows while the go/ast estimate counts them, so rate and site count would be in different units.
- Elapsed per package comes from the report's own `elapsed_time`; rejected wrapping each detached step in `date` stamps because attached and detached would then measure differently and the detached script changes.
- Dispatch ETA, basis and worker count live on `DetachedRun` in local.toml (written once, at dispatch, as part of the run record); rejected putting them in mutation-timing.json because the locked store is for timing samples, and the status line must survive a corrupt timing file. Not high-churn: one write per dispatch, cleared at collect.
- Detached samples record the worker count stamped at dispatch, not today's resolved workers at collect; rejected re-resolving at collect because a changed grant would mislabel the sample (worker_mismatch).
- `--skip-mutation` resolves adapters with skip=false solely to name the dispatch host and workers (one probe, same fallback as a real run; failure -> note); rejected "first grant without probing" because it would name a host the run would actually fall back from, making c-8's block differ from the dispatch block.
- Host-wide fallback rate = pooled (sum rows / sum minutes) over each recorded package's last 5 usable samples; rejected median-of-package-rates because one tiny package would weigh as much as internal/cmd.
- Rounding: nearest 5 minutes, any nonzero estimate floors at 5, zero sites shows 0; rejected plain nearest-5 because a 2-minute leg would print "ETA ~0m".
- A parse-failed package is excluded from the ETA and named in the note; rejected aborting the estimate because c-6 requires degradation, and rejected estimating it from history because sites are unknown.
- Stryker leg samples are keyed "<tool>:<dir>" and stryker-net gets the same treatment; rejected stryker-only because the locked stryker_legs decision says "Stryker legs" and the adapter split is cosmetic, keyed by tool so a dir with both never mixes them.
- Store keeps the newest 20 samples per key (dedup across all retained); rejected trimming to 5 because a re-collect of a trimmed-away run would add a second sample, breaking c-9.
- Leg wall time is a `json:"-"` field on LanguageRun; rejected a tests.json field because it would change a committed artefact's schema for data that belongs in the gitignored store.
- gitignore entry is its own small task rather than merged into t-2/t-9, so neither crosses 5 files / 2 layers; its parity contract binds the entry to eta.File.
- Not planned (no criterion): assets/prompts/verify.md line 40 still tells the agent to estimate by hand, and ARCHITECTURE.md cites `internal/localstore/store.go:197`, which t-8 shifts. Both are follow-ups for the judge to include or route, not contracts here.
- t-9 and t-10 both edit internal/cmd/verify.go in wave 5 (different functions: collect/attached vs printDetachedStatus); kept parallel since neither needs the other's output.
