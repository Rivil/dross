# run-notifications: synthesis

## Scores

| Draft | Criteria coverage | Test-contract specificity | Granularity | Wave correctness |
|---|---|---|---|---|
| risk | 10/10. It handles delivery after a collect or cancel on both machines. It misses that a run being cancelled reads as dead. | High. Contracts name the fault that breaks them, with stub curl and real bash. | Good. 14 tasks, one risk each. | Good. 4 waves, none padded. Shared files are listed for sequencing. |
| mvp | 10/10 on paper. c-10 has gaps: a curl call in progress outlives `DropScript`, and a claimed desktop send outlives a cancel. | Good, with fewer race cases. | Weak. t-3 covers 7 criteria, and t-5 spans the store, the watcher and the launchd removal. | Acceptable. 5 waves, almost serial because the tasks are large. |
| verification | 10/10. The only draft with an end-to-end proof and the cancel-in-progress case. | Highest. Adds real curl, telemetry and existing-test isolation. | Good. 16 tasks, though several list many guard files. | Weak. 7 waves; t-8 waits for t-6 only so that an error message can name a command. |

**Skeleton: risk.** It has the tightest waves, and it gives each channel one claim that a retired run can't win. The sharper contracts and the end-to-end and docs tasks come from verification.

Questions the code settled, so they are not listed as disagreements:
- **A new binary needs four guard edits.** They are `internal/argfence/policy.go`, `valueTakingFlags` in `subprocargs_audit_test.go`, `external_cli_audit_test.go` (when the CLI is listed there), and an exec-exempt marker. mvp and verification missed `policy.go`; risk missed `valueTakingFlags`.
- **The exec-exempt ceiling is already full.** `execExemptCeiling` is 9 and the tree has 9. All three drafts missed `internal/cmd/exempt_budget_test.go`. It goes to 10 for launchctl and 11 for osascript.
- **The watcher would log a telemetry event on every pass.** `RecordCLIEvent` skips only the hook verbs. Only verification lists `telemetry.go`.
- **`cancelDetached` and `retireRun` note the run in `HostLeftovers` before they touch the host.** Verification's claim check on that note therefore works. Without it, a watcher pass during a cancel reads the killed run as dead and announces a failure.
- **`KeepScript` refuses a run whose process is alive, even when it has an exit code.** A job that is still sending would trigger that, so the withdraw step has to come first.
- **The new writer files need `internal/secretscan/writers.go` entries.** mvp missed this.

## Merged plan

Tasks are numbered in wave order. The numbers match the risk draft, except that its t-5 and t-6 are swapped. t-15 and t-16 come from verification.

**How at-most-once works**
- **Push:** `mkdir <run dir>/push.claim` on the host. Whoever sends has to win it, host job or laptop.
- **Desktop:** a claim in the run's own record in `.dross/local.toml`.
- **Order:** the claim comes before the send, so a sender that is killed loses a notification and never repeats one.

```
Phase run-notifications — 16 tasks across 5 waves

Wave 1
  t-1  Store channels per machine, refuse repo-named ones          [risk+mvp+verification]
       files:       internal/notify/config.go (new), internal/notify/config_test.go (new),
                    internal/notify/repofence.go (new), internal/notify/repofence_test.go (new),
                    internal/secretscan/writers.go, internal/cmd/testdata/pathfence_scan/not_paths.txt
       description: Load, save and validate ~/.claude/dross/notify.toml (desktop on/off; ntfy server, topic, token), saved as
                    a 0600 temp file and renamed. A separate check refuses a repo that names a channel: a notify or ntfy
                    table or key in .dross/project.toml or .dross/local.toml, or a .dross/notify.toml. It reads raw TOML.
       covers:      c-5
       depends_on:  none
       contract:    - the saved file is 0600 under umask 022 and when it replaces a 0644 one, and the temp file is 0600 before
                      a byte is written; a save that fails half-way leaves the previous file byte-identical
                    - a loaded file that others can read and that holds a token is refused, naming the chmod
                    - a missing file is "no channel"; an unparseable one is an error naming the path, never "no channel"
                    - refused: a server that is not absolute http(s) or has userinfo or a query; a token with an http
                      server; a topic outside [A-Za-z0-9_-]{1,64}; a token with a quote, backslash, whitespace or
                      control character (each could add a line to the host's curl config)
                    - `[notify] topic = "x"` in project.toml is refused, naming the file, the key and `dross notify set`, and
                      not printing the value; the same for local.toml; .dross/notify.toml is refused without being parsed; a
                      repo with none of them passes
                    - a CANARY token is in no error, and in neither the JSON nor the %+v rendering of the config
                    - without the not_paths.txt rows TestEveryPathShapedFieldIsDeclared fails; without the writers.go entry
                      the writer enum test fails

  t-2  Send one push from the host, at most once                   [risk+verification]
       files:       internal/remote/push.go (new), internal/remote/push_test.go (new)
       description: Shell functions and their Go renderer. Claim by mkdir, send with curl reading a private 0600 config file,
                    write one result line, delete the config file. `off` in the run directory, or the directory being gone,
                    stops it. Retries for up to 4 minutes, only after an error that proves nothing was delivered. PushSpec
                    carries server, topic and token. A second script claims a push for the laptop and deletes the private copy.
       covers:      c-1, c-4, c-7, c-9
       depends_on:  none
       contract:    (real bash, stub curl on PATH, no network unless stated)
                    - two senders started together on one run directory make one curl call; a check-then-touch claim fails this
                    - a timeout after connecting (exit 28), a 403 and a 500 are recorded failed after one call; exits 6 and 7
                      twice and then a 200 give one delivered push
                    - every attempt has --max-time, and with a clock stub the sender gives up within 4 minutes
                    - token, topic and server are in no argv, stdout or stderr; -q is curl's first argument, so the host's
                      .curlrc is not read; a 302 is a failure and is not followed
                    - the config file is 0600 from its creation, and gone after delivered, failed and giving up
                    - real curl (skipped when absent) against an httptest server: path, title, body and bearer token arrive
                      intact, with a quote and non-ASCII in the project name
                    - no curl on PATH: result `failed no-curl`, and the sender exits 0
                    - with `off` present, or the run directory removed between two attempts, no further call is made and the
                      directory is not made again
                    - the laptop's claim script prints won once and then taken, taken when the host claimed first, gone
                      without a run directory; after won, no private copy is left

  t-3  Word a run's end once, in shell and Go                      [risk+mvp+verification]
       files:       internal/notify/message.go (new), internal/notify/message_test.go (new),
                    internal/remote/pushtext.go (new), internal/remote/pushtext_test.go (new),
                    internal/cmd/notify_text_test.go (new)
       description: message.go builds title and body from project, phase, host, outcome, reason, elapsed and next command.
                    pushtext.go renders shell that builds the same text from the run directory's exit, packages and started
                    files, since the host has no dross. The parity test sits in internal/cmd, beside judgeRun.
       covers:      c-2, c-3
       depends_on:  none
       contract:    - parity table: the shell's text equals message.go's for judgeRun's verdict, byte for byte: all reported;
                      one and three packages with no report; exit 137 after 2 packages; exit 1 with no report; 126 and 127
                      before the start; a reportless exit 0; a package path with a space, a quote and `$(x)`
                    - rewording judgeEnded or the shell alone fails that table
                    - every text names project, phase, host, outcome, elapsed and one dross command
                    - a finished run reads "finished" and names `dross verify results <phase>`; no text for it contains "pass"
                      or "success" unless a name in it does; a failed or dead one reads "failed" and names
                      `dross verify <phase> --detach`; a gone one names `dross verify status --cancel <phase>`
                    - elapsed matches mutationtiming.FormatMinutes for 0m, 59m, 1h and 3h05m; a run that never started says
                      so instead of giving a time; a host clock that stepped back gives 0m
                    - 200 failed packages: the body stays under ntfy's 4096 bytes, keeps phase, host and next command, and
                      says that the reason was cut
                    - a newline or control character in a project name reaches neither title nor headers

  t-4  Record laptop notifications beside the run                  [risk+verification]
       files:       internal/localstore/store.go, internal/localstore/notify_test.go (new),
                    internal/gatestate/storelock.go, internal/gatestate/storelock_test.go,
                    internal/cmd/testdata/pathfence_scan/not_paths.txt
       description: DetachedRun gains the channels promised at dispatch, one delivery entry per channel (claimed, delivered or
                    failed, with reason and time) and the watcher's last check error. ClaimNotification checks the run id and
                    writes the claim in one locked update. gatestate gains WithNotify, a second lock file: a sender holds it
                    from claim to end of send, and whoever retires a run takes it after clearing the record.
       covers:      c-7, c-9, c-10
       depends_on:  none
       contract:    - 20 concurrent claims for one run and channel: exactly one wins; two channels are claimed independently
                    - a claim for a cleared run, or one replaced under the same phase, is refused and writes nothing
                    - a claim is refused while the run is noted in HostLeftovers, which a cancel or collect in progress has
                      done; dropping the check fails this. The refusal leaves no claim: once the note is gone and the record
                      still there, the claim succeeds
                    - a claim survives reload from disk; one whose holder died stays claimed, and reads as "cut short, it may
                      not have arrived"
                    - recording a failed result leaves State, Plan and every other field as they were; Store.Save from a stale
                      copy keeps the entries
                    - WithNotify blocks a second caller until the first returns; a killed holder blocks nobody; taking the
                      local store lock inside it does not deadlock
                    - a record without the new keys loads with no channels, and saving it writes none of them
                    - deleting a not_paths.txt row fails TestEveryPathShapedFieldIsDeclared

  t-5  Install and remove the launchd job                          [risk+mvp+verification]
       files:       internal/notify/launchd.go (new), internal/notify/launchd_test.go (new),
                    internal/argfence/policy.go, internal/secretscan/writers.go
                    guards: internal/argfence/argfence_test.go, internal/cmd/subprocargs_audit_test.go,
                    internal/cmd/external_cli_audit_test.go, internal/cmd/exempt_budget_test.go (ceiling 9 to 10)
       description: One LaunchAgent per repo with runs in flight, labelled by a hash of the repo path: every 120s, and at load.
                    It runs the dross binary with the repo path as an argument, not WorkingDirectory, and carries the
                    dispatching shell's PATH and SSH_AUTH_SOCK. launchctl and the LaunchAgents directory are seams.
       covers:      c-1, c-4
       depends_on:  none
       contract:    - the plist parses; a repo path with `&`, `<`, a space and a quote reads back unchanged; it has
                      StartInterval 120, RunAtLoad true and absolute paths
                    - the plist has no variable but PATH and SSH_AUTH_SOCK (a CANARY in the environment is absent), no token,
                      topic or server, and no SSH_AUTH_SOCK that is launchd's own per-boot socket
                    - Remove deletes the plist before it calls bootout, which ends the calling process: with a bootout stub
                      that never returns, the plist is already gone
                    - Install twice with the same plist never calls bootout, so a check in progress is not killed; a changed
                      binary path reinstalls; Remove with none installed succeeds
                    - Install while an old job is still unloading (bootstrap fails, then works) ends installed; when it fails
                      throughout, the error names launchctl and its exit code, not its output
                    - two repos get two labels, and removing one leaves the other; on another GOOS both do nothing
                    - launchctl without its argfence entry, its valueTakingFlags entry, its exec-exempt reason or the raised
                      ceiling fails the matching audit

Wave 2
  t-6  Send push and desktop from the laptop                       [risk+mvp+verification]
       files:       internal/notify/send.go (new), internal/notify/send_test.go (new),
                    internal/notify/desktop.go (new), internal/notify/desktop_test.go (new), internal/argfence/policy.go
                    guards: internal/cmd/subprocargs_audit_test.go, internal/cmd/external_cli_audit_test.go,
                    internal/cmd/exempt_budget_test.go (ceiling 10 to 11)
       description: One POST to the topic through a client with a 10s limit and no redirects, and one osascript call that takes
                    title and body as arguments of a fixed script. Both return delivered, or failed with a reason from a closed
                    list. The osascript runner is a seam.
       covers:      c-1, c-6, c-7
       depends_on:  t-1
       contract:    (httptest server; stub osascript)
                    - one POST to /<topic> with the body, and a Bearer token only when one is configured
                    - a server that hangs returns failed "timed out" inside the limit and is not tried again
                    - a 302 to a second server is failed, and the second server sees no request
                    - 401, 404, 500, a refused connection and an unknown host each give their own reason; none contains the
                      token, the topic or the response body (the stub echoes the token)
                    - a body of `" & do shell script "touch x` reaches osascript as one argument; the script is a constant
                    - osascript exiting 1 is failed with its exit code and none of its stderr (TestNoSpawnOutputEscapes, with no
                      new marker)
                    - on another GOOS desktop answers "unsupported" and spawns nothing

  t-7  Stop the host's push when a run is retired                  [risk+verification]
       files:       internal/remote/runtree.go, internal/remote/treesweep.go, internal/remote/cancel.go,
                    internal/remote/push.go, internal/remote/push_retire_test.go (new)
       description: DropScript, KeepScript and CancelScript first write `off`, then wait for a send already claimed to record its
                    result, for at most one attempt's length. Keep and the sweep of a dead run also delete the private copy,
                    because those run directories stay on the host.
       covers:      c-9, c-10
       depends_on:  t-2
       contract:    (real bash, stub curl)
                    - Drop, Keep and Cancel (killed and could-not-confirm) during a retry wait: no curl call starts after return
                    - Drop during a curl call returns only after that call has ended; without the wait the stub's "finished"
                      stamp is later than Drop's return
                    - Drop with a claim whose sender died returns within one attempt's length; with no claim, for an attached
                      leg or for a run already gone, it adds no wait
                    - Keep on a failed run whose sender is still retrying succeeds instead of refusing with "still running"
                    - after Keep, and after a sweep keeps a dead run's reports, no file there holds the token, and the log and
                      reports are intact
                    - a sweep does not write `off` for a dead run still on record: its news has not gone out yet

  t-8  Push when a detached job ends, report it in status          [risk+mvp+verification]
       files:       internal/remote/remote.go, internal/remote/remote_test.go, internal/remote/push_detach_test.go (new)
       description: DetachScript takes an optional PushSpec. The outer script, which arrives on stdin, writes the private copy; the
                    job sends after exit and state are on disk and the host lock is let go, on all three ways out (ran, no flock,
                    lock not taken). StatusScript adds the push result, how long ago the exit was written and when the log was
                    last written; ParseStatus reads them.
       covers:      c-1, c-2, c-4, c-7, c-8
       depends_on:  t-2, t-3
       contract:    - without a PushSpec the script is byte-identical to today's
                    - when the stub curl starts, exit and state=finished are on disk and another process can take the host lock;
                      dropping `exec 9>&-` fails this
                    - curl failing, hanging or missing leaves exit, state, packages, log and reports as in a run without a push
                    - exit 126, exit 127 and a failed `cd` into the tree each push once, marked failed
                    - the private copy cannot be written: the job still starts, and the result says why it can't send
                    - token, topic and server are not in the text handed to `bash -c`, which is the job's argv
                    - SIGKILL of the job before `exit` sends nothing and leaves the claim free
                    - a job that is sending reads as finished in ParseStatus, never as dead or running
                    - the process is asked about before the push result is read
                    - output without the new lines (an earlier dross's run) parses; an unknown result word is "unknown" and its
                      text goes no further

  t-9  Add `dross notify set | show | off`                         [risk+mvp+verification]
       files:       internal/cmd/notify.go (new), internal/cmd/notify_test.go (new), cmd/dross/main.go,
                    cmd/dross/testdata/cli_tree.txt, README.md
       description: `set desktop`, `set push --topic T [--server URL] [--token-stdin]`, `show [--json]`, `off [channel]`. All work
                    outside a repo; inside one, t-1's repo check runs first.
       covers:      c-5
       depends_on:  t-1
       contract:    - a token on stdin reaches the file and is in no output or error of set, show, show --json or off; show says
                      only whether one is set; no flag takes the token's value
                    - `set push` without --token-stdin keeps the token for the same server, and drops it and says so for another
                    - an empty stdin, or one with two lines, is refused and the file is unchanged
                    - `set desktop` on another GOOS is refused with the reason
                    - `off push` leaves desktop on; `off` leaves no token in the file, says that runs already dispatched still
                      push from their host, and exits 0 when nothing was configured
                    - config set in repo A is what show prints in repo B and outside any repo
                    - in a repo with `[notify]` in project.toml, set and show refuse, naming the file
                    - show without --json fails TestEveryStructuredShowAcceptsJSON; a command missing from cli_tree.txt fails
                      TestCLITreeGolden

Wave 3
  t-10 Add `dross notify test`                                     [risk+mvp+verification]
       files:       internal/cmd/notify_sample.go (new), internal/cmd/notify_sample_test.go (new), internal/remote/push.go,
                    internal/cmd/notify.go, cmd/dross/testdata/cli_tree.txt, README.md
       description: One line per channel and origin. The laptop goes through t-6's senders. The host goes through t-2's own shell, in
                    a temp directory it removes, on every granted host.
       covers:      c-6
       depends_on:  t-2, t-6, t-9
       contract:    - desktop, push and one granted host: three lines, each delivered, exit 0
                    - each of the three failing alone: its line says failed with the reason, the others are still tried, and the
                      exit is non-zero; two granted hosts give two host lines
                    - the host leg runs the shell functions a run uses: a stub curl returning 401 gives the reason status shows
                    - an unreachable host, and one without curl, is a failed line naming the host; it is not skipped
                    - no granted host, or no repo: a line says that no host was tested, and the exit follows the rest
                    - no channel configured: exit non-zero, naming `dross notify set`, and nothing is contacted
                    - a repo that names a channel stops it before the first send
                    - the token is in no output, and the host's temp directory is gone after success, failure and a dropped
                      connection

  t-11 Watch runs from launchd                                     [risk+mvp+verification]
       files:       internal/cmd/notify_watch.go (new), internal/cmd/notify_watch_test.go (new), internal/cmd/notify.go,
                    internal/cmd/telemetry.go, internal/cmd/telemetry_test.go, cmd/dross/testdata/cli_tree.txt
       description: Hidden `dross notify watch <repo>`: one pass, then exit. For each recorded run with a channel still open it reads
                    detachStatus and judgeRun, claims, sends and records the result under WithNotify. Desktop for every run that
                    ended; push only for one whose host did not send: dead, rebooted, or an exit older than the host's send window
                    with no claim. Hosts are asked at the same time, each with a 45s limit. With no open run left it removes the job.
       covers:      c-1, c-2, c-4, c-9, c-10
       depends_on:  t-3, t-4, t-5, t-6, t-8, t-9
       contract:    - ten passes over a finished run, and a pass from a fresh process: one desktop notification
                    - dead and rebooted: one push and one desktop, marked failed, with exactly the reason that
                      `dross verify status` prints for the same status; elapsed ends at the last log write
                    - a finished run first seen 8 hours after it ended reports its own duration, not 8 hours more
                    - host already pushed, or pushed and failed: the laptop sends no push
                    - exit 30s old with no claim: no push yet; exit 10 minutes old with no claim: one push
                    - the run directory is gone with the record still there: one desktop notice saying so, no push, not looked at again
                    - scheduled, running, unreachable and "can't be confirmed": nothing is sent, the job stays, and an unreachable
                      host is stored as the last check error; the next good check clears it
                    - one host that hangs does not keep another host's news past the limit
                    - the run is collected, cancelled or replaced while detachStatus is being read, or its cancel is half-way:
                      nothing is sent
                    - a run recorded after the pass listed the runs, before the removal: the job stays, because the records are
                      read again inside WithNotify
                    - finished, notified and not collected: the job is removed; repo directory gone: removed; a local.toml that
                      can't be read: it stays
                    - `dross notify off desktop` since the dispatch: no desktop notification
                    - an unset name in mutation_remote_env does not stop it (it must not go through ReadRemoteGrants), and it finds
                      the repo with the working directory at /
                    - a pass writes no telemetry event, and leaves State as it was

  t-12 Close notifications wherever a run is retired               [risk]
       files:       internal/cmd/verify.go, internal/cmd/verify_replace.go, internal/cmd/verify_cleanup.go,
                    internal/cmd/notify_retire_test.go (new)
       description: retireRun, cancelDetached and recordDispatch pass through WithNotify once the record is cleared or replaced, so a
                    send in progress ends before the command returns and no later one can claim. A cancel that could not reach the
                    host says that the run may still push.
       covers:      c-10
       depends_on:  t-4, t-7
       contract:    - for collect, cancel, replace and a verify that used up the run's results: a sender blocked inside WithNotify
                      delays the command's return, and a claim after the return is refused
                    - a collect refused because the run failed leaves its open notification open
                    - cancel with the host unreachable names the push that may still come; with no push promised the message is today's
                    - WithNotify failing (its file can't be opened) is a warning, and the collect still records its verdict
                    - verify_cleanup_test.go and verify_replace_test.go pass unchanged

  t-13 Show deliveries in `dross verify status`                    [risk+mvp+verification]
       files:       internal/cmd/verify.go, internal/cmd/notify_status.go (new), internal/cmd/notify_status_test.go (new)
       description: One line per failed or cut-off delivery: the host's push result from the status read, the laptop's from the record.
                    Also the watcher's last check error. The host's result is a closed word, and Go supplies the reason text.
       covers:      c-7
       depends_on:  t-4, t-8
       contract:    - host result `failed http 403` prints "push from helicon failed" with the reason; the state line, the exit code and
                      the tests.json and verify.toml of a later collect are the same as without it
                    - claimed with no result and nothing sending: "sending was cut short, it may not have arrived", never delivered
                    - host unreachable: a failed desktop result still prints from the record
                    - a stored check error prints as "the watcher could not reach helicon: ..."
                    - all delivered, no channel, or a run from an earlier dross: exactly today's lines

Wave 4
  t-14 Wire notifications into the dispatch                        [risk+mvp+verification]
       files:       internal/cmd/verify.go, internal/cmd/notify_dispatch.go (new), internal/cmd/notify_dispatch_test.go (new),
                    internal/cmd/verify_detach_test.go
                    guards: internal/cmd/hermetic_env_test.go
       description: dispatchPlanned loads the machine config and runs t-1's repo check before it contacts a host, hands the PushSpec to
                    DetachScript, stores the promised channels in the record, and installs the job inside WithNotify after the record is
                    written. It prints one line: which channels, or that nothing will be sent.
       covers:      c-1, c-2, c-5, c-7, c-8, c-9
       depends_on:  t-1, t-4, t-5, t-8, t-11
       contract:    - no channel: exactly one extra line, naming `dross notify set`; script, probed tools, record and exit are today's
                      and launchctl is not called
                    - a repo that names a channel is refused before the first probe or sync call, naming the file
                    - an unreadable notify.toml, no curl on the host, or a failed launchd install: a warning says which channel won't
                      work; the run is dispatched and recorded, exit 0
                    - install is called after the record is on disk; before it, a first pass would find no run and remove the job
                    - a dispatch that fails or is abandoned installs no job; one where every file is carried prints no notification line
                    - push only still installs the job on macOS; on another GOOS the line says that a run that dies will not be reported
                    - the token is in the script piped to ssh and not in the record, stdout, stderr or any error, the spawn
                      failure's included
                    - TestMain makes the launchctl, osascript and push seams fail a test that reaches one without a stub

Wave 5
  t-15 Prove one notification per run, end to end                  [verification, narrower version in risk t-14]
       files:       internal/cmd/notify_e2e_test.go (new)
       description: Real scripts on internal/remotetest's fake host with a counting stub curl and a counting desktop seam: dispatch, run,
                    watcher passes, then collect, cancel or replace, interleaved at fixed points.
       covers:      c-1, c-2, c-4, c-7, c-9, c-10
       depends_on:  t-12, t-13, t-14
       contract:    - {finished, failed package, cut short, killed, killed between exit and send} by {watcher before, during and after the
                      host's send; twice; from a new process}: every channel counts exactly one
                    - ssh answering 255 for the whole run: a finished and a failed run each count one push from the host; desktop counts
                      one on the first pass after ssh is back
                    - cancel, collect and replace, each before the send, between two attempts, and between the watcher's read and its
                      claim: the counters do not move after the command returns
                    - collected tests.json and verify.toml are identical with notifications off, delivered and failing
                    - after a collect, cancel, replace or delivered dead-run push, no file under the fake host's root holds the CANARY
                    - the body the stub curl got equals the body the laptop would send for the same run

  t-16 Document notifications                                      [verification+mvp]
       files:       assets/prompts/_verify.detached.md, README.md, ARCHITECTURE.md
                    guards: assets/testdata/prompt_instructions.txt, internal/cmd/verify_prompt_test.go,
                    internal/cmd/prompt_expand_test.go
       description: The partial says what --detach prints about notifications, that a "finished" notice is not a verdict, and how a failed
                    delivery shows in status; the in-session watcher stays. README gets setup and limits, ARCHITECTURE who sends what.
       covers:      c-3, c-6, c-7, c-8
       depends_on:  t-10, t-13, t-14
       contract:    - each phrase the partial quotes (no-channel line, failed-delivery line) is checked against the function that prints it
                    - a test fails if the arm-a-watcher instruction is dropped from the partial
                    - README states: desktop is macOS only; a dead run is reported once the laptop is back; anyone who knows an ntfy.sh
                      topic can read it; `notify off` does not reach runs already dispatched
                    - prompt_instructions.txt and the size pins move in the same commit, and every `dross notify` form in the docs
                      resolves (TestReadmeAdvertisesOnlyRealCommands)
```

No task needs the output of another in its own wave. These pairs share a file inside a wave, so write them one after the other:
- **Wave 1:** t-1 and t-4 (`not_paths.txt`); t-1 and t-5 (`writers.go`).
- **Wave 3:** t-10 and t-11 (`notify.go`, `cli_tree.txt`); t-12 and t-13 (`verify.go`).

Two limits all drafts work within:
- **The run's own tests can read the token.** They run as the same user as the private copy, for as long as the run lasts. The locked `notify_config` decision implies this. A write-only ntfy token limits the damage.
- **Some of c-1 and c-4 needs a real machine at verify.** Tests can't show a launchd wake after sleep or restart, a visible macOS notification, or a phone receiving a push.

## Disagreements

1. **A cancel that never reaches the host can't stop its push.**
   - *Who said what:* risk raises it and has the cancel say so. mvp and verification claim c-10 in full and don't mention it.
   - *Default:* the cancel prints that the run may still push (t-12).
   - *Why it matters:* c-10 says "never", and this case breaks it. The alternative is to keep the record until the host answers. That changes what `--cancel` does today and blocks a new dispatch.

2. **Does the laptop send a push that the host could not?**
   - *Who said what:* risk and mvp say no, status shows the failure. Verification says the same for failed sends, but its notes promise a laptop push when the host has no curl, which its own watcher rule excludes.
   - *Default:* no laptop resend. Dispatch warns when curl is missing.
   - *Why it matters:* a host with no curl or no internet gives you desktop only, never a push. A resend would be safe where nothing can have been delivered, and would serve c-1 better, but needs one more rule.

3. **A notify.toml that can't be read: refuse `--detach`, or warn?**
   - *Who said what:* risk refuses, because you are at the keyboard then and would otherwise find out the next morning. mvp and verification warn and dispatch.
   - *Default:* warn and dispatch.
   - *Why it matters:* a warning can be missed and the run ends in silence. A refusal lets a notification problem stop a run.

4. **Where a repo that names a channel is refused.**
   - *Who said what:* verification makes `project.Load` refuse, as it does for `remote_host`. risk and mvp check only in `--detach` and `dross notify`.
   - *Default:* the separate check, which covers `local.toml` too.
   - *Why it matters:* refusing in Load stops every dross command in that repo until the key is removed. The separate check leaves other commands working, and they say nothing about the key. Neither ever uses the repo's address.

5. **Which command a failed run's notification names.**
   - *Who said what:* risk and verification name `dross verify <phase> --detach`, which resumes the run. mvp names `dross verify status`, because the host can't know whether a resume is possible.
   - *Default:* `--detach`.
   - *Why it matters:* it is the line you act on from your phone. `--detach` is one step shorter, but it can refuse, or repeat a failure you have not looked at yet.

6. **A run whose directory has gone from the host.**
   - *Who said what:* risk sends a desktop notification and no push. Verification sends one failed notice. mvp sends nothing.
   - *Default:* desktop only, and only while the run is still on record and no cancel or collect is under way.
   - *Why it matters:* silence leaves you waiting for a run that can't report. A push could be the second one, since nothing is left to say whether the host already sent it.

7. **Does the host retry a push?**
   - *Who said what:* mvp makes one attempt. risk and verification retry for up to 4 minutes, only after errors that prove nothing was delivered.
   - *Default:* retry.
   - *Why it matters:* with one attempt, a short network drop loses the push for good. Retrying adds a waiting sender that every collect and cancel has to stop (t-7).

8. **Do collect and cancel wait for a send in progress?**
   - *Who said what:* risk waits on both the host and the laptop. Verification waits on the host only and accepts a short gap on the laptop. mvp waits on neither and relies on the run directory being gone.
   - *Default:* wait on both (t-4, t-7, t-12).
   - *Why it matters:* without the wait, a notification can arrive just after a cancel returns, which c-10 rules out. The cost is a pause of up to one send, and changes to the code that retires runs.

9. **Who sends the push for a run that died.**
   - *Who said what:* risk sends from the laptop after winning the host's claim over ssh. mvp sends through the host. Verification sends from the laptop with only a local claim, when the host's state says it never sent.
   - *Default:* risk's version.
   - *Why it matters:* the shared claim holds even if a live sender is misread as dead. mvp's route fails on a host that has no internet or no curl. Every version needs the host to answer first, so a host that stays down is reported only when it is back.

10. **Is the detached-verify prompt changed?**
    - *Who said what:* risk leaves `_verify.detached.md` alone, because a notification collects nothing. mvp and verification add a short note.
    - *Default:* add the note and keep the arm-a-watcher instruction (t-16).
    - *Why it matters:* without it, Claude doesn't know what the new lines mean. The risk is that a session treats the notification as a reason not to watch the run.

11. **Is the end-to-end proof its own task?**
    - *Who said what:* verification has a separate task with a full matrix. risk puts one end-to-end path in the wiring task. mvp has none.
    - *Default:* a separate task (t-15).
    - *Why it matters:* it is the only place where both senders and a cancel race each other. It adds a fifth wave and more time to the slow `internal/cmd` suite.

12. **A token over plain http.**
    - *Who said what:* all three refuse it. risk alone allows it to loopback.
    - *Default:* no exception, since loopback on the run's host is a different machine from the laptop.
    - *Why it matters:* a self-hosted ntfy server needs https before it can be used with a token, even on your own network.

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 | t-2, t-5, t-6, t-8, t-11, t-14, t-15 |
| c-2 | t-3, t-8, t-11, t-14, t-15 |
| c-3 | t-3, t-16 |
| c-4 | t-2, t-5, t-8, t-11, t-15 |
| c-5 | t-1, t-9, t-14 |
| c-6 | t-6, t-10, t-16 |
| c-7 | t-2, t-4, t-6, t-8, t-13, t-14, t-15, t-16 |
| c-8 | t-8, t-14, t-16 |
| c-9 | t-2, t-4, t-7, t-11, t-14, t-15 |
| c-10 | t-4, t-7, t-11, t-12, t-15 |

All 10 criteria are covered.
