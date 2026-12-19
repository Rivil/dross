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
one while its run is out.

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
  again, with no cancel first: `--detach` replaces a run that died or failed, and
  names the run it replaced.
- `13`: the host did not answer, or the state is `can't be confirmed`. The run may
  still be going, so ask again later. `dross verify status --cancel <phase>` gives
  it up.
- `14`: `gone`. Clear the record with `dross verify status --cancel <phase>`, then
  dispatch again.

`--detach` still refuses while the recorded run is scheduled, running, finished
but not collected, unconfirmed, gone, or on a host that does not answer. It also
refuses while something a failed run started is still running on the host, as a
mutation tool can be after the shell around it was killed. The refusal names the
way out.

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
