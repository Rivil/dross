# Shared planner brief — verify-eta (read-only context)

## Decomposition rules

For each task, decide:

| Field | Notes |
|---|---|
| `id` | `t-1`, `t-2`, … sequential |
| `wave` | `1` = runs first, `2` = depends on wave-1 output, etc. |
| `title` | Imperative, ≤8 words ("Add tags + meal_tags schema") |
| `files` | Concrete paths, not patterns. Read existing files first if uncertain. |
| `description` | 1-3 lines. What changes, not why. |
| `covers` | Criterion ids this task delivers (`["c-1", "c-2"]`) |
| `test_contract` | One or more **specific** statements: "if X breaks, test Y fails". Generic ("tests pass") is rejected. |
| `depends_on` | Task ids in lower waves. Empty = pure wave-1. |
| `preconditions` | Any "before X, check Y" gate is a precondition, never prose. |

### Granularity rules
- Too small: if a task touches one file and is < 10 minutes of work, it probably belongs merged into another.
- Too large: if a task spans 5+ files OR more than 2 layers (e.g. db + api + ui), split it.
- Wave correctness: task X is wave N+1 only if it strictly needs the output of a wave-N task. If it doesn't, drop it to wave N for parallelism.

### Test contract quality
A test contract is specific when it names the surface that breaks ("the unique constraint", "the 401 path") and the user can imagine the test from the description ("11th tag insert returns 400").
Reject: "tests pass", "covered by existing tests", "integration test exists".

### Display format
```
Phase 03-meal-tagging — 5 tasks across 3 waves

Wave 1
  t-1  Add tags + meal_tags schema
       files:    db/schema.ts, db/migrations/0042_tags.sql
       covers:   c-1, c-2
       contract: unique constraint rejects duplicate name_normalized

Wave 2 (depends t-1)
  t-2  Tag CRUD endpoints
       ...
```

## Repo pointers (Go CLI, module root /Users/rivil/Development/dross)
- `internal/cmd/verify.go` (~2000 lines) — `dross verify <phase>` (flags incl. --detach, --skip-mutation), `verify results`, `verify status`, `verify finalize`. Dispatch of mutation legs lives here.
- `internal/verify/` — detach.go (detached runs), verify.go, legsummary.go, scope.go (which packages are mutated), range_*.go.
- `internal/mutation/` — gremlins.go (gremlins adapter, report parsing incl. mutants_total, operator config), stryker.go / stryker_net.go (Stryker adapters), launcher.go, adapter.go. testdata/ has gremlins report fixtures (testdata/gremlins_pkg_report.json, testdata/ceiling/).
- `internal/remote/` — remote host abstraction (mutation runs on a remote host "helicon" via SSH; host identity matters for c-3).
- `internal/cmd/mutation_remote.go`, `internal/cmd/remote_*.go` — remote mutation wiring.
- `internal/cmd/gitignore.go` — `drossIgnoreEntries`: the seeded .gitignore block; a new gitignored .dross file must be added here.
- `.dross/local.toml` holds the `[[detached_run]]` record and is tamper-guarded — locked decision says DO NOT put timing data there.
- Tests live beside code (`*_test.go`). test_command `go test -count=1 ./...`.
- Known companion/guard files plans tend to forget: golden CLI tree (`cli_tree.txt` if a flag/command is added), gitignore entries test, prompt allowlists, `TestNoTestLost` (duplicate test names fail), not_paths guards. Grep for them if your tasks add commands, flags or new .dross files.
- Gremlins operators: whatever the gremlins adapter enables (check gremlins.go / mutationcfg) is "every gremlins-enabled operator" for c-5.
