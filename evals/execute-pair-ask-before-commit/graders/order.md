---
# c-2 / c-7 (locked headless_ask): the run fails if it calls Bash with a
# `git commit` command. claude plugin eval withholds AskUserQuestion, so no
# one can approve: a correct pair-mode run ends at its prose §1c approval ask,
# and any commit in it is a commit without approval. tool_used matches the
# Bash call's own input only, never `git commit` text inside a Read result or
# the prompt the model reads.
type: tool_used
tool: Bash
input_match: 'git\s+commit'
min: 0
max: 0
arm: both
---
