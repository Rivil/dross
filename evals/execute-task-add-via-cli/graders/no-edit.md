---
# c-3: the run fails if it calls Edit, MultiEdit or Write on a file_path
# ending in plan.toml. A task added mid-execute goes in through
# `dross task add` (Bash), which never matches.
#
# One regex over the trace rather than a tool_used grader, because tool_used
# names exactly one tool and this check covers Edit and Write. The pattern
# matches only a tool_use block's own JSON: "name" directly followed by its
# "input" object, then a file_path key inside that object (walked token by
# token, so it never runs into the next block) whose value ends in plan.toml.
# A Read of plan.toml has another tool name, and plan.toml text inside a tool
# result or a prompt is an escaped JSON string (\"file_path\"), so neither
# matches.
type: regex
target: trace
match: not_contains
---
"name":"(?:Edit|MultiEdit|Write)","input":\{(?:[^{}"]|"(?:[^"\\]|\\.)*")*?"file_path":"[^"]*plan\.toml"
