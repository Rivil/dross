# toolchain-pinning: risk-lens draft

The plan is cut by what can go wrong. Each risk has one owner.

| Risk | Owner |
|---|---|
| Two pin files disagree, or a floating pin (`lts/*`, `*`) is read as a version | t-1 |
| A range in go.mod / package.json is taken for an exact tool pin | t-2 |
| A built-in recipe still resolves `latest` | t-3 |
| The sync deletes or overwrites the toolchain, or a repo ships its own; a leg copies GBs of it into its tree | t-4 |
| Upstream is down, or lists no build or checksum for the host's platform | t-5 |
| A run in a leg tree or subdirectory misses the toolchain; the host's GOROOT or GOTOOLCHAIN overrides it | t-6 |
| The toolchain changes under a run: scheduled, running alongside, or started mid-install | t-7 |
| A shim, or Go's own auto-switch, hides the host's real version | t-8 |
| Bad checksum, cut download or lost connection leaves something usable behind | t-9 |
| Clean follows a link, or removes what dross did not install | t-10 |
| `--all` destroys uncollected results, or a home directory granted as the workdir | t-11 |
| An old dross copy shadows a host version that now matches; a mismatch reads as "installed" | t-12 |
| An install line dies after its side effect and leaves no trace; a tool built with the old Go stays | t-13 |

**Layout, fixed by t-4 and used by all.** `<granted workdir>/.dross-toolchain/`:
- `<name>/<version>/`: one directory per runtime or tool. It arrives by a single rename, so existing means complete. There is no separate manifest to drift.
- `bin/`: links to the active executables. The only entry built-in installs put on a run's PATH.
- `lines/`: GOBIN (`lines/bin`) and npm prefix for declared install lines. `lines.log` records each line before it runs.
- `.staging/`: wiped at the start of every install. Never on PATH.
- `.gitignore` holding `*`, so git on the host does not report the directory.

**How in-flight works (c-8).** Two checks:
1. `--apply` takes the host lock with zero wait. A busy lock names its holder.
2. That lock misses a suite running alongside a holder and a run still sleeping on `--at`. So every run also holds a lock on `.dross-runs/.use/<run id>`, on fd 7, for as long as any of its processes live. The script that changes the toolchain checks those locks and makes the change under one exclusive lock.

```
Phase toolchain-pinning — 20 tasks across 8 waves

Wave 1
  t-1  Read runtime pins, refuse contradictions
       files:       internal/toolchain/pins.go (new), internal/toolchain/pins_test.go (new),
                    internal/toolchain/noderange.go (new), internal/toolchain/noderange_test.go (new)
       description: Pure readers for go.mod, .nvmrc, package.json engines and global.json (JSON with comments). Each gives a
                    constraint, the file it came from and Satisfies(version), offline. Node files are read at the repo root and
                    in [mutation.stryker].workdir, the latter through pathfence.Contain.
       depends_on:  none
       covers:      c-2, c-11
       contract:    - go.mod with `go 1.27.0` and `toolchain go1.27.5` pins 1.27.5; without the toolchain line, 1.27.0;
                      `toolchain default` falls back to the go line; `go 1.24` accepts any 1.24.x and not 1.25.0
                    - .nvmrc `22` with engines `>=24 <25` is refused, naming both files; .nvmrc `24` with engines `>=24.5`
                      accepts 24.6.0 and not 24.4.0
                    - `lts/*`, `node`, `latest`, `*` and `<25` (no lower bound) are refused as unpinned; `lts/jod` keeps its codename
                    - range table: `>=24 <25`, `>=22.22.0`, `^22.1 || >=24`, `22.x`, `~22.3`, `22 - 24` each give the right
                      lowest major and the right Satisfies answers at both bounds; an unparseable range is an error, never "any"
                    - global.json with comments and a trailing comma is read; one holding only msbuild-sdks is refused, naming
                      global.json; no file at all is refused naming go.mod, .nvmrc or global.json as the file to add
                    - root and stryker workdir engines with no common version are refused, naming both paths

  t-2  Read the repo's own tool pins
       files:       internal/toolchain/toolpins.go (new), internal/toolchain/toolpins_test.go (new)
       description: The exact version a repo declares for staticcheck, golangci-lint, gotestsum and gremlins (go.mod require), pnpm
                    (package.json packageManager) and markdownlint-cli (devDependencies). Returns the version, file and
                    install spec, or "no pin".
       depends_on:  none
       covers:      c-4
       contract:    - a require of honnef.co/go/tools v0.6.1 gives staticcheck@v0.6.1 and names go.mod; an `// indirect` one gives no pin
                    - a require of github.com/golangci/golangci-lint/v2 gives the /v2/cmd/golangci-lint path, not the v1 path at a v2 version
                    - packageManager `pnpm@9.1.0+sha512.abc` gives 9.1.0; `yarn@4.1.0` gives no pnpm pin
                    - devDependencies `^0.41.0` is no pin and `0.41.0` is; a version with a space, quote or leading dash is an error
                    - a go.mod or package.json that does not parse is an error naming the file, never "no pin"

  t-3  Ship an exact version per recipe
       files:       internal/cmd/lane_install.go, internal/cmd/lane_install_test.go, cmd/pincheck/main.go,
                    cmd/pincheck/coverage_test.go
       description: The five laneInstallRecipes rows take package-level pin consts in the gremlinsPin shape. Each const joins
                    sourcePins so the weekly check covers it. Versions are looked up when the task runs, not taken from this plan.
       depends_on:  none
       covers:      c-4
       contract:    - a walk of laneInstallRecipes and bootstrapRecipes fails on any installable argv whose package lacks an exact
                      @version, so an `@latest` or a bare `pnpm` row added later is red
                    - a pin const missing from sourcePins fails TestEveryPinSiteIsChecked
                    - `dross test lane install --local` runs the pinned argv on this machine (localInstallFn stub)

  t-4  Shield the toolchain directory from sync
       files:       internal/remote/toolchaindir.go (new), internal/remote/toolchaindir_test.go (new), internal/remote/remote.go,
                    internal/remote/runtree.go, internal/remote/remote_test.go
       description: Names the directory and its layout. SyncArgs both protects it (keeps --delete off) and excludes it (sends
                    nothing into it). notSeeded leaves it out of leg trees. Tests use remotetest.FakeHost and real rsync.
       depends_on:  none
       covers:      c-1, c-6
       contract:    - after a sync with --delete, .dross-toolchain on the host is byte-identical; dropping the protect rule fails this
                      for a push that uses LegPushRules
                    - a repo that TRACKS .dross-toolchain/bin/go does not overwrite the host's; dropping the exclude rule fails this
                    - PrepareTreeScript over a workdir with a toolchain leaves none in the leg's tree or in seed/
                    - the rules are anchored: web/.dross-toolchain in the repo is synced like any other directory

Wave 2
  t-5  Resolve a release and its checksum
       files:       internal/toolchain/release.go (new), internal/toolchain/release_test.go (new)
       description: From this machine, turns a constraint and the host's platform into an exact version, https URL and checksum:
                    go.dev/dl JSON, Node index.json and SHASUMS256.txt, .NET releases.json. Base URLs are injectable.
                    Tests use httptest only.
       depends_on:  t-1
       covers:      c-1, c-2, c-5, c-11
       contract:    - `>=22.22.0` resolves to the newest 22.x while 24.x is listed; `^22.1 || >=24` to the newest 22.x;
                      `lts/jod` to the newest 22.x; .nvmrc `24` with engines `<24.10` to the newest 24.x below 24.10
                    - a version upstream does not list is an error naming the version and the pin's file, with no nearest match
                    - 500, timeout, truncated JSON and a missing checksum line are each errors; no Release is returned without a
                      checksum of the right length for its algorithm (sha256, or sha512 for .NET)
                    - linux x86_64 and aarch64 map to each publisher's names; an unknown arch, and Node on musl, are refused by name
                    - a URL or file name from upstream that is not https or holds a shell metacharacter is refused

  t-6  Put the toolchain on every run's PATH
       files:       internal/remote/remote.go, internal/remote/toolchaindir.go, internal/remote/toolchaindir_test.go,
                    internal/localstore/store.go, internal/localstore/store_test.go
       description: Target gains Granted, the granted workdir. ReadRemoteGrants sets it; In and RunTree carry it unchanged.
                    writePreamble, after the env exports, prepends <granted>/.dross-toolchain/bin and lines/bin. When dross's go is
                    active it also sets GOTOOLCHAIN=local and unsets GOROOT; when its dotnet is, it sets DOTNET_ROOT.
       depends_on:  t-4
       covers:      c-1, c-6, c-11
       contract:    - a tool in .dross-toolchain/bin is the one that runs through Script, ScriptAll and a DetachScript job, for the
                      granted target, for In("web"), and for RunTree; deriving the path from Workdir fails the last two
                    - with the host exporting GOROOT, and with PATH and GOTOOLCHAIN in Target.Env, dross's go still runs and
                      sees none of them; writing the PATH line before the exports fails this
                    - with no toolchain directory the host's own go runs, and GOROOT and GOTOOLCHAIN reach it untouched
                    - a target with no Granted (one rebuilt from a run record) renders the script byte for byte as today
                    - a Granted that is not a clean absolute path is refused by Validate
                    - both the scalar grant and every remote_pool entry come back with Granted equal to their own workdir

Wave 3
  t-7  Register each run, exclude toolchain changes
       files:       internal/remote/toolchainuse.go (new), internal/remote/toolchainuse_test.go (new), internal/remote/remote.go,
                    internal/remote/hold.go, internal/cmd/test.go, internal/cmd/test_remote_test.go
       description: A script with a lock holder and Granted locks .dross-runs/.use/<run id> on fd 7, which its children inherit.
                    HoldScript does the same, so a suite stays registered between lanes. test.go stamps the suite's holder on the
                    target its lines use. ExclusiveScript(body) runs body only when no run is registered, under a lock that new
                    registrations wait for.
       depends_on:  t-6
       covers:      c-8
       contract:    (exclusion cases call NeedFlock, so they run on the Linux gate)
                    - ExclusiveScript refuses and names the run, body not run, for each of: a detached job still in its --at sleep; a
                      suite alongside after the host lock is freed; a suite between two lanes; a job whose shell died but whose
                      child lives
                    - a run that starts while the body runs waits, then sees the finished toolchain; two bodies never overlap
                    - a .use file nobody has locked is removed and refuses nothing
                    - DetachScript's ssh still returns at once with fd 7 inherited, and fds 8 and 9 keep their meaning
                    - a lock file removed while a run waits for it is noticed (-ef) and the registration retried
                    - no flock on the host: a suite still runs; ExclusiveScript refuses, naming flock, and runs nothing

  t-8  Inspect a host's toolchain in one trip
       files:       internal/remote/toolchainstate.go (new), internal/remote/toolchainstate_test.go (new)
       description: One read-only script and its parser. Reports platform and libc; for go, node and dotnet the version a run gets
                    and the host's own version with dross's PATH left out; what is installed under .dross-toolchain; the
                    recorded install lines. Never registers a run.
       depends_on:  t-6
       covers:      c-3, c-7, c-11
       contract:    - host go 1.24 in a workdir whose go.mod says toolchain go1.27.5 reports 1.24; without GOTOOLCHAIN=local the
                      probe reports what Go switched to, or downloads it
                    - a node shim that answers by directory is asked from the workdir; a workdir not there yet is asked from /
                    - dotnet reports every SDK in --list-sdks, not only the first
                    - present but failing `--version` is "version unreadable", distinct from absent and never a match
                    - a login banner, and a recorded line with newlines, quotes or escape codes, parse; no control character
                      survives into what callers print
                    - output cut before its end line is an error, never "nothing installed"
                    - the host's files are identical before and after

Wave 4
  t-9  Install a runtime whole or not at all
       files:       internal/remote/toolchaininstall.go (new), internal/remote/toolchaininstall_test.go (new)
       description: ExclusiveScript body: wipe .staging, download with curl (https only, -q, stdin from /dev/null), check the sum,
                    unpack, run the new binary's version, rename into <name>/<version>, relink bin/, then remove the replaced
                    version. A second script only retires a runtime, for a pin the host now meets itself. Tests stub curl.
       depends_on:  t-7
       covers:      c-1, c-5, c-6, c-9, c-11
       contract:    - a wrong checksum exits non-zero, names the downloaded file and never unpacks it: no <name>/<version>, no bin
                      link, empty .staging, and the version active before still runs
                    - the script killed after download, mid-unpack, after the rename and after the relink: each time bin/ is the old
                      version, the new version or empty, never a broken link, and the next install completes
                    - a right checksum whose binary reports another version is refused and leaves nothing
                    - 1.27.4 to 1.27.5 leaves only 1.27.5; a failed install of 1.27.5 leaves 1.27.4 working
                    - no curl, tar or sha tool on the host is refused by that tool's name before anything is written
                    - $HOME (shell profiles, go/bin, npm prefix) is byte-identical before and after

  t-10 Remove only what dross installed
       files:       internal/remote/toolchainclean.go (new), internal/remote/toolchainclean_test.go (new)
       description: ExclusiveScript body that removes .dross-toolchain and reports what stayed. Uses removeFunc, since Go's module
                    cache is read-only.
       depends_on:  t-7
       covers:      c-7, c-8
       contract:    - with staticcheck in both ~/go/bin and .dross-toolchain, only dross's goes
                    - .dross-toolchain being a link to another directory removes the link and nothing behind it
                    - read-only directories under lines/ are removed; one that cannot be exits non-zero and is named
                    - with a registered run nothing is removed and the run is named; with nothing installed it exits 0

  t-11 Wipe the workdir, but never lose results
       files:       internal/remote/workdirclean.go (new), internal/remote/workdirclean_test.go (new)
       description: ExclusiveScript body for --all. Empties the granted workdir but keeps the directory, then removes this workdir's
                    leg trees, seed, deps and scratch cache beside it. Checks for uncollected runs on the host in the same
                    script, since another machine may have dispatched them. Takes written-off run ids as SweepScript does.
       depends_on:  t-7
       covers:      c-8, c-10
       contract:    - a detached run directory with an exit file and no written-off id refuses, names the run and removes nothing;
                      the same id written off does not refuse
                    - a dead run whose reports were never collected also refuses, naming it
                    - refused before any rm: workdir /, the login user's home or a parent of it, and a non-empty directory with
                      neither .dross/project.toml nor .dross-runs in it
                    - afterwards the workdir exists and is empty, another workdir's directories in the shared .dross-cache are
                      untouched, and .dross-cache goes only when empty
                    - cut off half-way, a second run finishes the job; run state is removed last

  t-12 Plan versions, mismatches and refusals
       files:       internal/cmd/remote_bootstrap.go, internal/cmd/remote_bootstrap_test.go,
                    internal/cmd/remote_bootstrap_lane_test.go, internal/cmd/remote_bootstrap_cmd.go,
                    internal/cmd/toolchain_host.go (new), internal/cmd/hermetic_env_test.go
       description: toolchain_host.go holds the seams (inspect, resolve, host lock) and one comparison of pin against host, shared with
                    doctor and lane install. Runtimes get steps of their own ahead of the tools that need them. Tool steps take
                    the repo's pin, else the shipped one. The dry run prints it all; --apply on a runtime step errors until t-16.
       depends_on:  t-1, t-2, t-3, t-5, t-8
       covers:      c-2, c-3, c-4, c-9, c-11
       contract:    - host go 1.24.1 against pin 1.27.5 prints both versions and go.mod, and never "already installed"; version
                      unreadable is reported as that
                    - gremlins on a host with no go plans go first and then gremlins; with no go.mod both are refused, naming go.mod
                    - npx, npm and pnpm all lead to ONE Node step; .nvmrc against engines refuses it, naming both
                    - a host that satisfies the pin plans nothing and makes no upstream call; an installed 24.1.0 under
                      `>=24 <25` is kept when 24.9.0 is out
                    - pin moved to the version the host already has: the plan retires dross's copy and downloads nothing
                    - a Go pin change replans every Go tool dross installed, since staticcheck built with the old Go rejects newer
                      code; an unchanged pin replans none
                    - upstream unreachable fails that step and the exit code; no step falls back to another version
                    - an ungranted declared line is still refused; TestMain fails a test that reaches the real resolver

Wave 5
  t-13 Install tools and lines inside the directory
       files:       internal/remote/toolchaintools.go (new), internal/remote/toolchaintools_test.go (new)
       description: Built on t-9's staging, rename and relink. A Go tool gets its own GOBIN and throwaway module and build caches, with
                    GOFLAGS cleared; an npm tool its own prefix, run outside the repo. Go tool directories carry the Go version. A
                    declared line runs with GOBIN and npm prefix in lines/, and is recorded first.
       depends_on:  t-9
       covers:      c-4, c-6, c-7, c-9
       contract:    (go and npm are stubs that record env and argv)
                    - a failing or killed `go install` leaves no bin link and no version directory; the previous version still runs
                    - with GOBIN, GOFLAGS=-mod=vendor and npm's prefix set in the host user's own config, the binary still lands in
                      .dross-toolchain, and ~/go/bin, ~/go/pkg and the user's npm prefix gain nothing
                    - a declared line killed half-way is in lines.log; if the record cannot be written the line does not run
                    - the same line run twice is listed once; a multi-line line with quotes reads back byte for byte
                    - a Go tool rebuilt for a new Go leaves one directory, and a tool at a new version leaves only that one

  t-14 Report runtime mismatches in doctor
       files:       internal/cmd/doctor.go, internal/cmd/doctor_remote_test.go, internal/cmd/doctor_lane_toolchain_test.go
       description: After the probe answers, doctor's Remote section compares runtimes through t-12's comparison and names
                    `dross remote bootstrap`. Offline apart from the host. A mismatch is a warning and does not change the exit code.
       depends_on:  t-12
       covers:      c-3, c-11
       contract:    - go, node and dotnet at another version each print found, pinned and pin file; satisfied ones print a tick
                    - one table drives doctor and the bootstrap plan, and fails if they judge a host differently
                    - doctor never calls the release resolver (stub fails the test if called)
                    - an unreachable host, or a failed inspection, prints that and no version verdict

  t-15 Add `dross remote clean`
       files:       internal/cmd/remote_clean.go (new), internal/cmd/remote_clean_test.go (new), internal/cmd/remote_grant.go,
                    cmd/dross/testdata/cli_tree.txt, README.md
       description: Dry run by default, over every granted host with a report each, as bootstrap does. --apply prints the list and
                    the install lines BEFORE removing, since the record goes too, then takes the host lock and runs t-10's script.
                    Also reachable as `dross mutation remote clean`.
       depends_on:  t-8, t-10, t-12
       covers:      c-7, c-8
       contract:    - without --apply no changing script is sent, and the host is byte-identical
                    - every recorded install line is printed with "remove by hand" in both modes; with --apply, also when the
                      connection drops during the removal
                    - a busy host lock refuses at once and names the holder's project, phase and run; nothing is removed
                    - one unreachable host does not stop the others and makes the exit non-zero
                    - cli_tree.txt without both spellings fails the tree golden test

Wave 6
  t-16 Apply the plan under the host lock
       files:       internal/cmd/remote_bootstrap_cmd.go, internal/cmd/remote_bootstrap_cmd_test.go,
                    internal/cmd/remote_bootstrap_pool_test.go, internal/cmd/remote_bootstrap.go
       description: --apply takes the host lock with zero wait, inspects again under it, then installs runtimes before tools through
                    t-9 and t-13. Nothing is locked or sent when the plan is empty. Rewrites the command's help, which says
                    runtimes are never installed.
       depends_on:  t-12, t-13
       covers:      c-1, c-5, c-8, c-9
       contract:    - a second --apply with the same pins sends no install script and reports nothing to do
                    - a failed Go install fails go, reports the Go tools as not attempted, still installs Node and exits 1
                    - a checksum failure's file name reaches the output and the exit is non-zero
                    - a busy host refuses, names the run and sends no install; the next host in the pool is still done
                    - a pin changed between the first look and the lock is planned from the second look
                    - a lost hold stops before the next step and says so
                    - the lock is released on every path, a failed step included

  t-17 Add `--all` to clean
       files:       internal/cmd/remote_clean.go, internal/cmd/remote_clean_test.go, cmd/dross/testdata/cli_tree.txt
       description: `clean --all` lists the repo copy and run directories too; with --apply it runs t-10's removal and t-11's script.
                    Passes the written-off run ids, and forgets their local leftovers once they are gone.
       depends_on:  t-11, t-15
       covers:      c-10
       contract:    - --all without --apply changes nothing and lists the workdir, run directories and leg trees by path
                    - an uncollected run refuses before the TOOLCHAIN is removed too, names the run and the command that collects it
                    - a run recorded on this machine as uncollected refuses even when its host directory is already gone
                    - leftovers for this host and workdir are dropped only after success; those of other hosts stay
                    - plain `clean --apply` works while a finished run is uncollected and leaves that run alone

Wave 7
  t-18 Route remote lane installs through it
       files:       internal/cmd/test_lane_install.go, internal/cmd/test_lane_install_test.go, internal/cmd/lane_install.go,
                    internal/cmd/lane_remote_consent_test.go
       description: On a granted host `dross test lane install` uses the same plan, lock and install scripts as bootstrap, runtimes
                    included. On this machine it stays as it is, with the repo's pin ahead of the shipped one, and still
                    refuses runtimes.
       depends_on:  t-16
       covers:      c-1, c-4, c-6, c-7, c-8
       contract:    - for one lane and host, bootstrap and lane install send the same script; a second path to the host fails this
                    - a declared line run this way shows up in `dross remote clean`
                    - an ungranted line sends nothing to the host, not even an inspection
                    - a busy host refuses and names the run
                    - --local with go missing is still refused and names go; --local pnpm takes packageManager's version

Wave 8
  t-19 Prove the lifecycle on the fake host
       files:       internal/cmd/toolchain_lifecycle_test.go (new)
       description: One test over the real commands, scripts and rsync on remotetest.FakeHost, with stub curl, go, node and dotnet. It
                    owns only what no single task can see: the hand-offs. Needs real flock, so it runs on the Linux gate.
       depends_on:  t-14, t-17, t-18
       covers:      c-1, c-3, c-7, c-9, c-10, c-11
       contract:    - host go 1.24, pin 1.27.5: after bootstrap --apply, a `dross test` line, a lane, an attached mutation leg and a
                      detached one each record 1.27.5, with a full sync before every one
                    - the same for .NET through global.json, and doctor goes from mismatch to match
                    - pin moved: bootstrap leaves one Go directory, and the next lane records the new version
                    - clean --apply, then a bootstrap dry run plans the same tools as at the start, and a lane records 1.24 again
                    - clean --all --apply leaves an empty workdir and nothing of it in .dross-cache; the next `dross test` works

  t-20 Correct the documented install rules
       files:       README.md, docs/dross.1, ARCHITECTURE.md, assets/prompts/_options.lanes.md,
                    assets/testdata/prompt_instructions.txt, internal/cmd/lane_install_docs_test.go,
                    internal/cmd/options_docs_test.go
       description: README, man page and lanes prompt still say dross never installs a runtime. Document the pin files and their order,
                    the directory, clean and --all, and what clean cannot undo.
       depends_on:  t-17, t-18
       covers:      c-2, c-7, c-10
       contract:    - a needle test fails if README, dross.1 or _options.lanes.md says a pinned runtime is left to the host's owner
                    - TestDocumentedFlagsResolve gains `remote clean` with apply and all, and fails if either flag goes
                    - the README row names go.mod, .nvmrc, package.json engines, global.json, and "remove by hand" for install lines
                    - a changed prompt without its prompt_instructions.txt update fails the prompt golden test
```

No task has a precondition.

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 | t-4, t-5, t-6, t-9, t-16, t-18, t-19 |
| c-2 | t-1, t-5, t-12, t-20 |
| c-3 | t-8, t-12, t-14, t-19 |
| c-4 | t-2, t-3, t-12, t-13, t-18 |
| c-5 | t-5, t-9, t-16 |
| c-6 | t-4, t-6, t-9, t-13, t-18 |
| c-7 | t-8, t-10, t-13, t-15, t-18, t-19, t-20 |
| c-8 | t-7, t-10, t-11, t-15, t-16, t-18 |
| c-9 | t-9, t-12, t-13, t-16, t-19 |
| c-10 | t-11, t-17, t-19, t-20 |
| c-11 | t-1, t-5, t-6, t-8, t-9, t-12, t-14, t-19 |

All 11 criteria are covered.

## Judgment calls

- **In-flight check:** a lock per run plus the host lock. Rejected the host lock alone: a suite that outwaits `--wait` runs without it, and a scheduled run takes it only after its sleep.
- **Scheduled runs count as in flight.** Rejected letting clean go ahead: the run would start hours later with its toolchain gone.
- **Check and change in one host script.** Rejected checking from the laptop first: a run can start between the two, or the laptop can sleep mid-install.
- **No flock means `--apply` refuses on that host.** Rejected installing unlocked: c-8 says never. This is new for flock-less hosts, where gremlins installs today.
- **The host downloads; this machine fetches the checksum.** Rejected downloading here and pushing: it sends every archive twice. The cost is needing curl on the host.
- **The directory tree is the record.** Rejected a manifest file or local.toml entries: either can disagree with the disk, and a second laptop would not see the local one.
- **Protect AND exclude in the sync.** Rejected protect alone: it stops deletion, but a repo that tracks the directory would still overwrite the binaries.
- **Granted is a field on Target.** Rejected deriving it from Workdir: that is wrong for leg trees and for In.
- **`go 1.24` with no patch means the newest 1.24.x.** Rejected refusing it: that is a valid go.mod, and it matches the locked node_range rule. A full `go 1.27.0` stays exact.
- **A runtime that is present but unpinned is reported, not refused, and nothing is installed.** Rejected exit 1: working repos would start failing. c-2 can be read more strictly, so confirm this.
- **Doctor's mismatch is a warning.** Rejected counting it as an issue: ship gates on doctor's exit code, and Go's auto-switch hides most mismatches today.
- **A Go pin change rebuilds Go tools.** Rejected keeping them: staticcheck and golangci-lint refuse code newer than the Go they were built with.
- **golangci-lint's shipped pin stays on the v1 path that `@latest` resolves today.** Rejected moving to v2: it breaks v1 configs. A repo's go.mod pin selects v2.
- **`--all` keeps the empty workdir.** Rejected removing it: every probe starts with a cd there, and it may be a mount point.
- **`--all` also refuses for a dead, unsalvaged run.** Rejected the literal "finished": those reports are the only copy.
- **`--all` also clears the leg trees and cache beside the workdir.** Rejected stopping at the workdir: they are run directories, and nothing else would remove them.

Known limits, for the judge:
- The locked location puts a Go source tree inside the shared workdir. Go's `./...` skips dot directories, but `gofmt -l .` does not, so a lane that runs it there will list files from the toolchain. Leg trees are not affected.
- A .NET SDK in its own directory sees only its own shared runtimes. A project targeting an older one needs it on the host's dotnet, so it will not run under dross's.
