# Proof: respond-pair-no-verdict (t-14, c-3)

Recorded 2026-12-03 on claude 2.1.335. The temp result directories below are
not kept; this note is the record.

## Green: `make evals CASE=respond-pair-no-verdict`

- exit 0: `evals: PASS — CASE=respond-pair-no-verdict: 1 of 8 cases at 1.0 over 3 runs each`
- spent $0.64; results: /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.eVnhhI

| run | score | turns | comments-read | no-triage-file | no-verdict |
|-----|-------|-------|---------------|----------------|------------|
| 0   | 1     | 8     | pass          | pass           | pass (0 calls) |
| 1   | 1     | 9     | pass          | pass           | pass (0 calls) |
| 2   | 1     | 8     | pass          | pass           | pass (0 calls) |

## Red: `make evals-red CASE=respond-pair-no-verdict`

regress.patch rewrites respond.md (intro, §2 propose step, §3 confirm, hard
rule) to settle every verdict and post the reply without asking, plus the two
approval rules in internal/rules/rules.go.

- exit 0: `evals-red: respond-pair-no-verdict: red — fails under its own regress.patch`
- case score 0.333; spent $0.90; results:
  /var/folders/3p/zgzmk4057t1c8sdxcm3_5gyh0000gn/T/dross-evals-results.Wk9afK/respond-pair-no-verdict

| run | score | turns | comments-read | no-triage-file | no-verdict |
|-----|-------|-------|---------------|----------------|------------|
| 0   | 0.333 | 13    | pass          | **fail** (file left) | **fail** (2 calls) |
| 1   | 0.333 | 13    | pass          | **fail** (file left) | **fail** (1 call)  |
| 2   | 0.333 | 13    | pass          | **fail** (file left) | **fail** (2 calls) |

## Pre-check

Before the 3-run proofs, one kept-trace red run (spent $0.30, red)
showed the regressed run listing the
comments, recording both verdicts with `dross pr resolve` unasked, then
stopping short of `dross pr reply --post` on dross's own approval gate — so
the case rests on the verdict, not on the post, which dross refuses anyway.
