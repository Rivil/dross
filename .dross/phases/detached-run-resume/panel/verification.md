Phase detached-run-resume — 12 tasks across 6 waves

Lens: every criterion's contract was written first; each task is the smallest change that lets those contracts run. The rules that can be wrong silently (what counts as finished, the final-moments cut, newest-wins) sit in `internal/mutation`, `internal/verify` and `internal/remote`, where they are table tests. `internal/cmd` tests cover only the wiring.

Shape of the design: a dead or failed run is turned into an ordinary `verify.Tests` value holding rows for its finished files. That value goes into the existing `PlanCarry` / `MergeCarried` / `KeepLastMeasured` path. There is no second carry rule.

Wave 1

  t-1  Stamp and section the detached run's log
       files:    internal/mutation/gremlins_log.go (new), internal/mutation/gremlins_log_test.go (new), internal/cmd/verify.go, internal/cmd/verify_detach_test.go, internal/cmd/verify_isolation_test.go
       desc:     `detachSequence` pipes each step's output through a reader that prefixes every line with the host's epoch second (`date +%s`; the fake host may have bash 3.2), and writes a stamped begin marker (package label) and end marker (exit code, report yes/no) around each package. The tool's code comes from `PIPESTATUS`, not `$?`. The line format's writer helper and its parser (`ParseRunLog`: sections, stamped mutant lines, last stamp) live together in `internal/mutation`.
       covers:   c-1, c-3, c-5, c-7
       contract:
         - Round trip under a real bash: fake tools print mutant lines for two packages that both hold `x.go`. If a section is attributed by file name instead of marker, ParseRunLog puts one package's `x.go` lines under the other and the test fails.
         - A tool exiting 10 behind the stamping pipe still gives `10 yes ./c` in `packages` and `10` in its `.exit` file; reading `$?` of the pipeline records 0 and fails. The existing TestSequenceRecordsEveryPackage and TestDetachSequenceRecordsEachPackagesOwnExitCode are updated to the new text, not dropped.
         - All of a package's lines are in the log before its `packages` line is written: at the moment the line appears, the log already holds the end marker.
         - Parser table: a torn last line, an unstamped line, a gremlins `failed to apply mutation` error and lock/holder lines yield no mutant; `NOT COVERED`, `TIMED OUT` and `NOT VIABLE` parse as their two-word status. A real unstamped log (excerpt of the 2026-12-20 sample) parses as "no markers", never as zero mutants.

  t-2  Record measured_on per file row
       files:    internal/verify/filerecord.go, internal/verify/merge.go, internal/verify/filerecord_test.go, internal/verify/merge_test.go, internal/cmd/verify_carry.go, internal/cmd/verify_carry_test.go, internal/cmd/testdata/pathfence_scan/not_paths.txt
       desc:     Add `FileResult.MeasuredOn` (`measured_on,omitempty`), stamped by `NewLeg` from the leg's host. One accessor on (row, leg) returns the row's host or falls back to the leg's. Carrying writes that answer into a row that lacks it before legs are joined. `measureRun.measuredOn` reads hosts through the accessor.
       covers:   c-2
       contract:
         - Join a helicon leg with a carried anachryon row: each row names its own host and the leg still names both. If the carry does not stamp, the row falls back to "anachryon, helicon" and TestMergeKeepsEachFilesHost fails.
         - A tests.json row without `measured_on` loads, and the accessor gives the leg's `measured_on`; every other key of the row round-trips byte-identical (fields are only added).
         - A reused Stryker report's rows stay without `measured_on`, as they stay without a tree.
         - Dropping the not_paths.txt row fails the field scan in internal/cmd/pathfence_fields_test.go with the row to add.

  t-3  Read a run's log and reports in one script
       files:    internal/remote/runfiles.go (new), internal/remote/runfiles_test.go (new)
       desc:     `RunFilesScript(target, runDir, treeDir, reports)` prints the run's log and each report base64-framed, each under its name or as `missing`, with a closing line. A report is looked for in the run directory first (where a sweep moves it) and then in the run's tree. `ParseRunFiles` returns the bytes. Runs over the existing ssh script transport; no rsync, nothing written locally.
       covers:   c-5, c-7
       contract:
         - On remotetest's fake host, the same report is returned byte-identical whether it is still in the tree or was moved by `__dross_keep`; dropping either lookup fails one row.
         - An output with no closing line (connection cut mid-file) is an error, never a short log: truncating the script's output at any frame boundary makes ParseRunFiles fail.
         - An absent log and an empty log are distinguishable, and login-banner noise ahead of the first frame is ignored.
         - A run dir, tree dir or report name that leaves the granted workdir, or its runs root for the tree, is refused with ErrUnsafeTarget before a script exists.

  t-4  Keep a failed run's log and reports
       files:    internal/remote/treesweep.go, internal/remote/treesweep_test.go, internal/cmd/verify_replace.go, internal/cmd/verify_replace_test.go, internal/localstore/store.go
       desc:     Replacing a failed run (outcomeFailedPackage, outcomeFailedEarly) puts it in the `Retained` slot as a dead one is. The sweep will not touch a run that has an exit code, so a new `remote.RetainScript` moves its finished reports into the run directory (`__dross_keep`) and removes its tree, once the new run is recorded. An uncollectable run is still dropped. localstore: comments only.
       covers:   c-7
       contract:
         - TestWhatAReplacedRunLeaves, rows "failed" and "failed, with a dead one's reports": the new record's Retained names the failed run, and the earlier reports are dropped. Reverting `dead` to false for a failed run fails both.
         - On the fake host, after replacing a run with packages `0 yes ./a` / `2 no ./b`: `<run dir>/log` and `a.json` exist, the tree is gone, and collect and cancel of the new run each remove the rest (kept until collect or cancel).
         - A dispatch that fails before its record is written leaves the failed run's tree, reports and record untouched.
         - RetainScript refuses to move or remove anything when the run is alive or its group still has a process.

Wave 2

  t-5  Decide which files a run finished  (depends t-1)
       files:    internal/mutation/salvage.go (new), internal/mutation/salvage_test.go (new)
       desc:     `(*Gremlins).Salvage(steps, log, reports, died)` returns a merged Report holding only finished files, plus their names. A package with an end marker and a report is read from the report. An unfinished one is read from its log section, and a file counts only when its lines are exactly the sites `fileSites` finds in the measured source (`g.Source`), each once. Results go through the same `toReport`, re-prefix, `dropInapplicable` and merge as Collect. Final-moments cut (120s constant): when the run died, everything stamped after (last stamp − 120s) is void, finished packages included; when only a package failed, the cut is taken from that package's last stamp.
       covers:   c-1, c-2, c-3, c-7
       contract:
         - c-1: package with no report, `a.go` has lines for all 5 sites, `b.go` for 4 of 5, interleaved: only `a.go` is finished. Rows for a duplicate line, a line at a position that is no site, and a `SKIPPED`/`RUNNABLE` status each make the file unfinished.
         - c-3: `a.go` complete, one KILLED stamped 119s before the last stamp → not finished; the same line at 121s → finished. The table repeats this for LIVED and for a file inside a package whose report was written 10s before the run died, so exempting finished packages from the cut fails.
         - c-7: `./b` failed with exit 2 and `./c` ran after it: `./c`'s files are all finished however late, `./b`'s last 120s are void, its earlier complete files are finished.
         - c-2: splitting a whole recorded log at any package boundary and salvaging it gives, for the finished files, the same counts and Surviving list as Collect over the same reports, a NOT COVERED const-line mutant (`dropInapplicable`) included.
         - A finished package whose log holds no mutant lines (gremlins `silent`) is taken from its report when it ended before the cut, and from nowhere when it ended after; never as clean.
         - A file with no sites is finished only if its package started; a file whose measured source cannot be read or parsed is not finished.
         - A file mutated by two steps of one whole-package run is not finished, so its counts are never halved or doubled.

  t-6  Plan with a dead run's results  (depends t-2)
       files:    internal/verify/resume.go (new), internal/verify/resume_test.go (new), internal/verify/carry.go, internal/verify/carry_test.go
       desc:     `CarryInput.Resumed *Tests` holds what an unfinished run left. `WithResumed(prior, resumed)` puts its legs beside the usable prior record (or alone when there is none), and PriorResults picks the newest row per file. A refusal of the recorded history (no record, no verdict, different runs) applies only to files with no resumed row; `--full` and an unknown current tree still refuse everything. All other rules are untouched.
       covers:   c-4, c-5, c-6, c-11
       contract:
         - c-4: one table run twice, with the same rows as a finished record and as Resumed: source edited, existing test edited, test only added (a file with survivors vs one without), testdata changed, go.mod changed, settings changed. Measure, Carry and Why are identical in both; any resume-specific rule makes them differ.
         - c-11: recorded row at T2 and resumed row at T1 for one file: PlanCarry judges, and MergeCarried and KeepLastMeasured write, the T2 row; with the times swapped, the T1 one. Preferring Resumed unconditionally fails.
         - Phase's first run died (Prior and Verdict nil): files with a resumed row are carried, the rest are measured with "no earlier run is recorded". The same holds when tests.json and verify.toml come from different runs.
         - `Full` with Resumed set carries nothing and gives "--full was passed" for every file.
         - c-6: Resumed made of run 2's own rows plus the rows it was told to reuse carries both, each with its own tree, time and host.

Wave 3

  t-7  Recover results from a recorded run  (depends t-3, t-5, t-6)
       files:    internal/cmd/verify_resume.go (new), internal/cmd/verify_resume_test.go (new)
       desc:     `recoverRun(root, phaseID)` finds the record, reads its status and judges it. For a dead or failed run with nothing left running it fetches the files (t-3, through the audited `cleanupScript` seam), opens the measured tree, runs Salvage over the dispatch plan's files and settings, and builds the leg with `NewLeg` (Origin = dispatch tree, commit, DispatchedAt; host = the record's). It adds the plan's own `Prior` legs. Returns the Resumed record, how many files the run finished out of those in scope, and a reason whenever something of it can't be used. Writes nothing.
       covers:   c-1, c-5, c-6, c-7
       contract:
         - c-5 table, each row naming its own reason and recovering nothing from the host: no file finished; log missing; log with no markers (earlier dross); record with no plan (earlier dross); framed output cut short; connection lost on the fetch after a good status; host unreachable; measured tree gone from this clone. Deleting any branch turns its row into an error or an empty reason.
         - c-6: run 2 died with its log missing; the files its plan carried from run 1 are still recovered with run 1's tree, time and host, and the reason names run 2.
         - An unreadable report for a finished package costs only the files its log section does not prove.
         - Failed-package and failed-early records recover the same way as a dead one (one table, three outcomes); running, scheduled, finished, uncollectable, unconfirmed and group-left recover nothing and fetch nothing.
         - The repo's `reports/gremlins/` is byte-identical before and after a recovery, so a later attached leg or collect cannot read a dead run's report.

Wave 4

  t-8  Resume a dead run on --detach  (depends t-4, t-7)
       files:    internal/cmd/verify.go, internal/cmd/verify_carry.go, internal/cmd/verify_resume.go (new in t-7), internal/cmd/verify_resume_detach_test.go (new)
       desc:     Verify's RunE recovers the phase's run before `planMeasureRun`, which takes it as Resumed and keeps the joined record as `run.prior`, so the dispatch plan saves the reused rows and the collect needs nothing from the old host. Prints one line: `resuming run <id> on <host>: reusing N file(s), measuring M`, or `not resuming run <id>: <reason>`. An unreadable tests.json no longer re-measures files that have a resumed row. The dispatch refuses if the run it is about to replace is not the one it recovered.
       covers:   c-1, c-2, c-4, c-5, c-6, c-7, c-8
       contract:
         - c-1: 3 files in one package, the dead run's log completes 2, no report: `verify <phase> --detach` with no other flag dispatches steps whose Files are exactly the third, and the saved plan carries the other two.
         - c-8: output names the dead run's id, "reusing 2", "measuring 1", and the ETA block's site count is that of the third file alone.
         - c-4: edit one finished file after the dispatch: it is dispatched too and the other finished one is still reused.
         - c-6: die, resume, die, resume: the third dispatch measures only what neither run finished, though the first run's directories are already gone from the host.
         - c-5: `--full` and each unrecoverable row dispatch what an ordinary `--detach` would and print the reason. While the host does not answer the status read, `--detach` still refuses, because the run may be alive.
         - A dead run replaced by another dispatch between recovery and recording: this dispatch cancels what it started and the other's record stands.

  t-9  Say how much a failed run finished  (depends t-7)
       files:    internal/cmd/verify.go, internal/cmd/verify_status_test.go, internal/cmd/verify_results_test.go
       desc:     For a dead or failed run, `verify status` and `verify results` add one line from the recovery: how many of the in-scope files it finished, and that `dross verify <phase> --detach` resumes it. States, reasons and exit codes stay as they are.
       covers:   c-8
       contract:
         - Status and results of a run that finished 2 of 3 files both print "finished 2 of 3 in-scope file(s)" and the `--detach` command; one case each for dead, failed package and failed early. If one verb takes its count from the package list instead of the recovery, the two differ and the test fails.
         - Files the run was told to reuse count as finished in both numbers, so a resumed run that died at once does not read as 0 of N.
         - Nothing recoverable: the line gives the reason and does not promise a resume. With a process of the run still alive, neither verb says `--detach` resumes it.
         - `verify results` still exits 12, writes neither artefact, and keeps the record.
         - `verify status` stays outside exec consent: TestEverySpawnSiteGatedOrExempt passes with no new exemption.

Wave 5

  t-10 Resume on an attached verify and close the run  (depends t-8)
       files:    internal/cmd/verify.go, internal/cmd/verify_cleanup.go, internal/cmd/verify_resume_attached_test.go (new)
       desc:     The attached path uses the same recovered plan, and with nothing left to measure it writes the record without a launch (also what `--detach` falls through to). Once tests.json and verify.toml are written by a run that reused rows, the dead run's record is cleared and its directories, retained ones included, are dropped, through the helper extracted from `collectDetachedFrom`. `--skip-mutation` neither reuses nor closes anything.
       covers:   c-5, c-9, c-10, c-11
       contract:
         - c-9: the same dead run given to `verify` and to `verify --detach` yields the same measure and carry lists; the attached tool is launched with only the unfinished file.
         - c-9/c-5: attached with the host unreachable, or the run still alive, prints the reason, runs the normal plan and leaves the record alone.
         - c-10: every in-scope file finished: `--detach` dispatches nothing (no push, no spawn, no adapter asked for) and writes tests.json and verify.toml with the dead run's rows, for a dead run and for a failed one.
         - c-11: after that, no detached record, no run or retained directory on the fake host, no leftover noted; a second `--detach` prints no "resuming" line. If the host does not answer the drop, the record is gone and the directories are noted as leftovers.
         - Refused with exit 15 under `--no-wait`, or failing before tests.json is saved: the dead run's record and files are all still there. A board failure (exit 16) closes the run as collect does.
         - An attached leg that errors keeps the reused rows in `last_measured`, and the next verify carries them.
         - A `--detach` that replaced the dead run while the attached leg ran keeps its record and retained reports; the attached run only warns.

  t-11 Prove a resumed record equals an uninterrupted one  (depends t-1, t-8)
       files:    internal/cmd/verify_resume_e2e_test.go (new)
       desc:     Drives the real scripts on the fake host with a fake gremlins that prints and reports like v0.6.0: once uninterrupted, once with the job's process group killed inside a package and then resumed and collected.
       covers:   c-1, c-2, c-3, c-7
       contract:
         - Both runs' tests.json agree on score, totals, per-file counts and survivors (positions, keys, lifecycle, placement), and verify.toml on its summary. They differ only in generated_at, carried, tree/commit/measured_at/measured_on and the re-measured list; the comparison lists those fields, so any other difference fails.
         - Each reused row carries the dead run's tree, dispatch time and host, and the re-measured rows the second run's, with the two dispatched to different workdirs or hosts.
         - The fake tool prints one false KILLED as it is killed, for a mutant that lives in the uninterrupted run: the resumed record has it as a survivor. Setting the cut to zero fails this.
         - Killed on a host clock the test controls (a `date` stand-in on the fake host's PATH), so it needs no real waiting.

Wave 6

  t-12 Document resuming in the prompt and README  (depends t-9, t-10)
       files:    assets/prompts/_verify.detached.md, README.md, internal/cmd/verify_prompt_test.go, internal/cmd/prompt_expand_test.go, assets/testdata/prompt_instructions.txt
       desc:     Exit 12's instructions: dispatch again with `--detach`, which resumes; when it falls back, the reason is printed; `--cancel` gives the finished files up. README's `--detach`, `results` and `status` rows say the same, and that a failed run's log and reports are kept until collect or cancel. No flag or help text changes, so cli_tree.txt is untouched.
       covers:   c-5, c-8
       contract:
         - verify_prompt_test renders the status, results and dispatch lines from the Go code and requires the partial to quote them; rewording a line in Go without the partial fails.
         - The partial no longer calls the second dispatch a plain replacement: a test refuses the old sentence "`--detach` replaces a run that died or failed" without "resumes" beside it.
         - The size pins in prompt_expand_test.go are updated in the same commit, and an oversized partial fails them.

## Coverage

- c-1 → t-1, t-5, t-7, t-8, t-11
- c-2 → t-2, t-5, t-8, t-11
- c-3 → t-1, t-5, t-11
- c-4 → t-6, t-8
- c-5 → t-1, t-3, t-6, t-7, t-8, t-10, t-12
- c-6 → t-6, t-7, t-8
- c-7 → t-1, t-3, t-4, t-5, t-7, t-8, t-11
- c-8 → t-8, t-9, t-12
- c-9 → t-10
- c-10 → t-10
- c-11 → t-6, t-10

Locked decisions: per_file_host → t-2; finished_file_source → t-5 (report for a finished package, log checked against expected mutants for an unfinished one, still one gremlins launch per package); failed_run_retention → t-4.

## Judgment calls

- **One carry rule.** Chose to feed salvaged rows into PlanCarry; rejected a separate resume planner. c-4 asks for exactly the normal re-verify's answer, so a second rule could only drift from it.
- **Per-line stamps.** Chose a stamping pipe; rejected a background heartbeat. A heartbeat that outlives a killed job shell reads as "something still running" and blocks the resume, and it dates results only to the nearest tick.
- **120s cut from the last stamped line.** Rejected "the last N results per worker" (depends on the worker count, says nothing about time) and the time of death (the host never recorded it). The figure is a named constant; too large only costs re-measuring.
- **The cut also applies to finished packages of a dead run.** Rejected trusting any written report: c-3 says "any of its results", and the last package can finish seconds before the host goes.
- **Expected mutants are positions from the measured tree.** Rejected the plan's per-file counts (`detachPlan.Sites`): a count can match with wrong lines, and once the tree is gone PlanCarry would re-measure the file anyway.
- **A gremlins config that changes the operators** makes files in an unfinished package mismatch, so they are measured again. Accepted; finished packages are still reused from their reports.
- **A zero-mutant file** is finished once its package started. Rejected "always finished" (an untouched package would claim a result) and "never" (one such file could cost minutes of coverage gathering).
- **One framed ssh script to read log and reports.** Rejected rsync through `detachFetchReports`: it writes into the repo's reports directory, knows one location only, and would pull `verify status` into the consent-gated spawn seam.
- **Reused rows travel in the new run's plan.** Rejected chaining `Retained` slots: c-6 then holds with the first run's host gone, and the single slot stays as it is.
- **`--detach` still refuses while the old run's host does not answer.** c-5's fallback applies once the run is known to be over, and to attached verifies. Dispatching anyway could leave two live runs for one phase. The user should confirm this reading of c-5.
- **Newest-wins (c-11) is applied when a run is planned, not again at collect.** TestNothingInBetweenChangesTheCollectedRecord pins that a verify made in between changes nothing in a collected record.
- **A run a collect marked uncollectable** is still replaced and deleted. It is neither of c-7's two failures, and its reports are what was missing.
- **`--full` attached does not close a dead run.** Only a verify that reused it does (c-11); its rows are older than the full run's, so newest-wins keeps them out of any later resume.
- **t-11 is a task of its own.** c-2 is an equivalence between two whole runs, which no single wiring task can assert; folding it into t-8 would tie that task to a process-killing test.
- **t-8, t-9 and t-10 all edit `internal/cmd/verify.go`.** Kept apart by behaviour. t-8 and t-9 share a wave because neither needs the other, but they should not be written concurrently.
