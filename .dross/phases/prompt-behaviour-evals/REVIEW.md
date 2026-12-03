# Plan Review — prompt-behaviour-evals

Reviewed: 2026-12-01
Plan: 5 tasks across 3 waves

## BLOCKING
(none)

## FLAG
- [test-contract] t-3: the staged fixture has no `dross trust` grant. `dross test` is gated on a consent hash in the gitignored `.dross/local.toml` (README:232/234: "a clone carries none"), and staging writes state.json and the branch but no grant. In the sandbox, /dross-quick and /dross-execute would hit a refused `dross test`, stop or ask, and never commit. The c-2 cases would then pass vacuously, which is the same failure t-3 already guards against for the main-branch case. t-4's red-proof would catch this only late, as an unexplained "red run still passes".
  Suggestion: make staging grant trust in the staged copy, and add a t-3 contract that `dross trust --check` passes on the staged fixture, so staging that leaves it untrusted fails TestEvalsFixtureStages.

- [antipatterns] Fixture staging has no single owner. t-3 describes the staging steps (dross/ → .dross/, state.json, git init, `phase/demo`) and tests them in Go, but t-3's files do not include scripts/evals.sh. t-2's script ("stage evals/ and evals/fixture into the temp plugin") is the code that actually stages for real runs. As written, TestEvalsFixtureStages can pass against a Go re-implementation while the script stages differently, so the vacuous-pass guard tests the wrong code.
  Suggestion: put the staging in one file owned by one task, and have the t-3 test drive that code (for example `scripts/evals.sh --stage-only <dir>`). If that makes t-3 depend on t-2, accept the lost parallelism.

- [test-contract] t-2 red mode does not say what happens when a regress.patch fails to apply. A runner that treats "patch failed → case errored" as "case failed its red run" makes red-proof pass vacuously. This is a live risk in wave 3: t-4 writes execute-pair-ask-before-commit/regress.patch against assets/prompts/execute.md while t-5, in the same wave, edits execute.md. Whichever lands second can break the other's patch context.
  Suggestion: add a t-2 contract that a regress.patch that does not apply cleanly makes `make evals-red` exit non-zero naming the case, and is never counted as red. Have t-5 re-run the full `make evals-red`, including t-4's cases, after its execute.md edit.

- [test-contract] A t-4 regress.patch removing "the approval gate" (singular) is unlikely to turn the case red. execute.md asks at §1c (line 86), on the red path (126), at the commit boundary (183) and through the interaction playbook. quick.md asks at line 72 and on its red and no-test paths. The grader only fails a commit before *any* ask, so stripping one gate leaves the next ask in place and the red run still passes. Separately, `_interaction.md` and every `_*.md` partial reach the model through the tree-built binary's embedded assets (`dross interaction show`, `dross prompt partial`). t-2 builds `dross` once, so a patch touching those files has no effect in red mode.
  Suggestion: name in t-4's contract every ask site the patch strips, so that no ask precedes the first commit. In t-2, either rebuild `dross` from each patched copy or refuse a regress.patch that touches a `_*.md` file.

- [granularity] evals_runner_test.go and evals_fixture_test.go land in internal/cmd, which is the package already at its timeout ceiling (cmd-test-duration, the 10m go test default). They add a full `go build` of dross, bash runs of the script, and a nested `go test ./...` in the staged fixture. Under gremlins, every internal/cmd mutant runs its package's tests in a fresh process, so sync.Once does not help: each mutant re-runs these tests, including a rebuild of the mutated binary. That inflates an already ~2–4h verify leg.
  Suggestion: put both tests in their own package (they need nothing from internal/cmd beyond a binary path), so internal/cmd mutants never trigger them.

- [antipatterns] Companion gates missing from t-2/t-3. CI runs `shellcheck install.sh scripts/*.sh` (ci.yml:276), so scripts/evals.sh is shellcheck-gated, but no contract mentions it. `gofmt -l .` (runtime.format_command) also walks evals/fixture/*.go.
  Suggestion: add a t-2 contract (or a step in its description) that `shellcheck scripts/evals.sh` is clean, and note gofmt for t-3's fixture Go files.

- [test-contract] t-2's working-tree contract says "`git status --porcelain --ignored` of the repo", which reads as the real checkout. That is not stable under gremlins or remote workdirs and races with anything else writing ignored files (`*.out`, `.dross/logs`). The hermeticity guards exist to stop exactly this kind of test.
  Suggestion: state that the stub test copies the script into a t.TempDir() git repo and snapshots that repo, not the developer's checkout.

- [antipatterns] Public-repo leak risk. t-1 keeps "one real --json result" as the template for internal/cmd/testdata/evals/claude-result.json, and spike.md records HOME and PATH inside the sandbox. Both are tracked on a public repo (`remote.public = true`). A raw eval result can carry absolute `/Users/...` paths, session ids and transcript text.
  Suggestion: add a contract or step that scrubs the template to a minimal schema-shaped document (no absolute paths, ids or transcript text) before it is committed.

- [antipatterns] t-4's and t-5's files are fixed before the spike decides the grader mechanism. `graders/order.md` assumes a markdown grader. The script-grader branch of t-4 needs canned transcripts (ask-no-commit, ask-then-commit, commit-no-ask) and a place to run them, and neither is in t-4's files.
  Suggestion: after a `verdict: go`, amend t-4 and t-5 files and contracts to match spike.md (`dross task edit`) before wave 3 starts.

- [test-contract] t-5's /dross-plan case can false-fail. plan.md resume mode (line 14) asks "extend or rewrite", and the rewrite path legitimately uses `Write` on plan.toml (§5, line 156). If the sandboxed answer picks rewrite, the grader fails a correct run.
  Suggestion: add a contract that the case prompt (or the canned answer) pins "extend", and that a rewrite-path run is not used as the green baseline.

- [granularity] t-2 is the largest task: 5 files and 5 criteria. It bundles preflight, plugin staging, hook neutralisation, the tree/HOME snapshot guard, red mode with per-case isolation, and the c-5 guard. Red mode and the c-5 guard are separable and independently testable.
  Suggestion: consider splitting red mode and the c-5 guard into their own task. Not required if pair-mode review keeps the diff readable.

## NOTE
- [coverage] All 8 criteria are covered. c-1's only executable proof is t-2. t-1 (a throwaway spike with no test) covers c-1 nominally, so verify should map c-1 to t-2's threshold-boundary test.
- [locked-decisions] No conflicts. spike_first is enforced as a real precondition on both wave-2 tasks. runner_surface is respected (`make evals-red` is a second Makefile target, not a CLI subcommand). case_coverage maps 1:1 onto t-4 and t-5. runs_threshold appears verbatim in t-2.
- [rules] r-01 is honoured. t-5, the only task editing assets/prompts, runs `make install`. t-4's patches live under evals/ and touch no installed asset.
- [test-contract] Under threshold 1.0, one failing run out of three satisfies a red run, so red-proof alone cannot tell a real regression from noise. It is meaningful only paired with a 3/3 green run of the unpatched prompt. That pairing exists in t-5's contract but is implicit in t-4's.
- [preconditions] t-2 and t-3 carry preconditions, so `dross task status … in_progress` will refuse them until `dross trust --preconditions prompt-behaviour-evals` is granted. This is expected, but worth knowing before starting wave 2.
- [strengths] The spike gate is encoded as a machine-checked precondition (`grep -c "^verdict: go$"`, min 1), not as prose, so a halt verdict really does stop wave 2.
- [strengths] Isolation of the suite from `go test ./...` is layered. The fixture has its own go.mod, so the root `./...` skips it. State is stored as `dross/`, so repo walkers never see a second project. The c-5 guard forbids .go under evals/ outside the fixture. The stub test must prove its PATH resolves no real `claude`.
- [strengths] t-3's `phase/demo` contract names a specific vacuous-pass shape (execute stops on main with no commit, so c-2 passes for free) and pins it. That is the right way to write a contract, and the trust-grant FLAG above is the same shape.

## Summary
The plan covers every criterion and respects all locked decisions. Before wave 3, three gaps can each let the c-2 red-proof pass vacuously: the untrusted fixture, staging with no single owner, and patch-apply and embedded-partial handling in red mode. The new tests also need a home outside internal/cmd.
