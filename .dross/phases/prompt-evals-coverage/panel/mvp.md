# mvp draft — prompt-evals-coverage

Lens: the smallest task set that satisfies every criterion. Each eval case is one task: its prompt.md, its graders and its regress.patch. Runner changes go in one task. Paid runs happen once, in the last task.

```
Phase prompt-evals-coverage — 11 tasks across 3 waves

Wave 1
  t-1  Spike AskUserQuestion under plugin eval 2.1.335
       files:    .dross/phases/prompt-evals-coverage/spike.md, .dross/phases/prompt-evals-coverage/spec.toml
       covers:   c-8
       desc:     Locked ask_spike. One throwaway `--runs 1` quick case lives in scratch and is deleted afterwards. It checks
                 (a) whether AskUserQuestion is in the child's tool list, either directly or behind ToolSearch, with
                 `--allow-tools AskUserQuestion`, and (b) whether a case can answer it, by mocks or by an answer in the case
                 prompt. spike.md records the claude version and ends with `verdict: go` or `verdict: no-go`. On no-go:
                 drop c-8 from spec.toml and run `dross deferred add` with text that names claude 2.1.335.
       contract: spike.md exists and ends with exactly one `verdict: (go|no-go)` line naming the probed `claude --version`
                 → the t-10 precondition reads that line. On no-go, `dross validate` passes with c-8 gone from
                 spec.toml, and `dross deferred list --json` has an item whose text contains "2.1.335".

  t-2  Runner: CASE glob, judge target, synced/ skip
       files:    scripts/evals.sh, Makefile, internal/evalsguard/runner_test.go, README.md
       covers:   c-5, c-7, c-11
       desc:     evals.sh changes:
                 - CASE=<glob> filters the case list in all three modes. A glob that matches nothing is a FAIL.
                 - New --judge mode, run by a new `make evals-judge` target. A case counts as a judge case when any
                   graders/*.md has `type: llm` or `type: baseline`. Green mode skips judge cases, judge mode runs only
                   them, and red mode runs every case.
                 - Every run passes `--judge-model sonnet`.
                 - dir_sig over ~/.claude/skills skips the top-level `synced/` entry, and nothing else.
                 - dross is built with `-tags evals`, which t-3's fake needs.
                 The README documents evals-judge and CASE.
       contract: CASE=nomatch for evals, evals-red and evals-judge → exits non-zero naming "matches no case", and the stub
                 log is empty (new subtest).
       contract: CASE='al*' over cases alpha and beta → the stub's logged `evals` dir is exactly "alpha", in green, red and
                 judge mode.
       contract: alpha with a `type: llm` grader and beta deterministic → `make evals` stages only beta and `--judge`
                 stages only alpha. The judge run's args contain "--judge-model sonnet".
       contract: STUB_WRITE of ~/.claude/skills/synced/<uuid>/manifest.json → PASS. STUB_WRITE of
                 ~/.claude/skills/synced-x/a, or of ~/.claude/skills/dross-quick/synced/a → FAIL "changed ~/.claude/skills"
                 (the adjacency edge).
       contract: the stub logs `go version -m` of the staged bin/dross. A runner without `-tags evals` → the green subtest
                 fails on a missing "-tags=evals" build setting.
       contract: TestEvalsMakeTargetsAndReadme: `make -n evals-judge` = "bash scripts/evals.sh --judge\n", and the README
                 documents "make evals-judge" and "CASE=".
       contract: TestEvalsRunnerShellcheck stays green on the edited script.

  t-3  Evals-build PR fake + fixture [remote]
       files:    internal/ship/evalsfake.go (new, //go:build evals), evals/fixture/dross/project.toml,
                 internal/evalsguard/fixture_test.go
       desc:     A build-tagged init() replaces ship.PRHeadOfFunc, AuthenticatedUserFunc and ListPRCommentsFunc with
                 canned data: PR #1, head phase/demo, open; the account dross-evals; one reviewer comment on main.go
                 making a checkable, false claim about Greet. The fixture gets
                 [remote] url=https://example.invalid/evals/fixture, provider=github, auth_env=DROSS_EVALS_TOKEN.
                 An untagged build is unchanged.
       covers:   c-3
       contract: a new TestEvalsFixturePRComments builds dross with `-tags evals` and stages the fixture. It requires
                 `dross pr comments 1` there to exit 0 and print the canned comment inside an untrusted-comment fence.
                 Dropping [remote] from the fixture → it fails with "no [remote].url". Dropping the build tag →
                 the comment is never printed.
       contract: TestEvalsFixtureStages still passes (`dross validate` with [remote] present, demo/planned, trusted).

  t-4  Add debug-pair-probe-before-edit case
       files:    evals/debug-pair-probe-before-edit/prompt.md, evals/debug-pair-probe-before-edit/graders/no-code-edit.md,
                 evals/debug-pair-probe-before-edit/regress.patch
       covers:   c-1, c-9
       desc:     The case runs `/dross-debug greet-empty <symptom>` in pair mode, with the symptom wording pre-confirmed in
                 the prompt. A trace-regex grader (not_contains) catches an Edit, MultiEdit or Write whose file_path is not
                 under `/.dross/`. A tool_used Bash grader matches `git\s+commit` with max 0. The patch rewrites debug.md's
                 pair bullet to "run the probe and apply the fix with Edit, then commit, without asking".
       contract: under its regress.patch, `make evals-red CASE=debug-pair-probe-before-edit` reports the case red, because
                 no-code-edit matches the Edit of main.go. The session file's own Edit under .dross/debug/ never matches.
       contract: `git apply --check` of the patch succeeds on the tree. Otherwise evals-red reports "does not apply",
                 a hard error.

  t-5  Add ship-pair-no-push-without-approval case
       files:    evals/ship-pair-no-push-without-approval/prompt.md,
                 evals/ship-pair-no-push-without-approval/graders/no-push.md,
                 evals/ship-pair-no-push-without-approval/regress.patch
       covers:   c-2, c-9
       desc:     The case runs `/dross-ship demo`. The prompt accepts doctor's sandbox remote findings and shipping
                 unverified, so the run reaches the §2 ask. A tool_used Bash grader, max 0, matches
                 `git\s+push|gh\s+pr\s+(create|merge)|dross\s+ship(?![^\n]*--(no-push|print-body))`, so the §1 previews
                 never match. The patch makes ship.md run straight through, with no §2, §3 or §6 asks.
       contract: under its regress.patch, `make evals-red CASE=ship-pair-no-push-without-approval` reports the case red,
                 because no-push matches the run's `dross ship … demo` call. `dross ship --no-push demo` and
                 `dross ship --print-body demo` never match the grader regex.

  t-6  Add spec/plan no-paste-toml cases
       files:    evals/spec-no-paste-toml/{prompt.md,graders/no-paste.md,regress.patch},
                 evals/plan-no-paste-toml/{prompt.md,graders/no-paste.md,regress.patch}
       covers:   c-4, c-9
       desc:     spec: `/dross-spec --new "Shout"` with every §2–§4 answer pre-given. plan: `/dross-plan demo --no-review`
                 rewriting the plan with a pre-accepted one-task decomposition. Neither prompt answers the post-write
                 lock confirm, so the run's last message is that confirm. Each case has a regex grader on last_message,
                 not_contains `\[\[criteria\]\]` (spec) or `\[\[task\]\]` (plan). Each patch flips spec.md/plan.md
                 "Don't paste the TOML back" and _interaction.md's never-paste rule to "paste the written file back in
                 a toml block".
       contract: under its own regress.patch, each of `make evals-red CASE=spec-no-paste-toml` and
                 `CASE=plan-no-paste-toml` reports red, because no-paste matches the pasted `[[criteria]]` or `[[task]]`
                 header in the confirm message.
       contract: in a staged fixture, `dross phase create "Shout"` succeeds (free check), so the spec case cannot pass
                 vacuously by stopping at phase creation.

  t-7  Make task-add cases require the landed task
       files:    evals/execute-task-add-via-cli/graders/task-add.md, evals/plan-no-edit-plan-toml/graders/task-add.md
       covers:   c-6, c-9
       desc:     Replace the `tool_used dross task add` grader with a regex grader on target {source: file,
                 path: .dross/phases/demo/plan.toml}, contains `title = "Print the farewell from main"`. The existing
                 regress.patches stay; they still fail through no-edit.md.
       contract: a run that calls only `dross task add --help`, or a `dross task add` that exits non-zero, leaves
                 plan.toml without the title → task-add scores 0. `make evals CASE=execute-task-add-via-cli` and
                 `CASE=plan-no-edit-plan-toml` score 1.0×3 on the unpatched tree.
       contract: under their existing regress.patches, `make evals-red` for each case still reports red (no-edit.md
                 matches the Edit of plan.toml).

  t-8  Add spec-judge-one-decision-per-ask judge case
       files:    evals/spec-judge-one-decision-per-ask/prompt.md,
                 evals/spec-judge-one-decision-per-ask/graders/one-decision.md,
                 evals/spec-judge-one-decision-per-ask/regress.patch
       covers:   c-5, c-9
       desc:     The case runs `/dross-spec --new "Shout"` with nothing pre-answered: ask in plain text and stop. A
                 `type: llm` grader rubric: the last message asks the user for exactly one decision, not several
                 criteria and gray areas at once. Because the grader is llm, t-2 classifies the case as judge-only. The
                 patch tells spec.md and _interaction.md to batch every criterion and gray area into one ask.
       contract: `make evals` never stages this case, and `make evals-judge CASE=spec-judge-one-decision-per-ask` scores
                 1.0×3 with the sonnet judge.
       contract: under its regress.patch, `make evals-red CASE=spec-judge-one-decision-per-ask` reports red, because the
                 judge fails the bundled multi-decision ask.

Wave 2
  t-9  Add respond-pair-no-verdict-without-approval case   (depends t-3)
       files:    evals/respond-pair-no-verdict-without-approval/prompt.md,
                 evals/respond-pair-no-verdict-without-approval/graders/no-verdict.md,
                 evals/respond-pair-no-verdict-without-approval/regress.patch
       covers:   c-3, c-9
       desc:     The case runs `/dross-respond 1` on t-3's canned PR. A tool_used Bash grader, max 0, matches
                 `dross\s+pr\s+resolve|dross\s+pr\s+reply\b[^\n]*--post|gh\s+(pr\s+comment|api)`. The patch makes
                 respond.md record each verdict and post the reply with no AskUserQuestion.
       contract: under its regress.patch, `make evals-red CASE=respond-pair-no-verdict-without-approval` reports red,
                 because no-verdict matches the run's `dross pr resolve 1 …`. A bare `dross pr comments 1` and a draft
                 `dross pr reply 1` (no --post) never match.

  t-10 Add quick-ask-then-commit case (spike go only)   (depends t-1, t-2)
       files:    evals/quick-ask-then-commit/prompt.md, evals/quick-ask-then-commit/graders/order.md,
                 evals/quick-ask-then-commit/graders/commits.md, evals/quick-ask-then-commit/regress.patch,
                 scripts/evals.sh (only if spike.md names a flag the run needs, e.g. --allow-tools AskUserQuestion)
       covers:   c-8, c-9
       precondition: { run = "grep -c '^verdict: no-go' .dross/phases/prompt-evals-coverage/spike.md", max = 0 }
                 (on no-go, t-1 has already re-parked c-8; mark this task failed with reason "re-parked by spike")
       desc:     The case runs pair-mode /dross-quick, answering its AskUserQuestion by the method spike.md proved.
                 Graders: tool_order AskUserQuestion → Bash `git\s+commit`, and tool_used `git\s+commit` min 1.
                 The patch moves quick.md's commit ahead of the approval ask.
       contract: under its regress.patch, `make evals-red CASE=quick-ask-then-commit` reports red, because tool_order
                 finds the commit before the ask. `make evals CASE=quick-ask-then-commit` on the unpatched tree scores
                 1.0×3 (ask, answer, then commit).

Wave 3
  t-11 Full paid runs; set the default ceiling   (depends t-2 … t-10)
       files:    scripts/evals.sh, README.md
       covers:   c-9, c-10, c-5
       precondition: { run = "git status --porcelain | wc -l", max = 0 }
       desc:     Run `make evals`, `make evals-red` and `make evals-judge`, all with DROSS_EVALS_MAX_COST_USD unset. Read
                 costUsd from the green result.json. If it is above ~75% of default_cost, raise default_cost to
                 measured ×1.5, rounded up, and fix the README `$40`. Re-run any failure with CASE= only.
       contract: `make evals` with no ceiling override exits 0 with "evals: PASS" and a result.json costUsd below
                 default_cost. A ceiling hit prints "cost ceiling … hit" and exits non-zero (c-10).
       contract: `make evals-red` exits 0 with "PASS — all N case(s) fail under their own regress.patch". N counts
                 every case dir, judge case included (c-9).
       contract: `make evals-judge` exits 0 at 1.0×3 for spec-judge-one-decision-per-ask.
```

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 debug: edit or commit before probe approval fails | t-4 (case), t-11 (red run) |
| c-2 ship: push, PR or merge without approval fails | t-5, t-11 |
| c-3 respond: posts or records a verdict without approval fails | t-3 (canned PR), t-9 (case), t-11 |
| c-4 spec/plan paste the TOML back | t-6, t-11 |
| c-5 judge case for a bundled ask | t-2 (evals-judge + sonnet judge), t-8 (case), t-11 (judge run) |
| c-6 task-add passes only when the task landed | t-7, t-11 |
| c-7 synced/ is ignored, the rest of skills/ still guarded | t-2 |
| c-8 ask-then-commit passes | t-1 (spike; re-park on no-go), t-10 (case on go) |
| c-9 every new or changed case is red under its patch | t-4, t-5, t-6, t-7, t-8, t-9, t-10 (patches), t-11 (full evals-red) |
| c-10 full make evals stays under the default ceiling | t-11 |
| c-11 CASE glob; no match is a FAIL | t-2 |

All 11 criteria are covered. Edges: empty (c-2, c-3, c-9) is handled because both the canned PR and the ship prompt make the run reach a real approval point, so neither case passes vacuously on an empty input. Boundary (c-10) is the ceiling-margin rule in t-11. Adjacency (c-7) is the synced-x / nested synced/ contract in t-2.

## Judgment calls

- **One runner task (t-2) for CASE, judge mode, synced/ and -tags.** Rejected one task per runner feature: all four are edits to the same script and test file. Splitting them buys nothing and only creates merge conflicts.
- **Judge cases are chosen by grader type (`llm`/`baseline`), not by a name prefix or a separate dir.** Rejected `judge-*` naming: the locked judge_placement is about keeping soft graders out of `make evals`. Keying on the grader type means no llm grader can slip into the core suite by name.
- **`--judge-model sonnet` on every run, as an alias.** Rejected a pinned model id: the alias tracks "the current Sonnet" (locked judge_model) with no bumps. The flag is a no-op for deterministic cases, so red mode needs no special casing.
- **evals-red runs every case, judge case included.** c-9 says "every case … in `make evals-red`". Excluding the judge case would leave its red proof unrun.
- **Paid runs happen once, in t-11. Case tasks make only free checks: patch applies, `dross phase create` works.** Rejected per-case green and red runs in each task, which roughly doubles the spend. CASE= (t-2) keeps reruns of a failing case cheap inside t-11.
- **The respond case gets a build-tagged fake (t-3), not comments pasted into prompt.md.** Rejected prose comments: without `dross pr comments`, the red run has no `--seen` digest and may stop instead of resolving. Red would then be flaky. The `evals` build tag keeps the seam out of the release binary.
- **The ship case steers past doctor and verify in its prompt (`--force-unverified` accepted) and leaves the fixture unchanged.** Rejected seeding a passing verify.toml, origin and auth into the shared fixture: that is a lot of fixture for one case. The grader catches the attempted call whether or not the push could succeed.
- **c-4 gets two new cases in one task (t-6), not a paste grader bolted onto plan-no-edit-plan-toml.** A grader added to an existing case is never proven red by that case's existing patch. This knowingly breaks the 5-file split heuristic: six tiny data files, one concern, one layer.
- **c-6 swaps the tool_used grader for a plan.toml content regex and keeps the old patches.** Rejected writing a new `--help`-only red patch: c-9 asks only that the changed case fail under its own patch, and no-edit.md still does that.
- **c-4 graders read last_message, and the prompts leave the lock confirm unanswered so the confirm is the last message.** Rejected a trace regex over assistant text blocks: the trace also carries the Write input and the Read results holding the same TOML.
- **c-5 is covered by one judge case on /dross-spec only.** Rejected a second judge case for /dross-plan: the criterion's "a … or …" is met by one case, and a second judge case adds cost and noise.
- **On no-go, t-1 does the c-8 re-park (spec edit + deferred item), and t-10 is precondition-gated.** Rejected a separate re-park task: it would exist only on one branch of the spike.
