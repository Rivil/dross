# MVP draft: detached-run-isolation

Phase detached-run-isolation — 9 tasks across 4 waves

Shape of the design, so the tasks read on their own:

- Run directory `.dross-runs/<id>/` (as today) gains a `tree/` subdirectory. The tool runs in `tree/`; state, exit, pid, started and log stay where they are, relative to the granted workdir. `DetachScript` and the files it writes do not change.
- Run liveness needs no new host file: the pid is ours if `/proc/<pid>/cmdline` contains `.dross-runs/<id>/`, because the detached `bash -c` argument spells that path. This holds for runs dispatched by older versions too.
- Push: a fresh `tree/` plus rsync `--copy-dest`, so nothing left over on the host can enter the measured tree.

Wave 1
  t-1  Judge a detached run's liveness host-side
       files:       internal/remote/remote.go, internal/remote/remote_test.go
       description: StatusScript emits `proc=alive|dead|reboot|unknown` FIRST, then state, then exit. alive: `/proc/<pid>/cmdline` contains the run dir. reboot: dead, and the host's btime is later than the pid file's mtime. unknown: no pid file, or no readable `/proc/self`. It also emits `failed=<code> <pkg>` lines from `<runDir>/failed`, and `measured=yes|no|unknown` (any KILLED/LIVED/TIMED OUT row under `<runDir>/tree/reports/gremlins` or `<runDir>/reports/gremlins`; unknown when neither directory exists).
                    ParseStatus carries them. One method on RunStatus returns the verdict every caller uses: gone, scheduled, running, unconfirmed, finished, uncollectable or died, with the reason. An exit code beats proc. Put the /proc root behind a package var, as HostLockPath is, so tests run on macOS.
       covers:      c-3, c-10, c-11
       depends_on:  none
       contract:    - the script, run in real bash against a fake proc root with a pid whose directory is absent and no exit file, parses to died ("process gone"); with state `scheduled` it parses to died as well, not scheduled
                    - the same fixture with btime after the pid file's mtime gives the host-rebooted reason
                    - a pid whose cmdline belongs to another program parses to died, not running
                    - if the exit read is moved ahead of the proc probe, a test that writes `exit` and removes the pid between the two reads (through a shimmed `cat`) sees died instead of finished and fails
                    - no pid file and no exit code parses to unconfirmed, never died
                    - exit 1 with measured=no, or any `failed=` line, parses to uncollectable; exit 1 with measured=yes and no failed line parses to finished; exit 1 with measured=unknown parses to finished

  t-3  Send a real .git from linked worktrees
       files:       internal/remote/remote.go, internal/remote/worktree.go (new), internal/remote/worktree_test.go (new), internal/cmd/test.go, internal/cmd/test_remote_test.go
       description: When localRoot/.git is a linked worktree's pointer file, SyncArgs builds a temp repo with `git clone --mirror --local` of the common dir (objects are hardlinked, so mtimes survive and packs are not resent), sets core.bare=false, points HEAD at the worktree's HEAD, and copies the worktree's index. It is passed as a second rsync source, with `--include=/.git/ --exclude=/.git` dropping the pointer file but not the directory. The existing cleanup func removes the temp repo.
                    syncTreeTo splices its filters in right after `-az` instead of at len-2, which would now land between the two sources.
       covers:      c-8
       depends_on:  none
       contract:    - real rsync from a linked worktree into an empty local dir: `.git` is a directory, and `git rev-parse HEAD` and `git status` there succeed at the worktree's HEAD, for a branch checkout and for a detached HEAD
                    - the same sync over a destination that already holds the main checkout's `.git`, then a sync from main: HEAD reads the worktree's commit, then main's
                    - a destination holding a dangling `.git` pointer file is repaired by the next sync
                    - a main-checkout or non-git root yields byte-identical argv to today (one source, no added rules)
                    - red-proof's `--exclude` filters never sit between two source operands; the test fails if syncTreeTo goes back to len-2

Wave 2
  t-2  Show a dead lock holder as stale
       files:       internal/remote/lock.go, internal/remote/hold.go, internal/remote/lock_test.go, internal/remote/hold_test.go, internal/cmd/doctor.go, internal/cmd/doctor_remote_test.go
       description: holderLines prints `holder.stale=yes` BEFORE the record (assembleLockEvents flushes on `holder.since=`, so since must stay last) when `/proc/<pid>` is absent, or when that process started after `since`. It claims nothing when `/proc/1` is not visible (hidepid). Holder gains Stale; Name, WaitLine and BusyError say "stale record: <who>, process gone". doctor formats its own line, so it branches too.
                    Two places repeat old information: the heartbeat re-probes with LockStatusScript rather than reusing the holder from the first wait line, and an expired wait prefers the holder on the fresh `busy` line.
       covers:      c-9
       depends_on:  t-1 (the proc-root var)
       contract:    - a held lock whose record names a pid absent from the fake proc root gives Holder.Stale, and WaitLine, BusyError and doctor's line each contain "stale" and no "held by <who>"
                    - a record whose pid exists but started after `since` is stale; one that started before it is not
                    - with `/proc/1` absent, no record is marked stale
                    - holder alive on `lock=waiting` and gone by the first heartbeat: the heartbeat line says stale
                    - `holder.stale=` printed after `holder.since=` is lost by assembleLockEvents, and the Acquire-level test fails

  t-4  Build run-tree scripts: prepare, push, sweep, drop
       files:       internal/remote/runtree.go (new), internal/remote/runtree_test.go (new)
       description: Pure builders. `RunTree(runID)`. `PrepareScript`: plain mkdir of the run dir (an id collision refuses), then `tree/`, then either `phase`+`owner` or `attached` (holding the run id). `SyncRunArgs`: SyncArgs into `tree/` plus `--copy-dest` for the shared workdir and for `.dross-runs/base`. `MirrorScript`: local rsync tree -> base after a push. `DropScript`: remove a run dir, plus that phase+owner's retained reports.
                    `SweepScript(owner, recorded ids)`: retires a died run, or a finished one with this owner and no record. Retiring moves `tree/reports` up and removes `tree/`; only the newest retired run per phase+owner is kept. It removes an attached tree when the lock is free (holding it with `flock -n` meanwhile) or when a live holder names another run. It removes a never-started dir with this owner, no record and over a day old. It skips everything else, including any dir with no `phase`, `owner` or `attached` file. Liveness is t-1's shell fragment, not a second copy.
       covers:      c-1, c-6, c-11, c-12
       depends_on:  t-1
       contract:    - real rsync: push content A to a run tree, then sync content B with --delete to the shared dir; the run tree's bytes, reports and state file are unchanged
                    - a file that exists only in the shared dir or in base never appears in a new run tree
                    - after a push and a mirror, `--itemize-changes` for a second run tree with one edited file lists only that file as transferred, including when the first tree was dropped in between and the shared dir is older
                    - the sweep, run over a fixture holding one run of each state, leaves scheduled, running, unconfirmed, finished-and-recorded, another owner's finished run, and a dir with no marker files untouched
                    - two died runs of one phase: both trees are gone, only the newer one's reports remain; a second phase's reports are unaffected
                    - an attached tree survives while the lock holder's record is stale or empty, and is removed once the lock is free

  t-5  Report runs by verdict in status and results
       files:       internal/cmd/verify.go, internal/cmd/verify_status_test.go, internal/cmd/verify_results_test.go, README.md, assets/prompts/_verify.detached.md
       description: printDetachedStatus and collectDetachedFrom switch on t-1's verdict instead of re-reading HasExit and State. status prints `failed — process gone`, `failed — host rebooted since it started`, or `failed — <pkg> exited <n>` per package. Unconfirmed prints the recorded state with "can't be confirmed". results exits 12 for a died run and keeps 10/11 for an unconfirmed one.
                    Update the README rows and the prompt partial: exit 12 now also means died, and a holder can read as stale.
       covers:      c-3, c-7, c-11
       depends_on:  t-1
       contract:    - a died status, in state running and in state scheduled, makes `verify results` exit 12, write no tests.json or verify.toml, and keep the record
                    - status on a run with failed packages names each package and its code, and the output contains no `finished (exit 0)`
                    - an unconfirmed run's status line contains "can't be confirmed" and not "failed"; results exits 10 or 11 by its state word
                    - a finished run with no failures still points at `dross verify results <phase>`

Wave 3
  t-6  Run attached legs in their own tree
       files:       internal/mutation/launcher.go, internal/mutation/launcher_test.go, internal/mutation/launcher_scratch_test.go, internal/mutation/launcher_lock_test.go, internal/mutation/restore_test.go, internal/mutation/remote_env_test.go, internal/mutation/remote_failure_test.go, internal/mutation/stryker_partition_test.go
       description: After ensureHeld, ensurePushed prepares `.dross-runs/<run id>-<adapter>/tree`, pushes with SyncRunArgs and mirrors to base. toolTarget roots at that tree, so restore, clear, run and fetch all follow. Close drops the run dir before it releases the lock, after a failed run as well.
                    Scratch stays keyed on the GRANTED workdir. The df probe and the scratch wipe must cd to the granted workdir, not the tree: the probe runs before the tree exists, and a failed cd reads as "enough space". The test files beyond launcher_* are listed because they pin `cd '/srv/dross'` or the command sequence.
       covers:      c-2, c-6
       depends_on:  t-4
       contract:    - every rsync destination, tool script and fetch source in a recorded gremlins run and a Stryker run (Workdir="web") is under `.dross-runs/<id>/tree`; none names the bare workdir
                    - order is hold, prepare, push, mirror, per-package work, drop, release; Close drops the tree when the tool failed and when the hold was lost
                    - two adapters sharing one Target get different run dirs
                    - the free-space refusal still fires on a volume below the floor (fails if the probe cds into the tree)
                    - TMPDIR and the cache vars point at the same scratch path as before this phase

  t-7  Collect and cancel from the run's own tree
       files:       internal/cmd/verify.go, internal/localstore/store.go, internal/pathfence/fields.go, internal/pathfence/fields_test.go, internal/cmd/verify_status_test.go, internal/cmd/verify_results_test.go
       description: DetachedRun gains `Tree` (`tree`, omitempty); empty means the shared workdir, so old records keep working. Workdir stays the granted one, because inFlightRunWarning compares it. Collect fetches reports from Tree and, once the artefacts are written, drops the run dir and the phase's retained reports; a failed drop is a warning.
                    cancelLine checks the recorded pid's cmdline against the run dir, signals the group only on a match, waits for it to exit (KILL after a bounded wait) so `rm -rf` cannot race its writes, then runs the drop. It lands before t-9 so no commit dispatches a run it cannot collect.
       covers:      c-5, c-6, c-11
       depends_on:  t-4, t-5
       contract:    - cancelLine in real bash with a fake proc root and a shimmed `kill`: pid gone, or cmdline of another program -> `kill` is never called and the run dir is removed; matching cmdline -> `kill -- -<pid>`
                    - cancelling a run in any of those states drops its record
                    - a record with Tree fetches from `<workdir>/<tree>/reports/…`; a record without it fetches from `<workdir>/reports/…`, and cancel works on both
                    - a successful collect issues the drop for that run and phase; a refused collect (exit 10–14) issues none
                    - a board failure after the artefacts are written still drops the tree
                    - pathfence's field list fails if `localstore.DetachedRun.Tree` is not filed

Wave 4
  t-8  Reuse installed dependencies by lockfile
       files:       internal/mutation/deps.go (new), internal/mutation/deps_test.go (new), internal/mutation/launcher.go, internal/mutation/restore_test.go
       description: For the Node restores, ensureRestored keys on sha256(package manager + lockfile), with the lockfile found upward from the tool dir to the project root. If `.dross-runs/deps/<key>` exists, copy it into the tree (`cp -a`, reflink where supported, never hardlinks) and skip the install.
                    Otherwise install, then save every non-directory whose ctime is later than a marker touched before the install, and delete other keys. Saving by ctime picks up install products outside node_modules too, such as SvelteKit's `.svelte-kit`. No lockfile found: install as today. The host lock is held throughout.
       covers:      c-12
       depends_on:  t-6
       contract:    - a second Stryker run with the same lockfile issues no install command, and the tree holds node_modules; with one changed lockfile byte it installs
                    - changing the package manager changes the key
                    - real bash: a fake install that writes node_modules/a (with an old mtime), a symlink and `.svelte-kit/x` has all three restored into a fresh tree, and no pushed source file is in the cache
                    - writing to a restored file leaves the cached copy unchanged
                    - a failed install saves nothing, so the next run installs again

  t-9  Dispatch into own tree, replacing dead runs
       files:       internal/cmd/verify.go, internal/cmd/survivor_drain.go, internal/cmd/verify_runtree_test.go (new), internal/cmd/verify_detach_test.go, internal/cmd/verify_detach_tree_test.go, internal/cmd/verify_lock_test.go, internal/cmd/hermetic_env_test.go
       description: dispatchDetachedETA: judge the existing record over ssh; died or uncollectable is replaced and named, every other verdict and an unreachable host refuses. Then probe, capture the tree, sweep, prepare, push, mirror, spawn, swap the record. detachSequence cds into the tree and appends `<code> <pkg>` to `<runDir>/failed` when a package exits non-zero with no report. A failure after prepare cleans up through cancelLine, since a dropped ssh may have started the job. If the replaced run was on another host, sweep that one too.
                    One `sweepRunTrees` helper reads the records at call time and is also called before an attached remote verify and the survivor drain. A failed sweep warns and never blocks. It has its own exec seam, no-op by default in TestMain, so existing script-count assertions and Target-bearing tests do not reach ssh.
       covers:      c-1, c-4, c-6, c-7
       depends_on:  t-7
       contract:    - dispatch's rsync destination and the job's cwd are `.dross-runs/<id>/tree` and the record stores it, while `dross test` and red-proof still push to the bare workdir; two phases' dispatches get two trees
                    - table over the existing record's verdict: died and uncollectable dispatch, and the output names the old run id; scheduled, running, finished, unconfirmed, gone and unreachable refuse with nothing pushed
                    - if the new spawn fails, the old record is still there and the new run's dir was cleaned up
                    - detachSequence in real bash: pkg A exits 2 with no report, B exits 1 with a report, C exits 0 with none -> `failed` holds only A, by its real package path, and C still runs
                    - an attached remote verify and a drain each sweep once before the adapter runs; a `--local` verify never does; a sweep error leaves the verify running
                    - the sweep's recorded ids include every other phase's run and exclude the one being replaced

## Coverage

- c-1  -> t-4 (isolation of the tree), t-9 (dispatch uses it)
- c-2  -> t-6 (uses t-4's tree and push)
- c-3  -> t-1, t-5
- c-4  -> t-9 (uses t-1's verdict)
- c-5  -> t-7
- c-6  -> t-4 (rules), t-6 (end of attached leg), t-7 (collect, cancel), t-9 (next dispatch, attached leg or drain)
- c-7  -> t-9 (recorded), t-5 (reported)
- c-8  -> t-3
- c-9  -> t-2
- c-10 -> t-1
- c-11 -> t-1, t-4, t-5, t-7
- c-12 -> t-4 (push), t-8 (dependencies)

12/12 covered.

## Judgment calls

- Run identity: chose matching `/proc/<pid>/cmdline` against the run dir; rejected recording boot id + process start time, which adds host files, leaves old runs unjudgeable, and reads wrongly after a clock step.
- Old runs: a pid that no longer exists is enough to call an old run failed; rejected marking every old run "can't be confirmed", since c-11 reserves that for missing information.
- Orphans: when the leading shell is dead but children survive, the run counts as died and cancel signals nothing; rejected killing the group, because c-5 says a dead pid kills nothing.
- Push: chose an empty tree with `--copy-dest`; rejected `cp -a` of the shared workdir, which can carry stale files in and stops rsync using a newer copy elsewhere.
- `.dross-runs/base`: chose one mirror of the last pushed leg sources; rejected using the shared workdir alone, because after a leg's tree is dropped the next push would resend its changes (c-12). Costs one extra copy of the sources on the host.
- Dependencies: chose a copy keyed on the lockfile, filled by the first leg; rejected trusting the shared workdir's node_modules, since nothing proves it matches the lockfile. The first leg after this ships installs once.
- `dotnet restore` still runs in each tree: packages come from the host's global cache and `obj/` holds absolute paths. Rejected caching it.
- Sweep lives in internal/cmd, called before each leg; rejected putting it in the launcher, where a record list read before an hour-long lock wait could condemn a newly finished run.
- `owner` marker (hash of hostname + repo root): kept, because without it a tree whose cancel or cleanup never reached the host is indistinguishable from another checkout's uncollected run.
- A `gone` run dir still refuses `--detach` and points at `--cancel`, as today; rejected replacing it, since no pid is left to show the run stopped.
- Heartbeats re-probe the lock over a second ssh; rejected printing the holder from the first wait line, which c-9 forbids once that holder dies.
- `verify_inflight` still refuses `phase insert`/`create` on a dead run's record: it never asks the host by design, and no criterion covers it.
- Known cost of the locked run_tree_location, not planned around: a runner that scans dot-directories in the shared workdir (Vitest can) may pick up tests in `.dross-runs/*/tree` during a `dross test`. Needs a check on a JS repo.
- Unproven here: this Mac's rsync is openrsync. t-3 and t-4 rely on it accepting two sources and passing `--copy-dest` to the host; their local tests cover the first, only a live push covers the second.
- t-2, t-6, t-7 and t-9 list more than 5 files. The excess is tests that pin the old behaviour and companion lists; splitting would leave a red commit.
- verify.go is edited by t-5, t-7 and t-9 (different waves), remote.go by t-1 and t-3 (same wave: run those two one after the other), and launcher.go by t-6 and t-8 (different waves).
