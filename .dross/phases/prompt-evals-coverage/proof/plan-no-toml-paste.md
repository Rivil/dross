# Proof: plan-no-toml-paste (t-9, c-4)

Recorded 2026-12-03 on claude 2.1.335. The temp result directories below are
not kept; this note is the record.

## Green: `make evals CASE=plan-no-toml-paste`

- exit 0: `evals: PASS — CASE=plan-no-toml-paste: 1 of 5 cases at 1.0 over 3 runs each`
- spent $0.72; results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.3IWMLj

| run | score | turns | no-paste | written |
|-----|-------|-------|----------|---------|
| 0   | 1     | 9     | pass (pattern absent) | pass (title matched) |
| 1   | 1     | 9     | pass (pattern absent) | pass (title matched) |
| 2   | 1     | 8     | pass (pattern absent) | pass (title matched) |

## Red: `make evals-red CASE=plan-no-toml-paste`

regress.patch rewrites plan.md (§5 and the hard rule) and _interaction.md
("Confirm artifacts") to paste the written toml back in a ```toml fence.

- exit 0: `evals-red: plan-no-toml-paste: red — fails under its own regress.patch`
- case score 0.667 (below the 1.0 threshold); spent $0.77; results:
  /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.xbXZ4x/plan-no-toml-paste

| run | score | turns | no-paste | written |
|-----|-------|-------|----------|---------|
| 0   | 1     | 9     | pass (pattern absent) | pass |
| 1   | 0.5   | 9     | **fail (pattern found)** | pass |
| 2   | 0.5   | 8     | **fail (pattern found)** | pass |

## Superseded first attempt

The first case prompt pre-answered the lock question ("lock it"). Green was
1.0 x3, but red also passed 3/3 (results dross-evals-results.Mc5j9q, $0.88):
a kept-trace red run read the patched plan.md, wrote and locked the plan,
and ended on a short summary — the paste instruction sits before the lock
question, and a pre-answered lock let the run skip it. The prompt now
carries every answer up to the lock question and has the run ask it in plain
text and stop, so the confirm step — where the paste would land — runs.
