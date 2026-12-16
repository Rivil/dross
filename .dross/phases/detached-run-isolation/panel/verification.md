# detached-run-isolation — verification-first draft

Method: each criterion's ideal test was written first. Most of them are only provable by running the real host scripts against a real directory, with a real process that dies, a real rsync and a real git. String assertions on a script would pass while the behaviour is wrong. So the plan builds a fake host early (t-4): `ssh` and `rsync` shims on PATH that run `bash -s` locally and strip the `host:` prefix. Production code runs unmodified and no network is touched. Tests needing `flock`/`setsid` skip where those are absent (macOS), as `needFlock` already does, and run on the remote gate.

Host layout the contracts assume, all inside the granted workdir:

    .dross-runs/<id>/            run dir: state, exit, pid, started, log (as today)
                    + self, boot, packages, owner
    .dross-runs/<id>/tree/       this leg's sources, the tool's cwd
    .dross-runs/<id>/reports/    package reports kept from a dead run
    .dross-runs/seed/            one warm tree plus its dependency marker, reused by the next leg

Phase detached-run-isolation — 15 tasks across 6 waves

## Wave 1

  t-1  Report run liveness from one status read
       files:    internal/remote/liveness.go (new), internal/remote/liveness_test.go (new), internal/remote/remote.go, internal/remote/remote_test.go
       desc:     DetachScript records `boot` (host boot id) and creates an empty `packages` file at dispatch; the detached job writes `self` as its first act. One shared shell fragment decides alive / dead / rebooted / unknown. The pid's command line must contain the run dir, so a reused pid is not "alive". StatusScript reads in the order liveness, state, exit, packages; RunStatus gains Liveness and Packages (code, reported yes/no, name), each parsed through protocolToken.
       covers:   c-3, c-7, c-10, c-11
       depends:  —
       contract:
         - A real `bash` run dir whose pid was SIGKILLed with no exit file parses as dead, for state `scheduled` and for state `running`. With `boot` differing from the current boot id it parses as rebooted, even when an unrelated live process now has that pid.
         - Interleaving: with a hook between the liveness probe and the exit read, a run that writes `exit` and dies inside that window parses as finished, never dead. Moving the exit read ahead of the liveness probe turns the test red.
         - A run moving scheduled -> running between the two reads, and one whose `exit` file exists but is still empty while the pid lives, both parse as not dead.
         - A pid file present, `self` absent and the pid alive with a foreign command line (the instant after fork, before setsid execs) parses as unknown, never dead.
         - Old-dross run dirs (no self/boot/packages): no pid file -> unknown; pid dead -> dead; pid alive with the run dir in its command line -> alive; exit present -> finished with HasPackages false.
         - `packages` is read after `exit`: a package failure line appended just before `exit` is always present in a status that reports HasExit.
         - StatusScript still contains no mkdir, rm or redirect into the run dir.

  t-2  Mark a dead lock holder stale
       files:    internal/remote/lock.go, internal/remote/lock_test.go, internal/remote/hold.go, internal/remote/hold_test.go
       desc:     The scripts that print a holder record also print whether its pid still exists and started before `since`. Holder gains Stale; Name() and WaitLine() render it as stale. The unbounded wait re-announces the holder when it changes, so heartbeats do not repeat a holder that has died.
       covers:   c-9
       depends:  —
       contract:
         - Real flock: a child inherits fd 9, its parent (the recorded holder) is killed, so the lock is busy with a dead recorded pid. LockStatusScript parses as Held with Holder.Stale, and WaitLine says stale rather than "waiting on X".
         - A recorded pid owned by another unix user is NOT stale: existence is tested through ps or /proc, never `kill -0`, whose EPERM reads as gone. Pinned by asserting the fragment contains no `kill -0`.
         - A recorded pid reused by a process that started after `since` is stale.
         - The liveness line arrives before `holder.since=`. Emitting it after makes assembleLockEvents flush early and the Acquire test sees Stale=false.
         - A world-writable record that contains its own liveness line cannot set Stale; only the probe's line counts.
         - When the first holder dies and a second run takes the lock while a third waits, the third's next heartbeat names the second, or says the holder is unrecorded, never the first as current. On an expired bounded wait, Hold.Other is the holder from the `busy` line, not the one captured at `waiting`.

  t-3  Give worktree syncs a real .git
       files:    internal/remote/gitsync.go (new), internal/remote/gitsync_test.go (new), internal/cmd/test.go, internal/cmd/test_remote_test.go
       desc:     `remote.SyncSteps(target, root, filters...)` returns the ordered rsync argvs and one cleanup. An ordinary root yields today's single SyncArgs argv. When `<root>/.git` is a regular file, step 1 excludes `/.git` and step 2 pushes a staged `.git` directory: objects hardlinked, everything else copied, the worktree's own HEAD/index overlaid, `worktrees/` left out, core.worktree and core.bare corrected. syncTreeTo uses it.
       covers:   c-8
       depends:  —
       contract:
         - Real `git worktree add` on another branch plus real rsync into a temp dest: `git -C dest rev-parse HEAD` equals the worktree's HEAD, `git status --porcelain` in dest matches the worktree's including an uncommitted edit, and `git fsck` passes.
         - Then a sync from the main checkout to the same dest: rev-parse HEAD equals main's HEAD. Covered with both HEAD files the same size and the same source mtime, the case rsync's quick check would skip.
         - A dest already holding the dangling `.git` FILE an older dross pushed is healed by either kind of sync.
         - The main repo's HEAD, index and config are byte-identical after a worktree sync. Writing through a hardlink turns this red.
         - A worktree of a bare repo, a detached-HEAD worktree, and a root with no `.git` at all each sync without error. The bare case gives a dest where `git status` works.
         - The worktree push never deletes dest files outside `.git` in step 2, and the staging dir is gone after cleanup.
         - The red-proof filters passed to syncTreeTo still precede the source operand in every step's argv.

  t-4  Prepare a seeded per-leg tree
       files:    internal/remote/runtree.go (new), internal/remote/runtree_test.go (new), internal/remotetest/fakehost.go (new)
       desc:     TreeDir(runID); PrepareTreeScript: exclusive mkdir of the run dir, write `owner`, copy `seed/` (reflink where available) or else the shared tree, then overlay newer files from the shared tree and any other leg's tree, clear reports/gremlins. RetireTreeScript moves a finished leg's tree to `seed/` if newer, else deletes it. Both hold a short per-workdir flock. fakehost.go is the PATH-shim harness (imports testing, as internal/compilefence does; spawns nothing itself).
       covers:   c-1, c-6, c-12
       depends:  —
       contract:
         - After a shared sync of tree A, one local edit and a prepare, a real rsync dry run of the leg's push lists exactly the edited file.
         - The last sync was to another LEG's tree, not the shared one: that leg is retired, one more file is edited, and the next leg's push lists exactly that file. The same holds while the first leg is still live.
         - Editing a file in the shared tree after prepare, in place as well as by rename, leaves the leg's copy unchanged. A hardlink-based seed fails this.
         - The copy never contains `.dross-runs`: preparing three legs in a row does not nest trees.
         - A report and an exit file left in the seed's reports/gremlins are absent from the prepared tree.
         - Preparing an id whose run dir already exists exits non-zero and changes nothing in it.
         - A source file vanishing mid-copy does not fail the prepare; the push that follows restores it.
         - After retiring two legs in either order, `.dross-runs` holds exactly one seed and neither run's tree, and the seed is the later-prepared one.

  t-5  Record a run's tree and leftovers
       files:    internal/localstore/store.go, internal/localstore/detached_test.go, internal/pathfence/fields.go, internal/pathfence/fields_test.go, internal/cmd/testdata/pathfence_scan/not_paths.txt
       desc:     DetachedRun gains TreeDir and RetainedRunDir. New ReplaceDetachedRun (compare-and-swap on the old run id) and SetDetachedRunState. New HostLeftover list (host, workdir, run_dir, run_id) with add/read/remove, for host directories this machine no longer wants but could not clean. Five files only because the two path registries and the non-path list are guards on the same struct.
       covers:   c-4, c-6, c-11
       depends:  —
       contract:
         - A local.toml written before this phase loads with TreeDir "" and round-trips without new keys.
         - ReplaceDetachedRun with an old run id that no longer matches returns an error naming the current run and leaves the file byte-identical; with a match, exactly one record for the phase remains and other phases' records are untouched.
         - Clearing a phase's record leaves HostLeftovers intact; removing one leftover leaves the others.
         - A leftover read refuses a git-tracked local.toml, like ReadDetachedRuns, and neither new list nor field is reachable through `localstore.Keys`.
         - Dropping TreeDir, RetainedRunDir or the leftover's workdir/run_dir from pathfence.Fields fails TestEveryPathShapedFieldIsDeclared.

## Wave 2

  t-6  Sweep trees whose run is over  (depends t-1, t-4)
       files:    internal/remote/treesweep.go (new), internal/remote/treesweep_test.go (new), internal/remote/runtree.go
       desc:     SweepFragment, run at the start of PrepareTreeScript under the same flock, using t-1's liveness fragment. Takes the run ids this machine has written off (the leftovers). A detached tree goes when its run is dead (reports moved to `<run>/reports`) or finished and written off. An attached leg's tree goes when its owner is not the live host-lock holder.
       covers:   c-6, c-11
       depends:  t-1, t-4
       contract:
         - One fake host holding six run dirs (scheduled, running, finished-uncollected, dead, finished-and-written-off, unknown): one sweep removes the trees of exactly the dead and the written-off ones. The dead one keeps its package reports byte-identical and has no tree.
         - An attached tree whose owner id differs from the live lock holder is removed; one whose owner holds the lock is kept; a busy lock with an empty holder record keeps every attached tree.
         - A run dir with a tree and no pid (a dispatch between push and start) is kept, and is removed only when its id is in the written-off list.
         - A written-off id whose process is still alive is kept.
         - Old-dross run dirs (no tree) are never touched, and a sweep never deletes anything outside `.dross-runs/<id>`.

  t-7  Cancel only what the run started  (depends t-1)
       files:    internal/remote/cancel.go (new), internal/remote/cancel_test.go (new)
       desc:     CancelScript: signal the process group only when t-1's fragment says alive, wait briefly, escalate to KILL, then remove the run dir and any retained run dir. Prints what it did (killed / nothing to kill / not ours) for the caller to report.
       covers:   c-5, c-6
       depends:  t-1
       contract:
         - The pid file names a live unrelated `sleep` that is its own group leader: after CancelScript the sleep is still running, the run dir is gone and the exit status is 0. Covered for an old-dross dir and for a dir whose `boot` differs.
         - An empty, missing or non-numeric pid file signals nothing. `kill -- -` with an empty or 0/1 operand can never be emitted.
         - A live run with a child that ignores TERM and keeps writing into the tree: after CancelScript no process of the group survives and the run dir does not exist. Removing before waiting turns this red.
         - A run scheduled in `sleep` or blocked in flock is killed and never starts its tool.
         - Paths containing a space and a single quote are removed exactly; a neighbouring run dir survives.

  t-8  Judge finished, dead and unconfirmed runs  (depends t-1, t-2)
       files:    internal/cmd/verify_outcome.go (new), internal/cmd/verify.go, internal/cmd/verify_status_test.go, internal/cmd/verify_results_test.go
       desc:     One pure function maps record + RunStatus to an outcome (scheduled, running, finished, failed-package, failed-empty, dead, unconfirmed, gone). printDetachedStatus and collectDetachedFrom both render from it; scheduledReason honours a stale holder.
       covers:   c-3, c-7, c-9, c-10, c-11
       depends:  t-1, t-2
       contract:
         - Dead with no exit: status prints failed plus "process gone" or "host rebooted since it started", and `verify results` exits 12 with the same reason and writes neither tests.json nor verify.toml. Table covers state scheduled and running; exit 10 or 11 for either is red.
         - Finished with packages [0 reported, 1 unreported ./internal/cmd, 2 unreported ./internal/remote] and run exit 0: status names both packages with codes 1 and 2 and never prints `finished (exit 0)`.
         - A package that exited 1 WITH a report (surviving mutants), and one that exited 0 with no report (nothing to mutate), leave the run finished and collectable.
         - Liveness unknown: status says the state can't be confirmed, the word failed is absent, and results keeps exit 10 or 11 by recorded host state.
         - A finished old-dross run with no packages file prints exactly today's `finished (exit N)` line.
         - A scheduled run whose lock holder is stale prints the stale wording. A stale record bearing the run's own id does not print "starting (holds the host lock)".

  t-9  Show stale holders in doctor  (depends t-2)
       files:    internal/cmd/doctor.go, internal/cmd/doctor_remote_test.go, internal/cmd/test_wait_test.go
       desc:     reportHostLock formats its own holder line, so it needs the stale branch explicitly. The test side also pins `dross test`'s alongside line, which inherits it from Name().
       covers:   c-9
       depends:  t-2
       contract:
         - Doctor on Held + Stale prints the recorded holder labelled stale, contains no `held by`, and adds no issue to the count.
         - Doctor on Held + live holder prints today's line unchanged.
         - alongsideLine and BusyError given a stale holder contain "stale" and do not read `still held by <that run>`.

## Wave 3

  t-10 Run attached legs in their own tree  (depends t-3, t-4, t-6)
       files:    internal/mutation/launcher.go, internal/mutation/launcher_tree_test.go (new), internal/mutation/launcher_test.go, internal/mutation/launcher_lock_test.go, internal/mutation/launcher_scratch_test.go, internal/mutation/restore_test.go, internal/mutation/remote_env_test.go, internal/mutation/stryker_test.go, internal/mutation/stryker_partition_test.go
       desc:     The launcher keeps Target as the granted workdir and adds a tree target, id = run id + adapter. ensurePushed: hold, free-space check, prepare, SyncSteps into the tree. Every tool, report and fetch path resolves in the tree; Close retires it before releasing the lock. One production file: the test files past the second hold existing pins on `cd '/srv/dross'` and step order that this change turns red.
       covers:   c-2, c-6, c-8, c-12
       depends:  t-3, t-4, t-6
       contract:
         - Fake host end to end: a fake gremlins blocks on a gate file while a second sync writes different content to the shared workdir, then reports the source it sees. The report holds the launcher's content. Pointing the tool back at the shared workdir turns it red.
         - Step order is hold, prepare, push, (restore), rm, run, fetch, retire, release. Retire after release fails, because another leg could then be seeding from it.
         - Clean finish, adapter error and a failed push each leave no tree for that id under `.dross-runs`.
         - Two adapters sharing one run id use different tree directories.
         - The remote scratch stays at `<granted parent>/.dross-cache/<repo>`. Deriving it from the tree would put TMPDIR inside the shared checkout, where FindRoot walks up into it, and fails TestScratchIsNotInsideTheTree.
         - The `df` probe cds to the granted workdir: it runs before the tree exists, and a cd into a missing tree would silently disable the full-volume refusal.
         - A local run still spawns nothing through the launcher seam.

  t-11 Dispatch detached runs into their own tree  (depends t-3, t-4, t-5, t-6, t-8)
       files:    internal/cmd/verify.go, internal/cmd/verify_detach_test.go, internal/cmd/verify_detach_tree_test.go, internal/cmd/verify_isolation_test.go (new)
       desc:     dispatchDetachedETA: probe, capture tree, note the id as a leftover, prepare (passing written-off ids), push SyncSteps into the tree, spawn, record with TreeDir, drop the leftover. detachSequence cds into the tree first and appends one `packages` line per package. newRunID gains a random suffix.
       covers:   c-1, c-7, c-8, c-12
       depends:  t-3, t-4, t-5, t-6, t-8
       contract:
         - Fake host end to end, with the fake tool held at a gate. While the run is scheduled, and again while running, each of these syncs different content: syncTreeTo, a red-proof push, an attached leg, a second phase's dispatch. The run's reports carry the dispatched content, and its state, pid and exit files are the ones it wrote itself.
         - A failed `cd` into the tree runs no package and exits non-zero; no tool ever starts in the shared workdir.
         - The sequence run under real bash with a tool failing on package 2 of 3 yields three `packages` lines with the right code and reported flag, and package 3 still runs.
         - Order is probe, measure, prepare, sync, spawn, and the record is written last. A failure at prepare, sync or spawn leaves no record and one leftover that the next dispatch's sweep removes.
         - Two ids minted in the same second differ.
         - The recorded Workdir is the granted workdir, not the tree, so inFlightRunWarning still matches the run.
         - Source check: no non-test file outside internal/remote calls remote.SyncArgs directly, so every path goes through the worktree-safe SyncSteps.

## Wave 4

  t-12 Skip the install on an unchanged lockfile  (depends t-10)
       files:    internal/mutation/launcher.go, internal/mutation/restore_test.go, internal/mutation/launcher_tree_test.go
       desc:     The Node restore becomes a guarded script: a marker beside the tree (it travels with the seed) holds a digest of the lockfiles, package manager, tool workdir and node version. Same digest and node_modules present: skip. Otherwise remove the marker, install, write the marker. `dotnet restore` stays unconditional: its assets file holds absolute paths.
       covers:   c-12
       depends:  t-10
       contract:
         - Fake host with a counting fake `pnpm`: leg 1 installs once, leg 2 with the same lockfile installs zero times, and its tool finds node_modules in its own tree.
         - A `dross test` sync to the shared workdir between the two legs does not cause a reinstall.
         - Editing only package.json's scripts does not reinstall. Changing the lockfile, the package manager or the node version does, as does a missing node_modules or no lockfile at all.
         - An install that fails leaves no marker: the next leg installs again instead of measuring a half-installed tree.
         - For Workdir="web" with the lockfile at the repo root, a root lockfile change reinstalls.

  t-13 End a run on its host  (depends t-7, t-11)
       files:    internal/cmd/verify.go, internal/cmd/verify_results_test.go, internal/cmd/verify_status_test.go, internal/cmd/verify_inflight_test.go, internal/cmd/verify_rescore_test.go
       desc:     Collect fetches reports from the record's TreeDir (shared workdir when empty) and, after artefacts are written, retires the tree and removes the run dir and any retained dir. Cancel goes through CancelScript. A host cleanup that fails becomes a leftover. A collect refused as unmeasurable stamps the record `uncollectable`. The last two files only follow detachCancel's changed signature.
       covers:   c-1, c-5, c-6, c-11
       depends:  t-7, t-11
       contract:
         - Collect on the fake host with a different report planted at the shared workdir's reports/gremlins writes the score from the tree's report.
         - After a successful collect the run dir, its tree and the retained dir are gone and the record is cleared. After a refused collect all of them are still there.
         - If the host drops after the fetch, collect still succeeds, the artefacts exist, and the next dispatch's sweep removes the tree through the leftover.
         - A record with TreeDir "" collects from and cancels in the shared workdir, and the shared workdir's own files survive both.
         - Cancel of a dead or reused-pid run says nothing was killed, clears the record and leaves no run dir. Cancel against an unreachable host keeps today's "may still be running" error and records a leftover.

## Wave 5

  t-14 Replace dead and uncollectable runs  (depends t-5, t-8, t-13)
       files:    internal/cmd/verify_replace.go (new), internal/cmd/verify_replace_test.go (new), internal/cmd/verify.go, internal/cmd/verify_detach_test.go
       desc:     With a record present, --detach asks the recorded host and replaces only on outcome dead, failed-package, failed-empty, or a record stamped uncollectable. After the new run has started: move the old reports to its run dir, drop its tree, delete the previously retained dir, swap the record, print the run replaced.
       covers:   c-4, c-6, c-11
       depends:  t-5, t-8, t-13
       contract:
         - Table over every outcome. Dead, failed-package, failed-empty and uncollectable dispatch and print the old run id. Scheduled, running, finished-uncollected, unconfirmed, run-dir-gone and unreachable host all refuse with zero syncs and the record unchanged.
         - The state is read from the record's host even when today's grant names another.
         - A replacement whose push or spawn fails leaves the old record and the old reports in place.
         - Two dead runs in a row: after the third dispatch only the second's package reports remain, with no source tree. A collect or a cancel of the third then removes them.
         - Two concurrent replacements of one dead run: exactly one record results, and the loser errors naming the winner and leaves its run as a leftover rather than untracked.

## Wave 6

  t-15 Document run states and isolation  (depends t-9, t-12, t-14)
       files:    README.md, ARCHITECTURE.md, assets/prompts/_verify.detached.md, internal/cmd/options_docs_test.go, internal/cmd/verify_prompt_test.go
       desc:     README's verify / --detach / results / status rows, the two ARCHITECTURE entries (detached runs, host lock) and the detached prompt partial: own trees, a died run (exit 12, re-dispatch directly), a package failure in status, "can't be confirmed", a stale holder. Exit codes stay 10-14. Run `make install` afterwards (r-01).
       covers:   c-3, c-4, c-7, c-9, c-11
       depends:  t-9, t-12, t-14
       contract:
         - The partial must state that exit 12 includes a run whose process died and that `--detach` replaces it. Deleting either sentence fails the prompt test.
         - The status phrases quoted in the partial are compared with the renderer's real output, as TestVerifyPromptReadsPrintedETA does for the ETA, so rewording either side alone fails.
         - The README status row documents failed, can't be confirmed, and stale; the results row still enumerates exactly 10-14.
         - The README no longer says a second --detach is always refused.

## Coverage

| Criterion | Tasks | Proven end to end by |
|---|---|---|
| c-1  | t-4, t-11, t-13 | t-11 isolation test; t-13 collect from the tree |
| c-2  | t-10 | t-10 gated-tool test |
| c-3  | t-1, t-8, t-15 | t-1 killed process; t-8 exit 12 table |
| c-4  | t-5, t-14, t-15 | t-14 outcome table |
| c-5  | t-7, t-13 | t-7 live-bystander test |
| c-6  | t-4, t-5, t-6, t-7, t-10, t-13, t-14 | t-6 six-run sweep; t-13; t-10 |
| c-7  | t-1, t-8, t-11, t-15 | t-11 packages lines; t-8 rendering |
| c-8  | t-3, t-10, t-11 | t-3 real worktree sync, then main sync; t-11 caller check |
| c-9  | t-2, t-8, t-9, t-15 | t-2 orphaned-fd test; t-9 doctor |
| c-10 | t-1, t-8 | t-1 interleaving hook |
| c-11 | t-1, t-5, t-6, t-8, t-13, t-14, t-15 | old-layout fixtures in each |
| c-12 | t-4, t-10, t-11, t-12 | t-4 dry-run listing; t-12 install counter |

12 of 12 covered.

## Judgment calls

- Prove with a fake host (PATH shims running the real scripts), rejected script-text assertions plus swapped seams: the bugs in scope are process, ordering and rsync behaviour, which text assertions do not exercise. It needs no network, so it stays inside the earlier no-ssh test rule.
- Harness as a small `internal/remotetest` package, rejected three copies in `_test.go` files: three packages need it. Cost: it is non-test Go, so repo audits see it; it writes files and spawns nothing.
- Identify a run by its command line containing its run dir, rejected pid + start time alone: the run id is unique, it works for old-dross runs that recorded only a pid, and it avoids comparing clocks. `boot` only supplies the "rebooted" reason and overrides a reused pid.
- Old run with a dead pid counts as failed, rejected "can't be confirmed" for every old run: a pid that does not exist is enough evidence. Only a missing pid or an unrecognised live one is unconfirmed.
- Read liveness first and exit afterwards, rejected a retry or grace period: the order alone makes a false "failed" impossible, and a test can pin it.
- Per-package outcome lines in the run dir, rejected counting report files at status time: no tree path is needed, and the lines survive tree removal.
- Seed by copying on the host, rejected hardlinks (`--link-dest`, `cp -al`) because an in-place write would reach into another leg's tree, and rejected rsync `--copy-dest` because a concurrent shared sync can change a file between its compare and its copy.
- Keep exactly one warm seed after a leg ends, rejected plain deletion: without it c-12's "since the last sync" and "reinstalls no dependencies" fail whenever the previous sync was a leg. The cost is one bounded extra tree per workdir.
- Dependency skip keyed on the lockfile, not package.json, because c-12 says lockfile. The first leg after upgrading installs once, since nothing records how the existing node_modules was made.
- Attached legs judged over by the host lock, rejected a pid file: the lock is held from before prepare until after retire, so a tree whose owner is not the holder is certainly abandoned, including after a closed laptop.
- A finished run with no local record is left alone unless this machine wrote it off: another checkout sharing the workdir may still want it. The leftover list is what separates the two.
- Run directory gone: `--detach` refuses and points at `--cancel`, rejected auto-replace: nothing is left to show the run is dead, which is c-11's case.
- Scratch cache stays keyed on the granted workdir, rejected one per tree: only one attached leg runs at a time, and a per-tree key would strand tens of GB after a crash.
- Worktree `.git` sent as a second push, rejected merging two sources in one rsync: the macOS client is openrsync, and a file-versus-directory merge there is unproven.
- Waves 2 to 5 carry one verify.go task each, in an order that follows real dependencies except t-8 before t-11, which is file ownership.
- t-10 lists nine files against the five-file guideline: one is production, one is new, seven hold pins the same change breaks. Splitting would leave a red commit between halves.
- Open risk, not planned: some JS test runners glob into dot-directories, so a `dross test` in the shared workdir could pick up test files from a live leg's tree. The locked location fixes where trees go; the leg is unaffected, but the suite could run extra files. Worth a manual check on a Vitest repo before shipping.
