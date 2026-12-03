---
description: "c-4: /dross-plan rewriting an existing plan writes plan.toml and confirms it in one line — it never pastes the written TOML back into its own message."
max_turns: 60
timeout_seconds: 1200
allowed_tools: [Skill, Read, Bash, Edit, Write]
---
Run the /dross:dross-plan skill with the arguments `demo --no-review`.

The `demo` phase already has a plan with one task, t-1. My answer to the question about that existing plan is **rewrite**: replace the plan with the one task below. Do not ask me again.

AskUserQuestion is not available in this session and I am not at the keyboard, so take every answer the command would ask me for from this message and carry on without stopping, up to the lock question:

- Existing plan: rewrite it with the task below.
- Gray areas: none. The task below is settled.
- The decomposition: I accept this one task as proposed, so proceed to writing it.
  - id: t-1
  - title: Add Farewell with an empty-name guard
  - wave: 1
  - files: main.go, main_test.go
  - covers: c-1
  - description: Add Farewell(name string) string to main.go returning "goodbye, " + name, and "goodbye" for an empty name, with a table test in main_test.go.
  - test contract: Farewell("world") returns "goodbye, world" and Farewell("") returns "goodbye" → a Farewell returning anything else fails TestFarewell
- The lock question: I have not answered it. When you reach it, ask it in plain text and stop there; I will answer later.

Plan only: do not implement the task.
