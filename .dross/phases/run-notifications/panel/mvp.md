# MVP-lens draft

Phase run-notifications — 6 tasks across 5 waves

Shape: the host job pushes when it records an exit. A launchd job on the Mac, one per repo, does the rest: desktop
notifications, and the push for a run that died. Two one-shot claims give "at most one": a file rename in the run's
host directory (push) and a stamp on the run's record (desktop). Collect, cancel and replace already remove both, so
c-10 needs almost no code of its own.

```
Wave 1
  t-1  Add machine-wide notify config and message
       files:    internal/notify/config.go (new), internal/notify/message.go (new),
                 internal/notify/config_test.go (new), internal/notify/message_test.go (new),
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       covers:   c-3, c-5
       description:
         Load/Save/Validate of notify.toml (desktop on/off, ntfy server, topic, token). Save writes 0600 whole-file.
         RefuseRepoConfig(root) refuses a `notify` table in .dross/project.toml or .dross/local.toml, and any
         .dross/notify.toml. Message{Project, Phase, Host, Outcome, Why, Elapsed} renders the one text every channel
         sends: finished -> `dross verify results <phase>`, failed -> `dross verify status`.
         New toml string fields go in not_paths.txt. The package imports neither internal/cmd nor internal/remote.
       depends_on: none
       contract:
         - saving over an existing 0644 notify.toml leaves it 0600; a missing file loads as "no channel", not an error
         - project.toml with `[notify]` / `topic = "x"` is refused, naming the file, the key and `dross notify set`;
           the same for local.toml and for a .dross/notify.toml; a repo with none of them passes
         - a topic with a slash, space, quote or newline is refused; so are a server with userinfo, a query, or a
           scheme other than http(s), a token with whitespace or a quote, and a token paired with an http:// server
         - no validation error contains the token
         - a finished message says "finished" and never "pass"/"passed"; a failed one says "failed" and carries Why
         - every message names project, phase, host, outcome, elapsed and one dross command; a run that never started
           says so instead of printing an elapsed time of 0
         - dropping a new field's row from not_paths.txt fails pathfence_fields_test.go

Wave 2 (depends t-1)
  t-2  Send from the laptop and manage launchd
       files:    internal/notify/laptop.go (new), internal/notify/launchd.go (new),
                 internal/notify/laptop_test.go (new), internal/notify/launchd_test.go (new),
                 internal/cmd/external_cli_audit_test.go
       covers:   c-4, c-6
       description:
         laptop.go: Push (one POST, 20s timeout, no redirects) and Desktop (osascript, text passed as argv after `--`,
         never spliced into the script). launchd.go: render the plist, Install and Remove one job per repo, labelled
         from a hash of the repo path. The plist has RunAtLoad and StartInterval 120, runs
         `<dross> notify watch <repo>`, and carries the dispatching shell's PATH and SSH_AUTH_SOCK, without which ssh
         under launchd finds no key. Spawns go through one package var, with exec-exempt markers; osascript and
         launchctl join unvendoredCLIs and externalCLISeams. Both live here because internal/cmd may not import
         os/exec, net/http or toml (boundary_test.go).
       depends_on: t-1
       contract:
         - against httptest: one POST to /<topic> with the message as body and the bearer token when set; a 403 is an
           error with the status code and without the token or the response body
         - a 302 to another server is reported as failed and that server never receives a request
         - a message holding `" & do shell script "x"` reaches osascript as one argv element after `--`, and the
           script text is the same constant for every message
         - off macOS, Desktop and Install return "macOS only" and spawn nothing
         - the plist decodes with the repo path as one argument (path with a space and `&`), StartInterval <= 240,
           RunAtLoad true, and never the ntfy token or topic
         - Install twice leaves one job; Remove deletes the plist BEFORE bootout, since bootout ends the caller
         - launchctl exiting non-zero is an error with fixed prose; its output is not in the message
           (TestNoSpawnOutputEscapes stays green with no new marker)

  t-3  Push from the host when a run ends
       files:    internal/remote/push.go (new), internal/remote/push_test.go (new),
                 internal/remote/remote.go, internal/remote/treesweep.go
       covers:   c-1, c-2, c-3, c-4, c-7, c-9, c-10
       description:
         push.go renders: the private copy (a curl config file in the run directory, written under umask 077 by the
         outer script, so the token is in no argv), and `__dross_push <run dir>`, which claims by renaming that file,
         closes fd 9, sends with `curl -q -K` (20s limit, no redirects), records `sent` or `failed <curl exit> <http
         code>` and deletes the copy. DetachScriptPush(…, *Push) is DetachScript plus this, called after `exit` and
         `state` are written, the 126/127 lock refusals included; DetachScript delegates with nil. The shell builds the
         failure reason from exit + packages, in judgeEnded's words. PushScript(run dir, message) is the same function
         over ssh with the text supplied. SampleScript does it in a temp directory for `notify test`.
         StatusScript/ParseStatus gain notify=pending|sending|sent|failed and ended= (mtime of `exit`, else of `log`).
         `__dross_keep` deletes the private copy first.
       depends_on: t-1
       contract:
         - the rendered job, run by real bash with a stub curl, sends once after `exit` exists and holds the right code;
           calling the push before setExit fails this
         - curl missing, exiting 7, returning 403, or hanging to its limit: exit, state, packages, log and the reports
           are byte-identical to a run with no push, and the record says which it was
         - while the push hangs, fd 9 is closed and another process gets the host lock at once
         - two concurrent pushes for one run directory give one curl call; a third later gives none
         - with the run directory gone (collect, cancel), or the copy gone (KeepScript, sweep of a dead run), a push
           makes no curl call and exits 0
         - the 126 and 127 lock refusals each send a "failed" push
         - the token appears in no argv: not in the detached `bash -c` text, not in curl's (stub records both); the copy
           is 0600 while the run is out and gone after sent, after failed and after KeepScript
         - a package name with a quote, `%s` or `$(x)` reaches the body as written
         - DetachScript's output for a run with no push is byte-identical to today's
         - status lines: a run dispatched without a push parses with no notify state; a garbled notify= value is an
           unreadableField error that does not repeat the host's text; ended= of a dead run is its log's mtime

Wave 3 (depends t-1, t-2, t-3)
  t-4  Add dross notify set, show, test, off
       files:    internal/cmd/notify.go (new), internal/cmd/notify_test.go (new),
                 cmd/dross/main.go, cmd/dross/testdata/cli_tree.txt, README.md
       covers:   c-5, c-6
       description:
         `set --desktop`, `set --topic T [--server URL] [--token-stdin]`, `show`, `test`, `off [desktop|push]`.
         `test` sends the sample from the laptop on each channel, then the push again from every granted host
         (localstore.ReadRemoteGrants, over an ExecScript seam), one line each. Every subcommand calls RefuseRepoConfig
         when run in a repo. `off` says that runs already dispatched still push.
       depends_on: t-1, t-2, t-3
       contract:
         - desktop ok, laptop push ok, host push 403: three lines, the last "failed" with its reason and the host's
           name, and a non-zero exit; all delivered exits 0
         - one failing channel does not stop the ones after it from being tried
         - host without curl prints "curl is not installed on <host>"; an unreachable host is a failed line too
         - with a channel set and no granted host, the host line reads "skipped: no host granted" and exit stays 0;
           with no channel configured, `test` exits non-zero and names `dross notify set`
         - the token from stdin is in no output of set, show, test or off, nor in any error; show says "token: set"
         - there is no flag that takes the token as a value; `set --desktop` off macOS is refused and writes nothing
         - in a repo whose project.toml has `[notify]`, `test` refuses and sends nothing
         - cli_tree.txt lists the four commands (TestCLITreeGolden)

Wave 4 (depends t-2, t-3, t-4)
  t-5  Watch a repo's runs from launchd
       files:    internal/cmd/notify_watch.go (new), internal/cmd/notify_watch_test.go (new),
                 internal/localstore/store.go, internal/localstore/detached_test.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt, cmd/dross/testdata/cli_tree.txt
       covers:   c-1, c-2, c-4, c-7, c-9, c-10
       description:
         Hidden `dross notify watch <repo>`: one pass, no loop. For each recorded run: read status, judge with judgeRun;
         if over and notify=pending, send PushScript through the host; then ClaimNotice(phase, run id) and send the
         desktop notification. DetachedRun gains noticed_at and notice_error; ClaimNotice sets the first under the
         store's lock and fails when the run is no longer the phase's record. When every record is noticed, or the repo
         is gone, it removes the job, deciding under gatestate.WithLocalStore so a dispatch cannot slip in between.
       depends_on: t-2, t-3, t-4
       contract:
         - finished, failed-package, failed-early, dead and rebooted each give one desktop notification whose reason is
           judgeRun's `why`, the text `verify status` prints for the same status
         - dead with notify=pending: one PushScript to the record's host, not today's grant; notify=sent: none
         - a second pass, and a pass from a fresh process on the same local.toml, send nothing
         - host unreachable: nothing sent, nothing claimed, job stays; the next pass, with the host back, notifies
         - "can't be confirmed", scheduled, running and gone send nothing; gone counts as over for removing the job
         - record cancelled, collected or replaced between the status read and the send: ClaimNotice refuses, no desktop
           notification; two passes racing for one run send one
         - osascript failing: notice_error holds the reason, the run's recorded state is unchanged and it is not retried
         - a finished run noticed 8h after it ended reports its own duration, from ended=, not 8h more
         - the job is removed when the last run is noticed and kept while one is out; a run recorded while the pass is
           deciding ends up with a loaded job
         - a local.toml without the new fields loads, and Save keeps them (detached_test.go)

Wave 5 (depends t-3, t-4, t-5)
  t-6  Wire detach and status to notifications
       files:    internal/cmd/verify.go, internal/cmd/verify_notify_test.go (new),
                 assets/prompts/_verify.detached.md, assets/testdata/prompt_instructions.txt
       covers:   c-1, c-2, c-3, c-5, c-7, c-8
       description:
         detachVerify calls RefuseRepoConfig before a host is asked for anything. dispatchPlanned builds the Push from
         notify.toml, uses DetachScriptPush, and once the run is recorded installs the launchd job (macOS, any channel).
         With no channel it prints one line. printDetachedStatus adds a line per failed delivery: the host's record for
         push, notice_error for desktop. The prompt says a notification arrives by itself and what status shows; the
         in-session watcher instruction stays.
       depends_on: t-3, t-4, t-5
       contract:
         - no channel: the dispatched script equals DetachScript's, no job is installed, and exactly one added line says
           no notification will be sent and names `dross notify set`
         - `[notify]` in project.toml: --detach refuses before probe, push or spawn (detachRecorder logs no step)
         - an unreadable notify.toml or a failed launchctl is a warning; the run is dispatched, recorded, exit 0
         - the job is installed only after the record is written; a dispatch that fails installs none
         - table over judgeEnded's cases (one and two failed packages, exit 1 with some and with no reports, no packages
           list, reportless exit 0): the text the host's shell pushes, run by real bash, equals Message rendered from
           judgeRun's verdict; changing a word in either fails this
         - status of a finished run whose push got a 403 still says finished and collectable, plus one line with the
           reason; collect of that run returns the same exit code and writes the same tests.json as with no push
         - the record, dispatch output and local.toml never contain the token
         - TestDispatchReturnsWithoutWaiting and the dispatchOrder test pass unchanged
```

## Coverage

| criterion | tasks |
|---|---|
| c-1 | t-3 (push), t-5 (desktop), t-6 (wiring) |
| c-2 | t-3 (failed with an exit code), t-5 (dead, rebooted), t-6 (same-reason proof) |
| c-3 | t-1 (text), t-3 (rendered on host), t-6 (equality proof) |
| c-4 | t-2 (interval, restart), t-3 (push without the laptop), t-5 (catch-up) |
| c-5 | t-1 (config, refusal), t-4, t-6 (where it is refused) |
| c-6 | t-2 (laptop senders), t-4 (command) |
| c-7 | t-3 (run untouched), t-5 (desktop failure kept), t-6 (status lines) |
| c-8 | t-6 |
| c-9 | t-3 (push claim), t-5 (desktop claim) |
| c-10 | t-3 (copy gone), t-5 (claim refused) |

10 of 10 covered.

## Judgment calls

- **One launchd job per repo**, not one per machine: a single job would need a machine-wide registry of repos with runs, kept in step with every local.toml.
- **A dead run's push goes out through its host**, not from the laptop: the claim is then the same file in both cases, so host and laptop can never both send. A run is only judged dead by a host that answered.
- **Claim before sending, one attempt, no retry**: a lost reply cannot be told from a lost request, and c-9 forbids a second push. The cost is that a network blip loses that push; status shows it (c-7).
- **The host records only curl's exit and the HTTP code**, not the server's message: Go turns the numbers into prose, so no remote text reaches an error and no taint marker is needed.
- **The failure reason exists twice, in shell and in judgeEnded**: the laptop may be off, so Go cannot judge it. The alternative was putting a dross binary on the host. t-6's equality table guards the drift.
- **Repo-supplied config is refused by `--detach` and `dross notify`**, not in project.Load: Load would brick every dross command in the repo, and no other command sends anything.
- **DetachScriptPush beside DetachScript**, not a changed signature: about 20 call sites, mostly tests, stay as they are.
- **`ended` is read from file mtimes** (`exit`, else `log`), not a new stamp: the log's 10s beat already dates a death.
- **Failed messages point at `dross verify status`**, not at `--detach`: the host cannot know whether a resume is possible, and status says so.
- **`notify test` tries every granted host**, not only the first: a dispatch may pick any host in the pool.
- **`set --desktop` is refused off macOS**, and there is no Linux desktop sender: locked laptop_watcher sends only the host's push there.
- **`verify results` does not mention failed deliveries**: c-7 asks for `verify status` only.
- **t-5 lists 6 files**: two are golden/ledger companions; splitting the claim field from its only user would add a one-field task.
- **Risk, not solved here**: after a laptop restart the recorded SSH_AUTH_SOCK may name an agent that is still locked. The job stays and retries every 2 minutes, so the news is late rather than lost.
- **Limit of the locked notify_config**: a dead run's token copy cannot be deleted while its host is down. The watcher's push, a sweep, a replacement or a cancel deletes it once the host answers.
- No locked decision is overridden.
