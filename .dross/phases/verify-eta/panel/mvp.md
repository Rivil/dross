# verify-eta — mvp draft

```
Phase verify-eta — 5 tasks across 3 waves

Wave 1
  t-1  Count gremlins mutant sites with go/ast
       files:    internal/mutation/sitecount.go,
                 internal/mutation/sitecount_test.go,
                 internal/mutation/testdata/sitecount/sitecount.go,
                 internal/mutation/testdata/sitecount/sitecount_test.go,
                 internal/mutation/testdata/sitecount/gremlins-report.json
       desc:     CountGremlinsSites(projectRoot, pkg) (int, error) parses the package dir's
                 non-_test .go files with go/parser and counts the sites of gremlins v0.6.0's
                 default-enabled operators (ARITHMETIC_BASE, CONDITIONALS_BOUNDARY,
                 CONDITIONALS_NEGATION, INCREMENT_DECREMENT, INVERT_NEGATIVES), mirroring
                 gremlins' token->mutator table. Fixture package uses every one of them and is
                 fully covered by its own test; its report is recorded once with real gremlins.
       covers:   c-1, c-5, c-6, c-10
       contract: - TestSiteCountMatchesGremlinsReport: count for ./testdata/sitecount equals the
                   recorded report's mutants_total AND its mutation-row count; deleting any one
                   operator case from the counter fails it
                 - fixture guard: the recorded report has >=1 row of each of the 5 operator
                   types and zero NOT COVERED rows (gremlins' mutants_total excludes NOT COVERED,
                   see testdata/ceiling), so a fixture that loses an operator or coverage fails
                 - a package with no operator sites returns (0, nil); operators placed only in a
                   _test.go file are not counted (counting test files fails the test)
                 - a package with a file that fails to parse returns a non-nil error naming that
                   file and count 0
       depends:  —
       precond:  gremlins v0.6.0 runnable (locally or on helicon) to record
                 testdata/sitecount/gremlins-report.json with no .gremlins.yaml (default operators)

  t-2  Expose per-package and per-leg adapter timings
       files:    internal/mutation/gremlins.go, internal/mutation/gremlins_test.go,
                 internal/mutation/stryker.go, internal/mutation/stryker_test.go
       desc:     Gremlins gains Timings []PackageTiming{Package, Elapsed, Mutants}, reset and
                 filled by every Run and Collect from each readable per-package report
                 (elapsed_time, mutation-row count) — including packages later excluded for zero
                 coverage — plus EffectiveWorkers() returning the --workers value
                 buildUnleashArgs emits. Stryker gains Elapsed, set only when Run launched the
                 tool and returned a report (zero on error and on ReuseReport).
       covers:   c-3, c-11
       contract: - Collect over testdata/gremlins_pkg_report.json yields one Timing with
                   Elapsed ~932ms and Mutants 3 (rows, not mutants_total=2); dropping the
                   elapsed_time read leaves Elapsed 0 and fails
                 - a step whose report is missing adds no Timing; a second Collect with fewer
                   steps leaves fewer Timings (stale entries from the prior call are cleared)
                 - TestCollectMatchesRunForTheSameReports extended: Run and Collect over the same
                   reports produce identical Timings
                 - EffectiveWorkers == the --workers argv value for Workers=0/Remote.Cores=8 (4)
                   and Workers=3 (3)
                 - Stryker with ReuseReport=true, and a Stryker Run that errors, both leave
                   Elapsed == 0; a successful stubbed run leaves Elapsed > 0
       depends:  —

  t-3  Add timing store and ETA estimator
       files:    internal/verify/eta.go, internal/verify/eta_test.go
       desc:     Exported TimingFile (".dross/mutation-timing.json"). Store: hosts -> packages ->
                 samples{run_id, at, elapsed_s, mutants, workers}; hosts -> stryker project dir ->
                 legs{run_id, wall_s}; runs -> run_id -> {host, eta_min, basis, workers}.
                 LoadTiming: absent -> empty; corrupt -> empty + one-line note, never an error.
                 RecordPackage/RecordLeg dedupe on run_id. Estimate(host, []PkgSites, workers)
                 returns per-package lines, total, ETA minutes and basis; StrykerEstimate(host,
                 dir) returns duration-only ETA or "no ETA".
       covers:   c-2, c-3, c-4, c-6, c-9, c-10, c-11
       contract: - rate = median mutants/min of the last 5 valid samples: 6 samples with an
                   outlier as the oldest do not move the rate; samples [10,10,100] give 10, not
                   the mean
                 - a sample with elapsed 0 or mutants 0 is never a rate: a package whose only
                   sample is zero-elapsed falls to the host-wide rate, never +Inf/NaN minutes
                 - a 0-site package contributes 0 minutes and is still listed with 0 sites
                 - package with no samples on a host that has others -> pooled host rate, basis
                   contains "host-wide rate, no history for <pkg>"
                 - host with no samples -> no minutes, text "no ETA - first run on <host>";
                   table test asserts no result ever has minutes > 0 with an empty basis
                 - basis names the host, the rate source and N prior runs (distinct run_ids)
                 - samples at workers=4 estimated for workers=8: basis names the mismatch and
                   minutes equal the same-worker estimate (no scaling)
                 - samples recorded on host A are never read for host B
                 - RecordPackage twice with the same run_id/host/pkg leaves one sample
                 - corrupt JSON -> empty store + non-empty note, nil error
                 - rounding to 5 min: 7 -> 5, 8 -> 10, any nonzero total below 2.5 -> 5
                 - StrykerEstimate: no legs -> "no ETA"; 3 legs for the dir -> median wall time,
                   basis "3 prior legs, no site count"; legs for another dir or host ignored
       depends:  —

Wave 2 (depends t-1, t-2, t-3)
  t-4  Print pre-dispatch ETA block in verify
       files:    internal/cmd/verify_eta.go, internal/cmd/verify_eta_test.go,
                 internal/cmd/verify.go
       desc:     printETABlock(root, adapters, files) prints each gremlins package (from
                 DetachSteps over the gremlins-supported files) with its site count, the total,
                 and the Estimate ETA + basis for the adapter's host ("local" when none); one
                 duration-only line per stryker adapter keyed host + Workdir. Called before
                 dispatchDetached, before streamLegs on the attached path, and on
                 --skip-mutation (adapters resolved with skip=false only to read host/workers,
                 never Run; resolution failure -> one-line note). Site-count errors and store
                 notes print as one line each; the block never returns an error. Returns the
                 snapshot (eta, basis, workers) for t-5.
       covers:   c-1, c-2, c-4, c-6, c-8, c-10, c-11
       contract: - --skip-mutation via runVerifyCapturing prints every package with its site
                   count and a total, and no adapter Run is called (stub adapter's Run fails
                   the test)
                 - --detach with stubbed detachSpawn: the block appears before the "detached:"
                   line in output (order asserted)
                 - seeded mutation-timing.json for the host -> "ETA ~N min" line with a basis
                   naming host, source and run count; no history -> "no ETA - first run on
                   <host>" and no number
                 - siteCountFn stubbed to error for one package -> exactly one note line for
                   it, other packages still listed, RunE result identical to the unstubbed run
                 - corrupt mutation-timing.json -> one note line, detachSpawn still invoked,
                   exit unchanged
                 - stryker adapter with 2 recorded legs -> "2 prior legs, no site count"; none
                   -> "no ETA"
                 - a 0-site package prints "0 sites"
       depends:  t-1, t-2, t-3
       precond:  new test names grep-unique across internal/cmd (TestNoTestLost)

Wave 3 (depends t-4)
  t-5  Record timings on collect; ETA in status
       files:    internal/cmd/verify.go, internal/cmd/verify_eta.go,
                 internal/cmd/verify_eta_test.go, internal/cmd/gitignore.go, .gitignore
       desc:     After attached RunScoped returns, record g.Timings under AdapterHost/"local"
                 with a minted run id and the block's workers, and Stryker.Elapsed per host +
                 Workdir; after collectDetachedFrom's g.Collect succeeds, record under rec.Host
                 keyed rec.RunID with the dispatch-time workers. dispatchDetached stores the
                 block's snapshot under its run id; printDetachedStatus prints "elapsed X /
                 ETA ~Y min (basis)" for a run that is not finished. Store write failure -> one
                 note line, exit unchanged. Add TimingFile to drossIgnoreEntries and .gitignore.
       covers:   c-3, c-6, c-7, c-9, c-11
       contract: - verify results with stubbed detachStatus/fetch over fixture reports writes one
                   sample per package under rec.Host; a second verify results of the same run
                   leaves exactly one sample per package
                 - after that collect, a --skip-mutation estimate for the same host reports
                   "1 prior run" (read-back), and for another host still "no ETA - first run"
                 - attached run with a stryker stub (Elapsed 90s) records one leg under host +
                   workdir; with --reuse-report none is recorded
                 - verify status on a running record whose run id has a stored ETA prints elapsed
                   and the ETA with its basis on that run's block; a finished run prints no ETA
                 - saveTimingFn stubbed to error -> one note line, RunE result unchanged
                 - drossIgnoreEntries contains verify.TimingFile and `git check-ignore` on the repo
                   reports .dross/mutation-timing.json ignored; removing either fails
       depends:  t-2, t-3, t-4
       precond:  new test names grep-unique across internal/cmd (TestNoTestLost)
```

## Coverage

| criterion | tasks |
|---|---|
| c-1 | t-1, t-4 |
| c-2 | t-3, t-4 |
| c-3 | t-2, t-3, t-5 |
| c-4 | t-3, t-4 |
| c-5 | t-1 |
| c-6 | t-1, t-3, t-4, t-5 |
| c-7 | t-5 |
| c-8 | t-4 |
| c-9 | t-3, t-5 |
| c-10 | t-1, t-3, t-4 |
| c-11 | t-2, t-3, t-4, t-5 |

11/11 covered.

## Judgment calls

- **Sample source is the per-package gremlins report, not a wall clock.** Chose `elapsed_time` + mutation-row count from each report, read in Run and Collect. Rejected timing the detached shell sequence per step, which would need a script change and a new remote artefact. The report already exists on both paths, so attached and detached record the same way.
- **Sample "mutants" is the row count, not `mutants_total`.** `mutants_total` leaves out NOT COVERED (ceiling fixture: 14 rows, total 4). Rows match what the go/ast counter counts, so sites ÷ rate uses the same unit on both sides. c-5 still holds because the fixture is fully covered.
- **The c-5 proof uses a recorded report, not a live gremlins run in CI.** This matches the existing testdata/ceiling pattern. Rejected a live run because CI has no guaranteed gremlins. The fixture guard (all 5 operators, zero NOT COVERED) stops the recording from going stale silently.
- **Store and estimator go in one file in internal/verify (t-3), not a new package.** A new package would add files and an import edge for no criterion. Rendering the basis text is pure, so it lives there too and gets unit tests.
- **The dispatch ETA for `verify status` is kept in mutation-timing.json under the run id, not on the `[[detached_run]]` record.** local.toml is tamper-guarded, and the locked decision keeps timing data out of it.
- **Elapsed in status counts from DispatchedAt** (or from ScheduledFor once that has passed). Rejected adding a host-side start timestamp to the status script, because that means a remote change no criterion asks for.
- **--skip-mutation resolves the host by building adapters with skip=false and never calling Run.** Rejected a second host resolver that reads the grant without probing, because it duplicates mutationcfg. A failed resolution becomes a one-line note, in line with c-6.
- **Stryker leg recording covers `*mutation.Stryker` only, not StrykerNet.** c-11 and decision stryker_legs name the JS legs (barktime, FeastAhead). Adding .NET means 2 more files for no named consumer. The judge may widen this.
- **A --reuse-report Stryker leg records no wall time.** No leg ran, so a near-zero sample would distort the median.
- **The pooled host rate is total mutants ÷ total minutes over each package's last-5 valid samples.** Rejected a median of per-package medians: it lets small packages dominate a rate that gets applied to large ones.
- **Rounding is to the nearest 5 min, with a floor of 5 for any nonzero estimate.** Without the floor, a short leg would show "~0 min" next to a basis, which reads as no estimate.
- **A corrupt store is overwritten on the next successful record, not quarantined.** It held nothing usable, and a .corrupt sidecar is structure no criterion asks for.
- **The new file is added to drossIgnoreEntries and the repo .gitignore only.** No migration for repos already onboarded. The brief names drossIgnoreEntries as the mechanism, and no criterion covers retrofitting.
- **No /dross-verify prompt edits.** No criterion asks for them. The block prints from the CLI, which the prompt already shows.
