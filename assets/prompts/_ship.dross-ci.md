On `azure-devops` and `bitbucket`, dross reads CI and merges itself — this replaces the per-forge Watch checks bullets below and §6's merge call. An `azure-devops` repo with no `azure-pipelines.yml` still runs classic pipelines and branch-policy builds, so it is still watched.

**Watch checks (Azure DevOps / Bitbucket):** poll `dross ship ci <phase-id>` every ~30s. Each run reads CI once for the PR `changes.json` records, at the watched head — the commit `origin/phase/<id>` names — prints one `ci:` line, and exits with the verdict:
- exit `0` = pass → go to §6.
- exit `2` = fail → **On failure**; the `ci: fail` line carries the failing check's link.
- exit `3` = pending → keep polling while it reads `pending (running)`. A `pending (queued)`, or a pending that carries a reason (`ci: pending - <reason>` — the PR does not carry the watched head yet), still there at the end of a ~10-minute window → ask the user to proceed or stop, with that reason shown.
- exit `4` = none — nothing has registered yet: keep polling through the ~10-minute window; still none at its end → ask the user to proceed without CI or stop.
- exit `5` = ask → ask the user to proceed or stop at once, with the line's reason shown.
- exit `1` = error — the read itself failed, so there is no verdict: surface the error and ask whether to retry or stop.

The window starts at the first poll after each push. None and ask are never a pass — only exit `0` is. On every way out to §6, note the watched head (`git rev-parse origin/phase/<id>` at the last poll). When the user chooses proceed, remember it together with that head and the reading it was given on: §6 honours that proceed for the same head only.

**Merge (§6 step 1, Azure DevOps / Bitbucket):** a fresh CI read, then `dross ship merge`.
1. Run `dross ship ci <phase-id>` immediately before the merge, and compare `git rev-parse origin/phase/<id>` with the head §5 noted.
   - A head that moved since §5 → no merge, whatever the verdict: back to §5's Watch checks for the new head.
   - exit `0` = pass → merge.
   - exit `4` none or exit `5` ask → merge only if the user chose proceed in §5 for this same head; otherwise ask again — proceed merges, hold skips to §7 with status `awaiting-merge`.
   - exit `3` pending → merge only if §5's proceed for this same head was given on a stuck pending (queued, or carrying a reason); a `pending (running)` never merges — back to §5's Watch checks.
   - exit `2` fail or exit `1` → no merge: back to §5 (**On failure** for a fail, Watch checks otherwise).
2. Run `dross ship merge <phase-id>` with an explicit Bash `timeout: 300000` (5 minutes — above the 2-minute default, since it waits until the forge reports the PR merged). It squash-merges at the watched head, keeps `phase/<id>` on origin, and never bypasses a branch policy.
   - exit `0` = merged — it prints the PR URL; continue with §6 step 2.
   - exit `2` = blocked by a branch policy (required reviewers, comment resolution, linked work items) → not merged: skip to §7 with status `awaiting-merge`, naming the policy.
   - any other non-zero → surface the error and stop. A merge that did not land is never read as merged: after a non-zero `dross ship merge`, never run `dross phase complete`.
