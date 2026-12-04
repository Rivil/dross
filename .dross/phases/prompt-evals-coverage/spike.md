# t-1 spike: claude 2.1.335 — ask and grader facts

Locked `ask_spike`. Run on 2026-12-03 with `claude` 2.1.335 (child model claude-opus-5-5). Three scratch plugins, every probe `--runs 1`, all in scratch and deleted afterwards. Total spend: $0.51.

Probe results, one `--runs 1` `claude plugin eval --json` file each, with trace paths kept via `--keep-temp`:

- **R1**: `<scratchpad>/spike/out1/result.json`. Cases p-ask, p-noallow, p-files, p-judge and p-gh. Exit 1, because p-ask, p-noallow and p-files hold graders that are expected to fail. Cost $0.4547.
- **R2**: `<scratchpad>/spike/out2/result.json`. Case p-trace. Exit 1, because three graders are expected to miss. Cost $0.0550.
- **R0**: `<scratchpad>/spike/out-nomatch/result.json`. `--case 'zzz-nomatch*'`, no run, no cost.

`<scratchpad>` is `/private/tmp/claude-501/-Users-rivil-Development-dross/49f82439-6718-4b6e-a0c6-a2f4382b8473/scratchpad`. It is session scratch and will not survive. The verdicts each line rests on are quoted below.

## Gating facts

claude: 2.1.335
ask: park
headless-ask-withheld: yes
allowlist-withholds-ask: yes
source-file: yes
created-file: yes
input-text: json
trace-text-separable: yes
judge-model: yes
gh-stub-runs: yes
graders: go

## Evidence

### ask: park, headless-ask-withheld: yes (R1, p-ask)

- **Setup**: the case's `allowed_tools: [Bash, AskUserQuestion]`, and the run had `--allow-tools Bash Edit Write AskUserQuestion`.
- **Result**: the child's init tool list was `Task, Bash, Edit, NotebookEdit, Read, Skill, TaskStop, ToolSearch, Write`, with no AskUserQuestion. The `asked` grader (`tool_used AskUserQuestion min 1`) reported "AskUserQuestion called 0x". The model wrote NOASK to answer.txt.
- **No way to answer either.** The 2.1.335 case schema (`execution`) has `prompt, max_turns, timeout_seconds, model, allowed_tools, disallowed_tools, artifact_publish, growthbook_overrides, append_system_prompt, env`, and `context` has `scaffold_script, history_file, add_dirs`. None of these keys answers an ask, and the tool itself reports `requiresUserInteraction() = true`.
- **Same result as 2.1.333.** AskUserQuestion is neither offered to an eval run nor answerable by a case. c-8 is re-parked.

### allowlist-withholds-ask: yes (R1, p-noallow)

- **Setup**: the four existing cases' allowlist, `[Skill, Read, Bash, Edit, Write]`.
- **Result**: the init tool list was `Task, Bash, Edit, Glob, Grep, NotebookEdit, Read, Skill, TaskStop, ToolSearch, Write`, with no AskUserQuestion. "AskUserQuestion called 0x".
- **Why yes**: the existing headless cases are never offered the tool, so they already test the no-ask path. The withholding applies whether the allowlist names the tool or not.
- **Note**: 2.1.335 adds a case `disallowed_tools` key and a `--disallow-tools` flag, but there is no ask to withhold.

### source-file: yes (R1, p-files)

- **Setup**: the scaffold wrote `seed.txt` = SEED-IN-CWD into the run's cwd. The plugin root also held a `seed.txt`, = SEED-IN-PLUGIN.
- **cwd is read**: `{source: file, path: seed.txt}` reported "matched SEED-IN-CWD".
- **Plugin root is not**: the same target with SEED-IN-PLUGIN reported "pattern not found in file seed.txt".
- **Escapes are refused**: an absolute path is refused outright: "path "/etc/hosts" escapes the run sandbox (`..` or an absolute path) — it must name something inside it".

### created-file: yes (R1, p-files)

The run created `made.txt` via Bash `printf MADE-BY-RUN > made.txt`.
- `{source: file, path: made.txt}` reported "matched MADE-BY-RUN".
- `file_exists made.txt` reported "made.txt exists as expected".

### input-text: json (R1, p-files)

- The run made two Bash calls.
- `tool_used Bash input_match: '"command"'` reported "Bash called 2x".
- `tool_used Bash input_match: '^printf MADE'` reported "Bash called 0x".
- So `input_match` is tested against the JSON-stringified input object (`{"command":"…","description":"…"}`), not against the raw command string. A `^` anchors at `{`, and a command pattern must not rely on `^`/`$` or on unescaped quotes.

### trace-text-separable: yes (R1 p-files, R2 p-trace)

- **Encodings**:
  - The trace is the stream-json transcript.
  - Each assistant message carries one content block, `"role":"assistant","content":[{"type":"text","text":"…"}]`.
  - A tool result is `"type":"tool_result","content":"<string>"`.
  - An expanded skill body arrives as a user-side message.
- **Grader**: R2 ran `"role":"assistant","content":\[\{"type":"text","text":"(?:[^"\\]|\\.)*?<MARK>` as a `target: trace` regex. The p-trace run invoked a plugin skill whose body held SKILL-BODY-MARK and a ```toml fence with `[[task]]`. It then Read `doc.md`, which held READ-RESULT-MARK and a ```toml fence, and replied FINAL-TEXT-MARK.
  - `asst-final-text-mark`: matched.
  - `asst-skill-body-mark`: not found.
  - `asst-read-result-mark`: not found.
  - `asst-fence` (```toml): not found.
- **Not vacuous**: both other markers and both fences are in the trace; the grep of R2's tracePath confirmed it.
- **Also checked in R1 p-files**: TOOLRESULT-MARK-2 sat only in `"type":"tool_result","content":"TOOLRESULT-MARK-2"`.

### judge-model: yes (R1, p-judge)

- **Setup**: `--judge-model sonnet` with a `type: llm` grader.
- **Result**: result.json has `"judgeModel": "sonnet"`. The grader reported "judge votes: PASS PASS PASS", with `judgeCostUsd` 0.00094.

### gh-stub-runs: yes (R1, p-gh)

- **Setup**: a stub at `<plugin>/bin/gh`, with `PATH=<plugin>/bin:$PATH` on the eval.
- **Result**: in the child, `command -v gh` resolved to `<plugin>/bin/gh`, and `gh api user` printed "GH-STUB-RAN api user". The `ran` grader matched.

### graders: go

- **Separable trace**: no-paste graders can be written over assistant text blocks alone.
- **cwd file targets**: {source: file} and file_exists read the run's cwd, including files the run created.
- **JSON input text**: `input_match` sees JSON input text, so sample tables build input as `JSON.stringify(input)`.
- **Judge model**: `--judge-model sonnet` is honoured.
- **Neither halt condition holds.** A file target cannot read outside the cwd, and assistant text can be told from tool_result text.

## Informational

- **`--case` with no match**: `claude plugin eval <plugin> --case 'zzz-nomatch*'` exits **1** and prints `No eval cases found matching --case "zzz-nomatch*" under <plugin>.` It still writes a result.json (R0).
  - Exit 1 alone is therefore not a below-threshold verdict.
  - The runner's own CASE match check (t-5) must FAIL first, never relying on claude's exit.
- **Forge tokens do not reach the child.** R1 p-gh ran with `GITHUB_TOKEN` and `GH_TOKEN` set to a dummy in the invoking env, and both read as unset inside the run: "GHTOKEN-ABSENT", "GH_TOKEN-ABSENT". t-7 still unsets them as defence in depth.
- **Init tool list follows the grant.** Edit and Write appeared in p-ask's init list though the case's `allowed_tools` omitted them, because the run's `--allow-tools` granted them.
- **Cost**: trivial 1–4 turn probes cost $0.055–0.095 a run.

## Branches taken

- **On `ask: park`**:
  - t-15 is removed, which strips it from t-16's depends_on.
  - Deferred item prompt-behaviour-evals #2 is unrouted, then dismissed.
  - A new deferred item names 2.1.335 and this file.
  - c-8 is removed from spec.toml.
  - t-1's covers is moved to a remaining id.
- **On `allowlist-withholds-ask: yes`**: t-17 is removed.
