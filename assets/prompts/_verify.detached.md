When the mutation leg is long — a big Go repo, a remote host, anything you would
not want to sit through — do not hold the session waiting for it. Dispatch it and
come back:

```
dross verify <phase> --detach            # returns immediately; the run outlives the connection
dross verify <phase> --detach --at 02:00 # same, but the host starts it off-hours
```

The run is owned by the host from that moment: the link can drop, the laptop can
close, the session can be `/clear`ed. It measures its own copy of the sources, so
a `dross test`, another verify or another phase's dispatch to the same host
changes nothing in it. It is collected in this session or a completely new one:

```
dross verify status                       # what is in flight, and where
dross verify results <phase>              # collect it; writes tests.json + verify.toml
```

**The dispatch fixes what the run measures and what it carries.** Like an attached
re-verify, `--detach` sends only the files that have to be measured (`--full`
sends every in-scope file) and prints `re-measuring N file(s), carrying M` first.
When every file can be carried it dispatches nothing and writes the record here, so
there is no run to collect. The results to carry are saved with the run: an edit
before the collect changes nothing in the merge, and neither does a commit or
another verify of the phase. The collect names the files changed since the
dispatch, and the next `dross verify` takes those changes into account. The collect
also replaces the record of any verify of the phase made in between, so don't start
one while its run is out. The one exception is a file reused from a dead or failed
run (below).

**A changed non-Go file is refused at dispatch.** A detached run measures the Go
leg only, so when a file of another leg has to be measured (it changed, it was never
measured, or `--full` was passed), `--detach` refuses before it contacts a host,
naming the file and its leg. Run `dross verify <phase>` attached instead; a later
`--detach` carries that file while nothing its result depends on changes. A non-Go
file that can be carried is no reason to refuse.

**Arm a watcher in the same turn as the dispatch — never hand back "collect it
later".** The user juggles other work and will not remember to come back. Start a
background watcher (in Claude Code, the Monitor tool) whose script polls
`dross verify status` every ~2 minutes, prints a line **only when the run's
`state` changes**, and exits once it is none of `scheduled`, `running` and
`can't be confirmed`. A state it cannot parse prints too, so a crash is never
silence. A watcher the tool times out is re-armed on each expiry until the run
reaches a final state; a quiet expiry means the state did not change, not that
the run failed. A plain background shell loop is the wrong vehicle for a
multi-hour leg — the harness may reap it before the run ends. When the watcher
reports a final state, collect with `dross verify results <phase>` and carry on
with the criterion mapping.

**A notification is for the user, not for this session.** When the run ends, dross
can tell the user on their desktop or phone. Nothing of that reaches you, so arm the
watcher whatever the dispatch says. Its `notify:` line names the channels to expect,
`desktop`, `push` or both, or says what is missing:

- **`no notification will be sent`** — when it goes on with how to turn one on, this
  machine has no channel configured. Tell the user once that `dross notify set` does
  that, and go on: the run is not affected. Otherwise a warning gives the reason.
- **`a run that dies will not be reported`** — the host sends its push when the run
  ends, but a run that dies there sends none, and nothing on this machine will.

A notification that says `finished` is not a verdict. It means there are results to
collect, and the command it names is `dross verify results <phase>`.

A notification that did not get through changes nothing about the run: its state, its
results and the exit codes below are the same. `verify status` shows it under the
run's state, and it is no reason to dispatch again:

- **`push from <host> failed: <reason>`** — the host could not send the push.
- **`<channel> notification from this machine failed: <reason>`** — this machine could
  not send it.
- **`sending was cut short, it may not have arrived`** — the sender was stopped before
  it recorded a result.
- **`the watcher could not reach <host>: <reason>`** — this machine's background check
  got no answer from the host. It tries again every two minutes.

Give the user the reason. `dross notify test` sends a sample through every channel, so
they can check a fix before the next run.

`verify results` writes the same two artefacts an attached run does, through the
same pipeline, so everything below — the criterion mapping, the survivor
cross-check, the verdict — is unchanged. A detached verdict is not a second-class
one.

**A non-finished result is not a verdict about the code.** `verify results` exits
`10` scheduled, `11` running, `12` the run produced nothing measurable, `13` the
host was unreachable, `14` the run is gone. `12` includes a run whose process died,
one where a package failed before its report, and one that was cut short before
all its packages had run. `13` includes a run that can't be confirmed: the host
answered, but holds too little to tell whether the run is alive. Only `12`, `13`
and `14` need action, and none of them is a red suite — a run that **did not
report** says nothing about the tests. On `10` or `11` the run is alive and fine:
wait and collect again. Never fill in verify.toml from a run you did not collect.

What to do about each, with the state `verify status` prints for it:

- `12`: `failed — process gone, and it recorded no exit code`,
  `failed — host rebooted since it started`,
  `failed — no report from <package> (exit <n>)`, or
  `failed — exited <n> before all its packages had run (<n> had)`. `verify results`
  pulls the host's log and prints its path: read there what went wrong. Then dispatch
  again, with no cancel first: `--detach` replaces a run that died or failed and
  resumes it, so the files it finished are reused. It names the run it replaced.
- `13`: the host did not answer, or the state is `can't be confirmed`. The run may
  still be going, so ask again later. `dross verify status --cancel <phase>` gives
  it up, and what it measured with it.
- `14`: `gone`. Clear the record with `dross verify status --cancel <phase>`, then
  dispatch again.

**A run that died or failed is resumed, with no flag.** The next `--detach`, or an
attached `dross verify <phase>`, reuses the files it finished and measures the rest.
A file is finished when the run has a result for every mutant in it, even if its
package never completed. With a gremlins config in the project, only the files of a
package that ended with a report are. `verify status` and `verify results` say how
far the run got:

- **`finished <n> of <m> in-scope files`** — dispatch again. The verify prints
  `resuming run <id> on <host>: reusing <n> file(s), measuring <m>`, and its ETA is
  for the measured files only.
- **`finished all <m> in-scope files`** — `--detach` dispatches nothing and writes the
  record from what the run measured. There is no run to collect.
- **`finished at least <n> of <m> in-scope files`** — the connection was lost before
  the run's own results could be read. Ask again once the host answers.
- **`can't be resumed: <reason>`** — or its files are `all of them on record already`.
  When the reason is a lost connection or a tool still running there, wait and ask
  again. Otherwise dispatch: the verify makes its normal plan and prints
  `not resuming run <id>: <reason>`.

What a resume does with the finished files:

- **Some are measured again.** A file with a result from the last two minutes before
  the run ended is, because a host going down can make a mutant look killed. So is a
  file that a re-verify would measure for what changed since the dispatch. Status
  leaves the first kind out of its count, and not the second.
- **None is reused when the run can't vouch for them.** That is when it finished no
  file, its log is missing or unreadable, or an earlier dross dispatched it. `--full`
  reuses nothing either.
- **`--cancel` throws the finished files away.** Never cancel a dead or failed run
  that you mean to dispatch again.
- **A newer result beats a reused one at collect.** That is a result another verify of
  the phase recorded while the resumed run was out. When its record can't be used, the
  collect warns and the file counts as not measured until the next verify.
- **The run is over once a verify has recorded its results.** That verify prints
  `recorded the results of run <id> on <host>`, or collects the run that resumed it,
  and the files on the host are removed. It is kept when the connection was lost
  before its log was read and a file still has no result. A resumed run that dies too
  is resumed the same way, with the finished files of both.

`--detach` still refuses while the recorded run is scheduled, running, finished
but not collected, unconfirmed, gone, or on a host that does not answer, unless dross
has already seen the run dead or failed. Then it goes ahead, and measures again what
that run had measured itself, so wait for the host if that was hours of work. It also
refuses while something a failed run started is still running on the host, as a
mutation tool can be after the shell around it was killed, and when the connection is
lost while a dead run's results are read
(`the results of run <id> could not be read`). The refusal names the way out.

**Judge a running run by `dross verify status`, not by the clock.** It prints
`elapsed <d> of ETA ~<x> (<basis>, stated at dispatch)`: compare elapsed against
the ETA stated at dispatch to decide whether to wait now or come back later —
never re-estimate from a past duration. Elapsed counts from when the host started
the run, so a wait on the host lock is not in it. `past ETA` means the run is
taking longer than its basis predicted, not that it failed: it is still running,
so keep waiting and collect it. A figure labelled `since dispatch` includes any
lock wait and is never judged late; `no ETA` means there was no basis to plan on.

**A `scheduled` run naming a holder is waiting its turn, not stalled.** Every
remote mutation leg takes the host lock (`/tmp/dross-host.lock`) before it runs,
so a run dispatched while another repo's leg holds the host reads as `scheduled`
with a reason line — `waiting on <project>/<phase> run <id> (pid N) since <time>`
— in `verify status` and `verify results` (still exit `10`). That is the lock
working: it is **not a failure**, needs no cancel and no cleanup, and the run
starts by itself the moment the holder releases (a holder that dies releases it
too — there is no stale lock to clear). When the reason line reads
`waiting on an unrecorded process (stale record: <project>/<phase> run <id>, pid N is gone)`,
only the record is stale: the run it names is over, and something that left no
record holds the lock. That is the same wait, so do not chase the run it names.
An attached `dross verify` waits the same way, printing the holder once and a
heartbeat every few minutes. Use `--no-wait` only for an unattended probe that
must not block — it refuses a held host with exit `15`, naming the holder, and
writes nothing; it never makes the run happen sooner.
