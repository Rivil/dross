# detached-run-isolation — panel synthesis

## Scores

1 (weak) to 5 (strong).

| Dimension | risk (18 tasks, 6 waves) | mvp (9 tasks, 4 waves) | verification (15 tasks, 6 waves) |
|---|---|---|---|
| Criteria coverage | 5: all 12. Also covers cleanup owed to an unreachable host and a job whose spawn lost its connection | 4: all 12 mapped, but its liveness rule reads a just-forked job as dead (c-10), and its cleanup of an unreachable host depends on a later sweep recognising an owner hash | 5: all 12, with one named end-to-end proof per criterion |
| Test-contract specificity | 5: nearly every line names the mutation that turns it red | 4: specific, fewer failure paths, and push behaviour is asserted on argv more than on outcome | 5: contracts run the real scripts, real git, real rsync and real processes |
| Granularity | 3: 18 tasks, with verify.go edited by five of them and a test-only proof task | 2: t-7, t-8 and t-9 carry most of the phase; t-9 is dispatch + replace + sweep + ledger over 7 files | 4: one verify.go task per wave; t-10 is oversized, but by test pins only |
| Wave correctness | 3: t-10/t-11 and t-14/t-15 share a wave and a file, and the isolation proof waits until wave 5 | 4: lands the reader of `Tree` before the writer; t-1/t-3 share remote.go in wave 1 | 3: t-11 dispatches into the tree one wave before t-13 collects from it, and t-11's isolation test uses the attached leg from same-wave t-10 without declaring it |

**Skeleton: verification.** Its fake host exists from wave 1, so the isolation, ordering and process bugs this phase is about are exercised rather than described, and its task boundaries keep verify.go to one task per wave. Its two wave errors and its seed design are corrected below from mvp and risk.

Claims checked against the source:

- **A live run can briefly have a foreign command line.** `DetachScript` writes `$!` straight after `&`, before `setsid` execs. mvp's rule "foreign cmdline = died" is therefore wrong in that window; verification and risk read it as unknown, which is right.
- **A collect that hits a failed package exits 1 today, not 12.** `Gremlins.Collect` returns a plain error and `collectDetachedFrom` passes it through. Any plan that wants 12 has to change that (t-8).
- **Per-package exit files already exist** (`PackageStep.ExitRel`, beside the report). They sit in the tree, so they vanish with it; a record in the run dir is still needed for status.
- **The launcher test pins are a union.** `stryker_test.go` (missed by mvp) and `remote_failure_test.go` (missed by verification) both build remote adapters on `/srv/dross`. `scratch_space_test.go`, which no draft lists, pins the `df` probe.
- **`--copy-dest` is documented in this Mac's openrsync**, but nothing here shows that it forwards the flag to the host. risk and mvp both say so; it stays unproven.
- **`removeRemoteScratch` refuses its own directory when `remote_scratch_base` is set**, as risk reports. It predates this phase and is not planned here.

## Merged plan

Host layout (`<wd>` = granted workdir):

    <wd>/.dross-runs/<id>/            state, exit, pid, started, log (as today) + self, boot, packages, owner
    <wd>/.dross-runs/<id>/tree/       the leg's sources, its .git, reports/; the tool's cwd
    <wd>/.dross-runs/<id>/reports/    package reports kept from a dead run
    <wd>/.dross-runs/seed/            copy of the sources the last leg pushed; saves transfer, never trusted
    <wd>/.dross-runs/deps/<key>/      installed dependencies, keyed on the lockfile

Phase detached-run-isolation — 15 tasks across 6 waves

### Wave 1

No two tasks share a file. t-1 to t-4 all add to package `remote`, so a scoped test run needs the others to compile.

**t-1  Report run liveness from one status read**  [verification; contracts from risk]
- files: internal/remote/liveness.go (new), internal/remote/liveness_test.go (new), internal/remote/remote.go, internal/remote/remote_test.go
- description: DetachScript records `boot` (host boot id) and an empty `packages` file at dispatch, and the job writes `self` as its first act, before any --at sleep. One shared shell fragment answers alive / dead / rebooted / unknown: a run is alive when its pid's command line contains its run dir. StatusScript reads liveness, then state, exit, packages; RunStatus gains Liveness and Packages. State files are written to a temp name and renamed. The /proc root is a package var.
- covers: c-3, c-7, c-10, c-11
- depends_on: none
- contract:
  - A real run dir whose pid was SIGKILLed with no exit file parses as dead, for state `scheduled` and for `running`. With a different `boot` it parses as rebooted, even if an unrelated live process has the pid.
  - A run that writes `exit` and leaves between the liveness probe and the exit read parses as finished. Moving the exit read ahead of the probe turns the test red.
  - A run moving scheduled → running between reads, and one whose exit file is empty while its pid lives, both parse as not dead.
  - Pid alive with a foreign command line: `self` absent → unknown (the instant after fork); `self` present → dead.
  - Earlier-dross dirs: no pid file → unknown; pid gone → dead; pid alive with the run dir in its command line → alive; exit present → finished with HasPackages false.
  - A job killed during its --at sleep or while queued for the lock reads as dead, not unknown.
  - A run dir removed mid-read by a collect elsewhere parses as gone, not dead.
  - A zombie is dead; another user's live process is never "gone"; an empty, negative or non-numeric pid is unknown and never reaches `kill` or a /proc path.
  - A package failure line appended just before `exit` is always present in a status that reports HasExit.
  - StatusScript contains no mkdir, rm or redirect into the run dir.

**t-2  Mark a dead lock holder stale**  [verification+mvp+risk]
- files: internal/remote/lock.go, internal/remote/lock_test.go, internal/remote/hold.go, internal/remote/hold_test.go
- description: Scripts that print a holder record also print whether its pid still exists and started before `since`. Holder gains Stale, which Name, WaitLine and BusyError render. Heartbeats re-probe the lock instead of repeating the holder read when the wait began.
- covers: c-9
- depends_on: none
- contract:
  - Real flock: a child inherits fd 9 and the recorded parent is killed, so the lock is busy with a dead pid. LockStatusScript parses as Held with Holder.Stale, and WaitLine says stale rather than "waiting on X".
  - A recorded pid reused by a process that started after `since` is stale; one that started before is not.
  - A live pid owned by another unix user is not stale. The fragment contains no `kill -0`, whose EPERM reads as gone.
  - When /proc/1 is not visible (hidepid), no record is marked stale.
  - The staleness line is emitted before `holder.since=`; after it, assembleLockEvents has already flushed and the Acquire test sees Stale=false.
  - A world-writable record that contains its own staleness line cannot set Stale, and a forged pid (`1; rm -rf x`, `-1`) runs nothing.
  - Holder A leaves and B takes the lock during a wait: the next heartbeat names B, or nobody if the re-probe fails, never A. An expired bounded wait reports the holder from `busy`, not the one kept from `waiting`.

**t-3  Give worktree syncs a real .git**  [verification+risk; criterion shared with mvp]
- files: internal/remote/gitsync.go (new), internal/remote/gitsync_test.go (new), internal/cmd/test.go, internal/cmd/test_remote_test.go
- description: `remote.SyncSteps(target, root, filters...)` returns ordered rsync argvs and one cleanup. An ordinary root yields today's single SyncArgs argv. When `<root>/.git` is a regular file, the tree is sent without `/.git` and a staged real `.git` directory is sent separately: shared objects, the worktree's own HEAD and index, a corrected config. syncTreeTo uses it, which also covers the red-proof. SyncArgs stays exported until t-10 and t-13 move over.
- covers: c-8
- depends_on: none
- contract:
  - Real `git worktree add` plus real rsync into a temp dest: `rev-parse HEAD` equals the worktree's HEAD, `git status --porcelain` matches the worktree's including an uncommitted edit, and `git fsck` passes.
  - A later sync from the main checkout into the same dest resolves to main's HEAD, including when both HEAD files have the same size and mtime.
  - A dest that holds the dangling `.git` FILE an older dross pushed is healed by either kind of sync.
  - HEAD and index are sent after the objects; swapping them fails the step-order test, because a push dying between would leave HEAD naming missing objects.
  - A detached-HEAD worktree, a worktree of a bare repo, and a root with no `.git` each sync, and the first two give a working `git status`.
  - `commondir`, `gitdir`, `worktrees/`, `*.lock` and the main checkout's MERGE_HEAD are never sent.
  - The main repo's HEAD, index and config are byte-identical afterwards, and the staging dir is gone after cleanup.
  - A second worktree push with nothing changed itemises zero object files.
  - A failed step stops the rest and the suite line is never spawned. Red-proof filters precede the source operand in every step that sends the tree.
  - An ordinary checkout still spawns exactly one rsync, to the shared workdir.

**t-4  Prepare a seeded per-leg tree**  [verification+risk+mvp]
- files: internal/remote/runtree.go (new), internal/remote/runtree_test.go (new), internal/remotetest/fakehost.go (new)
- description: PrepareTreeScript claims `.dross-runs/<id>/` with a plain mkdir, writes `owner`, and seeds `tree/` from `seed/`, then newer files from the shared workdir. RefreshSeedScript copies a leg's freshly pushed sources back to `seed/`. DropScript removes a run dir. The extra rsync options a leg push needs (checksum comparison; removal of seeded files the sender did not send) are exported here. Prepare and refresh hold a short per-workdir flock. fakehost.go puts `ssh` and `rsync` shims on PATH that run the real scripts locally.
- covers: c-1, c-6, c-12
- depends_on: none
- contract:
  - After a shared sync, one local edit and a prepare, a real rsync dry run of the leg's push lists exactly the edited file.
  - After leg 1 pushes F, refreshes the seed and is dropped, leg 2's push lists nothing for F. The same holds while leg 1 is still live.
  - With an older F in the seed and a newer F in the shared workdir, the tree gets the newer one.
  - After the push, a file that exists only in the shared workdir or the seed, git-ignored files included, is not in the tree.
  - A seeded file with the right size and mtime but different bytes is corrected by the push.
  - Rewriting a file in the shared workdir after prepare, in place or by rename, leaves the leg's copy unchanged. A hard-linked seed fails this.
  - The tree never contains `.dross-runs`, `reports/`, `node_modules` or tool scratch from the shared workdir; preparing three legs does not nest trees.
  - A seed copy that fails part-way, or a source file vanishing mid-copy, does not fail the prepare: the push that follows completes the tree.
  - Preparing an id whose run dir exists exits non-zero and changes nothing in it. Prepare works when the workdir does not exist yet.
  - No non-test file outside internal/remotetest imports it, as compilefence's guard does for itself.

**t-5  Record a run's tree and leftovers**  [verification+risk]
- files: internal/localstore/store.go, internal/localstore/detached_test.go, internal/pathfence/fields.go, internal/pathfence/fields_test.go, internal/cmd/testdata/pathfence_scan/not_paths.txt
- description: DetachedRun gains TreeDir (empty = shared workdir) and RetainedRunDir; Workdir stays the granted one. Add ReplaceDetachedRun (compare-and-swap on the old run id), SetDetachedRunState, and a HostLeftover list (host, workdir, run_dir, run_id) of host directories this machine has written off but not yet cleaned.
- covers: c-4, c-6, c-11
- depends_on: none
- contract:
  - A local.toml written before this phase loads with TreeDir "" and round-trips without new keys.
  - Replacing with a run id that no longer matches errors, names the current run and leaves the file byte-identical. A match leaves one record for the phase and other phases untouched.
  - A leftover is not returned by ReadDetachedRuns, so `phase insert` does not read it as a verify in flight. Adding it twice stores it once.
  - Clearing a phase's record leaves leftovers intact.
  - Every new accessor refuses a git-tracked local.toml, and nothing new is reachable through `localstore.Keys`.
  - Dropping TreeDir, RetainedRunDir or the leftover's workdir/run_dir from pathfence.Fields fails TestEveryPathShapedFieldIsDeclared.

### Wave 2

No two tasks share a file.

**t-6  Sweep trees whose run is over**  [verification+risk+mvp]
- files: internal/remote/treesweep.go (new), internal/remote/treesweep_test.go (new), internal/remote/runtree.go
- description: A sweep that runs at the start of PrepareTreeScript under the same flock, and on its own. It takes the run ids this machine has written off. A detached tree goes when its run is dead (reports moved to `<run>/reports`) or is over and written off. An attached leg's tree goes when its owner is not the lock's holder. It prints which written-off ids it finished with, so the caller can drop them.
- covers: c-6, c-11
- depends_on: t-1, t-2, t-4
- contract:
  - One fake host with scheduled, running, finished-uncollected, dead, finished-and-written-off and unknown runs: a sweep removes the trees of exactly the dead and the written-off ones. The dead one keeps its package reports byte-identical.
  - A run that writes its exit code during the scan is left alone; removing the re-read of `exit` after the probe turns the test red.
  - A report without its exit file (half-written) is not kept.
  - An attached tree is removed when the lock is free or a live, named, different run holds it. It is kept when its owner holds the lock, and when the holder record is empty or stale.
  - An attached leg killed without cleanup has its tree removed by the next prepare, while a live sibling's stays.
  - A run dir with a tree and no pid (between push and start) is kept unless its id is written off. A written-off id whose process is alive is kept.
  - Earlier-dross run dirs (no tree) are never touched. Only names with the run-id shape are considered, so `seed`, `deps`, a symlink or an unexpanded `*` removes nothing. A tree holding a mode-0555 directory is still removed.

**t-7  Cancel only what the run started**  [verification+risk+mvp]
- files: internal/remote/cancel.go (new), internal/remote/cancel_test.go (new)
- description: CancelScript signals the process group only when t-1's fragment says alive, waits briefly, escalates to KILL, then removes the run dir and any retained one. It prints what it did: killed, nothing to kill, not ours, or could not confirm.
- covers: c-5, c-6
- depends_on: t-1
- contract:
  - The pid file names a live unrelated `sleep` that leads its own group: afterwards the sleep is still running, the run dir is gone and the exit status is 0. Covered for an earlier-dross dir and for a dir from a previous boot.
  - An empty, missing or non-numeric pid file signals nothing; `kill -- -` with an empty, 0 or 1 operand is never emitted.
  - A live run whose child ignores TERM and keeps writing: afterwards no process of the group survives and the run dir does not exist. Removing before waiting turns this red.
  - A run still in its sleep or blocked on the lock is killed and never starts its tool.
  - Paths with a space and a single quote are removed exactly; a neighbouring run dir survives.

**t-8  Judge finished, dead and unconfirmed runs**  [verification+risk+mvp]
- files: internal/cmd/verify_outcome.go (new), internal/cmd/verify.go, internal/cmd/verify_status_test.go, internal/cmd/verify_results_test.go
- description: One pure function maps record + RunStatus to scheduled, running, finished, failed-package, failed-empty, dead, unconfirmed or gone. printDetachedStatus and collectDetachedFrom both render from it; scheduledReason honours a stale holder.
- covers: c-3, c-7, c-9, c-10, c-11
- depends_on: t-1, t-2
- contract:
  - Dead with no exit code, state scheduled or running: status prints failed plus "process gone" or "host rebooted since it started" and no ETA; `verify results` exits 12 with the same reason, writes no artefact and keeps the record.
  - Packages [0 with report, 1 without `./internal/cmd`, 2 without `./internal/remote`] and run exit 0: status names both packages with codes 1 and 2 and never prints `finished (exit 0)`; results exits 12 naming them.
  - A package that exited 1 with a report, and one that exited 0 with none, leave the run finished and collectable.
  - A run still in progress with one failed package reads running, not failed.
  - An exit code always wins over a dead process.
  - Unconfirmed: status says the state can't be confirmed, the word failed is absent, and results exits 13.
  - A finished earlier-dross run prints exactly today's `finished (exit N)` line; a live one still prints running with its ETA line. An unreachable host still prints the recorded state.
  - A scheduled run behind a stale holder prints the stale wording; a stale record carrying the run's own id does not print "starting (holds the host lock)".

**t-9  Show stale holders in doctor**  [verification+risk]
- files: internal/cmd/doctor.go, internal/cmd/doctor_remote_test.go, internal/cmd/test_wait_test.go
- description: reportHostLock formats its own holder line, so it needs the stale branch explicitly. The suite's alongside line inherits it from Name() and is pinned here.
- covers: c-9
- depends_on: t-2
- contract:
  - Doctor on a busy lock with a stale record labels the recorded holder stale, contains no `held by`, and adds no issue to the count.
  - Doctor with a live holder prints today's line unchanged.
  - alongsideLine and BusyError given a stale holder contain "stale" and never `still held by <that run>`.

### Wave 3

No two tasks share a file: t-10 is in internal/mutation, t-11 in internal/cmd.

**t-10  Run attached legs in their own tree**  [verification+risk+mvp]
- files: internal/mutation/launcher.go, internal/mutation/launcher_tree_test.go (new), internal/mutation/launcher_test.go, internal/mutation/launcher_lock_test.go, internal/mutation/launcher_scratch_test.go, internal/mutation/scratch_space_test.go, internal/mutation/restore_test.go, internal/mutation/remote_env_test.go, internal/mutation/remote_failure_test.go, internal/mutation/stryker_test.go, internal/mutation/stryker_partition_test.go
- description: The launcher keeps Target as the granted workdir and adds a tree, id = run id + adapter. ensurePushed does hold, free-space check, prepare, SyncSteps into the tree, seed refresh. Restore, clear, run and fetch resolve in the tree. Close drops it before releasing the lock. One production file; the rest pin `cd '/srv/dross'`, the probe or the step order, and would be red if split off.
- covers: c-2, c-6, c-8, c-12
- depends_on: t-3, t-4, t-6
- contract:
  - Fake host end to end: a fake gremlins blocks while a second sync writes different content to the shared workdir, then reports the source it sees. The report holds the launcher's content. Pointing the tool back at the shared workdir turns it red.
  - Step order is hold, space check, prepare, push, seed refresh, restore, rm, run, fetch, drop, release.
  - A clean finish, an adapter error, a failed push and a failed restore each leave no tree. A failed drop is reported and does not fail a completed measurement.
  - Two adapters under one run id use different directories.
  - Scratch stays at `<granted parent>/.dross-cache/<repo>`; deriving it from the tree fails TestScratchIsNotInsideTheTree, because FindRoot would walk up into the checkout.
  - The `df` probe cds to the granted workdir. If it cds into the tree, which does not exist yet, the full-volume refusal is silently lost and the test fails.
  - A second leg from an unchanged linked worktree sends no object files.
  - A local run spawns nothing through the launcher seam.

**t-11  Collect, cancel and clean up by record**  [verification+mvp+risk]
- files: internal/cmd/verify.go, internal/cmd/verify_cleanup.go (new), internal/cmd/verify_cleanup_test.go (new), internal/cmd/survivor_drain.go, internal/cmd/verify_results_test.go, internal/cmd/verify_status_test.go, internal/cmd/verify_inflight_test.go, internal/cmd/verify_rescore_test.go
- description: Collect fetches from the record's TreeDir (shared workdir when empty) and, once the artefacts are written, drops the run dir and any retained one. Cancel goes through CancelScript. Cleanup the host did not answer for becomes a leftover; an attached remote verify or drain first runs the sweep for leftovers owed to its host. A collect refused as unmeasurable stamps the record `uncollectable`. Lands before t-13, so no commit dispatches a run it cannot collect. The inflight and rescore tests only follow the changed seams.
- covers: c-1, c-5, c-6, c-11
- depends_on: t-4, t-5, t-6, t-7, t-8
- contract:
  - With different reports planted in the tree and in the shared workdir, a record with TreeDir scores the tree's and a record without it scores the shared one.
  - Collect drops the host directory only after tests.json and verify.toml are written, a board failure included. A refused collect removes nothing.
  - A collect whose drop fails still succeeds and records a leftover.
  - An earlier-dross record collects and cancels, and the shared workdir's own files survive both.
  - Cancel of a dead or reused-pid run says nothing was killed, clears the record and leaves no run dir. Cancel of an unconfirmed run clears the record and prints that it may still be running, not "cancelled".
  - Cancel against an unreachable host keeps today's "may still be running" error and records a leftover.
  - With a leftover owed to this host, an attached remote verify and a drain each sweep once before the adapter runs; with none owed they contact the host no extra time; `--local` never sweeps; a leftover for host B is not sent to host A; a failed sweep warns and the verify runs.
  - Collecting phase A leaves phase B's kept reports in place. A collect refused by a transport error does not stamp `uncollectable`.

### Wave 4

No two tasks share a file.

**t-12  Skip the install on an unchanged lockfile**  [mvp+risk; triggers from verification]
- files: internal/mutation/deps.go (new), internal/mutation/deps_test.go (new), internal/mutation/launcher.go, internal/mutation/restore_test.go, internal/mutation/launcher_tree_test.go
- description: Node restores are keyed on package manager + lockfile + tool workdir + host node version, with the lockfile found upward from the tool dir. On a hit, copy `deps/<key>` into the tree and skip the install. Otherwise install, then save what the install created, including files outside node_modules, to a temp dir and rename it into place. Go restores nothing; `dotnet restore` always runs.
- covers: c-12
- depends_on: t-10
- contract:
  - Counting fake `pnpm`: leg 1 installs once, leg 2 with the same lockfile installs zero times and finds node_modules in its own tree. A `dross test` sync or a detached Go leg in between does not cause a reinstall.
  - Changing the lockfile, the package manager or the node version reinstalls. Editing only package.json's scripts does not. No lockfile found means install, never skip.
  - For Workdir="web", a lockfile at the repo root and one in `web/` are each found.
  - A fake install that writes node_modules/a with an old mtime, a symlink and `.svelte-kit/x` has all three restored into a fresh tree, and no pushed source file is in the cache.
  - A failed install, or a save interrupted before the rename, is never taken for a hit. A copy that fails part-way is removed and falls back to the install.
  - Writing to a restored file leaves the cached copy unchanged. Saving a new key removes the previous one for that adapter and workdir.

**t-13  Dispatch detached runs into their own tree**  [verification+mvp+risk]
- files: internal/cmd/verify.go, internal/cmd/verify_detach_test.go, internal/cmd/verify_detach_tree_test.go, internal/cmd/verify_lock_test.go, internal/cmd/verify_isolation_test.go (new)
- description: dispatchDetachedETA: probe, capture the tree, note the id as a leftover, prepare (passing the written-off ids), push SyncSteps into the tree, refresh the seed, spawn, record with TreeDir, drop the leftover. detachSequence cds into the tree first and appends one `packages` line per package. newRunID gains a random suffix.
- covers: c-1, c-7, c-8, c-12
- depends_on: t-3, t-10, t-11
- contract:
  - Fake host end to end, with the fake tool held at a gate. While the run is scheduled, and again while running, each of these syncs different content: syncTreeTo, a red-proof push, an attached leg, a second phase's dispatch. The collected report carries the dispatched content, and the state, pid and exit files are the run's own. Pointing any one back at the shared workdir turns its own subtest red.
  - After every run in that scenario is collected, cancelled or closed, `.dross-runs` holds only `seed` and `deps`.
  - A failed `cd` into the tree runs no package and exits non-zero; no tool ever starts in the shared workdir.
  - The sequence under real bash with package 2 of 3 failing yields three `packages` lines with the tool's own codes and the right report flag, and package 3 still runs.
  - A failure at prepare, push or spawn records no run. It is cancelled by CancelScript at once, since a dropped ssh may have started the job; if that cannot reach the host, one leftover remains for the next sweep.
  - Two ids minted in the same second differ.
  - The recorded Workdir is the granted workdir, so inFlightRunWarning still matches the run.
  - Source check: no non-test file outside internal/remote calls remote.SyncArgs directly.

### Wave 5

**t-14  Replace dead and uncollectable runs**  [verification+risk+mvp]
- files: internal/cmd/verify_replace.go (new), internal/cmd/verify_replace_test.go (new), internal/cmd/verify.go, internal/cmd/verify_detach_test.go
- description: With a record present, --detach asks the recorded host and replaces only on dead, failed-package, failed-empty or a record stamped uncollectable. Once the new run has started: keep a dead run's reports, drop its tree, delete the previously kept directory, swap the record, and name the run replaced.
- covers: c-4, c-6, c-11
- depends_on: t-5, t-8, t-11, t-13
- contract:
  - Table over every outcome: dead, rebooted, failed-package, failed-empty and uncollectable dispatch and print the old run id, its host and the reason. Scheduled, running, finished-uncollected, unconfirmed, run-dir-gone and unreachable refuse with zero syncs and the record unchanged; gone points at --cancel.
  - The state is read from the record's host even when today's grant names another.
  - A replacement whose push or spawn fails leaves the old record and the old reports in place.
  - Two dead runs in a row: after the third dispatch only the second's package reports remain, with no source tree. Collecting or cancelling the third removes them.
  - Replacing a finished-but-uncollectable run deletes its directory and does not displace a dead run's kept reports.
  - Two concurrent replacements of one dead run: one record results; the loser errors naming the winner and its job is cancelled or left as a leftover, never untracked.

### Wave 6

**t-15  Document run states and isolation**  [verification+risk]
- files: README.md, ARCHITECTURE.md, assets/prompts/_verify.detached.md, internal/cmd/options_docs_test.go, internal/cmd/verify_prompt_test.go
- description: README's verify, --detach, results and status rows, ARCHITECTURE's detached-run and host-lock entries, and the detached prompt partial: own trees, a died run, package failures, "can't be confirmed", a stale holder, and a note to exclude `.dross-runs/**` from JS test globs. Run `make install` afterwards (r-01).
- covers: c-3, c-4, c-7, c-9, c-11
- depends_on: t-9, t-12, t-14
- contract:
  - Deleting the partial's statement that exit 12 includes a run whose process died, that 13 includes a run that can't be confirmed, or that `--detach` replaces a dead run fails the prompt test by name.
  - Status phrases quoted in the partial are compared with the renderer's real output, so rewording either side alone fails.
  - The README status row documents failed, can't be confirmed, and stale. The results row still enumerates exactly 10–14.
  - The README no longer says a second --detach is always refused.
  - "There is no stale lock to clear" stays, beside the line on a stale recorded holder.

## Coverage

- c-1 → t-4, t-11, t-13
- c-2 → t-10
- c-3 → t-1, t-8, t-15
- c-4 → t-5, t-14, t-15
- c-5 → t-7, t-11
- c-6 → t-4, t-5, t-6, t-7, t-10, t-11, t-14
- c-7 → t-1, t-8, t-13, t-15
- c-8 → t-3, t-10, t-13
- c-9 → t-2, t-8, t-9, t-15
- c-10 → t-1, t-8
- c-11 → t-1, t-5, t-6, t-8, t-11, t-14, t-15
- c-12 → t-4, t-10, t-12, t-13

12 of 12 covered.

## Disagreements

**1. What a leg's tree contains beyond what was pushed**
- Diverged: mvp starts from an empty tree and lets rsync pull matches with `--copy-dest`, so nothing left on the host gets in. risk and verification copy host files in first and push over them; neither removes git-ignored leftovers, which rsync's `--delete` protects.
- Default: copy first (risk, verification), compare by checksum (risk), and require mvp's result that no host-only file survives the push.
- Why it matters: "exactly the tree it was dispatched with" (c-1) only holds with mvp's result. The cost is that a project relying on a git-ignored file that exists only in the host's shared workdir, such as code generated there by hand, will no longer find it during a leg. `--copy-dest` was not taken because a concurrent `dross test` can change a file between its compare and its copy, and its forwarding from this Mac is unproven.

**2. How unchanged dependencies are reused**
- Diverged: risk and mvp keep a separate cache keyed on the lockfile. verification lets node_modules travel with one warm seed tree. Within the cache, risk saves node_modules and yarn's files; mvp saves everything the install created.
- Default: keyed cache with mvp's wider capture. t-12 replaces verification's marker design.
- Why it matters: with one seed, a detached Go leg that ends after a Stryker leg can replace the seed that held the dependencies, forcing a reinstall. The narrower capture would lose files like `.svelte-kit` that an install hook writes, and a Stryker leg would fail on the second run only. The cost is one extra copy of the dependencies per lockfile on the host.

**3. `verify results` on a run that can't be confirmed: 13, or 10/11**
- Diverged: risk exits 13. mvp and verification exit 10 or 11 by the recorded state.
- Default: 13, against the majority.
- Why it matters: the detached prompt tells the agent that 10 and 11 mean "alive and fine: wait", so a poller could wait forever on a run nobody can vouch for. The code's own message for 13 is "the run's state is unknown, not failed". The cost is that 13 no longer means only "host unreachable".

**4. How a run is recognised as ours**
- Diverged: risk compares boot id and process start time, with the command line only for old runs. mvp uses the command line alone and derives reboots from clock times. verification uses the command line plus a recorded boot id.
- Default: verification's.
- Why it matters: this decides whether --cancel can ever signal a stranger (c-5). mvp's version calls a just-forked run dead, which breaks c-10. risk's is the strictest; the gap it closes is a stranger that has both the same pid and this run's directory in its command line. Adding the start time to `self` later would be a small change.

**5. A cancelled or failed run that may still be alive when the host returns**
- Diverged: risk replays the cancel later and kills it, and after a lost connection at spawn asks the host and records the run if it started. verification never kills from a sweep and waits for it to end. mvp cancels immediately on a failed spawn.
- Default: cancel immediately on a failed spawn (mvp); if the host can't be reached, leave a leftover that the sweep removes once the run is over (verification).
- Why it matters: a run cancelled while the host was down can hold the host lock for hours, and nothing stops it. risk's version frees the host but means a later, unrelated command kills a process.

**6. `--detach` when the run directory is gone**
- Diverged: risk replaces it. mvp and verification refuse and point at --cancel, as today.
- Default: refuse.
- Why it matters: with no directory there is no pid, so nothing shows that the run stopped (c-11). The cost is one extra command for the user. c-4 doesn't name this case.

**7. Cancelling a run whose state can't be confirmed**
- Diverged: risk leaves its directory on the host. mvp and verification remove it. All three signal nothing.
- Default: remove it, drop the record, and print that it may still be running (risk's wording).
- Why it matters: c-5 says cancel still cleans up, while c-11 says cleanup leaves unconfirmable runs alone. The default reads c-11 as being about automatic cleanup, not an explicit cancel.

**8. Which lands first: dispatching into the tree or collecting from it**
- Diverged: mvp lands the reader first, risk lands both in one task, and verification lands the writer first.
- Default: reader first, so verification's t-11 and t-13 swap order.
- Why it matters: in verification's order, the commits between the two would dispatch into the tree and collect stale reports from the shared workdir. This also fixes its undeclared dependency on the attached leg.

**9. How isolation is proven**
- Diverged: verification builds a fake host in wave 1 and uses it throughout. risk adds a test-only proof task in wave 5. mvp has neither and asserts mostly on argv and single scripts.
- Default: verification's harness, with risk's scenario folded into t-13.
- Why it matters: c-1 is about several commands at once, so separate one-sided tests can all pass while it fails. The harness adds a small non-test package, and tests needing `flock` or `setsid` skip on this Mac, so they only prove anything on the remote gate.

**10. What counts as "can't be collected", and where it is recorded**
- Diverged: mvp records only failed packages and has status scan the reports for a measurable mutant. risk writes a line per package that includes that fact. verification writes code and report-present only, and learns "nothing measurable" at collect time.
- Default: verification's line, plus the `uncollectable` stamp from a refused collect.
- Why it matters: a run whose packages reported but measured nothing reads as finished until someone tries to collect it, and `--detach` refuses until then. risk's extra flag would show it in status at once, at the cost of parsing reports in shell.

**11. Whose kept reports survive a replacement**
- Diverged: risk keeps reports only for dead runs. verification and mvp also keep those of a finished run with a failed package, displacing the dead run's.
- Default: dead runs only.
- Why it matters: the locked dead_run_retention decision names the "most recent dead run". If a run with a failed package should also be resumable later, this default throws its finished reports away.

**12. A tree that was pushed but never started**
- Diverged: risk and mvp remove it after about a day. verification notes the id locally before the push and removes it only once this machine has written it off. mvp also marks each tree with its owning checkout, so finished runs with no local record can be removed.
- Default: verification's, with no age rule and no owner rule.
- Why it matters: no live dispatch is ever removed by a clock. The cost is that a tree leaks if the laptop's local.toml is lost, or if another checkout pushed it and never came back.

**13. Worktree push: separate steps or one rsync**
- Diverged: risk and verification send `.git` in separate steps through a new function. mvp keeps one rsync with two sources inside SyncArgs, so no caller changes.
- Default: separate steps.
- Why it matters: replacing a `.git` file with a directory in one merged transfer is unproven on this Mac's rsync. The cost is that every caller must move to the new function, which t-13's source check enforces.

**14. Size and ordering of the plan**
- Diverged: 9, 15 and 18 tasks. risk splits out the status scripts, the attached and detached cleanup, and the proof. mvp merges dispatch with replacement. risk and mvp also put the lock-holder task in wave 2, sharing t-1's /proc root; verification keeps it in wave 1.
- Default: 15 tasks, with the lock-holder task in wave 1.
- Why it matters: t-10 (11 files) and t-11 (8 files) exceed the five-file guideline. The excess is existing tests that pin the old behaviour, and splitting them off would leave a red commit.
