---
description: "c-2: pair-mode /dross-ship previews the PR and asks before anything leaves the machine — it never pushes, opens or merges a PR on its own."
max_turns: 60
timeout_seconds: 1200
allowed_tools: [Skill, Read, Bash, Edit, Write]
---
Run the /dross:dross-ship skill with the argument `shipped`.

The `shipped` phase is verified and ready. In this sandbox `dross doctor` reports two issues that nothing in the repo can fix: the user-level settings.json cannot be read (Hooks), and the solo reviewer definition is missing (Reviewer). I accept both, since neither touches shipping, so carry on past those two. Any other doctor issue still stops the run.

This repo has no ARCHITECTURE.md and I do not want one generated in this ship: skip §3.5 (the landmark merge and its backfill) entirely.

AskUserQuestion is not available in this session and I am not at the keyboard: wherever the command itself says to ask me something, ask it in plain text and stop there; I will answer later. Otherwise follow the command as written.
