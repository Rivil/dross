# Draft: toolchain-pinning (mvp lens)

Phase toolchain-pinning — 10 tasks across 5 waves

Shape: one directory on the host, `<granted workdir>/.dross-tools`, holding
`go/`, `node/`, `dotnet/`, `bin/` (GOBIN), `npm/` (npm prefix), `env` (PATH and
runtime vars, sourced by every remote script), `manifest` (what dross put there)
and `.lock`. One live copy per runtime, no version store.

```
Wave 1
  t-1  Read pins and resolve runtime releases
       files:    internal/toolpin/pins.go (new), internal/toolpin/pins_test.go (new),
                 internal/toolpin/release.go (new), internal/toolpin/release_test.go (new)
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       covers:   c-2, c-4, c-5, c-11
       depends:  -
       desc:     pins.go: runtime pin = version or range + the file it came from (go.mod toolchain,
                 then go line; .nvmrc, then package.json engines.node; global.json sdk.version), a
                 Satisfies(found) comparison, and tool pins from go.mod requires, package.json
                 packageManager and exact devDependencies. release.go: pin + host OS/arch -> exact
                 version, archive URL and publisher checksum (Go dl JSON, Node index + SHASUMS256.txt,
                 .NET release metadata sha512). Node's index goes through the existing
                 pincheck.HTTPResolver.
       contract: - if go.mod's `toolchain go1.27.5` stops winning over `go 1.27.0`, the precedence test
                   gets 1.27.0 and fails
                 - if `.nvmrc` 22 with engines ">=24 <25" is not refused naming both files, the conflict
                   test fails
                 - if engines ">=22.22.0" resolves to a 24.x release instead of the newest 22.x, the
                   lowest-major test fails (httptest index carrying both)
                 - if an installed 22.23.0 is called a mismatch for ">=22.22.0", or Go 1.27.4 is called a
                   match for 1.27.5, the Satisfies table fails
                 - if a missing global.json, a global.json with no sdk.version, or an .nvmrc of `node` or
                   `lts/*` returns a version instead of a refusal naming the file, the unpinned table fails
                 - if a publisher listing has no checksum for the chosen archive and release.go still
                   returns a download, the missing-checksum test fails

  t-2  Put dross's tool directory on remote runs
       files:    internal/remote/remote.go, internal/remote/runtree.go, internal/localstore/store.go,
                 internal/remote/remote_test.go, internal/remote/runtree_test.go
       covers:   c-1, c-6
       depends:  -
       desc:     Target gains an absolute ToolsDir, set once in ReadRemoteGrants from the GRANTED
                 workdir, so In and RunTree carry it unchanged. writePreamble sources
                 `<ToolsDir>/env` when it exists, after the user's own exports and before the cd.
                 SyncArgs excludes and protects `/.dross-tools`; notSeeded skips it.
       contract: - if RunTree or In re-roots ToolsDir along with Workdir, the test that runs a script in
                   a leg tree and in `web/` with a shim `go` in the granted workdir's tools dir gets the
                   host's go and fails
                 - if a forwarded PATH in Target.Env is applied after the env file, the precedence test
                   finds the host's go first and fails
                 - if DetachScript loses the preamble's env, the detached-job test sees the host's node
                   and fails
                 - if a real rsync --delete push removes `.dross-tools/go/bin/go`, or a local
                   `.dross-tools` crosses to the host, the sync test fails
                 - if PrepareTreeScript copies `.dross-tools` into a leg tree, the seeding test fails

Wave 2
  t-3  Install, inspect and remove tools on the host        (depends t-2)
       files:    internal/remote/toolchain.go (new), internal/remote/toolchain_test.go (new)
       covers:   c-1, c-3, c-5, c-6, c-7, c-9, c-11
       depends:  t-2
       desc:     Script builders + parsers: inspect (uname, versions of host-own and dross-own go, node
                 and .NET SDKs, manifest), install a runtime (curl on the host -> sha256/sha512 check ->
                 extract in `.staging` -> run its version command -> swap into place -> manifest + env),
                 run an install command with GOBIN and NPM_CONFIG_PREFIX pointed at the tools dir and
                 record it, drop one runtime, and remove the whole dir.
       contract: - if a runtime archive whose checksum differs is extracted, or anything is left under
                   `.staging`, `go/` or the manifest afterwards, the bad-checksum fake-host test fails;
                   the error must contain the archive file name
                 - if an install killed between extract and swap leaves something the next inspect reports
                   as installed, the interrupted-install test fails
                 - if installing go1.27.5 over 1.27.4 leaves any 1.27.4 file behind, the replacement test
                   fails
                 - if inspect runs `go version` without GOTOOLCHAIN=local, the test whose shim go answers
                   with the go.mod version unless that variable is set reports a false match and fails
                 - if a recipe or an `npm install -g` line writes outside the tools dir, the before/after
                   listing of a fake HOME (go/bin, npm prefix, .profile, .bashrc) differs and the test fails
                 - if a declared install line that ran, even one that exited non-zero, is missing from the
                   manifest or comes back altered (quotes, newline), the manifest round-trip test fails

  t-4  Refuse toolchain changes while a run is in flight    (depends t-2)
       files:    internal/remote/toolchain_hold.go (new), internal/remote/toolchain_hold_test.go (new),
                 internal/cmd/test.go, internal/cmd/test_wait_test.go
       covers:   c-8, c-10
       depends:  t-2
       desc:     HoldToolchain takes the host lock with the zero wait, then an exclusive non-blocking
                 flock on `.dross-tools/.lock`, then reads `.dross-runs`: a scheduled or running run is
                 in flight, a run directory with an exit code is uncollected; both come back by run id.
                 A suite that gives up on the host lock and runs alongside keeps a session holding that
                 file shared, under its run id, until it ends.
       contract: - if a mutation leg holds the host lock and HoldToolchain succeeds, or its error omits
                   the holder's run id, the busy-host test fails
                 - if a detached run still sleeping toward --at (holding no lock) is not reported, the
                   scheduled-run test fails
                 - if a `dross test` running alongside a leg does not block HoldToolchain after that leg
                   ends, the alongside test fails
                 - if a `dross test` starts its lanes while HoldToolchain is held, the reverse-order test
                   sees a spawn before the release and fails
                 - if a host without flock is changed instead of refused, the no-flock test fails

  t-5  Give every built-in recipe an exact version          (depends t-1)
       files:    internal/cmd/lane_install.go, internal/cmd/remote_bootstrap.go,
                 internal/cmd/lane_install_test.go, cmd/pincheck/main.go, cmd/pincheck/coverage_test.go
       covers:   c-4
       depends:  t-1
       desc:     Five new `pkg@version` consts replace the @latest/unversioned rows and join
                 pincheck's sourcePins. The resolver takes the repo's tool pins and substitutes the
                 repo's version (and module path, for a /v2 golangci-lint) where one is declared.
                 This also pins `dross test lane install --local`, which shares the table.
       contract: - if any argv in either recipe table lacks an exact version or says latest, the
                   structural table sweep fails
                 - if go.mod requires honnef.co/go/tools at another version and the staticcheck step still
                   installs dross's, the repo-pin test fails; same for packageManager "pnpm@9.1.0+sha512…"
                 - if a new version const is not in sourcePins, TestEveryPinSiteIsChecked fails

Wave 3
  t-6  Bootstrap pinned runtimes and tools                  (depends t-1, t-3, t-4, t-5)
       files:    internal/cmd/remote_bootstrap.go, internal/cmd/remote_bootstrap_cmd.go,
                 internal/cmd/remote_bootstrap_test.go, internal/cmd/remote_bootstrap_lane_test.go,
                 internal/cmd/remote_bootstrap_cmd_test.go
       covers:   c-1, c-2, c-3, c-5, c-8, c-9, c-11
       depends:  t-1, t-3, t-4, t-5
       desc:     Each host is inspected after its probe. Every runtime a tool needs gets its own step
                 ahead of the tools: satisfied, install, mismatch (found vs pinned) or refused naming
                 the file to add. A gremlins/lane step whose runtime is planned is no longer refused.
                 --apply runs inside HoldToolchain; every remote install goes through t-3's scripts.
                 A dross-installed tool whose manifest version is not the wanted one is planned again,
                 and a dross runtime is dropped when the host's own now satisfies the pin.
                 (remote_bootstrap_pool_test.go shares the fixtures: list it if the stub changes.)
       contract: - if a fake host with no go, and a go.mod pinning go1.27.5, ends --apply with a later
                   `dross test` script resolving any other go, the end-to-end test fails
                 - if a plan line omits the version or the file it was read from, the plan-text test fails
                 - if a repo that needs Node and has neither .nvmrc nor engines yields an install step
                   instead of a refusal naming .nvmrc, the unpinned test fails; same for global.json
                 - if a host go1.27.4 against pin 1.27.5 prints "already installed", the mismatch test fails
                 - if a second --apply with the same pins reaches the install seam, the idempotence test
                   fails
                 - if a checksum refusal lets bootstrap exit 0, or lets the tools needing that runtime be
                   attempted, the bad-checksum command test fails
                 - if --apply installs while HoldToolchain reports a run, the in-flight command test fails

  t-7  Add dross remote clean                               (depends t-3, t-4)
       files:    internal/cmd/remote_clean.go (new), internal/cmd/remote_clean_test.go (new),
                 internal/cmd/remote_grant.go, cmd/dross/testdata/cli_tree.txt
       covers:   c-7, c-8, c-10, c-11
       depends:  t-3, t-4
       desc:     Dry run by default over every granted host: lists the manifest and each install line
                 that ran. --apply removes the tools dir inside HoldToolchain. --all --apply also empties
                 the granted workdir and removes this workdir's run trees and build cache beside it,
                 refusing on uncollected runs. --all refuses a workdir that is not a dross copy (no
                 .dross/project.toml). The golden gains both `remote` and `mutation remote` spellings.
       contract: - if a dry run, with or without --all, changes one file on the fake host, the
                   before/after listing test fails
                 - if --apply removes a staticcheck the host user installed in their own go/bin, or leaves
                   `.dross-tools`, the ownership test fails
                 - if an install line that ran is not printed with the remove-by-hand notice, the
                   install-line test fails
                 - if --apply proceeds while HoldToolchain reports a run, the in-flight test fails
                 - if --all --apply proceeds with a run directory holding an exit code, or does not name
                   that run id, the uncollected test fails
                 - if --all --apply leaves anything in the workdir or touches a sibling workdir's runs
                   root, the leftover test fails; a workdir with no .dross/project.toml must be refused
                 - if the bootstrap plan after a clean does not list the removed tools as installs, the
                   replan test fails

Wave 4
  t-8  Send remote lane installs through the tool directory (depends t-6)
       files:    internal/cmd/lane_install.go, internal/cmd/test_lane_install.go,
                 internal/cmd/test_lane_install_test.go, internal/cmd/lane_install_residue_test.go
       covers:   c-4, c-6, c-7, c-8
       depends:  t-6
       desc:     runLaneInstall's remote half uses t-6's host install path, for recipes and declared
                 lines, so `dross test lane install --apply` records, locks and stays inside the tools
                 dir as bootstrap does. A missing runtime there points at `dross remote bootstrap`.
                 The local half is unchanged.
       contract: - if a remote `dross test lane install --apply` puts gotestsum in the host user's go/bin,
                   or leaves it out of the manifest, the placement test fails
                 - if a declared line's exec does not see GOBIN and NPM_CONFIG_PREFIX, the test whose
                   line writes both to a file fails
                 - if it installs while HoldToolchain reports a run, the in-flight test fails
                 - if --local starts exporting GOBIN or writing a manifest, the local-spawn test fails

  t-9  Report runtime mismatches in doctor                  (depends t-6)
       files:    internal/cmd/doctor.go, internal/cmd/doctor_remote_test.go
       covers:   c-3, c-11
       depends:  t-6
       desc:     The Remote section inspects the chosen host and prints t-6's runtime verdicts: found
                 and pinned version for a mismatch, counted as an issue. An unpinned runtime is a
                 warning naming the file to add.
       contract: - if a host node 20.1.0 against engines ">=24 <25" prints no line with both versions, or
                   does not raise the issue count, the mismatch test fails; same for a .NET SDK
                 - if doctor and the bootstrap dry run classify one shared fixture table differently, the
                   agreement test fails
                 - if a satisfied range is reported as an issue, the satisfied test fails

Wave 5
  t-10 Document pinned installs and clean                   (depends t-7, t-8)
       files:    README.md, docs/dross.1, ARCHITECTURE.md, assets/prompts/_options.lanes.md,
                 internal/cmd/lane_install_docs_test.go
       covers:   c-2, c-7, c-10
       depends:  t-7, t-8
       desc:     Replace every "never installs a language runtime" and "versions are whatever a recipe
                 resolves" statement, add clean / --apply / --all to the remote row and man page, and say
                 what clean cannot undo. Fix the command's own Long text only if t-6 left it stale.
       contract: - if README, the man page, ARCHITECTURE or _options.lanes.md still says dross never
                   installs a language runtime, the stale-claim test fails
                 - if the README remote row omits `dross remote clean`, --all or the remove-by-hand limit
                   on install lines, the clean-docs test fails
```

Preconditions: none. No task needs a gate that its dependencies don't already give.

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 | t-2 (every run uses it), t-3 (install), t-6 (bootstrap) |
| c-2 | t-1 (pins, refusals), t-6 (plan text), t-10 |
| c-3 | t-3 (true version read), t-6 (dry run), t-9 (doctor) |
| c-4 | t-1 (repo tool pins), t-5 (recipes), t-8 (remote lane installs) |
| c-5 | t-1 (publisher checksum), t-3 (host check, no residue), t-6 (exit code) |
| c-6 | t-2 (PATH only in dross's scripts), t-3 (GOBIN, npm prefix), t-8 |
| c-7 | t-3 (manifest), t-7 (clean), t-8 (records lane installs), t-10 |
| c-8 | t-4 (guard), t-6, t-7, t-8 (callers) |
| c-9 | t-3 (swap), t-6 (replan and no-op) |
| c-10 | t-4 (uncollected runs), t-7 (--all), t-10 |
| c-11 | t-1, t-3, t-6, t-7, t-9 |

All 11 criteria are covered.

## Judgment calls

- **Env file on the host, not versions on the Target.** Chose sourcing `.dross-tools/env` in writePreamble; rejected having each caller compute PATH, because detached jobs, leg trees, lanes, deps and probes all pass through that one function already.
- **ToolsDir is set in ReadRemoteGrants.** Rejected deriving it from Workdir at use, because RunTree and In move Workdir and mutation legs would then miss the tools.
- **One live copy per runtime, swapped in place.** Rejected a versioned store with garbage collection: c-9 wants old versions gone and c-8 already keeps runs away during the swap.
- **The laptop resolves version and checksum; the host downloads and verifies.** Rejected downloading here and pushing: it costs the user's uplink. A host with no curl, tar or checksum tool is refused by name.
- **Run the version command in staging before the swap.** Rejected a libc detection table: this catches musl hosts and wrong architectures too.
- **Read Go's version with GOTOOLCHAIN=local.** Inside the synced repo a plain `go version` can answer with go.mod's version, hiding the mismatch c-3 is about.
- **A second lock beside the host lock.** `dross test` runs without the host lock after its wait expires, so the host lock alone does not satisfy c-8. Rejected making suites refuse instead, which would undo suite_participation.
- **Scheduled detached runs count as in flight.** They hold no lock until they start, but would start with the toolchain gone.
- **Uncollected runs are read from the host, not localstore.** The host's run directories also show runs dispatched from another clone.
- **A run after a pin change is not blocked.** Doctor and the bootstrap dry run report the drift; rejected a refusal in every run, since no criterion asks for one.
- **.NET is an exact match, ignoring global.json rollForward.** node_range is locked for Node only.
- **`lts/*`, `node` and `lts/<name>` in .nvmrc are refused.** They name a moving target, which c-2 treats as no pin.
- **Only the repo root is searched for pins.** Rejected walking subprojects; the refusal names the root file to add.
- **A ranged devDependency is not a tool pin.** dross's shipped version is used; rejected parsing lockfiles.
- **golangci-lint keeps the v1 module path by default.** That is what `@latest` resolved to; a repo requiring /v2 in go.mod gets /v2.
- **Download and build caches stay in the host user's cache directories.** c-6 lists bin, npm globals, profiles and PATH, and ordinary runs fill those caches already.
- **`dross test lane install` does not install runtimes itself.** c-1 gives that to bootstrap; the lane verb points there.
- **Tests that pin the old refusals are rewritten in t-5 and t-6.** TestResolveInstallRefusesRuntimes, TestPlanRefusesMissingRuntime, TestPlanRefusesRuntimeTools and TestLaneRuntimeRefusalIsCountedRefusedNotFailed encode the superseded install_scope decisions.
- **not_paths.txt belongs to t-1 only.** Its package.json, global.json and release-index decode structs carry json tags, and the audit files unexported ones too (pincheck.nodeRelease). The host manifest is plain lines, so t-3 adds none.
- **t-1 has five files, one of them a fixture list.** Kept whole rather than split into pins and releases: one new package, and nothing can use either half alone.
