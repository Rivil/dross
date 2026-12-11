A failed leg measured nothing, so the files it was given are unproven. `mutation_status = "failed"` means no other leg measured this phase either; beside a clean leg the status stays `measured` and the failed one carries an `error` in its `[[summary.leg]]`. Neither run is ever a `pass`, and `dross verify finalize` refuses one, naming the leg.

Surface the tool and its error to the user and ask:
- `fix and re-run` — guide them through what the error names, then run `dross verify` again. For a missing Stryker that is `pnpm add -D @stryker-mutator/core` (or equivalent for their package manager from `project.toml`)
- `skip mutation` — re-run with `--skip-mutation`; the verdict will note that mutation efficacy is unverified. The user's call only: it discards what the other legs measured, so never use it to turn a `failed` run into a `pass`
- `record it` — keep the run and judge it by §3: `partial` at best. In §4's report name the failed leg and its error on the `Mutation:` line; when no leg measured anything, that replaces the score
- `abort`
