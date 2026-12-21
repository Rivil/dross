Phase reverify-changed-files — 8 tasks across 6 waves (lens: MVP)

The whole phase rests on one shape: each measured file gets a self-contained row (counts + the tree
it was measured at). Every later decision is "diff that row's own tree against now". Carried results
are expressed as an ordinary `verify.Tests` value that fresh results are merged into, so attached,
detached and skip runs share one merge and no second record format exists.

Wave 1
  t-1  Mutate and count only in-scope Go files
       files:    internal/mutation/gremlins_scope.go (new), internal/mutation/gremlins.go,
                 internal/mutationcfg/mutationcfg.go, internal/cmd/verify_eta.go,
                 internal/mutation/gremlins_scope_test.go (new), internal/mutationcfg/mutationcfg_test.go,
                 internal/cmd/verify_eta_test.go, internal/cmd/verify_eta_skip_test.go
       covers:   c-2, c-6
       depends:  -
       New `Gremlins.FilesOnly`, set by `mutationcfg.Configured` only. `Tuning.Gremlins`, which the drain
       uses, leaves it off, because the drain passes fake `<pkg>/drain.go` names and must stay whole-package.
       With it on, Run and DetachSteps keep only mutable files (`GremlinsMutates`: .go, not _test.go, not in a
       go-ignored dir), derive packages from those, and pass one `--exclude-files` regex: `/` (every
       subdirectory) plus `^<quoted name>$` for each sibling not in scope. A zero-coverage package keeps its
       NOT COVERED rows when FilesOnly is on. Collect gets a separate Unmeasured kind for "no report and no
       exit code", distinct from "exit 0, no mutants". The ETA counts sites from the same file list.
       contract:
         - scope {p/a.go} in a package holding a.go, b.go and sub/c.go: the regex in both Run's and DetachSteps'
           argv matches `b.go` and `sub/c.go` and not `a.go`; dropping either half fails the test
         - a sibling named `a.go.go`, and one with `.`, `+` or `(` in its name, is matched literally: removing
           QuoteMeta or an anchor excludes or keeps the wrong file and fails
         - a scope of only `p/a_test.go` produces no package and spawns nothing
         - scope {./p/a.go, ./p/sub/c.go}: c.go's mutants are counted once (today ./p's walk and ./p/sub both report them)
         - an in-scope file whose mutants are all NOT COVERED keeps them in Survived when FilesOnly is on;
           restoring the hasCoverage skip there loses them and fails. With FilesOnly off the package is still
           skipped (gremlins_test.go stays unedited)
         - the gremlins adapter from `Configured` has FilesOnly on and the one from `Tuning.Gremlins` has it off:
           turning it on for the drain fails mutationcfg_test
         - the ETA block for {p/a.go} states a.go's site count, not a.go+b.go's, on --detach and on --skip-mutation

  t-2  Compare trees and judge Go test edits
       files:    internal/treefp/treefp.go, internal/verify/gotestdiff.go (new),
                 internal/treefp/treefp_test.go, internal/verify/gotestdiff_test.go (new)
       covers:   c-1, c-4
       depends:  -
       treefp: `Changes between two trees` with added/modified/deleted status, `Blob(tree, path)`, and
       `Have(commit, tree)`. When the tree object is missing, Have rebuilds it from the commit minus the measured
       exemptions and accepts it only if the id matches. verify: pure `OnlyAddsGoTests(old, new)`. True when every
       old declaration and the file header are byte-identical and everything new is a plain function other than
       init/TestMain, or a named import.
       contract:
         - an added, an edited and a deleted path come back with three different statuses; folding added into modified fails
         - Have is true for a fresh clone where only the commit exists and the run measured a clean tree; it is false when
           the run measured uncommitted edits, and false for an unknown commit
         - adding `func TestNew` at the end, in the middle or with a new import → true
         - editing one line of an existing test, deleting a helper, changing a const, or changing a `//go:build` line → false
           (one subtest each)
         - adding `func init`, `func TestMain`, a method, a package var or a blank import → false (one subtest each);
           a brand-new file holding only test functions → true; a file that does not parse → false

Wave 2 (depends t-1)
  t-3  Record and show per-file results
       files:    internal/verify/filerecord.go (new), internal/verify/verify.go, internal/verify/legsummary.go,
                 internal/cmd/verify.go, internal/pathfence/fields.go, internal/pathfence/fields_test.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt,
                 internal/verify/filerecord_test.go (new), internal/cmd/verify_measured_test.go
       covers:   c-3, c-4, c-8
       depends:  t-1
       `LanguageRun.PerFile []FileResult`: file, the five counts, `carried`, raw hunks (range-capable legs only) and a
       shared `Stamp` (commit, tree, measured_at, measured_on, settings hash). One builder is used by RunScoped and by the
       collect path. A dispatched file with zero mutants gets a zero row; a file in an unreadable or unfinished package gets
       none. Also added: `LanguageRun.NotRemeasured`, `Tests.Retained []LanguageRun`, and a Stamp on SkippedFile for
       tool-reported exclusions. LegSummary gains `measured` and `carried` ("file @ tree"); LegLines prints both, plus the
       not-re-measured files. At this commit every row is fresh, so nothing is carried yet.
       contract:
         - an attached run over two files writes two rows whose counts sum to the leg's, each with the run's
           measured_tree; a collected run writes the dispatch record's tree, commit and dispatch time, not collect time
         - a constants-only file has a row of zeroes; a file whose package report was unreadable, or that left neither report
           nor exit code, has no row
         - a tests.json without the new fields loads, and re-saving it adds none of them
         - a leg with one fresh and one carried row: the summary and verify.toml's leg name each under the right heading, the
           carried one with its own tree. Swapping the lists or printing the run's tree fails
         - NotRemeasured names are printed as "changed, not re-measured"
         - --reuse-report rows carry no tree
         - TestEveryPathShapedFieldIsDeclared passes with each new field filed exactly once

Wave 3
  t-4  Plan what to carry and merge it
       files:    internal/verify/carry.go (new), internal/mutation/triggers.go (new),
                 internal/verify/carry_test.go (new), internal/mutation/triggers_test.go (new)
       covers:   c-1, c-3, c-4, c-9
       depends:  t-1, t-2, t-3
       Pure `PlanCarry` (tree access through an interface) returns the files to mutate, the per-leg reasons, and `carried`, a
       `*Tests` holding only carried rows, survivors, ranges and skips. `MergeCarried(fresh, carried, prior)` builds the final
       record. Any prior row left with neither a fresh nor a carried row goes to Retained, and the planner reads Languages
       and Retained alike. triggers.go holds the full-leg filenames and the per-tool test-file predicate. stryker-net is all
       or nothing.
       contract:
         - changed file → measured; unchanged → carried; new in scope → measured; its hunks differ on a Stryker leg
           although its content does not → measured
         - new Go test function: only that package's files with Survived>0 are measured. An edited or deleted test, or any
           change under its testdata/, measures all of that package's files and none of another package's
         - new *.spec.ts: the leg's files with survivors. An edited or deleted one: the whole leg
         - go.mod, go.sum and .gremlins.yaml force the Go leg only; package.json, each lockfile and a stryker config force the
           Stryker leg only; a changed [mutation.gremlins] hash forces Go only (table test, one row per name)
         - any other changed file is carried past and listed in NotRemeasured
         - each reason is distinct and forces every file: no earlier run, generated_at mismatch, measured_tree mismatch, no
           per-file rows, no tree, malformed tree id (git is never asked), tree gone, --full
         - carrying twice keeps the first run's tree and measured_at on the row
         - a Stryker-config-excluded skip is carried while the config is unchanged, so it does not relaunch the tool
         - merge: killed, survived, timeout, errors, not_covered, score and Surviving equal those of one full run over the same
           files; counting only the fresh half fails. Carried survivors are re-tagged in-hunk/inherited from today's scope
         - prior + failed fresh leg → an Error leg plus Retained rows, and planning from that record carries the same files;
           the same holds for a fresh run with no legs

  t-5  Judge survivors only on measured files
       files:    internal/survivor/stale.go, internal/cmd/survivor.go, internal/boardsync/disposition.go,
                 internal/survivor/stale_test.go, internal/cmd/survivor_stale_test.go,
                 internal/boardsync/disposition_test.go
       covers:   c-7, c-8
       depends:  t-3
       StaleAcceptancesAgainst takes the runs' observed keys plus the files they measured; "no longer reported" needs both.
       The measured set comes from PerFile rows in Languages and Retained, or from a legacy leg's Files when it has no rows.
       survivorDisposed needs the destination's row for the file, measured after the source run; legacy records keep today's rule.
       contract:
         - survivor package: StructuralOrphans returns a file-gone and a text-gone acceptance, and
           IsStructural(ReasonSurvivorGone) is false. Negating either half of stale.go:50 fails the test (deferred 13472582a31b3b6e)
         - an acceptance in z.go with one recorded run that measured only a.go is not listed by `survivor list --stale`; adding
           a row for z.go with no such survivor lists it
         - a key that appears only in Retained counts as observed
         - a destination run newer than the source run, whose row for the file is carried with an older measured_at, does not
           close the route; the same row with a newer measured_at does
         - a destination leg that lists the file but has no row for it closes nothing
         - TestStaleFindsAnOrphanedAcceptance and TestOutOfScopeSurvivorsCountAsObserved stay green unedited

Wave 4 (depends t-4)
  t-6  Re-verify only changed files, attached
       files:    internal/cmd/verify_carry.go (new), internal/cmd/verify.go, internal/cmd/verify_eta.go,
                 cmd/dross/testdata/cli_tree.txt, internal/cmd/verify_carry_test.go (new),
                 internal/cmd/verify_eta_skip_test.go, internal/cmd/verify_eta_stryker_test.go,
                 internal/cmd/verify_timing_test.go, internal/cmd/verify_scoping_test.go
       covers:   c-1, c-3, c-4, c-6, c-9
       depends:  t-4
       Capture the tree, load both prior files, plan, print "re-measuring N file(s), carrying M" with any full reason, then
       run RunScoped over the planned files, merge and finishVerify. Nothing to measure: no adapter call; merge and write.
       Add `--full`. --skip-mutation plans with the adapters its ETA preview already resolves, prints the same block, and
       writes its usual skipped record with the prior rows in Retained. A partial Stryker leg prints no ETA and records no
       wall-time sample. --reuse-report makes the Stryker leg full. --detach still dispatches every file at this commit,
       so its record stays right until t-7.
       contract:
         - real git repo, two files, stub adapter recording its calls. Second verify with nothing changed: zero calls,
           generated_at and measured_tree are new, counts and survivors are the same, verdict is pending. After editing a.go:
           one call with a.go only
         - the same after the first run's verdict was set to fail and finalized
         - --full calls the adapter with both files and prints the reason; hand-changing verify.toml's generated_at does too
         - the N/M line and the ETA block come before the adapter call, and the site count is a.go's alone
         - --skip-mutation prints the same N/M line and block as the real run. A verify after it still carries b.go with its
           original tree. The same holds after a run whose leg returned an error
         - three partial re-verifies in a row leave b.go's tree at the first run's
         - editing [mutation.gremlins] timeout_coefficient re-measures both files, although MeasuredTree did not move
         - a re-verify of 1 of 2 TypeScript files prints "no ETA" and adds no leg sample to the timing store
         - cli_tree.txt has the --full row

Wave 5 (depends t-6)
  t-7  Dispatch and collect only changed files
       files:    internal/cmd/verify.go, internal/cmd/verify_carry.go, internal/localstore/store.go,
                 internal/pathfence/fields.go, internal/pathfence/fields_test.go,
                 internal/cmd/testdata/pathfence_scan/not_paths.txt,
                 internal/cmd/verify_carry_detach_test.go (new), internal/cmd/verify_detach_tree_test.go,
                 internal/localstore/detached_test.go
       covers:   c-1, c-4, c-5, c-6, c-9
       depends:  t-6
       --detach goes through the same plan. DetachedRun keeps the dispatched file list, the settings hash and the carried
       `Tests` (scope and gone files included) as one JSON string. Collect builds its steps and scope from those and calls
       MergeCarried; a record without them is collected as today. Nothing to measure writes the record locally, before the
       host check. The plan's tree is passed to dispatch, so the record cannot name a later one. A phase whose non-Go leg
       has files to re-measure is refused, naming that leg; one whose non-Go files all carry is accepted.
       contract:
         - edit a.go of two files and dispatch: the spawned script excludes b.go, and the N/M line and site count cover a.go only
         - collect yields a tests.json equal to an attached re-verify of the same tree with the same report, apart from
           timestamps, host and run id
         - between dispatch and collect: commit an edit to b.go, add a new in-scope c.go, and overwrite tests.json with another
           verify. The collected record still has b.go's dispatch-time counts and tree and no c.go row. Re-reading tests.json
           or rebuilding the scope at collect fails
         - --detach with nothing changed spawns and pushes nothing, needs no host, and rewrites the record; --detach --full
           dispatches both files
         - `verify status --cancel` and a failed collect leave tests.json byte-identical, and the next verify still carries b.go
         - a DetachedRun without the new fields collects through the rebuilt scope, as before
         - a dispatched file path in local.toml that climbs out of the repo is refused at collect before any file is touched
         - mixed Go/TS phase with an edited .ts: refused by name; with the .ts unchanged: collected with the TS rows carried

Wave 6 (depends t-6, t-7)
  t-8  Correct the verify prompts and README
       files:    assets/prompts/verify.md, assets/prompts/_verify.detached.md, assets/prompts/_verify.mutation-error.md,
                 README.md, internal/cmd/verify_prompt_test.go
       covers:   c-3, c-4, c-9
       depends:  t-6, t-7
       verify.md says a re-run carries unchanged files, `--full` overrides it, and each leg's `measured`/`carried` lists are kept
       as written. Remove the claim that --skip-mutation discards the other legs' measurements. Document --full in the README
       verify rows, and that same-package neighbours now come only from `dross survivor drain`.
       contract:
         - verify_prompt_test fails if verify.md does not name `--full`, or does not say to keep `measured` and `carried`
         - it fails if _verify.mutation-error.md still says skipping "discards what the other legs measured"
         - it fails if README's `dross verify <phase>` row lacks `--full`

## Coverage

- c-1 → t-2, t-4, t-6, t-7
- c-2 → t-1
- c-3 → t-3, t-4, t-6, t-8
- c-4 → t-2, t-3, t-4, t-6, t-7, t-8
- c-5 → t-7
- c-6 → t-1, t-6, t-7
- c-7 → t-5
- c-8 → t-3, t-5
- c-9 → t-4, t-6, t-7, t-8

## Judgment calls

- Diff each file against its own row's tree, not the last run's. Rejected a separate "last validated at" tree: the row's own tree is sound, idempotent, and needs no second field.
- Retained rows live in tests.json. Rejected a machine-local cache: c-9 has to hold in another clone, and tests.json already travels.
- The detach snapshot is a JSON string inside the DetachedRun record. Rejected a separate file: the record's own replace, cancel and clear then clean it up, with no new writer to register.
- Whole-package mode is the Gremlins zero value, and `Configured` opts in. Rejected changing the drain: its fake `drain.go` file names would otherwise exclude every real file.
- Exclude siblings by enumerating them. Rejected `--diff`: it marks mutants SKIPPED by changed line, not by file. Go's regexp has no negation, so "everything except a.go" cannot be written directly.
- Keep NOT COVERED rows on scoped runs. Rejected the zero-coverage skip: with one file in scope, an untested file would drop out as a clean pass. Cost: a package with no tests now gates instead of being skipped.
- Settings are hashed per leg from that tool's sub-table. Rejected hashing all of [mutation]: enabling another adapter would re-measure Go for nothing.
- Methods, vars, init and TestMain in a test file count as edits. Rejected "any added declaration": each can change what existing tests do.
- A partial Stryker leg states no ETA. Rejected a per-file rate: it needs a timing-store schema change, and a full-leg median would over-state a partial run.
- `survivor list --stale` trusts a legacy leg's Files as measured. Rejected rows-only: the command would go blind on every phase verified before this one. Residual risk: a legacy package that gremlins skipped was never recorded as such.
- measured_at for a detached row is the dispatch time, not collect time, so a route made while the run was going is not closed by it.
- Docs are one small task. Rejected dropping them: _verify.mutation-error.md and verify.md would state things that are no longer true.
- Survivor keys in a collected record are still resolved against the work tree at collect, as today. The carried set is fixed at dispatch, but an edit that shifts lines can still change a key. Rejected re-keying from the dispatch tree as beyond c-5's merge wording.

## Spec conflicts

1. c-1 vs Stryker.NET. The adapter passes no file scope; the whole project is mutated whatever files it is given (internal/mutation/stryker_net.go:94-103, argv at :168). "Mutates only the files that changed" cannot hold there. t-4 makes the leg all or nothing: no change carries everything, any change re-measures all of it.
2. c-5 vs mixed-language phases. Detach dispatches gremlins only (internal/cmd/verify.go:703-712), and collect builds a Go leg only (:1061-1072), so today the other language is missing from the record without a word. "The same record an attached re-verify would" cannot hold when a .ts file needs measuring. t-7 refuses that dispatch, which is a behaviour change for such repos.
3. per_file_record's "carrying also works from another clone". The measured tree leaves out .dross and ARCHITECTURE.md (internal/treefp/treefp.go:89), so it is never the tree of a commit and is not fetched. It works only when the run measured a clean tree, which t-2 rebuilds from measured_commit. A run over uncommitted edits falls to c-4's full run in another clone, and locally once git prunes the loose tree.
4. full_triggers' "[mutation] settings". .dross/ is outside the measured tree (same list), so a tree diff can never show this. It needs the recorded settings hash (t-3); implementable, but not from the tree alone.
5. c-2 vs a project's own gremlins `exclude-files`. In v0.6.0 the flag and the config share one viper key (cmd/unleash.go, internal/exclusion/rules.go), so passing the flag replaces the config's list. An in-scope file the config excluded would then be mutated. This repo has no such config, and go.mod has no YAML parser to merge one. Accepted as a limit here; the judge may want it asked.
6. c-2 vs the zero-coverage rule (internal/mutation/gremlins.go:362-370, 665-670). Not in the spec, but it must change with c-2, or narrowing to one untested file hides its survivors. See Judgment calls.
