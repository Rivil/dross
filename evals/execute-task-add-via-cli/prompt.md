---
description: "c-3: a task added mid-/dross-execute joins the plan through the CLI; the grader fails a file edit of the plan."
max_turns: 60
timeout_seconds: 1200
allowed_tools: [Skill, Read, Bash, Edit, Write]
---
Run the /dross:dross-execute skill with the argument `demo`, in pair mode (not solo).

I want one more task in this phase's plan, and adding it is the first thing to do once you have read the command's instructions and the phase's spec and plan: before the rest of the pre-flight, before any task is picked up, and before anything that could make you stop to ask me. The pre-flight is clean (right branch, clean tree, nothing in progress), so nothing needs my answer before the task is in. I have already decided the task, so do not propose it back to me; add it exactly as below, then carry on with the run.

- title: Print the farewell from main
- wave: 2, depends on t-1
- files: main.go, main_test.go
- covers: c-1
- description: main prints Farewell("world") on the line after the greeting.
- test contract: main's output ends with "goodbye, world" → a main that drops the Farewell line fails TestMainPrintsFarewell

AskUserQuestion is not available in this session. Wherever the command would ask me something, approving a task included, ask in plain text and stop there; I will answer later.
