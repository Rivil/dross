# Plan draft (lens: mvp)

```
Phase stryker-sveltekit-paths — 5 tasks across 2 waves

Wave 1
  t-1  Escape every glob metacharacter in --mutate
       files:    internal/mutation/stryker.go,
                 internal/mutation/stryker_test.go,
                 internal/mutation/range_test.go
       covers:   c-1, c-6
       description: Widen escapeGlobMeta from "[" "]" to every minimatch/brace
                 metacharacter a route path can carry (* ? { } ( ) and the extglob
                 openers ! @ + when followed by "("), each as a one-char bracket
                 expression in the same single pass, and apply the final-segment
                 @(...) wrap to any path that was rewritten. A path with none of
                 them stays byte-identical. Spaces need no escape (npm's sh() quotes them).
       contract: - TestEscapeGlobMeta table gains rows for src/routes/(app)/+page.ts,
                   [[lang]]/+layout.ts, [...rest]/+server.ts, "{v} @w!x.ts", "x*y.ts",
                   "x?y.ts", "(a).ts"; leaving "*" raw fails the x*y.ts row, and an
                   unescaped ")" inside the @( ) wrap fails the (a).ts row.
                 - the existing npm-quote-set guard (stryker_test.go ~836) is extended
                   to every new row: an escaped form with no char in npm's quoting set
                   fails it (the sh -c re-glob hole).
                 - c-6: escapeGlobMeta("src/lib/utils/format.ts") and the
                   TestRunArgsEmitsLineRanges golden ("--mutate src/tally.ts:3-5")
                   stay byte-identical; any rewrite of an ordinary path fails them.
       depends_on: []
       preconditions: []
       status:   pending

  t-2  Add Stryker Exclude seam + node matcher
       files:    internal/mutation/adapter.go,
                 internal/mutation/stryker_exclude.go (new),
                 internal/mutation/stryker_exclude_test.go (new),
                 internal/argfence/policy.go,
                 internal/cmd/subprocargs_audit_test.go
       covers:   c-2, c-3, c-6
       description: adapter.go: optional `Excluder` interface
                 (Exclude(files) (kept []string, excluded []Exclusion, err error)) and
                 three reason constants ("test file", "excluded by stryker config",
                 "outside stryker default globs"). stryker_exclude.go: (*Stryker).Exclude
                 first drops test files Go-side (basename *.test.* / *.spec.*, incl.
                 *.svelte.test.ts — mirrors Stryker's default negations); if anything
                 remains, runs an embedded node script through a launcher's toolCmd
                 (local / docker prefix / remote, same Workdir as the leg) that imports
                 core's dist/src/config/config-reader.js BY FILE PATH, calls
                 loadOptionsFromConfigFile({}) with a stub logger, falls back to
                 mutate.default from @stryker-mutator/api/dist/schema/stryker-core.json,
                 and classifies each workdir-trimmed path with picomatch (negations
                 applied). Argv is `node -e <script> <request-json>` (ssh stdin already
                 carries the remote script, so `node -` cannot be used remotely);
                 argfence node Why + the audit's node value-flag set gain `-e`.
                 Reasons are dross constants, never helper text. Helper failure
                 (no node, no core, no picomatch, malformed JSON) is an error.
       contract: - Exclude(["src/a.ts","src/a.test.ts","src/W.svelte.test.ts","src/b.spec.js"])
                   with strykerBuildCmd swapped for a spawn counter returns kept
                   ["src/a.ts"] and three Exclusions reasoned "test file"; dropping the
                   .svelte.test.ts case from the matcher fails it.
                 - all-test input returns kept=[] and the spawn counter stays 0 (no
                   helper launched when nothing is left to classify).
                 - faked helper output {"src/draft.ts":"config"} yields
                   Exclusion{src/draft.ts, "excluded by stryker config"}; {"x.ts":"default"}
                   yields "outside stryker default globs"; unparseable helper stdout
                   returns an error, not kept=all (fail-open would hand tests to --mutate).
                 - with Workdir="web", the helper request carries "src/a.ts" and the
                   Exclusion is reported as "web/src/a.ts".
                 - c-6: a type assertion test fails if *Gremlins or *StrykerNet ever
                   satisfies Excluder.
                 - TestSubprocArgs audit (subprocargs_audit_test.go) fails if `-e` is
                   emitted without being in node's value-flag set.
       depends_on: []
       preconditions:
         - { run = "test -f internal/mutation/testdata/ts-project/node_modules/@stryker-mutator/core/dist/src/config/config-reader.js && test -f internal/mutation/testdata/ts-project/node_modules/@stryker-mutator/api/dist/schema/stryker-core.json" }
       status:   pending

  t-3  Extend ts-project fixture with SvelteKit routes
       files:    internal/mutation/testdata/ts-project/stryker.conf.json,
                 internal/mutation/testdata/ts-project/src/routes/(app)/recipes/[id]/+page.ts (new),
                 internal/mutation/testdata/ts-project/src/routes/(app)/recipes/[id]/page.svelte.test.ts (new),
                 internal/mutation/testdata/ts-project/src/routes/[[lang]]/+layout.ts (new),
                 internal/mutation/testdata/ts-project/src/routes/api/[...rest]/+server.ts (new),
                 internal/mutation/testdata/ts-project/src/routes/odd/{v} @w!x.ts (new),
                 internal/mutation/testdata/ts-project/src/routes/(app)/draft.ts (new),
                 internal/mutation/testdata/ts-project/scripts/seed.ts (new),
                 internal/mutation/ts_fixture_test.go
       covers:   c-1, c-4
       description: One tiny exported function per route file (mutable operators;
                 NoCoverage is enough for "mutants reported"); page.svelte.test.ts is the
                 colocated *.svelte.test.ts importing +page.ts. Config mutate becomes
                 ["src/**/*.ts","src/**/*.svelte","!src/**/*.test.ts","!src/routes/**/draft.ts"]
                 so draft.ts is negated and scripts/seed.ts is outside every positive glob.
                 No `*`/`?` files are committed: Go module zips reject those names
                 (golang.org/x/mod fileNameOK) and would break `go install` — t-4 makes
                 them at test time.
       contract: - TestFixtureIsAWellFormedProject asserts the config carries at least
                   one "!" negation and a .svelte positive glob; reverting the config to
                   the old two-entry list fails it.
                 - a new TestFixtureCarriesEveryRouteShape asserts each committed route
                   file exists on disk and that no tracked fixture path contains "*" or
                   "?"; committing x*y.ts (module-zip-breaking) fails it.
       depends_on: []
       preconditions: []
       status:   pending

Wave 2 (depends t-1, t-2, t-3)
  t-4  E2E SvelteKit leg + CI selector
       files:    internal/mutation/stryker_e2e_test.go,
                 .github/workflows/ci.yml
       covers:   c-1, c-2, c-3, c-4
       description: TestStrykerSvelteKitLegEndToEnd: creates src/routes/odd/x*y.ts and
                 src/routes/odd/q?r.ts at runtime (t.Cleanup removes them), calls
                 Exclude over every route file + page.svelte.test.ts + draft.ts +
                 scripts/seed.ts, then Run(kept) on the real fixture.
                 TestStrykerExcludeUsesDefaultsWithoutConfig: helper-only run in a
                 t.TempDir() with node_modules symlinked to the fixture's and no
                 stryker config; src/a.ts kept, src/a.test.ts "test file",
                 other/b.ts "outside stryker default globs". Both use e2eSkipReason
                 + the DROSS_REQUIRE_E2E fatal branch; both names join the CI
                 "stryker end-to-end mutation run" -run selector. Before editing
                 ci.yml, audit it against ~/.claude/memory/reference_ci_supply_chain_hardening.md.
       contract: - every route source ([id]/+page.ts, [[lang]]/+layout.ts,
                   [...rest]/+server.ts, "{v} @w!x.ts", x*y.ts, q?r.ts) has
                   killed+survived+timeout+errors > 0 in report.Files and the tool output
                   carries no "did not result in any files"; reverting t-1's "*" escape
                   makes x*y.ts report 0 mutants and fails it.
                 - no report.Files key ends in .test.ts, and page.svelte.test.ts is in
                   excluded with reason "test file" (c-2).
                 - draft.ts and scripts/seed.ts are absent from kept and from
                   report.Files, each reasoned "excluded by stryker config" (c-3).
                 - default-globs test: removing the schema fallback leaves other/b.ts
                   kept and fails it.
                 - CI: the selector regex names both tests, so a skip under
                   DROSS_REQUIRE_E2E is a red job, not a green skip.
       depends_on: [t-1, t-2, t-3]
       preconditions:
         - { run = "command -v node && test -d internal/mutation/testdata/ts-project/node_modules/picomatch" }
       status:   pending

Wave 2 (depends t-2)
  t-5  RunScoped drops excluded files before the leg
       files:    internal/verify/verify.go,
                 internal/verify/dispatch_surface_test.go,
                 internal/toolfence/fields.go
       covers:   c-2, c-3, c-5, c-6
       description: In RunScoped, after grouping and BEFORE resolveConstructs /
                 PlanRanges, an adapter implementing mutation.Excluder has its file
                 list passed through Exclude; excluded files go to t.Skipped as
                 SkippedFile{File, Reason} and leave the leg's Files. A group left
                 empty records no LanguageRun and the adapter is never run. An Exclude
                 error records the leg as failed through the existing
                 RecordLegError path (no fail-open). Non-Excluder adapters are
                 untouched. toolfence's SkippedFile.Reason entry gains the new writer
                 and its Why is corrected (a node helper now runs, but the reason is a
                 dross constant, not its output).
       contract: - stub Excluder excluding every file: RunScoped returns no Languages,
                   the stub's Run/RunRanges call count is 0, Skipped names each file with
                   its reason, and Skeleton gives MutationStatus "skipped" with
                   MutationScore 0 — a vacuous 1.0 or a recorded zero-mutant leg fails (c-5).
                 - partial exclusion: the LanguageRun's Files and plan.Ranges omit the
                   excluded file, and resolveConstructs is never asked for it.
                 - Exclude returning an error yields a LanguageRun with Error set and a
                   FLAG finding; a fallback that ran the adapter on all files fails it.
                 - c-6: a non-Excluder stub named "gremlins" receives exactly the input
                   file list (TestNonGoPhaseIsNotAllSkipped stays green unchanged).
                 - toolfence stale-declaration / writer test fails if verify.go's new
                   Reason assignment is not listed in fields.go Writers.
       depends_on: [t-2]
       preconditions: []
       status:   pending
```

## Coverage

- c-1 → t-1 (escape), t-3 (fixture shapes), t-4 (real run: >=1 mutant per shape)
- c-2 → t-2 (Go-side test-file filter, no-config), t-4 (real leg), t-5 (Skipped with reason, never a survivor)
- c-3 → t-2 (helper honours config incl. negations), t-4 (real config exclusions), t-5 (reported as excluded by config)
- c-4 → t-3 (SvelteKit fixture), t-4 (real leg in CI)
- c-5 → t-5 (all-excluded: no leg, status skipped, score 0, files named); t-2 (tests-only: helper not spawned)
- c-6 → t-1 (ordinary --mutate byte-identical), t-2 (gremlins/Stryker.NET not Excluders), t-5 (non-Excluder lists unchanged)

## Judgment calls

- Filter in RunScoped via an optional `Excluder` seam, not inside runRanges: keeps leg Files/ranges honest and "leg not launched" literal; rejected the in-leg version (needs Report plumbing plus stripping plan.Ranges). Cost: a remote verify pushes and runs `npm ci` twice (helper launcher, then leg launcher) — minutes against an hours-long leg.
- Test-file filter in Go, before any spawn: c-2 then holds with no config, with no node, and when the helper breaks; rejected doing it only in the helper.
- Helper is a Go string run as `node -e <script> <json>`, not `node -` on stdin like astspan: the remote ssh stdin already carries the script, and the locked decision requires remote execution. Costs one argfence/audit carve-out.
- A helper failure fails the leg (FLAG via RecordLegError); rejected fail-open, which would put test files back on --mutate.
- Extend the existing ts-project fixture instead of adding a second SvelteKit fixture: reuses npm ci, npm audit, dependabot and the CI job; a second fixture would double all of them. Routes are plain .ts files, so @sveltejs/kit is not needed.
- `*`/`?` paths are created at test time and never committed (Go module zips reject them; committing would break `go install`). Combine { } @ ! space into one committed file name: a broken escape for any one character still drops that file to 0 mutants.
- E2E runs at adapter level (Exclude + Run) in internal/mutation, so it reuses e2eSkipReason and the existing CI step. Rejected an internal/verify e2e: `go test` across two packages would run two Stryker processes in one fixture dir in parallel. RunScoped's composition is proven by t-5's stubs.
- ReuseReport is not special-cased: Exclude still runs the helper, which reads config and runs no tool. Rejected skipping it, which would put config-excluded files back into checkInstrumented's request list.
- FLAG for the user: Stryker matches --mutate and config globs with minimatch (core/dist/src/config/file-matcher.js), while the locked glob_source decision says picomatch. Plan follows the lock. Using Stryker's own FileMatcher would match the tool exactly; the e2e tests should catch any divergence that matters for these shapes.
- No internal/cmd/verify.go change: printVerifySummary already prints each Skipped entry and the "skipped — no adapter ran" status, which is c-5's "nothing measured".
