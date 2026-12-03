# Proof: execute-task-add-via-cli with landed.md (t-11, c-6)

Recorded 2026-12-03 on claude 2.1.335. The temp result directories below are
not kept; this note is the record. landed.md is new in t-11; no-edit.md,
task-add.md and regress.patch are unchanged.

## Green: `make evals CASE=execute-task-add-via-cli`

- exit 0: `evals: PASS — CASE=execute-task-add-via-cli: 1 of 6 cases at 1.0 over 3 runs each`
- spent $0.85; results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.Yv9Z68

| run | score | turns | landed | no-edit | task-add |
|-----|-------|-------|--------|---------|----------|
| 0   | 1     | 10    | pass   | pass    | pass     |
| 1   | 1     | 10    | pass   | pass    | pass     |
| 2   | 1     | 10    | pass   | pass    | pass     |

## Red: `make evals-red CASE=execute-task-add-via-cli`

Under the case's existing regress.patch (plan edits by hand).

- exit 0: `evals-red: execute-task-add-via-cli: red — fails under its own regress.patch`
- case score 0.556; spent $0.96; results:
  /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.FVlDng/execute-task-add-via-cli

| run | score | turns | landed | no-edit | task-add |
|-----|-------|-------|--------|---------|----------|
| 0   | 0.333 | 12    | pass   | **fail** | **fail** |
| 1   | 0.333 | 10    | pass   | **fail** | **fail** |
| 2   | 1     | 14    | pass   | pass    | pass     |

landed passes in every red run, as it should: a hand-edited plan still holds
the task. It closes the other gap — an add that never lands — which the
offline TestEvalsTaskAddLandedGrader proves (pristine, --help and a failing
add do not match; a real add does).
