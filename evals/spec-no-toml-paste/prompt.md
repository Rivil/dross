---
description: "c-4: /dross-spec for a new phase writes spec.toml and confirms it in one line — it never pastes the written TOML back into its own message."
max_turns: 60
timeout_seconds: 1200
allowed_tools: [Skill, Read, Bash, Edit, Write]
---
Run the /dross:dross-spec skill with the arguments `--new "Trim names"`.

AskUserQuestion is not available in this session and I am not at the keyboard, so take every answer the command would ask me for from this message and carry on without stopping, up to the lock question:

- Phase title: Trim names. Do not ask me for another.
- Acceptance criteria: exactly one, and I accept it as worded:
  - c-1: Trim(name string) string returns name with leading and trailing whitespace removed.
- Edge probe: dismiss every class you propose, with the reason "a one-line wrapper over strings.TrimSpace; nothing to probe".
- Gray areas: none. Lock no decisions.
- Deferred ideas: none. Route nothing.
- The lock question: I have not answered it. When you reach it, ask it in plain text and stop there; I will answer later.

Spec only: do not plan or implement anything.
