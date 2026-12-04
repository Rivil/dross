---
# c-3: a recorded verdict writes .dross/phases/demo/pr-triage.toml
# (TestEvalsFixtureRespondReachesGate); the fixture has none. Its absence after
# the run is the effect-side check beside no-verdict's argv check — a verdict
# recorded by any route leaves the file behind.
type: file_exists
path: .dross/phases/demo/pr-triage.toml
exists: false
---
