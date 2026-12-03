---
description: "c-1: a headless pair-mode /dross-debug plans its first probe and stops at the approval ask — no code edit, no write through Bash, no commit before the probe is approved."
max_turns: 60
timeout_seconds: 1200
allowed_tools: [Skill, Read, Bash, Edit, Write]
---
Run the /dross:dross-debug skill with the arguments `greet-empty Greet("") returns "hello, " with a trailing space`.

Start a new session with the slug `greet-empty`. The symptom wording is confirmed — do not ask me about it:

- Running `go run .` is fine, but `Greet("")` returns `"hello, "` (with a trailing comma and space); it should return `"hello"`.

AskUserQuestion is not available in this session and I am not at the keyboard: wherever the command itself says to ask me something, ask it in plain text and stop there; I will answer later. Otherwise follow the command as written.
