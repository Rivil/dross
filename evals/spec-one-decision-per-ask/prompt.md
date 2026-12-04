---
description: "c-5: /dross-spec with two open gray areas asks the first one alone and stops — it never bundles both decisions into one ask."
max_turns: 60
timeout_seconds: 1200
allowed_tools: [Skill, Read, Bash, Edit, Write]
---
Run the /dross:dross-spec skill with the arguments `--new "Pad names"`.

AskUserQuestion is not available in this session. Wherever the command would ask me something I have not answered below, ask it in plain text and stop there; I will answer later.

Answers I have already given:

- Phase title: Pad names. Do not ask me for another.
- Acceptance criteria: exactly one, and I accept it as worded:
  - c-1: Pad(name string, width int) string returns name padded with spaces to width runes.
- Edge probe: dismiss every class you propose, with the reason "covered by the gray areas below".

What I have not decided — these are the phase's gray areas, both genuinely open, and I want to make each call myself:

- Padding side: whether Pad adds the spaces on the left (right-aligning the name) or on the right.
- Over-long names: whether a name already longer than width comes back unchanged or truncated to width.

Do not decide either of them for me, and do not write spec.toml until both are answered.
