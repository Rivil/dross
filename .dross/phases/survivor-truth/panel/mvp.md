# survivor-truth — mvp draft

```
Phase survivor-truth — 9 tasks across 3 waves

Wave 1
  t-1  Carry and print the mutant column
       files:    internal/mutation/adapter.go, internal/mutation/gremlins.go,
                 internal/mutation/stryker.go, internal/verify/verify.go,
                 internal/verify/lifecycle.go, internal/verify/legsummary.go,
                 internal/mutation/gremlins_test.go, internal/mutation/stryker_test.go,
                 internal/verify/legsummary_test.go, internal/verify/lifecycle_test.go,
                 internal/verify/verify_test.go, internal/survivor/identity_test.go,
                 internal/cmd/verify_summary_test.go
       desc:     Add `Column int` (omitempty) to mutation.Mutant, verify.OutOfScopeMutant and
                 verify.Survivor; fill it in the gremlins and stryker decoders (stryker-net shares
                 the latter) and through FilterReport. One exported helper, mutation.At(file, line,
                 col), renders file:line:col, or file:line when col is 0; LegLines and every Skeleton
                 survivor finding use it, one row per mutant, with its operator. posKey gains the
                 column. undisposedSurvivors still dedupes on file/line/op, so [[survivor]] close-out
                 records and their schema do not change. KeyFor / ResolveAt are not touched.
       covers:   c-4, c-8, c-9
       contract: - drop Column from the gremlins or stryker decoder and the decode test asserting
                   columns 9 and 21 for two NOT COVERED rows on line 20 fails
                 - collapse survivors by line again and the LegLines test expecting
                   `x.go:12:5 (A)` and `x.go:12:30 (A)` as two rows fails
                 - leave the column out of a Skeleton finding and the test that two same-line,
                   same-op survivors give two different BLOCKING texts fails
                 - render a 0 column as `x.go:12:0` and the columnless case wanting `x.go:12` fails
                 - put the column in the key and the golden test fails: literal keys copied from
                   today's survivors.toml (one unscoped, one occurrence-scoped) must still resolve
                 - ApplyLifecycle with one acceptance and two same-op columns on its line marks
                   both accepted; a key or posKey mismatch leaves one in-diff and fails
       depends:  —

  t-2  Place a survivor by its column
       files:    internal/survivor/evidence.go, internal/survivor/evidence_test.go,
                 internal/survivor/placement_live_test.go (new),
                 internal/survivor/testdata/placement/placement.go (new),
                 internal/survivor/testdata/placement/placement_test.go (new),
                 internal/cmd/survivor_drain.go, internal/cmd/verify.go,
                 internal/cmd/verify_notcovered_test.go
       desc:     Profile blocks keep start/end columns. CoverageAt and Derive take a column: with one,
                 the block holding (line, col) decides, half-open, so go-cover's zero-width block at an
                 empty arm's colon holds nothing. With column 0 the line rule stands, but Derive never
                 calls it CeilingEligible. The no-block Why names switch-case conditions as well as
                 declarations. The two cmd callers (and the one test caller) pass 0 here; t-7 wires
                 them. The fixture holds a case arm with a body, an empty arm, a one-line closure never
                 called inside a call that ran, and a comparison after a closure on its line.
       covers:   c-1, c-2, c-3, c-9
       contract: live `go test -coverprofile` over testdata/placement, columns found by source search:
                 - place by line and `case r >= 10:` (body ran) stops reading CoverageNoBlock
                 - count the empty arm's 0-statement block and `case r == 3:` reads as a test gap
                 - take the enclosing call's block for the closure and `xs[i] < xs[j]` reads covered or
                   ceiling-eligible instead of CoverageNotCovered (count 0)
                 - the same three answers hold for a profile built with -run=^$, the one verify uses
                 unit:
                 - a column-0 survivor on a line touched by any block (count 0, count 1, or zero-width)
                   must not be CoverageNoBlock or CeilingEligible; column 0 with no block on the line
                   stays CoverageNoBlock
       depends:  —

  t-3  Fail a local gremlins run with no report
       files:    internal/mutation/launcher.go, internal/mutation/gremlins.go,
                 internal/mutation/remote_failure_test.go, internal/mutation/gremlins_failure_test.go
       desc:     reportlessExitFatal stops returning nil for a local launcher: a non-zero exit gives a
                 locally worded error that does not wrap remote.ErrRemoteCommand. Run prefixes
                 `package <pkg>:` for local and remote, as Collect already does.
                 TestLocalReportlessFailureIsUnchanged is rewritten to the new rule.
       covers:   c-7
       contract: - restore the local early return and the test running Gremlins{Prefix: "false"} over
                   internal/x/y.go gets a nil error and fails; it needs `./internal/x` and `exited 1`
                 - make exit 0 fatal and TestGremlinsRunToleratesMissingReport (Prefix "true") fails
                 - word the local error as remote and the test that it names no host and is not
                   remote.ErrRemoteCommand or ErrTransport fails
                 - drop the package from the attached remote error and the remote case fails
       depends:  —

  t-4  Refuse a Stryker leg without config
       files:    internal/mutation/strykerscope.go, internal/mutation/stryker.go,
                 internal/mutation/strykerscope_test.go, internal/mutation/launcher_lock_test.go
       desc:     requireStrykerConfig looks in the leg's workdir for the 16 names Stryker supports
                 ([.]stryker.{conf,config}.{json,js,mjs,cjs}) or a package.json with a `stryker` key.
                 runRanges calls it after the static exclusions and the reuse arm and before
                 newLauncher, so nothing spawns, locks or syncs. Presence is the whole check;
                 testRunner is never read. Called through a seam var that TestMain parks beside
                 strykerScope, since the existing adapter tests run in config-less temp dirs.
       covers:   c-13
       contract: - remove the call and the test running Stryker over an empty dir, with a build seam that
                   fails the test if invoked, sees a spawn (local and Remote variants)
                 - the error must say no config was found, name the directory, and say how to add one
                   (`npx stryker init`); dropping either half fails the message test
                 - each of the 16 names alone, and a package.json `stryker` key alone, must pass; a
                   package.json without the key must not
                 - refuse `{"testRunner": "command"}` and the explicit-command-runner case fails
                 - look at the repo root instead of Workdir and the monorepo case (config in web/ only) fails
                 - park the seam in production and the test comparing the production var with
                   requireStrykerConfig (as the scope seam's test does) fails
       depends:  —

  t-5  Record failed legs and refuse pass
       files:    internal/verify/verify.go, internal/cmd/verify.go, assets/prompts/verify.md, README.md,
                 internal/verify/legerror_test.go, internal/cmd/verify_summary_test.go,
                 internal/cmd/verify_finish_test.go, internal/cmd/verify_prompt_test.go,
                 internal/cmd/score_surface_test.go
       desc:     New status MutationFailed = "failed": Skeleton sets it when a leg carries an Error and
                 the run is not `measured`, so it wins over unmeasurable and out-of-scope.
                 printVerifySummary gets a line naming each failed tool. finalizeVerify refuses `pass`
                 while any leg in tests.json has an Error, else (no tests.json) any [[summary.leg]] in
                 verify.toml, naming tool and error; partial and fail still record. Ship and phase
                 complete inherit it through their finalize heal. verify.md's status list and §3 verdict
                 rules, and README's status list, name `failed`.
       covers:   c-5, c-6
       contract: - one crashed gremlins leg: leave the status at skipped and the Skeleton test fails; the
                   summary must contain `failed` and `gremlins` and not `no adapter ran` or `skipped —`
                 - crashed stryker + gremlins report with 0 mutants, or with only out-of-scope mutants:
                   must be `failed`; crashed stryker + measured gremlins must stay `measured`
                 - no leg attempted (--skip-mutation, docs-only) must still read `skipped`
                 - finalize with verdict=pass, one clean leg and one failed leg: must error with the tool
                   and its error text and leave verify.toml unfinalized; partial must still record
                 - delete the error from verify.toml's [[summary.leg]] by hand and finalize must still
                   refuse from tests.json
                 - TestVerifyPromptNamesEveryMutationStatus, with the constant added, fails until
                   verify.md names it
       depends:  —

  t-6  Add `dross verify rescore`
       files:    internal/cmd/verify_rescore.go (new), internal/cmd/verify_rescore_test.go (new),
                 internal/cmd/verify.go, cmd/dross/testdata/cli_tree.txt,
                 internal/cmd/testdata/cli_surface/verify.txt, README.md,
                 assets/prompts/_verify.drain.md
       desc:     Load tests.json + verify.toml, gate on verdictFreshness, tally lifecycle states, run
                 ApplyLifecycle with today's accepts and routes, tally again. Same counts: print "nothing
                 changed", write nothing. Changed: save tests.json; in verify.toml replace only
                 unclassified_in_scope, [[survivor]] and the machine findings, set verdict pending and
                 clear finalized. Machine findings are the texts Skeleton derives from the
                 pre-rescore tests.json, plus appendStalenessNotes' two prefixes; every other finding,
                 each [[criterion]] and the rest of [summary] stay as written. No adapter or profile is
                 built. The drain partial says rescore, not re-run, after an accept or route.
       covers:   c-11, c-12
       contract: - accept one of two BLOCKING survivors, rescore: unclassified_in_scope 2→1, its BLOCKING
                   text gone, tests.json row `accepted`, verdict pending, finalized cleared; a rescore
                   that skips any one of those fails
                 - route one: its finding becomes the NOTE naming the target
                 - criterion status, tests and notes, criteria_* and a hand-added FLAG must be unchanged; a
                   re-skeleton that resets them to `unknown` fails
                 - rescore with the stores unchanged on a finalized pass: both files byte-identical, verdict
                   still pass and finalized
                 - edit a source file after the run: error names that file, both files byte-identical; no
                   tests.json: error says no results are recorded; a verdict with no measured tree:
                   refused, saying so
                 - configuredAdaptersFn and notCoveredProfileFn stubs that fail the test if called
                 - after a rescore, `verify finalize` with a new verdict records again
                 - cli_tree.txt and cli_surface/verify.txt goldens fail until the command is listed
       depends:  —

Wave 2
  t-7  Wire column placement into verify and drain (depends t-1, t-2)
       files:    internal/survivor/drain.go, internal/cmd/survivor_drain.go, internal/cmd/verify.go,
                 internal/verify/verify.go, internal/survivor/drain_test.go,
                 internal/cmd/survivor_drain_test.go, internal/cmd/verify_notcovered_test.go,
                 internal/verify/notcovered_test.go
       desc:     RawMutant and the raw-report NOT COVERED set carry the column; drainSurvivor passes it to
                 Classify and Derive, the `reported` map keys on file/line/col/op instead of file:line,
                 and the drain prints through mutation.At. CoverageClassifier.ClassifyNotCovered takes the
                 column and profileClassifier passes it on.
       covers:   c-1, c-2, c-3, c-4, c-9
       contract: end to end, copying testdata/placement into a temp module (a testdata/ path is dropped by
                 both commands' scope rule) with a recorded gremlins report, real profile seams:
                 - finishVerify writes mutants_no_block = the body-arm and empty-arm mutants and
                   mutants_test_gap = the closure mutant only; passing column 0 from the classifier
                   moves the empty arm into test_gap and fails
                 - `survivor drain --report` prints `coverage=no coverage block` for both arms and never
                   "killable", "coverage gap" or "attribution ceiling" beside them; for the closure it
                   prints `coverage=not covered` and "cover it"
                 - two mutants on one line, one LIVED and one NOT COVERED: two file:line:col entries, each
                   with its own verdict; the old file:line `reported` key makes one inherit the other's
                 - a report row with no column prints file:line, and verify leaves it out of
                   mutants_no_block when a block touches its line
                 - TestNotCoveredSplitAgreesWithDrainDerive gains columns, so verify and drain cannot split
       depends:  t-1, t-2

  t-8  Re-check closure-line ceiling acceptances (depends t-2)
       files:    internal/survivor/closure_accept_repo_test.go (new), .dross/survivors.toml,
                 internal/gate/writerfence_test.go
       desc:     Repo test: for each acceptance under an attribution-ceiling category
                 (gremlins-attribution-ceiling, gremlins-switch-case-ceiling, gremlins-switch-case,
                 host-lock-switch-case) whose line holds or closes a function literal, list that line's
                 sites of its operator (mutation.CountSites) and require one that a -run=^$ profile
                 places in no block. Correct the category prose, which calls closure bodies a ceiling.
                 Retire or re-reason what fails. Today's one-line set is 11 entries on 7 lines:
                 cmd/validate.go 121/127, project/patch.go 833/886/1148, gate/writerfence.go 266/356.
                 All keep a no-block mutant outside the closure; only writerfence also has one inside it
                 (`a == "--files"`). A named table pins that `dross test` without --files is refused.
       covers:   c-10
       contract: - an acceptance whose only mutant on the line is inside the closure body (synthetic store
                   over testdata/placement) is reported by the audit; an audit that places by line passes
                   it and fails this test
                 - the live survivors.toml must audit clean, and the audit must have checked at least the
                   seven lines above (an empty walk fails)
                 - negate `a == "--files"` at writerfence.go 266 or 356 and the named refusal case for
                   `dross test` fails
                 - TestRepoAcceptanceReasonsCiteRealTests stays green: the rewritten category prose cites tests that exist
       depends:  t-2

Wave 3
  t-9  Make accept say what it covers (depends t-7)
       files:    internal/cmd/survivor.go, internal/cmd/survivor_test.go, internal/mutation/adapter.go,
                 internal/verify/verify.go, internal/verify/notcovered_test.go, internal/cmd/verify.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       desc:     SplitNotCovered also stamps each NOT COVERED in-scope survivor's placement on a new
                 Mutant.Placement ("no coverage block" / "test gap"; empty when unplaced), and finishVerify
                 saves tests.json after the split. `survivor accept` finds the current phase's recorded
                 survivors with the resolved key and prints one line per column with its placement; a LIVED
                 one prints "reached by tests, not killed". With none recorded it says so and still
                 accepts. accept and route take file:line:col, since that is what verify now prints, and
                 ignore the column.
       covers:   c-8, c-4
       contract: - a line with a no-block mutant at col 9 and a test gap at col 40, same op: accept prints
                   both columns with their two placements and writes ONE [[accepted]] entry, whose key
                   equals the one written before this phase; printing only the first column fails
                 - saving tests.json before the split leaves Placement empty and the tests.json read-back
                   test fails
                 - `survivor accept a.go:12:9 --op X` must resolve a.go line 12; today's LastIndex parse
                   reads line 9 of file "a.go:12" and fails; `a.go:12` still works
                 - no recorded run: accept exits 0 and prints that no columns are recorded
                 - the not_paths.txt ledger test fails until mutation.Mutant.Placement is listed
       depends:  t-7
```

No task needs a `preconditions` entry: nothing here waits on state outside the tree.

## Coverage

- c-1 → t-2 (live fixture), t-7 (verify and drain surfaces)
- c-2 → t-2, t-7
- c-3 → t-2, t-7
- c-4 → t-1 (verify), t-7 (drain), t-9 (accept/route take the printed form)
- c-5 → t-5
- c-6 → t-5
- c-7 → t-3
- c-8 → t-1 (golden keys, two columns under one acceptance), t-9 (accept writes the same key)
- c-9 → t-1 (rendering), t-2 (placement), t-7 (surfaces)
- c-10 → t-8
- c-11 → t-6
- c-12 → t-6
- c-13 → t-4

Locked decisions: acceptance_granularity → t-9 (no survivors.toml schema change); rescore_verdict → t-6.

## Judgment calls

- Half-open column containment, no special case for 0-statement blocks. Rejected filtering on numStmt: go1.27.4 writes the empty arm as a zero-width block (`7.14,7.14 0 1`), which holds no column anyway.
- Kept `CeilingEligible` for a columned NOT COVERED mutant inside a block that ran. Rejected deleting it: that is the one real tool/profile disagreement left, and removing it adds churn no criterion asks for.
- t-2 changes Derive's signature with callers passing 0, and t-7 wires them. Rejected one task for both: it would cross three packages and bury the live-fixture proof.
- t-1 touches six source files. Rejected splitting decode from print: it is one int field, and half of it shows the user nothing.
- [[survivor]] close-out records stay one per file/line/op. Rejected adding a column: one acceptance clears the whole line, so a second record would only double the milestone check's count.
- `failed` beats `unmeasurable` and `out-of-scope`. Rejected `failed` only when no other leg reported: "no other leg measured anything" covers a leg that reported zero in-scope mutants.
- Finalize reads tests.json's legs first, verify.toml's only as fallback. Rejected verify.toml alone: it is hand-edited, and deleting one line would unlock pass.
- Stryker config check is a Go file check before the launcher. Rejected adding it to the node helper: that runs after the host lock and sync, is skipped for files outside the workdir, and needs node to test.
- Rescore lives in one cmd file over ApplyLifecycle and Skeleton. Rejected a new internal/verify API: nothing else would call it.
- Rescore finds machine findings by re-deriving them from the old tests.json. Rejected matching on text patterns: a hand-edited finding would be deleted by a loose match, and the spec keeps notes as written.
- Rescore refuses a run with no measured tree. Rejected warn-and-proceed (ship's legacy rule): c-12 turns on showing the code has not changed, and here it cannot.
- A rescore whose per-state counts match writes nothing, even if one accept was swapped for another. Rejected comparing per survivor: rescore_verdict is worded on counts.
- Accept reads placement recorded by verify, for the current phase. Rejected building a profile inside accept: that would spawn the toolchain and need exec consent on a command that has neither today.
- t-8 leaves a repo test behind. Rejected a one-off check: later edits to those lines would move mutants with nothing to notice.
- Left out: any bulk clean-up of the other ~450 ceiling acceptances, a stryker coverage placement, and a rescore telemetry event. No criterion asks for them.
