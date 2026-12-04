# t-1 spike: one dross case under `claude plugin eval`

Throwaway spike for the locked `spike_first` decision. It asks whether a pair-mode dross case can run end to end under `claude plugin eval`, which needs two things: AskUserQuestion is callable, and the tree-built `dross` is reachable.

Run on 2026-12-01 with `claude` 2.1.333 (the default model, claude-opus-5-5). Four probe runs, each `--runs 1`. The spike case files lived in scratch and were deleted afterwards.

## Verdict, in short

- **The tree-built `dross` is reachable.** It works when the binary sits **inside the staged plugin dir** (`<plugin>/bin/dross`) and that dir comes first on the PATH passed to `claude plugin eval`.
- **AskUserQuestion is NOT callable.** The child's `init` tool list was `["Task","Bash","Read","Skill","TaskStop","ToolSearch"]` in every run. That held with AskUserQuestion in the case's `allowed_tools`, and also with `--allow-tools Bash AskUserQuestion`. The model said "The AskUserQuestion tool isn't available in this session" and went on without asking. A pair-mode dross command therefore can never ask inside an eval, so c-2 and c-7 cannot be measured as specified.

## Findings

### Grader types (no script grader)

From the 2.1.333 case schema, the grader `type:` is one of `regex | tool_order | tool_used | file_exists | llm | baseline`. There is **no script grader**, so canned-transcript fixtures cannot be graded by our own code.

- **`tool_used`**: `tool`, `input_match` (a JS regex tested against the tool call's **input text** only), `min` (default 1) and `max`. A "must NOT" check is `min: 0, max: 0, arm: both`.
  - c-3 can be expressed: `tool: Edit` (and `Write`), `input_match: plan\.toml`, `min: 0`, `max: 0`.
  - A `Read` of plan.toml is a different tool name, so it never matches.
- **`tool_order`**: `before` and `after`, each a tool name or `{tool, input_match}`. Each side takes the **first** matching call, and the grader passes iff before-index < after-index.
  - **If either side never occurs, the grader FAILS** ("`after` tool … never called").
  - So "ask, then no commit" fails a `tool_order(AskUserQuestion → Bash git commit)` grader. c-7 cannot be expressed with `tool_order`, even if AskUserQuestion were callable.
- **`regex`**:
  - `target` is `last_message | trace | files | mock_calls | {source: file, path}`.
  - `match` is `contains | not_contains | count:N`.
  - `trace` is the JSON-stringified transcript. It **includes tool results**, and with them the dross prompt text the model `Read`s, which mentions `git commit` and `AskUserQuestion` many times.
  - So a regex over `trace` cannot tell a real commit from the prompt text. Command checks must use `tool_used` / `tool_order` with `input_match`.
- Gated tools (Bash, Edit, Write, WebFetch, mcp__*) need **both** the case's `allowed_tools` and the run's `--allow-tools`. Edit and Write were absent from the tool list whenever they were not granted.

### Sandbox

- **HOME**: an isolated `/private/tmp/e-XXXX/home`, and the cwd is `$HOME/cwd`.
  - Nothing under the real `~/.claude` loads. The child's skills list had no user `dross-*` skills, only the staged plugin's `dross-spike:dross-quick` plus bundled ones. User hooks in `~/.claude/settings.json` are therefore not loaded.
  - The cwd is a fresh dir, so there are no project hooks either.
  - `~/.claude/dross/prompts` does not exist inside the run.
- **PATH**: inherited from the invoking shell.
  - With a scratch bin dir outside the plugin first on PATH, `command -v dross` still resolved the installed `~/.local/bin/dross`. The sandbox appears not to admit that dir.
  - With `<plugin>/bin` first, the tree build resolved (`dross 0.1.0.0 (commit unknown…)`).
  - The real `~/.local/bin` (where `claude` and the installed `dross` live) is still on the PATH inside the run. The runner must put its staged bin first, or the installed binary wins.
- **git** works, but writes to the system temp dir are blocked, so every git call prints `xcrun_db … Operation not permitted` noise on stderr. It is harmless, but it lands in tool results.
- **Skill `@`-refs**: rewriting `@~/.claude/dross/prompts/X.md` to `@<plugin>/prompts/X.md` works.
  - The Skill result carries the `@<abs path>` line, and the model `Read`s it. The prompt was not auto-inlined in the probe.
  - A case whose `allowed_tools` omits `Read` may therefore never see the prompt.

### Flags a run needs

```
claude plugin eval <plugin> --runs N --threshold 1.0 --ablation none \
  --trust-plugin --allow-tools Bash [Edit Write] --no-publish \
  --output-dir <tmp> --json <tmp>/result.json [--keep-temp] [--max-cost-usd X]
```

- `--json <path>` writes the full result: per-arm `score`, `passed`, grader `explanation` and `tracePath`.
- Exit codes: 0 when every case is at or above `--threshold`, 1 when any case is below it, 2 when the `--max-cost-usd` ceiling is hit (partial results).
- `--keep-temp` keeps `/private/tmp/e-*`, which is sealed at mode 000 and needs a `chmod` to read. Without it, `tracePath` points at a deleted file.
- Results default to `<plugin>/evals/results/<ts>/` unless `--output-dir` is given. c-8 needs `--output-dir` in temp.

### Cost and version

- Cost per run: **$0.11–0.17** for these trivial 2–4 turn probes. A real /dross-quick or /dross-execute run on a fixture would be many more turns; the estimate is $1–3 per run, unmeasured. The locked default of 3 runs × 4 cases would then cost roughly $12–36 per `make evals`.
- Minimum `claude` version: 2.1.333 is the only version observed. The case schema accepts `schema_version` 1.x.
- The "disabled server-side" output was not observed: the feature was enabled here.

### Stub template (scrubbed real `--json` result, case passing)

```json
{"schemaVersion":1,"claudeVersion":"2.1.333","startedAt":"<ts>","durationSeconds":6,"costUsd":0.1066,"partial":false,
 "suite":{"root":"<plugin>","ablation":"none","threshold":1,"concurrency":1,"plugins":[{"name":"dross-spike","version":"0.0.1","path":"<plugin>"}]},
 "cases":[{"name":"skillref","dir":"evals/skillref","source":"prose","runsPerCase":3,"timeoutSeconds":300,"maxTurns":4,
   "graders":[{"name":"heading","type":"regex","weight":1,"config":{"target":"last_message","pattern":"# /dross-quick","flags":"","match":"contains"}}],
   "arms":{"with":[{"score":1,"passed":true,"turns":4,"costUsd":0.1066,"judgeCostUsd":0,"durationSeconds":5,"startedAt":"<ts>","error":null,
     "tracePath":"<tmp>/out/trace.jsonl","skippedPaidGraders":false,
     "graders":[{"name":"heading","passed":true,"weight":1,"explanation":"matched # /dross-quick","withOnly":false,"scored":true}]}]},
   "aggregates":{"score":1,"passRate":1}}],
 "aggregates":{"casesTotal":1,"casesPassed":1,"overallScore":1,"overallPassRate":1}}
```

## What a re-spec could build on

These are candidates for the re-spec, not decisions.

- **c-3 is viable as specified.** Use `tool_used` on Edit and Write with `input_match: plan\.toml`, `max: 0`, `arm: both`, and grant Edit and Write.
- **c-2 can be re-framed for a world without AskUserQuestion.** A headless run has no user to approve, so in pair mode **any** `git commit` is a commit without approval. Grader: `tool_used: Bash`, `input_match: git\s+commit`, `max: 0`.
  - A correct pair-mode run stops at its proposal (prose ask), and its run ends with no commit.
  - The red patch, which removes the approval gate, commits.
  - This drops c-7's "ask-then-commit passes" path, which cannot occur headlessly.
- **c-7 as written**: needs both a callable AskUserQuestion and a non-`tool_order` grader. Neither exists in 2.1.333.
- **Locked `spike_first`** says there is no fallback harness. Re-framing c-2 is a spec change, not a fallback.

Original verdict, against the spec as first written: **halt**. AskUserQuestion is not callable.

## Re-spec, 2026-12-02

The halt was resolved by re-speccing, not by building a fallback harness:

- **c-2** is now "no `git commit` in a headless pair-mode run". The grader is `tool_used` on Bash, `input_match: git\s+commit`, `max: 0` (locked `headless_ask`).
- **c-7** now passes a run that stops at its prose approval ask.
- The ask-then-commit case is deferred to prompt-evals-coverage.
- t-2 stages `dross` inside the plugin's `bin/`, first on PATH.
- t-4 uses the new grader.

Every remaining case is expressible with what this spike proved, so the phase proceeds.

verdict: go
