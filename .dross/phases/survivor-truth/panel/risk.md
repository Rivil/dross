# survivor-truth — lens: risk

Facts checked against the tree, on go1.27.4, before drafting:

- **Block layout.** `case X:` with a multi-line body sits in no block. `case X: return y` shares its line with the body's block. An empty arm emits a zero-width, 0-statement block (`9.15,9.15 0 0`), which the line rule reads as a test gap. A one-line closure body is its own block (`19.20,19.34 1 0`) beside the enclosing call's (`19.2,19.18 1 1`). A column places every one of these correctly.
- **Gremlins' containment rule** (v0.6.0 `internal/coverage/profile.go`): inside lines always; a single-line block by inclusive columns; first line from StartCol to end of line; last line up to EndCol. Copying it exactly is what makes "no block" mean "gremlins can never build this mutant".
- **Line-keyed collapses that a column must break:** `mutantPos` (survivor/drain.go), `reported[file:line]` (cmd/survivor_drain.go, last writer wins and ignores the op), `posKey` and the `seen[Survivor]` set in `Classify` (verify/lifecycle.go), `site{file,line}` (verify/legsummary.go).
- **Store scan** (every Go acceptance placed against `go tool cover` blocks). On attribution-ceiling closure lines, 11 of 11 still hold an uncoverable mutant. Two of those lines also hold an in-block closure-body mutant that the acceptance silences today: writerfence.go:266 col 85 and :356 col 105. One ceiling entry that is not on a closure line, `c8caaa5f181b2a1d` (hooks.go `userSettingsPath`), is a plain test gap.
- **Guards near this work:** `assets/prompts/verify.md` is 14,989 of 15,000 bytes. `TestNoTestLost` pins `TestLocalReportlessFailureIsUnchanged` in tests_before.txt. `execExemptCeiling` is locked at 9.

```
Phase survivor-truth — 14 tasks across 5 waves

Wave 1
  t-1  Carry mutant columns from every report
       files:    internal/mutation/adapter.go, internal/mutation/gremlins.go,
                 internal/mutation/stryker.go, internal/mutation/sitecount.go,
                 internal/mutation/column_test.go (new)
       desc:     Add Mutant.Column (int, omitempty; 0 = not recorded), filled in gremlins' toReport
                 and Stryker's report() (Stryker.NET shares the decoder). Export
                 SitesOnLine(root, file, line), one file's operator sites with columns, reusing
                 CountSites' walk (operatorToken, siteOps) and pathfence containment.
       covers:   c-4, c-9
       contract: - gremlins payload with two CONDITIONALS_NEGATION on line 7 at columns 9 and 21 →
                   Surviving carries 9 and 21; dropping the copy fails TestGremlinsSurvivorsCarryColumns
                 - Stryker and Stryker.NET payloads → Column == location.start.column, for both the
                   Survived and the NoCoverage arm (one subtest each)
                 - payload with no "column" → Column 0, and the marshalled mutant has no Column key
                   (a 0 written out would later read as a real position)
                 - mergeInto, RePrefixGremlinsFiles, DropInapplicable and Stryker's rePrefixFiles keep
                   the column (one subtest each)
                 - SitesOnLine on `a < b && c < d` returns two columns for CONDITIONALS_BOUNDARY; on an
                   unparseable file or a ../ path it returns an error, never an empty "no sites"
       depends:  —

  t-2  Fail a local reportless gremlins leg
       files:    internal/mutation/launcher.go, internal/mutation/gremlins.go,
                 internal/mutation/remote_failure_test.go, internal/mutation/gremlins_failure_test.go,
                 internal/cmd/testdata/cli_surface/tests_before.txt
       desc:     reportlessExitFatal stops exempting local runs. The local text names gremlins, the
                 package and the code, and never says "remote" or wraps remote.ErrRemoteCommand. A
                 signal death (ExitCode -1) says killed. Attached remote errors name the package too.
                 TestLocalReportlessFailureIsUnchanged asserts the old rule: rename it and edit its
                 tests_before.txt row, or TestNoTestLost fails.
                 (Edits Run/launcher only; t-1 edits toReport in the same gremlins.go.)
       covers:   c-7
       contract: - local Run, tool exits 1, writes nothing, package ./internal/x → error holds
                   "./internal/x" and "exited 1", report is nil, Unmeasured is empty (red today: a skip)
                 - same, exit 0 → nil error and one UnmeasuredMissing entry
                   (TestGremlinsRunToleratesMissingReport stays green unedited)
                 - exit 1 WITH a readable report → measured, no error
                 - two packages, the second reportless at exit 1 → the leg fails; the first package's
                   kills are not returned as a score
                 - tool killed by SIGKILL, no report → fatal, text says killed, not "exited -1"
                 - the local error is not errors.Is(remote.ErrRemoteCommand) or remote.ErrTransport, so
                   verify does not grade it as an unreachable host
                 - canary on the tool's stdout reaches stderr and never the error text

  t-3  Refuse a Stryker leg with no config
       files:    internal/mutation/strykerscope_script.go, internal/mutation/strykerscope.go,
                 internal/mutation/stryker.go, internal/mutation/strykerscope_js_e2e_test.go,
                 internal/mutation/strykerscope_test.go
       desc:     The scope helper, running where stryker will run, checks cwd for any name in the
                 installed Stryker's SUPPORTED_CONFIG_FILE_NAMES (embedded list when core does not
                 export it) or an own `stryker` key in package.json. Neither → frame error code
                 "no-config", mapped to fixed prose: no Stryker config was found, add
                 stryker.config.json or run `npx stryker init`. scopePartition asks the helper even when
                 every file lies outside the Workdir (an empty list, marshalled [] not null).
       covers:   c-13
       contract: - project with no config and no package.json key → frame error "no-config", non-zero
                   exit; the leg's error says no config was found and how to add one, and strykerBuildCmd
                   is never called with `stryker run` (a recorder fails the test if it is)
                 - config {"testRunner":"command"} → verdicts returned, the tool launches
                 - package.json with "stryker": {} and no config file → not refused
                 - each of the 16 config names, dotted ones included → not refused (one subtest each;
                   a hardcoded partial list fails here)
                 - config without `mutate` → Stryker defaults as before; only the "no config" subtest of
                   TestStrykerScopeHelperFallsBackToStrykerDefaults flips
                 - config at the repo root while Workdir is web/ → refused: Stryker reads only its cwd
                 - leg whose every file is outside the Workdir, no config → refused, not passed unasked
                 - malformed config → still "config-load", never "no-config"

  t-4  Record a failed mutation run as failed
       files:    internal/verify/verify.go, internal/verify/legerror_test.go, internal/cmd/verify.go,
                 internal/cmd/verify_summary_test.go, internal/cmd/verify_prompt_test.go,
                 assets/prompts/verify.md, assets/prompts/_verify.mutation-error.md,
                 assets/testdata/prompt_instructions.txt, README.md
       desc:     Add MutationFailed = "failed". Skeleton precedence: measured > failed > out-of-scope >
                 unmeasurable > skipped. printVerifySummary gets its own line naming each failed tool.
                 verify.md has 11 spare bytes, so the failed-leg rules go in the mutation-error partial
                 and verify.md's two enum lists gain `failed` against an equal trim.
       covers:   c-5
       contract: - Skeleton over one errored leg → mutation_status "failed" (red today: "skipped")
                 - one errored leg + one leg with 0 mutants → "failed"
                 - one errored leg + a leg whose only mutants are out of scope → "failed", not
                   "out-of-scope"
                 - one errored leg + one measured leg → "measured", with the leg's error still in Legs
                 - no leg, and --skip-mutation → "skipped"; all files excluded → "skipped"
                 - the printed summary for the failed run names "gremlins" and holds neither
                   "no adapter ran" nor "skipped"
                 - markVerified history on a failed run reads "mutation failed"
                 - TestVerifyPromptNamesEveryMutationStatus lists MutationFailed, and
                   TestPromptByteBudget stays green for verify.md

  t-5  Refuse pass over a failed leg
       files:    internal/cmd/verify_finalize_gate.go (new), internal/cmd/verify_finalize_gate_test.go (new),
                 internal/cmd/verify.go
       desc:     finalizeVerify calls refuseFailedLegs beside refuseOrphanedAcceptances, for pass only.
                 Failed legs = the union of verify.toml's [[summary.leg]] errors and tests.json's
                 Languages[].Error, the latter only when both files carry the same generated_at. Ship and
                 phase complete inherit it through their auto-heal.
       covers:   c-6
       contract: - pass + one errored leg → refused, naming the tool, language and error; finalized stays
                   false and no telemetry event is written
                 - pass + errored typescript leg + cleanly measured go leg → refused the same way
                 - the error deleted from verify.toml but still in tests.json of the same run → refused
                 - tests.json from another run (different generated_at) with an error, verify.toml clean
                   → not refused
                 - tests.json present but unparseable → pass refused, naming the file (today the load
                   error is dropped)
                 - partial and fail over the same legs → recorded
                 - `dross ship` auto-heal over a pass with a failed leg → exits non-zero, pushes nothing

Wave 2 (depends t-1)
  t-6  Place coverage by column
       files:    internal/survivor/evidence.go, internal/survivor/placement_test.go (new),
                 internal/survivor/testdata/placement/placement.go (new),
                 internal/survivor/testdata/placement/placement_test.go (new),
                 internal/survivor/testdata/placement/legacy.cover.out (new)
       desc:     block keeps its columns. Add CoverageAtColumn and DeriveAt, using gremlins' containment
                 rule verbatim. Column 0 → line rule: any block touching the line is reachable, never
                 uncoverable, never ceiling-eligible. A column where the current source holds no site for
                 that op (SitesOnLine) is stale and falls back to the line rule. No-block counts as
                 uncoverable only when the tool also said NOT COVERED. Reword the no-block Why to cover
                 case conditions. CoverageAt/Derive stay until t-10 moves the last caller.
       covers:   c-1, c-2, c-3, c-9
       contract: - live `go test -coverprofile` over the fixture, mutant at the condition of
                     case r >= 'a':\n return …   → no coverage block, not killable
                     case r == '3': return …     → no coverage block although the body on that line ran
                     case r > 'A':  (empty arm)  → no coverage block although a zero-width block touches it
                     Reg(func() bool { return n > 3 }) with Reg run and the closure not → not covered, Why
                                                  says cover it, CeilingEligible false
                 - the same four verdicts from legacy.cover.out (go ≤1.26 layout: the arm's block opens at
                   the colon), so a host on an older toolchain places identically
                 - containment edges, one row each: StartCol-1 out, StartCol in, EndCol in, EndCol+1 out;
                   first line of a multi-line block past StartCol in; last line past EndCol out
                 - column 0 on the one-line arm, the empty arm and the closure line → never no-block, never
                   ceiling-eligible; column 0 on a line no block touches → no coverage block, as today
                 - a recorded column pointing at no operator (file edited since) on a line a block touches
                   → reachable, not uncoverable
                 - LIVED mutant (reportedNotCovered=false) in no block → Why never says accept it
                 - nil profile → unknown at any column
                 - a profile line with unparseable columns is skipped, never read as column 0
       depends:  t-1

  t-7  Keep columns through classification and records
       files:    internal/verify/lifecycle.go, internal/verify/verify.go,
                 internal/verify/column_test.go (new), internal/survivor/identity_test.go
       desc:     Add Column to Survivor, OutOfScopeMutant and SurvivorRecord (omitempty); include it in
                 posKey, Classify's dedup and undisposedSurvivors; FilterReport copies it onto dropped
                 rows. Identifier and every key derivation stay (file, op, text[, scope, ordinal]). Add the
                 one formatter both commands print through: Locate → "f:12:9 (OP)", "f:12 (OP)" at 0.
       covers:   c-4, c-8, c-9
       contract: - two same-op survivors on one line at columns 9 and 21 → Classify returns 2 records with
                   the SAME key; one acceptance moves both to accepted; a route moves both
                 - literal hex keys for one unscoped and one scoped survivor pinned in identity_test.go:
                   adding a column, or anything else, to the payload fails it
                 - every entry of the repo's .dross/survivors.toml whose text is still in its file resolves
                   to its recorded key on some line (all 712; the failure names the key)
                 - tests.json and verify.toml from before the field load, re-save byte-identically, and
                   classify as before
                 - a duplicate row (same file, line, column, op) still collapses to one
                 - a dropped out-of-scope mutant keeps its column; two columns → two [[survivor]] records
                 - a keyless record's close-out ack id stays file:line:op, so an ack recorded before this
                   phase still clears it
       depends:  t-1

Wave 3
  t-8  Print verify survivors with column and operator
       files:    internal/verify/verify.go, internal/verify/legsummary.go,
                 internal/verify/legsummary_test.go, internal/cmd/verify_summary_test.go
       desc:     Skeleton's three survivor findings and LegLines' survivor list go through Locate.
                 survivorLines lists one row per mutant instead of one per line, NOT COVERED judged per
                 mutant, sorted file/line/column/op; rows identical in all four fold to one with ×N.
       covers:   c-4
       contract: - two survivors on one line at columns 9 and 21 → two rows, two findings, both columns
                   and the operator present in each (red today: one row, no operator)
                 - one NOT COVERED and one LIVED on one line → only the first row says NOT COVERED
                 - two Stryker ConditionalExpression mutants at one position (true/false replacements) →
                   one row marked ×2, and unclassified_in_scope still counts 2
                 - column 0 → "file:line (OP)", no ":0" anywhere in stdout or verify.toml
                 - columns 9 and 21 sort numerically (a string sort puts 21 first)
       depends:  t-7

  t-9  Split verify's NOT COVERED by column
       files:    internal/verify/verify.go, internal/verify/notcovered_test.go,
                 internal/mutation/adapter.go, internal/cmd/verify.go,
                 internal/cmd/verify_notcovered_test.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt
       desc:     CoverageClassifier takes the column; profileClassifier uses DeriveAt. SplitNotCovered
                 stamps Mutant.Placement ("no-block" | "test-gap", omitted otherwise). finishVerify keeps
                 its first tests.json save BEFORE the profile build and saves again after stamping.
                 New serialized string field → its not_paths.txt row.
       covers:   c-1, c-2, c-3, c-9
       contract: - fixture copied into a temp module, report columns taken from SitesOnLine, real
                   notCoveredProfileFn (live go-cover), finishVerify → mutants_no_block counts the
                   body-arm, one-line-arm and empty-arm conditions; mutants_test_gap counts only the
                   closure body; "uncoverable" is printed over the first number alone
                 - the same run with columns stripped → the one-line arm, empty arm and closure are all
                   reachable; mutants_no_block drops to what no block touches
                 - TestNotCoveredSplitAgreesWithDrainDerive extended by column: verify and DeriveAt agree
                   on every row
                 - a profile seam that panics leaves a complete, loadable tests.json on disk (an hours-long
                   leg must not be lost to the split)
                 - no profile → no Placement stamped, counts unplaced
                 - removing the not_paths row fails TestEveryPathShapedFieldIsDeclared
       depends:  t-6, t-7

  t-12 Re-check closure-line acceptances
       files:    internal/survivor/ceiling_repo_test.go (new), internal/cmd/hooks_test.go,
                 internal/gate/writerfence_test.go, .dross/survivors.toml
       desc:     Repo audit: for each attribution-ceiling acceptance on a line holding or inside a func
                 literal, re-place its same-op sites (SitesOnLine + a compile-only -run=^$ profile) and fail
                 unless one sits in no block. Kill the closure-body mutants at writerfence.go:266 and :356.
                 Kill hooks.go userSettingsPath's err branch (HOME and CLAUDE_CONFIG_DIR empty) and retire
                 c8caaa5f181b2a1d with `dross survivor retire`. Drop "and closure bodies" from the
                 gremlins-attribution-ceiling category prose: it licenses the mistake c-3 fixes.
       covers:   c-10
       contract: - a synthetic store entry under the ceiling category on a closure-body-only line → the
                   audit fails naming its key; the same entry on a case-condition line passes
                 - the audit fails, never passes, when it matches zero entries or gets no profile
                 - flipping `a == "--files"` at writerfence.go:266, or at :356, fails a named
                   writerfence_test.go test
                 - userSettingsPath with HOME and CLAUDE_CONFIG_DIR empty → error; inverting `err != nil`
                   fails the test
                 - c8caaa5f181b2a1d is absent from the store, and every other key is still present
                 - TestRepoAcceptanceReasonsCiteRealTests stays green
       depends:  t-6

Wave 4
  t-10 Classify and print the drain by column
       files:    internal/survivor/drain.go, internal/survivor/evidence.go,
                 internal/cmd/survivor_drain.go, internal/cmd/survivor_drain_test.go,
                 internal/survivor/evidence_test.go
       desc:     RawMutant.Column; mutantPos and the `reported` map keyed by file, line, column AND op;
                 drain uses DeriveAt and Locate and sorts by column too. Delete line-only Derive and
                 CoverageAt, whose last caller this is, and move their tests over.
       covers:   c-1, c-2, c-3, c-4, c-9
       contract: - `survivor drain --report` over the placement fixture with live go-cover → the three case
                   conditions print "no coverage block", the closure prints "cover it", and the killable
                   count is 0
                 - same line, same op, column 9 NOT COVERED and column 21 LIVED → each keeps its own
                   evidence line (today one status overwrites the other)
                 - same line and column, two ops, one LIVED and one NOT COVERED → statuses not swapped
                   (red today: the key has no op)
                 - raw report with no columns → file:line rows, none ceiling-eligible or uncoverable where
                   a block touches the line
                 - TestDrainCeilingIsPerMutantNotPerFile keeps its name and passes with columns added to
                   its report
       depends:  t-6, t-7, t-9

  t-11 State what an acceptance covers
       files:    internal/cmd/survivor.go, internal/cmd/survivor_accept_columns_test.go (new),
                 internal/cmd/survivor_test.go
       desc:     parseLocation takes <file>:<line>[:<column>], since both commands now print that form.
                 accept prints every same-op column its key covers: columns and Placement from the current
                 phase's tests.json rows with the same key, else SitesOnLine with "placement unknown — no
                 recorded run". The column narrows nothing; the store record is unchanged. No new spawn.
       covers:   c-8, c-9
       contract: - accept f.go:12:9 and accept f.go:12 → byte-identical survivors.toml entries (red today:
                   the first parses as file "f.go:12", line 9)
                 - one line, column 9 no-block and column 21 test-gap → both columns printed with their own
                   placement, and the test gap is called out; the acceptance is still recorded
                 - no tests.json, or no row with that key → AST columns listed as placement unknown, never
                   uncoverable
                 - a recorded row with no column → "column not recorded", reachable
                 - route f.go:12:9 finds the entry route f.go:12 made and adds no second one
                 - f.go:12:x and f.go:12:0 → usage error, nothing written
                 - the exec-consent audit stays green: accept reaches no spawn
       depends:  t-1, t-9

  t-13 Rescore recorded results in memory
       files:    internal/verify/rescore.go (new), internal/verify/rescore_test.go (new),
                 internal/verify/verify.go
       desc:     Rescore(t, v, accepted, routed, id) runs ApplyLifecycle and a fresh Skeleton over the
                 recorded rows, takes from it unclassified_in_scope, [[survivor]] and the survivor
                 findings, and leaves every other field of v. Survivor findings are owned by prefix,
                 through constants Skeleton also writes with. It returns whether per-state counts moved
                 (in and out of scope) and whether any disposition moved. Verdict → pending and finalized
                 cleared only on a count move. The counts come from v as well as t.
       covers:   c-11
       contract: - accept 1 of 3 unclassified → unclassified_in_scope 2, that BLOCKING finding gone, verdict
                   pending, finalized false and finalized_at zero
                 - criterion status, tests and notes, criteria_* counts, mutation_score, killed, survived,
                   no_block, test_gap, measured_tree, generated_at and hand-written findings (prose that
                   mentions "survived" included) are deep-equal before and after
                 - nothing moved → t and v deep-equal, verdict pass and finalized true kept
                 - a survivor re-routed to another target (counts equal) → the NOTE names the new target,
                   the verdict stands
                 - t already rescored, v still old (a crash between the two writes) → still reports a
                   change and fixes v (red if only t's states are compared)
                 - findings written by an older dross ("f.go:12 (OP)", no column) are replaced, not
                   duplicated
                 - a retired acceptance brings its BLOCKING finding back
                 - a failed leg keeps its error, its finding and mutation_status; rescore never clears it
       depends:  t-8

Wave 5
  t-14 Add `dross verify rescore`
       files:    internal/cmd/verify_rescore.go (new), internal/cmd/verify_rescore_test.go (new),
                 internal/cmd/verify.go, cmd/dross/testdata/cli_tree.txt,
                 internal/cmd/testdata/cli_surface/verify.txt, README.md, docs/dross.1,
                 assets/prompts/_verify.drain.md, assets/testdata/prompt_instructions.txt
       desc:     Load → refuse → verify.Rescore → refresh stale-acceptance findings → write verify.toml,
                 then tests.json, each by temp file and rename. Refuse on: no tests.json or verify.toml, no
                 measured rows, differing generated_at, stale, malformed or unknown freshness
                 (verdictFreshness). markVerified sets current_phase_status only when the finalized phase
                 IS the current one. The drain partial sends accept/route to rescore, not to a full
                 `dross verify`.
       covers:   c-11, c-12
       contract: - accept, then rescore on an unchanged git tree → counts drop, stdout gives before → after,
                   and the run succeeds with the adapter, detach and profile seams set to fail the test if
                   called
                 - editing a .go file → refused naming the file; editing only .dross/survivors.toml or a
                   spec.toml → not refused
                 - each refusal (no tests.json, no verify.toml, --skip-mutation run, only a failed leg,
                   generated_at mismatch, no measured_tree, measured tree pruned) exits non-zero with its
                   own reason and leaves both files byte-identical
                 - rescore twice → the second leaves both files byte-identical and the verdict untouched
                 - the tests.json rename fails after verify.toml landed → non-zero exit, and a re-run
                   converges
                 - rescore + finalize of shipped phase A while B is current and executing → B's
                   current_phase_status is unchanged (red today: markVerified sets it unconditionally)
                 - a pass rescored to pending is refused by `dross ship` until finalized again
                 - stale cli_tree.txt or cli_surface/verify.txt fails its golden test
       depends:  t-13
```

Preconditions: none. Nothing here needs a before-X-check-Y gate. (t-3's e2e subtests need `internal/mutation/testdata/ts-project/node_modules`, and `requireScopeHelper` already refuses or skips without it.)

## Coverage

| criterion | tasks |
|---|---|
| c-1 | t-6 (rule, live go-cover), t-9 (verify), t-10 (drain) |
| c-2 | t-6, t-9 (counts), t-10 |
| c-3 | t-6, t-9, t-10 |
| c-4 | t-1 (data), t-7 (kept, formatter), t-8 (verify prints), t-10 (drain prints) |
| c-5 | t-4 |
| c-6 | t-5 |
| c-7 | t-2 |
| c-8 | t-7 (keys), t-11 (accept/route write the same key) |
| c-9 | t-6 (rule), t-1, t-7, t-9, t-10, t-11 |
| c-10 | t-12 |
| c-11 | t-13 (logic), t-14 (command) |
| c-12 | t-14 |
| c-13 | t-3 |

Locked decisions: acceptance_granularity → t-11 (same key, columns and placement printed), t-7 (one acceptance covers both columns). rescore_verdict → t-13 (count move → pending, else stands), t-14 (no-op writes nothing).

13/13 criteria covered.

## Judgment calls

- **Containment rule:** copy gremlins' inclusive-end rule, not a half-open span — the claim is "gremlins never builds it", so its own rule is the only one that cannot drift from that.
- **Stale columns:** fall back to the line rule when the source has no such operator at the column, not trust the column — `drain --report` reads old reports against today's tree, and a shifted column could otherwise mint a false "uncoverable".
- **No column and a covered line:** drop ceiling eligibility, not keep today's "accept it" — c-9 forbids calling it unkillable from the line alone.
- **LIVED mutant in no block:** treat as reachable, not uncoverable — the tool ran it, so the local block layout is what is wrong (an older Go on the host).
- **Placement source for `accept`:** read what verify recorded, not run a profile — a spawn there would put `accept` behind exec consent. The cost: a drain-only survivor prints "placement unknown".
- **tests.json saved twice in finishVerify:** rejected moving the single save after the profile build — a compile hang there would lose an hours-long leg.
- **Failed beats out-of-scope and unmeasurable:** rejected letting the other leg's status win — neither measured this phase, and the crash is the actionable fact.
- **c-6 reads both files:** rejected verify.toml alone — it is hand-edited in /dross-verify, so one deleted line would unlock pass.
- **Non-transport leg errors stay FLAG:** rejected making them BLOCKING — c-6's refusal already stops pass, and partial must remain recordable.
- **Detached legs that fail at collect still write nothing:** rejected recording "failed" there — the existing refusal (exitResultsFailed) already names it, and changing it risks overwriting a good record. If the judge reads c-5 as covering detached runs, it extends t-4.
- **No-config check inside the helper:** rejected a Go-side stat — the helper sees the remote or docker tree stryker will actually run in, including a config rsync filtered out.
- **`--reuse-report` is not refused for a missing config:** nothing launches, so c-13's "before any mutant runs" has nothing to guard.
- **Rescore refuses on unknown freshness:** rejected ship's warn-and-proceed — accept keys resolve from today's line text, so an unprovable tree can settle the wrong survivor.
- **Rescore with moved dispositions but equal counts:** rewrite the findings and keep the verdict, not write nothing — c-11 wants findings current, and the locked rule ties only the verdict to counts.
- **Finding ownership by prefix:** rejected a new `source` field — records already on disk have none, and it would add a serialized field. A verifier who rewords a seeded survivor finding but keeps its prefix loses the edit.
- **verify.toml written before tests.json:** rejected tests.json first — with the change test reading v as well, a crash between the two writes heals on re-run instead of reading as "nothing moved".
- **c-10 scope:** re-check only acceptances that claim attribution. The seam-body, tty and tiebreak entries sit in real count-0 blocks and never claimed otherwise; forcing kills there would break their locked no-ssh decision.
- **hooks.go `c8caaa5f181b2a1d`:** included though it is not on a closure line — the same scan proves it a false ceiling, and it costs one test.
- **Not taken:** profile keys match by path suffix, so a root-level `x.go` can read another directory's blocks; and an unreadable gremlins report after a non-zero exit is still a skip. Both exist today and no criterion names them.
