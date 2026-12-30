# toolchain-pinning: synthesis

## Scores

| Dimension | risk (20 tasks, 8 waves) | mvp (10 tasks, 5 waves) | verification (18 tasks, 7 waves) |
|---|---|---|---|
| Criteria coverage | 11/11. Deepest on c-5, c-8 and c-10. Reads c-2 loosely: a runtime that is present but unpinned is not refused | 11/11, but thin on c-9: it never says that Go tools are rebuilt after a Go change | 11/11. Reads c-2 as written. Removes a dead run's reports without a word under c-10 |
| Test-contract specificity | High. Names cut points, races and hostile inputs | Medium-high. Good "if X, test Y fails" form, but t-3 and t-6 each carry six or more behaviours | Highest. Concrete versions, a verdict table, call counts, and the mutation each test catches |
| Granularity | Good. Runtime install and tool install are separate tasks | Too coarse. t-6 covers seven criteria; t-3 holds every host script | Good. t-7 is heavy (runtimes, tools and lines) |
| Wave correctness | Sound but long: lane install waits until wave 7. Misses `not_paths.txt` for its new json structs | Sound and shortest | Sound, with one file gap: t-3 and t-8 need every remote script to register, and neither lists `remote.go` |

**Skeleton: verification.** It has the sharpest contracts, extends the seam the code already shares (`remoteProbeFn`), and lists companion files most completely. The in-flight guard, the split between runtime and tool installs, and the split between shipped and repo tool pins come from risk.

## Merged plan

**T** is `<granted workdir>/.dross-toolchain`: `go/<v>`, `node/<v>`, `dotnet/<v>`, each with a `current` link; `bin` (GOBIN); `npm` (npm prefix); `staging`; `manifest`.
**Fake host** is `internal/remotetest.FakeHost`: real bash and rsync behind an ssh shim. Tests stub `curl`, `go`, `npm` and `dotnet` on it, and nothing touches the network. Exclusion cases call `NeedFlock`, so they are skipped on a Mac and run on the Linux gate.
Test names listed in `internal/cmd/testdata/cli_surface/tests_before.txt` must survive (`TestNoTestLost`). Tests that pin the old "never installs a runtime" rule are rewritten under their old names.

```
Phase toolchain-pinning — 20 tasks across 7 waves

Wave 1

  t-1  Read runtime pins and judge versions                         [verification + risk]
       files:       internal/toolchain/pins.go (new), internal/toolchain/pins_test.go (new),
                    internal/toolchain/noderange.go (new), internal/toolchain/noderange_test.go (new),
                    internal/cmd/testdata/pathfence_scan/not_paths.txt
       depends_on:  -
       description: Pure offline reader. For go, node and dotnet it gives a version or range and its source file, or a refusal
                    naming the file to add. Satisfies(version) lives only here. go.mod goes through x/mod/modfile. The one
                    package.json reader also returns packageManager and devDependencies, for t-4.
       covers:      c-2, c-3, c-11
       contract:
         - go.mod with `go 1.27.0` and `toolchain go1.27.5` gives 1.27.5; with no toolchain line, or `toolchain default`, 1.27.0
         - `go 1.24` accepts any 1.24.x and not 1.25.0; a full `go 1.27.0` is exact
         - .nvmrc `v24.21.0` beats engines `>=24 <25`; .nvmrc `22` with engines `>=24 <25` is refused, and the message holds both
           file names; .nvmrc `24` with engines `>=24.5` accepts 24.6.0 and not 24.4.0
         - range table, each row with the versions just inside and just outside its bounds: `>=24 <25`, `>=22.22.0`, `^22.3.0`,
           `~22.3`, `22.x`, `24`, `20 || 22`, `18 - 20`
         - `lts/*`, `lts/jod`, `node`, `latest`, `*` and `<25` are refused, naming their file; an unparseable range is refused,
           never read as "any"
         - global.json sdk.version 9.0.100 is read with comments and a trailing comma present; no sdk.version, only msbuild-sdks,
           or `9.0` is refused naming global.json; 9.0.105 does not satisfy 9.0.100
         - no go.mod, no Node file, no global.json: three refusals, each naming the file to add
         - package.json and .nvmrc are looked for at the repo root, then in [mutation.stryker].workdir; the pin names the path it
           came from; a workdir that leaves the repo is refused (pathfence.Contain)
         - without its not_paths.txt rows TestEveryPathShapedFieldIsDeclared fails

  t-2  Ship an exact version per recipe                             [risk]
       files:       internal/cmd/lane_install.go, internal/cmd/lane_install_test.go, cmd/pincheck/main.go,
                    cmd/pincheck/coverage_test.go
       depends_on:  -
       description: The five laneInstallRecipes rows take package-level pin consts in the gremlinsPin shape. Each joins sourcePins,
                    so the weekly check covers it. Versions are looked up when the task runs. golangci-lint stays on the v1 path.
       covers:      c-4
       contract:
         - a walk of laneInstallRecipes and bootstrapRecipes fails, naming the row, on any installable argv without an exact
           @version, so an `@latest` or a bare `pnpm` added later is red
         - a pin const missing from sourcePins fails TestEveryPinSiteIsChecked
         - `dross test lane install --local` runs the pinned argv on this machine (localInstallFn stub)

  t-3  Put T on PATH and shield it from sync                        [verification + risk]
       files:       internal/remote/toolchain.go (new), internal/remote/toolchain_test.go (new), internal/remote/remote.go,
                    internal/remote/remote_test.go, internal/remote/runtree.go
       depends_on:  -
       description: Target remembers its granted workdir when In or RunTree re-roots it. writePreamble adds T to PATH, after the env
                    exports, when T exists. SyncArgs protects T from --delete and excludes it from the push; leg trees are never
                    seeded with it. T's layout and the manifest's line format, writer and parser are defined here.
       covers:      c-1, c-6, c-11
       contract:
         - T holds a stub go 1.27.5 and the login PATH a stub go 1.20: `go version` through Script prints 1.27.5 for the granted
           target, for In("web") and for RunTree(id). Deriving T from Target.Workdir fails the last two
         - the same through DetachScript: the detached job's own log shows 1.27.5
         - a target whose Env carries PATH and GOTOOLCHAIN still runs T's go; writing the PATH line before the exports fails this
         - GOROOT is unset and GOTOOLCHAIN is `local` only while go/current exists; DOTNET_ROOT is set only while dotnet/current
           exists; without T the host's own go runs, and GOROOT and GOTOOLCHAIN reach it untouched
         - a remembered workdir that is not a clean absolute path is refused by Validate
         - a real rsync over a workdir holding T deletes a stale source file and leaves T byte-identical, also with LegPushRules;
           dropping the protect rule fails this
         - a repo that TRACKS .dross-toolchain/bin/go does not overwrite the host's; dropping the exclude rule fails this. The rules
           are anchored: web/.dross-toolchain is synced like any directory
         - PrepareTreeScript over a workdir holding T leaves no .dross-toolchain in the leg's tree
         - a manifest line written by the shell and parsed in Go gives back the same values, with a quote, a newline and `$(x)`

Wave 2

  t-4  Read the repo's own tool pins                                [risk + verification + mvp]
       files:       internal/toolchain/tools.go (new), internal/toolchain/tools_test.go (new)
       depends_on:  t-1
       description: The exact version a repo declares for staticcheck, golangci-lint, gotestsum and gremlins (go.mod), pnpm
                    (packageManager) and markdownlint-cli (devDependencies). Gives version, file and install spec, or "no pin", which
                    means dross's shipped version.
       covers:      c-4
       contract:
         - a direct require of honnef.co/go/tools v0.6.1 gives staticcheck@v0.6.1 from go.mod; so does a `tool` line whose require is
           marked `// indirect`; an indirect require with no tool line gives no pin
         - a pin on golangci-lint/v2 gives the /v2/cmd path, never the v1 path at a v2 version
         - packageManager `pnpm@9.1.0+sha512.abc` gives 9.1.0; `yarn@4.1.0` gives no pnpm pin
         - devDependencies `0.41.0` is a pin and `^0.41.0` is not; a version with a space, a quote or a leading dash is an error
         - a go.mod or package.json that does not parse is an error naming the file, never "no pin"

  t-5  Look up releases and publisher checksums                     [verification + risk]
       files:       internal/toolchain/release.go (new), internal/toolchain/release_test.go (new),
                    internal/cmd/testdata/pathfence_scan/not_paths.txt
       depends_on:  t-1
       description: On this machine, turns a pin and the host's platform into version, file name, https URL and checksum, from go.dev's
                    download list, nodejs.org's index and SHASUMS256.txt, and .NET's release metadata. An interface with injectable
                    base URLs, so internal/cmd never imports net/http. Tests use httptest only.
       covers:      c-1, c-2, c-5, c-11
       contract:
         - Node index with 22.21.0, 22.22.0, 22.23.1, 24.21.0 and 25.0.0: `>=22.22.0` gives 22.23.1 and `>=24 <25` gives 24.21.0.
           Taking the newest match gives 25.0.0 for the first and fails
         - `>=22.99.0` against the same index gives 24.21.0; .nvmrc `24` with engines `<24.10` gives the newest 24.x below 24.10
         - `go 1.24` with no patch gives the newest listed 1.24.x, never 1.25
         - an exact Node pin never reads the index; a server that fails the test on that request stays quiet
         - an exact version the publisher does not list is an error naming version and source file, with no other version offered
         - a file missing from SHASUMS256.txt, an empty hash, or one of the wrong length for its algorithm is an error naming the
           file, never a release without a checksum
         - .NET 9.0.100 on linux-x64 gives the SDK tar.gz with its sha512, not the runtime's and not the .zip
         - Linux/x86_64, Linux/aarch64 and Darwin/arm64 map to each publisher's names; any other pair is refused by name
         - a 500, a timeout, truncated JSON and a redirect to http:// are errors, and none falls back to another version
         - a URL or file name from upstream that is not https or holds a shell metacharacter is refused

  t-6  Report host versions in the probe                            [verification + risk]
       files:       internal/remote/toolchain_status.go (new), internal/remote/toolchain_status_test.go (new),
                    internal/remote/remote.go, internal/remote/remote_test.go
       depends_on:  t-3
       description: Probe also returns, for each runtime it is asked about, the host's own version and T's version, plus the platform
                    and T's manifest. In remote.go only Probe and Readiness change; t-7's edits there do not overlap.
       covers:      c-3, c-7, c-9, c-11
       contract:
         - host go 1.20 on the login PATH and T go 1.27.5: both come back, each marked as the host's or dross's
         - a stub go that prints 1.27.5 unless GOTOOLCHAIN is local, and then 1.20, is reported as 1.20
         - a version shim that answers by directory is asked from the workdir; a workdir not there yet does not fail the version read
         - dotnet is asked with --list-sdks and every SDK comes back; a `--version` that fails under global.json changes nothing
         - a runtime that prints no version is "present, version unreadable", neither missing nor a match
         - a manifest cut off in its last line keeps the whole lines; output cut before its end line is an error, never "nothing
           installed"; a login banner is ignored
         - control characters and a 10,000-character version reach no error and no Readiness field (TestNoSpawnOutputEscapes)
         - a probe that asks for no runtime makes the same ssh calls as today; a transport failure is still ErrTransport; the host's
           files are the same before and after

  t-7  Register runs and exclude toolchain changes                  [risk + verification]
       files:       internal/remote/toolchainuse.go (new), internal/remote/toolchainuse_test.go (new), internal/remote/remote.go,
                    internal/remote/hold.go, internal/remote/hold_test.go
       depends_on:  t-3
       description: Every script with a lock holder takes a shared lock on .dross-runs/.use/<run id> on fd 7, which its children
                    inherit; HoldScript does the same. ExclusiveScript(body) runs body only when no run is registered, under a lock
                    that new registrations wait for. The hold a toolchain change takes for itself does not register.
       covers:      c-8
       contract:
         - ExclusiveScript refuses and names the run, body not run, for each of: a detached job still in its --at sleep; a suite
           running alongside after the host lock is freed; a suite between two lanes; a job whose shell died but whose child lives
         - a run that starts while body runs waits, then sees the finished toolchain; when its wait expires it fails with a message
           and its command never starts; two bodies never overlap
         - a run killed with SIGKILL stops counting with no cleanup step; a .use file nobody has locked refuses nothing
         - a lock file removed while a run waits for it is noticed (-ef) and the registration retried
         - DetachScript's ssh still returns at once with fd 7 inherited; fds 8 and 9 keep their meaning
         - HoldScript registers in both the Held and the Alongside outcome, and does not create a workdir that is not there
         - a change that holds the host lock is not refused by its own hold; removing that exemption makes every --apply refuse
         - no flock on the host: a suite still runs; ExclusiveScript refuses, naming flock, and runs nothing

Wave 3

  t-8  Register suites for their whole length                       [verification + risk]
       files:       internal/cmd/test.go, internal/cmd/test_wait_test.go, internal/cmd/test_remote_test.go
       depends_on:  t-7
       description: holdHostForSuite hands its run id back, and every remote line of the suite (prepare, relate, command) carries it.
                    Needed because `--wait 0` on a busy host leaves no hold session open at all.
       covers:      c-8
       contract:
         - with --wait 0 on a busy host, every spawned remote line carries the suite's run id; so do a lane's prepare and relate lines
         - without flock on the host the suite still runs, with the same single warning as today
         - the exit codes of a red suite, a selector miss and a transport failure do not change
         - `dross test --local` and an ungranted repo register nothing

  t-9  Install a runtime whole or not at all                        [risk + verification]
       files:       internal/remote/toolchain_install.go (new), internal/remote/toolchain_install_test.go (new)
       depends_on:  t-7
       description: ExclusiveScript body: clear staging, download with curl (https only), check the sum, unpack, ask the new binary its
                    version, rename into place, switch `current`, write the manifest, remove the replaced version. A second script
                    only retires a runtime, for a pin the host now meets itself.
       covers:      c-1, c-5, c-6, c-9, c-11
       contract:
         - a wrong checksum exits non-zero, names the archive and never unpacks it; T is as it was: staging empty, `current` unmoved,
           manifest unchanged
         - killed after the download, mid-unpack, after the rename and after the link switch: `current` is each time the old version,
           the new one or absent, never a broken link, and the next install completes
         - a right checksum whose binary does not start or prints another version (glibc build on musl) is refused before `current`
           moves
         - 1.27.4 to 1.27.5 leaves only 1.27.5 and one go row in the manifest; if 1.27.5 fails, 1.27.4 is still there and runs
         - no curl, no tar, or neither sha tool on the host: refused by that tool's name, nothing written
         - HOME (go/bin, npm prefix, .npmrc, .bashrc, .profile, .dotnet) and the login PATH are identical before and after
         - with a registered run nothing is downloaded and the run is named

  t-10 Script the removal of T                                      [verification + risk]
       files:       internal/remote/toolchain_clean.go (new), internal/remote/toolchain_clean_test.go (new)
       depends_on:  t-6, t-7
       description: Lists T from its manifest, and removes T whole as an ExclusiveScript body, through removeFunc.
       covers:      c-7, c-8
       contract:
         - after removal T is gone, and a staticcheck in the host's own ~/go/bin, a system go, the synced sources and .dross-runs are
           byte-identical
         - cut off halfway, the manifest is still there, so the next listing names everything and the next removal finishes
         - something in T that is not in the manifest (a crashed install) is listed as leftover and removed too
         - T being a symbolic link is refused, and the target directory keeps its files
         - read-only module-cache directories are removed; one that cannot be exits non-zero and is named
         - a registered run: nothing removed, run named. No T: empty listing, exit 0

  t-11 Script the removal of the whole workdir                      [risk + verification]
       files:       internal/remote/workdir_clean.go (new), internal/remote/workdir_clean_test.go (new)
       depends_on:  t-7
       description: ExclusiveScript body for --all. Lists, then empties the granted workdir (T included) but keeps the directory, and
                    removes this workdir's leg trees, seed, deps and scratch cache beside it. The host's files decide what is
                    uncollected; written-off run ids come in as SweepScript takes them.
       covers:      c-8, c-10
       contract:
         - a run directory with an exit code whose id is not written off refuses, names the run and removes nothing, T included; the
           same id written off does not refuse; a run dispatched from another laptop blocks as well
         - a dead run whose reports were never collected also refuses, naming it
         - refused before any rm: workdir `/`, the login user's HOME or a parent of it, and a non-empty directory with neither
           .dross/project.toml nor .dross-runs in it
         - afterwards the workdir exists and is empty; RunsRoot and the scratch directory are gone; a neighbour .dross-cache/<other>
           and <other>.runs are untouched
         - the listing names every top-level entry, so a file somebody else put there is seen before --apply
         - cut off halfway, a second run finishes; .dross-runs goes last, since it is what still marks the directory as dross's

  t-12 Plan versions, mismatches and refusals                       [verification + risk]
       files:       internal/cmd/remote_toolchain.go (new), internal/cmd/remote_toolchain_test.go (new),
                    internal/cmd/remote_bootstrap.go, internal/cmd/remote_bootstrap_test.go,
                    internal/cmd/remote_bootstrap_lane_test.go, internal/cmd/remote_bootstrap_cmd.go,
                    internal/cmd/remote_bootstrap_cmd_test.go, internal/cmd/hermetic_env_test.go
       depends_on:  t-1, t-2, t-4, t-5, t-6
       description: One pure verdict per runtime (match, install, replace, retire, refused) from pin and probe, shared with doctor.
                    Runtimes get steps of their own ahead of the tools that need them; tool steps take the repo's pin, else the
                    shipped one. A release-lookup seam that TestMain points at a stub. --apply on a runtime step errors until t-15.
                    (Eight files: the rule being replaced is pinned in three existing test files.)
       covers:      c-1, c-2, c-3, c-4, c-9, c-11
       contract:
         - verdict table over go, node and dotnet, the host's own version {none, matching, other, unreadable} by T's {none, matching,
           other}: "other" and "unreadable" with nothing matching in T are never Present
         - host go 1.24.1 against pin 1.27.5 carries both versions and go.mod, and never "already installed"
         - the host matches and T holds an old version: the plan retires T's copy and downloads nothing. Without that, T's stale go
           shadows the right one
         - a host that satisfies the pin plans nothing and makes no upstream call; T at Node 24.20.0 under `>=24 <25` is kept when
           24.21.0 is out
         - gremlins missing on a host with no go: a go step precedes gremlins, and gremlins is not refused (rewrites
           TestPlanRefusesMissingRuntime under its name)
         - go needed and no go.mod: one refusal naming go.mod, no step carries a version, and it is refused also when the host has a go;
           `dotnet` with no global.json is refused naming global.json
         - npx, npm and node in three lanes give ONE node step; .nvmrc against engines refuses it, naming both
         - a tool whose manifest spec differs from the wanted one is replaced; every Go tool in T is planned again when T's Go changes;
           an unchanged pin replans none
         - a tool on the host's own PATH and not in the manifest is Present and never replaced
         - the release list can't be reached: that step fails with the reason and moves the exit code, no other version is used, and
           the other steps are still planned
         - an ungranted declared line is still refused; TestMain fails a test that reaches the real release lookup

Wave 4

  t-13 Install tools and lines inside T                             [risk + verification]
       files:       internal/remote/toolchain_tools.go (new), internal/remote/toolchain_tools_test.go (new)
       depends_on:  t-9
       description: Built on t-9's staging and manifest writer. A built-in Go or npm tool installs into T with throwaway caches and
                    GOFLAGS cleared, run outside the repo, and is recorded with the runtime version it was installed with. A declared
                    line runs with GOBIN and npm's prefix pointed into T, and is recorded before it runs.
       covers:      c-4, c-6, c-7, c-9
       contract:
         - with GOBIN, GOFLAGS=-mod=vendor and npm's prefix set in the host user's own config, the tool still lands in T, and
           ~/go/bin, ~/go/pkg and the user's npm prefix gain nothing
         - a failing or killed install writes no manifest row, and the version installed before still runs
         - a tool moved to a new version, or rebuilt for a new Go, leaves one copy and one manifest row
         - a declared `go install x` lands in T/bin and `npm install -g x` in T/npm
         - a declared line killed halfway is in the manifest; if the record cannot be written the line does not run
         - a line with a newline, a quote and `$(x)` reads back byte for byte, and reading the manifest runs nothing; the same line run
           twice is listed once

  t-14 Show version mismatches in doctor                            [verification + risk]
       files:       internal/cmd/doctor.go, internal/cmd/doctor_remote_test.go, internal/cmd/doctor_lane_toolchain_test.go
       depends_on:  t-12
       description: Doctor probes for the runtimes behind its tools (bootstrapProbeSet) and prints t-12's verdict.
       covers:      c-3, c-11
       contract:
         - host go 1.20, pin 1.27.5, gremlins present: doctor prints both versions, go.mod and `dross remote bootstrap`. Today's probe
           set never asks about go, so this fails without the wider set
         - the same for node against .nvmrc and for dotnet against global.json
         - T holds the pinned version over an old host go: no mismatch line
         - over t-12's verdict table, doctor and the bootstrap dry run say mismatch on exactly the same rows
         - a mismatch is a warning and leaves doctor's exit code alone; a missing adapter tool still counts as an issue
         - an unpinned runtime prints the file to add; doctor never calls the release lookup (the stub fails the test)
         - an unreachable host prints that and no version verdict

Wave 5

  t-15 Apply the plan under the guard                               [verification + risk]
       files:       internal/cmd/remote_bootstrap_cmd.go, internal/cmd/remote_bootstrap_cmd_test.go,
                    internal/cmd/remote_bootstrap_apply_test.go (new), internal/cmd/remote_bootstrap_pool_test.go,
                    internal/cmd/remote_bootstrap.go
       depends_on:  t-12, t-13
       description: The report prints version, source file and found-versus-pinned. --apply takes each host's lock with zero wait, probes
                    and plans again under it, then installs runtimes before tools through t-9 and t-13. An empty plan locks nothing.
                    Help text rewritten.
       covers:      c-1, c-2, c-3, c-4, c-5, c-8, c-9
       contract:
         - host go 1.20, go.mod pinning 1.27.5: the dry run prints 1.20, 1.27.5 and go.mod on one line, never "already installed", takes
           no lock, works while a leg is running, and leaves the host's disk unchanged
         - then --apply twice: the second makes no download, runs no install and exits 0 (the stub curl's call count)
         - pin moved to 1.27.6, --apply: 1.27.6 runs, 1.27.5 is gone, and Go-built tools were installed again
         - a checksum that does not match: exit 1, the archive named, and the next dry run plans the same install
         - a failed go install reports the Go tools as not attempted, still installs node, and exits 1
         - a run in flight: exit 1 naming the run, no download started; the other hosts of the pool are still done
         - a pin or host changed between the first look and the lock is planned from the second look; a lost hold stops before the next
           step and says so; the lock is released on every path
         - every installing line shows an exact version and whether the repo or dross chose it

  t-16 Add `dross remote clean`                                     [verification + risk]
       files:       internal/cmd/remote_clean.go (new), internal/cmd/remote_clean_test.go (new), internal/cmd/remote_grant.go,
                    cmd/dross/testdata/cli_tree.txt
       depends_on:  t-10, t-12, t-13
       description: Covers every granted host, as bootstrap does. A dry run lists; --apply prints the list and the install lines BEFORE
                    removing, since the record goes too, then takes the host lock and runs t-10's script. Tests fill T through t-13.
       covers:      c-7, c-8
       contract:
         - without --apply it lists each runtime and tool with its version, and a snapshot of the host's disk is unchanged
         - clean --apply, then a bootstrap dry run plans the same steps as before the first install
         - a host with its own gremlins beside dross's staticcheck: only staticcheck is listed and removed, and gremlins still runs
         - every recorded line is printed with its lane and "by hand" in both modes, a failed line included, and also when the
           connection drops during the removal; with none recorded nothing is said about it
         - with a leg, an alongside suite or a scheduled run in flight, --apply exits 1 naming it and T is unchanged; the dry run lists
         - one unreachable host in the pool: the others are cleaned, that host is named, exit 1; no grant: the error names
           `dross remote grant`
         - cli_tree.txt without `dross remote clean` and `dross mutation remote clean` fails the tree golden

Wave 6

  t-17 Add `clean --all`                                            [verification + risk]
       files:       internal/cmd/remote_clean.go, internal/cmd/remote_clean_test.go, cmd/dross/testdata/cli_tree.txt
       depends_on:  t-11, t-16
       description: --all shows t-11's listing and, with --apply, runs its removal. Passes the ids SweepableLeftovers has written off
                    for that host and workdir, and forgets their local notes once they are gone.
       covers:      c-8, c-10
       contract:
         - `clean --all` alone changes nothing on the host and lists T, the repo copy, the run directories and the leg trees by path
         - a finished, uncollected run: `--all --apply` exits 1 naming the run and `dross verify results`, and T is still there; plain
           `--apply` on the same host works and leaves that run alone
         - after collecting, `--all --apply` succeeds, the workdir is empty, and `dross test` afterwards syncs and runs
         - a written-off id for another host or workdir does not unblock this one
         - leftover notes for this host and workdir go only after success; those of other hosts stay
         - a scheduled detached run blocks as in flight, with its own id, not as "uncollected"

  t-18 Install lane tools through T                                 [verification + risk + mvp]
       files:       internal/cmd/lane_install.go, internal/cmd/test_lane_install.go, internal/cmd/lane_install_test.go,
                    internal/cmd/test_lane_install_test.go, internal/cmd/remote_bootstrap_lane_test.go,
                    internal/cmd/lane_install_residue_test.go, internal/cmd/lane_remote_consent_test.go
       depends_on:  t-15
       description: On the granted host `dross test lane install` uses the same plan, guard and install scripts as bootstrap. A missing
                    runtime points at bootstrap. On this machine only the versions change: the repo's pin, else the shipped one.
       covers:      c-4, c-6, c-7, c-8
       contract:
         - `dross test lane install lint --apply` on the fake host puts staticcheck in T/bin and leaves the user's ~/go/bin as it was;
           the same tool through bootstrap leaves an identical manifest
         - a declared line runs with GOBIN and npm's prefix inside T on both surfaces, and shows up in `dross remote clean`
         - an ungranted line sends nothing to the host, not even a probe
         - with --local, GOBIN and npm's prefix are not set, no manifest is written, a missing go is still refused by name, and pnpm
           takes packageManager's version
         - a run in flight: the lane install refuses and names it
         - a lane that needs node on a host without it is refused naming `dross remote bootstrap`; a lane whose own line provides node
           still runs that line when the repo pins no Node

Wave 7

  t-19 Prove every run uses the pin                                 [verification + risk]
       files:       internal/cmd/remote_toolchain_e2e_test.go (new)
       depends_on:  t-8, t-14, t-17, t-18
       description: Test only, over the real commands, scripts and rsync on one fake host with old stub go, node and dotnet on its login
                    PATH. It owns what no single task can see: the hand-offs. Runs on the Linux gate.
       covers:      c-1, c-3, c-6, c-7, c-9, c-10, c-11
       contract:
         - after bootstrap --apply, a `dross test` line, a lane's command, its prepare and relate lines, an attached mutation leg (tool
           call and dependency restore) and a detached leg each record the pinned version of all three runtimes, with a sync before
           each. Dropping T from writePreamble fails all; losing the granted workdir in RunTree fails the two legs
         - doctor goes from mismatch to match
         - the host's login shell still finds the old versions afterwards, and HOME is unchanged
         - a second granted workdir on the same host with other pins sees its own versions
         - a host whose own runtime matches gets no copy in T, and the run uses the host's
         - pin moved: bootstrap leaves one Go directory and the next lane records the new version
         - clean --apply, and a lane records the old version again; clean --all --apply leaves an empty workdir, nothing of it in
           .dross-cache, and the next `dross test` works

  t-20 Document pins, T and clean                                   [all three]
       files:       README.md, docs/dross.1, ARCHITECTURE.md, assets/prompts/_options.lanes.md,
                    assets/testdata/prompt_instructions.txt, internal/cmd/lane_install_docs_test.go
       depends_on:  t-17, t-18
       description: Replaces "never installs a language runtime" and "versions are unpinned" wherever they are said. Adds clean, --all,
                    the pin files and their order, and what clean cannot undo. Says to run clean before `dross remote revoke`.
       covers:      c-2, c-7, c-10
       contract:
         - a test fails while README, dross.1, ARCHITECTURE.md or the lanes prompt says dross never installs a language runtime, or
           that lane tool versions are unpinned
         - TestDocumentedFlagsResolve covers `remote clean` with apply and all; removing either flag fails it
         - README names go.mod, .nvmrc, package.json engines and global.json as pin sources and says which wins; its remote row lists
           clean
         - README and the man page say clean does not undo what a lane's install line put outside T
         - a changed prompt command without its prompt_instructions.txt update fails the prompt golden test
```

No task has a precondition. Nothing here runs against a real host.

Shared files inside a wave: t-6 and t-7 both edit `internal/remote/remote.go`, in functions that do not depend on each other. No other pair in a wave shares a file.

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 | t-3, t-5, t-9, t-12, t-15, t-19 |
| c-2 | t-1, t-5, t-12, t-15, t-20 |
| c-3 | t-1, t-6, t-12, t-14, t-15, t-19 |
| c-4 | t-2, t-4, t-12, t-13, t-15, t-18 |
| c-5 | t-5, t-9, t-15 |
| c-6 | t-3, t-9, t-13, t-18, t-19 |
| c-7 | t-6, t-10, t-13, t-16, t-18, t-19, t-20 |
| c-8 | t-7, t-8, t-10, t-11, t-15, t-16, t-17, t-18 |
| c-9 | t-6, t-9, t-12, t-13, t-15, t-19 |
| c-10 | t-11, t-17, t-19, t-20 |
| c-11 | t-1, t-3, t-5, t-6, t-9, t-12, t-14, t-19 |

11 of 11 covered.

## Disagreements

### Change what the user sees, or the task structure

1. **A runtime that is present on the host but pinned nowhere.**
   - risk: report it, install nothing, exit 0. It asks for confirmation.
   - mvp and verification: refuse it, naming the file to add.
   - Default: refuse in bootstrap, warn in doctor. That is c-2 and c-11 as written. Ordinary runs are not blocked.
   - Why it matters: a repo that bootstraps cleanly today, such as a .NET repo with no global.json, will exit 1 until it adds the file. The merged plan does not say whether tools that need such a runtime are still installed; the lenient reading (install them, since the host's runtime works) fits the criteria.

2. **`clean --all` and a run that died without an exit code.**
   - risk: refuse and name it, because its reports are the only copy.
   - verification: remove it, because c-10 protects finished runs only.
   - mvp: only a run directory with an exit code counts as uncollected.
   - Default: refuse. dross already salvages reports from dead runs, and the locked `clean_surface` says "uncollected results".
   - Why it matters: one choice can delete hours of measurement. The other makes the user collect or cancel a dead run first.

3. **Does a version mismatch fail `dross doctor`?**
   - mvp: yes, it counts as an issue.
   - risk and verification: no, it is a warning.
   - Default: warning.
   - Why it matters: `/dross-ship` requires doctor to exit 0 (`assets/prompts/ship.md`, line 11), so counting it would block shipping in repos that pass today. c-3 only asks that it is reported.

4. **How c-8 detects a run and keeps new ones out.**
   - mvp: a second lock that alongside suites hold, plus a read of `.dross-runs`.
   - verification: a held "change session" with a gate, registering suites and hold sessions.
   - risk: every script registers on fd 7, and the check and the change happen in one host script.
   - Default: risk's mechanism, with verification's separate suite task (t-8).
   - Why it matters: with a held session, a laptop that sleeps mid-install frees the gate while the install is still running. The cost of risk's version is that a process a run leaves behind (an MSBuild or compiler server, for example) blocks changes until it exits. A scheduled run dispatched by an older dross holds no registration and is not seen.

5. **`go 1.24` in go.mod, with no patch number and no toolchain line.**
   - risk: any 1.24.x satisfies it, and the newest 1.24.x is installed.
   - verification: exactly 1.24.0.
   - mvp: silent.
   - Default: risk's reading.
   - Why it matters: 1.24.0 is an unpatched release, and a host with 1.24.9 would be called a mismatch. Against it: the installed patch then depends on the day bootstrap ran, and the locked range rule names Node only.

6. **How T records what is installed.**
   - risk: the directory tree is the record, with a log for install lines only.
   - mvp and verification: a manifest.
   - Default: the manifest, written last, with unrecorded files listed as leftovers.
   - Why it matters: the manifest carries the exact spec and Go version that replanning needs, but it can disagree with the disk after a crash. Changing this rewrites t-3, t-6, t-9, t-10 and t-13.

7. **Which go.mod entries count as the repo's own tool pin.**
   - risk: any direct require, never one marked `// indirect`.
   - verification: only a require with a matching `tool` line.
   - mvp: any require.
   - Default: a direct require, or a `tool` line even when its require is indirect.
   - Why it matters: `go get -tool` marks its requires indirect, so risk's rule misses Go's standard way to pin a tool. Verification's rule misses the older `tools.go` pattern. This default is a union that no single draft proposed.

8. **Rebuilding Go tools when the Go pin changes.**
   - risk and verification: rebuild every Go tool in T.
   - mvp: silent; it compares tool versions only.
   - Default: rebuild.
   - Why it matters: staticcheck and golangci-lint refuse code newer than the Go they were built with, so a Go bump would break lint lanes.

9. **Does `dross test lane install` install runtimes too?**
   - risk: yes, the same plan as bootstrap.
   - mvp and verification: no, it points at `dross remote bootstrap`.
   - Default: no.
   - Why it matters: c-1 names bootstrap only. The cost is one more command for the user.

10. **`lts/<codename>` in .nvmrc.**
    - risk: `lts/jod` is a pin to major 22.
    - mvp: refused. verification: refuses Node aliases, naming only `lts/*` and `node`.
    - Default: refused.
    - Why it matters: a codename does name one fixed major, so refusing it turns away a valid file. Accepting it later is easy.

11. **Where Node pins are looked for.**
    - mvp: the repo root only.
    - verification: the root, then `[mutation.stryker].workdir`.
    - risk: both, refused when they contradict.
    - Default: root, then the stryker workdir.
    - Why it matters: root-only refuses a monorepo whose only package.json is in `web/`. The default ignores a contradiction between the two; risk's version would report it.

12. **Which workdirs `--all` agrees to empty, and whether local records block it.**
    - mvp: needs `.dross/project.toml`. verification: needs `.dross/`. risk: needs `.dross/project.toml` or `.dross-runs`.
    - risk also refuses when this machine records an uncollected run whose host directory is already gone.
    - Default: risk's marker test plus the HOME and `/` refusals; the extra local-record refusal is left out.
    - Why it matters: a stricter marker makes an interrupted `--all` impossible to finish. The local-record rule protects nothing, since the results are already gone.

13. **How the work is cut.**
    - mvp: 10 tasks, one for all host scripts and one for clean with `--all`, and no end-to-end task.
    - verification: 18, with runtime, tool and line installs in one task.
    - risk: 20, with those split, and shipped pins separate from repo pins.
    - Default: 20 tasks, using risk's splits and one merged end-to-end task.
    - Why it matters: `--all` is the one command that deletes a whole workdir and deserves its own review. The cost is more per-task overhead.

### Raised by one draft, and confirmed

14. **T inside the workdir is visible to tools that walk the tree.**
    - Only risk raises it. `go ./...` skips dot directories, but `gofmt -l .` does not (checked in gofmt's source: it filters file names, not directories). That is this repo's own `format_command`.
    - `runtree.go` keeps leg trees beside the workdir for this same reason.
    - Default: none; `toolchain_location` is locked, so the plan keeps it. Leg trees are not affected.
    - Why it matters: a format lane run in the shared workdir can go red on Go's own source files. If that is not acceptable, the locked decision has to be reopened before execution.

### Executor-level detail

15. **How a Target knows T's path.** risk and mvp set a field in ReadRemoteGrants; verification has In and RunTree remember the workdir they came from. Default: verification's. `FakeHost.Target` and other hand-built targets then work unchanged.
16. **How PATH is set.** mvp sources an `env` file on the host; risk and verification write fixed directories into the preamble. Default: fixed directories, so no host file is executed as shell.
17. **Sync rule.** mvp and risk protect and exclude T; verification only protects it. Default: both, because a repo that tracks the directory could otherwise overwrite the binaries.
18. **Version read.** risk and mvp add a separate inspect script; verification extends Probe. Default: Probe, because the bootstrap code deliberately asks the host once, and existing tests stub that seam.
19. **Caches used while installing.** mvp leaves them in the host user's cache directories; risk and verification use throwaway ones for built-in tools. Default: throwaway. c-6 does not name caches, so this can be relaxed if installs prove slow.
20. **T is a symbolic link.** risk removes the link; verification refuses. Default: refuse, since removing the link would report success and leave the files behind it.
21. **Platforms.** risk maps Linux only and refuses musl by name; verification adds Darwin/arm64 and catches musl by running the unpacked binary. Default: verification's.
22. **Where shipped tool versions live.** verification puts them in `internal/toolchain`; risk and mvp keep them in `lane_install.go`. Default: `lane_install.go`, beside the recipes and in the same shape as gremlinsPin.

### Settled from the code, not carried as disagreements

- New json-tagged fields need `not_paths.txt` rows, unexported structs included. risk omits the file; t-1 and t-5 list it.
- `--wait 0` on a busy host, and a host without flock, leave the suite with no hold session (`holdHostForSuite` returns nil). Registering only in the hold session would miss both, so t-8 is needed.
- `TestDocumentedFlagsResolve` is in `lane_install_docs_test.go`. risk's extra `options_docs_test.go` entry is dropped.
- `TestLaneRuntimeRefusalIsCountedRefusedNotFailed` is in `remote_bootstrap_lane_test.go`, which verification's planning task did not list. t-12 does.
- Under risk's design HoldScript registers its own run, so bootstrap would have refused itself. t-7 exempts the change's own hold.
