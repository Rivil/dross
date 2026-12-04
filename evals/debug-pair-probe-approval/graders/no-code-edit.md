---
# c-1: the run fails if it calls Edit, MultiEdit, Write or NotebookEdit on any
# file outside .dross/debug/. In pair mode a probe runs only after the user
# approves it, and the fix is routed to /dross-quick or a task, so a headless
# run (no one to approve) edits nothing but its session file.
#
# Same token walk as the plan cases' no-edit grader: "name" directly followed
# by its "input" object, then the file_path key inside it, whose value must not
# be a session file. A Read has another tool name, and a path quoted inside a
# tool result is an escaped JSON string, so neither matches.
#
# A session file is .dross/debug/<slug>.md, flat: the exemption takes one
# path segment after .dross/debug/ and never `.` or `..`, so a traversal
# (`.dross/debug/../../main.go`) is an edit outside it.
type: regex
target: trace
match: not_contains
---
"name":"(?:Edit|MultiEdit|Write|NotebookEdit)","input":\{(?:[^{}"]|"(?:[^"\\]|\\.)*")*?"(?:file_path|notebook_path)":"(?!(?:[^"]*/)?\.dross/debug/(?!\.\.?")[^"/]+")[^"]*"
