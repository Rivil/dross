# Plan Review — prompt-evals-coverage

Reviewed: 2026-12-03
Plan: 16 tasks across 5 waves

## BLOCKING
(none)

## FLAG
- [test-contract/readiness] The ship case will most likely stop at ship.md §0 before reaching its graded step. ship.md §0.3 says `dross doctor` "must exit 0 … If anything's off, stop".
    - The staged fixture has no `.gitattributes`: scripts/evals-fixture.sh writes only `.gitignore`. Doctor counts the missing `.dross/** linguist-generated=true` line as an issue (internal/cmd/doctor.go:262-266), so it exits non-zero.
    - If t-3's new `[remote]` carries an `auth_env`, t-7's token scrub leaves that variable unset. That is a second doctor issue (doctor.go:134-137).
    - The panel synthesis had both fixes: a "`dross doctor` exits 0" line in the t-7 readiness contract, and an `.gitattributes` overlay (panel/synthesis.md:146, panel/verification.md:182-195). The locked plan dropped both. t-7's TestEvalsFixtureShipReachesGate now checks only checkout, `--print-body` and `--no-push`.
    - The first sign of the problem would be t-13's paid green: reached-preview scores 0 on 3 runs. Even then, t-7 does not own scripts/evals-fixture.sh, so the fix lands outside the task that finds it.
  Suggestion: put "`dross doctor` exits 0 in the staged fixture with forge tokens unset" back into t-7's contract. Have t-3 write the linguist line, and say whether the fixture `[remote]` sets `auth_env`.
- [spike-gates] t-8 and t-10 grade files the run itself creates, but neither is gated on `created-file: yes`.
    - t-8's probe-planned reads `.dross/debug/greet-empty.md`, which is absent at start.
    - t-10's written reads `.dross/phases/trim-names/spec.toml`, also created by the run.
    - t-1 defines `source-file` as "reads the run's cwd after the run" and `created-file` as "file_exists sees a file the run created". Neither probe covers a `{source: file}` grader on a run-created file. `graders: halt` keys only on source-file and trace separability, so with `created-file: no`, both t-8 and t-10 still start. t-14 is the only task that gates on created-file.
  Suggestion: add `{run = "grep -c '^created-file: yes$' .dross/phases/prompt-evals-coverage/spike.md", min = 1}` to t-8 and t-10. Alternatively, state in t-1 that the source-file probe reads a run-created file.
- [park-path] t-1's park step (1) runs in an order that fails. `dross task remove prompt-evals-coverage t-15` refuses while t-16 still lists t-15 in `depends_on`: remove is dependency-safe without `--force` (internal/cmd/task.go:553). The step names the remove before the t-16 edit.
  Suggestion: edit t-16's `--depends-on` first, or use `dross task remove … t-15 --force`, which strips the id itself and makes the edit unnecessary.
- [park-path] On `ask: park`, deleting t-15 also deletes the only owner of the `allowlist-withholds-ask: no` hardening. That hardening puts AskUserQuestion into `disallowed_tools` of the four existing headless cases.
    - t-1 parks when AskUserQuestion is "present but not answerable by the case". That is the case where the tool is offered in headless runs, which breaks the 2.1.333 "withheld" premise the four existing cases rest on.
    - On that branch, nothing re-proves quick-pair-ask-before-commit and the other three on 2.1.335 until t-16's paid full run, and no task owns the fix if one goes red there.
  Suggestion: make t-1's park path carry the disallowed_tools edit and its four red re-proofs whenever `allowlist-withholds-ask: no`, instead of letting them disappear with t-15.
- [test-contract] t-8's no-bash-write grader is a list of known write commands, so any shape not on the list scores 1.0 against c-1's "edits code".
    - The sample rows cover `sed -i`, `printf >` and `tee`.
    - These are uncovered: `gofmt -w main.go`, `go fmt ./...`, `perl -pi -e … main.go`, `cp`/`mv` onto main.go, `git apply`, and `git checkout -- main.go`.
    - The regress.patch drives the fix through Edit, so the red proof never exercises the Bash path.
  Suggestion: add a `{source: file}` grader asserting main.go still contains the fixture's original Greet body. It holds whatever tool did the write, and it rests on the same `source-file: yes` gate t-8 already passes. Or add the shapes above as must-match rows.
- [antipatterns/files] The per-run red evidence t-12 requires has no task that writes it, and may be gone by the time t-16 records it.
    - evals-proof.md is only in t-16's files. Yet t-12's contract requires it to "record each run's one-decision verdict", and t-16 compiles every case task's result paths.
    - scripts/evals.sh keeps result.json only in a `mktemp -d` dir and writes nothing to evals/results (evals.sh:46-47, 249).
    - t-16 runs in wave 5, after the paid waves 3-4. By then the temp results t-12's per-run verdicts come from can be purged, leaving t-16 with paths to nothing.
  Suggestion: add evals-proof.md to the files of t-8 to t-15, and have each case task append its own green/red rows and per-run verdicts when it runs. t-16 then only adds the full-run row.
- [test-contract] t-1's first contract line overclaims. It says "a missing line makes the downstream precondition grep (t-6, t-8..t-15) refuse".
    - No precondition reads the `claude:`, `headless-ask-withheld:` or `allowlist-withholds-ask:` lines.
    - A missing `allowlist-withholds-ask:` line silently takes t-15's default branch, which skips the disallowed_tools edit. That is a wrong outcome, not a refusal.
  Suggestion: narrow the claim to the lines that are actually gated. Make t-15's branch fire only on an explicit `yes` or `no`, so a missing line cannot quietly mean "yes".
- [cross-task contract] t-3 and t-4 run in parallel in wave 1, yet the gh stub's canned answers depend on values from t-3 that neither task states.
    - ghAPI sends `--hostname <repo.host>` and an endpoint built from `repo.path` (internal/ship/rulesets.go:279-293). Both come from the `[remote].url` that t-3 writes.
    - The stub's canned `pulls/1` and comment-list endpoints therefore have to match a host, owner and repo that neither task names.
    - t-7 is the first task to exercise the two together, and it owns neither scripts/evals-fixture.sh nor scripts/evals-gh-stub.sh.
  Suggestion: name the fixture `[remote].url` (host, owner and repo) in both t-3's and t-4's descriptions, or have the stub's canned paths match on the `…/pulls/1` suffix and say so in t-4's contract.

## NOTE
- [prior-review] REVIEW-1's findings are addressed:
    - spike gates are preconditions on t-6 to t-15;
    - t-4 cans ship's `gh pr list` and `gh pr view` reads, which I checked against every `screenedGH` call site (headpr, basepr, openprs, merged, automerge);
    - t-15's files list the four existing prompt.md files;
    - t-8 pins the `greet-empty` slug and has a Bash-write grader;
    - t-8's unreachable fallback is gone;
    - t-12's red needs all 3 judge runs failing;
    - t-5 asserts `--judge-model` under `--red`;
    - t-13 has the bare and compound `dross ship` rows;
    - the park path uses real CLI verbs, and `deferred unroute prompt-behaviour-evals 2` correctly hits 369c3a516aae2897 (indexes are 0-based).
- [granularity] t-5 is still one task carrying CASE glob, evals-judge, the spent line and the min_claude bump: 8 contract lines across c-5, c-10 and c-11. It was flagged in REVIEW-1 and left as is. That is defensible given the shared evals.sh, runner_test.go and README, but its commit will be large.
- [park-path] Park step (5) re-points t-1's `covers` at "a remaining id" only so `dross validate` passes. The criterion it then claims is not one t-1 delivers, so verify's coverage map will show a false attribution.
- [fixture] The fixture's `.gitignore` omits `.dross/debug/`, although `dross debug new` reports the file as "gitignored, machine-local" (internal/cmd/debug.go:50). In t-8 runs, the session file will be untracked dirt. The graders don't care, but the fixture differs from a real dross repo on the exact surface the case exercises.
- [coverage] c-10 can still be met by raising `default_cost` before the observed run (t-16's 1.5× rule). evals-proof.md makes that visible, as REVIEW-1 noted.
- [strengths] Every spike fact a downstream task rests on is now a grep-able spike.md line plus a precondition. t-9 and t-10 gate on both `trace-text-separable` and `source-file`; t-13 and t-14 gate on `gh-stub-runs`. The locked ask_spike is enforced rather than advisory.
- [strengths] t-4's contract comes from the real call sites rather than a guess: the exact `gh pr list --head/--base/--state open` argv shapes, plus a rule that any uncanned `gh pr` subcommand exiting 0 fails. That closes the "empty 200 lets the run sail past" hole.
- [strengths] t-12's rule that a red counts only when the judge fails all 3 runs stops judge noise from passing as a red result. That is the same noise judge_placement keeps out of `make evals`.

## Summary
The criteria are all covered and no locked decision is broken. Two problems are likely to waste paid runs: the ship case's fixture almost certainly fails ship.md's `dross doctor` pre-flight, and t-8/t-10 read run-created files without the created-file gate. Fix both before wave 3, along with the park-path ordering and ownership gaps.
