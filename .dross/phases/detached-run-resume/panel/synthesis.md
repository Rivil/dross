# Synthesis: detached-run-resume

## Scores

| Dimension | Draft | Score | Why |
|---|---|---|---|
| Criteria coverage | risk | 5/5 | 11 of 11. The only draft that lets a run already seen dead be replaced once its host is gone (c-5), and the only one that handles a newer row in an unusable tests.json (c-11). |
| Criteria coverage | mvp | 4/5 | 11 of 11. It says c-5 holds for a host lost after it reported the run dead, but `runToReplace` refuses on any status error and no task changes that. |
| Criteria coverage | verification | 4/5 | 11 of 11. The run-wide final-moments cut applies only when the run "died", so a run cut short with an exit code (a killed sequence shell records 137 or 143) escapes c-3. |
| Test-contract specificity | risk | 5/5 | Names the breaking edit in most lines (dropping `9>&-`, a write between argv and `__c=$?`, window set to 0). Uses a log and JSON recorded from one real gremlins run as the oracle. |
| Test-contract specificity | mvp | 4/5 | Consistent "if X, then test Y fails" form. t-5 packs seven end-to-end behaviours into one contract. |
| Test-contract specificity | verification | 5/5 | Sharp boundaries (119 s against 121 s, truncation at every frame) and names the existing tests each change must update. |
| Granularity | risk | 4/5 | Log format, judging and fetching are separate, and the first two test in seconds. t-8 and t-9 are large. |
| Granularity | mvp | 2/5 | t-5 fetches, salvages, plans, prints and wires both paths for eight criteria. t-2 spans two layers, and t-7 has 7 files across code, prompt and README. |
| Granularity | verification | 4/5 | Even sizes. t-1 has 5 files, and t-10 joins the attached path to retiring the run. |
| Wave correctness | risk | 4/5 | Right as drawn. t-8 would fail a later wave, though: it reads the log through `detachFetchLog`, and t-10 calls it from the ungated `verify status` (disagreement 15). |
| Wave correctness | mvp | 4/5 | Shortest graph and valid. t-6 and t-7 share `verify.go` in one wave, which it says. |
| Wave correctness | verification | 4/5 | Valid. The attached path waits a wave behind detach although both share one `planMeasureRun` call made before the `if detach` branch. |

**Skeleton: risk.** It has the most complete failure coverage, and its pure logic sits where tests are fast. Its one factual error is fixed by a graft that both other drafts contain.

## Merged plan

Phase detached-run-resume: 14 tasks across 6 waves

### Wave 1

```
t-1  Define a timed, run-tagged log format                                   [risk, parser rows from verification]
     files:      internal/mutation/gremlins_log.go (new), internal/mutation/gremlins_log_test.go (new)
     desc:       One file holds the shell text that writes the format and the Go that reads it. Marks are
                 `dross-log/1 <run id> start|end|beat <host epoch> ...`; start and end name the package, end adds its
                 exit code and whether it reported. A background loop writes a beat every 10s to the log's own stdout.
                 The reader returns per-package sections with each result line's place between marks, and says when a
                 log has no marks.
     covers:     c-1, c-3, c-5
     depends_on: -
     contract:
       - The rendered shell, run by real bash around a stub tool, reads back with package, exit code, report yes/no and
         result order intact. A package path with a space and a quote survives.
       - The stub's exit code reaches `$?` unchanged with the beat loop running; piping the tool fails this.
       - With the parent killed by SIGKILL, a lock taken on fd 9 is free at once; dropping `9>&-` fails this.
       - After the sequence ends, or its shell is SIGKILLed, no beat process is left within one interval. Otherwise
         StatusScript reports GroupLeft and `--detach` refuses the run.
       - A tool line that looks like a mark but has another run id, or none, opens and closes no section.
       - `pkg/x.go` and `other/x.go`, both logged as `x.go`, come back as two files.
       - A torn last line, a block of NULs and an ANSI-coloured result each drop that line only.
       - `NOT COVERED`, `TIMED OUT` and `NOT VIABLE` parse as two-word statuses; lock and holder lines yield no mutant.
       - An excerpt of the real 2026-12-20 log reads as "no marks", never as an empty run.

t-2  Record the measuring host per file                                      [risk+mvp+verification]
     files:      internal/verify/filerecord.go, internal/verify/merge.go, internal/cmd/verify_carry.go,
                 internal/verify/filerecord_test.go, internal/verify/merge_test.go,
                 internal/cmd/verify_carry_test.go, internal/cmd/testdata/pathfence_scan/not_paths.txt
     desc:       FileResult gains `measured_on` (omitempty), stamped by NewLeg. When a leg is cut from an older record, a
                 row without the field takes its leg's host if that names exactly one machine, before a join can blur
                 it. One accessor answers "which host", and measureRun.measuredOn uses it.
     covers:     c-2
     depends_on: -
     contract:
       - Joining a helicon leg and an anachryon leg keeps each row's own host; copying the joined "anachryon, helicon"
         onto a row fails.
       - A tests.json without the field loads, reads as the leg's host and carries as before. A row from a leg that
         already names two hosts stays unstamped.
       - Carrying a row again from a third host does not change its measured_on.
       - A reused Stryker report's rows carry no measured_on.
       - Every existing JSON key of FileResult and LanguageRun round-trips unchanged (TestLegacyTestsJSONRoundTrips).
       - Dropping the not_paths.txt row fails the scan in internal/cmd/pathfence_fields_test.go.

t-3  Keep an ended run's reports, drop its tree                              [risk+verification]
     files:      internal/remote/treesweep.go, internal/remote/treesweep_test.go
     desc:       A script for one named run moves its finished reports into its run directory (existing `__dross_keep`)
                 and then removes its tree. The sweep skips a run that has an exit code, so it never does this for a
                 failed one.
     covers:     c-7
     depends_on: -
     contract:
       - After it runs on a run with an exit file and packages `0 yes ./a` / `2 no ./b`: log and a.json are in the run
         directory, the tree is gone, and b's `.exit` came along without a report.
       - A report with no `.exit` beside it is not kept.
       - A report that cannot be moved leaves the tree in place and exits non-zero.
       - While the run, or anything in its process group, is alive it changes nothing.
       - Run twice, the second succeeds and loses nothing.
       - An id with `..` or a slash is refused with no script returned.

t-4  Read a run's log over ssh                                               [verification+mvp]
     files:      internal/remote/runfiles.go (new), internal/remote/runfiles_test.go (new)
     desc:       A script that prints the run's log base64-framed with a closing line, or says it is missing, and its
                 parser. It runs over the existing ssh script transport: no rsync, nothing written locally.
                 (verification's t-3 without its report half; mvp's RunLogScript without the ticks.)
     covers:     c-5
     depends_on: -
     contract:
       - Output with no closing line (connection cut mid-file) is an error, never a short log: truncating it at any
         point before the closing line makes the parser fail.
       - An absent log and an empty log are distinguishable; login-banner noise ahead of the first frame is ignored.
       - A run directory that leaves the granted workdir is refused with ErrUnsafeTarget before a script exists.
```

### Wave 2

```
t-5  Judge which files a log finished                                        [risk, thresholds from mvp+verification]
     files:      internal/mutation/gremlins_salvage.go (new), internal/mutation/sitecount.go,
                 internal/mutation/gremlins_salvage_test.go (new),
                 internal/mutation/testdata/sitecount/edges-scoped.gremlins.log (new)
     desc:       Pure function: parsed log, steps, measured sources and "was the run cut short" in; a Report of the
                 finished files and a reason per unfinished one out. A file is finished when each expected
                 (op, line, column) has exactly one trusted result in every step that covers it, in packages that
                 closed as well. When the run died or failed early, everything in the 120s before its last mark is
                 untrusted, across packages. Otherwise only a failed package's own last 120s are. Rows go through the
                 existing toReport, re-prefix and dropInapplicable. sitecount.go exports its bytes-based count.
     covers:     c-1, c-3, c-7
     depends_on: t-1
     contract:
       - Of 12 expected mutants, 11 logged is unfinished and 12 is finished, with a complete sibling file interleaved. A
         NOT VIABLE line counts as a result; a SKIPPED one does not.
       - One result 119s before the last mark makes its whole file unfinished; at 121s, with a mark between it and the
         cut, the file is finished. Repeated for LIVED.
       - A package that closed WITH a report inside the window is distrusted the same way.
       - A failed-early run (exit 137, not all packages run) gets the run-wide window; a run that reached its end with
         one failed package loses only that package's tail, and later packages keep every file.
       - A log shorter than the window yields no finished file.
       - A host clock that steps back between two marks can shrink what is reused, never grow it.
       - A result at a position that is no site, or the same mutant twice in one step, makes that file unfinished and
         leaves the package's other files alone.
       - After a gremlins `ERROR` line about a mutation not applied or not restored, nothing more of that package is used.
       - With a project gremlins config in the measured tree, only packages that closed with a report and whose summary
         counts match their lines count. A log with no result lines (`silent`) yields nothing and never reads as clean.
       - A file with no mutants is finished once its package closed with exit 0 or has a trusted result, and not when
         its package never ran. A file whose measured source cannot be read or parsed is not finished.
       - Whole-package mode, `./a` and `./a/b` both covering a/b/f.go: finished in one step only is unfinished; in both,
         the counts are the sum a normal collect gives.
       - Log and JSON recorded from one real gremlins v0.6.0 run give identical Reports, field by field, a NOT COVERED
         const-line mutant included.

t-6  Write the marks from the detached sequence                              [risk+mvp+verification]
     files:      internal/cmd/verify.go, internal/cmd/verify_detach_test.go, internal/cmd/verify_isolation_test.go,
                 internal/cmd/verify_log_test.go
     desc:       detachSequence takes the run id and wraps each package in t-1's marks, with the beat loop around the
                 whole. collectHostLog leaves the beats out of the copy a person reads.
     covers:     c-1, c-3
     depends_on: t-1
     contract:
       - A sequence run for real with a stub gremlins leaves a log t-1's reader accepts, one section per step, in order;
         the exit and packages files are byte-identical to today's.
       - A failing first package closes its section with its own code, and the second still runs.
       - A failed `cd` into the tree starts no beat loop and still exits 1.
       - `__c=$?` stays directly behind the tool's argv; a mark written between them fails.
       - The local verify log of a 100-beat host log has no beat line and every result line.
       - TestSequenceRecordsEveryPackage and TestDetachSequenceRecordsEachPackagesOwnExitCode are updated, not dropped.

t-7  Plan with a dead run's results, newest wins                             [risk+mvp+verification]
     files:      internal/verify/carry.go, internal/verify/carry_test.go
     desc:       CarryInput gains the salvaged legs. They join the prior record as extra results, so every existing
                 rule judges them unchanged. An absent or unusable record no longer rules out the salvage; `--full` and
                 "no current tree" still rule out everything. An exported function returns the combined prior for the
                 merge and for the next dispatch's plan.
     covers:     c-4, c-5, c-6, c-9, c-11
     depends_on: t-2
     contract:
       - One table run twice, with rows from tests.json and from a dead run, gives the same files and the same reasons:
         source edited, test edited, test added with and without survivors, testdata, go.mod, settings, base moved, file
         ignored, tree gone.
       - With no tests.json, salvaged files are carried and the rest are measured, with the reason printed.
       - Row at T2 in tests.json and at T1 from the dead run: PlanCarry judges, and MergeCarried and KeepLastMeasured
         write, the T2 row. With the times swapped, T1's. On equal times tests.json wins.
       - The newer row wins even when tests.json is unusable (verify.toml missing): the file is then measured, and the
         dead run's older result is not brought back.
       - A salvaged row with no tree is measured again. `--full` carries nothing. Combining changes neither input.
       - Rows from two dead runs are both carried, each with its own tree, time and host.

t-8  Retain failed runs, replace known-dead ones                             [risk+verification, comments from mvp]
     files:      internal/cmd/verify_replace.go, internal/cmd/verify_replace_test.go,
                 internal/localstore/store.go (comments on Retained/RetainedRun)
     desc:       A failed run is retained like a dead one, through t-3's script, once the new run is recorded. An
                 uncollectable one is still dropped. A helper stamps the record's existing `state` when the host has
                 shown a run to be over with nothing of it running; an unreachable host then no longer blocks replacing
                 it. t-10 and t-11 call the helper where they read a run's status.
     covers:     c-5, c-7
     depends_on: t-3
     contract:
       - TestWhatAReplacedRunLeaves, rows "failed" and "failed, with a dead one's reports": Retained names the failed
         run and the earlier reports are dropped. The uncollectable rows stay as they are.
       - Collect of the new run, and separately its `--cancel`, removes the retained failed run; a sweep in between
         does not.
       - A dispatch that fails before its record is written leaves the failed run's tree, reports and record untouched.
       - Keep script fails or its host is down: dispatch succeeds, a warning names the run, the directory stays on record.
       - Stamped dead, host now unreachable: replaced. Never seen dead, host unreachable: refused, record untouched.
       - Dead with its tool still running is not stamped, and refuses as today.
```

### Wave 3

```
t-9  Read a dead or failed run's results                                     [risk+verification, transport from mvp+verification]
     files:      internal/cmd/verify_salvage.go (new), internal/cmd/verify.go, internal/cmd/verify_salvage_test.go (new)
     desc:       salvageRun(record) -> {legs, finished files, reason}. Judges the state with judgeRun, opens the plan,
                 reads the log with t-4 through the `cleanupScript` seam (never `detachFetchLog`), takes the measured
                 sources from the DISPATCHED tree, calls t-5, and builds the leg through one helper shared with the
                 collect. Rows the run was told to reuse come from its own plan. Every failure is a reason, never an
                 error that stops verify. Writes nothing.
     covers:     c-1, c-5, c-6, c-7
     depends_on: t-2, t-4, t-5
     contract:
       - Expected mutants come from the measured tree: a mutant added to a.go in the work tree after dispatch does not
         make a.go unfinished.
       - One row per cause gives no measured legs and its own one-line reason: log missing, log empty, log without marks
         ("dispatched by an earlier dross"), plan missing or invalid, framed output cut short, connection lost after a
         good status, host unreachable, measured tree gone, died before any package, no file finished.
       - Reports gone but log intact still salvages.
       - A run told to reuse b.go that dies at once still yields b.go with its first tree, time and host, even with its
         own log unreadable, and the reason names that run.
       - A file both reused by the plan and found in the log counts once.
       - Dead, failed-package and failed-early records recover alike (one table, three outcomes). Running, scheduled,
         finished, uncollectable, unconfirmed, gone and dead-with-something-running yield nothing and fetch no log.
       - The leg equals the one a collect builds from the same results, whole_file reasons and settings fingerprint
         included; rows carry the dispatch time and the record's host, not today's grant.
       - TestEverySpawnSiteGatedOrExempt passes with no new exemption.
```

### Wave 4

```
t-10 Resume from the recorded run in verify                                  [risk+mvp, contracts from verification]
     files:      internal/cmd/verify_carry.go, internal/cmd/verify.go, internal/cmd/verify_replace.go,
                 internal/cmd/verify_resume_test.go (new)
     desc:       planMeasureRun salvages the phase's recorded run and hands it to t-7, for `--detach` and attached
                 alike. The combined prior goes into the dispatch plan, so the next run holds what this one reused.
                 Verify prints the run it resumes with both counts, or why it does not. A dispatch replaces only the
                 run it planned from.
     covers:     c-1, c-4, c-5, c-6, c-7, c-8, c-9, c-10
     depends_on: t-7, t-8, t-9
     contract:
       - Run dies with a.go of a.go/b.go finished: `--detach` with no flag dispatches b.go only and the saved plan
         carries a.go. The same test runs for a failed package and for a run cut short.
       - The same dead run given to `verify` and to `verify --detach` yields the same measure and carry lists; the
         attached adapter is handed b.go only.
       - a.go edited since: both are dispatched, with the reason "it changed since it was measured".
       - Every file finished: `--detach` does no push, no spawn and no host selection, and writes tests.json and
         verify.toml, for a dead run and for a failed one.
       - Run 1 finishes a.go, run 2 finishes b.go and dies, run 3 dispatches c.go only, with run 1's host switched off.
       - Prints "resuming run <id> on <host>: reusing 1 file(s), measuring 1" and an ETA equal to b.go's alone. A
         fallback prints "not resuming run <id>: <reason>" exactly once and then today's plan.
       - `--full` and `--skip-mutation` contact no host to salvage; `--full` prints its reason.
       - Attached with the host unreachable, the log unreadable or the run still alive: prints the reason, runs the
         normal plan, leaves the record alone.
       - An unreadable tests.json does not re-measure a file that has a salvaged row.
       - The record is replaced between planning and dispatching: refuses, naming both runs, and pushes nothing.
         Replaced after the start: cancels what it started, and the other's record stands.
       - A package measured in part by the resumed run records no timing rate.

t-11 Report resumable progress in status and results                         [risk+mvp+verification]
     files:      internal/cmd/verify.go, internal/cmd/verify_status_test.go, internal/cmd/verify_results_test.go
     desc:       For a dead or failed run both commands salvage and say "finished N of M in-scope files; `dross verify
                 <p> --detach` resumes it", or why nothing can be reused. Both call t-8's stamp helper.
     covers:     c-8
     depends_on: t-8, t-9
     contract:
       - Dead with 3 of 5 finished: both commands say 3 of 5 and name the command, for dead, failed package and failed
         early. Files the run was told to reuse are in the 3.
       - Nothing reusable: the reason is printed and no resume is promised.
       - Dead with its tool still running does not promise a resume that `--detach` would refuse.
       - All finished: says so, and that nothing is left to measure.
       - Status over two runs, one with an unreadable log, prints both states and the reason.
       - `verify results` still exits 12, a running or scheduled run triggers no log fetch, and neither command writes
         tests.json, verify.toml or the run's plan.
       - `verify status` stays outside exec consent (TestEverySpawnSiteGatedOrExempt).
```

t-10 and t-11 need nothing from each other but both edit `internal/cmd/verify.go`: write them one after the other.

### Wave 5

```
t-12 Retire a reused run once recorded                                       [risk+mvp+verification]
     files:      internal/cmd/verify.go, internal/cmd/verify_cleanup.go, internal/cmd/verify_cleanup_test.go
     desc:       The end of collectDetachedFrom (note leftovers, clear the record by run id, drop the directories)
                 becomes one helper. An attached or nothing-to-dispatch verify that reused a recorded run calls it after
                 its two files are written. A detached resume retires through its collect.
     covers:     c-9, c-10, c-11
     depends_on: t-10
     contract:
       - After the write, local.toml has no run for the phase, the host has neither its directories nor what it
         retained, and a second verify prints no "resuming" line and asks the host nothing about it.
       - The write fails, or `--no-wait` refuses with exit 15: record and host directories are untouched, and the next
         verify reuses the run again.
       - The board update fails after the write: the run is retired anyway and exit 16 comes back.
       - Host down after the write: record cleared, directory noted as a leftover, verify still succeeds.
       - Another dispatch took the record meanwhile: the new run and its Retained are left alone, with a warning
         (TestLateCollectLeavesTheReplacement, plus the attached case).
       - A verify that reused nothing from the run (`--full`, `--skip-mutation`, host unreachable) leaves it alone.
       - The attached gremlins leg fails after the salvage: the reused results are in last_measured before the run goes,
         and the next verify still carries them.

t-13 Prove resumed equals uninterrupted                                      [risk+verification]
     files:      internal/cmd/verify_resume_equal_test.go (new)
     desc:       Differential test on one repo and one stub gremlins that prints result lines and writes reports: once
                 straight through, and once with a death at each interesting point, then resumed and collected.
     covers:     c-2, c-3
     depends_on: t-6, t-10
     contract:
       - For death in coverage, mid-file, between files, between packages and after the last report, tests.json and
         verify.toml match the uninterrupted ones. The comparison lists the fields allowed to differ (generated_at,
         carried, tree, commit, measured_at, measured_on, the re-measured list), so any other difference fails.
       - Each reused row has the dead run's tree, dispatch time and host; each re-measured row the second run's.
       - Dead on helicon, resumed on anachryon: rows name one host each and the record names both.
       - The stub reports KILLED for a true survivor as it is killed: the final record has the survivor. Setting the
         window to 0 fails this.
       - Two deaths before the collect give the same record as one.
       - The host clock is a `date` stand-in on the fake host's PATH, so the test waits for nothing real.
```

### Wave 6

```
t-14 Document resume and its limits                                          [risk+verification, companions from mvp]
     files:      assets/prompts/_verify.detached.md, assets/testdata/prompt_instructions.txt,
                 internal/cmd/verify_prompt_test.go, internal/cmd/prompt_expand_test.go, README.md, ARCHITECTURE.md
     desc:       The `12` branch says: dispatch again, finished files are reused. States what is measured again (final
                 moments, changed files), when it falls back, that `--cancel` throws the finished files away, and how a
                 record is retired. ARCHITECTURE: failed_run_retention and the log format.
     covers:     c-5, c-8
     depends_on: t-11, t-12
     contract:
       - Every status, results and dispatch phrase the partial quotes is checked against the function that prints it, so
         rewording either side fails.
       - A test refuses the old sentence "`--detach` replaces a run that died or failed" without "resumes" beside it,
         and the warning that cancel discards finished files must be there.
       - The instruction snapshot lists the changed sentences and the size pins move in the same commit.
```

### Coverage

c-1 t-1, t-5, t-6, t-9, t-10 · c-2 t-2, t-13 · c-3 t-1, t-5, t-6, t-13 · c-4 t-7, t-10 · c-5 t-1, t-4, t-7, t-8, t-9, t-10, t-14 · c-6 t-7, t-9, t-10 · c-7 t-3, t-5, t-8, t-9, t-10 · c-8 t-10, t-11, t-14 · c-9 t-7, t-10, t-12 · c-10 t-10, t-12 · c-11 t-7, t-12. All 11 covered.

Locked decisions: per_file_host → t-2. finished_file_source → t-5. failed_run_retention → t-3, t-8.

## Disagreements

### 1. `--detach` while the dead run's host does not answer (USER)
- **Diverged:** c-5 lists "its host can't be reached" as a reason to fall back to the normal plan. All three drafts instead keep refusing the dispatch, because the run may still be alive. mvp and verification ask for the user's confirmation. Only risk narrows the gap: once dross has seen the run dead, an unreachable host no longer blocks.
- **Fact:** `runToReplace` refuses on any status error today. mvp's claim that the fallback already holds for a host lost after it reported the run dead is wrong without risk's stamp.
- **Default:** risk. Never seen dead: refuse, with `--cancel` as the way out. Seen dead: replace. Attached verify always falls back.
- **Why it matters:** the literal reading of c-5 can leave two live runs for one phase. The default means a host that dies and stays down blocks `--detach` until the user cancels, unless `status`, `results` or `verify` saw the run dead first.

### 2. Collecting a resumed run after a newer verify was recorded (USER)
- **Diverged:** risk and verification check "newest wins" only when a run is planned, and leave the collect as it is. mvp does not mention the case. No draft closes it.
- **Fact:** `TestNothingInBetweenChangesTheCollectedRecord` includes an attached verify made in between, and `_verify.detached.md` documents that the collect replaces such a record.
- **Default:** leave the collect alone.
- **Why it matters:** read literally, c-11's "a dead run's result never replaces a newer one for the same file" is broken here. A row reused from the dead run can overwrite one measured attached while the resumed run was out. The user should accept that as the documented rule for collects, or ask for the check at collect as well, which changes a pinned test.

### 3. What proves a finished package's results (USER)
- **Diverged:** risk and mvp read everything from the log. verification reads a completed package from its JSON report and only unfinished packages from the log, which adds report fetching from two locations.
- **Fact:** gremlins logs each mutant and adds it to the report in the same loop, so the two hold the same rows. gremlins also traps SIGTERM: it stops early and normally exits 0 with no report, so an exit code of 0 does not prove that a package finished. Exact matching against expected mutants covers that case.
- **Default:** log only, with exact matching for closed packages too. verification's t-3 shrinks to reading the log (t-4 here).
- **Why it matters:** missing reports alone no longer force the c-5 fallback, but a missing log always does. A repo that runs gremlins with `silent` can resume nothing. Nothing in any draft reads the retained reports either: the locked retention keeps them for a person to look at.

### 4. How long the "final moments" are (USER)
- **Diverged:** risk 3 minutes; mvp and verification 2 minutes. The spec gives no figure. All three justify theirs by systemd's 90s stop timeout.
- **Default:** 120s, a named constant.
- **Why it matters:** a longer window re-measures more after every death. A shorter one risks keeping a kill that was only the host going down.

### 5. A run whose collect was refused as uncollectable (USER)
- **Diverged:** risk retains it like a failed run. mvp and verification keep deleting it on replacement, because c-7 names only the two failure kinds.
- **Fact:** risk's own salvage task yields nothing for a finished run, and an uncollectable one is judged finished. Keeping it would save files that nothing reads.
- **Default:** delete it, as today.
- **Why it matters:** a leg whose reports were unreadable at collect is lost even though its log may be complete.

### 6. What happens to a failed run's tree (USER, decides whether t-3 exists)
- **Diverged:** risk and verification move the reports into the run directory and remove the tree at replacement, with a new script. mvp leaves the tree in place until collect or cancel.
- **Fact:** mvp is right that `DropScript` goes by run id and already removes the tree with the run directory. risk's "stays for good" does not hold for a retained run.
- **Default:** move and remove (t-3), so a failed run is kept the way a dead one is.
- **Why it matters:** mvp's way saves a task and a shell script. It costs a full source tree on the host for the hours of the next leg.

### 7. How the work is cut (USER, plan shape, low stakes)
- **Diverged:** (a) mvp puts the log format and the judging in one task; risk and verification split them. (b) risk and mvp wire `--detach` and attached together; verification does attached a wave later, with retiring. (c) risk and verification give the "resumed equals uninterrupted" proof its own task; mvp folds it into the wiring task.
- **Fact:** both paths share one `planMeasureRun` call made before the `if detach` branch, so attached would have to be held back on purpose to be split off.
- **Default:** split the format from the judging, wire both paths together, keep the proof separate.
- **Why it matters:** 14 tasks instead of 7. t-10 is the largest one and the natural place to split if it runs long.

### 8. How results are dated (EXECUTOR)
- **Diverged:** risk writes beat lines into the log every 10s. mvp writes log sizes to a separate `ticks` file. verification pipes every line through a stamping reader and takes the exit code from `PIPESTATUS`.
- **Fact:** the job runs under bash, so `PIPESTATUS` works. But a reader that dies takes gremlins with it by SIGPIPE, and stamping changes every line of the log people read. verification is right that a leftover beat loop counts as "something still running" (`__dross_group_left` counts any live process in the group), but only until the loop notices its shell is gone.
- **Default:** beats, bounded to one interval by t-1's contract and stripped from the local copy.
- **Why it matters:** it decides whether the instrumentation can harm a run. Beats also keep marking time after the last result, so a run that hung with every file done can still be reused in full (c-10); with stamps on output lines only, it could not.

### 9. The final-moments cut for a run that failed early (EXECUTOR)
- **Diverged:** mvp cuts run-wide when the run died or exited non-zero. verification cuts run-wide only when it died. risk passes "was the run cut short" without saying whether failed-early counts.
- **Fact:** the outer shell records an exit code when the sequence shell is killed, so a shutdown or an out-of-memory kill can read as failed-early.
- **Default:** mvp's rule: died or failed early.
- **Why it matters:** without it a false kill from a shutdown passes c-3.

### 10. An unexpected or duplicate result line (EXECUTOR)
- **Diverged:** risk rejects the whole package. verification, and mvp by its exact-match rule, reject only that file.
- **Default:** the file only. Kept from risk: after a mutation gremlins could not apply or restore, nothing more of that package is used, because the worker's copy of the source may still be mutated.
- **Why it matters:** `internal/cmd` is about 90% of a leg here, so one stray line would cost hours.

### 11. A file covered by two steps of a whole-package run (EXECUTOR)
- **Diverged:** risk needs it finished in both steps and sums the counts. verification never counts it as finished. mvp is silent.
- **Default:** risk. It gives what a normal collect gives (c-2).
- **Why it matters:** verification's rule would re-measure such files after every death.

### 12. A file with nothing to mutate in an unfinished package (EXECUTOR)
- **Diverged:** risk: finished once its package exited 0 or has a trusted result. mvp: once coverage was gathered. verification: once the package started.
- **Default:** risk, the strictest.
- **Why it matters:** a package whose tests are red never gets past coverage, and must not report any file as measured.

### 13. A newer row in a tests.json that cannot be used (EXECUTOR, c-11 settles it)
- **Diverged:** risk measures the file. mvp and verification drop the unusable record and carry the dead run's older row.
- **Default:** risk.
- **Why it matters:** the other rule lets a dead run's result stand in for a newer one, which c-11 forbids.

### 14. A project gremlins config that changes the operators (EXECUTOR)
- **Diverged:** mvp accepts a package whose completion summary matches its lines. risk accepts only packages that closed with a report. verification takes closed packages from their reports, and unfinished ones simply mismatch.
- **Default:** risk's rule plus mvp's summary check, for such repos only.
- **Why it matters:** with exact matching alone, a repo with custom operators could rarely resume anything.

### 15. How salvage reads the log (EXECUTOR, a fact)
- **Diverged:** risk uses `detachFetchLog`. mvp and verification use an ssh script.
- **Fact:** mvp and verification are right. `detachFetchLog` ends in `verify.RunDetachArgv`, a spawn site that every caller must gate. `verify status` takes no consent, so calling it from there would fail TestEverySpawnSiteGatedOrExempt.
- **Default:** ssh script through the `cleanupScript` seam (t-4, t-9).
- **Why it matters:** risk's version fails the exec-consent audit when status is wired up.

### 16. ARCHITECTURE.md (EXECUTOR)
- **Diverged:** risk updates it. mvp rejects it because no criterion needs it. verification leaves it out.
- **Default:** update it in t-14.
- **Why it matters:** the file already describes detached runs, and the log format is a new contract between dispatch and salvage.
