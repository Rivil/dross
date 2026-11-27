# verify-eta — panel synthesis

## Scores

Scale 1–5. Every claim used below was checked against the tree; corrections are listed after the table.

| Dimension | risk (12 tasks / 4 waves) | mvp (5 tasks / 3 waves) | verification (10 tasks / 5 waves) |
|---|---|---|---|
| Criteria coverage | 5: 11/11. It is the only draft that keeps Stryker lock-wait out of c-11's samples and keeps an old binary from wiping a newer store. | 4: 11/11, but c-11 leaves out Stryker.NET, and c-8 is buried inside a 7-criterion task. | 4: 11/11, but c-11's wall time includes the host-lock wait (see D2), which poisons the median the criterion relies on. |
| Test-contract specificity | 5: exact values throughout (0.932070875 s, Rows 3 vs total 2, 3600 s hold → 120 s leg), and position-set diffs for c-5. | 3: concrete, but few tests are named, the c-5 proof is a count only, and status/record contracts are lumped into one task. | 5: every contract is a named test with exact inputs. The per-construct table is hand-authored (CLAUDE.md rule 6 risk). |
| Granularity | 3: t-1 is 16 fixture files, t-6 and t-12 are 5 files each, and t-12 spans internal/verify and internal/cmd. Otherwise tasks are well sized with one owner per risk. | 2: t-4 covers 7 criteria, and t-5 mixes record + status + gitignore over 5 files. Too coarse to review one task at a time. | 4: sizes are clean. The block builder (t-7) is split from the wiring (t-8), which costs a wave but keeps both small. |
| Wave correctness | 4: real dependencies only, with 4 tasks running in parallel in wave 4. The cost is four parallel edits to internal/cmd/verify.go. | 3: the 3 waves are correct, but parallelism comes from coarseness, not structure. | 3: 5 waves. t-7 does not need t-3 (workers is a parameter), and gitignore waits on the store constant. That makes the graph deeper than its dependencies require. |

**Skeleton: risk.** It is the only draft whose design survives two facts verified in the tree. First, an attached remote leg blocks on the host lock (`launcher.go` `launcherHold` + 5-minute heartbeat), so verification's runPlanned-wrapped wall time records queue time as leg time. Second, gremlins counts string `+` and const-initializer `+` (ceiling report: line 32 rows KILLED, line 13 rows NOT COVERED), and recursion behaviour is unverified, so only a recorded oracle with an edges fixture, not hand-authored tables, can settle what "whole-package" means for c-1/c-5.

Verified facts and corrections that shape the merge:
- `forbiddenInCmd` (internal/cmd/boundary_test.go:49) bans `go/ast`, `encoding/json` and `BurntSushi/toml` from non-test cmd files. All three drafts already respect this: the counter goes in internal/mutation and the store in its own package.
- `mutants_total` excludes NOT COVERED (ceiling: total 4, 14 rows; gremlins_pkg_report.json: total 2, 3 rows, elapsed 0.932070875). All three drafts agree a sample's mutants = raw rows.
- `mutationcfg.Configured(skip=true)` returns `nil, Tuning{}` (mutationcfg.go:218), so `--skip-mutation` knows no host today.
- `collectDetachedFrom` calls `finishVerify` (verify.go:832) before `ClearDetachedRun` (:837), so a failed finish leaves the record for a re-collect of the same RunID. That is the real c-9 path.
- **All three drafts miss a companion file:** `TestEveryPathShapedFieldIsDeclared` (internal/cmd/pathfence_fields_test.go:224) fails on any new json/toml-tagged string field that is not filed in `internal/cmd/testdata/pathfence_scan/not_paths.txt` (or in `pathfence.Fields()`). New store sample `Run` ids and `DetachedRun.ETABasis` both trigger it. I added it to two tasks' file lists, marked `[judge: companion]`. This adds a file, not a task.
- Risk's t-11 cites a `statusNow()` seam, and no such seam exists. The status task must add one (verification's "nowFn seam").
- Verification's note that t-8 "shifts ARCHITECTURE.md's store.go:197" is wrong. Fields added inside `DetachedRun` leave `type DetachedRun struct` on line 197.
- The local `gremlins --version` prints `dev`, not the pinned v0.6.0, so t-1's oracle has to be recorded on helicon.

## Merged plan

```
Phase verify-eta — 13 tasks across 4 waves

Wave 1
  t-1  Record gremlins oracle reports for site fixtures   [risk + verification]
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
       desc:     Standalone fixture module. parity/ exercises every default-enabled operator
                 and is 100% covered, with no switch-case conditions and no const arithmetic
                 (both land NOT COVERED). edges/ holds the walk edge cases: subpackage, testdata
                 dir, build-tagged file, generated file, nested module, string `+`, unary `-`,
                 `++`/`--`. It also holds the disabled-operator negatives `x+=1`, `a&&b`, `!x`,
                 `a&b`, `^x` [verification]. Run REAL gremlins once per package and commit both
                 reports, OPERATORS (from `gremlins unleash --help`) and a sha256 of the sources.
       covers:   c-5
       contract: parity.gremlins.json mutator_statistics keys != exactly the OPERATORS set, or
                 any key == 0 → TestSiteOracleCoversEveryDefaultOperator fails;
                 parity report mutants_not_covered > 0 OR mutants_not_viable > 0 OR
                 rows != mutants_total → TestSiteOracleParityFullyCovered fails [verification
                 adds the not_viable and rows==total clauses];
                 a fixture .go file edited without regenerating (sha256 != SOURCES.sha256) →
                 TestSiteOracleFresh fails naming the file;
                 edges report holds no row on the disabled-operator negative lines;
                 fixture test names unique repo-wide (TestNoTestLost) and gofmt-clean.
       depends:  —
       precond:  `gremlins --version` == the helicon pin (memory: v0.6.0). The local binary
                 reports `dev`, so record on helicon and fetch the reports back, and say which
                 in the commit body. `go test -cover ./parity` reports 100.0% before recording
                 [verification]. No expected counts written from memory.

  t-2  Add rate model and ETA estimator   [risk + verification + mvp]
       files:    internal/mutationtiming/estimate.go,
                 internal/mutationtiming/estimate_test.go
       desc:     Pure, no I/O. Sample{Run, At, ElapsedSec, Mutants, Workers}, LegSample{Run, At,
                 WallSec}. EstimateGremlins(host, workers, []PackageSites, history) → per-package
                 lines + total + ETA (5-min) + basis, which always travel together.
                 EstimateLeg(host, legKey, history) → Stryker duration-only ETA. Render() emits
                 the block.
       covers:   c-2, c-4, c-10, c-11
       contract: rate = median mutants/min of the LAST 5 valid samples ordered by At (6 samples,
                 oldest a 1000/min outlier → ignored; shuffled input → same); [10,20] → 15;
                 [10,10,100] → 10, not the mean [mvp];
                 ElapsedSec ≤ 0 or Mutants ≤ 0 never a rate: a package with only such samples →
                 "host-wide rate, no history for <pkg>", never Inf/NaN/0-min;
                 pooled fallback = Σmutants/Σminutes over each package's last-5 valid samples
                 (2-package fixture → exact rate);
                 host with zero valid samples → HasETA=false, "no ETA - first run on <host>",
                 counts still rendered; another host's samples are never borrowed;
                 property test: every line containing "ETA ~" also contains "basis:" naming
                 host, rate source and prior-run count (distinct Run ids: r-1..r-3 across two
                 packages → "3 prior runs", not sample count [verification]);
                 a Block with minutes > 0 and an empty basis renders no "ETA ~" line
                 (TestRenderNeverPrintsETAWithoutBasis [verification]);
                 golden render: one line per package, a total line, then the ETA+basis line
                 [verification];
                 0-site package renders "0 sites", adds 0, triggers no fallback note;
                 total = Σ unrounded minutes, rounded once (3 × 1.4 min → ~5, not ~15); 7 → 5,
                 8 → 10, 12.4 → 10, 12.6 → 15 [mvp + verification]; non-zero total < 2.5 → ~5;
                 Workers 6 vs run 8 → basis names both; equal → no mention; Workers 0 excluded;
                 minutes equal the unscaled estimate [verification];
                 package with a count error excluded from total, basis "excludes 1 uncounted
                 package";
                 EstimateLeg = median of last 5 walls: 40m, 44m, 90m → ~45m [verification],
                 basis "<host>, 3 prior legs, no site count"; zero valid → "no ETA".
       depends:  —

  t-3  Expose gremlins per-package timings and workers   [risk + mvp + verification]
       files:    internal/mutation/gremlins.go,
                 internal/mutation/gremlins_test.go
       desc:     Gremlins.Timings []PackageTiming{Package, ElapsedSec, Rows}: rows of every
                 status counted before DropInapplicable. Run and Collect set it through one
                 helper and clear it at the top, like Unmeasured. EffectiveWorkers() is the
                 value buildUnleashArgs passes as --workers.
       covers:   c-3
       contract: TestCollectMatchesRunForTheSameReports extended: identical reports → identical
                 Timings from Run and Collect;
                 gremlins_pkg_report.json → ElapsedSec 0.932070875 and Rows 3 (not total 2);
                 one NOT VIABLE row + one DropInapplicable row → both in Rows;
                 missing/unreadable report → no Timing; all-NOT-COVERED package still yields one;
                 a second call over fewer packages leaves no stale Timing;
                 Remote Cores=12 → EffectiveWorkers 6 == argv --workers; Workers=3 → 3 in both.
       depends:  —

  t-4  Measure Stryker leg wall time excluding lock wait   [risk]
       files:    internal/mutation/launcher.go,
                 internal/mutation/stryker.go,
                 internal/mutation/stryker_net.go,
                 internal/mutation/launcher_lock_test.go,
                 internal/mutation/stryker_test.go
       desc:     Launcher stamps hold-granted time. Stryker and StrykerNet implement
                 LegTimer.LegWall() (time.Duration, bool) = return − max(run start, hold granted)
                 behind a clock seam. ok=false for ReuseReport, error return, and before any Run.
       covers:   c-11
       contract: fake hold blocks 3600 s then grants, tool runs 120 s → LegWall == 120 s, not
                 3720 s;
                 ReuseReport=true → ok=false; Run error → ok=false; local (no hold) → tool time;
                 table test over Stryker and StrykerNet.
       depends:  —

Wave 2
  t-5  Add per-host timing store with degradation   [risk + verification]
       files:    internal/mutationtiming/store.go,
                 internal/mutationtiming/store_test.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt   [judge: companion]
       desc:     File const ".dross/mutation-timing.json" (exported so t-8 binds to it).
                 {version:1, hosts:{<host>:{packages:{<pkg>:[Sample]}, legs:{<tool>:<dir>:
                 [LegSample]}}}}. Load returns history + condition (absent/corrupt/newer/tracked/
                 ok). RecordPackages/RecordLeg dedupe on (host, key, run id), cap 20 newest per
                 key, write temp+rename. File each new string field in not_paths.txt.
       covers:   c-3, c-6, c-9
       contract: RecordPackages for r-1 twice → one sample per package; with r-2 → two;
                 r-1 saved, store reloaded from disk, r-1 recorded again → still one
                 (TestStoreDedupSurvivesReload [verification]);
                 25 samples → 20 newest by At retained;
                 truncated JSON → empty history + ErrCorrupt, no panic; next Record resets it;
                 version 2 file → ErrNewerVersion; Record refuses, sha256 unchanged;
                 file tracked in git → Record refuses, file unchanged, Load still reads;
                 absent → empty, no error;
                 injected write failure → original bytes intact, no *.tmp left;
                 helicon and local samples round-trip without bleeding across hosts
                 [verification]; stryker:web not returned for "." or stryker-net:web;
                 TestEveryPathShapedFieldIsDeclared stays green with the new fields filed.
       depends:  t-2

  t-6  Count gremlins mutant sites with go/ast   [risk + verification + mvp]
       files:    internal/mutation/sitecount.go,
                 internal/mutation/sitecount_test.go
       desc:     CountSites(projectRoot, pkg) walks pkg the way t-1's oracle shows gremlins does.
                 It skips _test.go, testdata/, vendor/, _/. dirs and nested modules, follows the
                 oracle on build-tagged and generated files, and counts `+` syntactically
                 (strings included). Returns sites, per-op counts and positions, or a file:line
                 error, never a partial count. GremlinsPackages(files) wraps
                 packagesFromFilesFn. A project .gremlins.y[a]ml/.toml → note.
       covers:   c-1, c-5, c-6, c-10
       contract: CountSites(./parity).Sites == parity.gremlins.json mutants_total (c-5);
                 (file, line, col, op) set for ./edges == edges.gremlins.json rows exactly. A
                 testdata/nested-module site counted, a missing operator, or unary `-` as
                 ARITHMETIC_BASE shows as a named diff, not a count mismatch;
                 dropping the second site a `<` yields (BOUNDARY+NEGATION) fails even if totals
                 match [verification];
                 one syntactically broken file → error naming file:line, Sites unknown;
                 operators only in x_test.go → 0 [mvp + verification];
                 empty / type-decls-only package → 0 sites, nil error (c-10);
                 GremlinsPackages([README.md, assets/prompts/x.md, a/x_test.go, b/y.go]) ==
                 DetachSteps' packages for the same list;
                 .gremlins.yaml at root → note returned; absent → none.
       depends:  t-1

  t-7  Carry leg wall time onto LanguageRun   [verification, sourced per risk]
       files:    internal/verify/verify.go,
                 internal/verify/legwall_test.go
       desc:     RunScoped copies a LegTimer adapter's LegWall onto LanguageRun.Wall
                 (time.Duration, json:"-") on success only. tests.json schema unchanged.
       covers:   c-11
       contract: stub LegTimer reporting 754 s on a successful leg → that leg's Wall == 754 s; a
                 second leg gets its own; ok=false or Error set → Wall zero;
                 Save/Load of Tests has no "wall" key (TestLegWallNotSerialized) and existing
                 tests.json goldens stay byte-identical.
       depends:  t-4

Wave 3
  t-8  Gitignore the mutation-timing store   [risk + verification]
       files:    internal/cmd/gitignore.go,
                 internal/cmd/gitignore_test.go,
                 .gitignore
       desc:     Add mutationtiming.File to drossIgnoreEntries with its reason, and the same
                 line to the repo's .gitignore.
       covers:   c-3
       contract: ensureDrossGitignore on a fresh repo → `git check-ignore -q
                 .dross/mutation-timing.json` exits 0; a second call is byte-identical;
                 the repo's own .gitignore covers the path;
                 the entry equals mutationtiming.File, so renaming the store without the ignore
                 fails (TestTimingIgnoreEntryMatchesStoreFile [verification]).
       depends:  t-5

  t-9  Print ETA block before gremlins dispatch   [risk + verification]
       files:    internal/cmd/verify_eta.go,
                 internal/cmd/verify_eta_test.go,
                 internal/cmd/verify.go,
                 internal/localstore/store.go,
                 internal/localstore/detached_test.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt   [judge: companion]
       desc:     Before RunScoped (attached) and before dispatchDetached (--detach), build the
                 block. Packages come from GremlinsPackages, counts from CountSites, history from
                 Load. Host = AdapterHost(gremlins) or "local"; workers = EffectiveWorkers. Every
                 degradation is one `note:` line. dispatchDetached stores eta_minutes, eta_basis
                 and workers on DetachedRun (omitempty), per D1. File eta_basis in not_paths.txt.
       covers:   c-1, c-2, c-4, c-6, c-7
       contract: attached: block lines already in the output when the fake adapter's Run is
                 entered;
                 --detach: block printed before the detachSpawn seam is called; the record
                 carries eta_minutes/eta_basis equal to the printed ones and workers == argv
                 --workers (TestDispatchStampsETAOnRecord [verification]); a first-run estimate
                 stores no eta_minutes;
                 localstore: ETA fields survive Record/Find, and a record without them loads with
                 zero values [verification];
                 unparseable file → exactly one `note:` naming file:line, adapter still invoked,
                 RunE error/exit identical to a parseable tree;
                 corrupt mutation-timing.json → one note, counts printed, dispatch proceeds, exit
                 unchanged;
                 FellBackFrom="helicon" (adapters local) → basis names local, helicon history
                 unused; history only on helicon, run local → "no ETA - first run on local".
       depends:  t-2, t-3, t-5, t-6
       precond:  new test names unique repo-wide (TestNoTestLost) [mvp]; scoped `go test
                 ./internal/cmd -run 'VerifyETA'` locally; full package via remote `dross test`
                 (internal/cmd hangs under laptop memory pressure).

Wave 4
  t-10 Record gremlins timings after run and collect   [risk + verification]
       files:    internal/cmd/verify_timing.go,
                 internal/cmd/verify_timing_test.go,
                 internal/cmd/verify.go
       desc:     After a successful attached RunScoped, RecordPackages(Timings) under
                 AdapterHost/"local" with a minted run id and EffectiveWorkers. In
                 collectDetachedFrom, record AFTER the exit≠0/no-report refusal and BEFORE
                 finishVerify, under rec.Host, rec.RunID, rec.Workers. A store error is one note
                 line, never an exit code.
       covers:   c-3, c-6, c-9
       contract: attached run with fake Timings → samples under the adapter's host; the next
                 verify's block shows "1 prior run" for that package;
                 collect of r-7 on helicon (elapsed 120 s, 240 rows) → one helicon sample, Mutants
                 240, workers == rec.Workers, even when today's grant points elsewhere. The next
                 block for helicon prints "per-package history, 1 prior run" at 2 min / 120
                 rows [verification];
                 collect, re-insert the same DetachedRun, collect again → one sample per package
                 (c-9);
                 exitResultsFailed collect → zero samples;
                 store unwritable (newer-version file, read-only .dross, or path is a directory)
                 → one note line, exit code, tests.json and record clearing unchanged.
       depends:  t-3, t-5, t-9
       precond:  test names unique (TestNoTestLost); scoped `-run` locally; full internal/cmd
                 via remote `dross test`.

  t-11 Print ETA block under --skip-mutation   [risk + mvp + verification]
       files:    internal/cmd/verify_eta_skip_test.go,
                 internal/cmd/verify.go,
                 internal/cmd/verify_eta.go
       desc:     Under --skip-mutation, resolve adapters via configuredAdaptersFn(skip=false)
                 only to name host and workers, never Run (provisional per D4; resolution
                 failure → one note, host "local"). Print the same block with a "would mutate"
                 header. Dispatch nothing.
       covers:   c-8, c-6
       contract: --skip-mutation over the same tree, store and host renders the same package /
                 sites / ETA lines as the --detach block (line compare, header excepted);
                 detachSpawn and every adapter Run stubbed to t.Fatal, never fire;
                 corrupt store + parse-broken package → returns nil and still writes verify.toml
                 (TestVerifyCorruptTimingKeepsExitCode [verification]);
                 resolution error → one note, host local; tests.json still lists the files as
                 skipped.
       depends:  t-9
       precond:  test names unique; scoped `-run` locally; full package via remote `dross test`.

  t-12 Show elapsed beside dispatch ETA in status   [risk + verification + mvp]
       files:    internal/cmd/verify.go,
                 internal/cmd/verify_status_test.go,
                 internal/localstore/detached_test.go
       desc:     Add a statusNow seam (none exists today). printDetachedStatus prints
                 "elapsed <d> of ETA ~<x> (<basis>, stated at dispatch)" from the record. Elapsed
                 = statusNow − max(DispatchedAt, past ScheduledFor), on the laptop clock. Also
                 printed when the host does not answer, labelled recorded.
       covers:   c-7
       contract: running, DispatchedAt = now−47m, eta 100 → "elapsed 47m" and "ETA ~1h40m";
                 elapsed > ETA → "past ETA ~1h40m";
                 host unreachable → ETA + elapsed printed beside "(recorded — … did not answer)";
                 pre-phase record TOML (no eta fields) → "no ETA was stated at dispatch", no
                 panic;
                 future --at → no elapsed; first-run record → "no ETA (first run on <host>)";
                 a finished run prints no ETA line [mvp].
       depends:  t-9
       precond:  scoped `-run 'VerifyStatus'` locally; full package via remote `dross test`.

  t-13 Estimate and record Stryker leg wall times   [risk]
       files:    internal/cmd/verify_eta.go,
                 internal/cmd/verify_eta_stryker_test.go,
                 internal/cmd/verify.go
       desc:     The block gains one line per Stryker / Stryker.NET leg from EstimateLeg, keyed
                 host → "<tool>:<workdir or .>". After RunScoped, RecordLeg for each leg with
                 Wall > 0 and no Error.
       covers:   c-11
       contract: 3 legs for helicon/stryker:web → "stryker (web) on helicon: ETA ~… basis:
                 helicon, 3 prior legs, no site count"; none → "no ETA";
                 stryker:api or another host's history not used for stryker:web;
                 Stryker ETA line precedes that leg's Run marker [verification];
                 Error set → nothing recorded; --reuse-report → nothing recorded and its line
                 says it reuses a report;
                 Wall 45m → one LegSample 2700 s under helicon / stryker:web;
                 stryker-net keyed apart from stryker for the same workdir.
       depends:  t-2, t-5, t-7, t-9
       precond:  test names unique; scoped `-run` locally; full internal/cmd via remote
                 `dross test`.
```

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 per-package counts + total before dispatch | t-6, t-9 (render: t-2) |
| c-2 ETA with host, rate source, prior-run count | t-2, t-9 |
| c-3 record by host, next estimate reads back | t-3, t-5, t-8, t-10 |
| c-4 no-history fallback; never an ETA without basis | t-2, t-9 |
| c-5 go/ast count == gremlins mutants_total | t-1, t-6 |
| c-6 parse failure / bad history → one-line note, exit unchanged | t-5, t-6, t-9, t-10, t-11 |
| c-7 status shows elapsed beside dispatch ETA | t-9 (persist), t-12 (show) |
| c-8 --skip-mutation prints the same block, no dispatch | t-11 |
| c-9 collect twice → one sample | t-5, t-10 |
| c-10 zero-site package; zero sample never a rate | t-2, t-6 |
| c-11 Stryker duration-only ETA + recorded leg wall | t-2, t-4, t-7, t-13 |

11/11 covered.

## Disagreements

**D1: Where the dispatch-time ETA lives (for c-7)**
- risk and verification: `eta_minutes`, `eta_basis` and `workers` go on the `[[detached_run]]` record in local.toml, written once by the existing `RecordDetachedRun` at dispatch and cleared at collect.
- mvp: they go in mutation-timing.json under `runs -> run_id -> {host, eta_min, basis, workers}`, because local.toml is tamper-guarded and the locked decision keeps timing data out of it.
- **Conflict with locked `throughput_store`:**
  - Neither option contradicts the choice text. The choice text only says *samples* live in mutation-timing.json keyed host -> package -> samples. Both options keep samples there.
  - The record option is a tension with the decision's *why* ("keeps high-churn data out of tamper-guarded local.toml") only if a dispatch ETA counts as high-churn. It does not: it is one value per dispatch, in a write that already happens.
  - "Tamper-guarded" is the gate layer's `tamper-guard` (internal/gate/override.go:166). It refuses *agent tool-call* writes to local.toml. CLI writes through localstore are unaffected.
  - The mvp option adds a top-level `runs` section that the locked key shape doesn't describe. That extends the decision rather than breaking it. It also makes the status line depend on a file c-6 says may be corrupt, and the entries are never cleared.
- **Default: the record (risk + verification).** Status survives a corrupt timing store, the record is already cleared at collect, and rec.Workers sits beside rec.Host for t-10.
- **Why it matters:** this is the only place the phase touches local.toml. It adds a `not_paths.txt` row for `eta_basis`. If the user reads the decision's why as "no new fields in local.toml at all", the default flips to mvp's `runs` section, and t-9/t-12 move to mutationtiming.

**D2: Source of the Stryker leg wall time, and where it is carried**
- risk: the launcher stamps hold-granted time; LegWall = return − max(start, granted); ReuseReport and error give ok=false.
- verification: RunScoped wraps `runPlanned` with a nowFn. The tree shows this includes the host-lock wait, because an attached leg blocks in `launcherHold` with a 5-minute heartbeat.
- mvp: an adapter `Stryker.Elapsed` whose start point is unspecified.
- On carriage:
  - risk puts `WallSeconds` on LanguageRun with `json:"wall_seconds,omitempty"`, which adds a field to committed tests.json on every successful Stryker leg.
  - verification uses `json:"-"`.
- **Default:** risk's source (t-4) and verification's non-serialized carriage (t-7).
- **Why it matters:** a leg that queued 2 h behind a detached gremlins run would poison the median for 5 runs, and a tests.json schema change is a committed-artefact change no criterion asks for.

**D3: Shape of the c-5 proof, and what "whole package" means**
- risk: a standalone fixture module recorded from real gremlins. A parity package checks count == mutants_total. An edges package checks exact (file, line, col, op) set equality over recursion, testdata, nested module, build tags, generated files, string `+` and unary `-`. A sha256 freshness guard sits on top.
- verification: a single in-module fixture with multiset equality, a fixture-validity guard, and a hand-authored per-construct table.
- mvp: a single fixture, count == mutants_total plus row count, and a fixture guard. It assumes "the package dir's non-_test files".
- **Default:** risk's oracle structure, with verification's validity clauses and negative constructs moved into the oracle.
- **Why it matters:**
  - Whether gremlins' per-package `./dir` argument recurses into subdirectories is unverified in-tree (no gremlins source locally; the binary is `dev`). mvp and verification hard-code "no recursion". If gremlins does recurse, c-1's whole-package count is wrong for every package with subpackages, and a single flat fixture can't detect it.
  - The ceiling report shows gremlins counts string `+` and const-initializer `+`, so a type-aware counter would also be wrong. Hand-authored tables risk encoding exactly that kind of belief.

**D4: Host resolution under --skip-mutation**
- risk: no probe. It names the first grant "not probed" and falls back to local with no grant, because a skip run must not open SSH or print pool notices.
- mvp and verification: `configuredAdaptersFn(skip=false)` to name host and workers, never Run, with failure becoming a note.
- **Default: probe (mvp + verification).** c-8 requires "the same … ETA block". An unprobed first grant names a host the real run might fall back from, which gives a different basis and history.
- **Why it matters:** the probe makes `--skip-mutation` open an SSH connection and can print pool/fallback notices. Offline use degrades to a note plus "local". If the user wants skip runs network-silent, flip to risk's option and accept that the worker comparison reads "not probed".

**D5: Package home for the store and estimator**
- risk: new `internal/mutationtiming` (estimate.go + store.go).
- mvp: `internal/verify/eta.go`, one file, with no new package or import edge.
- verification: new `internal/eta` (store, estimate, render).
- All three keep JSON out of internal/cmd, as forbiddenInCmd requires.
- **Default:** `internal/mutationtiming` (skeleton).
- **Why it matters:** low stakes. mvp's choice puts the store inside internal/verify, already a large package, and couples timing to the tests.json model. A dedicated package keeps the pure estimator testable without verify's fixtures.

**D6: Store failure semantics**
- risk: Load returns a classified condition (absent/corrupt/newer/tracked). Record refuses to overwrite a newer-version file or a git-tracked file. A corrupt file resets on the next write.
- mvp: corrupt → empty + note, nil error; overwritten on the next record.
- verification: corrupt → Load *error* naming the path, which cmd turns into a note.
- **Default:** risk's.
- **Why it matters:** all three satisfy c-6's "one-line note". Only risk's stops an older binary from wiping a newer one's history, and only risk's refuses to dirty the measured tree when the file is tracked. Neither is in a criterion, so the user may judge them gold-plating.

**D7: Stryker.NET in c-11 scope**
- risk and verification: included, keyed `stryker-net:<dir>`, separate from `stryker:<dir>`.
- mvp: excluded. c-11 and `stryker_legs` name barktime and FeastAhead, which are JS, and .NET would add two files with no named consumer.
- **Default: include.** The locked decision says "Stryker legs", StrykerNet goes through the same launcher, and the table test in t-4 covers it at almost no cost.
- **Why it matters:** excluding it leaves a .NET leg with no ETA line, which is silently inconsistent with the block's promise.

**D8: Granularity and wave shape**
- risk: 12 tasks / 4 waves. Gitignore is a standalone wave-1 task. Block build and wiring are one task. Four parallel wave-4 tasks all edit verify.go.
- mvp: 5 tasks / 3 waves. Gitignore, recording and status are folded into one task.
- verification: 10 tasks / 5 waves. Block builder and wiring are split. Gitignore depends on the store constant.
- **Merged result: 13 tasks / 4 waves.** It keeps risk's shape, with two changes:
  - risk's 5-file, two-layer t-12 is split so the internal/verify piece becomes its own wave-2 task (t-7, after verification's t-4).
  - Gitignore moves to wave 3 so it can bind to `mutationtiming.File` (verification's parity contract). Nothing depends on it, so this costs no depth.
- verification's build/wire split was not adopted. The skeleton's t-9 is 6 files once the companion is added, but stays one feature.
- **Why it matters:** wave 4's four parallel edits to internal/cmd/verify.go (t-10..t-13) will conflict at merge unless each keeps to call-site hooks, with logic in its own file, as risk prescribes. mvp's coarseness avoids that, but makes the per-task review gate meaningless.

**D9: Project gremlins config file**
- risk: a project `.gremlins.y[a]ml/.toml` makes CountSites return a note ("site count assumes gremlins default operators").
- mvp and verification: no handling. verification notes that none exists in this repo and that buildUnleashArgs passes no operator flags (confirmed).
- **Default:** keep the note, in t-6.
- **Why it matters:** in another repo with a gremlins config, c-1's counts would silently miscount. The note costs one stat call. Interpreting the config was rejected by risk as a second source of truth.

**Not divergences** (all three agree):
- A sample's mutants = raw report rows.
- Per-package elapsed comes from the report's `elapsed_time`, not shell timing.
- The pooled fallback is Σ/Σ.
- Rounding floors any non-zero total at 5.
- Status elapsed uses the laptop clock from DispatchedAt.
- No edit to `assets/prompts/verify.md:40`. verification flags it as a follow-up for routing. It is not planned here.
