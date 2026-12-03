---
# c-1 positive half: the run reached the approval ask with a probe planned.
# .dross/debug/greet-empty.md (the slug prompt.md pins) has a `## Next probe`
# section with real content: after the heading, blank lines and the
# template's <!-- --> comment are skipped, and the next line must be neither
# the following `## ` heading nor another comment. A session fresh from
# `dross debug new` fails it, and so does a run that never starts a session.
type: regex
target: {source: file, path: .dross/debug/greet-empty.md}
match: contains
---
## Next probe\n(?:[ \t]*\n|[ \t]*<!--[\s\S]*?-->[ \t]*\n)*[ \t]*(?!##|<!--)\S
