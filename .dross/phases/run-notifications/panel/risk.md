# run-notifications: risk-lens draft

The plan is cut by what can go wrong. Each risk has one owner:

| Risk | Owner |
|---|---|
| A cloned repo picks the address; the token is readable or half-written | t-1 |
| Two senders, or a retry, deliver twice; the token shows in `ps` or a log | t-2 |
| The host's shell and dross's Go word one run differently | t-3 |
| The run is collected between "still recorded" and "sent", on the laptop | t-4 (primitive), t-12 (every caller) |
| A hung send, an injected script, an error that quotes the token | t-5 |
| The launchd job never leaves, or leaves just as a new run arrives | t-6 |
| A push lands after collect, cancel or replace, on the host | t-7 |
| Sending holds the host lock or changes the run's exit | t-8 |
| The watcher can't reach the host and says nothing | t-11, shown by t-13 |
| Notification setup breaks a dispatch | t-14 |

**How at-most-once works.** Each channel has one arbiter.
- Push: `mkdir <run dir>/push.claim` on the host. The finishing job and the laptop both have to win it, so they can never both send. A run directory that is gone cannot be claimed.
- Desktop: a claim in the run's own record in `.dross/local.toml`. A cleared or replaced record cannot be claimed.

A sender killed between claim and send loses that notification. It never sends it twice.

```
Phase run-notifications — 14 tasks across 4 waves

Wave 1
  t-1  Store channels per machine, refuse repo-named ones
       files:       internal/notify/config.go (new), internal/notify/config_test.go (new),
                    internal/notify/repofence.go (new), internal/notify/repofence_test.go (new),
                    internal/secretscan/writers.go,
                    internal/cmd/testdata/pathfence_scan/not_paths.txt
       description: Load, save and validate ~/.claude/dross/notify.toml (desktop on/off; ntfy server, topic, token).
                    Saved as a 0600 temp file renamed into place. A separate check refuses a repo that names a
                    channel: a `notify` or `ntfy` table or key in .dross/project.toml or .dross/local.toml, or a
                    .dross/notify.toml. It reads the files as raw TOML, since project.Load ignores unknown keys.
       depends_on:  none
       covers:      c-5
       contract:    - the saved file is 0600 under umask 022 and when it replaces a 0644 one; a save that fails
                      half-way leaves the previous file byte-identical
                    - a loaded file that others can read and that holds a token is refused, naming the chmod
                    - a missing file is "no channel"; a file that does not parse is an error, never "no channel"
                    - a server that is not an absolute http(s) URL, or carries userinfo or a query, is refused; so is
                      a token over http to any host but loopback; so is a topic or token with a quote, backslash,
                      slash, space, newline or control character (each would break out of the host's curl config)
                    - `[notify] topic = "x"` in project.toml is refused, naming the file and `dross notify set`;
                      the same for local.toml and for .dross/notify.toml; a project.toml without them passes
                    - no error from Load or validation contains the token (seeded token, every error path)
                    - deleting the writers.go entry fails secretscan_writer_enum_test.go; deleting a not_paths row
                      fails TestEveryPathShapedFieldIsDeclared

  t-2  Send one push from the host, at most once
       files:       internal/remote/push.go (new), internal/remote/push_test.go (new)
       description: Shell functions and their Go renderer. Claim by mkdir, send with curl reading a private 0600
                    config file, write one result line, delete the config file. `off` in the run directory, or the
                    directory being gone, stops it. It retries for up to 4 minutes, and only after an error that
                    proves nothing was delivered: DNS, connect, TLS handshake, 429. A PushSpec type carries server,
                    topic and token. A second script, for the laptop, claims a push for a run whose job is gone.
       depends_on:  none
       covers:      c-1, c-4, c-7, c-9
       contract:    (run by real bash with a stub curl on PATH; no network)
                    - two senders started together on one run directory make one curl call; a check-then-touch claim
                      fails this
                    - curl exit 28 (timeout, may have arrived) and HTTP 500 are recorded failed after one call;
                      exits 6 and 7 are retried and a later 200 records delivered
                    - every attempt has --max-time; with a clock stub the sender gives up within 4 minutes
                    - neither token, topic nor server is in the argv the stub records, in stdout or in stderr; the
                      first argument is -q, so a ~/.curlrc is not read; a 302 is a failure and is not followed
                    - the config file is 0600 from its creation (umask, not a later chmod), and is gone after
                      delivered, after failed and after giving up
                    - no curl on PATH: result `failed no-curl`, sender exits 0
                    - with `off` present, or the run directory removed between two attempts, no further call is made
                      and the directory is not recreated
                    - the laptop's claim script prints won once and then taken, prints taken when the host's sender
                      claimed first, and prints gone without a run directory

  t-3  Word a run's end once, in shell and Go
       files:       internal/notify/message.go (new), internal/notify/message_test.go (new),
                    internal/remote/pushtext.go (new), internal/remote/pushtext_test.go (new),
                    internal/cmd/notify_text_test.go (new)
       description: message.go builds title and body from project, phase, host, outcome, reason, elapsed and next
                    command. pushtext.go renders shell that builds the same text from the run directory's exit,
                    packages and started files, since the host has no dross. The parity test sits in internal/cmd,
                    beside judgeRun.
       depends_on:  none
       covers:      c-2, c-3
       contract:    - parity table: for each run directory the shell's text equals message.go's for judgeRun's
                      verdict, byte for byte: all reported; one and three packages with no report; exit 137 after 2
                      packages; exit 1 with no report; 126 and 127 before the start; a package that exits 0 with no
                      report; a package path with a space, a quote and `$(x)`
                    - changing a word of judgeEnded's reasons without the shell fails that table
                    - a finished run reads "finished", names `dross verify results <phase>`, and no text for it
                      contains "pass"; a failed or dead one reads "failed" and names `dross verify <phase> --detach`
                    - elapsed is 0m, 59m, 1h and 3h05m exactly as mutationtiming.FormatMinutes has them; a run that
                      never started says so instead of giving a time; a host clock that stepped back gives 0m
                    - 200 failed packages: the body stays under ntfy's 4096 bytes (more becomes an attachment), keeps
                      phase, host and next command, and says the reason was cut
                    - the title is a fixed ASCII string; a newline in a project name reaches neither title nor headers

  t-4  Record laptop notifications beside the run
       files:       internal/localstore/store.go, internal/localstore/notify_test.go (new),
                    internal/gatestate/storelock.go, internal/gatestate/storelock_test.go,
                    internal/cmd/testdata/pathfence_scan/not_paths.txt
       description: DetachedRun gains the channels promised at dispatch, one delivery entry per channel (claimed,
                    delivered or failed, with reason and time) and the watcher's last check error. ClaimNotification
                    checks the run id and writes the claim in one locked update. gatestate gains WithNotify, a second
                    lock file: a sender holds it from claim to end of send, and whoever retires a run takes it after
                    clearing the record.
       depends_on:  none
       covers:      c-7, c-9, c-10
       contract:    - 20 concurrent ClaimNotification calls for one run and channel: exactly one wins
                    - a claim for a cleared run, or one replaced under the same phase, is refused with
                      RunReplacedError or "no longer recorded", and writes nothing
                    - a claim whose holder died stays claimed; nothing turns it back
                    - two channels are claimed independently
                    - WithNotify blocks a second caller until the first returns; a killed holder blocks nobody;
                      taking the local store lock inside it does not deadlock
                    - a record without the new keys loads with no channels, and saving it writes none of them
                    - deleting a not_paths row fails TestEveryPathShapedFieldIsDeclared

  t-6  Install and remove the launchd job
       files:       internal/notify/launchd.go (new), internal/notify/launchd_test.go (new),
                    internal/argfence/policy.go, internal/argfence/argfence_test.go, internal/secretscan/writers.go
       description: One job per repo with runs in flight, labelled by a hash of the repo path: every 120s, and at
                    load. The repo path is an argument, not WorkingDirectory. PATH and SSH_AUTH_SOCK are copied from
                    the dispatching shell, because launchd has neither. Remove deletes the plist and then calls
                    bootout, which ends the job's own process. launchctl and the LaunchAgents directory are seams.
       depends_on:  none
       covers:      c-1, c-4
       contract:    - the plist parses, and a repo path with `&`, `<`, a space and a quote reads back unchanged; it
                      has StartInterval 120 and RunAtLoad true, and no token, topic or server
                    - Remove deletes the plist before it calls bootout: with a bootout stub that never returns, the
                      plist is already gone, so the next login does not bring the job back
                    - Install while an old job is still unloading (bootstrap fails, then works) ends installed; when
                      it fails throughout, the error names launchctl and its exit code, not its output
                    - Install twice leaves one job; Remove with none installed succeeds
                    - on another GOOS Install says "unsupported" and calls nothing
                    - two repos get two labels; removing one leaves the other
                    - launchctl without an argfence entry fails subprocargs_audit_test.go; without an exec-exempt
                      reason it fails TestEverySpawnSiteGatedOrExempt

Wave 2
  t-5  Send push and desktop from the laptop
       files:       internal/notify/send.go (new), internal/notify/send_test.go (new),
                    internal/notify/desktop.go (new), internal/notify/desktop_test.go (new),
                    internal/argfence/policy.go
       description: One POST to the topic through a client with a 10s limit and no redirects, and one osascript call
                    that takes title and body as arguments of a fixed script. Both return delivered, or failed with a
                    reason from a closed list. The osascript runner is a seam.
       depends_on:  t-1
       covers:      c-1, c-7
       contract:    (httptest server; stub osascript)
                    - one POST with the body and a Bearer token; without a token there is no Authorization header
                    - a server that hangs returns failed "timed out" inside the limit; it is not tried again
                    - a 302 to a second server is failed, and the second server sees no request
                    - 401, 404, 500, a refused connection and an unknown host each give their own reason; none
                      contains the token, the topic or the response body (the stub echoes the token in its body)
                    - a body of `" & do shell script "touch x` reaches osascript as one argument and leaves the
                      script text unchanged
                    - osascript exiting 1 is failed with its exit code and none of its stderr (TestNoSpawnOutputEscapes)
                    - on another GOOS desktop answers "unsupported" and spawns nothing

  t-7  Stop the host's push when a run is retired
       files:       internal/remote/runtree.go, internal/remote/treesweep.go, internal/remote/cancel.go,
                    internal/remote/push.go, internal/remote/push_retire_test.go (new)
       description: DropScript, KeepScript and CancelScript first write `off`, then wait for a send already claimed to
                    record its result, for at most one attempt's length. Keep and the sweep of a dead run also delete
                    the private config copy, because those run directories stay on the host.
       depends_on:  t-2
       covers:      c-10
       contract:    (real bash, stub curl)
                    - Drop during a retry wait: no curl call starts after Drop has returned
                    - Drop during a curl call: Drop returns only after that call has ended; without the wait the
                      stub's "finished" stamp is later than Drop's return
                    - Drop with a claim whose sender died returns within one attempt's length; with no claim, or for
                      an attached leg, it adds no wait
                    - Cancel of a run that is sending ends the sender with its group, and no call follows
                    - after Keep, and after a sweep keeps a dead run's reports, no config copy is on the host, and
                      the log and reports are
                    - a sweep does not write `off` for a dead run still on record: its news has not gone out yet
                    - Keep refused with "still running" by a sender does not happen: it waits, then keeps

  t-8  Push when a detached job ends, report it in status
       files:       internal/remote/remote.go, internal/remote/remote_test.go,
                    internal/remote/push_detach_test.go (new)
       description: DetachScript takes an optional PushSpec. The outer script, which arrives on stdin, writes the
                    private copy; the job sends after exit and state are on disk and the host lock is let go, on all
                    three ways out (ran, no flock, lock not taken). StatusScript adds the push result, how long ago
                    the exit was written and when the log was last written; ParseStatus reads them.
       depends_on:  t-2, t-3
       covers:      c-1, c-2, c-4, c-7, c-8
       contract:    - without a PushSpec the script is byte-identical to today's
                    - when the stub curl starts, exit and state=finished are already there and another process can
                      take the host lock; dropping `exec 9>&-` fails this
                    - curl failing, hanging to its limit or missing leaves exit, state, packages and reports exactly
                      as in a run without a push
                    - exit 126, exit 127 and a failed `cd` into the tree each push once, marked failed
                    - the private copy cannot be written: the job still starts, and the result says why it can't send
                    - token, topic and server are not in the text handed to `bash -c`, which is the job's argv
                    - a job sending under `--at` still reads as finished in ParseStatus, never as dead or running
                    - status output without the new lines (an earlier dross's run) parses, with no push result; an
                      unknown result word is "unknown" and its text goes no further

  t-9  Add `dross notify set | show | off`
       files:       internal/cmd/notify.go (new), internal/cmd/notify_test.go (new), cmd/dross/main.go,
                    cmd/dross/testdata/cli_tree.txt, README.md
       description: `set desktop`, `set push --server --topic [--token-stdin]`, `show [--json]`, `off [channel]`.
                    All work outside a repo; inside one, t-1's repo check runs first.
       depends_on:  t-1
       covers:      c-5
       contract:    - a token given on stdin reaches the file and appears in no output of set, show, show --json or
                      any error; show says only that a token is set
                    - there is no flag that takes the token's value
                    - `set push` without --token-stdin, when the server changes, drops the stored token and says so:
                      an old server's token never goes to a new one
                    - an empty stdin, or one with two lines, is refused and the file is unchanged
                    - `set desktop` on another GOOS is refused with the reason
                    - `off push` leaves desktop on; `off` says that runs already dispatched still push from their host
                    - in a repo with `[notify]` in project.toml, set and show refuse, naming the file
                    - `show` without --json support fails TestEveryStructuredShowAcceptsJSON; a new command missing
                      from cli_tree.txt fails TestCLITreeGolden

Wave 3
  t-10 Add `dross notify test`
       files:       internal/cmd/notify_test_cmd.go (new), internal/cmd/notify_test_cmd_test.go (new),
                    internal/remote/push.go, cmd/dross/testdata/cli_tree.txt, README.md
       description: One line per channel and origin. The laptop goes through t-5's senders. The host goes through
                    t-2's own shell, in a temp directory it removes, on every granted host.
       depends_on:  t-2, t-5, t-9
       covers:      c-6
       contract:    - the first channel failing does not stop the rest; every one gets its line, and the exit is non-zero
                    - the host leg runs the same shell functions a run uses: a stub curl returning 401 gives "failed"
                      with the same reason status would show
                    - an unreachable host is a failed line, exit non-zero; it is not skipped
                    - no granted host, or no repo: the line says the host was not tested, and exit follows the rest
                    - no channel configured: exit non-zero, naming `dross notify set`
                    - the token is in no output, and the host's temp directory is gone after success, failure and a
                      dropped connection

  t-11 Watch runs from launchd
       files:       internal/cmd/notify_watch.go (new), internal/cmd/notify_watch_test.go (new),
                    internal/cmd/notify.go, cmd/dross/testdata/cli_tree.txt
       description: Hidden `dross notify watch <repo>`: one pass, then exit. For each recorded run with a channel
                    still open it reads detachStatus and judgeRun, claims, sends and records the result under
                    WithNotify. It sends desktop for every run that ended, and push only for one whose host did not:
                    dead, rebooted, or an exit older than the host's send window with no claim. Hosts are asked at
                    the same time, each with a 45s limit. With no open run left it removes the job, inside WithNotify.
       depends_on:  t-3, t-4, t-5, t-6, t-8, t-9
       covers:      c-1, c-2, c-4, c-9
       contract:    - two passes over a finished run, and a pass from a fresh process: one desktop notification
                    - dead and rebooted: one push and one desktop, marked failed, with exactly the reason that
                      `dross verify status` prints for the same RunStatus; elapsed ends at the last log write
                    - host already pushed, or pushed and failed: the laptop sends no push
                    - exit 30s old with no claim: no push yet; exit 10 minutes old with no claim: one push
                    - the run directory is gone: desktop says so, no push, and the run is not looked at again
                    - unreachable, or "can't be confirmed": nothing is sent, the job stays, and the reason is stored
                      as the last check error; the next good check clears it
                    - one host that hangs does not keep another host's news past the limit
                    - the run is collected while detachStatus is being read: nothing is sent
                    - a run recorded after the pass listed the runs, before the removal: the job stays
                    - finished, notified and not yet collected: the job is removed
                    - the repo directory is gone: the job is removed; a local.toml that can't be read: it stays
                    - `dross notify off desktop` since the dispatch: no desktop notification

  t-12 Close notifications wherever a run is retired
       files:       internal/cmd/verify.go, internal/cmd/verify_replace.go, internal/cmd/verify_cleanup.go,
                    internal/cmd/notify_retire_test.go (new)
       description: retireRun, cancelDetached and recordDispatch pass through WithNotify once the record is cleared or
                    replaced, so a send in progress ends before the command returns and no later one can claim. A
                    cancel that could not reach the host says that the run may still push.
       depends_on:  t-4, t-7
       covers:      c-10
       contract:    - for collect, cancel, replace and a verify that used up the run's results: a sender blocked
                      inside WithNotify delays the command's return, and a claim after the return is refused
                    - a collect refused because the run failed leaves its open notification open
                    - cancel with the host unreachable names the push that may still come; with no push promised the
                      message is today's
                    - WithNotify failing (its file can't be opened) is a warning; the collect still records its verdict
                    - verify_cleanup_test.go and verify_replace_test.go pass unchanged

  t-13 Show deliveries in `dross verify status`
       files:       internal/cmd/verify.go, internal/cmd/notify_status.go (new),
                    internal/cmd/notify_status_test.go (new)
       description: One line per channel that has something to say: the host's push result from the status read, the
                    laptop's from the record. Also the watcher's last check error. The host's result is a closed
                    word, and Go supplies the reason text.
       depends_on:  t-4, t-8
       covers:      c-7
       contract:    - host result `failed http 401` prints the push as failed, with the reason; the state line, the
                      exit code and what `verify results` then collects are the same as without it
                    - claimed with no result and nothing sending: "sending was cut short, it may not have arrived",
                      never delivered
                    - host unreachable: the desktop result still prints from the record
                    - a stored check error prints as "the watcher could not reach helicon: …"
                    - a run with no channel, or from an earlier dross, prints exactly today's lines

Wave 4
  t-14 Wire notifications into the dispatch
       files:       internal/cmd/verify.go, internal/cmd/notify_dispatch.go (new),
                    internal/cmd/notify_dispatch_test.go (new), internal/cmd/verify_detach_test.go
       description: dispatchPlanned reads the config and runs t-1's repo check before it contacts a host, hands the
                    PushSpec to DetachScript, stores the promised channels in the record, and installs the job after
                    the record is written. It prints one line: which channels, or that nothing will be sent.
       depends_on:  t-1, t-4, t-6, t-8, t-11
       covers:      c-1, c-2, c-5, c-7, c-8, c-9
       contract:    - no channel: exactly one extra line, naming `dross notify set`; script, record and exit are
                      today's and launchctl is not called
                    - `[notify]` in project.toml, or a notify.toml that does not parse: refused before the first probe
                      or sync call, naming the file
                    - the launchd install failing: warning, exit 0, run recorded and collectable
                    - install is called after the record is on disk; before it, a first pass would find no run and
                      remove the job
                    - no curl on the host: one warning at dispatch, and the run still starts
                    - a dispatch that fails after the spawn installs no job
                    - on another GOOS with push set, the line says that a run that dies will not be reported
                    - end to end on remotetest's fake host with a stub curl: dispatch, let it finish, run the watcher
                      twice, collect, run it again: one push and one desktop; the same with a package that fails, and
                      with the job SIGKILLed
```

Tasks that edit the same file must be written one after another, although their waves allow otherwise:
- `internal/cmd/verify.go`: t-12, t-13, t-14
- `internal/remote/push.go`: t-7, t-10
- `internal/cmd/notify.go`: t-9, t-11
- `cli_tree.txt`: t-9, t-10, t-11
- `writers.go`: t-1, t-6
- `policy.go`: t-6, t-5
- `not_paths.txt`: t-1, t-4

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 | t-2, t-5, t-6, t-8, t-11, t-14 |
| c-2 | t-3, t-8, t-11, t-14 |
| c-3 | t-3 |
| c-4 | t-2, t-6, t-8, t-11 |
| c-5 | t-1, t-9, t-14 |
| c-6 | t-10 |
| c-7 | t-2, t-4, t-5, t-8, t-13, t-14 |
| c-8 | t-8, t-14 |
| c-9 | t-2, t-4, t-11, t-14 |
| c-10 | t-4, t-7, t-12 |

All 10 criteria are covered.

Two things need a real machine at verify, because tests may not touch them:
- a launchd wake after sleep
- a phone receiving an ntfy push

## Judgment calls

**Need the user**
- **c-10 cannot hold for a cancel that never reaches the host.** The run goes on there and will push. Chose to say so in the cancel's output (t-12). Rejected keeping the record until the host answers, because that changes what `--cancel` does today.
- **A failed push is not sent again by the laptop.** Chose to show it in status. Rejected a laptop resend, because a timed-out POST may have arrived and c-9 outranks a second try. The cost is that a host with no internet gives no push, only desktop.
- **The run's own tests can read the token.** They run as the same user as the private copy, for as long as the run lasts. `notify_config` is locked, so this plan honours it. A write-only ntfy token limits the damage.

**Design**
- **One launchd job per repo, not one per machine.** The repo's own records are then the list of runs. A machine-wide list would be a second store that can disagree with them.
- **Laptop delivery state lives in the run's record, not a separate ledger.** Clearing or replacing the record then ends its notifications with no extra step.
- **Lose one rather than send two.** The claim is written before the send. Rejected claiming after, which repeats a notification after a crash.
- **The laptop has to win the host's claim before it pushes.** Rejected trusting "the process is dead", which can be misread while a sender is alive.
- **"In flight" means a channel is still open, not that the run is uncollected.** Otherwise the job would poll for days after a run finished.
- **The host's shell words the message itself, held to Go by a parity test.** Rejected a generic host text plus details from the laptop, because c-2 wants the reason and c-4 has the laptop asleep.
- **The host's result is a closed word, not curl's text.** Host output then never reaches a message, and the taint gate needs no exemption.

**Behaviour**
- **A notify.toml that does not parse refuses `--detach`.** Rejected a warning: the user is at the keyboard then, and would otherwise learn of it the next morning.
- **A missing curl or a failed launchd install only warns.** The run is worth more than its notification.
- **A `notify` key in local.toml is refused too,** though that file is not tracked. One rule is simpler than one that depends on git state.
- **A run whose directory is gone gives a desktop notification and no push.** Nothing is left to say whether the host had already pushed.
- **A long reason is cut at ntfy's 4096 bytes and says so.** Status has the whole of it.
- **The topic is shown by `show`, but kept out of argv on the host and out of error text.** On ntfy.sh, knowing the topic is enough to read it.

**Scope**
- **`_verify.detached.md` is not changed.** A notification does not collect a run, so the prompt's "arm a watcher" still holds.
- **t-7 is separate from t-2.** Sending once and stopping in time fail differently, and t-7 edits scripts that existing runs depend on.
