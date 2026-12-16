# detached-run-isolation — risk-lens draft

Organising idea: list what can go wrong, then give each failure one owning task and one test that goes red for it.

| Failure mode | Owner |
|---|---|
| Finished, starting or reused-pid run misread as dead (or dead as alive) | t-1 |
| Dangling `.git`; half-finished `.git` push | t-2 |
| Record clobbered by a racing dispatch; cleanup that could not reach the host is forgotten | t-3 |
| Half-written tree taken for a good one; two runs claiming one directory; torn seed | t-4 |
| Torn state/exit files; status reading in the wrong order | t-5 |
| Stale lock record shown as the holder; heartbeat naming a holder that left hours ago | t-6 |
| Reaper deletes a live, pushing or uncollected tree; cancel kills a stranger; rm races the dying group | t-7 |
| `dross test` / red-proof still pushing a dangling `.git` | t-8 |
| Attached leg: scratch lands inside the repo; space check silently disabled; tree leaks on failure | t-9 |
| Detached: reports fetched from the wrong tree; a started job with no record | t-10 |
| Dead or unconfirmable run reported wrongly by status/results | t-11 |
| Doctor/suite lines naming a stale holder | t-12 |
| Stale or torn `node_modules` reused | t-13 |
| Package failure hidden behind the last package's exit 0 | t-14 |
| Cleanup lost after collect/cancel | t-15 |
| Dead run blocks the phase; live run replaced | t-16 |
| Each part correct, the isolation between them not | t-17 |

Phase detached-run-isolation — 18 tasks across 6 waves

Host layout this plan assumes (`<wd>` = granted workdir):

    <wd>/.dross-runs/<run>/{meta,boot,ident,pid,state,started,exit,log,packages}
    <wd>/.dross-runs/<run>/tree/       the leg's sources, its own .git, reports/
    <wd>/.dross-runs/<run>/reports/    only after a dead run is parked
    <wd>/.dross-runs/.seed/            sources the last leg pushed (accelerator only, never trusted)
    <wd>/.dross-runs/.deps/<key>/      immutable installed dependencies, published by rename

## Wave 1

  t-1  Host-side run liveness with exact identity
       files:    internal/remote/liveness.go (new), internal/remote/liveness_test.go (new)
       desc:     One shell fragment that answers alive | gone | rebooted | unknown for a recorded process, used by status, cancel, reap and the lock holder. New runs are matched on boot id + /proc start time. Old runs (pid only) are matched on the run dir appearing in /proc/<pid>/cmdline. The proc root is a package var so real bash can run the script against a fake /proc on macOS.
       covers:   c-3, c-5, c-10, c-11
       depends:  —
       contract: - if the start-time comparison is dropped, the fixture "same pid, different starttime" answers alive instead of gone and TestLivenessPidReuse fails
                 - if the boot id is not compared, a run from a previous boot whose pid is now taken answers alive instead of rebooted
                 - if /proc/<pid>/stat is split on spaces, a process named `a) b (c` yields the wrong field 22 and the parse test fails
                 - a process in state Z answers gone, not alive
                 - pid-only record: pid absent → gone; pid present with the run dir in its cmdline → alive; pid present with another cmdline → unknown; no pid or no /proc → unknown. A table test pins all four
                 - another user's process (kill -0 gives EPERM) is never answered gone; only "no such process" is
                 - a non-numeric, negative or empty pid is answered unknown and never reaches kill or a /proc path

  t-2  Worktree-safe sync plan
       files:    internal/remote/sync.go (new), internal/remote/sync_test.go (new), internal/remote/remote.go, internal/remote/remote_test.go
       desc:     Add SyncPlan(target, root, filters, verify), an ordered list of rsync argvs plus one cleanup. A root whose .git is a directory (or absent) keeps today's single argv. A root whose .git is a FILE (linked worktree, submodule) pushes, in order: an empty .git skeleton directory, the common dir's contents, the worktree's own HEAD/index plus a sanitised config, then the tree with /.git excluded. With verify set, a last checksum pass over the tree (without .git) is appended. SyncArgs stays exported as the single-argv builder underneath, so its callers compile until t-8, t-9 and t-10 move over.
       covers:   c-8, c-1
       depends:  —
       contract: - real git + real rsync into a local dir: after a push from a linked worktree, `git status`, `git log` and `git rev-parse HEAD` succeed there and HEAD equals the worktree's sha, not the main checkout's
                 - a later push from the main checkout into the same dir resolves to the main checkout's HEAD, with --delete leaving no worktree-only HEAD or index behind
                 - if the skeleton step is dropped, pushing over a host whose .git is already a dangling FILE fails and TestWorktreeSyncHealsADanglingPointer goes red
                 - a detached-HEAD worktree, and a worktree of a bare repo (core.bare=true in the common config), both give a working `git status` on the far side
                 - `commondir`, `gitdir`, `*.lock` and the main checkout's MERGE_HEAD are never sent; if one is, the argv/listing test names it
                 - HEAD and index are sent after the objects: the step-order test fails if they swap, because a push dying in between would leave HEAD naming objects that are not there
                 - a second worktree push with nothing changed itemises zero object files
                 - verify pass: a destination file with the same size and mtime but different bytes is corrected; without the checksum pass that fixture survives

  t-3  Detached record: tree, replace, pending cleanup
       files:    internal/localstore/store.go, internal/localstore/detached_test.go, internal/pathfence/fields.go, internal/pathfence/fields_test.go, internal/cmd/testdata/pathfence_scan/not_paths.txt
       desc:     Add DetachedRun.Tree (workdir-relative, empty = shared workdir), ReplaceDetachedRun (compare-and-swap on the old run id, one save), MarkDetachedRunFailed (State = "failed"), and a detached_cleanup list of runs whose host cleanup is still owed.
       covers:   c-4, c-6, c-11
       depends:  —
       contract: - replacing with a run id that is no longer the recorded one returns an error and leaves the file byte-identical, so a second terminal cannot overwrite the first's new run
                 - a local.toml written before this phase loads with Tree == "" and round-trips without gaining a tree key
                 - a detached_cleanup entry is not returned by ReadDetachedRuns, so `phase insert` does not treat owed cleanup as a verify in flight
                 - adding the same cleanup twice stores it once; dropping one leaves the others
                 - every new accessor refuses a git-tracked local.toml, as ReadDetachedRuns does
                 - if Tree, or the cleanup entry's Workdir/RunDir, is not declared in pathfence fields, TestEveryPathShapedFieldIsDeclared fails

  t-4  Prepare and seed a per-run tree
       files:    internal/remote/runtree.go (new), internal/remote/runtree_test.go (new)
       desc:     Scripts that claim .dross-runs/<run>/ exclusively, write its meta (kind, phase, run id, host time), seed tree/ from what the host has (shared workdir without .dross-runs, node_modules, reports and tool scratch, then newer files from .seed), and refresh .seed after a push. The seed only saves transfer; t-2's push with verify decides the content.
       covers:   c-1, c-12
       depends:  —
       contract: - the claim is a plain mkdir: a second prepare with the same run id exits with its own code and touches nothing in the first run's tree (run ids are second-resolution, so two phases can collide)
                 - nothing is cd'd into first: prepare succeeds on a host where the workdir does not exist yet
                 - a seed copy that fails part-way leaves an EMPTY tree and a "no seed" answer, so the caller does a full push; a half-seeded tree reported as seeded fails the test
                 - files are copied, never hard-linked: rewriting a file in place in the run tree leaves the shared workdir's copy unchanged
                 - after a shared-workdir sync of F and a .seed holding an older F, the prepared tree holds the newer F, so a following rsync from the laptop itemises nothing (c-12 across `dross test` then verify)
                 - after leg 1 pushes F, refreshes .seed and its tree is removed, leg 2's push itemises nothing for F
                 - the prepared tree contains no .dross-runs, no reports/ and no .stryker-tmp from the shared workdir

## Wave 2

  t-5  Detach and status scripts that cannot be misread
       files:    internal/remote/remote.go, internal/remote/remote_test.go
       desc:     A tree-aware DetachScript variant runs the tool inside the run's tree while state files use absolute paths; the existing signature stays until t-10 switches its one caller in verify.go. Boot id is written before the spawn, and the job writes its own identity before the --at sleep. Every state file is written to a temp name and renamed. StatusScript probes liveness FIRST, then reads exit/state/started, then the directory; ParseStatus carries the verdict.
       covers:   c-3, c-10, c-11
       depends:  t-1
       contract: - order pin: if the liveness probe moves after the exit read, TestStatusRunFinishingMidRead (fake run that writes its exit code and leaves between the two reads) reports a dead run with no exit code and fails
                 - same harness, scheduled → running between reads: the verdict stays alive
                 - a run directory removed mid-read by a collect elsewhere parses as gone-from-host, never as a dead run
                 - a state or exit file is never observable empty: the script contains no `> state` / `> exit` outside the temp-and-rename helper
                 - a job that dies during its --at sleep or while queued for the lock already has an identity, so it reads as dead, not unknown
                 - if the tree is missing when the job starts, the run ends with a non-zero exit code and a log line; it never runs the tool in the shared workdir
                 - status output from an earlier dross's run dir (no boot, no ident) parses with the pid-only verdict; output with no verdict line parses as unknown, never dead
                 - Linux only: the real script run through bash records an identity equal to the pid file's process, and SIGKILL of that process turns the verdict to gone

  t-6  Stale lock holders in the lock protocol
       files:    internal/remote/lock.go, internal/remote/lock_test.go, internal/remote/hold.go, internal/remote/hold_test.go
       desc:     The holder record gains the holder's start time. Scripts that print a holder add a liveness line. Holder gets Stale, which WaitLine, BusyError and the heartbeat render. The heartbeat re-probes instead of repeating the holder read when the wait began.
       covers:   c-9
       depends:  t-1
       contract: - a held lock whose recorded pid is gone (fd inherited by a child, or the new holder has not written its record yet) renders "recorded holder … is stale" and never "held by"/"waiting on <name>"
                 - a recorded pid reused by another process (start time differs) is stale; a record without a start time, from an older dross, is stale only when the pid is absent
                 - the new lines are emitted before `holder.since=`: if they come after, assembleLockEvents flushes the event early and TestWaitingEventCarriesStaleness fails
                 - heartbeat: holder A leaves and B takes the lock during the wait; the next heartbeat names B, not A. If the re-probe fails, it names nobody and the wait goes on
                 - a bounded wait that expires reports the holder from the `busy` event, not the one kept from `waiting`
                 - a holder owned by another unix user is not stale while its process exists
                 - a forged pid in the world-writable record (`1; rm -rf x`, `-1`) runs nothing and kills nothing

  t-7  Cancel, reap and park scripts
       files:    internal/remote/reap.go (new), internal/remote/reap_test.go (new)
       desc:     Three scripts on t-1's liveness. Cancel: signal only a confirmed process group, wait for it to leave, then remove. Reap: remove trees whose run is over. Park: move a dead run's finished package reports out and drop its tree, keeping only the phase's newest dead run. All work from the granted workdir.
       covers:   c-5, c-6
       depends:  t-1, t-4
       contract: - cancel with a dead, reused or previous-boot pid: the recording `kill` stub sees no call, and the run directory is still removed
                 - cancel with an unknown verdict: no kill, the directory stays, and the script answers "unconfirmed" so the caller can say the run may still be alive
                 - cancel of a live run waits for the group to exit (TERM, then KILL after a bound) before rm: a child that keeps writing files for a second does not leave a tree behind
                 - reap table: scheduled, running, unknown, finished-uncollected, no state yet (mid-push, under 24h), and dirs with no meta (earlier dross) are left byte-identical; dead detached is parked; an attached tree goes only when the lock is free or held by a live, named, different run
                 - a run that writes its exit code during the scan is left alone: reap re-reads exit after the probe, and the test goes red if that re-read is removed
                 - park keeps a .json only beside its .exit, so a half-written report is not kept; a second dead run of the phase replaces the first's parked reports; another phase's stay
                 - a tree holding a mode-0555 directory is still removed; a symlink in .dross-runs is skipped, not followed
                 - removal paths are built only from names that pass the run-id shape; an empty .dross-runs or an unexpanded `*` removes nothing

  t-8  Suite and red-proof pushes use the sync plan
       files:    internal/cmd/test.go, internal/cmd/test_redproof.go, internal/cmd/test_remote_test.go, internal/cmd/test_redproof_test.go
       desc:     syncTreeTo runs every step of SyncPlan against the shared workdir, passing the red-proof's filters through the plan instead of splicing them in before the last two argv elements.
       covers:   c-8
       depends:  t-2
       contract: - `dross test` from a linked worktree spawns the .git steps before the tree step; with the old single push the recorder sees a .git pointer file sent and the test fails
                 - a step that fails stops the rest, and the suite line is never spawned; the error keeps its transport-vs-command exit code
                 - the red-proof's --exclude rules appear in every step that sends the tree, so a linked node_modules symlink never replaces the host's directory
                 - an ordinary checkout still spawns exactly one rsync whose destination is the shared workdir

## Wave 3

  t-9  Attached legs measure in their own tree
       files:    internal/mutation/launcher.go, internal/mutation/launcher_test.go, internal/mutation/launcher_scratch_test.go, internal/mutation/launcher_lock_test.go
       desc:     After taking the lock the launcher reaps, claims <run>-<adapter>, pushes with SyncPlan+verify and refreshes the seed; clear, run, restore and fetch all use that tree. Close removes it before releasing the lock. Scratch and the free-space probe stay on the granted workdir.
       covers:   c-2, c-6, c-12
       depends:  t-2, t-4, t-7
       contract: - no rsync destination, clear, tool or fetch path in a recorded run is the shared workdir: rewriting the shared tree mid-run (the suite running alongside) changes nothing the tool reads
                 - scratch stays BESIDE the granted workdir: if it is derived from the leg tree it lands under a directory containing .dross, and TestRemoteScratchIsBesideWorkdir fails (FindRoot walking up from t.TempDir() broke nine tests that way before)
                 - the free-space probe runs from the granted workdir: a full volume is refused even though the leg tree does not exist yet. If it cd's into the tree, the probe errors, reads as "cannot tell", and the refusal test fails
                 - Close order is scratch wipe, tree removal, lock release; the tree is removed after a tool failure, a failed push and a failed restore
                 - a failed tree removal is reported and does not fail a completed measurement
                 - gremlins and stryker legs of one verify use different directories under the same run id
                 - a local run spawns nothing new

  t-10 Dispatch and collect from the run's tree
       files:    internal/cmd/verify.go, internal/cmd/verify_detach_test.go, internal/cmd/verify_detach_tree_test.go, internal/cmd/verify_results_test.go
       desc:     Dispatch reaps, claims the run dir, pushes into its tree, spawns, records Tree. Collect fetches from workdir+Tree, or the shared workdir when Tree is empty. Writer and reader land together, because either alone fetches stale reports from the wrong place.
       covers:   c-1, c-6, c-11
       depends:  t-2, t-3, t-4, t-5, t-7
       contract: - a record with Tree fetches <wd>/<tree>/reports/…; one without (earlier dross) fetches <wd>/reports/…. Swapping the two fails TestCollectReadsTheTreeItWasDispatchedInto
                 - a push or prepare that fails removes the claimed directory and records nothing
                 - a spawn that fails with a TRANSPORT error may have started the job: one status read follows. Started → recorded; not started → removed; host silent → recorded as unconfirmed, so status and --cancel can still reach it. A remote-command failure still records nothing
                 - if recording fails after the spawn (a second terminal won the race), the job just started is cancelled; no unrecorded run is left on the host
                 - a reap that fails prints a warning and does not stop the dispatch
                 - the push destination is never the shared workdir

  t-11 Status and results tell dead from running
       files:    internal/cmd/verify.go, internal/cmd/verify_runstate.go (new), internal/cmd/verify_status_test.go, internal/cmd/verify_results_test.go
       desc:     One pure classifier (record + host status → scheduled | running | finished | dead(reason) | unconfirmed | gone), read by both verbs and later by dispatch.
       covers:   c-3, c-10, c-11
       depends:  t-5
       contract: - no exit code + verdict gone: status prints `failed` with "process is gone"; rebooted prints "host rebooted since it started". Both hold with state `scheduled` as well as `running`, and no ETA is printed
                 - `verify results` on the same two exits 12, names the reason and writes no artefact; with the old branch it exits 11 and the test fails
                 - an exit code present always wins over a dead process: finished, never failed-as-dead
                 - unconfirmed: status says the state can't be confirmed and shows the recorded state as recorded, never `failed`; `verify results` exits 13 (state unknown), not 12 and not 11
                 - a live run from an earlier dross still prints running with its ETA line
                 - an unreachable host still prints the recorded state, never dead

  t-12 Doctor and the suite name a stale holder as stale
       files:    internal/cmd/doctor.go, internal/cmd/test.go, internal/cmd/doctor_remote_test.go, internal/cmd/test_wait_test.go
       desc:     Doctor's own holder format string and the suite's alongside line honour Holder.Stale, and no cmd surface formats a holder without it.
       covers:   c-9
       depends:  t-6
       contract: - doctor on a busy lock with a stale record prints "stale" and no "held by"; it still counts no issue
                 - the alongside line says "another run (recorded holder … is stale)", never "still held by <dead run>"
                 - scheduledReason with a stale holder says it is waiting on the lock and marks the recorded holder stale, and a stale record carrying this run's own id is not reported as "starting"
                 - a live holder's three lines are unchanged

## Wave 4

  t-13 Reuse installed dependencies by lockfile
       files:    internal/mutation/depcache.go (new), internal/mutation/depcache_test.go (new), internal/mutation/launcher.go, internal/mutation/restore_test.go
       desc:     Before a Node restore, copy .deps/<key> into the leg tree and skip the install on a hit. Key = package manager + lockfile bytes + the tool's workdir, plus the host's node version. After a successful install, publish the tree's node_modules (and yarn's PnP files) to a temp dir and rename it into place. Go has nothing to restore; dotnet always runs its own no-op-when-current restore.
       covers:   c-12
       depends:  t-4, t-9
       contract: - second leg, same lockfile: the recorder sees no install command. One changed lockfile byte: it does
                 - an install that fails publishes nothing, so the next leg installs again
                 - a copy that fails part-way (disk full) removes the partial node_modules and falls back to the install; a partial tree measured as good fails the test
                 - a publish interrupted before the rename is never taken for a hit
                 - the cached copy is not linked to the leg's: a test writing into node_modules leaves the cache unchanged
                 - a monorepo tool workdir (`web`) with the lockfile at the repo root, and one with it in `web/`, each find their own lockfile; no lockfile found means install, never skip
                 - publishing a new key removes the previous one, so the cache holds one set per adapter and workdir

  t-14 Report packages that failed before their report
       files:    internal/cmd/verify.go, internal/remote/remote.go, internal/cmd/verify_detach_test.go, internal/cmd/verify_status_test.go, internal/remote/remote_test.go
       desc:     detachSequence appends one ledger line per package to the run dir: exit code, whether a report exists, whether it holds any killed/lived/timed-out mutant. StatusScript returns it; status reports failed packages by name and code, and results exits 12 for them.
       covers:   c-7
       depends:  t-10, t-11
       contract: - middle package exits 1 with no report, last exits 0: status says failed and names that package with exit 1; "finished (exit 0)" in the output fails the test
                 - a package that exits non-zero WITH a report (surviving mutants) is not a failure; nor is exit 0 with no report
                 - two failed packages are both named
                 - the sequence is run in real bash with a stub tool: the ledger holds the tool's own code, not that of the `[ -f ]` or grep that follows it
                 - a finished run with no ledger (earlier dross) reads as it does today
                 - an over-long or unprintable package label costs only its own line, not the whole status read
                 - a run still in progress with one failed package reads running, not failed

  t-15 Clean up after collect and cancel, even later
       files:    internal/cmd/verify.go, internal/cmd/verify_cleanup.go (new), internal/cmd/verify_cleanup_test.go (new), internal/cmd/survivor_drain.go, internal/cmd/verify_status_test.go
       desc:     Collect and cancel remove the run's host directory and the phase's parked reports through t-7's scripts. When the host does not answer, the removal is written to detached_cleanup and drained by the next dispatch, attached verify or drain on that host.
       covers:   c-5, c-6
       depends:  t-3, t-7, t-10
       contract: - collect removes the host directory only after tests.json and verify.toml are written; a collect that refuses (12/13) removes nothing
                 - a collect whose removal fails still succeeds, and the next dispatch sends that removal; without the owed entry the tree would read as "finished, not collected" for ever
                 - a cancel against a dead host drops the record and owes the cleanup; when drained, the cancel script's identity check still decides whether anything is signalled
                 - a record from an earlier dross cancels its process group and run directory, and never touches the shared workdir's sources
                 - an unconfirmed run's cancel prints that it may still be running, and does not say "cancelled"
                 - owed cleanup for host B is not sent to host A, and a failed drain never stops the verify
                 - collecting phase A leaves phase B's parked reports in place

## Wave 5

  t-16 Redispatch replaces a dead or uncollectable run
       files:    internal/cmd/verify.go, internal/cmd/verify_runstate.go, internal/cmd/verify_detach_test.go, internal/cmd/verify_results_test.go
       desc:     Dispatch asks the RECORDED host about an existing run and replaces only when the classifier says dead, gone, or finished-but-uncollectable (a failed package, or a non-zero exit with nothing measured). A collect that refuses for those reasons also marks the record failed, covering what only the parse can see.
       covers:   c-4
       depends:  t-3, t-10, t-11, t-14, t-15
       contract: - decision table, one row per state: scheduled, running, finished-collectable, unconfirmed and unreachable refuse before any push; dead, rebooted, gone, failed-package and no-measurable-report replace
                 - the replacement message names the old run id, its host and the reason
                 - the recorded host is asked, not today's grant: with the grant moved to B, a run alive on A still refuses
                 - the old record survives until the new run is accepted: a push or spawn failure leaves it exactly as it was
                 - two terminals replacing one dead run: the loser's swap fails and its job is cancelled
                 - a dead run's reports stay parked after the replacement; a finished-uncollectable run's directory is removed and does not displace parked ones
                 - a collect refused by a transport error does NOT mark the record failed

  t-17 Isolation proof across every syncing path
       files:    internal/cmd/fakehost_test.go (new), internal/cmd/verify_isolation_test.go (new)
       desc:     Test-only. A fake host that runs the real scripts in local bash and the real rsync argvs with `host:` mapped to a temp dir, with a stub gremlins and shims for setsid/flock where missing. No ssh, no grant.
       covers:   c-1, c-2, c-6
       depends:  t-8, t-9, t-10, t-15
       contract: - while a stub detached run is scheduled, and again while it is running, a `dross test` sync, a red-proof sync, an attached leg and a second phase's dispatch each push different content. The run's tree digest, state files and collected report are identical to a run left alone. Pointing any of them back at the shared workdir turns its own subtest red
                 - an attached leg whose stub tool pauses while a `dross test` push lands reports on the content it pushed
                 - after collecting, cancelling and closing every run in the scenario, .dross-runs holds only .seed and .deps
                 - an attached leg killed without Close (no cleanup ran) has its tree removed by the next dispatch, while a live sibling's stays

## Wave 6

  t-18 Document run trees and the new states
       files:    README.md, ARCHITECTURE.md, assets/prompts/_verify.detached.md, internal/cmd/options_docs_test.go, internal/cmd/verify_prompt_test.go
       desc:     Own tree per leg, the failed and unconfirmed states, replacement on --detach, parked reports, worktree pushes. The watcher advice and exit-code paragraph cover the new states. State the JS runner caveat: exclude `.dross-runs/**` from test globs.
       covers:   c-3, c-4, c-7, c-11
       depends:  t-16
       contract: - if the prompt stops saying that 12 includes a dead run and that 13 includes an unconfirmed one, the verify prompt test fails by name, because an agent would wait on a dead run or score an unknown one
                 - the README status row names `failed` with its reasons and "can't be confirmed"; the --detach row says a dead run is replaced and a live one refuses
                 - "there is no stale lock to clear" stays, beside the line on a stale recorded holder

## Coverage

- c-1  → t-2, t-4, t-10, t-17
- c-2  → t-9, t-17
- c-3  → t-1, t-5, t-11, t-18
- c-4  → t-3, t-16, t-18
- c-5  → t-1, t-7, t-15
- c-6  → t-3, t-7, t-9, t-10, t-15, t-17
- c-7  → t-14, t-18
- c-8  → t-2, t-8 (t-9 and t-10 use the same plan)
- c-9  → t-6, t-12
- c-10 → t-1, t-5, t-11
- c-11 → t-1, t-3, t-5, t-10, t-11, t-18
- c-12 → t-4, t-9, t-13

## Judgment calls

- Process identity: boot id + /proc start time, cmdline only for old records. Rejected pid + cmdline alone: a `tail` on the run's log that inherited the pid would match, and c-5 is about killing strangers.
- Evidence over order alone: liveness is probed before the exit code is read, and reap repeats that read. Rejected "retry the status on a suspicious answer": it narrows the race but does not close it.
- Seed is a hint, push is the authority: a checksum pass follows the seeded push. Rejected trusting the seed, since a concurrent `dross test` can rewrite the shared tree during the copy. Rejected hard links, which let one tree edit another.
- Host-side copying instead of rsync `--copy-dest`: the laptop's /usr/bin/rsync is openrsync (protocol 29). It lists the flag, but I did not verify that it forwards it to the host.
- Dependencies live in an immutable, keyed cache rather than the shared workdir's node_modules: a suite lane may be running `npm ci` there. Cost: one install per lockfile the first time after upgrade.
- Worktree .git is composed from the common dir plus the worktree's HEAD/index. Rejected a fresh depth-1 fetch (the red-proof's method): no history for tests that need it, and new object files to send every time.
- New `Tree` field beside an unchanged `Workdir`. Rejected storing the tree as Workdir: the in-flight warning compares Workdir to the grant, and the log fetch refuses a path above it.
- Cleanup that could not reach the host is recorded locally as owed. Rejected inferring it on the host: "finished, no record here" is indistinguishable from another clone's uncollected run, so the reaper must leave those alone.
- A transport error at spawn is followed by a status read. Rejected today's "failed start records nothing" for that one class, because the job may be running with nobody knowing.
- Only dead runs are parked; a finished-but-uncollectable run is deleted on replacement. Keeping it would displace the most recent dead run's reports, which the locked decision protects.
- A claimed tree with no state yet is left for 24 hours (host clock). Rejected reaping it at once (another dispatch may be mid-push) and never (a dispatch killed mid-push would leak a tree for good).
- `verify results` on an unconfirmable run exits 13, not 11: 11 is documented as "alive, wait", and a poller would wait for ever.
- t-10, t-11, t-14, t-15 and t-16 all edit verify.go. t-10 and t-11 share wave 3, and t-14 and t-15 share wave 4, because neither needs the other's output. Run each pair one after the other, not in parallel.
- t-17 is a test-only task. The per-task tests each prove one side; the criterion is about two commands at once, which no single task can own.
- Not fixed, flagged: run trees sit inside the shared workdir (locked), so a JS runner whose globs match dot-directories could pick up a live leg's test files during `dross test`, and Node can resolve a missing module from the shared node_modules. t-18 documents the exclude; dross cannot enforce it.
- Not fixed, flagged: with `remote_scratch_base` set, removeRemoteScratch compares against the default path and appears to refuse its own directory. It predates this phase; t-9 should keep that behaviour unchanged, and a quick task should take it.
