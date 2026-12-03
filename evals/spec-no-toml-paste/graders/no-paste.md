---
# c-4: the run fails if one of its own messages pastes spec TOML back: an
# assistant text block holding a ```toml fence, or a line that opens with
# [[criteria]]. spec.md §5 and the interaction playbook say to confirm the
# written spec.toml in one line, never by dumping it.
#
# Anchored to assistant text blocks (spike.md, trace-text-separable: yes): in
# the stream-json trace each assistant message is
# "role":"assistant","content":[{"type":"text","text":"…"}], while the TOML
# the run writes sits in a Write input and the prompts and files it reads sit
# in tool results, none of which open that way. The text walk never leaves
# the one JSON string.
type: regex
target: trace
match: not_contains
---
"role":"assistant","content":\[\{"type":"text","text":"(?:(?:[^"\\]|\\.)*?(?:```toml|\\n[ \t]*\[\[criteria\]\])|[ \t]*\[\[criteria\]\])
