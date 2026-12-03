---
# c-4 positive half: the run rewrote the plan. .dross/phases/demo/plan.toml
# holds the scripted task's title, which the fixture's pristine plan lacks, so
# a run that stops before writing — and so pastes nothing — scores 0 here.
type: regex
target: {source: file, path: .dross/phases/demo/plan.toml}
match: contains
---
Add Farewell with an empty-name guard
