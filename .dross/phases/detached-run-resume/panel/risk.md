# Plan draft — RISK lens

Phase detached-run-resume — 13 tasks across 6 waves

Each task owns one family of failure. The tests for that failure live in that task and nowhere else.

| Failure that would make a resume lie or lose work | Owner |
|---|---|
| The instrumentation itself harms a run (keeps the host lock, outlives the run, eats an exit code) | t-1, t-5 |
| The log is misread (torn line, NULs, forged marker, two files called `x.go`) | t-1 |
| A half-measured file passes as finished; a shutdown kill passes as a real kill | t-4 |
| A result loses its host, or gets the wrong one, when legs are joined | t-2 |
| A stale result beats a newer one, or skips the normal re-verify rules | t-6 |
| A failed run's evidence is deleted before anyone reads it | t-3, t-7 |
| Evidence is unreachable, old or unreadable and verify stops, or goes quiet about it | t-8 |
| The plan is made from one run and the dispatch replaces another | t-9 |
| The user is told "resumes" when it will not | t-10 |
| A spent run is reused, or a live one is deleted | t-11 |
| Resumed record differs from an uninterrupted one | t-12 |

## Wave 1

```
t-1  Define a timed, run-tagged log format
     files:    internal/mutation/gremlins_log.go (new), internal/mutation/gremlins_log_test.go (new)
     desc:     One file holds both the shell text that writes the format and the Go that reads it. Lines are
               `dross-log/1 <run id> start|end|beat <host epoch> ...`; start and end name the package, end adds its
               exit code and whether it reported. A beat comes every 10s from a background loop that writes to the
               log's own stdout, so gremlins is not piped. The reader returns per-package sections with each result
               line's position between marks, and says when the log has no marks at all.
     covers:   c-1, c-3, c-5
     contract:
       - the rendered shell is run by real bash around a stub tool and read back: package, exit code, report yes/no
         and the order of results all survive; a package path with a space and a quote survives too
       - the stub's exit code reaches `$?` unchanged with the beat loop running; piping the tool would fail this
       - the beat loop holds no copy of fd 9: with the parent killed by SIGKILL, a lock taken on fd 9 is free at
         once. Dropping `9>&-` fails this
       - after the sequence ends, or its shell is SIGKILLed, no beat process is left within one interval
       - a tool line that looks like a mark but carries another run id, or none, opens and closes no section
       - `pkg/x.go` and `other/x.go`, both logged as `x.go`, come back as two different files
       - a torn last line, a block of NULs and an ANSI-coloured result line each drop that line only, never shift a
         status onto another mutant
       - the real log verify-reverify-changed-files-...log's shape (lock lines, no marks) reads as "no marks", not
         as an empty run
     depends:  —

t-2  Record the measuring host per file
     files:    internal/verify/filerecord.go, internal/verify/merge.go, internal/cmd/verify_carry.go,
               internal/verify/filerecord_test.go, internal/verify/merge_test.go,
               internal/cmd/testdata/pathfence_scan/not_paths.txt
     desc:     FileResult gains `measured_on`; NewLeg stamps it. When a leg is cut out of an older record, a row
               without the field takes its leg's host if that names exactly one machine, before any join can blur
               it. One accessor answers "which host" and measureRun.measuredOn uses it.
     covers:   c-2
     contract:
       - joining a helicon leg and an anachryon leg keeps each row's own host; copying the joined leg's
         "helicon, anachryon" onto a row fails
       - a tests.json without the field loads, reads as the leg's host and carries as before; a row from a leg that
         already names two hosts stays unstamped instead of guessing
       - carrying a row a second time from a third host does not change its measured_on
       - a reused Stryker report's rows carry no measured_on: nobody recorded where it was measured
       - no existing JSON key of FileResult or LanguageRun changes name or disappears (one-way door)
     depends:  —

t-3  Keep an ended run's reports, drop its tree
     files:    internal/remote/treesweep.go, internal/remote/treesweep_test.go
     desc:     A script for one named run that moves its finished reports into its run directory (existing
               `__dross_keep`), then removes its tree. Needed because the sweep keeps by "dead" only: a failed run has
               an exit code, so today its tree either stays for good or goes with the reports.
     covers:   c-7
     contract:
       - on a run with an exit file and a failed package: finished reports and the log are in the run directory, the
         tree is gone, and the failed package's `.exit` came along without a report
       - a report with no `.exit` beside it is not kept: it may be cut short
       - a report that cannot be moved leaves the tree in place and exits non-zero; removing it anyway fails
       - run while something in the run's process group is alive, it changes nothing
       - run twice, the second succeeds and loses nothing
       - an id with `..` or a slash is refused with no script returned
     depends:  —
```

## Wave 2

```
t-4  Judge which files a log finished
     files:    internal/mutation/gremlins_salvage.go (new), internal/mutation/sitecount.go,
               internal/mutation/gremlins_salvage_test.go (new),
               internal/mutation/testdata/sitecount/edges-scoped.gremlins.log (new)
     desc:     Pure function: parsed log + steps + expected mutants per file + "was the run cut short" in; a Report of
               the finished files and a reason per unfinished one out. A file is finished when each expected
               (op, line, column) has exactly one trusted result in every step that covers it. A cut-short run's last
               3 minutes, measured back from its last mark across package borders, are not trusted; neither is the
               tail of a package that ended without a report. Rows go through the existing toReport, re-prefix and
               dropInapplicable. sitecount.go exports the bytes-based count so sources can come from a git tree.
     covers:   c-1, c-3, c-7
     contract:
       - of 12 expected mutants, 11 logged is unfinished and 12 is finished; a NOT VIABLE line counts as a result, a
         SKIPPED one does not
       - a result one second inside the window makes its whole file unfinished although the file's other results are
         hours old; the last mark before the window is the cut, so an untimed line is never given the benefit
       - a package that closed WITH a report inside the window is distrusted the same way: its report is no way round
         the rule
       - a run that failed but reached its end has no run-wide window: only the failed package's own tail is dropped
       - a host clock that steps back between two marks can shrink what is reused, never grow it
       - one result for a mutant nobody expected rejects that whole package, naming the position; so does the same
         mutant logged twice for that file
       - with a project gremlins config in the measured tree the expected mutants are unknown: only packages that
         closed with a report count
       - after a gremlins `ERROR` line (a mutation not applied or not rolled back) nothing more of that package is used
       - a file with no mutants is finished once its package closed with exit 0 or has a trusted result, and not when
         its package never ran
       - whole-package mode, `./a` and `./a/b` both covering a/b/f.go: finished in one step only is unfinished; in
         both, the counts are the sum a normal collect gives
       - log and JSON recorded from one real gremlins v0.6.0 run give identical Reports, field by field
     depends:  t-1

t-5  Write the marks from the detached sequence
     files:    internal/cmd/verify.go, internal/cmd/verify_detach_test.go, internal/cmd/verify_log_test.go
     desc:     detachSequence takes the run id and wraps each package in t-1's marks, with the beat loop around the
               whole. collectHostLog leaves the beats out of the copy a person reads.
     covers:   c-1, c-3
     contract:
       - a sequence run for real with a stub gremlins leaves a log t-1's reader accepts, one section per step, in
         order; the exit and packages files are byte-identical to today's
       - a failing first package still closes its section with its own code, and the second still runs
       - a failed `cd` into the tree starts no beat loop and still exits 1
       - `__c=$?` stays directly behind the tool's argv; a mark written between them fails
       - the local verify log of a 100-beat host log has no beat line and every result line
     depends:  t-1

t-6  Plan with a dead run's results, newest wins
     files:    internal/verify/carry.go, internal/verify/carry_test.go
     desc:     CarryInput gains the salvaged legs. They join the prior record as extra results, so every existing rule
               (tree diff, tests, settings, ranges, ignored files) judges them unchanged. The record being absent or
               unusable no longer rules out the salvage; `--full` and "no current tree" still rule out everything. An
               exported function returns the combined prior for the merge.
     covers:   c-4, c-9, c-11
     contract:
       - one table (source edited, test edited, test added with and without survivors, testdata, go.mod, settings,
         base moved, file ignored, tree gone) gives the same files and the same reasons whether the result came from
         tests.json or from a dead run
       - with no tests.json at all, salvaged files are carried and the rest say "it has no earlier result"
       - a tests.json row measured after the dead run wins; on equal times tests.json wins
       - that newer row wins even when tests.json is unusable (verify.toml missing): the file is then measured, and
         the dead run's older result is not brought back
       - a dead run's row with no tree is measured again, never carried
       - `--full` carries nothing from it; combining changes neither input
     depends:  t-2

t-7  Retain failed runs, replace known-dead ones
     files:    internal/cmd/verify_replace.go, internal/cmd/verify_replace_test.go
     desc:     A failed or uncollectable run is retained like a dead one, through t-3's script. A run the host has once
               shown to be over, with nothing of it still running, is stamped so in its record's existing `state`; an
               unreachable host then no longer blocks replacing it.
     covers:   c-5, c-7
     contract:
       - replacing a failed run leaves its id in the new record's Retained, runs the keep script and never DropScript
         for it; the reports it was itself keeping are dropped
       - a sweep between the replacement and the collect does not remove the retained directory
       - collect and `--cancel` of the new run remove the retained failed run as well
       - keep script fails or host is down: dispatch succeeds, a warning names the run, the directory stays on record
       - seen dead, host now unreachable: replaced. Never seen dead, host unreachable: still refused, record untouched
       - dead with its tool still running is not stamped, and refuses as today
     depends:  t-3
```

## Wave 3

```
t-8  Read a dead or failed run's results
     files:    internal/cmd/verify_salvage.go (new), internal/cmd/verify.go, internal/cmd/verify_salvage_test.go (new)
     desc:     salvageRun(record) -> {legs, finished files, reason}. Judges the state with judgeRun, opens the plan,
               fetches the log through the audited detachFetchLog, counts expected mutants from the DISPATCHED tree,
               calls t-4, and builds the leg through one helper shared with the collect. Rows a run was told to reuse
               come out of its own plan. It never returns an error that stops verify: every failure is a reason.
     covers:   c-1, c-5, c-6, c-7
     contract:
       - expected mutants come from the measured tree: a mutant added to a.go in the work tree after dispatch does
         not make a.go unfinished, and deleting a.go here does not lose it
       - one row per cause gives no legs, a distinct one-line reason and exit 0 from the caller: log missing, log
         empty, log without marks ("dispatched by an earlier dross"), plan missing or invalid, measured tree gone,
         connection lost during the fetch, died before any package, no file finished
       - reports gone but log intact still salvages; log gone with reports intact does not
       - a run told to reuse b.go that dies at once still yields b.go with its first tree, time and host, even with
         its log unreadable; a file it held but was not told to reuse is not offered
       - a file in both (reused by plan, then found in the log) counts once
       - running, scheduled, finished, unconfirmed, gone, and dead-but-something-still-running yield nothing and no
         log fetch
       - the leg it builds equals the one a collect builds from the same results, whole_file reasons and settings
         fingerprint included; rows carry the dispatch time and the record's host, not today's grant
     depends:  t-2, t-4
```

## Wave 4

```
t-9  Resume from the recorded run in verify
     files:    internal/cmd/verify_carry.go, internal/cmd/verify.go, internal/cmd/verify_replace.go,
               internal/cmd/verify_resume_test.go (new)
     desc:     planMeasureRun salvages the phase's recorded run and hands it to t-6, for `--detach` and attached alike.
               The combined prior goes into the dispatch plan, so the next run holds what this one reused. Verify
               prints the run it resumes with both counts, or why it does not. A dispatch replaces only the run it
               planned from.
     covers:   c-1, c-4, c-5, c-6, c-8, c-9, c-10
     contract:
       - run dies with a.go of a.go/b.go finished: `--detach` with no flag dispatches b.go only, and the script names
         a.go only in --exclude-files
       - attached verify after the same death measures b.go only and records the same files
       - a.go edited since: both are dispatched and the reason is the normal "it changed since it was measured"
       - every file finished: nothing is spawned, no host grant is asked for, tests.json and verify.toml are written
       - run 1 finishes a.go, run 2 finishes b.go and dies, run 3 dispatches c.go only, with run 1's host switched off
       - prints "resumes <run id>: reusing 1 file(s), measuring 1" and an ETA equal to that of b.go alone; a fallback
         prints "not resuming <run id>: <reason>" exactly once and then today's plan
       - `--full` and `--skip-mutation` contact no host to salvage; `--full` prints its reason
       - the record is replaced by another dispatch between planning and dispatching: this one refuses, naming both
         runs, and pushes nothing
       - an unreadable log does not stop an attached verify or a dispatch
       - a package measured in part by the resumed run records no timing rate
     depends:  t-6, t-7, t-8

t-10 Report resumable progress in status and results
     files:    internal/cmd/verify.go, internal/cmd/verify_status_test.go, internal/cmd/verify_results_test.go
     desc:     For a dead or failed run both commands salvage and say "finished N of M in-scope files; `dross verify <p>
               --detach` resumes it", or that nothing can be reused and why. Results reuses its one log fetch for both.
     covers:   c-8
     contract:
       - dead with 3 of 5 finished: both commands say 3 of 5 and name the command; files held from an earlier run are
         included in the 3
       - nothing reusable: the reason is printed and the word "resumes" is not
       - dead with its tool still running does not promise a resume that `--detach` would refuse
       - all finished: says so and that nothing is left to measure
       - a log that cannot be fetched costs only that line: state, the other listed runs and exit codes 12 and 0 stand
       - a running or scheduled run triggers no log fetch
       - neither command writes tests.json, verify.toml or the run's plan
     depends:  t-8
```

## Wave 5

```
t-11 Retire a reused run once recorded
     files:    internal/cmd/verify.go, internal/cmd/verify_cleanup.go, internal/cmd/verify_cleanup_test.go
     desc:     After an attached or nothing-to-dispatch verify that reused a recorded run has written its two files, the
               run's directories are noted as leftovers, its record is cleared by run id, and the host is cleaned. The
               order is the collect's: write, note, clear, drop. A detached resume retires through its collect.
     covers:   c-11
     contract:
       - after the write, local.toml has no run for the phase, the drop script ran for it and for what it retained,
         and a second verify carries from tests.json without contacting the host about it
       - the write fails: record and host directories are untouched, and the next verify reuses the run again
       - the board update fails after the write: the run is retired anyway and exit 16 comes back
       - host down after the write: record cleared, directory noted as a leftover, verify still succeeds
       - another dispatch took the record while this verify ran: the new run and its Retained are left alone, with a
         warning
       - a verify that reused nothing from the run (`--full`, `--skip-mutation`, host unreachable) leaves it alone
       - the attached gremlins leg fails after salvage: the reused results are in last_measured before the run goes, so
         the next verify still carries them
     depends:  t-9

t-12 Prove resumed equals uninterrupted
     files:    internal/cmd/verify_resume_equal_test.go (new)
     desc:     Differential test on one repo and one stub gremlins that prints result lines and writes reports: measured
               once straight through, and once with a death at each interesting point, then resumed and collected.
     covers:   c-2, c-3
     contract:
       - for death in coverage, mid-file, between files, between packages and after the last report, tests.json and
         verify.toml match the uninterrupted ones except `carried`, times and hosts; score, counts and each survivor's
         line, column, lifecycle and placement are compared
       - each reused row has the dead run's tree, dispatch time and host; each re-measured row the second run's
       - dead on helicon, resumed on anachryon: rows name one host each and the record names both
       - the stub reports KILLED for a true survivor in the run's last seconds: the final record has the survivor.
         Setting the window to 0 fails this
       - two deaths before the collect give the same record as one
     depends:  t-5, t-9
```

## Wave 6

```
t-13 Document resume and its limits
     files:    assets/prompts/_verify.detached.md, assets/testdata/prompt_instructions.txt,
               internal/cmd/verify_prompt_test.go, README.md, ARCHITECTURE.md
     desc:     The `12` branch now says: dispatch again, finished files are reused. States what is measured again (last
               minutes, changed files), when it falls back, that `--cancel` throws the finished files away, and how a
               record is retired. ARCHITECTURE: failed_run_retention and the log format.
     covers:   c-5, c-8
     contract:
       - every status, results and dispatch phrase the partial quotes is checked against the function that prints it, so
         rewording either side fails
       - the partial no longer says a dead or failed run's work is lost, and warns that cancel discards it; removing
         the warning fails the prompt test
       - the prompt instruction snapshot lists the changed sentences
     depends:  t-10, t-11
```

## Coverage

- c-1 → t-1, t-4, t-5, t-8, t-9
- c-2 → t-2, t-12
- c-3 → t-1, t-4, t-5, t-12
- c-4 → t-6, t-9
- c-5 → t-1, t-7, t-8, t-9, t-13
- c-6 → t-8, t-9 (chain proven end to end in t-12)
- c-7 → t-3, t-4, t-7, t-8
- c-8 → t-9 (dispatch), t-10 (status, results), t-13
- c-9 → t-6, t-9
- c-10 → t-9
- c-11 → t-6 (never beats a newer result), t-11 (run is over)

All 11 of 11 covered.

## Judgment calls

- **Times:** chose beat lines on the log's shared stdout; rejected piping gremlins through a timestamper, which puts a process between the tool and its exit code and kills the run by SIGPIPE if it dies.
- **What "final moments" is:** chose a 3 minute window back from the last mark, by position in the log; rejected "the last N results", which with 16 workers and minute-long tests says nothing about time. systemd gives processes 90s to stop, so 3 minutes covers a slow shutdown.
- **Window and finished packages:** chose to apply it to packages that did report as well; rejected trusting a report outright, because tests killed by the shutdown are in it as KILLED.
- **Evidence:** chose the log as the only source of what was measured; rejected joining it with the JSON reports. The log holds every row the report does, and reports add a second location (tree or run directory), a race with the sweep and a truncation case. Reports are still kept, as locked. Consequence: missing reports alone do not force the c-5 fallback, a missing log does.
- **Expected mutants:** chose exact (op, line, column) from the dispatched tree; rejected comparing counts, and rejected the plan's `sites` map, which holds counts only. A count matches by accident when one line is lost and a stray one gained.
- **Doubt inside a package:** chose to reject the whole package on one unexpected mutant; rejected dropping only that line, because it means the counter and gremlins disagree about that package.
- **c-6:** chose to read reused rows from the dead run's own plan in local.toml; rejected chaining retained runs on hosts. One Retained slot is then enough, and the first host may be gone.
- **Where salvage enters:** chose extra results for the existing planner; rejected a separate resume planner, which would drift from the normal re-verify rules c-4 is defined by.
- **Unreachable host on `--detach`:** chose to keep refusing when the run was never seen dead, since it may be running and a second one would race it; rejected falling back blindly. A run already seen dead can be replaced (t-7). Attached verify always falls back.
- **Uncollectable runs:** chose to treat them as failed; rejected leaving them deleted on replace, because their log can be complete.
- **Retiring:** chose to retire only after a verify that reused the run has written its record; rejected retiring after any verify, which would throw away hours of results because a host was briefly down.
- **Collect over a newer verify:** left as it is. A collect still replaces a record made while its run was out, because its verdict names the dispatched tree and an existing test pins that. c-11's "newer wins" is enforced when a dead run is planned from.
- **Granularity:** split log format, judging and fetching into three tasks (t-1, t-4, t-8); rejected one "salvage" task. The first two are pure and test in internal/mutation in seconds instead of in internal/cmd.
