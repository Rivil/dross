# stryker-sveltekit-paths: panel synthesis

Sources: risk.md (8 tasks, 5 waves), mvp.md (5 tasks, 2 waves), verification.md (8 tasks, 4 waves).

I checked these facts against the repo where the drafts disagreed:
- The existing escape test pins `(app)` as unescaped. `internal/mutation/stryker_test.go:761` maps `src/routes/(app)/+page.ts` to itself, with the comment "escaping it would be over-reach".
- The node argfence rule permits only the literal positional `-`, and says the request rides on stdin (`internal/argfence/policy.go:99-101`).
- `remote.ScriptAll` puts `exec` before the last command (`internal/remote/remote.go:254+`).
- Stryker's FileMatcher imports `minimatch` (`core/dist/src/config/file-matcher.js:2`), and core's dependencies do not include picomatch. Both packages are present in the fixture's node_modules.
- `TestStrykerInstrumentsBracketPaths` exists, but the mutation-ts CI `-run` selector at `.github/workflows/ci.yml:243` does not select it.
- `printVerifySummary` prints "mutation status: skipped — no adapter ran." (`internal/cmd/verify.go:1829`).

## Scores

| Draft | Criteria coverage | Test-contract specificity | Granularity | Wave correctness |
|---|---|---|---|---|
| risk | 6/6. Each failure mode has one owner. c-4 rests on one task (t-7). | High: named tests, inputs and failure surfaces. One self-contradiction: t-1 escapes every paren yet claims the existing goldens hold, but the `(app)` row at stryker_test.go:761 would break. | Uneven. t-6 has 5 files across verify/toolfence/cmd (3 layers). t-7 bundles fixture, verify e2e, ci.yml, cmd guard and README (too large). t-4 spans mutation/argfence/cmd. | Correct, but fixture data with no code dependency is parked in wave 5 behind CI wiring. |
| mvp | 6/6 on paper. c-5 is proven only against stubs (no real all-excluded leg). The c-4 proof sits in the mutation package, not through verify. | Medium: concrete inputs, but several contracts are "a test fails" with no name. Includes a useful c-6 type assertion (gremlins/StrykerNet are not Excluders). | t-2 is too large: Go test filter, node helper, argfence and subprocargs audit across 3 layers. The rest are reasonable. | Correct but flat (2 waves). The pre-dispatch seam doubles the remote push and restore. |
| verification | 6/6. Each criterion has named deciding tests, including c-5 against the real helper and a CI selector guard for c-4. | Highest: every test is named, with input, surface and failure. It omits the toolfence companion and the subprocargs/taint companion. | Mostly right-sized. t-4 is borderline (5 files, one layer, but carries the predicate, types, seam and wiring). t-6's file count is mostly fixture data. | Correct. A few deps are transitive duplicates (t-8 lists t-1 and t-3), which is harmless. |

**Skeleton: verification.** It has the sharpest contracts. It is the only draft that proves the remote stdin transport, parks the new seam so ~40 existing fake-stryker tests stay as unedited c-6 evidence, and tests c-5 against the real helper.

Grafted from risk:
- the static test-file pre-filter before planning, and splitting the predicate and types into their own wave-1 task
- the parse integrity contracts (echo, count, unknown verdict, last framed line, no tool text)
- the throwing / non-array / console-noise config cases
- foreign-exclusion and outside-Workdir passthrough
- the toolfence and taint companions, and the ETA change
- the `|` escape, the decoy and range-suffix contracts, `TestStrykerInstrumentsBracketPaths` in CI, and the selector-names guard

Grafted from mvp: the "gremlins/StrykerNet are not excluders" type assertion.

## Merged plan

```
Phase stryker-sveltekit-paths — 10 tasks across 4 waves

Wave 1
  t-1  Escape every glob metachar in --mutate                         [verification+risk]
       files:    internal/mutation/stryker.go,
                 internal/mutation/stryker_test.go,
                 internal/mutation/escape_oracle_e2e_test.go (new)
       covers:   c-1, c-6
       depends_on: []
       preconditions:
         - { run = "grep -q \"createSplitter(',')\" internal/mutation/testdata/ts-project/node_modules/@stryker-mutator/core/dist/src/stryker-cli.js" }
         - { run = "test -f internal/mutation/testdata/ts-project/node_modules/minimatch/package.json" }
         - { run = "command -v node" }
       description:
         Extend escapeGlobMeta beyond [ ], still in one single pass:
         - `*`→`[*]`, `?`→`[?]`, `{`→`[{]`, `}`→`[}]`.
         - `|`→`[|]` inside the @(...)-wrapped final segment (risk: `|` is alternation there).
         - `(`/`)`→`[(]`/`[)]` ONLY when the `(` follows an extglob introducer (@ ! + ? *) or sits
           in the wrapped final segment. Plain `(group)` dirs stay byte-identical (D-3).
         - A leading `!` gets a `./` prefix.
         The final segment is wrapped in @(...) whenever the path was rewritten. Spaces and a bare `@`
         are not rewritten. The range suffix is appended AFTER the escape.
         A path containing `,` is refused with a named error and no argv is built (D-4).
         Export the shape table as a package-level test var `routeShapes` for t-9 to reuse.
       test_contract:
         - TestStrykerEscapeEveryRouteShape (table over routeShapes). Each row maps to a pinned
           escaped form, and a drift names the row. Rows: [slug], [[lang]], [...rest],
           (group)/+layout.ts, +page.server.ts, +server.ts, +page@(group).svelte, {curly}, {1..3},
           star*, q?, a|b, bang!, a leading-!, at@, "with space".
         - TestStrykerEscapeSurvivesNpmArgQuoting (extended). Every rewritten row contains a char from
           npm's quote set /[\t\n\r "#$&'()*;<>?\\`|~]/. Every unrewritten row contains none of
           `[]{}*?`. A row that `sh -c` could re-glob or brace-expand fails.
         - TestStrykerEscapeNeutralisesLeadingBang [risk]: if `!x.ts` reaches argv still starting
           with `!`, it fails.
         - TestStrykerRangeSuffixFollowsEscape [risk]: if `{x}/a.ts:3-4` is mangled because the range
           was appended before the escape, it fails.
         - TestStrykerRefusesCommaPath: runArgs(["src/a,b.ts"]) returns an error naming the path and
           "comma", and builds no argv. A silent split into two globs fails it.
         - TestStrykerEscapedGlobsMatchUnderStrykersMinimatch (node-gated; t.Fatal under
           DROSS_REQUIRE_E2E). For every shape, node loads the minimatch that @stryker-mutator/core
           resolves and applies Stryker's own transform (normalizeFileName(path.resolve(p)),
           dot:false, leading-`!` check). The escaped glob must match the literal file and reject its
           decoy sibling (`[slug]` vs `s`, `{curly}` vs `curly`, `star*` vs `starX`, `q?` vs `qX`,
           `a|b` vs `a`, `+page@(group).svelte` vs `+pagegroup.svelte`).
         - c-6: TestStrykerPlainPathsAreUnchanged, TestRunArgsWithNoRangesIsUnchanged,
           TestRunArgsEmitsLineRanges, the `(app)` rows of TestStrykerEscapeIsSinglePass /
           TestStrykerMutateEscapesBracketPaths, and escapeGlobMeta("src/lib/utils/format.ts") all
           stay green with NO edits.

  t-2  Classify test files and define exclusion types                 [risk+verification+mvp]
       files:    internal/mutation/adapter.go,
                 internal/mutation/stryker_testfiles.go (new),
                 internal/mutation/stryker_testfiles_test.go (new)
       covers:   c-2, c-6
       depends_on: []
       preconditions:
         - { run = "test -f internal/mutation/testdata/ts-project/node_modules/@stryker-mutator/core/dist/src/config/index.js" }
       description:
         adapter.go gains:
         - `Exclusion{File, Reason}`, where Reason is a typed enum with three FIXED dross labels:
           "test file" / "excluded by stryker config" / "outside stryker default globs" (D-5).
         - `Report.Excluded []Exclusion` (json:"-").
         - An optional `StaticExcluder` interface.
         *Stryker implements StaticExcluder with IsStrykerTestFile(path). That is a basename
         predicate for *.test.* / *.spec.*, with Stryker's (t|T)/(s|S) casing; it covers
         *.svelte.test.ts. Whether `__tests__/` counts is D-13 / L-2. The predicate spawns nothing.
       test_contract:
         - TestStrykerTestFilePredicate. True for: a.test.ts, a.spec.js, Widget.svelte.test.ts,
           x.test.svelte.ts, a.Test.tsx, a.Spec.mjs, x.test.cjs. False for: test.ts, spec.ts,
           contest.ts, latest.svelte, testing.ts, a.spec-helper.ts, spec/helper.ts, src/tests/x.ts.
           A misclassification in either direction names the row.
         - TestStrykerTestFilesCoverStrykerDefaultNegations [risk] (node-gated). Over a probe set,
           every file that Stryker's own default mutate globs exclude as `*.test`/`*.spec` code must
           be IsStrykerTestFile. A Stryker bump that widens its default reds it.
         - TestExclusionReasonLabelsAreFixed [risk]: if any Reason label is not one of the three
           fixed strings, it fails.
         - TestOnlyStrykerIsAStaticExcluder [mvp]: if *Gremlins or *StrykerNet satisfies
           StaticExcluder, this fails (c-6).
         - TestTestNamedFilesStillDispatchToTheirAdapters [verification] (c-6). These stay unchanged:
           Supported(&Gremlins{}, foo_test.go), Supported(&StrykerNet{}, Foo.Tests.cs), and
           Dispatch("src/a.test.ts") → stryker. Exclusion lives in the leg and verify, not in Supports.

  t-3  Carry node helper scripts over launcher stdin                  [verification]
       files:    internal/mutation/launcher.go,
                 internal/mutation/launcher_test.go
       covers:   c-3
       depends_on: []
       preconditions:
         - { run = "printf 'exec cat\\nhello\\n' | bash -s | grep -qx hello" }
       description:
         Add Launcher.toolCmdStdin(argv, payload, local), the stdin-carrying twin of toolCmd.
         - Local, and under a docker Prefix: cmd.Stdin = payload.
         - Remote: the payload is appended after the ScriptAll stdin, whose final line is
           `exec 'node' '-'`, so the exec'd node reads the rest of ssh's stdin.
         It uses the same ensurePushed/ensureRestored gates as toolCmd. node's argfence rule (the
         only positional is the literal `-`) stays intact (D-1).
       test_contract:
         - TestLauncherStdinPayloadLocal: cmd.Stdin yields the payload byte-for-byte, and argv is
           exactly what the local builder returned.
         - TestLauncherStdinPayloadFollowsTheExecLine: the recorded ssh stdin holds the payload
           exactly once, and only after the `exec 'node' '-'` line. Placing it before the exec, or
           duplicating it, fails.
         - TestLauncherStdinPayloadReachesTheExecdProcess: pipe the generated remote stdin through a
           LOCAL `bash -s`, with a fake `node` that cats stdin. stdout must equal the payload. A
           payload line `touch $MARKER` must leave no marker.
         - TestLauncherStdinCallSharesPushAndRestore: toolCmdStdin then toolCmd records
           push → restore → helper ssh → tool ssh, with push and restore issued once.

  t-4  Write the Stryker scope helper script                          [verification+risk]
       files:    internal/mutation/strykerscope_js.go (new),
                 internal/mutation/strykerscope_js_e2e_test.go (new)
       covers:   c-2, c-3
       depends_on: []
       preconditions:
         - { run = "test -f internal/mutation/testdata/ts-project/node_modules/@stryker-mutator/core/dist/src/config/config-reader.js" }
         - { run = "test -f internal/mutation/testdata/ts-project/node_modules/picomatch/package.json" }
         - { run = "command -v node" }
       description:
         strykerScopeScript is a Go raw-string const. It is never a .js file
         (TestDetectLanguagesDrossRootIsGoOnly). It works as follows:
         - Reads a `const __dross = {files}` prelude.
         - Rebinds console.* to stderr before any import [risk].
         - Resolves @stryker-mutator/core from the workdir and imports
           dist/src/config/config-reader.js by file URL.
         - Calls loadOptionsFromConfigFile({}) with a stub logger that writes to stderr.
         - Falls back to Stryker's own default mutate globs when there is no config or no `mutate`
           key (source: D-6).
         - Resolves picomatch from the workdir, then through vitest/vite (D-7).
         - Strips `:range` suffixes from config patterns, then applies patterns IN ORDER (a positive
           unions, `!` clears) on absolute paths with dot:false.
         stdout carries exactly one framed line:
           {"dross_scope":{"files":[echo],"verdicts":["mutate"|"config"|"default"]}}
         or {"dross_scope":{"error":"<code>"}} with exit 2.
         Error codes [risk]: no-core, no-config-reader, config-load, bad-mutate,
         no-default-mutate, no-picomatch.
       test_contract:
         All cases are node-gated (t.Fatal under DROSS_REQUIRE_E2E). Each runs in a t.TempDir
         project whose node_modules is symlinked to the fixture's.
         - TestStrykerScopeHelperHonoursConfigNegations. Config: ["src/**/*.ts","!src/lib/generated/**"].
           [slug]/+page.ts → mutate. src/lib/generated/x.ts → config. scripts/b.ts → config.
         - TestStrykerScopeHelperAppliesPatternsInOrder. Config:
           ["src/**/*.ts","!src/gen/**","src/gen/keep.ts"]. keep.ts must be mutated; a
           set-difference implementation fails.
         - TestStrykerScopeHelperStripsRangeSuffix: ["src/a.ts:1-3"] → src/a.ts is mutated.
         - TestStrykerScopeHelperReadsEveryConfigFormat. Rows: stryker.conf.json, stryker.config.mjs,
           stryker.conf.cjs, and .stryker.conf.js under "type":"module". All give the json row's
           decision.
         - TestStrykerScopeHelperFallsBackToStrykerDefaults. Run once with no config and once with a
           config that lacks `mutate`. src/x.ts → mutate, scripts/x.ts → default.
         - TestStrykerScopeHelperDefaultsComeFromStryker: the helper's defaults equal what Go reads
           directly from the installed Stryker package. Hardcoded defaults fail.
         - TestStrykerScopeHelperEmptyDefaultIsAnError [risk]: if the defaults resolve empty, the
           helper must return no-default-mutate, never all-"default" verdicts.
         - TestStrykerScopeHelperAgreesWithStrykersMinimatch (differential). Picomatch verdicts
           must equal Stryker's FileMatcher (minimatch) verdicts on the default globs and on three
           configs. Probe set: src/a.ts, src/a.test.ts, src/W.svelte.test.ts, src/a.Spec.ts, lib/x.mjs,
           src/__tests__/x.ts, src/.hidden/x.ts, src/routes/[slug]/+page.svelte, src/routes/(g)/x.ts,
           scripts/x.ts. A dot:true drift fails the .hidden row.
         - TestStrykerScopeHelperStdoutIsOneFramedLine. Two cases: the no-config case (Stryker logs
           "No config file specified"), and a config that console.logs a JSON-looking line [risk].
           Each must yield exactly one framed line on stdout.
         - TestStrykerScopeHelperNamesItsFailures. Each case exits non-zero with the listed code:
           - invalid JSON config → config-load;
           - a config that throws → config-load [risk];
           - `mutate: "src/**"` (a string) → bad-mutate [risk];
           - node_modules holding only @stryker-mutator → no-picomatch;
           - empty node_modules → no-core.

  t-5  Add the SvelteKit fixture and path guards                      [verification]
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
       covers:   c-2, c-3, c-4
       depends_on: []
       preconditions:
         - { run = "cd internal/mutation/testdata/ts-project/src && test \"$(npm prefix)\" = \"$(cd .. && pwd)\"" }
         - { run = "go list -m golang.org/x/mod" }
       description:
         A package.json-less SvelteKit-shaped sub-project inside ts-project, run with Workdir
         "sveltekit". It reuses ts-project's pinned node_modules, so there is no second lockfile,
         npm ci, audit allowlist or dependabot entry (D-8).
         - Config mutate: ["src/**/*.{ts,svelte}","!src/**/*.test.ts","!src/lib/generated/**"].
         - Every route source is imported by a colocated test.
         - The vitest config copies the parent's svelte transform plugin, with include
           ["src/**/*.test.ts"].
         - The `*`/`?` shapes are never committed; t-9 materialises them at test time.
       test_contract:
         - TestSvelteKitFixtureHasEveryShape. The tree has a [param] dir, a (group) dir,
           +page.svelte, +page.ts, +page.server.ts, a *.svelte.test.ts beside its component, and a
           config-excluded source. The config has ≥1 positive and ≥1 `!` entry. Every non-test,
           non-generated source has a colocated test that imports it. Deleting any shape or the
           negation fails it.
         - TestSvelteKitFixtureInheritsParentToolchain: if sveltekit/ has a package.json or a
           node_modules (npx would then fetch an unpinned stryker), it fails.
         - TestTestdataPathsAreModuleZipSafe: every path under internal/mutation/testdata (skipping
           node_modules, reports, .stryker-tmp) must pass golang.org/x/mod/module.CheckFilePath. A
           committed `star*` or `q?` path fails it.
         - TestFixtureIsAWellFormedProject, TestDeepFixtureStaysDeep and TestStrykerRunsEndToEnd
           stay green unedited [verification+risk]. The parent's vitest include keeps the sveltekit
           tests out of the existing run.

Wave 2 (t-6 depends t-1, t-2, t-3, t-4; t-7 and t-8 depend t-2)
  t-6  Partition the Stryker leg before --mutate                      [verification+risk]
       files:    internal/mutation/stryker.go,
                 internal/mutation/strykerscope.go (new),
                 internal/mutation/strykerscope_test.go (new),
                 internal/mutation/launcher_lock_test.go
       covers:   c-2, c-3, c-5, c-6
       depends_on: [t-1, t-2, t-3, t-4]
       preconditions: []
       description:
         runRanges does the following, in order:
         1. Drops IsStrykerTestFile files BEFORE newLauncher, as a defence for direct callers. If
            nothing is left, it returns Report{Excluded} and spawns nothing.
         2. After the restoreArgv refusal, runs strykerScopeScript via lr.toolCmdStdin on the leg's
            own launcher (so there is one push/restore/lock), honouring Prefix and Workdir.
         3. Parses the response in strykerscope.go. That keeps the parse in a markable file, never
            stryker.go [risk taint companion]. The parse:
            - takes the LAST framed line;
            - requires the echo to equal the request byte-for-byte and len(verdicts) == len(files);
            - maps each verdict to an Exclusion with a fixed label;
            - maps each error code to a dross-authored error that carries no helper text.
         4. If everything is excluded, returns before clearReport and the tool.
         5. Builds runArgs only on the kept files, keeping files[i] and requested[i] aligned.
         Files outside Workdir pass through without partitioning [risk]. Excluded paths are
         repo-relative (Workdir re-prefixed). Report rows and survivors for excluded files are
         dropped. The ReuseReport arm applies only the Go-side test filter and spawns nothing (D-10).
         TestMain parks the strykerScope seam on keep-everything (the launcherHold precedent).
         Tests opt into the real seam with useRealScope(t).
       test_contract:
         No node is needed; the seams are faked.
         - TestStrykerNeverPassesTestFilesToMutate. Files: [src/a.ts, src/a.test.ts,
           src/W.svelte.test.ts, src/b.spec.js], with NO config and a keep-all stub. Then:
           --mutate == "src/a.ts", the stub was asked only about src/a.ts, and Excluded holds three
           "test file" entries.
         - TestDirectRunNeverMutatesTests [risk]: if Run([a.test.ts, b.ts]) puts a.test.ts in
           --mutate, it fails.
         - TestStrykerConfigExclusionNeverReachesMutate: the stub excludes src/gen/x.ts as config.
           --mutate must lack it, and its reason must be "excluded by stryker config".
         - TestStrykerAllExcludedLaunchesNothing (c-5). Two cases:
           (a) only test files, with a Remote target → zero launcherCommand calls, and launcherHold
               is never called;
           (b) the helper excludes all → no rm/mkdir, tool or fetch, and strykerBuildCmd is never
               called.
           In both: LegWall ok=false, counts 0, Score 0.
         - TestStrykerExclusionsAreRepoRelative: with Workdir "web", Excluded entries carry the
           "web/" prefix.
         - TestOutsideWorkdirPassesThrough [risk]: if a file outside Workdir is sent to the helper or
           dropped from argv, it fails.
         - TestPartitionKeepsFilesAndRequestedAligned [risk]. Input: [Widget.svelte,
           Widget.svelte.test.ts, Other.svelte], ranged. Constructs must be asked only for files[i]
           paired with requested[i].
         - TestStrykerScopeParseIntegrity [risk]. Each of these must be an error, never a
           keep-all:
           - an echo differing by one byte (NFC vs NFD é, `$` expanded);
           - 2 verdicts for 3 files;
           - the verdict "maybe";
           - no framed line at all.
           Noise lines before the framed line still parse.
         - TestStrykerScopeFailureIsALegError: a non-zero exit, a timeout from a hanging fake node
           (timeout var lowered), malformed stdout, or an error code must each yield an error naming
           "stryker scope" plus a dross-authored cause, with a canary string in the helper's stderr
           absent from it. The tool must never spawn. A fail-open to "mutate everything" fails it.
         - TestStrykerRemoteScopeRunsAfterRestoreBeforeTool. With the real seam and a fake
           launcherCommand, the order must be: hold → push → restore → scope ssh (stdin carries
           `const __dross`) → rm/mkdir → tool → fetch → release. Push and restore are issued once.
         - TestStrykerScopeHonoursDockerPrefix: with Prefix "docker compose exec app", the helper
           argv is [docker compose exec app node -].
         - TestStrykerReuseReportSkipsTestFilesWithoutSpawning. Input: a reused report naming a.ts
           and a.test.ts, with a Survived mutant in the test file. Expect no spawn,
           Excluded={a.test.ts}, no Surviving or Files row for a.test.ts, and no checkInstrumented
           refusal.
         - TestStrykerOrdinaryPathArgvUnchangedThroughScope (c-6): with a keep-all stub, argv is
           byte-equal to "--mutate src/lib/util.ts:3-9", both whole and ranged.
         - TestStrykerScopeSeamDefaultIsReal: the production default saved before TestMain's swap
           has the same reflect pointer as (*Stryker).scope.
         - These pass with NO edits (c-6 adjacency): stryker_test.go, range_test.go, argv_test.go,
           restore_test.go, launcher_test.go, remote_failure_test.go.
         - Companion gate: `go test ./internal/cmd -run 'Taint|ExecConsent|Audit'` stays green
           (TestAuditScansMutationAndShip and the subprocargs node entry unchanged under stdin
           transport).

  t-7  Record exclusions in verify; never launch an empty leg          [risk+verification]
       files:    internal/verify/verify.go,
                 internal/verify/exclusion_test.go (new),
                 internal/toolfence/fields.go
       covers:   c-2, c-3, c-5, c-6
       depends_on: [t-2]
       preconditions: []
       description:
         In RunScoped, the StaticExcluder is applied per adapter BEFORE resolveConstructs/PlanRanges
         (D-2). Excluded files go to t.Skipped with their fixed label, and leave the leg's Files.
         In the success arm, Report.Excluded entries are moved into t.Skipped and pruned from the
         leg's Files/Ranges/WholeFile. Only files actually dispatched to that leg are moved; foreign
         entries are ignored. A leg whose kept set is empty is not recorded as a LanguageRun. Error
         legs are untouched. Update the MutationSkipped doc and the toolfence SkippedFile.Reason
         Why/Writers: the reason is a dross constant, never helper output [risk+mvp].
       test_contract:
         - TestRunScopedNeverPlansTestFiles [risk]: a fake ConstructResolver records a call for
           `a.test.ts` → it fails.
         - TestRunScopedMovesExclusionsIntoSkipped. A fake RangeRunner returns Excluded
           [a.test.ts "test file", gen.ts "excluded by stryker config"] for [a.ts, a.test.ts, gen.ts],
           with hunks on all three. Skipped must hold both with their reasons, leg.Files == [a.ts],
           and Ranges/WholeFile must have no key for the excluded two.
         - TestRunScopedRecordsNoLegWhenEverythingExcluded (c-5). With a static + config mix:
           - no stryker LanguageRun is recorded;
           - Skeleton gives MutationStatus "skipped", MutationScore 0 and MutantsInScope 0;
           - there is one NOTE "skipped <f>: <reason>" per file.
           A 1.0 score or a "measured" status fails it.
         - TestRunScopedMixedLegKeepsMeasuredStatus: a measured gremlins fake beside an all-excluded
           stryker fake → status "measured" from gremlins only, and no stryker leg.
         - TestOtherAdaptersCandidateListsUnchanged [risk] (c-6). The change set holds `x_test.go`,
           `Foo.test.cs` and `a.test.ts`. If the gremlins or stryker-net fakes receive a different
           file list than before, it fails.
         - TestForeignExclusionIgnored [risk]: if an Excluded entry naming a file the adapter was
           never given lands in Skipped, it fails.
         - TestRegistryIsWellFormed and TestRegistryPinsEveryDeclaredField stay green with the
           updated Writers.
         - TestRunRecordsAdapterErrorAndContinues and TestNonGoPhaseIsNotAllSkipped stay green
           unedited.

  t-8  Report nothing-measured and drop excluded files from the ETA   [verification+risk]
       files:    internal/cmd/verify.go,
                 internal/cmd/verify_summary_test.go,
                 internal/cmd/verify_eta.go,
                 internal/cmd/verify_eta_stryker_test.go
       covers:   c-5
       depends_on: [t-2]
       preconditions: []
       description:
         When there are no legs and Skipped is non-empty, printVerifySummary prints
         "nothing measured: every changed file was skipped" in place of "no adapter ran"
         [verification]. strykerLegs drops StaticExcluder-excluded files, so an all-test change set
         announces no Stryker ETA [risk] (D-11).
       test_contract:
         - TestVerifySummaryAllExcludedSaysNothingMeasured. printVerifySummary on Tests{Skipped only}
           must print "skipped <file> — <reason>" per file and a "nothing measured" line, and must
           contain neither "1.00" nor "score=1".
         - TestStrykerETASkipsAllTestLeg [risk]: if strykerLegs still returns a leg for an all-test
           change set, it fails.
         - TestVerifySummaryPrintsPackagesAndSurvivors stays green unedited.

Wave 3 (depends t-1, t-6)
  t-9  Prove every route shape mutates end-to-end                     [verification+risk]
       files:    internal/mutation/stryker_shapes_e2e_test.go (new)
       covers:   c-1, c-2
       depends_on: [t-1, t-6]
       preconditions:
         - { run = "cd internal/mutation/testdata/ts-project && node -e \"process.exit(require('./node_modules/@stryker-mutator/core/package.json').version==='9.6.1'?0:1)\"" }
         - { run = "command -v npx" }
       description:
         Materialise a project in t.TempDir():
         - copies of ts-project's package.json and vitest.config.ts;
         - a stryker.conf.json with mutate ["src/**/*.{ts,svelte}","!src/**/*.test.ts"];
         - a node_modules symlink;
         - one mutable file per routeShapes row, including the uncommittable `*`, `?`, `{}`, `!`,
           `@`, `|` and space shapes;
         - a colocated test per shape [risk];
         - a decoy sibling `aXb/tally.ts` beside `a*b/tally.ts` [risk].
         Then run the real Stryker adapter with useRealScope(t) over every shape source plus its
         test, in one run.
       test_contract:
         - TestSvelteKitPathsEveryShapeIsMutated (node-gated; t.Fatal under DROSS_REQUIRE_E2E):
           - every routeShapes source has Killed+Survived+Timeout+Errors ≥ 1 in report.Files, and
             a failure names the dropped shape;
           - stderr lacks "did not result in any files";
           - every colocated test is in Report.Excluded as "test file" and absent from report.Files;
           - the decoy `aXb/tally.ts` has zero mutants, which proves no wildcard overmatch [risk].
           Because the test iterates t-1's table, an escape row cannot exist without an e2e proof.

Wave 4 (depends t-4, t-5, t-6, t-7, t-9)
  t-10 Run the SvelteKit verify leg in CI                              [verification+risk]
       files:    internal/verify/sveltekit_e2e_test.go (new),
                 .github/workflows/ci.yml,
                 internal/cmd/ci_go_test_step_test.go
       covers:   c-1, c-2, c-3, c-4, c-5
       depends_on: [t-4, t-5, t-6, t-7, t-9]
       preconditions:
         - { run = "test -r \"$HOME/.claude/memory/reference_ci_supply_chain_hardening.md\"" }
         - { run = "cd internal/mutation/testdata/ts-project && node -e \"process.exit(require('./node_modules/@stryker-mutator/core/package.json').version==='9.6.1'?0:1)\"" }
       description:
         A node-gated verify-package e2e drives verify.RunScoped + Skeleton with a real
         &mutation.Stryker{ProjectRoot: <abs ts-project>, Workdir: "sveltekit"} over every fixture
         file. Its skip reason is local and mirrors e2eSkipReason (D-9).
         The mutation-ts job's single go test invocation gains:
         - TestStrykerEscapedGlobsMatch, TestStrykerScopeHelper, TestStrykerTestFilesCoverStryker,
           TestSvelteKitPaths;
         - the existing but unselected TestStrykerInstrumentsBracketPaths [risk];
         - ./internal/verify/.
         It stays one invocation with no -timeout. Audit ci.yml against the supply-chain checklist
         before editing (global CI hygiene rule).
       test_contract:
         - TestSvelteKitPathsVerifyLegEndToEnd (node-gated; t.Fatal under DROSS_REQUIRE_E2E):
           - one typescript leg with no Error;
           - every route source (+page.svelte, [slug]/+page.ts, (marketing)/about/+page.server.ts)
             has ≥1 mutant in leg.Mutation.Files;
           - no *.test.ts is in leg.Files or leg.Mutation.Files;
           - Skipped holds every test file as "test file" and src/lib/generated/schema.ts as
             "excluded by stryker config";
           - Skeleton status is "measured".
         - TestSvelteKitPathsVerifyLegAllExcluded (node-gated). Input: only the fixture's tests plus
           the generated file. Expect no stryker LanguageRun, status "skipped", MutationScore 0, and
           every file named in Skipped (c-5 against the real helper).
         - TestCIMutationTSSelectsTheNewE2E [verification+risk]. The mutation-ts invocation must list
           ./internal/verify/. Its compiled -run regex must match TestSvelteKitPathsVerifyLegEndToEnd,
           TestSvelteKitPathsEveryShapeIsMutated, TestStrykerEscapedGlobsMatchUnderStrykersMinimatch,
           TestStrykerInstrumentsBracketPaths, TestStrykerTestFilesCoverStrykerDefaultNegations, and
           each TestStrykerScopeHelper* func found by scanning the sources. Every selector
           alternative must name a real Test func, so a typo or rename fails it.
         - TestCIGoTestStepsLive stays green: exactly one go test in mutation-ts, no -timeout, piped
           to testsummary.
```

These apply to every task:
- New test names must be unique package-wide (TestNoTestLost).
- New files need `git add -N` before the tracked-only ratchets run.
- A node-gated test counts as green only when it ran under `DROSS_REQUIRE_E2E=1`.

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 | t-1, t-9, t-10 |
| c-2 | t-2, t-4, t-5, t-6, t-7, t-9, t-10 |
| c-3 | t-3, t-4, t-5, t-6, t-7, t-10 |
| c-4 | t-5, t-10 |
| c-5 | t-6, t-7, t-8, t-10 |
| c-6 | t-1, t-2, t-6, t-7 |

Spec edges: empty → c-5 (t-6, t-7, t-8, t-10 all-excluded); encoding → c-1 (t-1 table incl. comma and leading `!`, t-9 materialised shapes); adjacency → c-6 (t-1 unedited goldens, t-2 dispatch pins, t-6 unedited suites, t-7 other-adapter lists).

## Disagreements

**D-1: Helper transport.**
- risk and mvp: `node -e <prelude+script>` as argv. This needs an argfence carve-out for node plus a subprocargs `-e` value-flag entry. risk adds chunking under a 96 KiB per-arg budget, because Linux MAX_ARG_STRLEN is 128 KiB.
- verification: `node -` with the script on stdin, which mirrors astspan. Remotely the payload is appended after the `exec 'node' '-'` line of the `bash -s` stream, and a local `bash -s` test proves it.
- risk and mvp rejected stdin because "remote stdin already carries the bash -s script". verification answers that objection with the exec-handoff.

Default: stdin (t-3). It keeps the node argfence rule ("the only positional is the literal `-`", policy.go:101) intact and removes the chunking machinery.

Why it matters: it decides whether t-3 exists, or whether the argfence/subprocargs files plus a chunker join the partition task. If the `bash -s` premise fails on the real host (bash reading the script byte-by-byte from a pipe), fall back to risk's t-4 chunked `-e`.

**D-2: Where exclusion happens.**
- mvp: a pre-dispatch `Excluder` in RunScoped running the helper on its OWN launcher. That gives a literal "leg not launched", but costs a second remote push and `npm ci`.
- verification: everything happens in the leg. Report.Excluded is consumed in the success arm, and Ranges are pruned after the fact. Test files still reach resolveConstructs.
- risk: a hybrid. A pure-Go StaticExcluder applies in verify before planning, and the config partition runs in-leg on the leg's launcher.

Default: risk's hybrid (t-2 + t-6 + t-7).

Why it matters: it determines whether test files are ever construct-resolved (an astspan node spawn per test file), whether remote runs pay a double restore, and which package owns the c-5 "not launched" proof.

**D-3: Paren escaping.**
- risk escapes every `(`/`)`, arguing it is harmless to minimatch. That changes the argv of every `(group)` route and breaks the pinned row at stryker_test.go:761, which contradicts risk's own "existing goldens hold" contract.
- verification and mvp escape parens only after an extglob introducer or inside the wrapped segment.

Default: narrow (verification).

Why it matters: c-6 adjacency and the existing golden. Under the narrow rule, `+page@(group).svelte` is the case that must be proven, and t-1's oracle row covers it.

**D-4: Comma in a path.**
- risk: `,`→`?`, a documented one-character overmatch, so the file still gets mutated.
- verification: refuse with a named error, which becomes a FLAG leg error.
- mvp: does not address it.

Default: refuse (verification). Comma is not among c-1's listed metacharacters, and an overmatch silently mutates a sibling file.

Why it matters: under refusal, ONE comma-named changed file fails the whole Stryker leg, a large blast radius. Under overmatch, that file is measured but out-of-scope survivors can appear. The user should confirm.

**D-5: Reason label text.**
- risk and mvp: three fixed labels, guarded by TestExclusionReasonLabelsAreFixed.
- verification: "excluded by stryker config <name>", which appends the config file name.

Default: the fixed labels, which match exclusion_reporting's enumerated text literally.

Why it matters: it changes t-2's label test, t-6/t-7/t-10's expected strings, and the toolfence Why. verification's form is more useful but strays from the lock's wording.

**D-6: Source of Stryker's default mutate globs.**
- risk: `defaultOptions.mutate` from core/dist/src/config/index.js, the object ProjectReader compares against.
- mvp: @stryker-mutator/api/dist/schema/stryker-core.json.
- verification: api's strykerCoreSchema export.

All three satisfy "read from Stryker itself". Default: left to the t-4 implementer, pinned by TestStrykerScopeHelperDefaultsComeFromStryker, with t-2's precondition on core/config/index.js.

Why it matters: preconditions and the drift test's oracle path differ, and risk claims the api schema has no exports entry, which is unverified here.

**D-7: picomatch resolution when it is absent.**
- risk and mvp: a named `no-picomatch` error, with no fallback.
- verification: resolve from the workdir, then through vitest/vite, and only then error.

Default: verification's resolution chain, ending in the named `no-picomatch` code.

Why it matters: a jest-runner project may have no picomatch at all, in which case c-3 cannot run there. See L-1.

**D-8: Fixture form.**
- risk: a nested `ts-project/sveltekit/` with its own vitest config and `.mjs` config.
- verification: a nested `sveltekit/` with no package.json, plus guards.
- mvp: extend ts-project's root itself and rewrite its stryker.conf.json.

Default: nested and package.json-less (verification). mvp's version changes the config that TestStrykerRunsEndToEnd runs under, which perturbs the existing proof.

Why it matters: the shape of the t-5 files, and whether the existing e2e is touched. If the npm-prefix precondition fails, risk's fallback is a sibling fixture with its own lockfile plus npm ci/audit steps, which is a bigger supply-chain surface.

**D-9: Where the c-4 e2e lives.**
- risk and verification: internal/verify. It drives the real RunScoped → Skeleton, avoids the TestMain parking, and gets its own 10-minute go-test budget. CI adds ./internal/verify/ to the single invocation.
- mvp: internal/mutation. Its reason: `go test` across two packages runs two Stryker processes in one fixture dir in parallel. It rejected verify-level e2e and proves composition with stubs.

Default: internal/verify (t-10). The Workdir "sveltekit" gives it its own .stryker-tmp and reports dir, separate from the ts-project root run.

Why it matters: if Stryker or vitest still collide through the shared node_modules (for example a vite cache under node_modules/.vite), CI flakes. The fallback is mvp's adapter-level placement, which loses the through-verify proof that c-4 asks for.

**D-10: ReuseReport arm.**
- mvp: run the helper on reuse, so config-excluded files leave checkInstrumented's request list.
- risk and verification: apply only the static test filter and spawn nothing. risk accepts that config-excluded files then read as "contributed no mutants".

Default: no spawn.

Why it matters: the existing "reuse spawns nothing" contract against the accuracy of the reuse report for config-excluded files.

**D-11: ETA and the summary line.**
- risk: change strykerLegs so an all-test leg announces no ETA.
- verification: change the summary line to "nothing measured", and calls the ETA out of scope.
- mvp: changes neither, arguing the existing "skipped — no adapter ran" already satisfies c-5.

Default: both (t-8), on the include-first rule.

Why it matters: whether t-8 exists. "no adapter ran" is arguably false when Stryker was dispatched and excluded everything, and c-5 asks for "nothing measured".

**D-12: Task granularity and the wave split.**
- mvp: 5 tasks / 2 waves. Its t-2 bundles the test filter, helper, transport carve-out and audit.
- risk and verification: 8 tasks each.

Default: 10 tasks. The verification skeleton is used, with risk's wave-1 predicate/types split (t-2) and the cmd-side split (t-8), so that verify wiring and cmd surfacing start in wave 2 alongside the leg.

Why it matters: more, smaller tasks mean more parallel wave-2 work and narrower reviews, at the cost of more commits and gates.

**D-13: Does `__tests__/` count as a "test file"?**
- risk: the predicate is the union of c-2's `*.test.*`/`*.spec.*` and Stryker's default negations, including `__tests__/` segments.
- verification: `src/__tests__/h.ts` is NOT a test file. With no config it gets "outside stryker default globs", and src/tests/x.ts is false.

Default: verification's narrower predicate (casing yes, `__tests__/` no).

Why it matters: the reason a `__tests__` helper gets (test file vs outside defaults), and that file's mutation under a config whose positive globs include it. See L-2.

## Lock conflicts

**L-1: glob_source (picomatch).** The lock's rationale ("Same semantics as Stryker") is false on the installed toolchain:
- Stryker's FileMatcher matches with `minimatch` (core/dist/src/config/file-matcher.js:2).
- `@stryker-mutator/core` does not depend on picomatch. In the fixture, picomatch arrives only through vitest/vite/tinyglobby.

The lock can be honoured as written in the fixture and in vitest projects. However:
- (a) In a project where picomatch is not resolvable, such as a jest-runner one, the helper cannot classify anything. The leg then fails with `no-picomatch`, so c-3 cannot be met there.
- (b) Any picomatch/minimatch semantic divergence makes dross disagree with `stryker run`, which defeats the decision's stated purpose. The merged plan follows the lock and adds a differential test against Stryker's minimatch (t-4) to surface (b).

Amending the lock to "match with Stryker's own FileMatcher/minimatch" is the user's call, not a planner's. All three drafts flagged this.

**L-2: test_file_patterns.** The lock says the pattern "mirrors Stryker's default negations", then lists `*.spec.*, *.test.*`. These are two different sets:
- Stryker 9.6.1's default negations are `!(*.+(s|S)pec|*.+(t|T)est).<ext>`, which excludes only when `.test`/`.spec` immediately precedes the extension, so it misses `foo.test.svelte.ts`. They also include `!{src,lib}/**/__tests__/**`.
- The parenthetical `*.test.*` catches `foo.test.svelte.ts` but not `__tests__/`.

No predicate can honour both halves literally. The merged plan takes the parenthetical plus Stryker's casing, and excludes `__tests__/` (D-13). The user should say which half governs.
