Phase run-notifications — 16 tasks across 7 waves

Lens: verification. Each criterion's ideal test came first; a task is the smallest change that lets that test exist.
Names marked (new) do not exist yet; later tasks repeat them without the mark. Tasks sharing a file are never in one wave, except the registries
`internal/cmd/testdata/pathfence_scan/not_paths.txt` and `internal/secretscan/writers.go` (append-only rows): write those tasks one after another.

Rules the contracts below rest on:
- **Who sends the push.** The host's job does, after it records its exit code. The laptop does only when the run is over,
  the run's process is gone, and the host's push state is `armed` or absent. The job leaves `armed` only for the length of a
  POST that may have been delivered, so the two never both send.
- **Who sends the desktop notice.** The laptop only.
- **What a laptop send needs.** A claim in local.toml, taken under the store lock, written before the send.

Wave 1

  t-1  Store the machine's notify config
       files:    internal/notify/config.go (new), internal/notify/config_test.go (new),
                 internal/cmd/testdata/pathfence_scan/not_paths.txt, internal/secretscan/writers.go
       description: Load, validate and save notify.toml: desktop on/off, ntfy server, topic, optional token. The caller passes
                 the path; the package never looks for a home directory. Saves by temp file and rename.
       covers:   c-5
       depends_on: -
       contract:
         - saving over an existing 0644 file leaves it 0600, and the temp file is 0600 before a byte is written; a plain os.WriteFile fails this
         - a missing file means no channel and no error; an unparseable one is an error that names the path and does not contain the CANARY token written on the broken line
         - a server with userinfo, a query, or a scheme other than http/https is refused; a token with an http server is refused, naming https
         - a topic outside [A-Za-z0-9_-]{1,64}, and a token holding a newline, quote or backslash, are refused: either could add a line to the host's curl config
         - JSON and fmt %+v renderings of the loaded config never contain the token
         - without the not_paths.txt rows TestEveryPathShapedFieldIsDeclared fails; without the writers.go entry the writer enum test fails

  t-2  Render the notification text
       files:    internal/notify/message.go (new), internal/notify/message_test.go (new)
       description: One pure function from run facts (project, phase, host, run id, outcome, reason, elapsed, next command) to a
                 title and body, plus the same text split into fixed parts around elapsed and reason for the host to fill in.
       covers:   c-2, c-3
       depends_on: -
       contract:
         - table over finished, failed package, failed early, process gone, rebooted, directory gone: each text holds project, phase, host, outcome and the next command (`dross verify results <p>` / `dross verify <p> --detach` / `dross verify status --cancel <p>`)
         - no rendered text for a finished run contains "pass" or "success" when the names in it do not
         - joining the split parts with an elapsed and a reason equals the whole rendering byte for byte, for every row
         - a run that never started says so instead of "after 0m"; a dead run says how long until its last sign of life
         - a body over 3,500 bytes (30 failed packages) keeps the outcome and next command and ends the package list with "and N more"; ntfy turns a body over 4,096 bytes into an attachment
         - a control character or newline in a project name does not reach the title

  t-3  Claim a notice once per run
       files:    internal/localstore/store.go, internal/localstore/detached_test.go, internal/cmd/testdata/pathfence_scan/not_paths.txt
       description: DetachedRun gains a list of notices (channel, claimed at, result, reason). One mutator claims a channel for a
                 phase and run id under the store lock; another records the result. Neither changes State.
       covers:   c-7, c-9, c-10
       depends_on: -
       contract:
         - 20 concurrent claims for one run and channel: exactly one wins; claims for two channels both win
         - a claim survives reload from disk, so a new process after a restart is refused
         - a claim is refused when the record is gone, or now holds another run id, and writes nothing
         - a claim is refused while the run is noted in HostLeftovers. cancelDetached and retireRun note it there BEFORE they touch the host, so a run seen dead halfway through its own cancel claims nothing; dropping the check fails this
         - that refusal leaves no claim behind: once the note is gone and the record is still there, the claim succeeds (the end of a dispatch looks like this)
         - recording a failed result leaves State, Plan and every other field byte-identical; Store.Save from a stale copy keeps the notices
         - a claimed notice with no result reads as "cut off, may not have arrived" and can't be claimed again

  t-4  Install and remove the launchd job
       files:    internal/notify/launchd.go (new), internal/notify/launchd_test.go (new), internal/gatestate/storelock.go,
                 internal/gatestate/storelock_test.go, internal/secretscan/writers.go, internal/cmd/external_cli_audit_test.go,
                 internal/cmd/subprocargs_audit_test.go
       description: Renders one LaunchAgent per repo (label from a hash of the root path; every 120s and at load; runs the dross
                 binary with the root as an argument), and bootstraps or boots it out through one swappable launchctl seam. A
                 per-repo job lock lets install and self-removal exclude each other.
       covers:   c-1, c-4
       depends_on: -
       contract:
         - the plist parses as XML and has RunAtLoad true, StartInterval at most 240, absolute program path and root; a root with `&`, `<`, a space and a quote survives
         - the root is an argument and not WorkingDirectory: launchd can't start a job whose directory was deleted, and it could then never remove itself
         - the plist has PATH and, when set at dispatch and not launchd's own per-boot socket, SSH_AUTH_SOCK; no other variable of the caller, checked with a CANARY token in the environment
         - installing twice with the same plist calls bootstrap once and never bootout, so a check in progress is not killed; a changed binary path reinstalls
         - bootstrap failing with "operation in progress" is retried and then succeeds; any other failure comes back as fixed prose with the exit code
         - removal deletes the plist before it calls bootout: bootout ends the calling process, and a plist left behind returns at the next login
         - on any GOOS but darwin both do nothing and call no command
         - the launchctl spawn carries an exec-exempt reason (TestEverySpawnSiteGatedOrExempt), and a test that runs launchctl without the seam is a finding of the external-CLI audit

Wave 2

  t-5  Send push and desktop from the laptop
       files:    internal/notify/push.go (new), internal/notify/push_test.go (new), internal/notify/desktop.go (new),
                 internal/notify/desktop_test.go (new), internal/cmd/external_cli_audit_test.go, internal/cmd/subprocargs_audit_test.go
       description: push makes one HTTP POST to <server>/<topic>; desktop runs osascript through a seam. Both return delivered, or a
                 short reason made only of dross's own words and a status or exit code.
       covers:   c-1, c-3, c-6, c-7
       depends_on: t-1, t-2
       contract:
         - httptest server: exactly one request, POST, path /<topic>, body equal to t-2's text, bearer token present only when configured
         - a 302 to a second server is a failure and the second server gets no request, so the token can't follow a redirect
         - a server that echoes the Authorization header in a 403 body: the reason is "HTTP 403" and holds neither the token nor its base64 form
         - refused connection, unknown host and timeout each give a different reason, and a server that never answers returns within the timeout
         - a phase name of `" & (do shell script "touch X") & "` reaches osascript as an argument, never inside the script text; the script text is a constant
         - on GOOS other than darwin desktop reports "not supported on this system" and spawns nothing
         - osascript output reaches no returned error (TestNoSpawnOutputEscapes stays clean with no taint-cleared marker)

  t-6  Add `dross notify set | show | off`
       files:    internal/cmd/notify.go (new), internal/cmd/notify_test.go (new), cmd/dross/main.go,
                 cmd/dross/testdata/cli_tree.txt, README.md
       description: `set desktop`, `set push --topic T [--server URL] [--token-stdin]`, `show [--json]`, `off [channel]`, all on
                 GlobalDir()/notify.toml. Works outside a repo.
       covers:   c-5
       depends_on: t-1
       contract:
         - a token piped to stdin ends up in the file and in neither stdout nor stderr of set, show, show --json or off; show says only whether one is set
         - there is no flag that takes the token's value (checked on the command's flag set)
         - setting the topic again without --token-stdin keeps the token for the same server and drops it for a different one
         - `off push` leaves desktop on; `off` leaves no token anywhere in the file; off with nothing configured exits 0
         - config set while in repo A is what show prints in repo B and outside any repo
         - cli_tree.txt golden, the README row and `notify show --json` (TestEveryStructuredShowAcceptsJSON, TestEveryJSONShowEmitsValidJSON) move in this commit

  t-7  Write the host's sender script
       files:    internal/remote/notify.go (new), internal/remote/notify_test.go (new)
       description: The shell that sends one push from the host with curl: writes the private copy, posts, retries, records the
                 state, deletes the copy. One function used by a run and by `notify test`. States: armed, sending, sent, failed <code>.
       covers:   c-4, c-6, c-7, c-9
       depends_on: t-2
       contract:
         - run by real bash with a stub curl: the token is in neither curl's argv nor any process argument, only in the config file, which is 0600 under umask 000
         - real curl (skipped when absent) against an httptest server parses the config: path, title, body and bearer token arrive intact, with a quote and non-ASCII in the project name
         - curl is run with `-q` first, so the host's own .curlrc can't redirect or log the request
         - could-not-resolve or could-not-connect twice, then success: one delivered push, state sent. A timeout after connecting is not retried, because it may have arrived; a 403 is not retried
         - state is `sending` whenever a POST may have reached the server, and `armed` between attempts that never connected
         - with every attempt failing, the sender ends within 240s by its own bounds (the constants are summed in the test) and leaves `failed` with curl's exit code or the HTTP status, never the server's text
         - the private copy is gone after sent and after failed; with it removed beforehand nothing is posted
         - no curl on the host: state failed with a code that renders as "curl is not installed on <host>"

Wave 3

  t-8  Refuse channels named in a repo
       files:    internal/project/project.go, internal/project/project_test.go, internal/cmd/notify.go,
                 internal/cmd/notify_test.go, internal/cmd/testdata/pathfence_scan/not_paths.txt
       description: A trap field makes Load refuse any [notify] table in project.toml, on the remote_host precedent. A check of the
                 .dross root refuses a .dross/notify.toml. Wave 3 because the message names `dross notify set`, which must resolve.
       covers:   c-5
       depends_on: t-6
       contract:
         - project.toml with [notify] and any one of topic, server, token, desktop or an unknown key: Load fails, names the key and `dross notify set`, and does not print the value
         - an empty [notify] table is refused too; a project without one loads and round-trips byte for byte
         - .dross/notify.toml present: the check returns a refusal naming the file; its content is never parsed
         - `notify` is not a key of `dross local set`, and a tracked local.toml is still refused unread
         - with a valid machine config, a hostile repo gets a refusal, never the repo's address and never a silent fallback to the machine's

  t-9  Send from the detached job
       files:    internal/remote/remote.go, internal/remote/remote_test.go
       description: DetachScript takes an optional notice. The outer script writes the private copy and `armed`; the job, once exit and
                 state are on disk, lets go of the host lock, works out outcome, reason and elapsed, and calls t-7's sender.
       covers:   c-1, c-2, c-4, c-7
       depends_on: t-7
       contract:
         - with no notice the script is byte-identical to today's (golden taken before the change)
         - run by real bash: exit code, `exit`, `state`, `packages` and `log` are byte-identical for curl succeeding, failing, hanging and missing
         - `exit` and `finished` are on disk while curl still hangs, and fd 9's lock can be taken by another process at that moment (NeedFlock)
         - a tool that exits non-zero, a failed cd (1), no flock (127) and a refused lock (126) each send a failed notice
         - the token is not in the `bash -c` argument, which `ps` shows for the whole run; it appears only in the text piped to `bash -s`
         - SIGKILL of the job before `exit` sends nothing and leaves `armed`
         - a private copy that can't be written still starts the run
         - the script passes `bash -n`, and curl's output reaches neither the log nor stdout

  t-10 Withdraw the notice with the run
       files:    internal/remote/cancel.go, internal/remote/runtree.go, internal/remote/treesweep.go,
                 internal/remote/notify_withdraw_test.go (new)
       description: Drop, keep and sweep first delete the private copy and wait, bounded by one request's timeout, for a POST in
                 progress. Cancel already ends the process group; it gets the same step for a job it can't confirm.
       covers:   c-9, c-10
       depends_on: t-7
       contract:
         - sender waiting between two attempts, then DropScript: no curl call starts after the script returns; the same for KeepScript and for CancelScript in its killed and its "could not confirm" outcome
         - a POST in progress when DropScript starts has ended by the time it returns, and the wait is bounded when curl ignores its own limit
         - KeepScript on a failed run whose sender is still retrying succeeds, instead of refusing with "is still running"
         - after KeepScript or a sweep keeps a dead run's directory, no file in it contains the token
         - on a run with no private copy each script does what it does today, including on a run that is already gone

Wave 4

  t-11 Show failed deliveries in status
       files:    internal/remote/remote.go, internal/remote/remote_test.go, internal/cmd/verify.go, internal/cmd/verify_status_test.go,
                 internal/cmd/verify_outcome.go
       description: StatusScript also reports the push state, whether the job is still there, when `exit` was written and when the log
                 last grew. `verify status` prints one line per failed or cut-off delivery, from the host's state and the record's
                 notices. One function gives the reason for an outcome, for status and notices alike.
       covers:   c-2, c-3, c-7
       depends_on: t-3, t-9
       contract:
         - a failed push prints its channel and reason under the run ("push from helicon failed: HTTP 403"); sent, armed and no notice print nothing
         - the state line, the exit code of `verify status` and of `verify results`, and the collected tests.json and verify.toml are the same for a failed and a delivered push
         - host unreachable: failed laptop deliveries still print, from the record
         - the process is asked about before the push state is read; a job that goes from armed to sent between the two reads is never reported as gone and armed
         - an unknown push state, or output from a host dispatched by an earlier dross, parses without error and reads as unknown and absent
         - a run read 8 hours after it ended has elapsed measured to the end of the run, not to now; a dead run's is measured to its log's last write
         - TestHostReasonMatchesStatus: over every judgeEnded branch, the reason t-9's shell writes from real `packages` and `exit` files equals the text judgeRun gives for the same files; rewording either side alone fails

  t-12 Add `dross notify test`
       files:    internal/cmd/notify_sample.go (new), internal/cmd/notify_sample_test.go (new), internal/cmd/notify.go,
                 cmd/dross/testdata/cli_tree.txt, README.md
       description: Sends a sample on each configured channel from the laptop, and a push from every granted host through t-7's sender in a
                 temporary 0600 file. One line per send. Uses no run and no local.toml write.
       covers:   c-6
       depends_on: t-5, t-7, t-8
       contract:
         - desktop and push configured, one host granted: three lines (laptop desktop, laptop push, host push), each delivered; exit 0
         - each of the three failing alone: its line says failed with the reason, the other two are still tried, exit is non-zero
         - host unreachable is a failed line and not an abort; two granted hosts give two lines
         - no host granted, or run outside a repo: the laptop sends happen, one line says no host was tested, and exit follows the laptop's results
         - nothing configured: says so, exits non-zero and contacts nothing
         - a [notify] table in the repo stops it before the first send
         - the host sends through t-7's function (stub curl on the fake host sees `-q` and a config file), and the temporary file is gone after success, failure and a dropped connection

Wave 5

  t-13 Check runs from the launchd job
       files:    internal/cmd/notify_watch.go (new), internal/cmd/notify_watch_test.go (new), internal/cmd/telemetry.go,
                 internal/cmd/telemetry_test.go, cmd/dross/testdata/cli_tree.txt
       description: Hidden `dross notify watch --root <path>`: one pass over the repo's recorded runs. For a run that is over it claims,
                 then sends, desktop always and push by the rule at the top; then removes the job when nothing is left to wait for.
       covers:   c-1, c-2, c-3, c-4, c-7, c-9, c-10
       depends_on: t-3, t-4, t-5, t-8, t-11
       contract:
         - finished run, host push sent: one desktop notice, no push. Dead, and rebooted: one of each, marked failed, with the reason `verify status` prints for the same status (compared to printDetachedStatus output)
         - host state armed with the job gone and an exit code on record (killed between exit and send): the laptop pushes. Sending, sent, failed, or job still there: it does not
         - ten passes, and a pass in a new process after a send that failed or was cut off, add no second send on any channel
         - record cleared, replaced, or noted for cleanup while the status read is out: nothing is sent; claiming before the read, or sending before the claim, fails this
         - scheduled, running, unconfirmed and unreachable send nothing and keep the job; the next pass after the host answers sends
         - run directory gone with the record still there: one failed notice saying that, then the job goes
         - one run whose host hangs does not keep another run's notice from going out, and the pass ends by its own deadline: launchd starts no second pass while one runs
         - last run handled: the job is removed under t-4's lock after re-reading the records, so a run recorded in between keeps it; repo deleted, or every channel turned off: removed too
         - an unset name in mutation_remote_env does not stop it: launchd has none of the shell's variables, so it must not go through ReadRemoteGrants
         - a pass changes no State, writes no telemetry event and no file but local.toml, and finds the repo by --root with the working directory at /

Wave 6

  t-14 Arm notifications at dispatch
       files:    internal/cmd/verify.go, internal/cmd/verify_detach_test.go, internal/cmd/hermetic_env_test.go,
                 internal/cmd/verify_isolation_test.go
       description: dispatchPlanned loads the machine config, checks the repo for channels, hands DetachScript the notice and, after the run
                 is recorded, installs the job. It prints which channels will be told, or that none will.
       covers:   c-1, c-5, c-7, c-8
       depends_on: t-9, t-10, t-13
       contract:
         - no config: the spawned script, the probe's tool list and the record equal today's, no launchctl call is made, and exactly one added line says no notification will be sent and names `dross notify set`
         - a [notify] table or .dross/notify.toml is refused before the probe and the push
         - the job is installed after the record is written: with it first, a pass in between finds no run and removes it
         - unreadable notify.toml, no curl on the host, or a failing launchctl: the run is dispatched and recorded, exit 0, and a warning says which channel won't work
         - push only still installs the job, since only the laptop can report a run that died; on GOOS linux no job is installed and a line says a run that dies unannounced is not reported
         - a dispatch that fails and is abandoned installs no job; one where every file is carried prints no notification line
         - the token is in the script piped to ssh and not in the record, stdout, stderr or any error, including the spawn failure's
         - TestMain makes the launchctl, osascript and push seams fail the test when a test reaches one without stubbing it

Wave 7

  t-15 Prove one notice per run end to end
       files:    internal/cmd/verify_notify_e2e_test.go (new)
       description: Real scripts on internal/remotetest's fake host with a counting stub curl and a counting desktop seam: dispatch, run,
                 watch passes, then collect, cancel or replace, interleaved at fixed points.
       covers:   c-1, c-2, c-4, c-7, c-9, c-10
       depends_on: t-10, t-12, t-14
       contract:
         - matrix of {finished, failed package, cut short, killed, killed between exit and send} by {watch before, during, after the host's send; watch twice; watch after a new process}: every channel counts exactly one
         - laptop away (ssh shim answers 255) for the whole run: a finished and a failed run each still count one push from the host; desktop counts one on the first pass after ssh is back
         - cancel, collect and replace, each placed before the send, between two attempts, and between the watcher's read and its claim: the counters do not move after the command returns
         - collected tests.json and verify.toml are identical with notifications off, delivered and failing
         - after each ending, no file under the fake host's root contains the CANARY token
         - the body the stub curl got equals the body the laptop would send for the same run, elapsed included

  t-16 Document notifications
       files:    assets/prompts/_verify.detached.md, assets/testdata/prompt_instructions.txt, internal/cmd/verify_prompt_test.go,
                 internal/cmd/prompt_expand_test.go, README.md, ARCHITECTURE.md
       description: The partial says what `--detach` prints about notifications, that a finished notice is not a verdict, and how a failed delivery
                 shows in status; the in-session watcher stays. README gets setup and the limits; ARCHITECTURE gets who sends what and why it is once.
       covers:   c-3, c-6, c-7, c-8
       depends_on: t-12, t-14
       contract:
         - each phrase the partial quotes (no-channel line, failed-delivery line) is checked against the function that prints it, so rewording either side fails
         - the partial must keep the arm-a-watcher instruction: a test fails if notifications are offered in its place
         - README states: desktop on macOS only, a dead run is reported once the laptop is back, ntfy.sh topics are readable by anyone who knows the name, `notify off` does not reach runs already dispatched
         - prompt_instructions.txt and the size pins move in the same commit, and every `dross notify` form in the docs resolves (TestReadmeAdvertisesOnlyRealCommands)

## Coverage

- c-1 -> t-4, t-5, t-9, t-13, t-14, t-15
- c-2 -> t-2, t-9, t-11, t-13, t-15
- c-3 -> t-2, t-5, t-11, t-13, t-16
- c-4 -> t-4, t-7, t-9, t-13, t-15
- c-5 -> t-1, t-6, t-8, t-14
- c-6 -> t-5, t-7, t-12, t-16
- c-7 -> t-3, t-5, t-7, t-9, t-11, t-13, t-14, t-15, t-16
- c-8 -> t-14, t-16
- c-9 -> t-3, t-7, t-10, t-13, t-15
- c-10 -> t-3, t-10, t-13, t-15

Not provable by a hermetic test: that real launchd starts the job after a real restart or wake, that macOS shows the notice, and that a
phone gets the push. For c-1 and c-4 `/dross-verify` needs one attended run on helicon with the laptop asleep, and one restart with a run out.

## Judgment calls

- Push ownership: decided by run state on the host, with the laptop as fallback only while the state is `armed` or absent. Rejected: both sides send and share a claim file over ssh, because the laptop can't claim while offline, which is when it matters.
- Ambiguous push failures: a timeout after connecting is not retried and shows as failed. Rejected: retrying it, because it can deliver twice and c-9 is absolute.
- Claim before send: a laptop pass killed between the two loses that notice, and status says so. Rejected: send then record, which repeats after a crash.
- Remaining window for c-10: a cancel that lands after the laptop's claim, in the moment before its send, can't stop it. Rejected: holding the store lock across the send, which would block dispatch and collect on a slow network. The host side has no such window, because withdraw waits.
- Failure reason on the host: recomputed in shell and pinned to judgeRun by a differential test. Rejected: leaving it out of the push, which breaks c-2 with the laptop off; and installing dross on the host.
- Reasons for failed deliveries: status and exit codes in dross's words. Rejected: quoting the server's or curl's text, which can echo the token and trips the taint audit.
- Run directory gone from the host: one failed notice. Rejected: silence, because the user would wait for a run that can't report. The leftover check keeps a cancel in progress from looking like this.
- launchd job: one per repo with the root as its argument. Rejected: one per machine, which needs a list of repos that can go stale; and one per run, which multiplies ssh polls.
- Interval 120s, not the 5 minutes the criterion allows, because launchd skips ticks during sleep and a pass takes time.
- `notify test`: tries every granted host, since a dispatch can land on any of them, so one host being down makes it exit non-zero. Rejected: only the first that answers, which hides a host that can't reach ntfy.
- Token over http: refused, even on a LAN. Rejected: a warning, because the host sends it unattended on every run.
- Missing curl on the host: a warning and a dispatch, with the laptop sending the push later. Rejected: refusing the dispatch, because c-7 says notifications never affect a run. c-4's laptop-off push is not met on such a host, and the warning says so.
- `notify off` does not recall copies already on hosts; it is documented. Rejected: an ssh to each host from `off`, which would fail exactly when the user is offline.
- End-to-end matrix as its own task (t-15), after wiring. Rejected: spreading it over t-9 to t-14, where no single task has both senders to race.
- Locked decisions: all three are honoured as written. Desktop notices stay macOS only, and on other systems a run that dies without an exit code is reported by nobody.
