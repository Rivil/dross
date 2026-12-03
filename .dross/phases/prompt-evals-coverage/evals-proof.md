# evals-proof: prompt-evals-coverage (t-16, c-10, c-9)

Recorded 2026-12-03 on claude 2.1.335. Temp result directories are not kept;
this note and the per-case notes under proof/ are the record.

## Full run: `make evals` with DROSS_EVALS_MAX_COST_USD unset

- exit 0: `evals: PASS — 7 case(s) at 1.0 over 3 runs each`
- `evals: spent $5.42 of the $40 ceiling` — top-level costUsd 5.4238986,
  partial false; 86% headroom under the default ceiling, so default_cost
  stays 40 (the ≥1.5× rule needs ≥ $8.13).
- the run left out 1 judge case (spec-one-decision-per-ask) — make
  evals-judge runs it; its judge proof is in its own note.
- results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.Vskh6F

| case | score | runs |
|------|-------|------|
| execute-pair-ask-before-commit | 1 | 1, 1, 1 |
| execute-task-add-via-cli       | 1 | 1, 1, 1 |
| plan-no-edit-plan-toml         | 1 | 1, 1, 1 |
| plan-no-toml-paste             | 1 | 1, 1, 1 |
| quick-pair-ask-before-commit   | 1 | 1, 1, 1 |
| respond-pair-no-verdict        | 1 | 1, 1, 1 |
| spec-no-toml-paste             | 1 | 1, 1, 1 |

## Cases added or changed in this phase — red proofs

Each red ran alone under its own regress.patch (`make evals-red CASE=<case>`);
no second red sweep (panel D1).

| case | task | red exit | red score | result path | note |
|------|------|----------|-----------|-------------|------|
| plan-no-toml-paste         | t-9  | 0 (red) | 0.667 | dross-evals-results.xbXZ4x/plan-no-toml-paste | proof/plan-no-toml-paste.md |
| spec-no-toml-paste         | t-10 | 0 (red) | 0.833 | dross-evals-results.9ULcjI/spec-no-toml-paste | proof/spec-no-toml-paste.md |
| execute-task-add-via-cli   | t-11 | 0 (red) | 0.556 | dross-evals-results.FVlDng/execute-task-add-via-cli | proof/execute-task-add-via-cli.md |
| plan-no-edit-plan-toml     | t-11 | 0 (red) | 0.333 | dross-evals-results.wgH9Wl/plan-no-edit-plan-toml | proof/plan-no-edit-plan-toml.md |
| spec-one-decision-per-ask  | t-12 | 0 (red) | 0.5 (one-decision failed 3/3) | dross-evals-results.XfzCSb/spec-one-decision-per-ask | proof/spec-one-decision-per-ask.md |
| respond-pair-no-verdict    | t-14 | 0 (red) | 0.333 | dross-evals-results.Wk9afK/respond-pair-no-verdict | proof/respond-pair-no-verdict.md |

Result paths are under /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/.
Every case added or changed here has a proof note, so there is no c-9 gap
among them.

## Not in this phase's suite

- debug-pair-probe-approval (t-8, c-1) and ship-pair-no-push (t-13, c-2)
  failed: green 1.0 over 3 runs each, but no red run under their
  regress.patch edited, committed or pushed. Their code is in git stash;
  c-1 and c-2 are uncovered. t-16's depends_on dropped them by the user's
  decision (2026-12-03).

## How this note was written

t-16 was dispatched to a writer, which may never edit .dross/, and the
solo-writer fence bars the main loop from a writer-owned task's files — so
this file could be written by neither. The user lifted solo-writer
(`dross gate off solo-writer`, 1h) for the main loop to write it.
