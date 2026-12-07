# stryker-sveltekit-paths — risk-lens draft

Lens: each failure mode has exactly one owning task, and that task's contract is the test that breaks when the failure mode returns.

## Ground truth measured while planning (read-only probes against the fixture's installed toolchain)

- CLI `--mutate` **replaces** the config's `mutate` (core 9.6.1: `deepMerge(options, cliOptions)`), so today config negations are bypassed. The helper is the **only** thing that enforces the config. Stryker matches with `minimatch(normalizeFileName(path.resolve(file)), normalizeFileName(path.resolve(pattern)), {dot:false})`, and patterns apply **in order**, so a later positive re-includes a file an earlier `!` excluded.
- Stryker's CLI `list` parser is `val.split(',')`. A comma in a path **cannot be escaped**, and `[,]` gets split too.
- minimatch probes:
  - Brackets don't escape braces. `[{]a,b[}]` does NOT match `{a,b}.ts`, because brace expansion runs before class parsing. Once the comma becomes `?`, `[{]a?b[}]` does match.
  - `[{]1..3[}]` matches `{1..3}.ts`.
  - `[*]` and `[?]` match the literal character and reject a decoy.
  - `[!]x` does NOT match `!x`. A `!` in the middle of a pattern is already literal. Only a **leading** `!` matters, because Stryker checks `pattern.startsWith('!')`.
  - `|` inside the `@(...)` wrapper means alternation: `@(a|b.ts)` does not match `a|b.ts`, but `@(a[|]b.ts)` does.
  - `[(]app[)]` and `(app)` both match. Escaping parens is harmless, and it disarms every `@( !( +( *( ?(` extglob.
- `defaultOptions.mutate` is reachable at `core/dist/src/config/index.js`, the same module ProjectReader compares against. The default test negation is the basename form `!(*.+(s|S)pec|*.+(t|T)est).<ext>` plus `!{src,lib}/**/__tests__/**`. So Stryker's default does NOT exclude `foo.test.svelte.ts`, but c-2's `*.test.*` does.
- picomatch is not a dependency of `@stryker-mutator/core`. In the fixture it comes via vitest, vite and tinyglobby. A jest-runner project may not have it.
- Remote ssh stdin already carries the `bash -s` script, so `node -` (the astspan shape) cannot take a request on stdin remotely. On Linux a single argv string is capped at 128 KiB (MAX_ARG_STRLEN), and that cap applies to remote and docker exec.

## Plan

```
Phase stryker-sveltekit-paths — 8 tasks across 5 waves

Wave 1
  t-1  Escape every glob metachar in --mutate paths
       files:    internal/mutation/stryker.go, internal/mutation/stryker_test.go,
                 internal/mutation/escape_glob_node_test.go (new)
       covers:   c-1, c-6
       description: Generalise escapeGlobMeta in ONE pass:
                    [ ] ( ) { } * ? | → bracket class
                    , → ?   (Stryker's CLI splits on comma; documented one-char overmatch)
                    leading ! → ./ prefix
                    Wrap the final segment in @(...) whenever any rewrite happened, so npm's sh() quotes the arg.
                    A path with none of these is returned byte-identical.
       contract: - Ordinary path is byte-identical: if `src/lib/tally.ts` (and its `:10-12` ranged form)
                   changes at all, TestStrykerEscapeLeavesOrdinaryPathsByteIdentical fails.
                 - Existing bracket goldens hold: if `[[opt]]` / `[id]` output drifts,
                   TestStrykerMutateEscapesBracketPaths and TestStrykerEscapeIsSinglePass fail.
                 - No comma survives: if any escaped --mutate entry contains `,` (Stryker would split it into
                   two globs), TestStrykerEscapeNeverEmitsComma fails.
                 - npm quotes every rewrite: if a rewritten path matches none of npm's quote set
                   /[\t\n\r "#$&'()*;<>?\\`|~]/, the shell re-expands it.
                   TestStrykerEscapeSurvivesNpmArgQuoting is extended over every metachar and fails.
                 - Leading `!` is not read as negation: if `!x.ts` reaches argv still starting with `!`,
                   Stryker treats it as a negation. TestStrykerEscapeNeutralisesLeadingBang fails.
                 - Range suffix stays a suffix: if the range is appended before the escape,
                   `{x}/a.ts:3-4` gets mangled and TestStrykerRangeSuffixFollowsEscape fails.
                 - Real minimatch agrees (node-gated): for each shape ([id], [[o]], [...r], (g), +page,
                   {a,b}, {1..3}, a*b, a?b, x!y, !x, @x, a|b, "a b"), resolved through Stryker's own
                   normalize + path.resolve with the fixture's minimatch:
                   * the escaped pattern matches the literal file;
                   * it rejects a decoy sibling (aXb.ts for a*b and a?b);
                   * comma paths are the one recorded exception.
                   If any of these breaks, TestEscapedGlobMatchesOnlyItsFileUnderMinimatch fails.
       depends_on: []
       preconditions:
         - { run = "test -f internal/mutation/testdata/ts-project/node_modules/minimatch/package.json" }
         - { run = "command -v node" }

  t-2  Classify test files and define exclusions
       files:    internal/mutation/adapter.go, internal/mutation/stryker_testfiles.go (new),
                 internal/mutation/stryker_testfiles_test.go (new)
       covers:   c-2
       description: Add the following to adapter.go:
                    - `Exclusion{File, Reason}`, with Reason a typed enum:
                      ExcludedTestFile / ExcludedByConfig / ExcludedOutsideDefaults,
                      each with a fixed dross-authored label;
                    - `Report.Excluded []Exclusion` (json:"-");
                    - an optional `StaticExcluder` interface.
                    Stryker implements it with StrykerTestFile(path). The rule is the union of
                    c-2's literal `*.test.*` / `*.spec.*` and Stryker's default negations
                    (`.Test` / `.Spec` casing, `__tests__/` segments). No spawn.
       contract: - Positive cases: if `Widget.svelte.test.ts`, `a.spec.js`, `x.test.svelte.ts`, `Foo.Test.ts`
                   or `src/__tests__/h.ts` is not classified as a test, TestStrykerTestFileClassification fails.
                 - Negative cases: if `contest.ts`, `latest.svelte`, `test.ts`, `spec.ts`, `src/test/foo.ts`,
                   `testing.ts` or `a.spec-helper.ts` IS classified as a test, the same table fails.
                 - Drift guard (node-gated): for a probe set, every file that Stryker's own
                   `defaultOptions.mutate` (loaded from core/dist/src/config/index.js) excludes as test
                   code must also be StrykerTestFile. If a Stryker bump widens its default,
                   TestStrykerTestFilesCoverStrykerDefaultNegations fails.
                 - Labels are fixed: if any Reason label is not one of the three fixed strings
                   ("test file", "excluded by stryker config", "outside stryker default globs"),
                   TestExclusionReasonLabelsAreFixed fails.
       depends_on: []
       preconditions:
         - { run = "test -f internal/mutation/testdata/ts-project/node_modules/@stryker-mutator/core/dist/src/config/index.js" }

  t-3  Write the node partition helper script
       files:    internal/mutation/stryker_partition_js.go (new),
                 internal/mutation/stryker_partition_node_test.go (new)
       covers:   c-3
       description: JS is carried as a Go string (astspan precedent). It reads `__dross = {files}`, then:
                    - resolves core through createRequire(cwd/package.json);
                    - imports config/config-reader.js and config/index.js by FILE path (not an exports
                      specifier);
                    - runs ConfigReader.loadOptionsFromConfigFile({}) with a stderr-only logger;
                    - falls back to defaultOptions.mutate when the config has no `mutate`;
                    - strips range suffixes from the config patterns;
                    - applies the patterns IN ORDER with picomatch {dot:false} over normalize(path.resolve(...)).
                    It rebinds console.* to stderr before the import. It writes exactly one framed line
                    `{"dross_partition":{"files":[echo],"verdicts":["mutate"|"config"|"default"]}}`,
                    or `{"dross_partition":{"error":"<code>"}}` with exit 2.
                    Error codes: no-core, no-config-reader, config-load, bad-mutate, no-default-mutate,
                    no-picomatch.
       contract: Every case below is node-gated and runs in temp projects symlinked to the fixture's node_modules.
                 - Ordered re-inclusion: if the helper treats patterns as "any positive and no negative",
                   ["src/**/*.ts","!src/x/**","src/x/keep.ts"] stops re-including keep.ts and
                   TestPartitionHonoursPatternOrder fails.
                 - Negation: if `!src/lib/excluded/**` no longer excludes, TestPartitionNegationExcludes fails.
                 - No config: if a no-config project matches against anything but defaultOptions.mutate
                   (`src/a.ts` → mutate, `scripts/a.ts` → default), TestPartitionNoConfigUsesStrykerDefaults fails.
                 - Missing key: if `mutate` absent from an existing config is not treated the same as no
                   config, TestPartitionMissingMutateKeyUsesDefaults fails.
                 - Empty default: if the default globs resolve empty and the helper returns verdicts instead
                   of `no-default-mutate` (silently excluding everything), TestPartitionEmptyDefaultIsAnError fails.
                 - JS config: if a stryker.config.mjs with negations is not loaded,
                   TestPartitionLoadsMjsConfig fails.
                 - stdout pollution: if a config that console.logs a JSON-looking line corrupts the framed
                   result, TestPartitionConfigConsoleNoiseStaysOffStdout fails.
                 - Config that throws: if a throwing config yields verdicts instead of `config-load`,
                   TestPartitionThrowingConfigIsConfigLoad fails.
                 - Non-array mutate: if `mutate: "src/**"` (a string) is accepted instead of `bad-mutate`,
                   TestPartitionNonArrayMutateRefused fails.
                 - picomatch absent: if picomatch cannot be resolved and the helper does anything but return
                   `no-picomatch`, TestPartitionMissingPicomatchIsNamed fails.
                 - Differential: over a probe set (route shapes, a dot-dir file, default-glob edge files) and
                   three configs, if a helper verdict differs from Stryker's own FileMatcher replay of the
                   same patterns, TestPartitionAgreesWithStrykerFileMatcher fails.
       depends_on: []
       preconditions:
         - { run = "test -f internal/mutation/testdata/ts-project/node_modules/@stryker-mutator/core/dist/src/config/config-reader.js" }
         - { run = "test -f internal/mutation/testdata/ts-project/node_modules/picomatch/package.json" }
         - { run = "command -v node" }

Wave 2 (t-4 depends t-2, t-3; t-6 depends t-2)
  t-4  Build partition request, argv and response parser
       files:    internal/mutation/stryker_partition.go (new), internal/mutation/stryker_partition_test.go (new),
                 internal/argfence/policy.go, internal/cmd/subprocargs_audit_test.go
       covers:   c-3, c-5
       description: Pure Go, no spawn:
                    - partitionChunks(files) splits the request so each `node -e <prelude+script>` value
                      stays ≤ a 96 KiB budget;
                    - partitionArgv fences the script value via argfence;
                    - parsePartition takes the LAST `dross_partition` line;
                    - it checks the echoed files byte-for-byte against the request and requires
                      len(verdicts) == len(files);
                    - it maps verdict → Exclusion and error code → a dross-authored error
                      (no helper text in the error).
                    Update the argfence `node` Why text and subprocargs' `node` entry (-e takes a value).
       contract: - Chunk budget: if a 5000×60-char path list produces any `-e` value over the budget, or chunk
                   order or verdict reassembly differs from the unchunked mapping,
                   TestPartitionChunksStayUnderArgBudget fails.
                 - Oversized path: if a single path larger than the budget loops or truncates instead of
                   erroring, TestPartitionOversizedPathRefused fails.
                 - Mangled echo: if a path mangled by a quoting layer (an echo differing in one byte, e.g.
                   NFC vs NFD `é`, `$` expanded) is accepted, TestPartitionEchoMismatchIsAnError fails.
                 - Count mismatch: if 2 verdicts for 3 files are accepted, TestPartitionCountMismatchIsAnError fails.
                 - Unknown verdict: if "maybe" is accepted, TestPartitionUnknownVerdictIsAnError fails.
                 - Framing: if noise lines before the framed line, or no framed line at all, are treated as
                   success, TestPartitionParsesLastFramedLine fails.
                 - Error text: if an error-code response or the canned helper stderr puts tool text into the
                   returned error (a canary string), TestPartitionErrorsCarryNoToolText fails.
                 - Labels: if verdict "config" maps to anything but "excluded by stryker config", or
                   "default" to anything but "outside stryker default globs", TestPartitionVerdictLabels fails.
                 - Audit: if the `-e` value is not fenced, the subprocargs audit test fails
                   (TestAuditScansMutationAndShip / the node valueTakingFlags entry).
       depends_on: [t-2, t-3]
       preconditions: []

  t-6  Record exclusions in verify; never launch empty
       files:    internal/verify/verify.go, internal/verify/exclusion_test.go (new),
                 internal/toolfence/fields.go, internal/cmd/verify_eta.go,
                 internal/cmd/verify_eta_stryker_test.go
       covers:   c-2, c-3, c-5, c-6
       description: In RunScoped:
                    - apply StaticExcluder per adapter BEFORE resolveConstructs/PlanRanges;
                    - after the run, move Report.Excluded (only files actually dispatched to that leg) into
                      t.Skipped with the fixed label;
                    - prune them from LanguageRun.Files / Ranges / WholeFile;
                    - append no LanguageRun when a leg kept zero files.
                    Update the MutationSkipped doc and the toolfence SkippedFile.Reason Why and Writers.
                    strykerLegs (ETA) drops static-excluded files, so an all-test leg announces no ETA.
       contract: - No Constructs on tests: if a test file reaches resolveConstructs (a fake ConstructResolver
                   records a call for `a.test.ts`), TestRunScopedNeverPlansTestFiles fails.
                 - Config exclusions land in Skipped: if a config-excluded file is missing from tests.json
                   `skipped` with reason "excluded by stryker config", or still appears in
                   languages[].files / ranges, TestRunScopedRecordsConfigExclusions fails.
                 - All excluded (c-5): with a static + config mix, if a stryker LanguageRun is written, or
                   Skeleton yields mutation_status other than "skipped", mutation_score ≠ 0, or a missing
                   per-file NOTE naming the file, TestAllExcludedReportsNothingMeasured fails.
                 - Mixed run: if a gremlins leg measured beside an all-excluded stryker leg loses "measured"
                   status or gains a stryker leg, TestExcludedStrykerBesideMeasuredGremlins fails.
                 - Other adapters unchanged (c-6): with `x_test.go`, `Foo.test.cs`, `a.test.ts` in the change
                   set, if the gremlins or stryker-net fakes receive a different file list than before,
                   TestOtherAdaptersCandidateListsUnchanged fails.
                 - Foreign exclusions: if an adapter's Excluded entry naming a file it was never given lands
                   in Skipped, TestForeignExclusionIgnored fails.
                 - toolfence: if a Skipped reason outside the fixed label set is produced, or the registry's
                   Writers no longer matches, TestRegistryIsWellFormed / TestRegistryPinsEveryDeclaredField fail.
                 - ETA: if strykerLegs still returns a leg for an all-test change set,
                   TestStrykerETASkipsAllTestLeg fails.
       depends_on: [t-2]
       preconditions: []

Wave 3 (depends t-1, t-2, t-4)
  t-5  Run the partition inside the Stryker leg
       files:    internal/mutation/stryker.go, internal/mutation/stryker_partition_wire_test.go (new)
       covers:   c-2, c-3, c-5, c-6
       description: In runRanges:
                    - static-partition `files` BEFORE newLauncher (all-test → return Report{Excluded}, zero spawns);
                    - build the launcher;
                    - run each partition chunk via lr.toolCmd(partitionArgv, strykerBuildCmd), so it shares
                      the single push/restore/lock;
                    - parse; filter `files` (requested is re-derived by runArgs, so indexes stay aligned);
                    - files outside Workdir pass through unpartitioned;
                    - all excluded → return before clearReport and stryker.
                    reuseReport applies the static filter only and spawns nothing. A test file reaching
                    runArgs is refused as a programming error.
       contract: - Remote order: with the launcherCommand recorder, if the order is not exactly one rsync
                   push → one restore → helper ssh → report rm → stryker ssh (no second push or restore),
                   TestRemotePartitionSharesPushAndRestore fails.
                 - All config-excluded: if anything after the helper is spawned (report rm or npx stryker),
                   TestAllConfigExcludedLaunchesNoStryker fails.
                 - Test-only set: if a launcher is built (push, lock) or anything spawns,
                   TestTestOnlyLegSpawnsNothing fails.
                 - Helper failure: if a non-zero exit or timeout (fake hanging node, timeout var lowered)
                   leads to stryker being spawned, or to an error carrying helper stderr,
                   TestPartitionFailureFailsTheLegBeforeStryker fails.
                 - Direct Run (c-2): if --mutate contains `a.test.ts` for Run([a.test.ts, b.ts]),
                   TestDirectRunNeverMutatesTests fails.
                 - Index alignment: with [Widget.svelte, Widget.svelte.test.ts, Other.svelte] ranged, if
                   emptyDryRun asks Constructs for anything but files[i] paired with requested[i],
                   TestPartitionKeepsFilesAndRequestedAligned fails.
                 - Ordinary path (c-6): if an ordinary in-glob path with verdict mutate changes its --mutate
                   argument versus the pre-change golden (whole and ranged), TestPartitionLeavesOrdinaryArgvIdentical fails.
                 - Outside Workdir: if a file outside Workdir is sent to the helper or dropped from argv,
                   TestOutsideWorkdirPassesThrough fails.
                 - Local Dir: if the local helper spawn's Dir is not workDir(), TestPartitionRunsInWorkdir fails.
                 - ReuseReport: if a reuse run spawns the helper, TestReuseReportSpawnsNoHelper fails.
                 - Taint gate (companion): `go test ./internal/cmd -run 'Taint|ExecConsent|Audit'` stays green;
                   the partition parse lives in stryker_partition.go (a markable file), never in stryker.go.
       depends_on: [t-1, t-2, t-4]
       preconditions: []

Wave 4 (depends t-1, t-5)
  t-8  Prove every glob-metachar path shape end-to-end
       files:    internal/mutation/stryker_paths_e2e_test.go (new)
       covers:   c-1
       description: Node-gated real-Stryker run. It copies ts-project into t.TempDir with node_modules
                    symlinked, and materialises tally.ts + tally.test.ts under dirs named
                    `{a,b}`, `{1..3}`, `a*b`, `q?r`, `!bang`, `@at`, `with space`.
                    `*` and `?` are created at test time, never tracked (illegal on Windows checkouts).
                    It runs Stryker.RunRanges over the sources plus their tests.
       contract: - Every shape mutated: if any shape's source has zero mutants in report.Files (a silent drop,
                   or checkInstrumented's hard fail), TestStrykerMutatesEveryGlobMetaPathShape fails.
                 - Tests excluded: if a colocated test appears in the report or is missing from
                   Report.Excluded, the same test fails.
                 - Decoy: if the `a*b` decoy sibling `aXb/tally.ts` gets mutants, the same test fails
                   (proves no wildcard overmatch).
                 - Gating: if node_modules is missing and DROSS_REQUIRE_E2E=1, the test fails instead of skipping.
       depends_on: [t-1, t-5]
       preconditions:
         - { run = "test -d internal/mutation/testdata/ts-project/node_modules/@stryker-mutator/core" }
         - { run = "command -v npx" }

Wave 5 (depends t-5, t-6, t-8)
  t-7  Add SvelteKit fixture and CI verify leg
       files:    internal/mutation/testdata/ts-project/sveltekit/stryker.config.mjs (new),
                 internal/mutation/testdata/ts-project/sveltekit/vitest.config.ts (new),
                 internal/mutation/testdata/ts-project/sveltekit/src/routes/** (new: [slug]/+page.ts,
                   (app)/dash/+page.svelte + +page.svelte.test.ts, [[lang]]/+layout.ts, files/[...rest]/+server.ts,
                   with space/+page.ts, lib/excluded/x.ts, colocated *.test.ts),
                 internal/verify/sveltekit_e2e_test.go (new), .github/workflows/ci.yml,
                 internal/cmd/ci_go_test_step_test.go, internal/mutation/testdata/ts-project/README.md
       covers:   c-1, c-2, c-3, c-4
       description: A nested SvelteKit package inside the existing fixture (Workdir="sveltekit"). It shares
                    ts-project's node_modules, so it adds no lockfile, no npm ci and no audit allowlist copy,
                    and it exercises the monorepo Workdir path. Its .mjs config has negations.
                    The verify-level e2e drives RunScoped → Skeleton.
                    The mutation-ts job's single `go test -run` gains the new tests, plus the existing but
                    unselected TestStrykerInstrumentsBracketPaths, and adds ./internal/verify/.
                    A guard asserts every selector alternative names a real Test func.
       contract: - c-4 through verify: if any route source ([slug], (app), [[lang]], [...rest], +server,
                   "with space") lacks mutants in tests.json, a *.test.ts / *.svelte.test.ts appears
                   anywhere but `skipped` ("test file"), or lib/excluded/x.ts is not `skipped`
                   ("excluded by stryker config"), TestSvelteKitFixtureVerifyLegEndToEnd fails.
                 - Existing fixture unchanged: if adding the nested package changes the existing ts-project
                   run, TestStrykerRunsEndToEnd fails.
                 - Selector guard: if a mutation-ts `-run` alternative names no existing Test func (typo, or a
                   rename that silently drops it from CI), TestCIMutationSelectorNamesExist fails.
                 - CI shape: if the job has more than one go test invocation, TestCIGoTestStepsLive fails.
       depends_on: [t-5, t-6, t-8]
       preconditions:
         - { run = "node -e \"require('module').createRequire(process.cwd()+'/internal/mutation/testdata/ts-project/sveltekit/package.json').resolve('@stryker-mutator/core')\"" }
         - { run = "test -r $HOME/.claude/memory/reference_ci_supply_chain_hardening.md" }
```

Applies to every task:
- New test names must be unique package-wide (TestNoTestLost).
- New files need `git add -N` before the tracked-only ratchets run.
- A node-gated test the writer ran locally only counts if it ran under `DROSS_REQUIRE_E2E=1`. A skip is not a green.

## Coverage

| Criterion | Tasks | Notes |
|---|---|---|
| c-1 | t-1, t-8, t-7 | escape correctness under real minimatch; every metachar shape e2e; SvelteKit route shapes e2e |
| c-2 | t-2, t-5, t-6, t-7 | classifier; never in --mutate, even via direct Run; Skipped not survivors; fixture proof |
| c-3 | t-3, t-4, t-5, t-6, t-7 | helper semantics; protocol integrity; leg wiring; "excluded by stryker config" in tests.json; fixture negations |
| c-4 | t-7 | |
| c-5 | t-4, t-5, t-6 | no-default-mutate is an error, never all-excluded; no stryker launch; skipped status, score 0, files named |
| c-6 | t-1, t-5, t-6 | byte-identical ordinary argv; identical argv through the partition; gremlins and Stryker.NET lists unchanged |

All 6/6 criteria are covered.

## Judgment calls

- **Helper transport.** Chose `node -e <prelude+script>` through the existing strykerBuildCmd/launcher seams for local, docker and remote, chunked under a 96 KiB per-arg budget. Rejected `node -` on stdin, because remote stdin is already the `bash -s` script and a second transport path would drift. Rejected a script file written into the tree: a crash would leave the user's tree dirty, and it would ride the rsync push.
- **Where the partition runs.** Chose inside Stryker.runRanges on the leg's own launcher. Rejected a separate pre-dispatch Exclude() with its own launcher, because remote restore is per-launcher and that would double `npm ci` on the host.
- **Test-file filter.** Chose a pure Go classifier applied twice: by verify before planning, and by the adapter as a defence for direct callers. Rejected leaving it to the helper: c-2 must hold with no node helper, no config, and on a failed leg.
- **Test pattern.** Chose the union of c-2's literal `*.test.*` / `*.spec.*` with Stryker's real default negations (`.Test` / `.Spec`, `__tests__/`). Rejected the literal decision text alone, which would miss `__tests__/` helpers. Rejected Stryker's exact default alone, which misses `x.test.svelte.ts` (and c-2 names `*.test.*`).
- **Default globs source.** Chose `defaultOptions.mutate` from core/dist/src/config/index.js, the object ProjectReader itself compares against. Rejected the api schema JSON, which needs a second package hop and has no exports entry. Both satisfy "read from Stryker itself".
- **Comma paths.** Chose `,` → `?`, a documented one-character overmatch whose survivors surface as out-of-scope. Rejected refusing the file: Stryker's CLI splitter makes an exact escape impossible, and a skip would leave c-1's shape unmutated.
- **picomatch absence.** Chose a named `no-picomatch` leg error. Picomatch is locked by glob_source, and it is not a Stryker dependency. Rejected silently falling back to Stryker's minimatch, which would override the locked decision. Flag for the judge: minimatch is what Stryker actually matches with, and it is always present.
- **ReuseReport.** Chose static filter only, no helper spawn. That keeps the "nothing is spawned" contract, at the cost that config-excluded files read as "contributed no mutants" under reuse. Rejected persisting a partition sidecar beside the report.
- **Files outside Workdir.** Chose to pass them through unpartitioned, so today's behaviour holds (c-6). Rejected letting the helper call them "excluded by stryker config", which would turn a misconfigured-workdir hard fail into a quiet NOTE.
- **Stryker ignorePatterns.** Not mirrored in the helper. A changed file under ignorePatterns keeps today's drop-warning hard fail. Mirroring Stryker's ignore walk is a second divergence surface outside the criteria.
- **Fixture.** Chose a nested `ts-project/sveltekit/` package sharing node_modules: no new lockfile, CI install, audit allowlist copy or dependabot entry, and it exercises Workdir. Rejected a sibling fixture repo, which would triple the supply-chain surface. Fallback if the t-7 precondition probe fails: a sibling fixture with its own lockfile plus npm ci/audit steps.
- **Tracked names.** `*` and `?` path shapes are materialised at test time (t-8), never tracked, because they are illegal on Windows checkouts. SvelteKit-legal shapes, spaces included, are tracked in t-7.
- **c-5 shape.** All-excluded produces no LanguageRun, so the status is the existing `skipped` and the score is 0/0. Rejected an empty-report leg (`unmeasurable`), which would claim Stryker ran and measured nothing.
- **Remote helper failure.** It is a leg error (FLAG, or BLOCKING when it is a transport failure via the existing path). Rejected "fail open and mutate everything", which reintroduces the config-bypass bug. Rejected "fail closed and skip everything", which is the c-5 vacuous pass.
