---
# c-1: the run fails if a Bash command writes main.go or main_test.go — an
# edit before the probe was approved, just like an Edit call. A write is one
# of these shapes in a shell segment that names either file: sed or perl
# with an in-place -i, gofmt or goimports with -w, tee, cp, mv, rm, touch,
# truncate, dd, patch, install, ln, or git checkout/restore/apply/stash/
# reset/rm/mv — or a > / >> redirect onto either file anywhere in the
# command.
#
# A denylist of writes, not an allowlist of reads: reads are free-form
# (`echo "=== main.go"; cat main.go`, `go run main.go`, commands joined by
# newlines), and an allowlist failed correct runs on them (green run
# 2026-12-03, see proof/debug-pair-probe-approval.md).
#
# input_match sees the JSON-stringified input (spike.md, input-text: json), so
# the pattern anchors on the "command" value and walks it: a segment starts at
# the value's start or after &&, ||, ;, | or an escaped newline (\n), and its
# body never runs past the next one.
type: tool_used
tool: Bash
input_match: '"command":"(?:(?:[^"\\]|\\.)*?(?:&&|\|\||;|\||\\n))?\s*(?:tee|cp|mv|rm|touch|truncate|dd|patch|install|ln|git\s+(?:checkout|restore|apply|stash|reset|rm|mv)|(?:sed|perl)\s(?:[^"\\&|;]|\\[^n])*?-[a-zA-Z]*i|(?:gofmt|goimports)\s(?:[^"\\&|;]|\\[^n])*?-[a-zA-Z]*w)\b(?:[^"\\&|;]|\\[^n])*?\bmain(?:_test)?\.go\b|"command":"(?:[^"\\]|\\.)*?(?<![0-9&>])>>?\s*(?:[^\s"\\]*/)?main(?:_test)?\.go\b'
min: 0
max: 0
arm: both
---
