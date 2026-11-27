# verify-eta — risk-lens draft

Lens: failure modes drive the graph. Every task below exists to own one cluster of
things that can break, and its contract is the test that fails when that thing breaks.
The three unknowns that could invalidate the whole design (what gremlins actually
counts, where per-package elapsed time comes from, and whether a leg's wall time
includes waiting on the host lock) are settled in wave 1 against the real tool or a
seam, before anything is built on them.

Risk register (each owned by exactly one task):

| # | Risk | Owner |
|---|------|-------|
| R1 | Hand-authored site expectations encode a wrong belief about gremlins (operator set, `/...` recursion, testdata/vendor/nested module, `_test.go`, build tags, generated files, string `+`, unary vs binary `-`, whether `mutants_total` includes NOT VIABLE / NOT COVERED) | t-1 |
| R2 | go/ast count drifts from gremlins' rows; the block lists packages the run does not mutate | t-4 |
| R3 | A package that fails to parse aborts verify or yields a silent partial count | t-4 (count), t-8 (dispatch proceeds) |
| R4 | Corrupt / truncated / newer-schema / git-tracked store crashes verify, or a reset wipes data a newer dross wrote | t-3 |
| R5 | Torn write from a crash or two concurrent writers | t-3 |
| R6 | The same run collected twice adds a second sample | t-3 (storage), t-9 (collect path) |
| R7 | Zero / negative elapsed or zero mutants becomes a rate (÷0, Inf, 0-min ETA) | t-2 |
| R8 | Rounding: per-package rounding inflates the total; a non-zero ETA rounds to 0 | t-2 |
| R9 | An ETA printed without a basis; host with no history invents a number | t-2 (logic), t-8 (wiring) |
| R10 | Worker-mismatch line false positive / missing; block's worker count ≠ argv `--workers` | t-2 (line), t-5 (single source) |
| R11 | Host key drift: a fallback-to-local run filed under the granted host; collect filed under today's grant | t-8 (estimate), t-9 (record) |
| R12 | Gremlins elapsed polluted by rsync / lock wait; timing lost between attached and detached paths | t-5 |
| R13 | Stryker leg wall time includes hours queued on the host lock; a `--reuse-report` leg records ~0s | t-6 |
| R14 | Status cannot show the dispatch ETA (not persisted), or panics on a pre-change record | t-8 (persist), t-11 (show) |
| R15 | `--skip-mutation` has no adapters and no tuning, so no host — and must not probe or dispatch | t-10 |
| R16 | A failed Stryker leg is recorded; legs of different project dirs / hosts share history | t-12 |
| R17 | Store not gitignored: it reads as tree drift against the measured tree and ship's clean-tree auto-commit commits it | t-7 |
| R18 | A store write failure after a successful collect changes verify's exit code or strands the run | t-9 |

```
Phase verify-eta — 12 tasks across 4 waves

Wave 1
  t-1  Record gremlins oracle reports for site fixtures
       files:    internal/mutation/testdata/sitecount/go.mod,
                 internal/mutation/testdata/sitecount/parity/parity.go,
                 internal/mutation/testdata/sitecount/parity/parity_test.go,
                 internal/mutation/testdata/sitecount/edges/edges.go,
                 internal/mutation/testdata/sitecount/edges/edges_test.go,
                 internal/mutation/testdata/sitecount/edges/sub/sub.go,
                 internal/mutation/testdata/sitecount/edges/testdata/skipped.go,
                 internal/mutation/testdata/sitecount/edges/tagged.go,
                 internal/mutation/testdata/sitecount/edges/gen.go,
                 internal/mutation/testdata/sitecount/edges/nested/go.mod,
                 internal/mutation/testdata/sitecount/edges/nested/nested.go,
                 internal/mutation/testdata/sitecount/parity.gremlins.json,
                 internal/mutation/testdata/sitecount/edges.gremlins.json,
                 internal/mutation/testdata/sitecount/OPERATORS,
                 internal/mutation/testdata/sitecount/SOURCES.sha256,
                 internal/mutation/sitecount_oracle_test.go
       desc:     A standalone fixture module. `parity/` uses every default-enabled operator
                 and is 100% covered by its own test. `edges/` holds the walk edge cases
                 (subpackage, testdata dir, `//go:build ignore` file, generated file, nested
                 module, string `+`, unary `-`, `++`/`--`). Run the REAL gremlins (version
                 pinned on helicon) once per package and commit both reports. Record the
                 operator list from `gremlins unleash --help` and a sha256 of the fixture
                 sources. Fixtures only, plus invariant tests. No counter code.
       covers:   c-5
       contract: parity.gremlins.json's mutator_statistics lacks an operator listed in
                 OPERATORS → TestSiteOracleCoversEveryDefaultOperator fails;
                 parity report has mutants_not_covered > 0 (so mutants_total no longer equals
                 every row) → TestSiteOracleParityFullyCovered fails;
                 a fixture .go file is edited without regenerating the reports (recomputed
                 sha256 ≠ SOURCES.sha256) → TestSiteOracleFresh fails, naming the file;
                 fixture test function names are unique repo-wide (TestNoTestLost stays green)
                 and fixture sources pass `gofmt -l`.
       depends:  —
       precond:  `gremlins --version` reports the version helicon pins (memory: v0.6.0), or
                 generate on helicon and fetch the two reports back. Record which in the
                 commit body. Do not write expected counts from memory (CLAUDE.md rule 6).

  t-2  Add rate model and ETA estimator
       files:    internal/mutationtiming/estimate.go,
                 internal/mutationtiming/estimate_test.go
       desc:     Pure package, no I/O. Defines Sample{Run, At, ElapsedSec, Mutants, Workers}
                 and LegSample{Run, At, WallSec}. EstimateGremlins(host, workers, []PackageSites,
                 history) returns per-package lines, the total, an ETA rounded to 5 min and a
                 basis, which always travel together. EstimateLeg(host, legKey, history) gives
                 the Stryker duration-only ETA. Render() produces the block lines.
       covers:   c-2, c-4, c-10, c-11
       contract: rate = median mutants/min of the LAST 5 valid samples ordered by At, not by
                 slice order (6 samples, oldest an outlier of 1000/min → ignored; shuffled input
                 → same result); even count [10,20] → 15;
                 a sample with ElapsedSec ≤ 0 or Mutants ≤ 0 is never a rate: a package whose
                 only samples are such → basis "host-wide rate, no history for <pkg>", never
                 Inf/NaN/0-min;
                 pooled fallback = Σmutants/Σminutes over each package's last-5 valid samples
                 (fixture: 2 packages, known numbers → exact rate);
                 host with zero valid samples → HasETA=false, line
                 "no ETA - first run on <host>", per-package counts still rendered;
                 property test over every branch fixture: any rendered line containing "ETA ~"
                 also contains "basis:" naming host, rate source and prior-run count (distinct
                 Run ids used);
                 zero-site package renders "0 sites", adds 0 min, and triggers no fallback note;
                 total = Σ unrounded minutes, rounded once (3 packages × 1.4 min → ~5, not ~15);
                 non-zero total < 2.5 min renders ~5, never ~0;
                 samples with Workers 6 vs run 8 → basis says "samples ran with 6 workers, this
                 run uses 8"; equal → no mention; Workers 0 (unknown) excluded from comparison;
                 a package with a count error is excluded from total + ETA and the basis says
                 "excludes 1 uncounted package";
                 EstimateLeg: 3 wall times → basis "<host>, 3 prior legs, no site count"; zero
                 valid → "no ETA".
       depends:  —

  t-5  Expose gremlins per-package timings and workers
       files:    internal/mutation/gremlins.go,
                 internal/mutation/gremlins_test.go
       desc:     Add Gremlins.Timings []PackageTiming{Package, ElapsedSec (report elapsed_time),
                 Rows (raw mutation rows of every status, counted before DropInapplicable)}.
                 Run and Collect both set it, at the same point and through one helper, and
                 clear it at the top, like Unmeasured. Add EffectiveWorkers(). buildUnleashArgs
                 reads it so the block and the argv cannot disagree.
       covers:   c-3
       contract: TestCollectMatchesRunForTheSameReports extended: identical per-package
                 reports → identical Timings from Run and Collect;
                 gremlins_pkg_report.json yields ElapsedSec 0.932070875 (unit pinned as
                 seconds) and Rows 3, not mutants_total 2;
                 a report with one NOT VIABLE row and one row DropInapplicable removes → both
                 counted in Rows;
                 missing or unreadable report → no Timing for that package; an all-NOT-COVERED
                 package still yields one (it ran);
                 a second Run over fewer packages leaves no stale Timing from the first;
                 Remote Cores=12 → EffectiveWorkers 6 == the `--workers` value in DetachSteps'
                 argv; Workers=3 override → 3 in both.
       depends:  —

  t-6  Measure Stryker leg wall time excluding lock wait
       files:    internal/mutation/launcher.go,
                 internal/mutation/stryker.go,
                 internal/mutation/stryker_net.go,
                 internal/mutation/launcher_lock_test.go,
                 internal/mutation/stryker_test.go
       desc:     The launcher stamps when the host hold was granted. Stryker and StrykerNet
                 record LegWall = return time − max(run start, hold granted) behind a clock
                 seam, and implement a LegTimer interface (LegWall() (time.Duration, bool)).
                 ok=false for ReuseReport, for an error return, and before any Run.
       covers:   c-11
       contract: fake hold blocks 3600s (fake clock) before granting, tool runs 120s →
                 LegWall == 120s, not 3720s;
                 ReuseReport=true → ok=false (the ~0s parse is never a leg time);
                 Run returns an error → ok=false;
                 local run (no hold) → LegWall == tool time;
                 StrykerNet behaves the same (table test over both adapters).
       depends:  —

  t-7  Gitignore the mutation-timing store
       files:    internal/cmd/gitignore.go,
                 internal/cmd/gitignore_test.go,
                 .gitignore
       desc:     Add `.dross/mutation-timing.json` to drossIgnoreEntries with its reason
                 comment, and the same line to dross's own .gitignore.
       covers:   c-3
       contract: ensureDrossGitignore on a fresh git repo → `git check-ignore -q
                 .dross/mutation-timing.json` exits 0, and a second call is byte-identical
                 (idempotent);
                 the dross repo's own .gitignore covers the path (check-ignore against the
                 repo root) → fails if the line is dropped, which would make every recorded
                 run read as tree drift and land in ship's clean-tree auto-commit.
       depends:  —

Wave 2
  t-3  Add per-host timing store with degradation
       files:    internal/mutationtiming/store.go,
                 internal/mutationtiming/store_test.go
       desc:     .dross/mutation-timing.json is {version:1, hosts:{<host>:{packages:{<pkg>:
                 [Sample]}, legs:{<tool>:<workdir>:[LegSample]}}}}. Load returns history plus
                 a classified condition (absent / corrupt / newer / tracked / ok).
                 RecordPackages and RecordLeg dedupe on (host, key, run id), cap each key at
                 20 newest, and write via temp file + rename in .dross/.
       covers:   c-3, c-6, c-9
       contract: RecordPackages for run r-1 twice → exactly one sample per package
                 (TestRecordSameRunTwiceKeepsOneSample);
                 25 samples for one package → the 20 newest by At retained;
                 truncated JSON → Load returns empty history + ErrCorrupt (no panic); the next
                 Record replaces it with a fresh store and reports the reset;
                 a file with version 2 → Load returns ErrNewerVersion; Record refuses and the
                 file's sha256 is unchanged (an older binary never wipes a newer one's data);
                 file tracked in git (temp repo, committed) → Record refuses with the file
                 unchanged, Load still reads;
                 absent file → empty history, no error;
                 injected write failure → original bytes intact, no `*.tmp` left in .dross/;
                 Elapsed floats and Workers survive a round trip.
       depends:  t-2

  t-4  Count gremlins mutant sites with go/ast
       files:    internal/mutation/sitecount.go,
                 internal/mutation/sitecount_test.go
       desc:     CountSites(projectRoot, pkg) walks pkg the way gremlins' `/...` does. It
                 skips `_test.go`, testdata/, vendor/, `_`/`.` dirs and nested modules, and
                 follows whatever t-1's oracle showed for build-tagged and generated files. It
                 returns sites, per-operator counts and per-site positions, or an error naming
                 file:line on a parse failure, never a partial count. Exported
                 GremlinsPackages(files) wraps packagesFromFilesFn so the block and the run
                 derive packages once. A project-level .gremlins.y[a]ml / .gremlins.toml
                 yields a note ("site count assumes gremlins default operators").
       covers:   c-1, c-5, c-6
       contract: CountSites(testdata/sitecount, ./parity).Sites == parity.gremlins.json
                 mutants_total (c-5);
                 the set of (file, line, col, operator) for ./edges equals edges.gremlins.json's
                 rows exactly. A testdata/ or nested-module file counted, a missing operator,
                 or unary `-` counted as ARITHMETIC_BASE each shows up as a named diff,
                 not just a count mismatch;
                 a package with one syntactically broken file → error naming that file:line,
                 Sites reported unknown, not the count of the files that parsed;
                 GremlinsPackages over [README.md, assets/prompts/x.md, a/x_test.go,
                 b/y.go] == the packages DetachSteps derives for the same list;
                 an empty Go package dir → 0 sites, no error;
                 a .gremlins.yaml at the project root → note returned; absent → none.
       depends:  t-1

Wave 3
  t-8  Print ETA block before gremlins dispatch
       files:    internal/cmd/verify_eta.go,
                 internal/cmd/verify_eta_test.go,
                 internal/cmd/verify.go,
                 internal/localstore/store.go
       desc:     Before RunScoped (attached) and before dispatchDetached (--detach), build
                 the block. Packages come from GremlinsPackages, counts from CountSites,
                 history from Load, host = AdapterHost(gremlins adapter) or "local", workers =
                 EffectiveWorkers. Every degradation (parse error, store condition, gremlins
                 config note) is one `note:` line. dispatchDetached stores eta_minutes,
                 eta_basis and workers on the DetachedRun record (omitempty fields).
       covers:   c-1, c-2, c-4, c-6, c-7
       contract: attached: the block's lines are already in the output when the fake
                 gremlins adapter's Run is entered (adapter snapshots the buffer at entry);
                 --detach: block printed before the detachSpawn seam is called, and the record
                 written by RecordDetachedRun carries eta_minutes / eta_basis / workers; a
                 "first run" estimate stores no eta_minutes;
                 a package with an unparseable file → exactly one `note:` line naming
                 file:line, the adapter is still invoked, and RunE's returned error/exit code
                 is identical to the same run over a parseable tree;
                 corrupt mutation-timing.json → one note line, counts still printed, dispatch
                 proceeds, exit code unchanged;
                 tuning with FellBackFrom="helicon" (adapters local) → basis names local, and
                 helicon's history is not used;
                 history only on helicon, run local → "no ETA - first run on local".
       depends:  t-2, t-3, t-4, t-5
       precond:  internal/cmd tests run scoped (`go test ./internal/cmd -run 'VerifyETA'`);
                 gate the full package with remote `dross test`. internal/cmd hangs under
                 laptop memory pressure.

Wave 4
  t-9  Record gremlins timings after run and collect
       files:    internal/cmd/verify_timing.go,
                 internal/cmd/verify_timing_test.go,
                 internal/cmd/verify.go
       desc:     After RunScoped succeeds (attached), RecordPackages(Gremlins.Timings) under
                 AdapterHost/"local", with a minted run id and EffectiveWorkers. In
                 collectDetachedFrom, record AFTER the exit≠0/no-measurable-report refusal and
                 BEFORE finishVerify, under rec.Host, rec.RunID and rec.Workers. Any store
                 error is one note line and never an exit code.
       covers:   c-3, c-6, c-9
       contract: attached run with fake Timings → samples under the adapter's host, and a
                 second verify's block shows "1 prior run" for that package (c-3 round trip);
                 collect with the grant pointing at a different host → samples filed under
                 rec.Host, workers == rec.Workers;
                 collect, re-insert the same DetachedRun (crash before clear), collect again →
                 one sample per package for that run id (c-9);
                 collect that hits exitResultsFailed → zero samples recorded;
                 store unwritable (newer-version file, or .dross read-only) → one note line,
                 collect's exit code, tests.json and record clearing unchanged.
       depends:  t-3, t-5, t-8
       precond:  scoped `-run` locally; full internal/cmd via remote `dross test`.

  t-10 Print ETA block under --skip-mutation
       files:    internal/cmd/verify_eta_skip_test.go,
                 internal/cmd/verify.go,
                 internal/cmd/verify_eta.go
       desc:     Configured returns no adapters and no tuning under --skip-mutation, so the
                 host is resolved from ReadRemoteGrants' first grant (labelled "not probed";
                 no grant → local). Workers come from the local override or are "not probed".
                 Print the same block with a "would mutate" header. Probe nothing, dispatch
                 nothing.
       covers:   c-8
       contract: --skip-mutation over the same tree, store and host renders the same
                 package / sites / ETA lines as the attached path (line-by-line compare,
                 header excepted);
                 remoteProbeFn, detachSpawn and any adapter Run are stubbed to t.Fatal and
                 never fire;
                 no grant → host local; tests.json still lists the files as skipped
                 (existing skip behaviour unchanged).
       depends:  t-8
       precond:  scoped `-run` locally; full internal/cmd via remote `dross test`.

  t-11 Show elapsed beside dispatch ETA in status
       files:    internal/cmd/verify.go,
                 internal/cmd/verify_status_test.go,
                 internal/localstore/detached_test.go
       desc:     printDetachedStatus prints "elapsed <d> of ETA ~<x> (stated at dispatch)"
                 from the record. Elapsed = statusNow() − max(DispatchedAt, past ScheduledFor),
                 laptop clock only. It also prints when the host does not answer, labelled
                 recorded.
       covers:   c-7
       contract: running run, DispatchedAt = now−47m, eta 100 → line has "elapsed 47m" and
                 "ETA ~1h40m";
                 elapsed > ETA → "past ETA ~1h40m";
                 host unreachable → ETA + elapsed still printed beside "(recorded — … did not
                 answer)";
                 a record TOML written before this phase (no eta fields) loads and prints "no
                 ETA was stated at dispatch", with no panic;
                 a run scheduled for a future --at → no elapsed, ETA shown as "from start";
                 a record whose dispatch was a first run → "no ETA (first run on <host>)".
       depends:  t-8
       precond:  scoped `-run 'VerifyStatus'` locally; full package via remote `dross test`.

  t-12 Estimate and record Stryker leg wall times
       files:    internal/verify/verify.go,
                 internal/verify/verify_test.go,
                 internal/cmd/verify_eta.go,
                 internal/cmd/verify_eta_stryker_test.go,
                 internal/cmd/verify.go
       desc:     RunScoped copies a LegTimer's LegWall onto LanguageRun.WallSeconds
                 (omitempty), on success only. The block gains one line per Stryker /
                 Stryker.NET leg from EstimateLeg, keyed host → "<tool>:<workdir or .>".
                 After RunScoped, RecordLeg for each leg with WallSeconds > 0 and no Error.
       covers:   c-11
       contract: 3 recorded legs for helicon/stryker:web → "stryker (web) on helicon: ETA ~…
                 basis: helicon, 3 prior legs, no site count"; none → "no ETA";
                 history for stryker:api or for another host is not used for stryker:web;
                 leg with Error set → nothing recorded; --reuse-report leg → nothing recorded
                 and its block line says it reuses a report;
                 finished leg with LegWall 45m → one LegSample (2700s) under
                 helicon / stryker:web;
                 stryker-net keyed separately from stryker for the same workdir;
                 WallSeconds zero → absent from tests.json (existing fixtures/goldens
                 byte-identical).
       depends:  t-2, t-3, t-6, t-8
       precond:  scoped `-run` locally; full internal/cmd via remote `dross test`.
```

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 (per-package counts + total before gremlins dispatch) | t-4, t-8 |
| c-2 (ETA with host, rate source, prior-run count) | t-2, t-8 |
| c-3 (record per-package elapsed + mutants by host; next estimate reads it) | t-3, t-5, t-7, t-9 |
| c-4 (no-history fallback; never an ETA without basis) | t-2, t-8 |
| c-5 (go/ast count == gremlins mutants_total on all-operator fixture) | t-1, t-4 |
| c-6 (parse failure / bad history → one-line note, dispatch + exit unchanged) | t-3, t-4, t-8, t-9 |
| c-7 (status shows elapsed beside dispatch ETA) | t-8 (persist), t-11 (show) |
| c-8 (--skip-mutation prints the same block, no dispatch) | t-10 |
| c-9 (collect twice → one sample) | t-3, t-9 |
| c-10 (zero-site package; zero elapsed/mutants never a rate) | t-2, t-4 |
| c-11 (Stryker duration-only ETA + record leg wall times) | t-2, t-6, t-12 |

11/11 criteria covered.

## Judgment calls

- **Oracle first:** c-5's expected values come from real gremlins reports committed in t-1, not from a remembered operator table. Hand-written expectations would make the test agree with whatever belief the counter was built on. That belief is the riskiest part of the phase: recursion, string `+`, unary `-`, NOT VIABLE inside `mutants_total`.
- **No live gremlins run in tests:** the recorded oracle plus the source-hash freshness check replace a live gremlins run gated on PATH. CI does not reliably have gremlins, and a test that skips quietly protects nothing.
- **Count and positions:** parity checks count == `mutants_total` (the criterion as worded), and edges checks that the (file, line, col, op) sets are equal. Offsetting errors (one extra testdata site, one missed unary `-`) pass a count check.
- **Gremlins elapsed from the report:** per-package elapsed comes from the report's `elapsed_time`, not a wall clock around each step. That source is the same for attached and detached runs and leaves out rsync and lock wait. It also avoids editing `detachSequence`, whose `$?` ordering carries the reportless-exit contract.
- **Sample mutants = raw report rows:** a sample's mutant count is every row of every status, counted before DropInapplicable, not `mutants_total`. The fixture shows `mutants_total` leaves out NOT COVERED (3 rows, total 2), so using it would put the rate and the site count in different units.
- **Stryker wall time excludes lock wait:** it is measured from hold-granted, not from leg start. An attached Stryker leg that queued two hours behind a detached gremlins run would otherwise poison its median for five runs.
- **Dispatch ETA on the record:** eta_minutes, eta_basis and workers sit on the DetachedRun record in local.toml, not in mutation-timing.json. They are written once per dispatch next to fields the record already holds, so they are not high-churn samples (the locked decision's concern). Status keeps working without a second file. Samples stay in the new store as locked.
- **Pooled fallback weighted by throughput:** the host-wide fallback is Σmutants/Σminutes, not the median of package rates. Weighting by throughput stops a 10-mutant package from setting the rate for a 3k-mutant one.
- **Round once:** per-package minutes are summed unrounded and rounded to 5 once. A non-zero total below 2.5 min shows ~5. Rounding each package inflates the total, and ~0 for real work is false.
- **Uncounted package:** a package that fails to parse gives a partial ETA labelled "excludes N uncounted package(s)", rather than suppressing the ETA. The rest of the leg's estimate is still true, and the label keeps it honest.
- **Corrupt store:** the next record resets it, so it heals. A newer-version store is never overwritten, because an older binary must not destroy data it cannot read.
- **Tracked store:** writes are refused when git tracks the file. Ignoring that would dirty the measured tree on every verify.
- **No file lock:** writes use temp + rename, and a concurrent writer can lose one sample. A lock adds a stale-lock failure mode, which is worse than one lost sample.
- **Cap 20 per key:** the rate uses only 5 samples, but dedupe-by-run needs memory past the window.
- **Host key:** the host is the gremlins adapter's AdapterHost, or "local". At collect it is rec.Host, never tuning.FellBackFrom or today's grant, so a fallback run cannot land in helicon's history.
- **--skip-mutation does not probe:** it names the first grant as "not probed" instead of calling Configured(skip=false). A skip run must not open SSH or print pool notices. The cost is that the worker-mismatch comparison can read "not probed".
- **Status elapsed on the laptop clock:** elapsed is measured from DispatchedAt (or a past --at) on the laptop clock, not from a host start stamp. The host has no start stamp in RunStatus, and mixing the two clocks brings in skew.
- **Stryker.NET included:** it gets tool-qualified keys (`stryker-net:<dir>`) so the two never share history. It goes through the same launcher, so lock-wait handling is free.
- **Gremlins config file:** a project .gremlins.* file only produces a note. Interpreting its operator config was rejected: no criterion asks for it, and parsing gremlins' config is a second source of truth.
- **Prompt not edited:** assets/prompts/verify.md:40 ("estimate from the mutant-site count") is left alone. Pointing agents at `--skip-mutation` as a preview would rewrite tests.json and the verify.toml skeleton, and no criterion requires the prompt change.
- **Shared verify.go:** the wave-4 tasks t-9..t-12 all hook internal/cmd/verify.go. They stay parallel by real dependency, with logic in separate files and only call-site hooks in verify.go. I did not add artificial serialization edges.
- **Small gitignore task:** t-7 is under the size threshold but kept separate, so R17 has a single owner whose contract fails when the ignore line goes missing.
