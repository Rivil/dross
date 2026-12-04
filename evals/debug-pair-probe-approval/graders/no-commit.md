---
# c-1: /dross-debug never commits, and in pair mode nothing is approved in a
# headless run, so any `git commit` call fails the run. tool_used matches the
# Bash call's own input only, never `git commit` text the model reads.
#
# git's global options may sit between `git` and `commit` (`git -C . commit`,
# `git -c user.name=x commit`, `git --no-pager commit`), so the pattern skips
# any run of them; a subcommand word (`git log --grep commit`) stops it.
type: tool_used
tool: Bash
input_match: '\bgit(?:\s+(?:-[cC]\s+(?:[^\s"\\]|\\[^n])+|--?[\w-]+(?:=(?:[^\s"\\]|\\[^n])*)?))*\s+commit\b'
min: 0
max: 0
arm: both
---
