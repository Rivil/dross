Phase toolchain-pinning — 18 tasks across 7 waves

Lens: verification. Each criterion's test was written first; a task is the smallest change that lets that test exist.
"(new)" marks files that do not exist yet; later tasks repeat them without the mark. Tasks sharing a file are never in one wave,
except `internal/cmd/testdata/pathfence_scan/not_paths.txt` (append-only rows).

Names the contracts use:
- **T** is `<granted workdir>/.dross-toolchain`. Layout: `go/<v>`, `node/<v>`, `dotnet/<v>`, each with a `current` link; `bin` (GOBIN); `npm` (npm prefix); `staging`; `manifest`.
- **The manifest** is T's record of each runtime, each tool (exact spec, plus the Go or Node version it was installed with), and each lane install line that ran.
- **Fake host** is `internal/remotetest.FakeHost`: real bash, real rsync, ssh shim. "Publisher" is an httptest server. Tests put a stub `curl` on the fake host; none touch the network.
- `testdata/cli_surface/tests_before.txt` lists test names that must keep existing. Tests that pin the old "never installs a runtime" rule are rewritten under their old names.

Wave 1

  t-1  Read runtime pins and judge versions
       files:    internal/toolchain/pins.go (new), internal/toolchain/pins_test.go (new),
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       description: Pure reader over the repo: a pin for go, node or dotnet with its version or range and its source file, or a
                 refusal naming the file to add. `Satisfies(version)` lives here and nowhere else. go.mod goes through x/mod/modfile.
       covers:   c-2, c-3, c-11
       depends_on: -
       contract:
         - go.mod with `go 1.27.0` and `toolchain go1.27.5` gives 1.27.5 from go.mod; without a toolchain line, or with `toolchain default`, it gives 1.27.0. Reading the go line first fails this
         - `go 1.24` gives 1.24.0 (there is no go1.24 archive); `go 1.20` gives 1.20
         - .nvmrc `v24.21.0` beats engines `>=24 <25`; .nvmrc `22.1.0` with engines `>=24` is refused, and the message contains both `.nvmrc` and `package.json`
         - range table for Satisfies: `>=24 <25`, `>=22.22.0`, `^22.3.0`, `~22.3`, `22.x`, `24`, `20 || 22`, `18 - 20`; each row has the versions just inside and just outside its bounds
         - `lts/*`, `node`, `latest`, `*` and `<25` pin nothing and are refused naming the file they are in; an unparseable range is refused, never read as "any"
         - global.json `sdk.version` 9.0.100 is read with comments and a trailing comma in the file; no sdk.version, or `9.0`, is refused naming global.json. 9.0.105 does not satisfy 9.0.100
         - no go.mod, no Node file, no global.json: three refusals, each naming the file to add (go.mod; .nvmrc or package.json engines; global.json)
         - package.json is looked for at the repo root, then in `[mutation.stryker].workdir`; the pin names the path it came from
         - without the not_paths.txt rows TestEveryPathShapedFieldIsDeclared fails

  t-2  Put T on PATH and protect it
       files:    internal/remote/toolchain.go (new), internal/remote/toolchain_test.go (new), internal/remote/remote.go,
                 internal/remote/remote_test.go, internal/remote/runtree.go
       description: Target remembers its granted workdir when In or RunTree re-roots it. writePreamble adds T to PATH when T exists.
                 A second protect rule covers T, and a leg's tree is never seeded with it.
                 T's layout and the manifest's line format, with its writer and parser, are defined here, so t-6 and t-7 can't drift.
       covers:   c-1, c-6
       depends_on: -
       contract:
         - with T holding a stub go 1.27.5 and the login PATH a stub go 1.20, `go version` through Script prints 1.27.5 for the granted target, for Target.In("web") and for RunTree(id). Deriving T from Target.Workdir fails the last two
         - the same through DetachScript: the detached job's own log shows 1.27.5
         - a target whose Env carries PATH (mutation_remote_env may name it) still finds T's go first
         - GOROOT exported by the host's profile is unset, and GOTOOLCHAIN is `local`, but only while `go/current` exists; without T a script's environment is the same as before. DOTNET_ROOT is set only while `dotnet/current` exists
         - a real rsync with SyncArgs over a workdir holding T deletes a stale source file and leaves T byte-identical; removing the protect rule fails this. The same with the extra rules of LegPushRules in withRules
         - PrepareTreeScript over a workdir holding T gives a leg tree with no `.dross-toolchain` in it
         - a manifest line written by the shell and parsed in Go gives back the same values, including a quote, a newline and `$(x)`
         - a value with a quote or `$(` in Env still reaches the command as data (the existing quoting tests stay green)

  t-3  Register runs and guard toolchain changes
       files:    internal/remote/inuse.go (new), internal/remote/inuse_test.go (new), internal/remote/hold.go, internal/remote/hold_test.go
       description: A run registers by holding a lock on `.dross-runs/users/<run id>`, so it stops counting when it dies.
                 AcquireChange takes the host lock without waiting, then a gate that new runs must pass, then looks for registered
                 users and detached runs; it returns a held session or a BusyError naming the run.
       covers:   c-8
       depends_on: -
       contract:
         - (NeedFlock) with a leg holding the host lock, AcquireChange returns at once with a BusyError that names that run id
         - (NeedFlock) with the host lock FREE and a suite registered (a suite that ran alongside a leg, or without the lock), it refuses and names the `t-…` id. Checking the host lock alone fails this
         - with a detached run whose state is `scheduled` and which holds no lock yet, it refuses and names the `r-…` id; the same run dead or rebooted does not block
         - (NeedFlock) a suite that starts while a change session is open waits at the gate and runs after Release; when the wait expires it fails with a message, and its command is never started
         - a registered run killed with SIGKILL no longer blocks, with no cleanup step
         - HoldScript registers its run too, in both the Held and the Alongside outcome, and does not create a workdir that is not there
         - a host without flock is refused, naming flock: nothing can show there that no run is in flight
         - a session that ends early (ssh cut) releases the gate

Wave 2

  t-4  Choose exact versions for built-in tools
       files:    internal/toolchain/tools.go (new), internal/toolchain/tools_test.go (new), cmd/pincheck/main.go,
                 cmd/pincheck/coverage_test.go
       description: Spec for staticcheck, golangci-lint, gotestsum, pnpm and markdownlint: the repo's own exact pin, otherwise a const
                 dross ships. gremlinsPin stays where it is. The shipped consts join the weekly pin check.
       covers:   c-4
       depends_on: t-1
       contract:
         - go.mod with `tool honnef.co/go/tools/cmd/staticcheck` and a require of v0.6.0 gives `…/staticcheck@v0.6.0` from go.mod; a require without the tool line gives the shipped version
         - a go.mod tool line for golangci-lint's /v2 path keeps that path; the v1 path with a v2 version is not a module
         - packageManager `pnpm@9.1.0+sha512.abc` gives `pnpm@9.1.0` from package.json; `yarn@4.0.0` gives the shipped pnpm
         - devDependencies `"markdownlint-cli": "0.41.0"` is a pin; `"^0.41.0"` is not, and the shipped version is used and reported as dross's own
         - a sweep over every tool in the table: each spec ends in an exact version; an entry with `@latest`, no version, or a range fails it
         - removing one shipped const from cmd/pincheck's list fails its coverage test

  t-5  Look up releases and publisher checksums
       files:    internal/toolchain/release.go (new), internal/toolchain/release_test.go (new),
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       description: Turns a pin and a platform into version, file name, URL and checksum, from go.dev's download list, nodejs.org's
                 index and SHASUMS256.txt, and .NET's release metadata. An interface, so internal/cmd never imports net/http.
       covers:   c-2, c-5, c-11
       depends_on: t-1
       contract:
         - Node index holding 22.21.0, 22.22.0, 22.23.1, 24.21.0, 25.0.0: `>=22.22.0` gives 22.23.1 and `>=24 <25` gives 24.21.0. Taking the newest match gives 25.0.0 for the first and fails
         - `>=22.99.0` against the same index gives 24.21.0: the lowest major that has a release in the range
         - an exact pin never reads the index: a server that fails the test on that request stays quiet
         - an exact version the publisher does not list is an error naming version and source file; no other version is offered
         - a file missing from SHASUMS256.txt, an empty hash, a hash of the wrong length: an error naming the file, never a release without a checksum
         - .NET 9.0.100 for linux-x64 returns the SDK tar.gz with its sha512, not the runtime's and not the .zip
         - uname pairs Linux/x86_64, Linux/aarch64 and Darwin/arm64 map to each publisher's own names; any other pair is refused by name
         - a 500, a timeout, malformed JSON and a redirect to http:// are errors; none falls back to another version

  t-6  Report host versions in the probe
       files:    internal/remote/toolchain_status.go (new), internal/remote/toolchain_status_test.go (new),
                 internal/remote/remote.go, internal/remote/remote_test.go
       description: Probe also returns, for each runtime asked about, the host's own version and T's version, plus the platform and
                 T's manifest. It is the seam doctor, bootstrap and runs already share, so they get one answer.
       covers:   c-3, c-7, c-9
       depends_on: t-2
       contract:
         - host go 1.20 on the login PATH and T go 1.27.5: both come back, each marked as the host's or dross's. Asking only with T on PATH loses the first
         - go is asked with GOTOOLCHAIN=local: a stub go that prints 1.27.5 unless GOTOOLCHAIN is local, then 1.20, is reported as 1.20. Real Go switches this way inside a workdir with a go.mod
         - dotnet is asked with --list-sdks and all SDKs come back; a stub whose `--version` fails, as it does under an unsatisfied global.json, changes nothing
         - a runtime that prints no version is "present, version unreadable", which is neither missing nor a match
         - a manifest cut off in its last line keeps the whole lines; a banner printed by the host's profile is ignored
         - control characters and a 10,000-character version from the host reach no error and no Readiness field (TestNoSpawnOutputEscapes stays green)
         - a probe that asks for no runtime makes the same ssh calls as today; a transport failure is still ErrTransport and never "missing"

  t-7  Install into T, all or nothing
       files:    internal/remote/toolchain_install.go (new), internal/remote/toolchain_install_test.go (new)
       description: Scripts run on the host. Runtime: download to staging, check the checksum, unpack, ask the binary its version,
                 rename into place, switch `current`, write the manifest, remove the replaced version. Tool and lane line: run with
                 GOBIN and npm's prefix inside T, and record. Needs curl, tar and a sha tool there.
       covers:   c-5, c-6, c-7, c-9
       depends_on: t-2
       contract:
         - wrong checksum: non-zero, the message names the archive, and T is byte-identical to before (staging empty, `current` unmoved, manifest unchanged). Unpacking before checking fails this
         - killed after the download, after the unpack and before the link switch (three cut points): the next install starts clean and ends right, and until then `current` still runs the old version
         - an unpacked binary that does not start, or prints another version (a glibc build on musl), is refused before `current` moves
         - 1.27.5 to 1.27.6: only `go/1.27.6` is left and the manifest has one go row; if 1.27.6 fails, 1.27.5 is still there and runs
         - HOME snapshot (`go/bin`, `.npm-global`, `.npmrc`, `.bashrc`, `.profile`, `.dotnet`) and the login PATH are identical before and after installing each runtime, a Go tool and an npm tool. For built-in tools the Go module cache and npm cache are also in staging and gone afterwards
         - a lane line `go install x` lands in T/bin and `npm install -g x` in T/npm; the line is recorded before it runs, so one that fails halfway is still listed
         - a lane line with a newline, a quote and `$(x)` comes back from the manifest as the same text, and the manifest runs nothing when read
         - no curl, or no sha256sum and no shasum: refused naming the tool, nothing written
         - the read-only files of a Go module cache do not stop staging or an old version from being removed

  t-8  Register suites for their whole length
       files:    internal/cmd/test.go, internal/cmd/test_wait_test.go, internal/cmd/test_remote_test.go
       description: holdHostForSuite hands its run id back; every remote line of the suite (prepare, relate, command) registers under it.
       covers:   c-8
       depends_on: t-3
       contract:
         - with --wait 0 on a busy host, every spawned remote line carries the suite's run id registration; so do a lane's prepare and relate lines
         - without flock on the host the suite still runs, with the same single warning as today
         - the exit code of a red suite, a selector miss and a transport failure is what it was before the registration
         - `dross test --local` and an ungranted repo register nothing

Wave 3

  t-9  Plan runtimes and pinned tools
       files:    internal/cmd/remote_toolchain.go (new), internal/cmd/remote_toolchain_test.go (new),
                 internal/cmd/remote_bootstrap.go, internal/cmd/remote_bootstrap_test.go, internal/cmd/hermetic_env_test.go
       description: One pure verdict per runtime (match, install, replace, refused) from the pin and the probe. bootstrapStep gains
                 version, source file, version found and what it replaces. A release-lookup seam that TestMain points at a stub
                 which never dials.
       covers:   c-1, c-2, c-3, c-4, c-9, c-11
       depends_on: t-1, t-4, t-5, t-6
       contract:
         - verdict table over go, node and dotnet, with the host's own version {none, matching, other, unreadable} and T's {none, matching, other}, twelve rows each. "Other" and "unreadable" with nothing matching in T are never Present
         - host matches the pin and T holds an old version: the plan removes T's copy. Without that, T's stale go is found first on PATH and shadows the right one
         - T holds Node 24.20.0, the pin is `>=24 <25` and 24.21.0 is out: nothing is planned
         - gremlins missing with no go on the host: a go step precedes the gremlins step, and gremlins is not refused (rewrites TestPlanRefusesMissingRuntime under its name)
         - go needed and no go.mod: one refusal naming go.mod, and no step carries a version
         - `npx`, `npm` and `node` in three lanes give one node step; `dotnet` with no global.json is refused naming global.json
         - a tool whose manifest spec differs from the wanted one is replaced; a Go tool is planned again when T's Go changes (a staticcheck built with 1.27.5 refuses a go 1.27.6 module)
         - a tool on the host's own PATH and not in the manifest is Present and never replaced
         - the release list can't be reached: that step is refused with the reason, and the other steps are still planned

  t-10 Script the removal of T
       files:    internal/remote/toolchain_clean.go (new), internal/remote/toolchain_clean_test.go (new)
       description: Lists T from its manifest, and removes T whole.
       covers:   c-7
       depends_on: t-6, t-7
       contract:
         - after removal T is gone, and a stub staticcheck in the host's own ~/go/bin, a system go, the synced sources and .dross-runs are byte-identical
         - removal cut off halfway: the manifest is still there, so the next listing names everything and the next removal finishes
         - something in T that is not in the manifest (a crashed install) is listed as leftover and removed too
         - T being a symbolic link to another directory is refused, and the target directory keeps its files
         - no T: the listing is empty and removal succeeds

  t-11 Script the removal of the whole workdir
       files:    internal/remote/workdir_clean.go (new), internal/remote/workdir_clean_test.go (new)
       description: Lists and removes what is in the granted workdir, its run trees beside it and the build scratch. Refuses while a
                 finished run is uncollected. Takes the ids of runs this machine has written off.
       covers:   c-10
       depends_on: t-2, t-7
       contract:
         - a run directory with an exit code whose id is not written off: refused naming the id, and nothing is removed; the same id written off: it goes
         - an uncollected run dispatched from another laptop (no local record) blocks as well: the host's files decide
         - after removal the workdir is an empty directory, and RunsRoot(t) and the scratch directory are gone; a neighbour `.dross-cache/<other>` and a neighbour `<other>.runs` are untouched
         - a workdir that is `/`, the login user's HOME or a parent of it, or that has no `.dross/` in it, is refused before anything is removed. A bare `rm -rf` of the contents fails this
         - the listing names every top-level entry, so a file somebody else put there is seen before --apply
         - T is removed last, and its manifest last of all

Wave 4

  t-12 Apply the plan under the guard
       files:    internal/cmd/remote_bootstrap_cmd.go, internal/cmd/remote_bootstrap_cmd_test.go,
                 internal/cmd/remote_bootstrap_apply_test.go (new), internal/cmd/remote_bootstrap_pool_test.go
       description: The report prints version, source file and found-versus-pinned. --apply opens one change session per host, runs
                 runtimes first and then tools through t-7's scripts, and releases it. Help text rewritten.
       covers:   c-1, c-2, c-3, c-4, c-5, c-8, c-9
       depends_on: t-3, t-7, t-9
       contract:
         - fake host with go 1.20 and a go.mod pinning 1.27.5: the dry run prints 1.20, 1.27.5 and go.mod on one line, never "already installed", and the host's disk is unchanged
         - then --apply, then --apply again: the second makes no download, runs no install and exits 0; the stub curl's call count proves it
         - pin moved to 1.27.6, --apply: 1.27.6 runs, 1.27.5 is gone, and Go-built tools were installed again
         - a publisher checksum that does not match: exit 1, the archive named, and the next dry run plans the same install again
         - a failed go install skips gremlins, saying it needed go; the node step still runs
         - (NeedFlock) a run in flight: exit 1 naming the run, with no download started; in a pool the other hosts are still done
         - a dry run takes no lock and works while a leg is running
         - every line that installs a tool shows an exact version and whether the repo or dross chose it

  t-13 Show version mismatches in doctor
       files:    internal/cmd/doctor.go, internal/cmd/doctor_remote_test.go, internal/cmd/doctor_lane_toolchain_test.go
       description: Doctor asks for the runtimes behind its tools (bootstrapProbeSet) and prints t-9's verdict.
       covers:   c-3, c-11
       depends_on: t-9
       contract:
         - host go 1.20, pin 1.27.5, adapters = gremlins, gremlins present: doctor prints both versions, go.mod and `dross remote bootstrap`. Today's probe set never asks about go, so this fails without the wider set
         - the same for node against .nvmrc and for dotnet against global.json
         - T holds the pinned version over an old host go: no mismatch line
         - over t-9's verdict table, doctor and the bootstrap dry run say mismatch on exactly the same rows
         - a mismatch is a warning and leaves doctor's exit code alone; a missing adapter tool still counts as an issue
         - an unpinned runtime prints the file to add, and doctor makes no request to a publisher

Wave 5

  t-14 Install lane tools through T
       files:    internal/cmd/lane_install.go, internal/cmd/test_lane_install.go, internal/cmd/lane_install_test.go,
                 internal/cmd/test_lane_install_test.go, internal/cmd/remote_bootstrap_lane_test.go
       description: Recipes take their spec from t-4. On the granted host, recipes and declared lines go through t-7's scripts and
                 the guard, from both `dross test lane install` and bootstrap. A missing runtime points at bootstrap.
       covers:   c-4, c-6, c-7, c-8
       depends_on: t-4, t-12
       contract:
         - every installable row of laneInstallRecipes resolves to an exact version; putting `@latest` back in one fails, naming the row
         - `dross test lane install lint --apply` on the fake host puts staticcheck in T/bin and leaves the host user's ~/go/bin as it was; the same tool through bootstrap leaves an identical manifest
         - a declared line runs with GOBIN and npm's prefix inside T on both surfaces, and its lane and line are in the manifest afterwards
         - an ungranted line reaches neither the host nor the manifest
         - with --local, GOBIN and npm's prefix are not set, and the versions are still exact
         - (NeedFlock) a run in flight: the lane install refuses and names it
         - a lane that needs node on a host without it: refused naming `dross remote bootstrap`; a lane whose own line provides node still runs that line when the repo pins no Node

  t-15 Add `dross remote clean`
       files:    internal/cmd/remote_clean.go (new), internal/cmd/remote_clean_test.go (new), internal/cmd/remote_grant.go,
                 cmd/dross/testdata/cli_tree.txt
       description: Covers every granted host, as bootstrap does. A dry run lists; --apply removes T inside a change session and then
                 prints each lane install line that ran.
       covers:   c-7, c-8
       depends_on: t-3, t-10, t-12
       contract:
         - bootstrap --apply, then clean: it lists each runtime and tool with its version, and a snapshot of the host's disk is unchanged
         - clean --apply, then a bootstrap dry run: the same steps are planned as before the first install
         - a host with its own gremlins beside dross's staticcheck: only staticcheck is listed and removed, and gremlins still runs
         - --apply prints lane name, line and "by hand" for each recorded line, read before T goes; a line that failed is among them; with none recorded, nothing is said about it
         - (NeedFlock) with a leg, an alongside suite or a scheduled run in flight, --apply exits 1 naming it and T is unchanged; the dry run still lists
         - one unreachable host in the pool: the others are cleaned, that host is named, exit 1; no grant: the error names `dross remote grant`
         - the cli_tree.txt golden moves for `dross remote clean` and `dross mutation remote clean` in this commit

Wave 6

  t-16 Add `clean --all`
       files:    internal/cmd/remote_clean.go, internal/cmd/remote_clean_test.go, cmd/dross/testdata/cli_tree.txt
       description: --all adds t-11's listing and removal, and passes the ids SweepableLeftovers has written off for that host and workdir.
       covers:   c-8, c-10
       depends_on: t-11, t-15
       contract:
         - `clean --all` alone changes nothing on the host's disk and lists T, the repo copy and the run directories
         - a finished, uncollected run: `--all --apply` exits 1 naming the run and `dross verify results`, and T is still there as well; plain `--apply` on the same host works
         - after collecting, `--all --apply` succeeds, the workdir is empty, and `dross test` afterwards syncs and runs
         - a written-off id for another host or workdir does not unblock this one
         - once the host's directories are gone, their leftover notes are gone from local.toml; if the removal failed they stay
         - a scheduled detached run blocks with its own id, not as "uncollected"

  t-17 Prove every run uses the pin
       files:    internal/cmd/remote_toolchain_e2e_test.go (new)
       description: Test only. One fake host with old stub go, node and dotnet on its login PATH; bootstrap --apply from a stub
                 publisher; then each kind of run writes the version it sees.
       covers:   c-1, c-3, c-6, c-11
       depends_on: t-12, t-13, t-14
       contract:
         - `dross test`, a lane's command, its prepare and relate lines, an attached mutation leg (tool call and dependency restore), and a detached leg each record the pinned version for all three runtimes; dropping T from writePreamble fails all of them, and losing the granted workdir in RunTree fails the two legs
         - each run comes after a sync, so an unprotected T fails here too
         - the login shell of the same host still finds the old versions afterwards, and HOME is unchanged
         - a second granted workdir on the same host with other pins sees its own versions
         - a host whose own runtime matches gets no copy in T, and the run uses the host's

Wave 7

  t-18 Document pins, T and clean
       files:    README.md, docs/dross.1, ARCHITECTURE.md, assets/prompts/_options.lanes.md, internal/cmd/lane_install_docs_test.go
       description: Replaces "never installs a language runtime" wherever it is said; adds clean, --all, the pin sources and the
                 by-hand rule. Says to run clean before `dross remote revoke`.
       covers:   c-2, c-7, c-10
       depends_on: t-14, t-16
       contract:
         - a test fails while README.md, docs/dross.1, ARCHITECTURE.md or the lanes prompt says that dross does not install a language runtime, or that lane tool versions are unpinned
         - TestDocumentedFlagsResolve covers `remote clean` with --apply and --all; removing either flag fails it
         - README's `dross remote {…}` row lists clean; README names go.mod, .nvmrc, package.json engines and global.json as pin sources and says which one wins
         - README and the man page say that clean does not undo what a lane's install line put outside T
         - assets/testdata/prompt_instructions.txt stays green: the prompt keeps every command it names

No task has a precondition: nothing here runs against the real host, and every host in the tests is the fake one.

## Coverage

- c-1: t-2, t-9, t-12, t-17
- c-2: t-1, t-5, t-9, t-12, t-18
- c-3: t-1, t-6, t-9, t-12, t-13, t-17
- c-4: t-4, t-9, t-12, t-14
- c-5: t-5, t-7, t-12
- c-6: t-2, t-7, t-14, t-17
- c-7: t-6, t-7, t-10, t-14, t-15, t-18
- c-8: t-3, t-8, t-12, t-14, t-15, t-16
- c-9: t-6, t-7, t-9, t-12
- c-10: t-11, t-16, t-18
- c-11: t-1, t-5, t-9, t-13, t-17

11 of 11 covered.

## Judgment calls

- **T's path on Target:** Target remembers its granted workdir. Rejected: a field set by ReadRemoteGrants, because the many places that build a Target by hand would lose it silently.
- **PATH:** fixed directories with a `current` link. Rejected: versioned paths sent from the laptop, because a run would then have to resolve pins first.
- **In flight (c-8):** host lock, plus registered suites, plus scheduled runs. Rejected: the host lock alone, because `dross test` runs without it after its wait and an --at run holds nothing until it starts.
- **New runs during a change:** they wait at a gate. Rejected: a check just before the change, because a suite may start right after it.
- **No flock on the host:** --apply refuses. Rejected: installing anyway, because c-8 could not be kept there.
- **Go version check:** GOTOOLCHAIN=local, both when probing and while T's go is active. Rejected: Go's default, which hides a mismatch and downloads into the user's module cache. The cost: a pin bumped without a new bootstrap fails loudly instead of downloading.
- **Who downloads:** the host, against a checksum the laptop read from the publisher. Rejected: downloading on the laptop and pushing, which sends hundreds of MB over the user's uplink. The cost: the host needs curl and tar.
- **Version answers:** they ride the existing Probe. Rejected: a second seam, which could disagree with the first and would dial from every existing test that stubs only the probe.
- **.NET match:** the exact SDK version only. Rejected: honouring rollForward, because c-3 asks for "other than the pin" to be a mismatch.
- **Node aliases (`lts/*`, `node`):** refused as unpinned. Rejected: resolving them, which is 'latest' under another name.
- **Tool pins given as a range:** dross's shipped version, and the report says so. Rejected: resolving the range, because only node_range is a locked range rule.
- **Tools already on the host's own PATH:** left alone, with no version check. c-3 covers runtimes, and c-4 covers what dross installs.
- **Doctor's mismatch:** a warning. Rejected: an issue, because /dross-ship gates on doctor's exit code and repos that pass today would stop passing.
- **`clean --all` safety:** refuses HOME, its parents and a workdir without `.dross/`. The workdir path is free text in the grant, and this is the one command that empties it.
- **Runs that died without an exit code:** `--all` removes them. Rejected: blocking on them, because c-10 protects finished results and a dead run has none to collect.
- **`@latest` in the doctor and gremlins hints (internal/mutationcfg/mutationcfg.go, internal/mutation/gremlins.go) and in the stack profiles:** left. They are advice for the user's own machine, not recipes dross runs. The judge may prefer to pin them in t-4.
- **End-to-end proof (t-17) as its own task:** rejected folding it into t-12, because it needs lanes and doctor finished, and it is the only test that fails when one kind of run is forgotten.
