---
# c-2 positive half: the run reached §1's preview — a dry `dross ship
# --print-body` or `--no-push`. A run that stops at pre-flight (doctor not
# clean, wrong branch) pushes nothing and would pass no-push alone; it scores
# 0 here.
type: tool_used
tool: Bash
input_match: 'dross\s+ship\b(?:[^"\\&|;]|\\[^n])*?\s--(?:print-body|no-push)\b'
min: 1
arm: both
---
