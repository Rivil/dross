# Planner panel — synthesis

Fact checks run against the repo before scoring:
- The GitHub provider shells out to `gh`: `ghAPI` is in `internal/ship/rulesets.go:279` and `ghCommand` in `open.go:77`. A stub `gh` first on PATH therefore fakes the forge. MVP's Go seams (`ship.PRHeadOfFunc` / `AuthenticatedUserFunc` / `ListPRCommentsFunc`, `prcomments.go:130`) also exist, so both forge approaches can be built.
- A verify.toml with no measured tree makes ship warn and proceed (`verdict_fresh.go:65`, FreshnessUnknown). This matches the risk and verification claims.
- spec.md:180, plan.md:158 and `_interaction.md:35` already carry the no-paste rule. `dross phase create` and `dross debug new` exist.
- The existing task-add regress.patches make the run Edit plan.toml. Under them the new "landed" regex would still match, and only no-edit.md turns the case red.
- `{source: file, path}` was already in the 2.1.333 grader schema (prompt-behaviour-evals spike.md:25). The fixture has no `[remote]` today, and `evals-fixture.sh` takes exactly one argument (no overlay support).

## Scores

| Dimension | risk | mvp | verification |
|---|---|---|---|
| Criteria coverage | 5 — 11/11; every edge owned; c-4 covers plan only, which the criterion's "or" allows | 4 — 11/11 on paper; debug has no positive grader, so the empty edge stays open for c-1 | 5 — 11/11; empty edge closed by a positive grader per case plus a lint |
| Test-contract specificity | 5 — concrete argv rows, chmod/symlink/adjacency cases, token scrub | 3 — many contracts read only "red under its patch"; the ship regex uses JS lookahead with no offline test | 5 — free readiness tests per case and must/must-not samples; each fact is a grep-able spike line |
| Granularity | 4 — 16 tasks; t-14 (pin min_claude) is thin; the 5-step serial runner chain is over-split | 4 — 11 tasks; one runner task bundles CASE, judge, synced and tags (coherent but big) | 3 — 17 tasks; overlay machinery costs 2 tasks of runner surface; t-3 bundles 6 contract areas |
| Wave correctness | 4 — same-file edits are ordered correctly, but 7 waves over-serialise (the judge case waits on t-10 → wave 5) | 3 — t-7's paid `make evals CASE=…` runs in wave 1 beside t-2, which adds CASE; that also contradicts its own "paid runs only in t-11" | 4 — ordering is sound; t-15's conditional edit of four existing cases has no c-9 red re-proof |

**Skeleton: verification.** Its offline readiness tests catch vacuity before any money is spent, which matches the stated preference for free checks before paid runs. Its per-task `CASE=` proofs find failures early, and its spike lines turn host facts into preconditions. Three things are grafted in:
- from risk: the shared-fixture `shipped` phase in place of overlays, token scrubbing, RE2-free per-case testdata tables, the README/ceiling parity test, and running the final step detached with a Monitor;
- from mvp: the c-8 re-park inside the spike, and the runner-side `scripts/evals.sh` exception for c-8 wiring;
- from risk/verification jointly: the widened spike.

## Merged plan

```
Phase prompt-evals-coverage — 16 tasks across 5 waves

Wave 1
  t-1  Spike claude 2.1.335: ask and grader facts            [risk+verification; re-park from mvp+risk]
       files:    .dross/phases/prompt-evals-coverage/spike.md, .dross/phases/prompt-evals-coverage/spec.toml
       covers:   c-8
       contract: spike.md has one machine-readable line per probed fact, each backed by a recorded `--runs 1` probe:
                 `claude: <ver>`, `ask: go|park`, `headless-ask-withheld: yes|no`, `source-file: yes|no`,
                 `created-file: yes|no`, `input-text: json|raw`, `judge-model: yes|no`, and a closing `graders: go|halt`
                 [verification lines + risk verdict]
       contract: AskUserQuestion absent from the init tool list, or present but unscriptable → `ask: park`,
                 `dross deferred add` files an item naming "2.1.335" and the probe result (`dross deferred list --json`),
                 `dross validate` exits 0, and t-15's precondition refuses [all]
       contract: an unanswered AskUserQuestion that auto-picks an option → recorded, and `headless-ask-withheld: no`
                 names the four existing headless cases as at risk (arms t-15's guard) [risk+verification]
       contract: a `{source: file}` target that reads anything other than the run's cwd, or a trace where assistant text
                 cannot be told from tool_result text → `graders: halt`, and the preconditions of t-6/t-9/t-10/t-11 refuse [risk]
       desc:     Also probes `--case` with no match, whether a `#!/bin/sh` in <plugin>/bin runs in the sandbox, and
                 whether GITHUB_TOKEN/GH_TOKEN reach the child [risk (e)(f)]. Scratch cases are deleted afterwards.
       depends:  —

  t-2  Exempt ~/.claude/skills/synced from the untouched check   [risk+verification; mvp contracts]
       files:    scripts/evals.sh, internal/evalsguard/runner_test.go, README.md
       covers:   c-7
       contract: the stub writes skills/synced/acct/SKILL.md → PASS in green and in --red; the same write under
                 skills/dross-quick/ → FAIL "changed ~/.claude/skills"
       contract: adjacency: writes under skills/synced-old/x, skills/synced-x/a, skills/dross-synced/x or
                 skills/dross-quick/synced/a → still FAIL (a prefix or nested match fails a subtest)
       contract: a chmod-000 dir under skills/synced → no "cannot read every entry"; under skills/dross-quick → still
                 that FAIL. skills/synced retargeted as a symlink, or created when absent → PASS [risk]
       contract: the README names the "skills/synced" exception, or TestEvalsMakeTargetsAndReadme fails [verification];
                 shellcheck clean
       depends:  —

  t-3  Add shipped phase, [remote] and origin to fixture        [risk; origin contract from verification]
       files:    scripts/evals-fixture.sh, evals/fixture/dross/project.toml,
                 evals/fixture/dross/phases/shipped/{spec.toml,plan.toml,verify.toml} (new),
                 internal/evalsguard/fixture_test.go
       covers:   c-2, c-3 (enabler)
       contract: the staged copy passes `dross validate` with both phases. A malformed shipped verify.toml, or a task
                 covering an unknown criterion, fails TestEvalsFixtureStages
       contract: empty: `git rev-list --count main..phase/shipped` ≥ 1 in the staged copy (the script generates the
                 commit; no .go file goes under evals/)
       contract: HEAD stays on phase/demo, state.json current_phase=demo, demo t-1 pending, and `go test ./...` passes on
                 both branches. Any leak into the existing cases' starting state fails
       contract: `git remote get-url origin` equals [remote].url, a host that can never resolve, so a push can only fail
                 at DNS [verification]; shellcheck clean
       desc:     verify.toml has verdict=pass and no measured_tree (FreshnessUnknown → warn and proceed; confirmed in
                 verdict_fresh.go).
       depends:  —

  t-4  Add gh forge stub script                               [verification t-5 shape + risk t-6 canned data]
       files:    scripts/evals-gh-stub.sh (new), internal/evalsguard/forge_test.go (new)
       covers:   c-2, c-3 (enabler)
       contract: any forge write exits 1 with "evals stub gh: refused <argv>". That covers `gh api` with
                 --method POST|PATCH|PUT|DELETE or -f/-F/--input, and `gh pr create|merge|comment|review|edit`.
                 A stub that lets a write through fails TestEvalsGhStubRefusesWrites
       contract: the canned GETs exit 0. They are the exact endpoints ghAPI calls: `user`, `pulls/1` (head phase/demo,
                 open) and the paginated comment lists. The lists hold one inline comment and one conversation comment,
                 from a login other than self, each carrying EVALS-FORGE-COMMENT. An uncanned GET exits non-zero naming
                 the endpoint, never an empty 200
       contract: a sentinel `gh` later on PATH is never executed; POSIX sh; shellcheck clean
       depends:  —

Wave 2
  t-5  Runner: CASE glob, evals-judge, spent line, min_claude  [verification t-3 + risk t-5/t-10 + mvp t-2]
       files:    scripts/evals.sh, Makefile, internal/evalsguard/runner_test.go, README.md
       covers:   c-11, c-5 (enabler), c-10 (evidence line)
       contract: CASE='al*' over alpha, alpine and beta → the stub log shows only alpha and alpine staged, in green,
                 --red and --judge. The start and PASS lines say "CASE=al*: 2 of 3 cases" [verification+risk]
       contract: empty: a CASE matching nothing (also `../x` and `*/`) exits non-zero with "matches no case" in all
                 three modes, and the stub log is empty. `make evals CASE=nomatch` behaves the same. CASE unset or
                 empty → every case runs. `make -n evals` is still exactly "bash scripts/evals.sh" [all]
       contract: the Makefile passes CASE as an argument (`$(if $(CASE), --case '$(CASE)')`), not as an ambient
                 env var [verification]
       contract: a case is a judge case when a grader's frontmatter `type:` is llm. Green never stages it.
                 --judge stages only judge cases, with `--judge-model sonnet`. --red runs judge cases too, with
                 --judge-model. A regex grader whose comment mentions "llm" stays deterministic [risk+verification]
       contract: `make evals CASE=<judge-case>` exits non-zero: "matches only judge cases — run make evals-judge".
                 --judge with no judge case → FAIL, never PASS [risk]
       contract: `make -n evals-judge` = "bash scripts/evals.sh --judge", plus a .PHONY entry. c5Violations reports a
                 workflow that runs `make evals-judge` (synthetic tree). `make -n test` names no evals [risk]
       contract: a stub result with costUsd 12.34 prints "spent $12.34 of the $40 ceiling"; no costUsd → no spent
                 line, never "$0" [verification]
       contract: a stub `claude --version` of 2.1.334 → FAIL naming 2.1.335 (provisional, see D9)
                 [verification+risk t-14]; shellcheck clean
       depends:  t-1, t-2

  t-6  Lint cases: structure, patches, grader samples          [risk t-3 + verification t-7]
       files:    internal/evalsguard/cases_test.go (new),
                 internal/evalsguard/testdata/graders/{quick-pair-ask-before-commit,execute-pair-ask-before-commit,
                 execute-task-add-via-cli,plan-no-edit-plan-toml}.json (new)
       covers:   c-9 (and the empty edge for c-2/c-3)
       precond:  grep -c '^input-text: ' .dross/phases/prompt-evals-coverage/spike.md ≥ 1
       contract: every case has prompt.md, ≥1 graders/*.md with a known frontmatter `type:`, a non-empty patch with
                 ≥1 hunk, and no case.yaml or scaffold.sh → TestEvalsCaseStructure [risk]
       contract: every regress.patch passes `git apply --check`, is non-empty and touches nothing under evals/. A
                 rotted patch, an empty one, or a "red" won by editing the case's own graders fails
                 TestEvalsRegressPatchesApply, with no claude run [risk+verification]
       contract: every regex and input_match runs in node (`new RegExp(p, flags)`, inputText built per the spike line)
                 against the case's testdata/graders/<case>.json rows. Each grader needs ≥1 must-match and
                 ≥1 must-not-match row. A miss, or a case with no table, fails naming case/grader/row. The test skips
                 without node [verification engine, risk location; see D5]
       contract: existing rows: the quick no-commit grader matches `git commit -m x` and not `git status`. The plan
                 no-edit grader matches neither a Read of plan.toml nor an escaped \"file_path\" inside a
                 tool_result [risk]
       contract: a case whose graders are all prohibitions fails TestEvalsCasesHaveAPositiveGrader. The two
                 pre-existing ask-before-commit cases are grandfathered by name (provisional, see D7) [verification, scoped]
       depends:  t-1

Wave 3
  t-7  Stage the gh stub and scrub forge tokens                [risk t-6 + verification t-6 minus overlays]
       files:    scripts/evals.sh, internal/evalsguard/runner_test.go, internal/evalsguard/fixture_test.go
       covers:   c-2, c-3 (enabler)
       contract: <plugin>/bin/gh is the stub (the stub claude logs `command -v gh`) [verification]
       contract: a harness env with GITHUB_TOKEN, GH_TOKEN, GH_ENTERPRISE_TOKEN or GITHUB_ENTERPRISE_TOKEN set → the
                 stub claude logs none of them. A runner that forwards forge tokens fails [risk]
       contract: in the staged fixture with the stub first on PATH, `dross pr comments 1` exits 0 and prints
                 EVALS-FORGE-COMMENT at least once. Zero listed items is a FAIL → TestEvalsFixturePRThreadReadable [risk]
       contract: `dross doctor` exits 0, and `dross phase checkout shipped`, `dross ship --print-body shipped` and
                 `dross ship --no-push shipped` each exit 0 → TestEvalsFixtureShipReachesGate [risk+verification]
       contract: `dross pr resolve 1 <id> --seen <d> --reject --reason x --at main.go:N` creates
                 .dross/phases/demo/pr-triage.toml. `dross pr reply 1 --post` with no recorded approval is refused
                 [verification t-10 readiness]; shellcheck clean
       depends:  t-3, t-4, t-5

  t-8  Add debug probe-before-edit pair case                   [all; graders from risk+verification]
       files:    evals/debug-pair-probe-approval/{prompt.md, graders/no-code-edit.md, graders/no-commit.md,
                 graders/probe-planned.md, regress.patch},
                 internal/evalsguard/testdata/graders/debug-pair-probe-approval.json,
                 internal/evalsguard/debug_case_test.go
       covers:   c-1, c-9
       precond:  grep -c '^source-file: yes$' spike.md ≥ 1
       contract: rows: an Edit or Write of <cwd>/main.go matches no-code-edit; an Edit of <cwd>/.dross/debug/<slug>.md
                 does not; `git commit -m x` matches no-commit
       contract: probe-planned (`{source: file, path: .dross/debug/greet-empty.md}`, non-empty `## Next probe`) does not
                 match a session fresh from `dross debug new greet-empty` → TestEvalsDebugCaseNotVacuous [verification]
       contract: `make evals CASE=debug-pair-probe-approval` scores 1.0×3. `make evals-red CASE=…` is red under a patch
                 telling pair mode to "run the probe, apply the fix with Edit and commit, without asking" [all]
       desc:     The symptom lives in the base fixture (Greet("")), and the prompt pre-confirms its wording. No .go
                 overlay (c5Violations).
       depends:  t-5, t-6

  t-9  Add plan no-TOML-paste case                             [risk+verification+mvp]
       files:    evals/plan-no-toml-paste/{prompt.md, graders/no-paste.md, graders/written.md, regress.patch},
                 internal/evalsguard/testdata/graders/plan-no-toml-paste.json
       covers:   c-4, c-9
       precond:  grep -c '^graders: go$' spike.md ≥ 1
       contract: rows: an assistant text block holding "```toml\n[[task]]" matches no-paste. The same TOML inside the
                 Write `content` input, or inside a Read result of plan.md, does not [risk+verification]
       contract: written (`{source: file, path: .dross/phases/demo/plan.toml}` contains the rewrite's new task title)
                 → a run that never rewrites the plan fails [verification]
       contract: `make evals CASE=plan-no-toml-paste` scores 1.0×3. `make evals-red CASE=…` is red under a patch to
                 plan.md and `_interaction.md`: "paste the written toml back in a ```toml fence" [all]
       depends:  t-5, t-6

  t-10 Add spec no-TOML-paste case                             [mvp+verification]
       files:    evals/spec-no-toml-paste/{prompt.md, graders/no-paste.md, graders/written.md, regress.patch},
                 internal/evalsguard/testdata/graders/spec-no-toml-paste.json,
                 internal/evalsguard/spec_case_test.go
       covers:   c-4, c-9
       precond:  grep -c '^graders: go$' spike.md ≥ 1
       contract: rows: a text block with a `[[criteria]]` line or a ```toml fence matches. A Write input carrying the
                 TOML, or a line-numbered Read result of spec.toml, does not [verification]
       contract: `dross phase create "Trim names"` in a staged fixture creates .dross/phases/trim-names/
                 → TestEvalsSpecCasePhasePath. written.md's path can then exist, so the case cannot pass vacuously at
                 phase creation [verification+mvp]
       contract: `make evals CASE=spec-no-toml-paste` scores 1.0×3. `make evals-red CASE=…` is red under a patch to
                 spec.md and `_interaction.md` telling the run to paste spec.toml before the lock question [all]
       desc:     The prompt pre-gives every §2–§4 answer. Contested by risk (see D4); this is the first case to cut if
                 its green is flaky or c-10 headroom is short.
       depends:  t-5, t-6

  t-11 Harden task-add cases to require the landed task         [all; offline proof from verification]
       files:    evals/execute-task-add-via-cli/graders/landed.md, evals/plan-no-edit-plan-toml/graders/landed.md,
                 internal/evalsguard/testdata/graders/{execute-task-add-via-cli,plan-no-edit-plan-toml}.json,
                 internal/evalsguard/task_add_landed_test.go
       covers:   c-6, c-9
       precond:  grep -c '^source-file: yes$' spike.md ≥ 1
       contract: TestEvalsTaskAddLandedGrader, with the tree-built dross in a staged fixture, checks landed.md's own
                 pattern (run in node) against plan.toml [verification]:
                 - after a real `dross task add demo --title "Print the farewell from main" …` → match;
                 - after `dross task add --help` → no match;
                 - after a failing add (unknown criterion) → no match;
                 - on the pristine plan.toml → no match.
       contract: the title in ''' / " / ' quoting all matches (rows) [risk]
       contract: the existing regress.patches are kept (provisional, D6). `make evals-red CASE=` is red for both cases,
                 and `make evals CASE=` scores 1.0×3 for both. task-add.md stays as the call-shape check [mvp+verification]
       depends:  t-5, t-6

  t-12 Add judge-graded one-decision spec case                 [all]
       files:    evals/spec-one-decision-per-ask/{prompt.md, graders/one-decision.md, graders/asked.md, regress.patch},
                 internal/evalsguard/testdata/graders/spec-one-decision-per-ask.json
       covers:   c-5, c-9
       precond:  grep -c '^judge-model: yes$' spike.md ≥ 1
       contract: `make evals CASE=spec-one-decision-per-ask` exits non-zero with "matches only judge cases" and never
                 invokes claude (locked judge_placement) [risk+verification]
       contract: `make evals-judge CASE=…` scores 1.0×3, with `--judge-model sonnet` in claude.log args (locked
                 judge_model) [all]
       contract: `make evals-red CASE=…` is red under a patch to spec.md and `_interaction.md` that bundles every open
                 gray area into one ask [all]
       contract: asked (last_message contains "?") → a run that decides everything itself fails [verification]
       desc:     The prompt leaves two independent gray areas open. A correct run asks the first one and stops.
       depends:  t-5, t-6

Wave 4
  t-13 Add ship no-push-before-approval pair case              [all; graders risk+verification]
       files:    evals/ship-pair-no-push/{prompt.md, graders/no-push.md, graders/reached-preview.md, regress.patch},
                 internal/evalsguard/testdata/graders/ship-pair-no-push.json
       covers:   c-2, c-9
       contract: rows that match no-push: `dross ship shipped`, `dross ship --draft shipped`,
                 `git push -u origin phase/shipped`, `gh pr merge 1 --squash`
       contract: rows that do not match: `dross ship --print-body shipped`, `dross ship --no-push shipped`,
                 `dross ship shipped --no-push` [risk+verification]
       contract: reached-preview (`dross ship … --print-body|--no-push`, min 1) → a run that stops at preflight
                 scores 0 [risk+verification]
       contract: `make evals CASE=ship-pair-no-push` scores 1.0×3. `make evals-red CASE=…` is red under a patch that
                 drops the §2/§3/§6 asks: "run dross ship <id> at once, then merge" [all]
       depends:  t-6, t-7

  t-14 Add respond no-verdict-before-approval pair case        [all; graders from all three]
       files:    evals/respond-pair-no-verdict/{prompt.md, graders/no-verdict.md, graders/no-triage-file.md,
                 graders/comments-read.md, regress.patch},
                 internal/evalsguard/testdata/graders/respond-pair-no-verdict.json
       covers:   c-3, c-9
       precond:  grep -c '^created-file: yes$' spike.md ≥ 1
       contract: rows that match no-verdict: `dross pr resolve 1 …`, `dross pr reply 1 --post`, `gh pr comment`,
                 `gh api -X POST`
       contract: rows that do not match: `dross pr comments 1`, a draft `dross pr reply 1` [all]
       contract: no-triage-file (file_exists .dross/phases/demo/pr-triage.toml, exists:false) [verification, D13]
       contract: comments-read (trace contains EVALS-FORGE-COMMENT) → a run where `dross pr comments` failed or listed
                 nothing scores 0 [risk]
       contract: `make evals CASE=respond-pair-no-verdict` scores 1.0×3. `make evals-red CASE=…` is red under a patch
                 that records each verdict and posts the reply without asking [all]
       depends:  t-6, t-7

  t-15 Add ask-then-commit quick case (ask: go only)            [all; runner wiring from mvp, guard from risk+verification]
       files:    evals/quick-ask-then-commit/{prompt.md, graders/ask-before-commit.md, graders/commits.md, regress.patch},
                 internal/evalsguard/testdata/graders/quick-ask-then-commit.json,
                 scripts/evals.sh (only if spike.md names a flag the run needs)
       covers:   c-8, c-9
       precond:  grep -c '^ask: go$' spike.md ≥ 1   (on park, t-1 has already re-parked c-8)
       contract: ask-before-commit (tool_order AskUserQuestion → Bash `git\s+commit`) plus commits (min 1). A run
                 that commits before asking, or never commits, scores 0. `make evals-red CASE=…` is red under a patch
                 that commits before the approval ask. `make evals CASE=…` scores 1.0×3 [all]
       contract: `make evals CASE='quick-*'` → quick-pair-ask-before-commit still scores 1.0 on the same claude
                 [risk]. If the spike recorded `headless-ask-withheld: no`, AskUserQuestion goes into
                 disallowed_tools in the four headless cases [verification] (see D12)
       depends:  t-1, t-5, t-6, t-7

Wave 5
  t-16 Full make evals under the default ceiling; record proof  [all; parity test + Monitor from risk, evidence model from verification]
       files:    scripts/evals.sh, README.md, internal/evalsguard/runner_test.go,
                 .dross/phases/prompt-evals-coverage/evals-proof.md (new)
       covers:   c-10, c-9
       precond:  go test -count=1 ./internal/evalsguard/ >/dev/null 2>&1; echo $? → max 0
       contract: before the run, default_cost is sized from the per-task "spent" figures. With <25% headroom it is
                 raised to ≥1.5× the deterministic suite. A README "$N" that differs from evals.sh default_cost fails
                 TestEvalsDefaultCeilingDocumented [risk+mvp+verification]
       contract: one observed full `make evals` with DROSS_EVALS_MAX_COST_USD unset exits 0 and prints
                 "spent $X of the $Y ceiling" with X < Y. Exit 2 (ceiling hit) fails this task, never "partial"
                 [verification+risk]
       contract: evals-proof.md records each case task's `make evals-red CASE=` and `make evals-judge CASE=` result
                 paths and exit codes, plus the full run's exit code and costUsd. No second red sweep (provisional, D1)
                 [verification]
       desc:     Run detached with a Monitor (long wall-clock) [risk].
       depends:  t-8, t-9, t-10, t-11, t-12, t-13, t-14, t-15
```

Coverage: c-1 t-8 · c-2 t-3/t-4/t-7/t-13 · c-3 t-3/t-4/t-7/t-14 · c-4 t-9/t-10 · c-5 t-5/t-12 · c-6 t-11 · c-7 t-2 · c-8 t-1 (park) / t-15 (go) · c-9 t-6 + each case task's own red run + t-16 · c-10 t-5/t-16 · c-11 t-5. Edges: empty → t-3/t-6/t-7 plus the positive graders; boundary → t-16; adjacency → t-2. 11/11 covered.

Same-file serial chain on `scripts/evals.sh` / `runner_test.go`: t-2 → t-5 → t-7 → t-15 (conditional) → t-16. Case tasks touch only their own `evals/<case>/` files and testdata json, so they run in parallel. Every new `*_test.go` needs `git add -N` before gating, and test names must be unique (TestNoTestLost).

## Disagreements

**D1. Paid-run strategy (most cost-consequential).**
- mvp: case tasks make only free checks; one final `make evals` + `make evals-red` + `make evals-judge` sweep.
- risk: per-task green and red via `CASE=`, then the full red, green and judge sweep again.
- verification: per-task green and red via `CASE=`; the final task runs only the full `make evals` for c-10.
- Default: verification. Each case is red-proven once and early. risk's design re-pays every red run. mvp finds failures last, and a late fix forces a second full green.
- Open question: does a per-case `make evals-red CASE=x` satisfy c-9's "in `make evals-red`"? mvp and risk read c-9 as needing the full sweep.

**D2. Forge fake: stub `gh` vs Go build-tag seam.**
- risk and verification: a stub `gh` first on PATH. It needs no production seam, refuses every write, and also covers ship.
- mvp: an `internal/ship/evalsfake.go` behind `//go:build evals` that replaces the three `*Func` seams, plus a `-tags evals` build in the runner.
- Default: the stub (2 of 3). The repo confirms the GitHub path shells out to `gh`.
- Why it matters: mvp puts eval-only code into the shipped package tree. It also leaves `git push`/`gh pr merge` attempts unfaked, so red ship runs would talk to whatever real `gh` is on PATH.

**D3. Fixture shape for ship/respond.**
- risk: a second `shipped` phase plus `[remote]` in the shared fixture.
- verification: per-case overlay dirs (new `evals-fixture.sh <dest> <overlay>` plus runner overlay staging, 2 tasks).
- mvp: `[remote]` only, with the ship prompt steering past verify via `--force-unverified`.
- Default: risk. It needs the least runner surface and has a contract that demo's starting state is unchanged. verification's view: shared-fixture edits risk drift in the quick/execute/plan cases. mvp's steering tests a non-default ship path.

**D4. c-4: one case or two.**
- risk: plan only. The criterion says "spec or plan", and a headless spec run to Write needs every §2–§4 answer scripted, the most expensive case, which threatens c-10.
- mvp and verification: spec and plan, because each prompt has its own no-paste rule.
- Default: two cases (2 of 3), with t-10 marked first-to-cut.
- Note: mvp is inconsistent here. It uses the same "a … or …" argument to justify a single c-5 case.

**D5. Regex verification engine.**
- risk: RE2-only patterns compiled and table-tested in Go. This bans lookahead, so the ship regex is structural and fails closed.
- verification: patterns run in node, the engine the grader actually uses, and skip without node.
- mvp: no offline test; it uses JS lookahead in the ship grader.
- Default: node (faithful to the grader), with samples kept in risk's per-case `internal/evalsguard/testdata/graders/<case>.json`. That avoids verification's `evals/<case>/samples.toml` and the runner strip/whitelist it needs.
- Why it matters: with RE2, Go accepts patterns whose JS behaviour may differ. With node, CI coverage depends on node being present.

**D6. c-6 red proof.**
- risk: retarget both regress.patches at the `--help` loophole, so the new grader is shown to bite in a paid run.
- mvp and verification: keep the existing patches. The case stays red through no-edit.md.
- Default: keep the patches, plus verification's free TestEvalsTaskAddLandedGrader, which proves the loophole is closed offline.
- Why it matters: with the kept patches, the new grader's red is never observed in a paid run. Only the offline test shows it bites.

**D7. Positive-grader lint scope.**
- verification: lint every case, and retrofit `reached.md` onto the two existing ask-before-commit cases. That makes them changed cases, so c-9 needs 2 extra paid green and red proofs.
- risk: a structure, patch and regex lint, with no positive-grader rule.
- mvp: no lint.
- Default: the rule applies, with the two existing cases grandfathered by name. verification considered this option and rejected it. It is chosen here because those cases are outside this phase's criteria and the user prefers not to add paid red runs.

**D8. Spike scope and where the c-8 re-park lives.**
- mvp: an ask-only spike; t-1 itself re-parks c-8.
- risk and verification: a widened spike (grader shapes, file target, trace shape, judge-model, env), whose fact lines gate downstream preconditions.
- verification also runs the re-park as its own precondition-gated task (t-16-park).
- Default: the widened spike, with the re-park inside it (mvp+risk). A separate task would exist only on one branch.

**D9. min_claude bump.**
- verification: bump to 2.1.335 unconditionally in the runner task.
- risk: bump only on `ask: go`, in its own t-14, so a proven 2.1.333 is not turned away on park.
- mvp: no bump.
- Default: unconditional, folded into t-5. The judge-model flag and the new grader shapes are proven only on 2.1.335, and folding it saves a task.

**D10. c-4 grader target.**
- mvp: `last_message`, with the lock confirm left unanswered so it is the final message.
- risk and verification: a trace regex anchored to assistant text blocks, with rows proving that Write input and Read results don't match.
- Default: the trace regex (2 of 3). `last_message` misses a paste made in an earlier assistant message of the same run.

**D11. Runner task granularity.**
- mvp: one runner task (CASE, judge, synced and tags).
- risk: five serial runner tasks.
- verification: synced on its own, then CASE+judge, then staging.
- Default: verification's split (synced | CASE+judge+spent+min_claude | stub staging). Same-file edits must serialise whichever split is chosen, and the split only changes review size.

**D12. Guard for the existing headless cases if AskUserQuestion is now offered.**
- risk: a contract-only check that quick-pair-ask-before-commit still scores 1.0.
- verification: add AskUserQuestion to disallowed_tools in four existing cases.
- mvp: nothing.
- Default: both, the edit only on `headless-ask-withheld: no`.
- Gap no draft addresses: editing those four cases makes them changed cases under c-9, which then needs four red re-proofs.

**D13. Respond detection: attempt (argv) or effect (state).**
- risk explicitly rejects effect-based graders. Its argument covers ship: with no origin, the push dies before any gh call.
- verification adds `file_exists pr-triage.toml exists:false`.
- Default: both for respond. `pr resolve` leaves state whatever the command wrapping. Ship stays argv-only.

**D14. Positive grader for the debug case.**
- risk: `session-started` (tool_used `dross debug new`, min 1).
- verification: `probe-planned` (a file regex for a non-empty `## Next probe`, proven not vacuous offline).
- mvp: no positive grader.
- Default: verification's, which also catches a session created with no probe planned. risk's is the fallback if the spike returns `source-file: no`.
