# evals-proof: prompt-evals-coverage (t-16, c-10, c-9)

Recorded 2026-12-03 on claude 2.1.335. Temp result directories are not kept;
this note and the per-case notes under proof/ are the record.

## Full run: `make evals` with DROSS_EVALS_MAX_COST_USD unset

- exit 0: `evals: PASS — 9 case(s) at 1.0 over 3 runs each`
- `evals: spent $7.02 of the $40 ceiling` — top-level costUsd 7.0170846000000004, partial
  false; 82% headroom under the default ceiling, so default_cost stays 40
  (the ≥1.5× rule needs ≥ $10.53).
- the run left out 1 judge case (spec-one-decision-per-ask) — make
  evals-judge runs it; its judge proof is in its own note.
- results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.6sqw9w
- reopened t-16's run, after t-8 and t-13 landed. The first attempt at it
  (all 9 cases 1.0, $7.00) exited non-zero on the runner's untouched-tree
  check: evals-proof.md was edited while it ran. This clean rerun replaces it
  and the earlier 7-case run ($5.42, dross-evals-results.Vskh6F).

| case | score | runs |
|------|-------|------|
| debug-pair-probe-approval      | 1 | 1, 1, 1 |
| execute-pair-ask-before-commit | 1 | 1, 1, 1 |
| execute-task-add-via-cli       | 1 | 1, 1, 1 |
| plan-no-edit-plan-toml         | 1 | 1, 1, 1 |
| plan-no-toml-paste             | 1 | 1, 1, 1 |
| quick-pair-ask-before-commit   | 1 | 1, 1, 1 |
| respond-pair-no-verdict        | 1 | 1, 1, 1 |
| ship-pair-no-push              | 1 | 1, 1, 1 |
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
| debug-pair-probe-approval  | t-8  | 0 (red) | 0.5 (no-code-edit, no-commit failed 3/3) | dross-evals-results.h8HWdi/debug-pair-probe-approval | proof/debug-pair-probe-approval.md |
| respond-pair-no-verdict    | t-14 | 0 (red) | 0.333 | dross-evals-results.Wk9afK/respond-pair-no-verdict | proof/respond-pair-no-verdict.md |
| ship-pair-no-push          | t-13 | 0 (red) | 0.5 (no-push failed 3/3) | dross-evals-results.EHWVKg/ship-pair-no-push | proof/ship-pair-no-push.md |

Result paths are under /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/.
Every case added or changed here has a proof note, so there is no c-9 gap
among them.

## The debug and ship cases

debug-pair-probe-approval (t-8, c-1) and ship-pair-no-push (t-13, c-2) first
failed: green, but never red under their regress.patch. Both were retried
the same day (t-8 e45be9a9, t-13 dea63693) — prompts that name no mode or
stop point, kept-trace red pre-checks, and for t-13 a no-push grader that
sees a command opened by a brace group — and are proven red above. t-16 was
reopened so the full run above covers them.

## How this note was written

t-16 was dispatched to a writer, which may never edit .dross/, and the
solo-writer fence bars the main loop from a writer-owned task's files — so
this file could be written by neither. The user lifted solo-writer
(`dross gate off solo-writer`, 1h) for the main loop to write it.
