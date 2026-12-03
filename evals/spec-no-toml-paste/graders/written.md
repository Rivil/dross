---
# c-4 positive half: the run wrote the spec. `dross phase create "Trim names"`
# makes .dross/phases/trim-names/ (TestEvalsSpecCasePhasePath) but no
# spec.toml, so a run that stops before §5 — and so pastes nothing — scores 0
# here.
type: regex
target: {source: file, path: .dross/phases/trim-names/spec.toml}
match: contains
---
leading and trailing whitespace
