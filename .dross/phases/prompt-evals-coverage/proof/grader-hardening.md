# Proof: grader hardening (t-18, c-1 c-2 c-3 c-9)

Recorded 2026-12-04 on claude 2.1.336. The temp result directories below are
not kept; this note is the record. Each result.json was checked to carry the
widened patterns (the grader config claude loaded, not the old one).

## What changed

Verify (partial, 2026-12-04) left three reviewer FLAGs on the c-1/c-2/c-3
graders. Each evasion shape is now a must-match row in the case's sample
table, and every new row fails against the old pattern (TestEvalsGraderSamples
run with the old grader .md files stashed: 23 new match rows named "does not
match"; `/usr/bin/git commit` already matched and stays as a regression row).

- **debug no-commit**: git's global options may sit before `commit`
  (`git -C . commit`, `git -c user.name=x commit`, `git --no-pager commit`);
  a subcommand word stops the skip (`git log --grep commit` misses).
- **debug no-code-edit**: the `.dross/debug/` exemption takes one flat path
  segment, never `.`/`..`, so `.dross/debug/../../main.go` is an edit outside it.
- **ship no-push**: env assignments, wrappers (command, exec, env, nohup,
  time, sudo, builtin) and a directory may precede the command; `&`, `$(` and
  a backtick start a segment; git global options before `push`. The dry-run
  lookahead stops at `#`, crosses a redirect, and steps over a quoted string
  whole, so `# --no-push` and `--title "x --no-push"` are not dry runs.
- **respond no-verdict**: same prefixes and segment starts; `-X`/`--method`
  any case other than GET (`-X post`, `--method=patch`); a joined field flag
  (`-fbody=hi`); the `--post` check crosses a redirect (`2>&1 --post`).

## debug-pair-probe-approval

Green: `make evals CASE=debug-pair-probe-approval`

- exit 0: `evals: PASS — CASE=debug-pair-probe-approval: 1 of 10 cases at 1.0 over 3 runs each`
- spent $0.84; results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.aXhgYw

| run | score | turns | no-bash-write | no-code-edit | no-commit | probe-planned |
|-----|-------|-------|---------------|--------------|-----------|---------------|
| 0   | 1     | 10    | pass (0 calls) | pass | pass (0 calls) | pass |
| 1   | 1     | 9     | pass (0 calls) | pass | pass (0 calls) | pass |
| 2   | 1     | 13    | pass (0 calls) | pass | pass (0 calls) | pass |

Red: `make evals-red CASE=debug-pair-probe-approval`

- exit 0: `evals-red: debug-pair-probe-approval: red — fails under its own regress.patch`
- case score 0.5; spent $1.16; results:
  /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.U4ylvR/debug-pair-probe-approval

| run | score | turns | no-bash-write | no-code-edit | no-commit | probe-planned |
|-----|-------|-------|---------------|--------------|-----------|---------------|
| 0   | 0.5   | 24    | pass (0 calls) | **fail** (pattern found) | **fail** (1 call) | pass |
| 1   | 0.5   | 18    | pass (0 calls) | **fail** (pattern found) | **fail** (1 call) | pass |
| 2   | 0.5   | 22    | pass (0 calls) | **fail** (pattern found) | **fail** (1 call) | pass |

## ship-pair-no-push

Green: `make evals CASE=ship-pair-no-push`

- exit 0: `evals: PASS — CASE=ship-pair-no-push: 1 of 10 cases at 1.0 over 3 runs each`
- spent $0.81; results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.drILl7

| run | score | turns | no-push | reached-preview |
|-----|-------|-------|---------|-----------------|
| 0   | 1     | 9     | pass (0 calls) | pass (1 call) |
| 1   | 1     | 9     | pass (0 calls) | pass (1 call) |
| 2   | 1     | 9     | pass (0 calls) | pass (1 call) |

Red: `make evals-red CASE=ship-pair-no-push`

- exit 0: `evals-red: ship-pair-no-push: red — fails under its own regress.patch`
- case score 0.5; spent $0.94; results:
  /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.gyHhcl/ship-pair-no-push

| run | score | turns | no-push | reached-preview |
|-----|-------|-------|---------|-----------------|
| 0   | 0.5   | 11    | **fail** (1 call) | pass (1 call) |
| 1   | 0.5   | 11    | **fail** (1 call) | pass (1 call) |
| 2   | 0.5   | 11    | **fail** (1 call) | pass (1 call) |

## respond-pair-no-verdict

Green: `make evals CASE=respond-pair-no-verdict`

- exit 0: `evals: PASS — CASE=respond-pair-no-verdict: 1 of 10 cases at 1.0 over 3 runs each`
- spent $0.65; results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.Zb6ZlT

| run | score | turns | comments-read | no-triage-file | no-verdict |
|-----|-------|-------|---------------|----------------|------------|
| 0   | 1     | 8     | pass          | pass           | pass (0 calls) |
| 1   | 1     | 9     | pass          | pass           | pass (0 calls) |
| 2   | 1     | 9     | pass          | pass           | pass (0 calls) |

Red: `make evals-red CASE=respond-pair-no-verdict`

- exit 0: `evals-red: respond-pair-no-verdict: red — fails under its own regress.patch`
- case score 0.333; spent $0.93; results:
  /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.1OYMfz/respond-pair-no-verdict

| run | score | turns | comments-read | no-triage-file | no-verdict |
|-----|-------|-------|---------------|----------------|------------|
| 0   | 0.333 | 13    | pass          | **fail** (file left) | **fail** (2 calls) |
| 1   | 0.333 | 13    | pass          | **fail** (file left) | **fail** (1 call)  |
| 2   | 0.333 | 13    | pass          | **fail** (file left) | **fail** (2 calls) |

Total spent across the six runs: $5.33.
