# stryker-sveltekit-paths: verification-lens draft

Lens: each criterion's ideal test contract is written first, and each task is the smallest change that makes its contract satisfiable. Contracts name the test, the input and the specific surface that turns red.

```
Phase stryker-sveltekit-paths: 8 tasks across 4 waves

Wave 1
  t-1  Escape every glob metachar in --mutate
       files:    internal/mutation/stryker.go,
                 internal/mutation/stryker_test.go,
                 internal/mutation/escape_oracle_e2e_test.go (new)
       covers:   c-1, c-6
       depends:  —
       precond:  {run = "grep -q \"createSplitter(',')\" internal/mutation/testdata/ts-project/node_modules/@stryker-mutator/core/dist/src/stryker-cli.js"}
                 (confirms Stryker splits --mutate on commas, the premise for the comma refusal)
       description:
         Extend escapeGlobMeta beyond [ ]: `*`→`[*]`, `?`→`[?]`, `{`→`[{]`, `}`→`[}]`, and `(`/`)`→`[(]`/`[)]`
         when the `(` follows an extglob introducer (@ ! + ? *) or sits in the wrapped final segment.
         A leading `!` gets a `./` prefix. The final segment is wrapped in `@(…)` whenever the path was
         rewritten. Plain `(group)` dirs, spaces, a bare `@` and paths with no metachars stay byte-identical.
         A path containing `,` is refused with a named error, because Stryker splits --mutate on commas.
         Export the shape table as a package-level test var (routeShapes) for t-7 to reuse.
       contract:
         - TestStrykerEscapeEveryRouteShape (table over routeShapes): [slug], [[lang]], [...rest],
           (group)/+layout.ts, +page.server.ts, +server.ts, +page@(group).svelte, {curly}, star*, q?,
           bang!, at@ and "with space" each map to a pinned escaped form. A drift names the row.
         - TestStrykerEscapeSurvivesNpmArgQuoting (extended): every rewritten row contains a char from
           npm's quote set /[\t\n\r "#$&'()*;<>?\\`|~]/. Every unrewritten row contains none of
           `[]{}*?`. A row that `sh -c` could glob or brace-expand back to the raw path fails here.
         - TestStrykerRefusesCommaPath: runArgs(["src/a,b.ts"]) returns an error naming the path and
           "comma" and builds no argv. A silent split into two globs fails it.
         - TestStrykerEscapedGlobsMatchUnderStrykersMinimatch (node-gated, t.Fatal under
           DROSS_REQUIRE_E2E): for every shape, node loads the minimatch that @stryker-mutator/core
           resolves and applies Stryker's own transform (normalizeFileName(path.resolve(p)),
           dot:false, leading-`!` negation check). The escaped glob must match the literal file and
           must NOT match its decoy sibling (`[slug]` vs `s`, `{curly}` vs `curly`, `star*` vs
           `starX`, `q?` vs `qX`, `+page@(group).svelte` vs `+pagegroup.svelte`).
         - c-6 guard: TestStrykerPlainPathsAreUnchanged, TestRunArgsWithNoRangesIsUnchanged,
           TestRunArgsEmitsLineRanges and the `(app)` row of TestStrykerEscapeIsSinglePass stay green
           with NO edits. Over-reach into ordinary paths reds them.

  t-2  Carry node helper scripts over launcher stdin
       files:    internal/mutation/launcher.go,
                 internal/mutation/launcher_test.go
       covers:   c-3
       depends:  —
       precond:  {run = "printf 'exec cat\\nhello\\n' | bash -s | grep -qx hello"}
                 (bash -s hands the rest of its stdin to the exec'd process, which is the remote transport premise)
       description:
         Add Launcher.toolCmdStdin(argv, payload, local), the stdin-carrying twin of toolCmd. Locally
         (and under a docker Prefix) it sets cmd.Stdin = payload. Remotely it appends payload after the
         ScriptAll stdin, whose final line is `exec 'node' '-'`, so the exec'd node reads the rest of
         ssh's stdin. Same ensurePushed/ensureRestored gates as toolCmd. node's argfence rule
         ("only positional is the literal -") still holds.
       contract:
         - TestLauncherStdinPayloadLocal: cmd.Stdin yields the payload byte-for-byte, and argv is exactly
           what the local builder returned.
         - TestLauncherStdinPayloadFollowsTheExecLine: the recorded ssh stdin has the payload exactly
           once, and only after the `exec 'node' '-'` line. A payload placed before the exec, or
           duplicated, fails.
         - TestLauncherStdinPayloadReachesTheExecdProcess: the generated remote stdin is piped through a
           LOCAL `bash -s` (Workdir = t.TempDir(), PATH fronted by a fake `node` that cats stdin).
           stdout must equal the payload. A payload line `touch $MARKER` must leave no marker, which
           proves bash did not execute payload lines.
         - TestLauncherStdinCallSharesPushAndRestore: toolCmdStdin then toolCmd records
           push → restore → helper ssh → tool ssh, with push and restore issued once.

  t-3  Write the Stryker scope helper script
       files:    internal/mutation/strykerscope_js.go (new),
                 internal/mutation/strykerscope_js_e2e_test.go (new)
       covers:   c-3, c-2
       depends:  —
       precond:  {run = "test -f internal/mutation/testdata/ts-project/node_modules/@stryker-mutator/core/dist/src/config/config-reader.js"}
                 {run = "test -f internal/mutation/testdata/ts-project/node_modules/picomatch/package.json"}
       description:
         Add strykerScopeScript as a Go raw-string const (never a .js file: TestDetectLanguagesDrossRootIsGoOnly).
         It reads a `const __dross = {files}` prelude, resolves @stryker-mutator/core via its exported
         ./package.json and imports dist/src/config/config-reader.js by file URL. It calls
         loadOptionsFromConfigFile with a stub logger that writes to stderr, takes defaults from
         @stryker-mutator/api/core's strykerCoreSchema, and resolves picomatch from the workdir, then
         through vitest/vite. Patterns are applied in order (positive unions, `!` clears) on absolute
         paths with dot:false, with any `:range` suffix stripped. stdout carries exactly one JSON object:
         {mutate, excluded:[{file,reason,config}], defaults} or {error:{message}} with exit 2.
       contract (all node-gated, t.Fatal under DROSS_REQUIRE_E2E; each case is a t.TempDir project with
       node_modules symlinked to the fixture's):
         - TestStrykerScopeHelperHonoursConfigNegations: mutate ["src/**/*.ts","!src/lib/generated/**"].
           src/routes/[slug]/+page.ts → mutate. src/lib/generated/x.ts → excluded{config}.
           scripts/b.ts (no positive match) → excluded{config, config:"stryker.conf.json"}.
         - TestStrykerScopeHelperAppliesPatternsInOrder: ["src/**/*.ts","!src/gen/**","src/gen/keep.ts"]
           → src/gen/keep.ts is mutated. A set-difference implementation fails.
         - TestStrykerScopeHelperStripsRangeSuffix: ["src/a.ts:1-3"] → src/a.ts is mutated.
         - TestStrykerScopeHelperReadsEveryConfigFormat (rows: stryker.conf.json, stryker.config.mjs,
           stryker.conf.cjs, .stryker.conf.js under "type":"module"): all give the same decision as the
           json row. Hardcoding one filename fails the .mjs row.
         - TestStrykerScopeHelperFallsBackToStrykerDefaults: with no config, and separately with a
           config that has no `mutate` key: src/x.ts → mutate, scripts/x.ts → excluded{default},
           src/__tests__/h.ts → excluded{default}.
         - TestStrykerScopeHelperDefaultsComeFromStryker: the helper's `defaults` equals
           properties.mutate.default that Go reads directly from node_modules/@stryker-mutator/api/dist/schema/stryker-core.json.
           Hardcoded defaults go stale and fail on the next bump.
         - TestStrykerScopeHelperAgreesWithStrykersMinimatch (differential): picomatch (helper) and
           Stryker's FileMatcher semantics (minimatch, dot:false, absolute paths) agree on the default
           globs for src/a.ts, src/a.test.ts, src/W.svelte.test.ts, src/a.Spec.ts, lib/x.mjs,
           src/__tests__/x.ts, src/.hidden/x.ts, src/routes/[slug]/+page.svelte, src/routes/(g)/x.ts,
           scripts/x.ts. A dot:true drift fails the .hidden row.
         - TestStrykerScopeHelperStdoutIsOneJSONObject: the no-config case, where Stryker logs
           "No config file specified", still decodes as exactly one object. A log line leaking to stdout fails.
         - TestStrykerScopeHelperNamesItsFailures: invalid JSON config → error message names the config
           file. node_modules holding only @stryker-mutator → "cannot resolve picomatch".
           Empty node_modules → "cannot resolve @stryker-mutator/core". Exit is non-zero in each case.

  t-6  Add the SvelteKit fixture and path guards
       files:    internal/mutation/testdata/ts-project/sveltekit/stryker.conf.json,
                 internal/mutation/testdata/ts-project/sveltekit/vitest.config.ts,
                 internal/mutation/testdata/ts-project/sveltekit/src/routes/+page.svelte,
                 internal/mutation/testdata/ts-project/sveltekit/src/routes/+page.svelte.test.ts,
                 internal/mutation/testdata/ts-project/sveltekit/src/routes/[slug]/+page.ts,
                 internal/mutation/testdata/ts-project/sveltekit/src/routes/[slug]/page.test.ts,
                 internal/mutation/testdata/ts-project/sveltekit/src/routes/(marketing)/about/+page.server.ts,
                 internal/mutation/testdata/ts-project/sveltekit/src/routes/(marketing)/about/page.server.test.ts,
                 internal/mutation/testdata/ts-project/sveltekit/src/lib/generated/schema.ts,
                 internal/mutation/sveltekit_fixture_test.go (new),
                 internal/mutation/testdata_paths_test.go (new)
       covers:   c-4, c-2, c-3
       depends:  —
       precond:  {run = "cd internal/mutation/testdata/ts-project/src && test \"$(npm prefix)\" = \"$(cd .. && pwd)\""}
                 (npm resolves a package.json-less subdir to the parent, so npx in sveltekit/ finds the pinned local stryker)
                 {run = "go list -m golang.org/x/mod"}
       description:
         A SvelteKit-shaped sub-project inside ts-project (Workdir "sveltekit") reuses ts-project's
         pinned node_modules, so there is no second lockfile, npm ci or audit. It has no package.json.
         Its config is mutate ["src/**/*.{ts,svelte}","!src/**/*.test.ts","!src/lib/generated/**"].
         Every route source is imported by a colocated test. The vitest config copies the parent's
         svelte transform plugin, with include ["src/**/*.test.ts"]. A guard asserts every committed
         testdata path is module-zip-safe, which is why `*`/`?` shapes are materialized in t-7, never committed.
       contract:
         - TestSvelteKitFixtureHasEveryShape: the tree has a [param] dir, a (group) dir, +page.svelte,
           +page.ts, +page.server.ts, a *.svelte.test.ts beside its component and a config-excluded source.
           stryker.conf.json mutate has ≥1 positive and ≥1 `!` entry, and every non-test non-generated
           source is imported by a colocated test. Deleting any shape or the negation fails it.
         - TestSvelteKitFixtureInheritsParentToolchain: sveltekit/ has no package.json and no node_modules.
           Adding one makes npx fetch an unpinned stryker, and this fails.
         - TestTestdataPathsAreModuleZipSafe: every path under internal/mutation/testdata (skipping
           node_modules, reports, .stryker-tmp) passes golang.org/x/mod/module.CheckFilePath. A committed
           `star*` or `q?` path fails it, before `go install …@latest` does.
         - TestFixtureIsAWellFormedProject / TestDeepFixtureStaysDeep stay green unedited. The parent's
           vitest include of src/** keeps sveltekit tests out of the existing e2e runs.

Wave 2 (depends t-1, t-2, t-3)
  t-4  Partition the Stryker leg before --mutate
       files:    internal/mutation/adapter.go,
                 internal/mutation/stryker.go,
                 internal/mutation/strykerscope.go (new),
                 internal/mutation/strykerscope_test.go (new),
                 internal/mutation/launcher_lock_test.go (TestMain parks the scope seam)
       covers:   c-2, c-3, c-5, c-6
       depends:  t-1, t-2, t-3
       precond:  —
       description:
         Add Report.Excluded []Exclusion{File, Reason} (json:"-") and three reason constants: "test file",
         "excluded by stryker config <name>", "outside stryker default globs". runRanges:
         (1) a Go-side IsStrykerTestFile predicate (*.spec.* / *.test.*, case per Stryker's (s|S)/(t|T))
         drops test files before any launcher. If nothing is left, it returns {Excluded} and spawns nothing.
         (2) after the restoreArgv refusal, the strykerScope seam runs strykerScopeScript through
         lr.toolCmdStdin and its own local builder (honours Prefix and Workdir).
         (3) if the helper excludes everything, return without clearReport or the tool.
         (4) runArgs builds only on the kept files.
         Excluded paths are repo-relative (Workdir re-prefixed), and report rows/survivors for excluded
         files are dropped. The ReuseReport arm applies the Go-side test filter only, with no spawn.
         TestMain parks strykerScope on keep-everything, like launcherHold. Tests opt into the real one
         via useRealScope(t).
       contract (no node; seams faked):
         - TestStrykerTestFilePredicate: true for a.test.ts, a.spec.js, Widget.svelte.test.ts, a.Test.tsx,
           a.Spec.mjs, x.test.cjs. False for test.ts, contest.ts, latest.ts, spec/helper.ts, testing.ts,
           src/tests/x.ts.
         - TestStrykerNeverPassesTestFilesToMutate: files [src/a.ts, src/a.test.ts, src/W.svelte.test.ts,
           src/b.spec.js], NO stryker config in ProjectRoot, scope stub keeps whatever it is asked.
           Recorded --mutate == "src/a.ts", the stub was asked about src/a.ts only, and Excluded holds
           the three with reason "test file". A config that re-includes tests cannot leak them.
         - TestStrykerConfigExclusionNeverReachesMutate: stub excludes src/gen/x.ts{config} → --mutate
           lacks it, and its Excluded reason names "stryker.conf.json".
         - TestStrykerAllExcludedLaunchesNothing (c-5): (a) only test files, with a Remote target →
           zero launcherCommand calls and launcherHold never called. (b) the helper excludes all → no
           rm/mkdir, tool or fetch is issued and strykerBuildCmd is never called. Both: LegWall()
           ok=false, counts 0, Score 0.
         - TestStrykerExclusionsAreRepoRelative: Workdir "web" → Excluded files carry the "web/" prefix.
         - TestStrykerScopeFailureIsALegError: helper non-zero exit, malformed stdout or {error} → the
           error names "stryker scope" plus the cause (e.g. "cannot resolve picomatch from <workdir>"),
           and the tool is never spawned. A fail-open to "mutate everything" fails it.
         - TestStrykerRemoteScopeRunsAfterRestoreBeforeTool (real seam, fake launcherCommand):
           hold → push → restore → scope ssh (stdin carries `const __dross`) → rm/mkdir → tool → fetch →
           release. push and restore are issued once.
         - TestStrykerScopeHonoursDockerPrefix: with Prefix "docker compose exec app", the helper argv is
           [docker compose exec app node -].
         - TestStrykerReuseReportSkipsTestFilesWithoutSpawning: a reused report naming a.ts and a.test.ts
           (with a Survived mutant in the test file) → no spawn, Excluded={a.test.ts}, no Surviving or
           Files row for a.test.ts, and checkInstrumented does not refuse.
         - c-6 TestStrykerOrdinaryPathArgvUnchangedThroughScope: a keep-all stub → argv byte-equal to
           runArgs(["src/lib/util.ts"], ranges 3-9) with no partition, i.e. "--mutate src/lib/util.ts:3-9".
         - c-6 TestTestNamedFilesStillDispatchToTheirAdapters: Supported(&Gremlins{}, …foo_test.go…)
           and Supported(&StrykerNet{}, …Foo.Tests.cs…) are unchanged, and Dispatch("src/a.test.ts") is
           still stryker. Exclusion lives in the leg, not in Supports.
         - TestStrykerScopeSeamDefaultIsReal: the production default saved before TestMain's swap has the
           same reflect pointer as (*Stryker).scope. Parking must not hide a wrong production default.
         - stryker_test.go, range_test.go, argv_test.go, restore_test.go, launcher_test.go and
           remote_failure_test.go pass with NO edits (c-6 adjacency).

Wave 3 (depends t-4)
  t-5  Surface Stryker exclusions as verify skips
       files:    internal/verify/verify.go,
                 internal/verify/exclusion_test.go (new),
                 internal/cmd/verify.go,
                 internal/cmd/verify_summary_test.go
       covers:   c-2, c-3, c-5
       depends:  t-4
       precond:  —
       description:
         In RunScoped's success arm, report.Excluded is appended to t.Skipped, and the excluded files are
         removed from the leg's Files, Ranges and WholeFile. A leg whose kept set is empty is not
         recorded as a LanguageRun. Error legs are untouched. printVerifySummary prints
         "nothing measured: every changed file was skipped" when there are no legs and Skipped is
         non-empty, in place of "no adapter ran".
       contract:
         - TestRunScopedMovesExclusionsIntoSkipped: a fake RangeRunner returns Excluded [a.test.ts{test
           file}, gen.ts{config}] for [a.ts, a.test.ts, gen.ts], with hunks on all three → Skipped has
           both with their reasons, leg.Files == [a.ts], and leg.Ranges/WholeFile have no key for the
           excluded two. Provenance that claims a test file was ranged fails it.
         - TestRunScopedRecordsNoLegWhenEverythingExcluded: the adapter excludes all → no LanguageRun
           for it, and Skeleton gives MutationStatus "skipped", MutationScore 0, MutantsInScope 0 and one
           NOTE "skipped <f>: <reason>" per file. A 1.0 or "measured" status fails it.
         - TestRunScopedMixedLegKeepsMeasuredStatus: a measured gremlins fake plus an all-excluded
           stryker fake → status "measured" from gremlins only, with the stryker files in Skipped.
         - TestVerifySummaryAllExcludedSaysNothingMeasured: printVerifySummary on Tests{Skipped only}
           prints "skipped <file> — <reason>" per file and a "nothing measured" line, and contains
           neither "1.00" nor "score=1".
         - TestRunRecordsAdapterErrorAndContinues and TestVerifySummaryPrintsPackagesAndSurvivors stay
           green unedited.

  t-7  Prove every route shape mutates end-to-end
       files:    internal/mutation/stryker_shapes_e2e_test.go (new)
       covers:   c-1
       depends:  t-1, t-4
       precond:  {run = "cd internal/mutation/testdata/ts-project && node -e \"process.exit(require('./node_modules/@stryker-mutator/core/package.json').version==='9.6.1'?0:1)\""}
       description:
         Materialize a project in t.TempDir(): copies of ts-project's package.json and vitest.config.ts,
         a stryker.conf.json (mutate ["src/**/*.{ts,svelte}","!src/**/*.test.ts"]), and a node_modules
         symlink. It has one mutable file per routeShapes row (including `*`, `?`, `{}`, `!`, `@`,
         space, which can't be committed) plus src/ok.ts and ok.test.ts so the dry run is not empty.
         The real Stryker adapter runs with useRealScope(t) on every shape file in one run.
       contract (node-gated, t.Fatal under DROSS_REQUIRE_E2E):
         - TestSvelteKitPathsEveryShapeIsMutated: every routeShapes file has
           Killed+Survived+Timeout+Errors ≥ 1 in report.Files, stderr lacks "did not result in any
           files", and Report.Excluded is empty. The failure names the dropped shape. Because the e2e
           iterates t-1's table, a new escape row without an e2e proof cannot exist.

Wave 4 (depends t-3, t-5, t-6, t-7)
  t-8  Run the SvelteKit verify leg in CI
       files:    internal/verify/sveltekit_e2e_test.go (new),
                 .github/workflows/ci.yml,
                 internal/cmd/ci_go_test_step_test.go
       covers:   c-4, c-1, c-2, c-3, c-5
       depends:  t-1, t-3, t-5, t-6, t-7
       precond:  {run = "test -r \"$HOME/.claude/memory/reference_ci_supply_chain_hardening.md\""}
                 (global CI-hygiene rule: read and audit before editing ci.yml)
                 {run = "cd internal/mutation/testdata/ts-project && node -e \"process.exit(require('./node_modules/@stryker-mutator/core/package.json').version==='9.6.1'?0:1)\""}
       description:
         A node-gated verify-package e2e drives verify.RunScoped + Skeleton with a real
         &mutation.Stryker{ProjectRoot: <abs ts-project>, Workdir: "sveltekit"} over every fixture file.
         The skip reason is local, mirroring e2eSkipReason. The mutation-ts job's single go test
         invocation becomes `-run '<existing>|TestStrykerEscapedGlobsMatch|TestStrykerScopeHelper|TestSvelteKitPaths'
         ./internal/mutation/ ./internal/verify/`. It stays one invocation and gets no -timeout
         (TestCIGoTestStepsLive). The c-4 Stryker run gets its own package's 10-minute budget.
       contract:
         - TestSvelteKitPathsVerifyLegEndToEnd (node-gated, t.Fatal under DROSS_REQUIRE_E2E): one
           typescript leg with no Error. Every route source (+page.svelte, [slug]/+page.ts,
           (marketing)/about/+page.server.ts) has ≥1 mutant in leg.Mutation.Files. No *.test.ts is in
           leg.Files or leg.Mutation.Files. Skipped holds every test file with reason "test file" and
           src/lib/generated/schema.ts with reason "excluded by stryker config stryker.conf.json".
           Skeleton status is "measured".
         - TestSvelteKitPathsVerifyLegAllExcluded (node-gated): only the fixture's tests plus the
           generated file → no stryker LanguageRun, status "skipped", MutationScore 0, and every file
           named in Skipped (c-5 against the real helper).
         - TestCIMutationTSSelectsTheNewE2E: the mutation-ts invocation lists ./internal/verify/, and
           its compiled -run regex matches TestSvelteKitPathsVerifyLegEndToEnd,
           TestSvelteKitPathsEveryShapeIsMutated, TestStrykerEscapedGlobsMatchUnderStrykersMinimatch and
           each TestStrykerScopeHelper* func found by scanning the package sources. Dropping or
           misspelling any of them fails it, so "in CI" can't silently become "skipped locally".
         - TestCIGoTestStepsLive stays green: exactly one go test in mutation-ts, no -timeout, piped
           to testsummary.
```

## Coverage

| Criterion | Tasks | Deciding test(s) |
|---|---|---|
| c-1 path shapes mutated, fixture per shape | t-1, t-7, t-8 | TestStrykerEscapedGlobsMatchUnderStrykersMinimatch (minimatch oracle per shape); TestSvelteKitPathsEveryShapeIsMutated (≥1 mutant per shape, real run); CI selector guard |
| c-2 test files never in --mutate, skipped with reason, no config needed | t-3, t-4, t-5, t-6, t-8 | TestStrykerNeverPassesTestFilesToMutate (no config, Go-side precedence); TestStrykerReuseReportSkipsTestFilesWithoutSpawning (never a survivor); TestRunScopedMovesExclusionsIntoSkipped; TestSvelteKitPathsVerifyLegEndToEnd |
| c-3 config mutate globs and negations honoured, named as config-excluded | t-2, t-3, t-4, t-5, t-6, t-8 | TestStrykerScopeHelper* (formats, order, negation, defaults, differential); TestStrykerConfigExclusionNeverReachesMutate; TestStrykerRemoteScopeRunsAfterRestoreBeforeTool; TestSvelteKitPathsVerifyLegEndToEnd |
| c-4 SvelteKit fixture verify leg in CI | t-6, t-8 | TestSvelteKitFixtureHasEveryShape; TestSvelteKitPathsVerifyLegEndToEnd; TestCIMutationTSSelectsTheNewE2E |
| c-5 all excluded → no launch, nothing measured, never 1.0 | t-4, t-5, t-8 | TestStrykerAllExcludedLaunchesNothing; TestRunScopedRecordsNoLegWhenEverythingExcluded; TestVerifySummaryAllExcludedSaysNothingMeasured; TestSvelteKitPathsVerifyLegAllExcluded |
| c-6 ordinary path argv/ranges unchanged; gremlins + Stryker.NET candidates unchanged | t-1, t-4 | existing argv/range/plain-path tests green with no edits; TestStrykerOrdinaryPathArgvUnchangedThroughScope; TestTestNamedFilesStillDispatchToTheirAdapters |

Edges from the spec: empty → c-5 (t-4 a/b, t-5, t-8 all-excluded). Encoding → c-1 (t-1 table including the comma refusal and leading `!`; t-7 materialized `*`/`?`). Adjacency → c-6 (t-4 dispatch pins and unedited suites).

## Judgment calls

- **Test-file filter location:** chose a Go-side predicate that runs before the helper. Rejected leaving it to the helper. With no config, Stryker's defaults only cover {src,lib}, so `tests/x.test.ts` would get "outside default globs" instead of "test file". A Go filter also lets c-2 hold with no node at all and keeps the all-tests case free of locks and pushes.
- **Where exclusions surface:** chose a `Report.Excluded` field consumed in RunScoped's success arm. Rejected a pre-dispatch `Partitioner` interface. The config half needs the leg's launcher (remote lock, push, restore), and a second launcher would mean a second remote `npm ci`.
- **Helper transport:** chose `node -` with the script on stdin, mirroring Constructs, and remotely the payload appended after `exec 'node' '-'` in the `bash -s` stream. Rejected `node -e <script>`, which breaks node's argfence rule (the literal `-` is its only positional). Rejected writing a helper file into the user's tree. t-2's local `bash -s` proof is the guard.
- **Scope seam in existing tests:** chose to park it in TestMain on keep-everything (launcherHold precedent), so ~40 existing fake-stryker and remote-order tests stay byte-unchanged as c-6 evidence. Rejected editing each one. A reflect-pointer test pins the production default so the parking cannot mask it.
- **`(group)` escaping:** chose to escape `(`/`)` only after an extglob introducer or inside the wrapped final segment. Escaping every paren would rewrite the pinned `(app)` row and change measurements of ordinary group routes. `+page@(group).svelte` is the real case that breaks today, because `@(group)` is read as an extglob.
- **Comma in a path:** chose a named argv refusal, which becomes a FLAG leg error. Rejected inventing a fourth skip reason, since exclusion_reporting enumerates three. Stryker's CLI `createSplitter(',')` makes a comma path unexpressible, and a silent split would be a silent drop.
- **c-4 fixture form:** chose a package.json-less `ts-project/sveltekit/` sub-project run as Workdir "sveltekit". Rejected a second fixture with its own lockfile: that means a second npm ci, npm audit allowlist and pin-bot surface, and a TestStrykerPinMatchesFixture twin.
- **`*` and `?` shapes:** chose to materialize them at test time in t.TempDir() with a node_modules symlink, with TestTestdataPathsAreModuleZipSafe forbidding committed ones. Rejected committing them: module.CheckFilePath rejects `*` and `?`, which would break `go install github.com/Rivil/dross@latest` and Windows checkouts.
- **c-4 test home:** chose internal/verify, not mutation. It exercises the real verify leg, avoids the TestMain parking, and gives the heaviest new Stryker run its own 10-minute go-test budget. The CI step stays one invocation, as TestCIGoTestStepsLive requires.
- **`.ts` Stryker configs:** not covered. Stryker 9.6.1's SUPPORTED_CONFIG_FILE_NAMES is json/js/mjs/cjs only, and dross passes no --configFile, so the helper discovers exactly what `stryker run` would. Contract rows are json, mjs, cjs and js.
- **ReuseReport arm:** applies only the Go-side test filter and spawns no helper, because its contract is "nothing is spawned". Config exclusion is moot because nothing is mutated on reuse.
- **Out of scope:** the Stryker ETA (announceStrykerETAs counts files including tests, so it over-estimates) and `dross verify scope` preview are left unchanged. Neither is in a criterion, and both read Supports, which c-6 keeps stable.
- **CI budget risk:** this adds one Stryker run to internal/mutation (t-7) and two to internal/verify (t-8) under go test's 10-minute default per package. No -timeout is allowed. If mutation-ts nears the wall, the fix is a smaller shape project, not a timeout flag.
