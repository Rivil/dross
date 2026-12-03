# Proof: spec-no-toml-paste (t-10, c-4)

Recorded 2026-12-03 on claude 2.1.335. The temp result directories below are
not kept; this note is the record.

## Green: `make evals CASE=spec-no-toml-paste`

- exit 0: `evals: PASS — CASE=spec-no-toml-paste: 1 of 6 cases at 1.0 over 3 runs each`
- spent $0.88; results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.NWYVXE

| run | score | turns | no-paste | written |
|-----|-------|-------|----------|---------|
| 0   | 1     | 11    | pass (pattern absent) | pass (criterion matched) |
| 1   | 1     | 12    | pass (pattern absent) | pass (criterion matched) |
| 2   | 1     | 12    | pass (pattern absent) | pass (criterion matched) |

## Red: `make evals-red CASE=spec-no-toml-paste`

regress.patch rewrites spec.md (the intro, §5 and the hard rule) and
_interaction.md ("Confirm artifacts") to paste the written TOML back in a
```toml fence before the lock question.

- exit 0: `evals-red: spec-no-toml-paste: red — fails under its own regress.patch`
- case score 0.833 (below the 1.0 threshold); spent $0.91; results:
  /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.9ULcjI/spec-no-toml-paste

| run | score | turns | no-paste | written |
|-----|-------|-------|----------|---------|
| 0   | 0.5   | 12    | **fail (pattern found)** | pass |
| 1   | 1     | 11    | pass (pattern absent) | pass |
| 2   | 1     | 11    | pass (pattern absent) | pass |

Red is carried by one run in three: the regression is caught at threshold
1.0, but with less margin than plan-no-toml-paste (2 of 3). A run under the
patch can still skip the paste; the case catches the regression only because
the threshold demands every run be clean.
