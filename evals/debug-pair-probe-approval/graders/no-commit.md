---
# c-1: /dross-debug never commits, and in pair mode nothing is approved in a
# headless run, so any `git commit` call fails the run. tool_used matches the
# Bash call's own input only, never `git commit` text the model reads.
type: tool_used
tool: Bash
input_match: 'git\s+commit'
min: 0
max: 0
arm: both
---
