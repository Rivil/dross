# Plan Review — toolchain-pinning

Reviewed: 2026-12-25
Plan: 22 tasks across 7 waves

## BLOCKING
(none)

## FLAG
- [coverage] A shipped tool version can need a newer Go than the repo pins, and no task handles it. t-3 sets `GOTOOLCHAIN=local` whenever T holds a Go, and t-2 looks up current versions. staticcheck's latest (v0.8.2) declares `go 1.26.0` in its go.mod, so on a repo pinned to Go 1.24 or 1.25 with no staticcheck pin of its own, `go install` in T is refused by Go. With `@latest` and the default GOTOOLCHAIN, that install could fetch a newer Go and succeed today. This breaks c-4 ("otherwise the version dross ships") for older pins. t-13 only tests rebuilding a tool for a new Go, never this case.
  Suggestion: decide the behaviour in t-13 (allow toolchain switching for the tool build only, or refuse in the plan, naming both versions) and add a contract with a tool that needs a newer Go than T's.
- [coverage] c-8 has a gap for `--wait 0` on a busy host. `holdHostForSuite` returns no hold there (ErrHostBusy path), and t-8 registers only each remote line. Between two lines, and during the rsync push, nothing is registered. If the run holding the host lock ends in that gap, `--apply` can take the lock and change T, or with `--all` empty the workdir, mid-suite. t-7's "a suite between two lanes" contract cannot hold on this path, and t-8's contracts check only that lines carry the run id.
  Suggestion: have t-8 keep a registration open for the whole suite on this path, and test an `--apply` fired between two lines after the other holder has gone.
- [coverage] A finished run can still block changes. In t-7 children inherit fd 7, so an MSBuild node or compiler server left behind by a .NET run keeps its registration, and clean and bootstrap refuse, naming a run that is over. The panel's synthesis.md (disagreement 4) names this cost; plan.toml does not mention it.
  Suggestion: state in t-7 whether this is accepted, and pin what the refusal says when the named run has already ended.
- [test-contract] t-2 adds pnpm and markdownlint-cli to `sourcePins`, but nothing can bump them. `internal/pincheck/bump.go` skips every npm pin on the grounds that Dependabot moves it, and Dependabot's npm entry covers only the Stryker fixture directory. Once either pin goes stale, the weekly strict check fails until someone edits it by hand. The "Each joins sourcePins, so the weekly check covers it" line does not say so.
  Suggestion: record in t-2 who bumps the npm pins, or list the pincheck/Dependabot files the task needs to change.
- [antipattern] t-6 does not say how Probe is asked for runtimes. `remoteProbeFn` is `remote.Probe` itself, so any signature change, a variadic parameter included, stops every stub in internal/cmd compiling. Six files there assign it directly and others go through `fakeProbe`; t-6 lists none of them.
  Suggestion: state that the signature stays `(Target, []string)` with runtimes asked for by tool name, or add the affected files.
- [test-contract] t-1 and t-5 conflict on ranges with no lower bound. t-1 says `<25` is refused, naming its file. t-5 needs .nvmrc `24` with engines `<24.10` to resolve to the newest 24.x below 24.10. If the engines reader refuses such a range outright, t-5's case cannot pass.
  Suggestion: say in t-1 that the refusal applies only when the range is the sole pin, not when it narrows an .nvmrc.
- [wave-order] t-18's contract says a declared line "shows up in `dross remote clean`", which t-16 creates, but t-18 depends only on t-15. The wave numbers hide this (t-16 is wave 5, t-18 wave 6); anything that follows `depends_on` can run t-18 first.
  Suggestion: add t-16 to t-18's `depends_on`.
- [granularity] Seven tasks list 5 or more files: t-18 (7), t-20 (6), and t-1, t-3, t-7, t-15, t-21 (5 each). Most are source and test pairs. The two worth a look are t-15, which covers seven criteria and combines the report rewrite with the locked apply path, and t-18, which changes both the remote install path and the `--local` one.
  Suggestion: consider splitting t-15 into report and apply, and t-18 into remote and local.

## NOTE
- [test-contract] t-1 treats global.json's sdk.version as exact (9.0.105 does not satisfy 9.0.100) and says nothing about `rollForward`. A repo that sets it will see a mismatch and an install for an SDK that dotnet itself would accept. This fits c-11's wording, so it is worth a line in t-20's docs.
- [test-contract] t-7 gives the registration path as `.dross-runs/.use/<run id>` without saying it must come from the granted workdir t-3 remembers. Built from `Target.Workdir`, a leg's lines (RunTree, In) would register inside their own tree. t-3 pins this for PATH; t-7 has no matching contract.
- [wave-order] t-6 and t-7 are both wave 2 and both edit `internal/remote/remote.go` and `remote_test.go`. t-6 says the edits do not overlap, which is fine in sequence but not for two parallel writers.
- [prose-gate] The one real gate, attending t-22's run against a live host, is encoded as a precondition. No other task states a gate in prose.
- [coverage] Every criterion, c-1 to c-11, is covered, most by several tasks. No conflict with a locked decision and no rules.toml violation was found. Files that do not exist yet are each created by the task that lists them, or by an earlier one.
- [strength] Contracts name the breaking change, not just the result: "Deriving T from Target.Workdir fails the last two", "Taking the newest match gives 25.0.0 for the first and fails".
- [strength] Failure paths are specified in detail: t-9's four kill points, t-10 and t-11 cut off halfway, and t-11's refusals before any `rm`.
- [strength] t-19 tests the hand-offs between tasks over the real scripts, and t-22 refuses a workdir that already exists, so the live check cannot empty a real one.

## Summary
Thorough, well-ordered plan with no blocking issue; settle the tool-versus-pinned-Go conflict and the `--wait 0` registration gap before execution, since each leaves a criterion unmet in a realistic case.
