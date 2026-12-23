# Plan Review — run-notifications

Reviewed: 2026-12-23
Plan: 16 tasks across 5 waves

## BLOCKING
(none)

## FLAG
- [coverage: c-10] The plan cannot meet c-10 as written when a host stops answering at the wrong moment. c-10 allows one exception, a cancel that can't reach the host. Two other paths retire a run without reaching it: (1) `retireRun` clears the record and then calls `dropLeftovers`, where a failed `DropScript` is only a warning; (2) `judgeReplace` lets a run already recorded as `failed` be replaced while its host is unreachable, and `cleanUp`'s `KeepScript` failure is also only a warning. In both, `off` is never written, so a host sender in its 4-minute retry can still push after the command returns. t-12 adds the "may still push" message for cancel only, and t-15 interleaves only with a reachable host.
  Suggestion: ask the user whether c-10's exception should cover any retire that can't reach the host. Either way, state in t-12 what collect and replace print in that case, and test it.

- [test-contract: c-1, c-2] The laptop's fallback push can miss the 5-minute limit. t-11 sends it for "an exit older than the host's send window with no claim". If that window is t-2's 4 minutes, the 120s launchd interval puts the push at up to about 6 minutes. The contract tests only 30 seconds (no push) and 10 minutes (one push), so a 9-minute threshold would pass. The host claims before its first attempt, so a missing claim does not need the whole retry window to be conclusive.
  Suggestion: state the threshold as a number that, with the 120s interval and the 45s host limit, stays under 5 minutes, and test at that boundary.

- [test-contract: c-2, c-9] A laptop push needs two claims, the local one (t-4) and the one on the host over ssh (t-2's second script). No task says which comes first or what happens when ssh fails between them. If the local claim is written first and ssh then fails, the channel stays claimed and a dead run is never announced, though nothing was sent. If the host's claim succeeds and its reply is lost, the next pass reads "taken" and also sends nothing. t-11 tests an unreachable host at the status read, not at the claim.
  Suggestion: fix the order in t-11, and add a contract for ssh failing at the claim step: which failures are retried on the next pass, and what `verify status` shows for the rest.

- [antipattern: missing file] t-9 adds `dross notify show --json` but does not list `cmd/dross/main_test.go`. `TestEveryJSONShowEmitsValidJSON` (line 528) fails for any `show` with a `--json` flag that has no row in its `invocations` map. The task's contract names only `TestEveryStructuredShowAcceptsJSON`. Under `--solo` the writer is held to the task's files, so this becomes a stop.
  Suggestion: add `cmd/dross/main_test.go` to t-9.

- [antipattern: missing file] t-4 adds a second lock file in `internal/gatestate/storelock.go` but does not list `internal/secretscan/writers.go`. That registry names `gate/local.lock` for this file, and `TestEveryFileConstIsDeclared` fails for a new `...File = "x.lock"` const it does not declare. t-1's description says t-4 shares `writers.go`; t-4's own file list and description say only `not_paths.txt`.
  Suggestion: add `internal/secretscan/writers.go` to t-4.

- [wave-order] The test guard against real side effects arrives last. t-14 (wave 4) makes `TestMain` fail any `internal/cmd` test that reaches launchctl, osascript or the push client without a stub, but t-10 and t-11 (wave 3) already drive those seams from `internal/cmd`. Until t-14, a missed stub in a t-11 test can run a real `launchctl bootout` or show a real notification on the developer's machine.
  Suggestion: move the `hermetic_env_test.go` change to the first task that uses the seams from `internal/cmd`.

- [wave-order] t-14 does not depend on t-12, though both take `WithNotify` around the same dispatch. t-12 passes `recordDispatch` through it, and t-14 installs the job "inside WithNotify after the record is written". If t-14 wraps the `recordDispatch` call, the lock nests. `gatestate`'s existing file locks deadlock when nested in one process (see the comment on `WithLocalStore`), and t-4 tests only the local store lock inside `WithNotify`.
  Suggestion: add t-12 to t-14's `depends_on`, and say in t-14 that the install takes the lock after `recordDispatch` has released it.

- [wave-order] Four same-wave orderings exist only as "Write before/after" text: t-1 before t-4 and t-5, t-10 before t-11, t-12 before t-13. These are file-sharing notes, not conditions on state, so I did not treat them as prose gates. Still, `wave` and `depends_on` show those tasks as parallel, and t-12/t-13 both edit `internal/cmd/verify.go`.
  Suggestion: carry the order in `wave`/`depends_on`, or accept that waves 1 and 3 are sequential.

- [test-contract: c-6, c-7] "Delivered" for desktop means only that `osascript` exited 0 (t-6). macOS can suppress the banner (notifications turned off for the sending app, or a Focus mode) without osascript reporting it, so `dross notify test` can print `delivered` when nothing appeared. No contract or README line in t-16 says so.
  Suggestion: word the desktop result as handed to macOS, or have `notify test` ask the user to confirm the banner, and add the limit to t-16's README list.

- [granularity] Eleven of the 16 tasks list five or more files. Most of that is tests, goldens and audit registries (t-5, t-6, t-9, t-16), and splitting those would gain nothing. t-11 is the real candidate: 14 contracts covering the watch pass, the push fallback rules, job removal, host timeouts and the telemetry exemption.
  Suggestion: consider separating "which notifications are due" from "run a pass and remove the job" in t-11.

## NOTE
- [coverage] All 10 criteria are covered by at least two tasks, except c-8's behaviour, which rests on t-14 (t-8 pins only the unchanged script, t-16 only the docs).
- [locked-decision] No task contradicts a locked decision.
- [secrets] t-9 takes the topic as `--topic T`, in argv. On https://ntfy.sh the topic is the only thing that keeps others from reading the messages, as t-16's README text says, and t-2 already keeps it out of argv on the host. The locked decision requires stdin only for the token, so this is the user's call.
- [evidence] launchd, osascript, ntfy and the ssh agent are only ever stubs or a fake host. Nothing in the plan observes a real run on the granted host with the laptop asleep, or the job after a restart, when the recorded SSH_AUTH_SOCK may be gone or its agent locked. /dross-verify will need a live run to judge c-1 and c-4.
- [docs] t-16 does not list `docs/dross.1`, the man page that other commands are documented in.
- [strength] The test contracts name the exact break, often with the wrong implementation that must fail ("a check-then-touch claim fails this", "dropping `exec 9>&-` fails this").
- [strength] t-3's parity table compares the host's shell text with `judgeRun`'s own verdict byte for byte, which is what keeps c-2's "same reason" true when either side is reworded.
- [strength] The ordering hazards are thought through: the record is written before the job is installed, the plist is deleted before the bootout that kills the caller, and exit and state are on disk before the send.

## Summary
A strong, specific plan with nothing blocking; settle the unreachable-host gap in c-10, the fallback push's timing and the two-claim order, and add the two missing files, before executing.
