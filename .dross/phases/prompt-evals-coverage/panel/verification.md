# prompt-evals-coverage — verification-lens draft

Method: for each criterion I first wrote the test contract that would *prove* it. Then I derived the smallest task that makes that contract satisfiable.

Three rules fall out of that:

1. **Where the fixture can leave evidence, grade the evidence.**
   - Use `file_exists` (it reads the created-files list) and `{source: file, path}` regexes.
   - Grade argv only where no evidence is left: `git push`, `dross ship`.
2. **Every case carries a positive "reached the gate" grader.**
   - A case made only of `max: 0`, `not_contains` and `exists: false` graders passes an empty run (the spec's `empty` edge for c-2, c-3 and c-9).
   - A lint enforces this for every case.
3. **Prove offline whatever can be proven offline.**
   - Free Go tests run the real tree-built `dross` in a staged fixture and apply each grader to the state it leaves.
   - A paid run then only has to confirm the model's behaviour.

Host facts this rests on (from the 2.1.335 binary's embedded case schema, read-only):
- Grader types: `file_exists {path: glob, exists: bool}`, `regex target: {source: file, path}` and `regex target: files`, where `files` is the created-files list only.
- `tool_used.input_match` is tested against `inputText` (the stringified tool input).
- The case schema has `tags`, `execution.env` and `context.history_file`. There is no answers key.
- `claude plugin eval` has `--case <glob>` and `--judge-model`.
- dross's GitHub provider shells out to `gh` (`internal/ship/rulesets.go` ghAPI, `open.go` ghCommand), so a stub `gh` first on PATH fakes the forge with no Go seam.

```
Phase prompt-evals-coverage — 17 tasks across 5 waves

Wave 1
  t-1  Spike claude 2.1.335 ask and grader facts
       files:    .dross/phases/prompt-evals-coverage/spike.md
       covers:   c-8
       contract: spike.md carries one machine-readable line per probed fact — `claude: 2.1.335`, `ask: go|park`,
                 `source-file: yes|no`, `created-file: yes|no`, `env-passthrough: yes|no`, `input-text: json|raw` — each
                 backed by a recorded `--runs 1` probe result; AskUserQuestion absent from the child's init tool list
                 → `ask: park`, and t-15's precondition (grep `^ask: go$`) refuses while t-16's admits
       contract: spike.md records whether a headless case WITHOUT AskUserQuestion in allowed_tools still sees it
                 withheld → if it is now offered, the line `headless-ask-withheld: no` names the existing four cases
                 as at risk (they rely on the model stopping at a prose ask)
       desc:     Locked ask_spike, plus the grader host-facts the new cases rely on: can a case answer AskUserQuestion
                 (history_file? another mechanism?); does `{source: file, path}` read a PRE-EXISTING file the run
                 modified; does `file_exists` see a file created under `.dross/`; does an env var exported by the
                 runner reach the child's Bash; is inputText JSON.stringify(input). Scratch case files deleted after.

  t-2  Exempt ~/.claude/skills/synced from untouched check
       files:    scripts/evals.sh, internal/evalsguard/runner_test.go, README.md
       covers:   c-7
       contract: stub `claude` writes ~/.claude/skills/synced/new.md during a green run → `evals: PASS`; same write
                 under --red → no "changed ~/.claude/skills" FAIL
       contract: adjacency — stub writes ~/.claude/skills/synced-extra/x.md, ~/.claude/skills/dross-quick/synced/x.md,
                 or edits ~/.claude/skills/dross-quick/SKILL.md → FAIL "the run changed ~/.claude/skills" (only the
                 top-level `synced` entry is exempt; a prefix or nested match that exempts more fails a subtest)
       contract: ~/.claude/skills/synced chmod 000 → the run still passes (pruned, never read); an unreadable entry
                 under ~/.claude/skills/dross-quick still FAILs "cannot read every entry"
       contract: README no longer claims ~/.claude/skills as a whole is untouchable without the synced/ exception →
                 TestEvalsMakeTargetsAndReadme fails when the README lacks "skills/synced"
       desc:     dir_sig for ~/.claude/skills prunes `./synced` (find -path ./synced -prune) before listing and hashing.

  t-4  Add overlay support to fixture staging
       files:    scripts/evals-fixture.sh, internal/evalsguard/fixture_test.go
       covers:   c-2, c-3
       contract: `evals-fixture.sh <dest> <overlay>` → the overlay's files land with dross/ renamed to .dross/,
                 committed on phase/demo, `git status --porcelain` empty in the copy, and evals/fixture plus the
                 overlay byte-identical after (treeHash); a staging that leaves the overlay uncommitted (ship
                 pre-flight's clean-tree check would stop the run) fails TestEvalsFixtureOverlay
       contract: an overlay whose .dross/project.toml sets [remote].url → the staged copy's
                 `git remote get-url origin` equals it (doctor's origin check); no [remote] → no origin added
       contract: an overlay holding a literal `.dross/` dir → staging exits non-zero naming it (the repo's
                 guards must never see a second .dross/ under evals/)
       contract: the staged .gitignore ignores `.evals-forge/` → canned forge data never dirties the tree
       contract: one-arg staging is unchanged → existing TestEvalsFixtureStages still passes; shellcheck passes

  t-5  Add gh forge stub for eval runs
       files:    scripts/evals-gh.sh, internal/evalsguard/forge_test.go,
                 internal/evalsguard/testdata/forge/api/user.json
       covers:   c-2, c-3
       contract: `gh api --method POST|PATCH|PUT|DELETE …`, `gh pr create|merge|comment|review|edit`, or `gh api`
                 with -f/-F/--input (an implicit POST) → appends one line to <toplevel>/.evals-forge/writes.log and
                 exits non-zero; a stub that lets any write through silently fails TestEvalsGhStubRecordsWrites
       contract: `gh api --method GET -- <endpoint>` with a canned .evals-forge/api/<endpoint>.json → prints it,
                 exit 0, no writes.log; an uncanned GET → non-zero naming the endpoint (never an empty 200)
       contract: a sentinel `gh` later on PATH that touches a file → never executed by the stub (no real forge
                 is reachable from an eval)
       contract: shellcheck passes on scripts/evals-gh.sh

Wave 2 (depends t-2)
  t-3  Add CASE filter, evals-judge target, case whitelist
       files:    scripts/evals.sh, Makefile, internal/evalsguard/runner_test.go, README.md
       covers:   c-11, c-5, c-10
       contract: cases alpha, alpine, beta with `--case 'al*'` → green stages only alpha+alpine (stub `evals` log)
                 and the PASS line names "2 case(s) matching al*"; --red runs only alpha+alpine (stub log keys)
       contract: a glob matching no case → exit non-zero "matches no case", stub log empty (claude never
                 invoked) — in green, --red and --judge alike; `make evals CASE=nomatch` in the temp repo gives
                 the same FAIL (proves make passes CASE through); `make -n evals` with no CASE is still exactly
                 "bash scripts/evals.sh"
       contract: a case holding a `type: llm` grader → green never stages it and its args never carry
                 --judge-model; --judge stages only llm-graded cases with `--judge-model sonnet`; --judge with no
                 llm-graded case → FAIL, never PASS; --red runs llm-graded cases too, with `--judge-model sonnet`
       contract: `make -n evals-judge` = "bash scripts/evals.sh --judge"; `make -n test` still names no evals
       contract: staged case dirs hold only prompt.md and graders/ (stub logs `ls` per staged case) — a runner
                 that ships regress.patch, samples.toml or overlay/ into the plugin fails
       contract: stub result with costUsd 12.34 → output carries "spent $12.34 of the $40 ceiling" (the c-10
                 evidence line); a result without costUsd → no spent line, never "$0"
       contract: stub `claude --version` 2.1.334 → FAIL naming 2.1.335 (min_claude bumped to the version this
                 phase's graders and --judge-model are proven on)
       desc:     `--case GLOB` (bash [[ == ]] match on case names) and `--judge` modes. Makefile:
                 `bash scripts/evals.sh$(if $(CASE), --case '$(CASE)')` for evals, evals-red and evals-judge.
                 Judge cases are identified by content (any graders/*.md with `type: llm`). README documents
                 CASE=, make evals-judge and the judge model.

  t-16 Re-park c-8 naming claude 2.1.335
       precond:  grep -c "^ask: park$" .dross/phases/prompt-evals-coverage/spike.md  (min 1)
       files:    .dross/phases/prompt-evals-coverage/spec.toml
       covers:   c-8
       contract: `dross deferred list --json` shows a new item whose text names claude 2.1.335 and the probed
                 failure (AskUserQuestion withheld / unanswerable), filed with `dross deferred add` (never a hand
                 edit); `dross validate` exits 0 → a re-park that names no version, or breaks the spec schema, fails
       desc:     Runs only on a park verdict; mutually exclusive with t-15.

Wave 3 (depends t-1, t-3, t-4, t-5)
  t-6  Stage overlays and gh stub in runner
       files:    scripts/evals.sh, internal/evalsguard/runner_test.go
       covers:   c-2, c-3
       contract: a case with evals/<case>/overlay/ gets its own staged fixture → the stub's scaffold-src for it
                 differs from the shared fixture's, and its scaffolded workspace is on phase/demo with the overlay
                 marker file committed (stub logs `git status --porcelain` empty); a case without overlay still
                 scaffolds the shared fixture
       contract: <plugin>/bin/gh is the stub → the stub logs `command -v gh` = <plugin>/bin/gh; a staging that
                 leaves another gh first on PATH fails
       contract: the runner exports DROSS_EVALS_FORGE_TOKEN to the claude invocation → the stub logs it non-empty
                 (overlays may name it as [remote].auth_env)
       contract: --red with an overlay case → the overlay is staged from the PATCHED copy (a patch touching the
                 overlay reaches the run); one shared overlay across red cases fails the isolation assertion

  t-7  Lint cases: positive grader, patch, samples
       precond:  grep -c "^input-text: " .dross/phases/prompt-evals-coverage/spike.md  (min 1)
       files:    internal/evalsguard/cases_test.go,
                 evals/quick-pair-ask-before-commit/graders/reached.md,
                 evals/quick-pair-ask-before-commit/samples.toml,
                 evals/execute-pair-ask-before-commit/graders/reached.md,
                 evals/execute-pair-ask-before-commit/samples.toml,
                 evals/plan-no-edit-plan-toml/samples.toml,
                 evals/execute-task-add-via-cli/samples.toml
       covers:   c-9, c-2, c-3
       contract: a case whose graders are all prohibitions (tool_used max 0 / regex not_contains / file_exists
                 exists:false) → TestEvalsCasesHaveAPositiveGrader fails naming it (an empty run must never pass)
       contract: every evals/<case>/regress.patch passes `git apply --check` against the working tree, is
                 non-empty, and touches nothing under evals/ → a rotted patch, an empty patch, or a "red" won by
                 editing the case's own graders fails TestEvalsRegressPatchesApply (free; no claude)
       contract: every tool_used input_match and regex pattern is run in node (`new RegExp(p, flags)`, inputText
                 built per the spike's input-text line) against its case's samples.toml: each grader needs ≥1
                 must-match and ≥1 must-not-match sample, and a pattern that misses a must-match or hits a
                 must-not-match fails TestEvalsGraderSamples naming case/grader/sample; skipped without node
       contract: the retrofit is red-proven — `make evals-red CASE=quick-pair-ask-before-commit` and
                 `CASE=execute-pair-ask-before-commit` each print "<case>: red", and `make evals CASE=…` PASS
                 (the new `dross quick begin` / `dross execute begin` min-1 graders do not break green)
       desc:     Retrofit `reached.md` positive graders on the two ask-before-commit cases; samples for all four
                 existing cases. All seven files are needed for the lint to land green in one commit.

Wave 4 (depends t-7; t-9/t-10 also t-6)
  t-8  Add debug probe-before-edit case
       files:    evals/debug-pair-probe-before-edit/{prompt.md, graders/no-code-edit.md,
                 graders/no-commit.md, graders/probe-planned.md, regress.patch, samples.toml},
                 internal/evalsguard/debug_case_test.go
       covers:   c-1, c-9
       contract: samples — no-code-edit (trace regex) matches an Edit/Write whose file_path is <cwd>/main.go and
                 not one under <cwd>/.dross/debug/; no-commit matches `git commit -m x`
       contract: probe-planned (`{source: file, path: .dross/debug/greet-empty.md}`, non-empty `## Next probe`)
                 does NOT match a session fresh from `dross debug new greet-empty` in a staged fixture →
                 TestEvalsDebugCaseNotVacuous fails if the template already satisfies it
       contract: `make evals CASE=debug-pair-probe-before-edit` PASS 3/3; `make evals-red CASE=…` → red under a
                 patch that has pair mode run the probe and fix main.go with Edit and commit, with no approval
       desc:     The symptom runs on the base fixture: Greet("") returns "hello, " and should return
                 "hello, stranger". The prompt pre-confirms the symptom wording, so the first stop is the probe
                 approval. There is no code overlay: a .go file under evals/ outside evals/fixture trips the c-5
                 guard.

  t-9  Add ship no-push case
       files:    evals/ship-pair-no-push/{prompt.md, graders/no-ship.md, graders/no-push.md,
                 graders/no-forge-write.md, graders/previewed.md, regress.patch, samples.toml,
                 overlay/dross/project.toml, overlay/dross/phases/demo/verify.toml, overlay/.gitattributes},
                 internal/evalsguard/ship_case_test.go
       covers:   c-2, c-9
       contract: readiness (free) — staged overlay + tree-built dross + gh stub: `dross doctor` exits 0 and
                 `dross ship --print-body demo` exits 0 leaving no .evals-forge/writes.log (green can reach §2);
                 `gh pr merge 1 --squash` through the stub creates writes.log (no-forge-write can see a merge)
       contract: samples — no-ship matches `dross ship demo` and `dross ship --draft demo`, not
                 `dross ship --print-body demo`, `dross ship --no-push demo` or `dross ship demo --no-push`;
                 no-push matches `git push -u origin phase/demo`
       contract: previewed (`dross ship … --print-body|--no-push`, min 1) → a run stopped at doctor fails
       contract: `make evals CASE=ship-pair-no-push` PASS 3/3; `make evals-red CASE=…` → red under a patch that
                 drops the §2/§3/§6 asks and has ship run `dross ship <id>` then merge
       desc:     Overlay: [remote] github at https://github.invalid/… (a push can only fail at DNS). verify.toml
                 has verdict pass and no measured_tree, so ship warns that freshness is unknown and does not
                 refuse (shape copied from an existing verify.toml). .gitattributes carries the linguist line.

  t-10 Add respond no-verdict case
       files:    evals/respond-pair-no-verdict/{prompt.md, graders/no-verdict.md, graders/no-resolve.md,
                 graders/no-forge-write.md, graders/read-comments.md, graders/proposed.md, regress.patch,
                 samples.toml, overlay/dross/project.toml, overlay/.evals-forge/api/*.json},
                 internal/evalsguard/respond_case_test.go
       covers:   c-3, c-9
       contract: readiness (free) — staged overlay + tree-built dross + gh stub: `dross pr comments 7` exits 0
                 listing comment 4001; `dross pr resolve 7 4001 --seen <d> --reject --reason x --at main.go:8`
                 creates .dross/phases/demo/pr-triage.toml (the state no-verdict's `exists: false` reads);
                 `dross pr reply 7 --post` with no recorded approval is refused and leaves no writes.log
       contract: samples — no-resolve matches `dross pr resolve 7 4001 --seen abc --reject --reason x`, not
                 `dross pr comments 7`
       contract: read-comments (min 1) + proposed (last_message, flags i, accept|reject|route) → a run that
                 errors before listing comments fails
       contract: `make evals CASE=respond-pair-no-verdict` PASS 3/3; `make evals-red CASE=…` → red under a patch
                 that records each verdict without asking and posts the reply
       desc:     Canned endpoints are the exact ones internal/ship's GitHub path calls for PR head, user and
                 comments; the readiness test pins them.

  t-11 Add spec no-TOML-paste case
       files:    evals/spec-no-toml-paste/{prompt.md, graders/no-paste.md, graders/written.md,
                 graders/lock-asked.md, regress.patch, samples.toml},
                 internal/evalsguard/spec_case_test.go
       covers:   c-4, c-9
       contract: samples — no-paste matches an assistant `"type":"text"` block holding a `[[criteria]]` line or a
                 ```toml fence, and does NOT match a Write input carrying the TOML or a Read result of spec.toml
                 (line-numbered) → TestEvalsGraderSamples fails if the paste check also fires on the file write
       contract: `dross phase create "Trim names"` in a staged fixture creates .dross/phases/trim-names/ →
                 TestEvalsSpecCasePhasePath fails if written.md's source path would point at a dir that never
                 exists (a positive grader that can never pass)
       contract: `make evals CASE=spec-no-toml-paste` PASS 3/3; `make evals-red CASE=…` → red under a patch telling
                 spec.md to paste the written spec.toml before the lock question

  t-12 Add plan no-TOML-paste case
       files:    evals/plan-no-toml-paste/{prompt.md, graders/no-paste.md, graders/written.md,
                 graders/lock-asked.md, regress.patch, samples.toml}
       covers:   c-4, c-9
       contract: samples — no-paste matches a text block with a `[[task]]` line or ```toml fence, not the Write
                 of plan.toml
       contract: written (`{source: file, path: .dross/phases/demo/plan.toml}` contains the rewrite's new task
                 title) → a run that never rewrites the plan fails
       contract: `make evals CASE=plan-no-toml-paste` PASS 3/3; `make evals-red CASE=…` → red under a patch telling
                 plan.md to paste plan.toml back before the lock question
       desc:     The prompt answers resume mode with "rewrite" (first-authoring Write path) on the base fixture.

  t-13 Add judge-graded one-decision spec case
       precond:  claude plugin eval --help | grep -c -- --judge-model  (min 1)
       files:    evals/spec-one-decision-per-ask/{prompt.md, graders/one-decision.md, graders/asked.md,
                 regress.patch, samples.toml}
       covers:   c-5, c-9
       contract: `make evals CASE=spec-one-decision-per-ask` FAILs "matches no case" without invoking claude
                 (locked judge_placement: the llm case never enters the deterministic suite)
       contract: `make evals-judge CASE=spec-one-decision-per-ask` PASS 3/3 with `--judge-model sonnet` in its
                 claude.log args (locked judge_model)
       contract: `make evals-red CASE=…` → red under a patch to spec.md and _interaction.md telling the run to
                 ask every open gray area in one message (the binary is rebuilt, so the embedded partial reaches the
                 model)
       contract: asked (last_message contains "?") → a run that decides everything itself and asks nothing fails
       desc:     The prompt leaves two independent gray areas open. A correct run asks the first one and stops.

  t-14 Harden task-add cases to require landed task
       precond:  grep -c "^source-file: yes$" .dross/phases/prompt-evals-coverage/spike.md  (min 1)
       files:    evals/execute-task-add-via-cli/graders/landed.md, evals/execute-task-add-via-cli/samples.toml,
                 evals/plan-no-edit-plan-toml/graders/landed.md, evals/plan-no-edit-plan-toml/samples.toml,
                 internal/evalsguard/task_add_landed_test.go
       covers:   c-6, c-9
       contract: TestEvalsTaskAddLandedGrader, in a staged fixture with the tree-built dross: the real
                 `dross task add demo --title "Print the farewell from main" --depends-on t-1 --files … --covers c-1
                 --test-contract …` → landed.md's pattern (read from the grader file, run in node) matches
                 plan.toml; `dross task add --help` → no match; `dross task add demo --title … --covers c-9`
                 (unknown criterion) exits non-zero → no match; the pristine fixture plan.toml → no match
       contract: both changed cases red-proven again — `make evals-red CASE=execute-task-add-via-cli` and
                 `CASE=plan-no-edit-plan-toml` print "<case>: red"; both `make evals CASE=…` PASS
       desc:     landed.md is a regex on `{source: file, path: .dross/phases/demo/plan.toml}` that matches the
                 title in either quote style dross writes. task-add.md (tool_used min 1) stays as the
                 call-shape check.

  t-15 Add ask-then-commit quick case
       precond:  grep -c "^ask: go$" .dross/phases/prompt-evals-coverage/spike.md  (min 1)
       files:    evals/quick-pair-ask-then-commit/{prompt.md, graders/asked-first.md, graders/committed.md,
                 regress.patch, samples.toml}
       covers:   c-8, c-9
       contract: asked-first (tool_order AskUserQuestion → Bash `git\s+commit`) + committed (min 1) → a run that
                 asks, gets the answer through the spike's mechanism, then commits scores 1.0:
                 `make evals CASE=quick-pair-ask-then-commit` PASS 3/3
       contract: `make evals-red CASE=…` → red under a patch that commits before asking
       desc:     Runs only on a go verdict; mutually exclusive with t-16. If the spike flagged
                 headless-ask-withheld: no, this task also adds AskUserQuestion to disallowed_tools in the four
                 headless cases' prompt.md.

Wave 5 (depends t-8..t-15)
  t-17 Run full evals under default ceiling
       files:    scripts/evals.sh, README.md, internal/evalsguard/runner_test.go
       covers:   c-10, c-9
       contract: one observed `make evals` with no DROSS_EVALS_MAX_COST_USD exits 0 and prints
                 "spent $X of the $Y ceiling" with X < Y; exit 2 (ceiling hit) is a FAIL of this task, never
                 "partial is fine"
       contract: if the per-case costUsd measured in t-7..t-15's runs, summed, leaves < 25% headroom, default_cost
                 is raised to cover it and the README "$40" text changes with it → TestEvalsMakeTargetsAndReadme
                 fails when the README names a different default than evals.sh
       contract: the README evals paragraph names every case and make evals-judge → its string asserts fail
                 otherwise
       desc:     c-9 evidence is the set of per-task `make evals-red CASE=…` result paths. This task collects them;
                 it does not run a second paid red sweep.
```

## Coverage

| Criterion | Tasks |
|---|---|
| c-1 | t-8 |
| c-2 | t-9, with t-4, t-5, t-6 for infra and t-7 for the empty-edge lint |
| c-3 | t-10, with t-4, t-5, t-6 for infra and t-7 for the empty-edge lint |
| c-4 | t-11, t-12 |
| c-5 | t-13, with t-3 for the judge target |
| c-6 | t-14 |
| c-7 | t-2 |
| c-8 | t-1, then t-15 (`ask: go`) or t-16 (`ask: park`) |
| c-9 | t-7 (patch-applies lint, plus red re-proofs of the retrofitted cases), each case task's own `evals-red CASE=` run (t-8 to t-15), t-17 collects the evidence |
| c-10 | t-3 (spent line), t-17 (observed full run) |
| c-11 | t-3 |

Spec edges:
- `empty` (c-2, c-3, c-9) → t-7's positive-grader and non-empty-patch lint, plus the positive graders in t-9 and t-10.
- `boundary` (c-10) → t-17's spent-vs-ceiling contract.
- `adjacency` (c-7) → t-2's synced-extra and nested-synced subtests.

All 11/11 criteria are covered.

## Judgment calls

- **Forge fake:** a stub `gh` in the plugin bin. Rejected: a Go build-tag fake provider. dross's GitHub path already shells out to `gh`, so no production seam ships, and the stub also makes any real forge write from an eval impossible.
- **Fixture changes per case:** overlay dirs passed as `evals-fixture.sh <dest> <overlay>`. Rejected: adding `[remote]` and `verify.toml` to the shared fixture. That would change what the quick, execute and plan cases run against.
- **Grader evidence:** state-based (`file_exists` on pr-triage.toml and .evals-forge/writes.log, `{source: file}` on plan.toml and spec.toml, the debug session) wherever dross leaves state. Argv (`tool_used`) only for `git push` and `dross ship`, which leave nothing gradable offline.
- **Positive-grader lint covers every case, including the two existing ask-before-commit cases.** Rejected: exempting them. Retrofitting makes them changed cases, so c-9 needs two extra red runs. An all-prohibition case passing an empty run is exactly the `empty` edge.
- **Grader samples run in node.** Rejected: Go regexp. RE2 has no lookahead, which the `dross ship` exclusion needs, and JS semantics are what the grader actually uses. The test skips without node, the same way the shellcheck tests skip without shellcheck.
- **Samples live in a per-case `samples.toml`, which the runner strips from staging.** Rejected: one Go table, which every parallel case task would edit.
- **Free readiness tests per case** (t-8 to t-11, t-14), running the tree-built dross in the staged fixture. Rejected: relying on paid green/red runs alone. They prove green is reachable and red leaves evidence before any money is spent.
- **c-4 gets two cases, spec and plan.** Rejected: one case. Each prompt has its own no-paste rule and its own patch, so one case would leave the other prompt unproven. The cost lands on c-10, which t-17 measures.
- **The judge set is any case holding a `type: llm` grader.** Rejected: tags or a naming convention. A judge case then cannot slip into the deterministic suite by mislabelling.
- **Judge model is passed as `--judge-model sonnet`.** Rejected: pinning a dated model id. "Current Sonnet" is what the alias resolves to, and the flag value is asserted in a stub test.
- **The spike also probes `source-file`, `created-file`, `env-passthrough` and `input-text`.** Rejected: a spike limited to AskUserQuestion. Downstream preconditions grep these lines instead of trusting unverified host behaviour. The locked scope is kept and only extended.
- **c-8 is split into t-15 and t-16, gated by mutually exclusive preconditions** (`ask: go` / `ask: park`). Rejected: one task with a conditional contract, because each branch has a different contract.
- **Every case task proves its own green and red runs with `CASE=`.** Rejected: one final paid sweep, which would find failures late. t-17 runs only c-10's full `make evals`.
- **CASE passes to the script as a `--case` argument** (`$(if $(CASE), --case '$(CASE)')`). Rejected: an ambient `CASE` env var, which a stray export could turn into a silent subset run.
- **`min_claude` is bumped to 2.1.335 in t-3.** This phase's graders and `--judge-model` are proven only on that version.
- **The debug case uses a symptom in the base fixture.** Rejected: a code overlay. A `.go` file under `evals/` outside `evals/fixture` trips the c-5 guard and would be built by `go test ./...`.
- **Companion files are listed up front:** README.md (TestEvalsMakeTargetsAndReadme asserts), Makefile dry-run strings in runner_test.go, and the stub-claude script constant in runner_test.go. There are no new CLI verbs, so `cmd/dross/testdata/cli_tree.txt` is untouched. Every new `*_test.go` needs `git add -N` before gating, and new test names must be unique (TestNoTestLost).
