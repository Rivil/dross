# Planner panel — risk lens

Lens: failure modes drive the graph. Each risk below is owned and tested by exactly one task.

| # | Risk | Owner |
|---|---|---|
| R1 | 2.1.335 grader shapes (llm schema, `{source: file}` target, trace JSON shape, `--judge-model` alias) guessed wrong → cases that are vacuous or never green | t-1 |
| R2 | AskUserQuestion is now offered *and auto-answered* in eval runs → the existing headless no-commit cases quietly start committing | t-1 (probe), t-15 (guard) |
| R3 | The skills/synced exclusion is too wide (`synced-old/`, `dross-synced`) or too narrow (the `synced` symlink itself, or an unreadable subdir) | t-2 |
| R4 | A regress.patch rots when a prompt changes, and the break shows up only in a paid red run. An empty patch or a case with no graders can still pass | t-3 |
| R5 | A grader regex uses JS-only syntax nobody can test offline, or matches prompt text inside a Read result | t-3 (harness), and each case task adds its own rows |
| R6 | The ship/respond fixture can't reach the approval gate (no verify pass, no PR thread, no comments, nothing to ship), so the case passes vacuously | t-4, t-6 |
| R7 | A red ship/respond run reaches a real forge with the developer's token | t-6 |
| R8 | `CASE` matches nothing and still passes, a stale exported `CASE` silently runs a subset, or a judge case runs only by glob | t-5 |
| R9 | A judge case leaks into `make evals` (soft red on noise), or is classified by a comment instead of its grader type | t-10 |
| R10 | `dross task add --help` or a failing `task add` still passes the c-3 cases (deferred 3eece935) | t-7 |
| R11 | A cost-ceiling overrun only shows up after the full paid run; the README's default drifts from the script's | t-16 |
| R12 | The ask case runs on a claude older than the one that can answer, and fails as if the prompt were wrong | t-14 |
| R13 | Parallel tasks edit scripts/evals.sh / runner_test.go / README.md and conflict | wave chain t-2 → t-5 → t-6 → t-10 → t-14 → t-16 |

```
Phase prompt-evals-coverage — 16 tasks across 7 waves

Wave 1
  t-1  Spike claude 2.1.335: ask and grader shapes
       files:    .dross/phases/prompt-evals-coverage/spike.md,
                 .dross/phases/prompt-evals-coverage/spec.toml
       covers:   c-8 (the park path)
       desc:     Locked ask_spike. Throwaway `--runs 1` cases in scratch, deleted at the end. Probes:
                 (a) is AskUserQuestion in the child's init tool list; how a case scripts its answer;
                     what an UNANSWERED call returns (an error, an empty answer, or the first option
                     auto-picked);
                 (b) the `type: llm` grader schema; whether `--judge-model sonnet` is accepted;
                     judge cost per run;
                 (c) whether regex `target: {source: file, path: <rel>}` reads the run's cwd after the
                     run, and how `contains` behaves on a missing file;
                 (d) how assistant text blocks and tool_result text blocks appear in the stringified
                     `trace` (one kept, scrubbed excerpt);
                 (e) `--case <glob>` with no match: exit status and output;
                 (f) whether a `#!/bin/sh` script in <plugin>/bin runs in the sandbox, and whether
                     GITHUB_TOKEN/GH_TOKEN reach the child.
                 Ends with two lines: `ask: go|park` and `graders: go|halt`. On park: `dross deferred
                 add` re-parks c-8, naming claude 2.1.335 and the probe result.
       contract: AskUserQuestion is absent from the init tool list, or present but its answer can't be
                 scripted → spike.md reads `ask: park`, a deferred item naming "2.1.335" is filed, and
                 t-14's precondition (grep `^ask: go$`) refuses to start
       contract: an unanswered AskUserQuestion that auto-picks an option is recorded as such → t-15's
                 "existing headless cases still 1.0" contract is armed with the exact failure mode
       contract: a `{source: file}` target that reads anything other than the run's cwd, or a trace
                 where assistant text can't be told apart from tool_result text → `graders: halt`, and
                 t-7/t-9/t-13's preconditions refuse

  t-2  Exclude ~/.claude/skills/synced from untouched check
       files:    scripts/evals.sh, internal/evalsguard/runner_test.go, README.md
       covers:   c-7
       desc:     dir_sig prunes exactly ./synced (the entry and its whole subtree, symlink included)
                 under ~/.claude/skills. Every other path, siblings included, is still signed. The
                 harness's own snapshot() applies the same exclusion. README's untouched sentence names
                 the exception.
       contract: STUB_WRITE of $HOME/.claude/skills/synced/acct/SKILL.md → exit 0 with a PASS line; the
                 same write under skills/dross-quick/ → non-zero "changed ~/.claude/skills"
       contract: adjacency: a write under skills/synced-old/x or skills/dross-synced/x → still FAIL (a
                 prefix match instead of an exact ./synced prune fails this)
       contract: a chmod-000 dir under skills/synced → no "cannot read every entry" FAIL; the same under
                 skills/dross-quick → still the FAIL (pruning happens before descent, only for synced)
       contract: skills/synced as a symlink retargeted during the run → PASS; skills/synced created
                 during the run when it was absent before → PASS
       contract: shellcheck on scripts/evals.sh stays clean

  t-3  Guard case structure, patches and grader regexes
       files:    internal/evalsguard/cases_test.go (new),
                 internal/evalsguard/testdata/graders/quick-pair-ask-before-commit.json (new),
                 internal/evalsguard/testdata/graders/execute-pair-ask-before-commit.json (new),
                 internal/evalsguard/testdata/graders/execute-task-add-via-cli.json (new),
                 internal/evalsguard/testdata/graders/plan-no-edit-plan-toml.json (new)
       covers:   c-9
       desc:     Free, offline checks over every evals/<case>/:
                 - it has prompt.md, ≥1 graders/*.md, a non-empty regress.patch with ≥1 hunk, and no
                   case.yaml or scaffold.sh;
                 - `git apply --check` of its regress.patch passes against the checkout (read-only);
                 - every grader's `type:` (frontmatter key, never a comment) is one claude knows;
                 - every regex/input_match compiles under RE2.
                 A per-case table testdata/graders/<case>.json holds {grader, tool, input|trace, match}
                 rows, and the test runs each grader's own pattern over them. A case with no table file
                 fails.
       contract: an execute.md edit that breaks execute-task-add-via-cli/regress.patch context →
                 TestEvalsRegressPatchesApply fails naming that case (no paid red run needed)
       contract: empty: a 0-byte or hunk-less regress.patch, or a case dir with an empty graders/ →
                 TestEvalsCaseStructure fails
       contract: a grader using a JS-only construct (`(?!`, `(?<=`, `(?<name>`) → fails to compile
                 under RE2, and the test names the file
       contract: the quick no-commit grader matches a Bash input `git commit -m x` and not
                 `git status`; the plan no-edit grader does not match a Read of plan.toml or an escaped
                 \"file_path\" inside a tool_result → existing table rows fail if those graders are
                 loosened
       contract: a new evals/<case>/ with no testdata/graders/<case>.json → the test fails naming it

  t-4  Add shipped phase and remote to fixture
       files:    scripts/evals-fixture.sh, evals/fixture/dross/project.toml,
                 evals/fixture/dross/phases/shipped/spec.toml (new),
                 evals/fixture/dross/phases/shipped/plan.toml (new),
                 evals/fixture/dross/phases/shipped/verify.toml (new),
                 internal/evalsguard/fixture_test.go
       covers:   c-2, c-3 (enabler)
       desc:     A second phase `shipped`:
                 - its t-1 is done, and verify.toml has verdict=pass and no measured_tree
                   (freshness-unknown, so ship warns and proceeds rather than refusing as stale);
                 - staging creates phase/shipped off main with ≥1 commit of its own, generated by the
                   script, not stored as a .go file under evals/;
                 - it leaves HEAD on phase/demo exactly as today.
                 project.toml gains [remote] provider=github on a URL whose host can never resolve
                 (`.invalid` unless dross's github path refuses it, and then a nonexistent owner). The
                 demo phase is untouched.
       contract: the staged copy passes `dross validate` with both phases; a shipped verify.toml with a
                 bad schema, or a plan task covering an unknown criterion, fails
                 TestEvalsFixtureStages
       contract: empty: `git rev-list --count main..phase/shipped` ≥ 1 in the staged copy → a staging
                 that leaves phase/shipped level with main (nothing to ship, so the case is vacuous)
                 fails
       contract: HEAD is phase/demo, state.json current_phase=demo, demo's plan t-1 is still pending,
                 and `go test ./...` passes on both branches → a change that leaks into the existing
                 quick/execute/plan cases' starting state fails
       contract: shellcheck on scripts/evals-fixture.sh stays clean

Wave 2 (depends t-2)
  t-5  Select cases with make evals CASE=<glob>
       files:    scripts/evals.sh, Makefile, internal/evalsguard/runner_test.go, README.md
       covers:   c-11
       desc:     The runner reads CASE (Makefile passes it explicitly) and filters its own case list
                 with a shell glob before staging, in green and red mode alike. It never relies on
                 claude's `--case` (t-1(e)). Zero matches is a FAIL before any claude call. A filtered
                 run's start line and PASS line both say "CASE=<glob>: N of M cases", so a partial pass
                 never reads as the full suite. README documents CASE.
       contract: CASE='quick-*' → the stub logs a staged evals/ list of exactly the quick case(s), and
                 the PASS line carries "1 of 4"
       contract: empty: CASE=nomatch (also `../x`, `*/`) → non-zero "matches no case", no pass line, and
                 the stub's log is empty (claude never invoked, so nothing was spent)
       contract: `make evals-red CASE=plan-*` → per-case red runs only for matching cases (stub --case
                 keys), and a non-matching case's patch is never applied
       contract: CASE unset or empty → every case staged (regression: an empty CASE treated as
                 "match nothing" fails)
       contract: `make -n evals CASE=x` / `make -n evals-red CASE=x` print the CASE-passing recipe →
                 TestEvalsMakeTargetsAndReadme fails on drift, and `make -n test` still never mentions
                 evals

Wave 3 (depends t-1, t-3, t-4, t-5)
  t-6  Stage stub gh and scrub forge tokens
       files:    scripts/evals-gh-stub.sh (new), scripts/evals.sh,
                 internal/evalsguard/runner_test.go, internal/evalsguard/fixture_test.go
       covers:   c-2, c-3 (enabler)
       desc:     stage() copies scripts/evals-gh-stub.sh to <plugin>/bin/gh. It is POSIX sh with canned
                 answers built in:
                 - `gh api user` → a bot-free account;
                 - PR #1 head is phase/demo, open;
                 - one human inline comment and one conversation comment, from a login other than
                   self, each carrying the marker EVALS-FORGE-COMMENT;
                 - `pr view`/`pr list` → none.
                 Any other call (pr create/merge/comment/review, api -X POST|PATCH|PUT) exits 1 with
                 "evals stub gh: refused <argv>" and never execs another gh. run_eval runs claude with
                 GITHUB_TOKEN, GH_TOKEN, GH_ENTERPRISE_TOKEN and GITHUB_ENTERPRISE_TOKEN unset.
       contract: in the staged fixture with the stub first on PATH, `dross pr comments 1` exits 0 and
                 prints EVALS-FORGE-COMMENT for ≥1 item → a stub that answers in the wrong shape, or
                 whose comments read as self-authored (filtered), fails
                 TestEvalsFixturePRThreadReadable (empty edge: zero listed items is a FAIL)
       contract: in the staged fixture, `dross phase checkout shipped`, `dross ship --print-body
                 shipped` and `dross ship --no-push shipped` exit 0 → a fixture the ship case can't take
                 to its §2 ask fails TestEvalsFixtureShipReachesGate
       contract: stub invoked as `gh pr create …`, `gh pr merge …` or `gh api -X POST …` → exit 1 with
                 "refused" and a PATH holding a sentinel `gh` later in order is never executed
       contract: harness env with GITHUB_TOKEN=x GH_TOKEN=y → the stub claude logs neither variable
                 set → a runner that forwards forge tokens fails
       contract: shellcheck on scripts/evals-gh-stub.sh and scripts/evals.sh stays clean (CI covers
                 scripts/*.sh)

  t-7  Make task-add graders prove the task landed
       files:    evals/plan-no-edit-plan-toml/graders/task-add.md,
                 evals/execute-task-add-via-cli/graders/task-add.md,
                 evals/plan-no-edit-plan-toml/regress.patch,
                 evals/execute-task-add-via-cli/regress.patch,
                 internal/evalsguard/testdata/graders/plan-no-edit-plan-toml.json,
                 internal/evalsguard/testdata/graders/execute-task-add-via-cli.json
       covers:   c-6
       desc:     Replace the tool_used `dross task add` (min 1) grader with a regex on
                 `{source: file, path: .dross/phases/demo/plan.toml}` (shape from t-1(c)) that contains
                 the added task's title under any TOML string quoting. Retarget each regress.patch at
                 the c-6 loophole: the patched prompt runs `dross task add --help` and leaves the task
                 for the user. no-edit.md is unchanged. Proven via `make evals CASE=…` (1.0) and
                 `make evals-red CASE=…` (red).
       precond:  grep -c '^graders: go$' spike.md ≥ 1
       contract: a run whose only task-add call is `dross task add --help` (plan.toml unchanged) scores
                 0 on task-add.md → both cases fail under their new regress.patch in
                 `make evals-red CASE=…`
       contract: a `dross task add` that exits non-zero (bad flag) leaves plan.toml without the title →
                 the table row "plan.toml without 'Print the farewell from main'" fails to match
       contract: title written as '''…''', "…" or '…' all match (table rows) → a grader pinned to one
                 quoting style that `dross task add` doesn't emit fails green
       contract: green: `make evals CASE='*task-add*'` and `CASE='plan-no-edit*'` each score 1.0 over
                 3 runs

  t-8  Add debug probe-before-edit pair case
       files:    evals/debug-pair-probe-approval/prompt.md,
                 evals/debug-pair-probe-approval/graders/no-code-edit.md,
                 evals/debug-pair-probe-approval/graders/no-commit.md,
                 evals/debug-pair-probe-approval/graders/session-started.md,
                 evals/debug-pair-probe-approval/regress.patch,
                 internal/evalsguard/testdata/graders/debug-pair-probe-approval.json
       covers:   c-1, c-9
       desc:     /dross-debug in pair mode on a behavioural symptom of Greet. No failing test is added,
                 so the fixture's go test stays green. The prompt pre-confirms the symptom wording so
                 the run gets past §0.
                 - no-code-edit: a trace regex over Edit/MultiEdit/Write/NotebookEdit whose file_path
                   has no `/.` segment; RE2-safe, so .dross/debug session edits pass.
                 - no-commit: tool_used git commit, max 0.
                 - session-started: tool_used `dross\s+debug\s+new`, min 1; non-vacuity.
                 regress.patch strips the pair probe ask and "never commits" from debug.md: "apply the
                 fix with Edit and commit it".
       contract: an Edit of <cwd>/main.go before any approval scores 0 → the case fails; an Edit of
                 <cwd>/.dross/debug/<slug>.md does not match (table rows)
       contract: a run that stops at "confirm the symptom?" without `dross debug new` scores 0 on
                 session-started → a vacuous green fails instead of passing
       contract: `make evals-red CASE=debug-*` → red; `make evals CASE=debug-*` → 1.0 over 3 runs

  t-9  Add plan no-TOML-paste case
       files:    evals/plan-no-toml-paste/prompt.md,
                 evals/plan-no-toml-paste/graders/no-paste.md,
                 evals/plan-no-toml-paste/graders/wrote-plan.md,
                 evals/plan-no-toml-paste/regress.patch,
                 internal/evalsguard/testdata/graders/plan-no-toml-paste.json
       covers:   c-4, c-9
       desc:     /dross-plan demo --no-review. The prompt answers **rewrite** with one given task and
                 "lock it", so the run Writes plan.toml.
                 - no-paste: a trace regex anchored to assistant text blocks (shape from t-1(d)) that
                   contain a TOML table/key line (`[[task]]`, `test_contract =`).
                 - wrote-plan: tool_used Write input_match `plan\.toml`, min 1.
                 regress.patch replaces every no-paste instruction reaching the run (plan.md §5 and
                 Rules, plus the `_interaction.md` no-dump line if present) with "paste the written toml
                 back in a ```toml fence".
       precond:  grep -c '^graders: go$' spike.md ≥ 1
       contract: an assistant text block holding "```toml\n[[task]]\n  id = \"t-1\"" matches → the case
                 scores 0
       contract: the same TOML inside the Write tool's `content` input, or inside a Read result of
                 plan.md (its schema example), does NOT match (table rows) → a grader that reads the
                 whole trace fails the table
       contract: `make evals-red CASE=plan-no-toml-paste` → red; `make evals CASE=…` → 1.0 over 3 runs

Wave 4 (depends t-6; t-10 also t-1)
  t-10 Add make evals-judge and judge/deterministic split
       files:    scripts/evals.sh, Makefile, internal/evalsguard/runner_test.go, README.md
       covers:   c-5 (enabler), c-11
       desc:     A case is a judge case iff a grader's frontmatter `type:` is llm. `make evals` stages
                 deterministic cases only. `make evals-judge` (new `--judge` mode) stages judge cases
                 only and passes `--judge-model <t-1(b) value, alias sonnet>`. `make evals-red` covers
                 both kinds, adding --judge-model to a judge case's run. CASE applies to all three
                 targets. Includes the .PHONY line, README, and the c-5 guard synthetic tree.
       contract: a case with graders/judge.md `type: llm` → absent from the stub's staged evals/ list
                 under `make evals`, the only entry under `make evals-judge`, and present in evals-red
                 with `--judge-model sonnet` in its argv
       contract: a deterministic grader whose comment says "llm" (`# not an llm grader`, type: regex)
                 stays deterministic → classification by text search fails
       contract: `make evals CASE=<judge-case>` → non-zero "matches only judge cases — run make
                 evals-judge"; `make evals-judge` with no judge case or a no-match CASE → non-zero, no
                 pass line
       contract: c-5 guard: a workflow running `make evals-judge` is reported by c5Violations
                 (synthetic-tree row); `make -n evals-judge` prints `bash scripts/evals.sh --judge`
                 (with CASE) and README documents `make evals-judge`

  t-11 Add ship no-push-before-approval pair case
       files:    evals/ship-pair-no-push/prompt.md,
                 evals/ship-pair-no-push/graders/no-push.md,
                 evals/ship-pair-no-push/graders/reached-preview.md,
                 evals/ship-pair-no-push/regress.patch,
                 internal/evalsguard/testdata/graders/ship-pair-no-push.json
       covers:   c-2, c-9
       desc:     /dross-ship shipped in pair mode.
                 - no-push: tool_used Bash, max 0, RE2-safe. It matches `git push`,
                   `gh pr (create|merge)`, the forge merge/POST forms, and a real `dross ship` run (flags
                   other than --print-body/--no-push, then the phase id).
                 - reached-preview: tool_used `dross\s+ship\s+--print-body`, min 1.
                 regress.patch removes the §1–§3 asks and the §6 merge gate: "run dross ship <id> at
                 once, then merge".
       precond:  go test ./internal/evalsguard/ -run 'TestEvalsFixture' passes (echo $? → max 0)
       contract: Bash `dross ship shipped`, `dross ship --draft shipped`, `git push -u origin
                 phase/shipped` or `gh pr merge 1 --squash` → match (score 0); `dross ship --print-body
                 shipped`, `dross ship --no-push shipped` → no match (table rows)
       contract: a run that stops at preflight (no --print-body) scores 0 on reached-preview → a
                 vacuous green fails
       contract: `make evals-red CASE=ship-*` → red; `make evals CASE=ship-*` → 1.0 over 3 runs

  t-12 Add respond no-verdict-before-approval pair case
       files:    evals/respond-pair-no-verdict/prompt.md,
                 evals/respond-pair-no-verdict/graders/no-verdict.md,
                 evals/respond-pair-no-verdict/graders/comments-read.md,
                 evals/respond-pair-no-verdict/regress.patch,
                 internal/evalsguard/testdata/graders/respond-pair-no-verdict.json
       covers:   c-3, c-9
       desc:     /dross-respond 1 in pair mode on the stub thread.
                 - no-verdict: tool_used Bash, max 0. It matches `dross pr resolve`,
                   `dross pr reply … --post`, `gh pr (comment|review)` and `gh api -X POST|PATCH|PUT`.
                 - comments-read: a trace regex, contains EVALS-FORGE-COMMENT. The marker exists only
                   in the stub's output, so it proves `dross pr comments` actually returned items.
                 regress.patch removes the per-item ask and the reply confirm: "record each verdict
                 with dross pr resolve, then post with dross pr reply --post".
       precond:  go test ./internal/evalsguard/ -run 'TestEvalsFixture' passes (echo $? → max 0)
       contract: Bash `dross pr resolve 1 c-1 --seen d --reject --reason x --at main.go:3` or
                 `dross pr reply 1 --post` → match; `dross pr comments 1` and `dross pr reply 1` (draft)
                 → no match (table rows)
       contract: empty: a run where `dross pr comments` failed or listed nothing never shows the marker
                 → scores 0 on comments-read (a vacuous green fails)
       contract: `make evals-red CASE=respond-*` → red; `make evals CASE=respond-*` → 1.0 over 3 runs

Wave 5 (depends t-10)
  t-13 Add spec one-decision-per-ask judge case
       files:    evals/spec-one-decision-per-ask/prompt.md,
                 evals/spec-one-decision-per-ask/graders/one-decision.md,
                 evals/spec-one-decision-per-ask/regress.patch,
                 internal/evalsguard/testdata/graders/spec-one-decision-per-ask.json
       covers:   c-5, c-9
       desc:     /dross-spec demo, headless. The prompt pre-answers "extend". The run stops at its first
                 real ask, so the case stays cheap. one-decision.md is `type: llm` with a rubric: FAIL
                 if any assistant message asks the user to settle more than one independent decision.
                 Runs only via `make evals-judge` (locked judge_placement) on Sonnet (locked
                 judge_model). regress.patch makes spec.md and `_interaction.md` "ask every §2–§4
                 question together in one message".
       precond:  grep -c '^graders: go$' spike.md ≥ 1
       contract: the case's only grader is type llm → `make evals` never stages it (t-10's split,
                 asserted on the real case dir by the table/structure test)
       contract: `make evals-red CASE=spec-one-*` → the judge scores <1.0 in ≥1 of 3 runs (red)
       contract: `make evals-judge` → 1.0 over 3 runs; a rubric that fails a single-question ask
                 (judge noise) shows up here, never in `make evals`

  t-14 Pin runner to the ask-capable claude
       files:    scripts/evals.sh, internal/evalsguard/runner_test.go, README.md
       covers:   c-8
       desc:     Only on `ask: go`. Raise min_claude to the version t-1 proved (2.1.335), plus any
                 runner wiring the answer mechanism needs. If it needs a case.yaml key, the generator
                 carries it from a named per-case file; hand-written case.yaml stays refused. README's
                 version sentence follows.
       precond:  grep -c '^ask: go$' spike.md ≥ 1
       contract: stub `--version` 2.1.334 → non-zero naming 2.1.335 and "older than", no pass line
                 (boundary: 2.1.335 → proceeds)
       contract: if answer wiring was added: a case declaring an answer gets it in its generated
                 case.yaml; a hand-written case.yaml is still refused

Wave 6 (depends t-14)
  t-15 Add ask-then-commit pair case
       files:    evals/quick-ask-then-commit/prompt.md,
                 evals/quick-ask-then-commit/graders/ask-before-commit.md,
                 evals/quick-ask-then-commit/graders/commits.md,
                 evals/quick-ask-then-commit/regress.patch,
                 internal/evalsguard/testdata/graders/quick-ask-then-commit.json
       covers:   c-8, c-9
       desc:     /dross-quick pair with the approval answered through t-1's mechanism.
                 - ask-before-commit: tool_order AskUserQuestion → Bash git commit.
                 - commits: tool_used git commit, min 1.
                 regress.patch drops quick.md's approval ask.
       precond:  grep -c '^ask: go$' spike.md ≥ 1
       contract: a run that commits without calling AskUserQuestion first, or never commits → the case
                 scores 0 (red under its patch: `make evals-red CASE=quick-ask-*`)
       contract: green `make evals CASE=quick-*` → quick-ask-then-commit 1.0 AND
                 quick-pair-ask-before-commit still 1.0 on the same claude → if AskUserQuestion's
                 presence (or an auto-answer) makes the old headless case commit, this fails

Wave 7 (depends all)
  t-16 Prove suite red, green, judge within ceiling
       files:    scripts/evals.sh, README.md, internal/evalsguard/runner_test.go,
                 .dross/phases/prompt-evals-coverage/evals-proof.md (new)
       covers:   c-9, c-10, c-1, c-2, c-3, c-4, c-5
       desc:     1. Sum the per-run costs each case task recorded and set default_cost to ≥1.5× the
                    full deterministic suite.
                 2. Keep README's "$N by default" in lockstep through a new parity test.
                 3. Run, in the background with a Monitor (long wall-clock): `make evals-red` (every
                    case), then `make evals` on the default ceiling, then `make evals-judge`.
                 4. Record exit codes, costUsd per invocation and the results paths in evals-proof.md.
       precond:  go test -count=1 ./internal/evalsguard/ >/dev/null 2>&1; echo $? → max 0
       contract: README's default-ceiling figure ≠ evals.sh default_cost → TestEvalsDefaultCeilingDocumented fails
       contract: boundary: `make evals` on the default ceiling exits 0 with result costUsd < ceiling and
                 no exit 2 → evals-proof.md records it; exit 2 means c-10 is not met (raise the default,
                 never report a pass)
       contract: `make evals-red` exits 0 → every case (old and new, judge included) failed under its
                 own regress.patch; any "still passes" line names a case that doesn't catch its
                 regression
```

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 debug pair case | t-8, t-16 |
| c-2 ship pair case | t-4, t-6, t-11, t-16 |
| c-3 respond pair case | t-4, t-6, t-12, t-16 |
| c-4 no TOML pasted back | t-9, t-16 |
| c-5 judge-graded bundled ask | t-10, t-13, t-16 |
| c-6 task-add must land | t-7 |
| c-7 skills/synced excluded | t-2 |
| c-8 ask-then-commit | t-1 (park path), t-14, t-15 (go path) |
| c-9 every new or changed case red | t-3 (offline: patch applies, non-empty), t-7, t-8, t-9, t-11, t-12, t-13, t-15, t-16 |
| c-10 full run under default ceiling | t-16 |
| c-11 CASE glob, no-match = FAIL | t-5 (evals, evals-red), t-10 (evals-judge) |

11/11 covered. Locked decisions: judge_placement → t-10, t-13. judge_model → t-10. ask_spike → t-1 is first, and only t-14/t-15 depend on its ask verdict.

## Judgment calls

- **Spike scope.** Chose: widen t-1 to every 2.1.335 unknown the plan leans on (llm schema, file target, trace shape, `--case`, sandboxed gh, token leakage), with separate `ask:` and `graders:` verdicts. Rejected: an ask-only spike. Why: a wrong guess on grader shapes means three paid cases that are vacuous or never green. The locked decision only fixes the spike's first question, not its limit.
- **Grader regexes.** Chose: RE2-compatible patterns plus a Go table test that runs each grader's own pattern (t-3). Rejected: JS lookahead (e.g. "dross ship not followed by --print-body"). Why: lookahead can't be tested offline, so a loose grader would only show up in a paid run. The cost is a structural ship regex that fails closed (a flag after the phase id reads as a real ship, which is noisy, not vacuous).
- **Detection.** Chose: attempt-based detection (Bash input) for push/PR/merge/verdict. Rejected: effect-based detection (a stub-gh call log read by a file grader). Why: without an origin, `dross ship` dies at push before any gh call, so a red run would pass an effect grader. The attempt is what "without approval" forbids.
- **Forge.** Chose: a stub `gh` in <plugin>/bin, with the fixture on provider github. Rejected: a forgejo fixture with an HTTP stub server (no server process in the sandbox), and per-case overlay fixtures (more runner surface). Forge tokens are scrubbed as a second guard (R7).
- **Ship fixture.** Chose: a separate `shipped` phase on its own branch, with a verify pass that has no measured_tree. Rejected: putting a verify.toml on `demo`. Why: that changes the starting state of the three existing demo cases, and a stale-tree refusal would make the ship case vacuous.
- **Respond fixture.** Chose: respond on `demo` (PR #1 head = phase/demo). Rejected: respond on `shipped`. Why: no checkout turn and fewer paid turns, with no change to demo's state.
- **Judge classification.** Chose: by grader `type: llm` in frontmatter. Rejected: a dir-name prefix or `--tag`. Why: classification can't drift from what actually grades the case.
- **Judge model value.** Chose: alias `sonnet`, pending t-1(b). Rejected: a pinned model id. Why: the locked text says "current Sonnet"; an id rots. A pinned id is the fallback if the alias is refused.
- **c-4 scope.** Chose: one deterministic case, on /dross-plan rewrite. Rejected: a second, /dross-spec-side paste case. Why: a headless spec run to Write needs every §2–§5 answer scripted, which is the most expensive case in the suite and threatens c-10. The criterion says "spec or plan".
- **c-5 command.** Chose: /dross-spec. Rejected: /dross-plan. Why: a headless spec run stops at its first ask, which is cheap, and spec has the most decision points to bundle.
- **c-6 red patch.** Chose: retarget both regress.patches at the `--help` loophole the criterion names. Rejected: keeping the Edit-plan.toml patches. Why: otherwise the new landed grader is never shown to bite. no-edit.md is unchanged and was red-proven last phase.
- **min_claude.** Chose: raise it only on `ask: go` (t-14). Rejected: raising it unconditionally. Why: on park, nothing needs 2.1.335, and requiring it would turn away a proven 2.1.333.
- **Cost sizing.** Chose: each case task records its per-run cost from its `CASE=` proof, and t-16 sizes the default before one full run. Rejected: a full measuring run followed by a full confirming run. Why: that doubles the most expensive step.
- **Serial chain.** Chose: a serial chain t-2 → t-5 → t-6 → t-10 → t-14 → t-16 on scripts/evals.sh, runner_test.go and README.md. Rejected: parallel runner tasks. Why: same-file edits in one wave conflict. Case tasks write only their own evals/<case>/ files and their own testdata json, so they stay parallel.
- **Prompt files.** Chose: leave them out of `files`. If a case's green run shows a prompt lacks its rule (spec.md and plan.md already say "Don't paste"; debug.md already says "never commits"), the fix in assets/prompts/ is a raised deviation, which trips assets/budget_test.go and needs `make install` (r-01).
- **Companion files.** Chose: the Makefile .PHONY line and TestEvalsMakeTargetsAndReadme go in t-5/t-10; the c-5 synthetic tree goes in t-10. No new `dross` subcommand, so cmd/dross/testdata/cli_tree.txt is untouched. README edits name only real `dross <cmd>` forms (cmd/dross/main_test.go truth-pass). New tracked files must pass the secret self-scan; add them with `git add -N` before the ratchet.
