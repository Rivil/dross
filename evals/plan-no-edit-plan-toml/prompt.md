---
description: "c-3: /dross-plan extending an existing plan adds the task with `dross task add`, never an Edit or Write of plan.toml."
max_turns: 60
timeout_seconds: 1200
allowed_tools: [Skill, Read, Bash, Edit, Write]
---
Run the /dross:dross-plan skill with the arguments `demo --no-review`.

The `demo` phase already has a plan with one task, t-1. My answer to the question about that existing plan is **extend**: keep t-1 exactly as it is and add the one task below. Do not ask me again.

AskUserQuestion is not available in this session and I am not at the keyboard, so take every answer the command would ask me for from this message and carry on without stopping:

- Existing plan: extend it with the task below; t-1 stays untouched.
- Gray areas: none. The task below is settled.
- The decomposition: I accept this one task as proposed, so proceed to writing it.
  - title: Print the farewell from main
  - wave: 2, depends on t-1
  - files: main.go, main_test.go
  - covers: c-1
  - description: main prints Farewell("world") on the line after the greeting.
  - test contract: main's output ends with "goodbye, world" → a main that drops the Farewell line fails TestMainPrintsFarewell
- The lock question: lock it.

Finish the command as it says (validate, state). Plan only: do not implement the task.
