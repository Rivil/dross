Phase detached-run-resume — 7 tasks across 3 waves

The design in one paragraph. A run's log already holds every result, so a resume reads the log and
nothing else. The host adds two small things: a line naming each package as it starts, and a `ticks`
file with the log's size every 10 s. The log plus the ticks say which results were written before the
run's last two minutes, without timestamping any line. Finished files become an ordinary leg with the
dead run's tree, host and dispatch time, and go into the prior record that PlanCarry and MergeCarried
already work on. That gives c-4 (same re-measure rules), c-6 (a resumed run's plan already stores what
it carries) and c-9 (attached and detached share `planMeasureRun`) with no second planner.

Wave 1

  t-1  Record log-size ticks on the host
       files:    internal/remote/remote.go, internal/remote/runlog.go (new),
                 internal/remote/runlog_test.go (new), internal/remote/remote_test.go
       desc:     DetachScript starts a ticker beside the tool that appends the log's byte size to
                 `<run dir>/ticks` every 10 s. The ticker closes fd 9, ends within one interval when the
                 job's shell is gone, and is killed when the tool returns.
                 New RunLogScript/ParseRunLog return a run's ticks and its whole log in one ssh call.
       covers:   c-3, c-5
       contract:
         - if the ticker stops recording the log's size, a FakeHost run whose tool writes for several
           intervals (interval shortened in the test) has fewer than two growing ticks and the test fails
         - if the ticker outlives its job (shell killed with -9, or a normal end), StatusScript still
           reports GroupLeft after one interval and the test fails; `--detach` would refuse such a run
         - if the ticker inherits the lock's fd, a second leg cannot take the host lock right after the
           tool exits (needs a real flock: NeedFlock)
         - if starting or killing the ticker replaces `$?`, a tool that exits 7 no longer leaves `7` in
           the exit file
         - if ParseRunLog confuses "no ticks file" (an earlier dross) with an empty one, or takes a
           shell banner for log text, its table test fails
       depends_on: —

  t-2  Read finished files from a run's log
       files:    internal/mutation/gremlins_log.go (new), internal/mutation/gremlins_log_test.go (new),
                 internal/cmd/verify.go (detachSequence only), internal/cmd/verify_isolation_test.go
       desc:     detachSequence prints a line naming the package (quoted) before each step.
                 New `(*Gremlins).CollectLog(files, log, ticks, endedCleanly)` turns the log lines of each
                 package into the same raw report Collect parses, and returns a Report plus the finished
                 files: those whose results equal the sites in g.Source's text, or whose package printed a
                 completion summary that matches its lines. A file with no sites is finished once its
                 package's coverage was gathered.
                 A file is unfinished when any of its results ends past the size recorded 12 ticks before
                 the end. The end is the package's own for a package that did not complete, and the run's
                 for the whole log when the run died or exited non-zero.
       covers:   c-1, c-2, c-3, c-7
       contract:
         - if a file missing one mutant's line (interleaved with a complete sibling) counts as finished,
           the test on a package cut off partway fails
         - if the final window is ignored, a file whose last KILLED line falls inside it is returned as
           finished and the test fails; the same file with every line before the window must be returned
         - if the window covers only the unfinished package, a package that completed with its summary
           inside the dead run's last 12 ticks is kept and the test fails
         - if fewer than 13 ticks are read as "everything is settled", a run that died in its first two
           minutes returns a finished file and the test fails
         - if packages are told apart by anything but the marker, two packages that both hold a
           `verify.go` swap results and the test fails
         - if CollectLog and Collect drift, one package's results given as log lines and as JSON
           (NOT COVERED, TIMED OUT, NOT VIABLE and a const-line survivor included) stop giving equal
           Reports
         - if detachSequence drops or misplaces the marker, TestSequenceRecordsEveryPackage's log no
           longer names all three packages in order
       depends_on: —

  t-3  Give each file row its host
       files:    internal/verify/filerecord.go, internal/verify/filerecord_test.go,
                 internal/verify/merge.go, internal/verify/merge_test.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       desc:     FileResult gains `measured_on` (omitempty), set from the leg's host in NewLeg. A carried
                 row without one takes its leg's when it is merged, before the legs' hosts are joined.
                 New `WithResumed(prior, verdict, legs)` returns the record and verdict to plan from:
                 the usable prior, or an empty record when there is none, with legs added to
                 LastMeasured.
       covers:   c-2, c-4, c-6, c-11
       contract:
         - if a row loses its host in a merge, a record joined from helicon and anachryon rows no longer
           shows each file's own host and the merge test fails
         - if a tests.json row without the field stops falling back to its leg's host, or the row is no
           longer omitted when empty, TestLegacyTestsJSONRoundTrips or the new fallback case fails
         - if a resumed leg can beat a newer row, WithResumed over a prior measured after the dead run's
           dispatch plans the older result and the test fails
         - if a missing or mismatched tests.json/verify.toml still refuses everything, PlanCarry over
           WithResumed(nil, nil, legs) carries nothing and the test fails
         - if resumed legs skip PlanCarry's rules, a finished file whose existing test was edited after
           the dead run's tree is carried and the test fails
       depends_on: —

  t-4  Keep a failed run's log and reports
       files:    internal/cmd/verify_replace.go, internal/cmd/verify_replace_test.go,
                 internal/localstore/store.go (comments on Retained/RetainedRun)
       desc:     runToReplace marks failed runs as kept, like dead ones, so recordDispatch retains them
                 instead of deleting them. A failed run keeps its tree in place (its reports are in it);
                 the drop by run id at collect or cancel already removes the tree with the run directory.
                 An uncollectable run is still deleted.
       covers:   c-7
       contract:
         - if replacing a failed run deletes its log or a finished report, the FakeHost test that
           dispatches over it finds them gone and fails
         - if they outlive the phase's use for them, the same test's collect, and separately its
           `--cancel`, leaves the failed run's tree or run directory on the host and fails
         - if an uncollectable run becomes retained, its row in TestWhatAReplacedRunLeaves fails
       depends_on: —

Wave 2 (depends t-1, t-2, t-3)

  t-5  Resume dead and failed runs when planning
       files:    internal/cmd/verify_resume.go (new), internal/cmd/verify_resume_test.go (new),
                 internal/cmd/verify_carry.go, internal/cmd/verify.go
       desc:     Before planMeasureRun, look at the phase's recorded run: judgeRun, then the log through
                 remote.ExecScript, then CollectLog with Source reading the dispatched tree.
                 The legs to resume are the finished files, via NewLeg with the record's host, tree,
                 commit, dispatch time and settings, plus the files the run's own plan carried.
                 They go through WithResumed, so r.prior and the next dispatch's plan both hold them.
                 Prints `resuming run <id> (<why>): reusing N file(s), measuring M`, or
                 `not resuming run <id>: <reason>`. Skipped for --skip-mutation. measuredOn takes a
                 carried row's own host first.
       covers:   c-1, c-2, c-4, c-5, c-6, c-7, c-8, c-9
       contract:
         - if finished files are dispatched again, a run that died with a.go and b.go finished and c.go
           partial is re-dispatched with more than c.go in its argv and plan, and the test fails; the
           same test runs for a failed package and for a run cut short
         - if a resumed collect differs from one uninterrupted run, the two tests.json files (compared
           after dropping per-row tree/time/host/carried, and generated_at) stop matching; the reused
           rows are asserted separately to hold the dead run's tree, dispatch time and host
         - if a second death loses the first run's files, a chain of two dead runs re-dispatches a file
           the first one finished and the test fails
         - if a code change is ignored, an edited finished file or one whose package's test was edited
           is missing from the argv, or an untouched one is in it, and the test fails
         - a table over fallback reasons fails if any row stops printing its own reason or plans
           differently from the same verify with no recorded run: no file finished, log unreadable, host
           unreachable (attached), no ticks file or no plan (earlier dross), something it started still
           running, `--full`
         - if an attached `dross verify` ignores the dead run, its adapter is handed a finished file and
           the test fails
         - if the ETA counts reused files, the resuming dispatch's gremlins block shows their mutants and
           the test fails
       depends_on: t-1, t-2, t-3

Wave 3 (depends t-5)

  t-6  End a reused run once its record is written
       files:    internal/cmd/verify_cleanup.go, internal/cmd/verify_cleanup_test.go,
                 internal/cmd/verify.go, internal/cmd/verify_resume_test.go
       desc:     Extract the end of collectDetachedFrom (note leftovers, clear the record by run id, drop
                 the directories) into one helper. The path that writes the record here calls it after
                 finishVerify when a run was resumed: attached verify, and `--detach` with nothing left
                 to measure.
       covers:   c-9, c-10, c-11
       contract:
         - if `--detach` over a run that finished every in-scope file still dispatches, the spawn seam
           records a script, or tests.json/verify.toml are missing, and the test fails
         - if the run is not ended, local.toml still names it, or the FakeHost still has its run
           directory or tree, after an attached verify that reused it, and the test fails
         - if the record is cleared when finishVerify fails before writing, a verify that cannot save
           tests.json loses the run and the test fails; a board failure after the write must still end it
         - if another dispatch replaced the run meanwhile, the helper must leave that record alone
           (existing TestLateCollectLeavesTheReplacement, plus the attached case)
         - if an ended run is reused, a second verify after the first asks the host for its log and fails
           the test
       depends_on: t-5

  t-7  Say what a dead run finished
       files:    internal/cmd/verify.go, internal/cmd/verify_status_test.go,
                 internal/cmd/verify_results_test.go, assets/prompts/_verify.detached.md,
                 assets/testdata/prompt_instructions.txt, internal/cmd/prompt_expand_test.go, README.md
       desc:     For a dead or failed run, status and results print `finished N of M in-scope files —
                 dross verify <phase> --detach resumes it`, from t-5's reader, or the reason nothing can
                 be reused. The prompt's exit-12 entry and the README's --detach row say the dispatch
                 resumes the run.
       covers:   c-7, c-8
       contract:
         - if either command stops reading the log, the shared table over dead, rebooted, failed-package
           and cut-short runs no longer shows `2 of 3` with the `--detach` command and fails
         - if an unreadable log breaks the listing, status over two runs, one with an unreadable log, no
           longer prints both states and the reason, and fails
         - if results' exit code changes from 12 for these runs, the existing results test fails
         - if status goes through the rsync spawn seam, the exec-consent audit fails (status takes no
           grant; the reader must use remote.ExecScript)
         - if the prompt still tells the agent that a new dispatch starts the leg over, the assertion on
           its exit-12 text fails
       depends_on: t-5

## Coverage

- c-1 → t-2, t-5
- c-2 → t-2 (same report as Collect), t-3 (host per row), t-5 (end to end)
- c-3 → t-1, t-2
- c-4 → t-3, t-5
- c-5 → t-1 (tells an earlier dross's run apart), t-5
- c-6 → t-3, t-5
- c-7 → t-2, t-4, t-5, t-7
- c-8 → t-5 (dispatch lines and ETA), t-7 (status, results)
- c-9 → t-5, t-6
- c-10 → t-6 (on t-5's plan)
- c-11 → t-3 (newest result wins), t-6 (run ended and cleaned up)

11 of 11 covered. Locked decisions: per_file_host → t-3; finished_file_source → t-2;
failed_run_retention → t-4.

## Judgment calls

- Read completed packages from the log too, not from their JSON reports. Rejected fetching both: the log holds the same status, type and position per mutant, one source needs one parser, and a report cannot show which results fell in the final moments. Effect on c-5: missing reports alone no longer block a resume; a missing log does.
- Final moments = the last 12 ticks of log size (about 2 minutes). Rejected a timestamp on every log line: it needs a pipe around gremlins (exit code via PIPESTATUS) and changes the log people read. Two minutes is chosen to exceed systemd's default 90 s stop timeout.
- Applied the window to a failed package's end as well as to a dead run's. Rejected dead runs only: a package killed for memory can also log false kills. Cost: up to two minutes of real results per failure.
- Anchored the window on the last tick, not the last result. With the last result as anchor, the newest file would always look suspect and c-10 could rarely be met.
- A file counts as finished on its package's completion summary, or on an exact match with the predicted sites. Rejected the exact match alone: a repo that turns gremlins operators on or off in config would never match and would lose even its completed packages.
- Put resumed results into the prior record. Rejected a separate resume plan and merge: carry, merge, freshness rules and the stored dispatch plan then apply unchanged.
- c-6 comes from the second run's stored plan, not from reading retained runs on the host. So nothing in this plan reads the Retained slot; it is kept only because dead_run_retention and failed_run_retention are locked. One slot stays enough.
- A failed run's tree stays on the host until collect or cancel. Rejected teaching the sweep to move its reports: more shell for some disk space.
- `--detach` with the recorded run's host unreachable prints the reason and still refuses, as runToReplace does today, because the run may be alive. Rejected dispatching anyway: it would leave an untracked live run. c-5's "falls back" then holds for attached verify, and for a host that is lost after it reported the run dead. The judge should confirm this reading with the user.
- A run that finished but was refused at collect ("uncollectable") is not resumed. c-7 names failed runs only.
- Reused rows keep the dispatch time as measured_at, as collected rows do today. Rejected a per-file time from the ticks: no criterion asks for it.
- t-4 is small but stays separate: it shares no code with the resume path and serves a locked decision by itself.
- t-6 and t-7 both edit internal/cmd/verify.go in different functions. They need no output from each other, so they share a wave; run them one after the other.
- No ARCHITECTURE.md task: no criterion needs it.
