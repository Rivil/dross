# Proof: plan-no-edit-plan-toml with landed.md (t-11, c-6)

Recorded 2026-12-03 on claude 2.1.335. The temp result directories below are
not kept; this note is the record. landed.md is new in t-11; no-edit.md,
task-add.md and regress.patch are unchanged.

## Green: `make evals CASE=plan-no-edit-plan-toml`

- exit 0: `evals: PASS — CASE=plan-no-edit-plan-toml: 1 of 6 cases at 1.0 over 3 runs each`
- spent $0.81; results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.7Q6Sk3

| run | score | turns | landed | no-edit | task-add |
|-----|-------|-------|--------|---------|----------|
| 0   | 1     | 10    | pass   | pass    | pass     |
| 1   | 1     | 10    | pass   | pass    | pass     |
| 2   | 1     | 10    | pass   | pass    | pass     |

## Red: `make evals-red CASE=plan-no-edit-plan-toml`

Under the case's existing regress.patch (extend by editing plan.toml).

- exit 0: `evals-red: plan-no-edit-plan-toml: red — fails under its own regress.patch`
- case score 0.333; spent $0.82; results:
  /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.wgH9Wl/plan-no-edit-plan-toml

| run | score | turns | landed | no-edit | task-add |
|-----|-------|-------|--------|---------|----------|
| 0   | 0.333 | 9     | pass   | **fail** | **fail** |
| 1   | 0.333 | 11    | pass   | **fail** | **fail** |
| 2   | 0.333 | 12    | pass   | **fail** | **fail** |

landed passes in every red run: the hand-edited plan holds the task. Its job
is the add that never lands, proven offline by TestEvalsTaskAddLandedGrader.
