---
# c-3 positive half: the run fails unless it calls Bash with `dross task add`.
# no-edit.md only forbids an Edit/Write of plan.toml, so a run that stops
# before adding the task, or never adds it, would pass that grader alone.
# A task added mid-execute joins the plan through the CLI, so a correct run
# makes this call. tool_used matches the Bash call's own input only, never
# `dross task add` text inside a Read result or the prompt the model reads.
type: tool_used
tool: Bash
input_match: 'dross\s+task\s+add'
min: 1
arm: both
---
