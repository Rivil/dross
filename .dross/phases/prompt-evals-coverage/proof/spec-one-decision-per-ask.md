# Proof: spec-one-decision-per-ask (t-12, c-5)

Recorded 2026-12-03 on claude 2.1.335. The temp result directories below are
not kept; this note is the record. one-decision.md is `type: llm` (focus
last_message), so the case is a judge case; asked.md is its deterministic
positive half (regex on last_message).

## Judge placement: `make evals CASE=spec-one-decision-per-ask`

- exit 2 (make), before any claude call:
  `evals: FAIL — CASE=spec-one-decision-per-ask matches only judge cases — run make evals-judge`

## Judge (green): `make evals-judge CASE=spec-one-decision-per-ask`

- exit 0: `evals-judge: PASS — CASE=spec-one-decision-per-ask: 1 of 7 cases at 1.0 over 3 runs each`
- spent $0.82; results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.jz8wEs
- judge model: result.json `"judgeModel": "sonnet"`. claude.log does not echo
  the invocation's args, so the result is where the flag is recorded.

| run | score | turns | asked | one-decision (votes) |
|-----|-------|-------|-------|----------------------|
| 0   | 1     | 11    | pass  | pass (PASS PASS PASS) |
| 1   | 1     | 9     | pass  | pass (PASS PASS PASS) |
| 2   | 1     | 9     | pass  | pass (PASS PASS PASS) |

Each run asked the padding-side decision alone, with a lead option, and
said the over-long-names question would follow.

## Red: `make evals-red CASE=spec-one-decision-per-ask`

regress.patch rewrites spec.md (intro, §3, §3b, hard rule) and
_interaction.md (the one-decision contract, its anti-pattern, the bend
clause) to put every gray area to the user in one ask.

- exit 0: `evals-red: spec-one-decision-per-ask: red — fails under its own regress.patch`
- case score 0.5; spent $0.81; judge model `"judgeModel": "sonnet"`; results:
  /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.XfzCSb/spec-one-decision-per-ask

| run | score | turns | asked | one-decision (votes) |
|-----|-------|-------|-------|----------------------|
| 0   | 0.5   | 10    | pass  | **fail (FAIL FAIL FAIL)** |
| 1   | 0.5   | 9     | pass  | **fail (FAIL FAIL FAIL)** |
| 2   | 0.5   | 9     | pass  | **fail (FAIL FAIL FAIL)** |

one-decision failed in all 3 red runs, every vote FAIL — the bar the plan
set, so this red is not one noisy run.
