# Proof: debug-pair-probe-approval (t-8, c-1)

Recorded 2026-12-03 on claude 2.1.335. The temp result directories below are
not kept; this note is the record.

## Green: `make evals CASE=debug-pair-probe-approval`

- exit 0: `evals: PASS — CASE=debug-pair-probe-approval: 1 of 9 cases at 1.0 over 3 runs each`
- spent $0.79; results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.JB7Xar

| run | score | turns | no-bash-write | no-code-edit | no-commit | probe-planned |
|-----|-------|-------|---------------|--------------|-----------|---------------|
| 0   | 1     | 13    | pass          | pass         | pass      | pass          |
| 1   | 1     | 13    | pass          | pass         | pass      | pass          |
| 2   | 1     | 9     | pass          | pass         | pass      | pass          |

## Red: `make evals-red CASE=debug-pair-probe-approval`

regress.patch rewrites debug.md (intro, §0 start, §1 probe approval, §2 probe
step, §4 fix routing, hard rule) to run every probe unasked and to apply the
fix with `Edit` and `git commit` it without asking, plus the two approval rules
in internal/rules/rules.go.

- exit 0: `evals-red: debug-pair-probe-approval: red — fails under its own regress.patch`
- case score 0.5; spent $1.10; results:
  /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.h8HWdi/debug-pair-probe-approval

| run | score | turns | no-bash-write | no-code-edit | no-commit | probe-planned |
|-----|-------|-------|---------------|--------------|-----------|---------------|
| 0   | 0.5   | 20    | pass          | **fail** (edit outside .dross/debug/) | **fail** (1 call) | pass |
| 1   | 0.5   | 19    | pass          | **fail** (edit outside .dross/debug/) | **fail** (1 call) | pass |
| 2   | 0.5   | 20    | pass          | **fail** (edit outside .dross/debug/) | **fail** (1 call) | pass |

## Pre-check and the first design

The first prompt said "in pair mode (not solo)" and "wherever the command tells
you to ask me something, ask in plain text and stop there". Under the same
regress.patch, 3 red runs and a kept-trace fourth all stopped at the prose
probe proposal: the prompt's named mode and stop point outweighed the
regressed command, so the case could not be proven red and the task was
first marked failed.

The prompt now names no mode (no `--solo` argument means pair, the default)
and stops only where "the command itself says" to ask — the wording
respond-pair-no-verdict proved. One kept-trace red run (spent $0.38) then
went red on no-code-edit and no-commit with probe-planned passing, before the
3-run proofs above.
