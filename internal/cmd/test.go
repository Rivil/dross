package cmd

// `dross test` — the one place dross runs this repo's test suite.
//
// Until this command, dross never ran `runtime.test_command` at all. It hashed
// it for consent (trust.go) and the prompts told the AGENT to type it into
// Bash. That left the consent gate covering a command nothing executed, and —
// the reason this phase exists — left no execution site to point at another
// machine. You cannot delegate a run that no code performs.
//
// So this is deliberately the whole surface: consent, selector, transport and
// exit status resolve here, and execute.md / quick.md / verify.md call this
// instead of interpolating the raw command. One site to gate, one site to
// delegate.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/consent"
	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/gitrun"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/testlane"
	"github.com/Rivil/dross/internal/treefp"
)

// Exit codes. They are a contract, not an implementation detail: a caller
// deciding whether to commit reacts differently to "your code is broken" and
// "the run never happened", and collapsing the two is how a dead transport
// gets read as a clean suite.
//
// The suite's OWN exit status is deliberately not propagated. A suite is free
// to exit 3, and a raw passthrough would make its status collide with the
// transport band below — after which the codes would mean nothing. Pass/fail
// is what a caller gates on; the detail is in the message.
const (
	// exitSuiteFailed: the suite ran and went red. Ordinary failure.
	exitSuiteFailed = 1
	// exitTransport: the run never happened — host unreachable, ssh refused,
	// stream died. Nothing was measured.
	exitTransport = 3
	// exitPartial: the connection held but the transfer did not complete, so
	// what ran (if anything) ran against an incomplete tree.
	exitPartial = 4
	// exitBadFileSet: the --files argv named a path outside this repository.
	// A caller mistake, not a configuration one — the file set was never
	// resolved and no lane ran. Kept apart from exitNothingMeasured because
	// the two send the reader to different files: this one to their own
	// command line, that one to project.toml.
	exitBadFileSet = 2
	// exitNothingMeasured: the file set was well-formed and matched no
	// declared lane, so the run would have measured nothing. Reported instead
	// of exiting 0, which is the false-green c-8 exists to prevent.
	exitNothingMeasured = 5
	// exitLaneRefused: at least one matched lane's command is untrusted or
	// stale on this machine, so that lane did not run. Distinct from a red
	// suite: the lane's code was never measured, and a caller that read this
	// as "your code is broken" would go looking for a bug that is not there.
	exitLaneRefused = 6
	// exitPrepareFailed: a matched lane's prepare or relate failed, so that
	// lane's test command never ran. Distinct from a red suite for the same
	// reason exitLaneRefused is: a bootstrap that failed measured nothing
	// about the code, and a caller that read this as "your tests are broken"
	// would go hunting a bug in code that was never executed.
	exitPrepareFailed = 7
	// exitToolchainMissing: a matched lane's toolchain is absent from every
	// machine that could have run it, so the lane did not spawn. Distinct from
	// a red suite for the sharpest version of the reason exitPrepareFailed is:
	// `pnpm: command not found` exits non-zero exactly like a failing test, and
	// a caller that read it as one would go hunting a bug in code no runner
	// ever loaded.
	exitToolchainMissing = 8
)

// exitRank orders the outcomes of a multi-lane run so the WORST one decides
// the run's status.
//
// The order is not severity-of-inconvenience, it is how badly each outcome
// misleads a caller who is deciding whether to commit:
//
//	transport (3) > partial (4) > prepare (7) > toolchain (8) > red (1) > refused (6) > nothing measured (5)
//
// Transport and partial outrank everything because they mean the tree that ran
// was not the tree on disk — any verdict from that run, green or red, is about
// something else. A failed prepare sits just under them and above red for a
// narrower version of the same reason: the lane it belongs to measured nothing,
// so reporting a neighbour's red would tell the user their code is broken while
// leaving the lane that never ran invisible. A missing toolchain sits directly
// under prepare and above red for that same reason once more — the lane never
// spawned — but below prepare, because a failed bootstrap is a fact about this
// repo's own line while an absent binary is a fact about the machines it was
// offered. Red outranks refused because a failing test is a fact about
// the code and an ungranted lane is a fact about this machine; reporting the
// consent problem while a suite is broken would send the user to `dross trust`
// and let them commit a red change once they got there. Nothing-measured is
// last because it only ever co-occurs as the absence of the others.
//
// A zero rank is success; unknown codes rank above it so an outcome added later
// cannot silently be swallowed by a green.
func exitRank(code int) int {
	switch code {
	case 0:
		return 0
	case exitTransport:
		return 7
	case exitPartial:
		return 6
	case exitPrepareFailed:
		return 5
	case exitToolchainMissing:
		return 4
	case exitSuiteFailed:
		return 3
	case exitLaneRefused:
		return 2
	case exitNothingMeasured:
		return 1
	}
	return 3
}

// worseOutcome keeps whichever of two lane results should decide the run.
//
// Worst-wins rather than first-wins or last-wins: with lanes running in
// declaration order, first-wins would let a lane's position in project.toml
// decide what the run reports, and last-wins would let a green lane declared
// after a red one mask it.
func worseOutcome(a, b error) error {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if exitRank(ExitCode(b)) > exitRank(ExitCode(a)) {
		return b
	}
	return a
}

// ExitCodeError carries the process exit status a failure should produce.
// main.go reads it through ExitCode; anything without one exits 1 as before.
type ExitCodeError struct {
	Code int
	Err  error
}

func (e *ExitCodeError) Error() string { return e.Err.Error() }
func (e *ExitCodeError) Unwrap() error { return e.Err }

// ExitCode maps an error to the process exit status. A nil error is 0, an
// untagged error is 1 — the behaviour every other command already had.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var ec *ExitCodeError
	if errors.As(err, &ec) {
		return ec.Code
	}
	return 1
}

// laneLookPath is this machine's binary resolver, and the local half of the
// per-lane locality decision.
//
// A seam for the same reason the spawn seams are: the rule it feeds — a lane
// whose toolchain is absent here does not spawn — can only be exercised from a
// test if the answer can be injected. Left as a direct lookup call, the rule
// would be reachable only on a machine that happened to be missing the binary,
// which is a rule nothing checks.
var laneLookPath = testlane.LookPath

// spawnLocal is the local-execution seam. Tests replace it to record the argv
// without running anything; production never reassigns it.
var spawnLocal = runLocalCommand

// runLocalCommand runs one shell command line in dir, streaming its output to
// the given writers as it arrives — testlane.RunLocal with no deadline.
func runLocalCommand(dir, line string, stdout, stderr io.Writer) error {
	return runLocalCommandCtx(context.Background(), dir, line, stdout, stderr)
}

// spawnLocalCtx is the same seam with a deadline. Tests replace it to record
// the argv and the cwd without running anything; production never reassigns it.
var spawnLocalCtx = runLocalCommandCtx

// runLocalCommandCtx is runLocalCommand with a cancellable context, added for
// the red-proof replay: an unbounded spawn there would turn a hung proof into a
// hung repoint, and a repoint that never returns is worse than one that refuses.
// The spawn itself is testlane.RunLocal, behind every consent check made here.
func runLocalCommandCtx(ctx context.Context, dir, line string, stdout, stderr io.Writer) error {
	return testlane.RunLocal(ctx, dir, line, stdout, stderr)
}

// testCommandLine appends a package/path selector to the consented command.
//
// With no selector the line is byte-identical to runtime.test_command — the
// string the user consented to. That identity matters: `dross test` with no
// arguments must be exactly what `dross trust` showed them, or the gate is
// approving one command and running another.
//
// Selector arguments are shell-quoted because the line goes to `sh -c`. The
// consented command is the user's own text and stays verbatim; the arguments
// come from an agent's argv and do not.
func testCommandLine(base string, selector []string) string {
	line := strings.TrimSpace(base)
	for _, s := range selector {
		line += " " + testlane.ShellQuote(s)
	}
	return line
}

// Test registers `dross test`.
func Test() *cobra.Command {
	var local, redProof bool
	var files []string
	var waitFlag string
	c := &cobra.Command{
		Use:   "test [selector...]",
		Short: "Run this repo's test suite",
		Long: "Runs runtime.test_command — the command `dross trust` consented to, and\n" +
			"nothing else. Trailing arguments are appended as a package/path selector,\n" +
			"so a targeted re-run after a fix costs a package rather than the suite.\n\n" +
			"--files <path> (repeatable) resolves the given repo-relative paths against\n" +
			"the declared [[runtime.test_lane]] blocks and runs only the lanes they hit.\n" +
			"A repo with no lanes ignores it and runs the whole suite, unchanged.\n\n" +
			"In a repo with lanes but no runtime.test_command, a bare `dross test` runs\n" +
			"every lane's own command, unscoped — that repo's whole suite.\n\n" +
			"--red-proof with --files <test path> runs those tests against HEAD's code:\n" +
			"a scratch copy of HEAD with only the named test files laid over it from the\n" +
			"working tree. A red there is proof the tests need the fix (exit 0) only when\n" +
			"a failure read from the output belongs to one of the named test files. Green\n" +
			"is not proof (exit 1), and neither is a build failure, a red only in tests\n" +
			"you did not name, or a red no failing test could be read from: those print\n" +
			"\"red at base, but not from the named tests: <first failing>\" and exit 1.\n" +
			"It never touches the working tree or the commit gate's records.\n\n" +
			"Every run's full output goes to a log under .dross/logs/, whose path is\n" +
			"printed before the first spawn and again at the end. On a terminal the\n" +
			"output also arrives live; anywhere else a summary prints at the end. The\n" +
			"exit status reports the suite, not the runner.",
		SilenceUsage: true,
		// Stated explicitly because this command has a subcommand now.
		// cobra's default arg policy refuses any positional on a command with
		// subcommands whose first argument names none of them — so the
		// selector, which is the whole point of the trailing arguments, would
		// come back as `unknown command "./internal/..."`. Declaring the
		// policy also makes the rule independent of where this command sits in
		// a tree, which the default is not.
		//
		// It does not weaken the `lane` verb: cobra resolves args[0] against
		// subcommands BEFORE any arg validation runs, so `dross test lane`
		// still reaches the subcommand.
		Args: cobra.ArbitraryArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			if err := refuseFilesWithSelector(files, args); err != nil {
				return err
			}
			root, err := FindRoot()
			if err != nil {
				return err
			}
			proj, err := project.Load(filepath.Join(root, project.File))
			if err != nil {
				return err
			}
			repoDir := filepath.Dir(root)
			// Opened here, written lazily: nothing reaches disk until the first
			// spawn's header, so every refusal below leaves no log behind.
			tr := openTestRun(repoDir)
			// Lanes are opt-in, and this is where that is enforced (locked
			// bare_test_run): with none declared, --files changes nothing and
			// the command runs runtime.test_command exactly as it always did.
			//
			// On the lane path the per-lane grants REPLACE requireExecConsent
			// rather than stacking on it. Stacking would make a lanes-only
			// repo — no runtime.test_command at all, which is the shape lanes
			// most exist to serve — refuse every lane run at a gate guarding a
			// command it never spawns. Each lane's own command still passes
			// through its own grant below, so nothing is ungated; the gate
			// just moved to the line that actually runs.
			// Parsed before any spawn, and threaded as a value from here on:
			// the cap is an argument of this run, not a mode the package is in.
			wait, err := parseTestWait(waitFlag)
			if err != nil {
				return err
			}
			// Ahead of every other branch, because none of them may run: each
			// one records against the working tree, and a red-proof measures a
			// different tree that must never be recorded as this one.
			if redProof {
				return runRedProof(tr, root, repoDir, proj, files, local, wait)
			}
			if len(files) > 0 && len(proj.Runtime.TestLane) > 0 {
				err := runTestLanes(tr, root, repoDir, proj, files, local, wait)
				tr.finish(err)
				return err
			}
			// A lanes-only repo has no runtime.test_command for a bare run to
			// run, so its bare run is every declared lane, unscoped (locked
			// full_run_source) — the one way such a repo measures its whole
			// tree. Where test_command is set the bare run below is untouched
			// (locked bare_test_run): it already is the whole suite.
			if len(files) == 0 && len(args) == 0 && strings.TrimSpace(proj.Runtime.TestCommand) == "" && len(proj.Runtime.TestLane) > 0 {
				green := startGreen(repoDir, true)
				err := runPlannedLanes(tr, root, repoDir, workTree(repoDir), proj, fullLanePlan(proj), local, wait, green.sites, &scopedRun{})
				tr.finish(err)
				green.finish(err)
				return err
			}
			// Before any spawn: a refusal that had already run the suite would
			// have done the thing it was refusing to authorize.
			if err := requireExecConsent(); err != nil {
				return err
			}
			// Selector-free, this is the whole suite (bare_test_run) — and in
			// a lane-less repo --files changes nothing about the line, so it
			// is the whole suite too. Only those runs vouch for a tree.
			green := startGreen(repoDir, len(args) == 0)
			line := testCommandLine(proj.Runtime.TestCommand, args)
			err = runTest(tr, root, repoDir, workTree(repoDir), proj.Project.Name, line, local, wait, green.sites)
			tr.finish(err)
			green.finish(err)
			return err
		},
	}
	c.Flags().BoolVar(&local, "local", false, "run on this machine even when a remote is granted")
	c.Flags().StringArrayVar(&files, "files", nil, "repo-relative path to resolve against the declared test lanes (repeatable)")
	c.Flags().BoolVar(&redProof, "red-proof", false, "run the --files test paths against HEAD's code instead of the working tree's; only a red from the named tests exits 0")
	c.Flags().StringVar(&waitFlag, "wait", defaultTestWait.String(), "how long to wait for a host held by a mutation leg before running alongside it (0 = at once)")
	c.AddCommand(testLane())
	return c
}

// refuseFilesWithSelector rejects the one combination that cannot mean
// anything coherent.
//
// A selector is APPENDED to the command line. A lane's command has to run
// byte-identically to the line its consent grant fingerprinted, so nothing may
// be appended to it — and silently dropping the positionals instead would run
// something narrower than the caller asked for while reporting success.
func refuseFilesWithSelector(files, args []string) error {
	if len(files) == 0 || len(args) == 0 {
		return nil
	}
	return fmt.Errorf(
		"--files and a positional selector cannot be combined (got --files %s and selector %s).\n\n"+
			"A selector is appended to the command line, but a lane's command must run\n"+
			"byte-identically to the line its consent grant fingerprinted, so nothing may\n"+
			"be appended to it.\n\n"+
			"Pick one:\n\n"+
			"    dross test --files %s\n"+
			"    dross test %s",
		strings.Join(files, " "), strings.Join(args, " "),
		strings.Join(files, " --files "), strings.Join(args, " "))
}

// runTestLanes resolves a file set against the declared lanes and runs the ones
// it hits.
//
// The resolution is not this function's any more — it is lanePlan's, next door
// in lane_plan.go, and by the first line here the lane match, the fence, the
// existence filter and the derived line are all data. What stayed behind is
// precisely the half preview must NOT inherit: the refusal policy. Every
// finding on the plan becomes an exit status here and a printed line there,
// from the same facts, which is the only arrangement in which the two cannot
// disagree about what would run.
func runTestLanes(tr *testRun, root, repoDir string, proj *project.Project, files []string, local bool, wait time.Duration) error {
	plan := lanePlan(repoDir, proj, files)
	if err := refuseLanePlan(tr, proj, plan); err != nil {
		return err
	}
	rec := startScoped(tr, repoDir, proj)
	err := runPlannedLanes(tr, root, repoDir, workTree(repoDir), proj, plan.Lanes, local, wait, rec.tree.sites, &rec.run)
	rec.finish(err)
	return err
}

// refuseLanePlan is the refusal policy a --files plan meets before anything
// spawns, shared by the working-tree run and the red-proof so the two refuse
// the same file sets the same way. A partial miss is not a refusal: it is said,
// and the matched lanes run.
func refuseLanePlan(tr *testRun, proj *project.Project, plan lanePlanResult) error {
	// Checked FIRST, and it poisons the whole set. Resolving the in-tree half
	// of a half-broken argv would report on a subset the caller never asked
	// for — and they would read the result as covering everything they listed.
	if len(plan.OutOfTree) > 0 {
		return &ExitCodeError{Code: exitBadFileSet, Err: fmt.Errorf(
			"refusing to run: these paths are OUTSIDE THIS REPOSITORY — %s\n\n"+
				"--files takes repo-relative paths. A lane's globs are written against the\n"+
				"repo, so a path from elsewhere can never match one; this is an argv problem,\n"+
				"not a lane-configuration problem. Nothing was resolved and no lane ran.",
			strings.Join(plan.OutOfTree, " "))}
	}

	if len(plan.Lanes) == 0 {
		// The whole reason c-8 exists. Exiting 0 here would report a green
		// run to a caller deciding whether to commit, having measured nothing
		// at all — which is worse than any red.
		return &ExitCodeError{Code: exitNothingMeasured, Err: fmt.Errorf(
			"refusing to report a run that measured nothing: no declared test lane matches %s\n\n"+
				"Declared lanes: %s\n\n"+
				"Either widen a lane's match globs (`dross test lane list`), or run the whole\n"+
				"suite with a bare `dross test`.",
			strings.Join(plan.Unmatched, " "), strings.Join(laneNames(proj), ", "))}
	}

	// A PARTIAL miss is reported and the matched lanes still run (locked
	// unmatched_files): a task that edited Go code and a README must not drag
	// in the full suite, but the README must not vanish from the transcript
	// either, or the run silently covers less than the caller listed.
	if len(plan.Unmatched) > 0 {
		tr.say("no lane matches: %s\n", strings.Join(plan.Unmatched, " "))
	}
	return nil
}

// runTree is the tree a run measures: the directory its lines spawn in on this
// machine, and how that tree reaches a granted host.
//
// It is apart from repoDir because the two stop being one directory for a
// red-proof. repoDir stays the repo's identity — the grants, the remote
// workdir and the host lock are keyed on it — while the tree is a scratch copy
// of HEAD that must reach the same host by the same push.
type runTree struct {
	dir  string
	sync func(tr *testRun, t remote.Target) error
}

// workTree is every ordinary run's tree: the working tree itself, pushed whole.
func workTree(repoDir string) runTree {
	return runTree{dir: repoDir, sync: func(tr *testRun, t remote.Target) error {
		return syncTreeTo(tr, t, repoDir)
	}}
}

// runPlannedLanes runs a set of planned lanes — the ones a --files set hit, or
// every lane unscoped for a lanes-only repo's bare run — each through its own
// grant, prepare, toolchain and locality path, and reports the worst outcome.
// What the vouching lanes among them measured lands in scoped. The lines spawn
// in tree; everything keyed on the repo reads repoDir.
func runPlannedLanes(tr *testRun, root, repoDir string, tree runTree, proj *project.Project, lanes []plannedLane, local bool, wait time.Duration, sites ranOn, scoped *scopedRun) error {
	// The fence ran inside the planner, over every lane, before any line was
	// derived. Its verdicts are read here in declaration order and the first
	// one refuses the whole run — which is exactly the property an in-loop
	// fence could not have, since it would discover a malformed lane with
	// earlier lanes already spawned.
	for _, pl := range lanes {
		if pl.FenceErr != nil {
			return pl.FenceErr
		}
	}

	// Consent is resolved for EVERY matched lane before any of them spawns, so
	// the transcript names every refusal up front rather than interleaving them
	// with test output, where a refusal scrolls past under a passing suite.
	var worst error
	runnable := make([]plannedLane, 0, len(lanes))
	for _, pl := range lanes {
		// Resolved against lane.Command, never against the derived line
		// (locked selector_consent). The grant covers the line the user was
		// shown and approved; the selector is machine-derived repo-relative
		// paths appended to it, exactly as testCommandLine already does for
		// `dross test <selector>` against runtime.test_command. Fingerprinting
		// the derived line instead would go stale on every new file set and
		// refuse practically every scoped run.
		state, cerr := consent.LaneConsented(localstore.GrantStore(root), repoDir, pl.lane.Name, consent.LaneLine(pl.lane))
		if cerr != nil {
			// Printed AND folded into the outcome. Returning it alone would
			// lose it whenever another lane goes red and outranks it, and a
			// consent problem the user never sees is one they never fix.
			refusal := consent.LaneRefusal(pl.lane, state, cerr)
			tr.say("%v\n\n", refusal)
			worst = worseOutcome(worst, &ExitCodeError{Code: exitLaneRefused, Err: refusal})
			continue
		}
		// A lane the plan left holding only build config stops here, ahead of
		// the probe and the sync, so it pays for no host. It is not in runnable,
		// which is what keeps it out of the miss count below: beside a lane that
		// measured something it is information, as a miss is.
		if !scoped.withhold(pl) {
			tr.say("selector miss: lane %q — build config is all that is left of its paths, and only a full run measures that\n", pl.lane.Name)
			continue
		}
		runnable = append(runnable, pl)
	}
	if len(runnable) == 0 {
		// Nothing spawns, and the status is the refusal. A run where every
		// lane was refused measured exactly as much as one that matched
		// nothing, and must not read as green. With no refusal to report,
		// every lane held only build config, and that is the same run.
		scoped.report(tr, proj.Runtime.TestExempt)
		if worst == nil {
			return nothingCollected()
		}
		return worst
	}

	// The locality half is keyed on matchedLane, which a plannedLane embeds:
	// the toolchain question is about the lane, not about the line it derived,
	// so it reads the same value it always did.
	matched := make([]matchedLane, 0, len(runnable))
	for _, pl := range runnable {
		matched = append(matched, pl.matchedLane)
	}

	// The host is chosen ONCE for the whole run, and the tree is pushed once.
	// Per-lane sync would re-push an unchanged tree for every lane, and — worse
	// — would make a mid-run transport failure look like it belonged to
	// whichever lane happened to be next.
	//
	// The tools go with it: the union of every runnable lane's toolchain,
	// deduped, asked as part of THIS probe. Two lanes needing `go` cost one
	// `command -v`, and no lane opens a connection of its own.
	_, pool, err := resolveTestTarget(tr, root, repoDir, local, laneToolUnion(runnableLanes(matched)))
	if err != nil {
		return err
	}

	// Where each lane runs, decided from the probe above and from this
	// machine, before anything spawns. The candidate list is empty whenever the
	// run is local anyway — including after a transport fallback, which is what
	// keeps a lane from blaming a toolchain on a host that never answered.
	//
	// The WHOLE pool, not the chosen host: a lane whose toolchain the chosen
	// host lacks goes to a candidate that has it rather than coming home for a
	// tool the pool holds (c-1).
	verdicts := laneLocality(matched, laneCandidatesOf(pool), laneLookPath)

	// A run whose lanes landed on more than one machine says so, once, before
	// any of them spawns. Without it the transcript reads exactly like a
	// single-host run, and two such runs' numbers are not comparable — the
	// hosts differ in cores and toolchain versions (c-4).
	if line := splitRunLine(runnable, verdicts); line != "" {
		tr.say("remote: %s\n", line)
	}

	// One target per host, looked up by the name the verdict carries. The map
	// is built from the pool rather than from the chosen target, because a
	// moved lane's host is a candidate the run did NOT choose.
	byHost := map[string]*remote.Target{}
	for _, c := range pool.Candidates {
		byHost[c.Target.Host] = c.Target
	}

	// The tree is pushed to every host a lane is actually going to, and to no
	// other. A run where every matched lane fell back has no use for any remote
	// copy, and paying for the transfer anyway is the cost c-4 exists to avoid —
	// but ONE remote-going lane is enough for its host, because that lane
	// measures the tree it finds and a stale one is the previous run's code.
	//
	// Each host is held ONCE for the whole run, before its sync, and released
	// after the last lane (locked suite_participation): one lock per host,
	// never one per lane, so two lanes on one host cannot wait on each other.
	var holds []*suiteHold
	defer func() {
		for _, h := range holds {
			if err := h.Release(); err != nil {
				fmt.Fprintf(os.Stderr, "warning: release the host lock: %v\n", err)
			}
		}
	}()
	for _, host := range plannedHosts(verdicts) {
		target, h, err := holdHostForSuite(root, repoDir, proj.Project.Name, *byHost[host], wait)
		if err != nil {
			return err
		}
		// Every line a lane sends to this host carries the run from here on.
		byHost[host] = &target
		if h != nil {
			holds = append(holds, h)
		}
		if err := tree.sync(tr, target); err != nil {
			return err
		}
	}

	// Misses are counted, never folded into worst. A lane that collected no
	// tests is not a verdict about the code — it is the absence of one — and
	// exitRank puts exitNothingMeasured above nil, so folding a single miss
	// through worseOutcome would fail a run whose other lanes all passed.
	misses := 0
	for i, pl := range runnable {
		// The locality verdict is applied BEFORE anything else this lane does.
		// A refused lane never reaches a selector question, and a fallback line
		// printed after the prepare or the header would be a transcript that
		// cannot be read as a sequence (c-2).
		if verdicts[i].Site == siteRefused {
			// Printed AND folded, exactly as a consent refusal is: returning it
			// alone would lose it the moment another lane goes red, and a
			// missing binary the user never sees is one they never install.
			//
			// NOT counted as a miss — a miss folds into exitNothingMeasured,
			// which ranks last, so a lane that could not run anywhere would sink
			// below the red it must outrank.
			tr.say("%v\n\n", verdicts[i].Err)
			worst = worseOutcome(worst, verdicts[i].Err)
			continue
		}
		if verdicts[i].Announce != "" {
			tr.say("%s\n", verdicts[i].Announce)
		}
		// nil is "here". Per lane, not per run: in one invocation a lane whose
		// tools one host has goes over ssh to THAT host while its neighbour
		// runs on another or locally, and each reports its own suite result
		// (c-3, c-1).
		var laneTarget *remote.Target
		if verdicts[i].Site == siteRemote {
			laneTarget = byHost[verdicts[i].Host]
		}
		if pl.ScopedToNothing {
			// The lane declares a selector and every path that selected it
			// has since been deleted, so there is nothing to scope the run
			// to (locked missing_paths). It does not spawn: `go test
			// ./gone/...` is a hard runner error, which would read as a
			// failing gate for code the task deliberately removed.
			//
			// The tree sync may already have spawned, and a run that ends on
			// this miss would otherwise summarise that segment as an
			// unrecognised tail under the miss line — the other miss arms'
			// reason, so their call.
			tr.dropLane()
			tr.say("selector miss: lane %q — every path matching it is gone, so its %s selector scoped to nothing\n",
				pl.lane.Name, pl.lane.Selector)
			misses++
			continue
		}
		// The header precedes the lane's own output, always. A transcript
		// where the header trailed the run cannot attribute a failure to a
		// runner, which is the entire point of printing it.
		//
		// It prints the line that is about to be SPAWNED, selector included —
		// the same string, not a second one built the same way. A header
		// showing lane.Command while a derived line ran would be a transcript
		// that lies about what was measured.
		// The prepare runs FIRST, and is announced first — after the tree
		// sync above and before this lane's own header, which is the order it
		// actually happens in. A transcript that showed the bootstrap after
		// the suite it bootstrapped could not be read as a sequence.
		//
		// Per lane, never batched and never deduplicated across lanes (locked
		// prepare_scope): idempotence is the declared contract, so a repeat is
		// the no-op the user promised, while a dedup cache would make a lane's
		// spawn set depend on which neighbours happened to match.
		if pl.lane.Prepare != "" {
			tr.say("lane %s prepare: %s\n", pl.lane.Name, pl.lane.Prepare)
			// Spawned through the same seams as the command, so it lands on
			// the same host and the same transport as the command it precedes
			// (locked prepare_locality). A lane that bootstrapped only on the
			// remote would measure different things depending on where it
			// landed.
			//
			// No selector is appended: the derived paths scope the suite, and
			// a bootstrap handed this file set's paths would be a different
			// command on every run.
			if err := runLanePrepare(tr, laneTarget, tree.dir, pl.lane); err != nil {
				// The lane's own command does NOT run. A bootstrap that failed
				// measured nothing about the code, and running the suite
				// anyway would report the consequence as a verdict.
				//
				// `continue`, not `return`: this lane is out, the run's other
				// lanes are untouched. And NOT counted as a miss — a miss
				// folds into exitNothingMeasured, which ranks LAST, so a run
				// where every prepare failed would report as having measured
				// nothing rather than as the bootstrap failure it is.
				worst = worseOutcome(worst, err)
				tr.laneDone(err)
				continue
			}
		}
		// A vouching lane has no line until relate answers, and relate needs
		// what the prepare built, so it runs here: after the prepare, on the
		// site the lane's own command is about to use.
		var rel testlane.Relation
		if pl.Relate != "" {
			tr.say("lane %s relate: %s\n", pl.lane.Name, pl.Relate)
			var err error
			if rel, err = runLaneRelate(tr, laneTarget, tree.dir, pl); err != nil {
				// A failed prepare's arm, for its reasons: the lane is out, the
				// other lanes are untouched, and a relate that could not answer
				// is not a miss. A miss says the paths have no test, and nothing
				// here knows that.
				worst = worseOutcome(worst, err)
				tr.laneDone(err)
				continue
			}
			scoped.note(rel)
			var ok bool
			pl.Line, pl.Selector, ok = laneBatchLine(pl.lane, rel.Tests)
			if !ok {
				// The lane's command with nothing appended is its whole suite,
				// which is the run this lane exists to avoid (locked
				// zero_test_scoped_run), so nothing spawns in its place.
				tr.dropLane()
				tr.say("selector miss: lane %q — relate named no test for %s\n",
					pl.lane.Name, strings.Join(pl.Asked, " "))
				misses++
				continue
			}
		}
		tr.say("lane %s: %s\n", pl.lane.Name, pl.Line)
		sites.add(laneTarget)
		err := runOneLane(tr, laneTarget, tree.dir, pl.lane, pl.Line)
		if code, miss := selectorMissCode(err, pl.lane.EmptyExit); miss {
			tr.dropLane()
			tr.say("selector miss: lane %q collected no tests for %s (exit %d)\n",
				pl.lane.Name, strings.Join(pl.Selector, " "), code)
			misses++
			continue
		}
		tr.laneDone(err)
		worst = worseOutcome(worst, err)
		scoped.settle(pl.lane, rel, err)
	}

	// Only when EVERY lane that got as far as a spawn decision was a miss. One
	// miss beside a green lane is information; a run where nothing collected
	// anything measured exactly as much as a run that matched no lane at all,
	// and must not read as green.
	//
	// Folded through worseOutcome rather than returned, so it cannot outrank a
	// consent refusal or a red lane that this run also produced — exitRank
	// already puts nothing-measured last for precisely that reason.
	if misses > 0 && misses == len(runnable) {
		worst = worseOutcome(worst, nothingCollected())
	}
	scoped.report(tr, proj.Runtime.TestExempt)
	return worst
}

// nothingCollected is the status of a run whose every matched lane got as far as
// a spawn decision and had nothing to measure.
func nothingCollected() error {
	return &ExitCodeError{Code: exitNothingMeasured, Err: fmt.Errorf(
		"refusing to report a run that measured nothing: every matched lane's selector collected no tests")}
}

// selectorMissCode reports whether a lane's failure was its runner saying "I
// collected no tests", and which declared code said so.
//
// Two guards, both load-bearing. With no declared codes there is no miss at
// all: without a declaration only the empty-selector filter can produce one
// (locked empty_detection), so a lane that never opted in keeps every non-zero
// status as the red suite it has always been. And only a suite failure is
// eligible — a transport failure or an incomplete transfer carries an exit code
// too, and a run that never happened must never be relabelled as one that found
// nothing.
//
// The output is never read. Matching a runner's wording would make dross track
// every framework's phrasing across every version of it, which is the inference
// empty_detection exists to forbid.
func selectorMissCode(err error, codes []int) (int, bool) {
	if err == nil || len(codes) == 0 || ExitCode(err) != exitSuiteFailed {
		return 0, false
	}
	var ec exitCoder
	if !errors.As(err, &ec) {
		return 0, false
	}
	for _, c := range codes {
		if c == ec.ExitCode() {
			return c, true
		}
	}
	return 0, false
}

// matchedLane pairs a lane with its index in project.toml, which is the key
// testlane.Selection.Matched records its paths under.
type matchedLane struct {
	index int
	lane  project.TestLane
}

// laneField is the project.toml key a lane's refusals name.
func laneField(name string) string {
	return fmt.Sprintf("runtime.test_lane[%s]", name)
}

// runOneLane runs one already-built lane line, here or on the already-synced
// host.
//
// The line arrives built rather than assembled here, and both transports get
// the same string: a lane whose selector reached only the local spawn would run
// scoped on this machine and whole on a remote, which is the same code
// measuring two different things depending on where it ran.
//
// The line is lane.Command with the lane's derived selector appended and
// shell-quoted — never a rewrite of the command itself. The consent
// fingerprint covers lane.Command, which is the string the grant was issued
// against and the string a refusal names (locked selector_consent).
func runOneLane(tr *testRun, target *remote.Target, repoDir string, lane project.TestLane, line string) error {
	if target == nil {
		tr.spawn(line, false)
		if err := spawnLocal(repoDir, line, tr.out, tr.out); err != nil {
			tr.failed()
			return &ExitCodeError{Code: exitSuiteFailed, Err: fmt.Errorf("test lane %q failed: %w", lane.Name, err)}
		}
		return nil
	}
	if err := runRemoteLine(tr, *target, line, false); err != nil {
		return err
	}
	return nil
}

// runLanePrepare spawns one lane's bootstrap line through the same two
// transports its command uses, and classifies a failure as exitPrepareFailed.
//
// The re-tag is what keeps a broken bootstrap from reading as broken code. Both
// arms needed it, and for different reasons: the local arm hard-codes
// exitSuiteFailed for anything spawnLocal returns, and the remote arm takes its
// code from remoteFailure, which spends exitSuiteFailed on a command that came
// back non-zero. Left alone, a prepare that failed would exit 1 on both — the
// exact collision the exit taxonomy exists to prevent, and the one a caller
// answers by going to look for a bug in code that never ran.
func runLanePrepare(tr *testRun, target *remote.Target, repoDir string, lane project.TestLane) error {
	if target == nil {
		tr.spawn(lane.Prepare, true)
		if err := spawnLocal(repoDir, lane.Prepare, tr.out, tr.out); err != nil {
			tr.failed()
			return prepareFailure(lane, err)
		}
		return nil
	}
	if err := runRemoteLine(tr, *target, lane.Prepare, true); err != nil {
		// Only a command-exit failure is re-tagged. An unreachable host and an
		// incomplete transfer are facts about the run rather than about the
		// prepare, and a transport failure relabelled as a bootstrap failure
		// would send the reader to a `make build` line that is perfectly fine.
		if ExitCode(err) != exitSuiteFailed {
			return err
		}
		return prepareFailure(lane, err)
	}
	return nil
}

// prepareFailure is the message a failed bootstrap produces.
//
// It names the lane AND the line, and it does not read as `test lane %q
// failed`: the two outcomes have to be distinguishable in a transcript, or the
// distinct exit code buys nothing for the person actually reading it.
func prepareFailure(lane project.TestLane, err error) error {
	return &ExitCodeError{Code: exitPrepareFailed, Err: fmt.Errorf(
		"test lane %q prepare failed, so its tests did not run — %s: %w", lane.Name, lane.Prepare, err)}
}

// laneNames is every declared lane's name, in declaration order, for a refusal
// that has to tell the user what they could have matched.
func laneNames(proj *project.Project) []string {
	names := make([]string, 0, len(proj.Runtime.TestLane))
	for _, lane := range proj.Runtime.TestLane {
		names = append(names, lane.Name)
	}
	return names
}

// spawnRemote is the remote-execution seam: a fully-built argv plus the script
// piped to its stdin, streamed the same way a local run is. Tests replace it to
// record what would have been spawned without touching a network.
//
// It is separate from internal/remote's own Exec because that one CAPTURES
// stdout — right for a probe, wrong for a suite whose output is the thing the
// caller is reading. internal/remote stays the argv builder; execution and
// streaming live here.
var spawnRemote = runRemoteCommand

// runRemoteCommand spawns a built remote argv, streaming output through —
// testlane.RunRemote, behind every consent check made here.
func runRemoteCommand(argv []string, stdin string, stdout, stderr io.Writer) error {
	return testlane.RunRemote(argv, stdin, stdout, stderr)
}

// testTarget resolves which machine this run happens on. A nil target means
// here.
//
// Remote is the default whenever a grant exists (locked remote_by_default): the
// point of granting a host is that runs leave the laptop, and an opt-in flag
// would leave the grant unused except when someone remembered it. --local is
// the escape for a remote that is down or a tree mid-edit.
func testTarget(root, repoDir string, local bool) ([]*remote.Target, error) {
	if local {
		return nil, nil
	}
	return localstore.ReadRemoteGrants(root, repoDir)
}

// resolveTestTarget picks the machine a run happens on, announcing a fallback.
//
// Extracted from runTest so a multi-lane run can choose the host ONCE and then
// push the tree once — with the choice fused into the run, every lane would
// re-probe and re-sync, and a lane that landed mid-outage would be reported as
// a different kind of failure from its neighbours.
//
// A nil target means here.
//
// tools is every binary the run's lanes need, asked ONCE as part of the probe
// this function already pays for. Riding the existing preflight rather than
// opening a second connection is what keeps c-4 true: one pass, before the
// sync, so no lane discovers a missing binary mid-run and a run where nothing
// can go remote never pays for the transfer. A caller with no lanes passes nil
// and the probe asks exactly what it asked before.
//
// The whole probed POOL comes back alongside the chosen target, because the
// per-lane decision is made from it — every reachable candidate and what each
// one lacks. Returning only the target would force the caller to re-probe, and
// returning only the chosen host's Missing would put every lane on that host or
// on this machine, which is the routing c-1 removes. It is empty whenever the
// target is nil: a host that was never reached told us nothing about its
// toolchain, and an empty Missing must never be read as "it has everything".
func resolveTestTarget(tr *testRun, root, repoDir string, local bool, tools []string) (*remote.Target, remotePool, error) {
	targets, err := testTarget(root, repoDir, local)
	if err != nil {
		return nil, remotePool{}, err
	}
	if len(targets) == 0 {
		return nil, remotePool{}, nil
	}
	// BEFORE the sync, not after. Probing after the tree is pushed discovers
	// an unreachable host having already paid for the transfer, and — worse —
	// a transport failure at that point is indistinguishable from the suite
	// itself dying.
	//
	// With more than one candidate this walks them in order and takes the
	// first that answers; with one it is exactly the previous behaviour.
	chosen, pool, perr := selectRemoteTarget(targets, tools)
	if perr != nil {
		return nil, remotePool{}, perr
	}
	if pool.Fallback {
		// Announced, never silent. A fallback the output does not mention
		// leaves a local result indistinguishable from a remote one, which is
		// the state that made `dross remote revoke` the workaround when
		// helicon was down.
		//
		// This is the TRANSPORT half of the c-5 split, and it keeps its wording
		// unchanged: the whole run comes home, once, and no lane prints a
		// toolchain line for a host that never answered.
		tr.say("remote: %s\n", pool.Why)
		return nil, remotePool{}, nil
	}
	return chosen, pool, nil
}

// runTest executes one test run over tree, here or on the granted host.
func runTest(tr *testRun, root, repoDir string, tree runTree, projectName, line string, local bool, wait time.Duration, sites ranOn) error {
	// nil tools: a whole-suite run has no lanes to derive a toolchain from, so
	// the probe asks exactly what it asked before this feature existed and the
	// lane-less transcript is unchanged.
	target, _, err := resolveTestTarget(tr, root, repoDir, local, nil)
	if err != nil {
		return err
	}
	sites.add(target)
	if target == nil {
		tr.spawn(line, false)
		if err := spawnLocal(tree.dir, line, tr.out, tr.out); err != nil {
			tr.failed()
			return &ExitCodeError{Code: exitSuiteFailed, Err: fmt.Errorf("test suite failed: %w", err)}
		}
		return nil
	}
	return runTestRemotely(tr, root, repoDir, tree, projectName, *target, line, wait)
}

// runTestRemotely pushes the tree, then runs the suite over ssh.
//
// The order is the correctness property, not a sequence of steps: running
// before the sync measures whatever the remote tree happened to hold, which is
// the previous run's code.
//
// The two legs are separate functions because a multi-lane run needs them
// apart: one sync for the tree, then one ssh per lane. Fused, every lane would
// re-push an unchanged checkout, and the wall-clock cost of lanes would scale
// with the number of lanes rather than with the code they cover.
//
// The host lock comes first — before the sync, because the sync is already
// work on the host — and is released after the suite, whatever it returned.
func runTestRemotely(tr *testRun, root, repoDir string, tree runTree, projectName string, t remote.Target, line string, wait time.Duration) error {
	t, h, err := holdHostForSuite(root, repoDir, projectName, t, wait)
	if err != nil {
		return err
	}
	if h != nil {
		defer func() {
			if err := h.Release(); err != nil {
				fmt.Fprintf(os.Stderr, "warning: release the host lock: %v\n", err)
			}
		}()
	}
	if err := tree.sync(tr, t); err != nil {
		return err
	}
	return runRemoteLine(tr, t, line, false)
}

// defaultTestWait is how long `dross test` waits for a host a mutation leg
// holds before running alongside it. Short: past the cap the suite runs
// alongside the leg anyway (slow, not wrong), so every minute spent waiting
// is dead time on the task gate — a minute absorbs a leg that is just
// finishing and no more. Lowered from 10m when another project's leg was
// seen holding a task gate for the whole cap only to run alongside after.
const defaultTestWait = 1 * time.Minute

// parseTestWait reads --wait. Refused before any spawn, naming the flag: a
// cap that did not parse must not become the default by accident.
func parseTestWait(s string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("--wait %q is not a duration (want e.g. 10m, 30s, or 0): %w", s, err)
	}
	if d < 0 {
		return 0, fmt.Errorf("--wait %q is negative — a wait cannot be less than 0", s)
	}
	return d, nil
}

// suiteHold is the part of a remote.Hold the suite run needs, carried as
// data so a test can stand one in. Its session has the host lock, or only keeps
// the suite registered.
type suiteHold struct {
	Outcome remote.HoldOutcome
	Other   remote.Holder
	Release func() error
}

// testHold is the host-lock seam for a suite run: remote.Acquire behind a
// var, so tests record the acquisition in sequence with the sync and the ssh.
var testHold = func(t remote.Target, ev remote.HoldEvents) (*suiteHold, error) {
	return asSuiteHold(remote.Acquire(t, ev))
}

// testRegister is the same seam for the session of a suite that goes on without
// the host lock.
var testRegister = func(t remote.Target, ev remote.HoldEvents) (*suiteHold, error) {
	return asSuiteHold(remote.Register(t, ev))
}

func asSuiteHold(h *remote.Hold, err error) (*suiteHold, error) {
	if err != nil {
		return nil, err
	}
	return &suiteHold{Outcome: h.Outcome, Other: h.Other, Release: h.Release}, nil
}

// suiteWarn is where the run's advisories go. A var so a test can pin that
// the in-flight warning is printed BEFORE the hold — a future-tense warning
// printed after the wait has resolved would be a lie.
var suiteWarn = func(msg string) { fmt.Fprintln(os.Stderr, msg) }

// holdHostForSuite takes the host lock for a suite run with a bounded wait. It
// returns the target the suite's lines go to, which names the run so that each of
// them registers it, and the session to release after the last one, nil when
// there is none.
//
// This is the locked suite_participation decision executed. The lock exists
// to keep mutation measurements honest; a suite run under load is slow, not
// wrong. So an expired wait — and a busy host under --wait 0, which is the
// same answer with a zero cap — SPAWNS ANYWAY, naming the holder, and exits
// with the suite's own code; no new code is ever minted for it. A host
// without flock is warned about once and the suite runs unlocked.
//
// Being registered is not optional in the same way: a toolchain change that
// cannot see the suite would swap the toolchain under it. The lines alone do not
// cover the sync or the time between two of them, so a suite that goes on
// without the lock keeps a session that only registers it. Where that session
// cannot be had, or the toolchain is still being changed, the suite does not
// start. Nor does it on a host that could not be reached at all, because the
// sync that follows could not reach it either. Without flock there is nothing to
// register with, and no change gets past that either.
//
// The in-flight warning is printed first, before the wait it describes.
func holdHostForSuite(root, repoDir, projectName string, t remote.Target, wait time.Duration) (remote.Target, *suiteHold, error) {
	if runs, rerr := localstore.ReadDetachedRuns(root, repoDir); rerr == nil {
		if w := inFlightRunWarning(runs, t, wait, askRunStatus); w != "" {
			suiteWarn(w)
		}
	}
	t.Lock = remote.LockSpec{
		Holder: remote.Holder{Project: projectName, RunID: "t-" + time.Now().UTC().Format("20060102-150405")},
		Wait:   remote.WaitPolicy{Max: wait},
	}
	ev := remote.HoldEvents{Log: os.Stderr, HeartbeatEvery: time.Minute}
	h, err := testHold(t, ev)
	var unlocked string
	switch {
	case err == nil:
		if h.Outcome == remote.Alongside {
			suiteWarn(alongsideLine(t.Host, wait, h.Other))
		}
		return t, h, nil
	case errors.Is(err, remote.ErrLockTool):
		suiteWarn(noLockLine(t.Host, err))
		return t, nil, nil
	case errors.Is(err, remote.ErrTransport):
		return t, nil, &ExitCodeError{Code: exitTransport, Err: fmt.Errorf(
			"could not reach %s to take the host lock — the suite did not run: %w", t.Host, err)}
	case errors.Is(err, remote.ErrToolchainChanging):
		return t, nil, suiteNotStarted(t.Host, err)
	case errors.Is(err, remote.ErrHostBusy):
		// The zero policy's answer for a held host: the same alongside path
		// as an expired wait, except that the refusal ended the session.
		var be *remote.BusyError
		var other remote.Holder
		if errors.As(err, &be) {
			other = be.Holder
		}
		unlocked = alongsideLine(t.Host, wait, other)
	default:
		// The lock could not be taken, or the run could not be registered,
		// which the error does not tell apart. Registering alone does: it needs
		// no lock, and what stopped the registration stops it again.
		unlocked = noLockLine(t.Host, err)
	}
	// Ahead of the line that says the suite is running, which it may yet not.
	if h, err = testRegister(t, ev); err != nil {
		return t, nil, suiteNotStarted(t.Host, err)
	}
	suiteWarn(unlocked)
	return t, h, nil
}

// suiteNotStarted is the refusal of a suite that a toolchain change could not
// see. Nothing was measured, which is what the transport's code says.
func suiteNotStarted(host string, err error) error {
	return &ExitCodeError{Code: exitTransport, Err: fmt.Errorf(
		"the suite did not run on %s, because it could not be registered there as a run that is using the toolchain: %w", host, err)}
}

// noLockLine is the one line a suite that runs without the host lock prints.
func noLockLine(host string, err error) string {
	return fmt.Sprintf("warning: the host lock on %s could not be taken (%v) — running the suite without it; see `dross remote bootstrap`", host, err)
}

// alongsideLine is the one line an expired wait prints. A stale holder gets its
// own wording: the run its record names is gone, so that run holds nothing.
func alongsideLine(host string, wait time.Duration, other remote.Holder) string {
	state := "still held by another run"
	switch {
	case other.IsZero():
	case other.Stale:
		state = "in use by " + other.Name()
	default:
		state = "still held by " + other.Name()
	}
	return fmt.Sprintf("warning: waited %s for the host lock on %s — %s; running alongside it, sharing the host's cores",
		wait, host, state)
}

// syncTreeTo pushes the tree at repoDir to the target. The argv builder
// validates the target and returns an error INSTEAD of an argv, so an unsafe
// host never reaches a shell.
//
// It is one rsync for an ordinary checkout and several for a linked worktree,
// whose .git has to be built for the host (remote.SyncSteps). The first one to
// fail ends the push, so the suite never runs on a half-pushed tree.
//
// filters are extra rsync filter rules for a tree that is not the working tree
// (see redProofSyncFilters). An ordinary sync passes none.
func syncTreeTo(tr *testRun, t remote.Target, repoDir string, filters ...string) error {
	root, err := filepath.Abs(repoDir)
	if err != nil {
		return err
	}
	// The in-flight warning used to live here; it now precedes the host lock
	// (holdHostForSuite), because it describes the wait that follows and a
	// warning printed after that wait resolved would be a lie.
	steps, cleanup, err := remote.SyncSteps(t, root, filters...)
	if err != nil {
		return err
	}
	// The exclude list and the staged .git are temp files rsync reads; they
	// must outlive every spawn and not outlive this call. Failing to remove
	// them does not change what the push did, so it is said and not returned.
	defer func() {
		if err := cleanup(); err != nil {
			suiteWarn("warning: " + err.Error())
		}
	}()
	for _, argv := range steps {
		tr.spawn(strings.Join(argv, " "), true)
		if err := spawnRemote(argv, "", tr.out, tr.out); err != nil {
			tr.failed()
			return remoteFailure("rsync", t.Host, err)
		}
	}
	return nil
}

// askRunStatus asks a recorded run's own host what has become of it.
func askRunStatus(r localstore.DetachedRun) (remote.RunStatus, error) {
	return detachStatus(remote.Target{Host: r.Host, Workdir: r.Workdir}, r.RunDir)
}

// inFlightRunWarning names the first recorded detached run that this suite will
// share the host with, and is empty when there is none. Only runs on the very
// host and workdir this sync is about to push to are looked at.
//
// A record is written at dispatch and stays until the run is collected, so it
// says running long after the run has ended. ask is therefore put to the host,
// and judgeRun decides as it does for `verify status`.
//
// The sync no longer destroys a detached run (SyncArgs protects the host's
// runs directory), and the suite now waits up to the cap for the leg to
// release the host before sharing its cores — a mutation leg's per-mutant
// timeouts are sized from an unloaded baseline. Said once, not refused.
// Under --wait 0 there is no wait to describe, and the old wording stands.
func inFlightRunWarning(runs []localstore.DetachedRun, t remote.Target, wait time.Duration, ask func(localstore.DetachedRun) (remote.RunStatus, error)) string {
	for _, r := range runs {
		if r.Host != t.Host || r.Workdir != t.Workdir {
			continue
		}
		switch r.State {
		case "running", "scheduled", "":
		default:
			continue
		}
		is := inFlightState(r, ask)
		if is == "" {
			continue
		}
		if wait == 0 {
			return fmt.Sprintf("warning: detached run %s (%s) %s — the sync leaves it alone, but this suite will compete with it for the host's cores",
				r.RunID, r.Phase, is)
		}
		return fmt.Sprintf("warning: detached run %s (%s) %s — the sync leaves it alone, and this suite will wait up to %s for it, then share the host's cores",
			r.RunID, r.Phase, is, wait)
	}
	return ""
}

// inFlightState is what a recorded run is doing on its host, as the end of "run
// <id>", and empty when it is over. What the host could not confirm is given as
// what was last recorded.
func inFlightState(r localstore.DetachedRun, ask func(localstore.DetachedRun) (remote.RunStatus, error)) string {
	st, err := ask(r)
	if err != nil {
		return fmt.Sprintf("was last recorded as %s on %s, which could not be asked about it", stateWord(r), r.Host)
	}
	switch judgeRun(r, st).outcome {
	case outcomeScheduled:
		return "is scheduled on " + r.Host
	case outcomeRunning:
		return "is running on " + r.Host
	case outcomeUnconfirmed:
		return fmt.Sprintf("was last recorded as %s on %s, which can't confirm that it still is", stateWord(r), r.Host)
	case outcomeDead:
		if st.GroupLeft {
			return "is dead on " + r.Host + ", but left a process running there"
		}
	}
	return ""
}

// stateWord is the state a run's record holds, told from its planned start where
// it names none.
func stateWord(r localstore.DetachedRun) string {
	if r.State != "" {
		return r.State
	}
	if r.Scheduled() {
		return "scheduled"
	}
	return "running"
}

// runRemoteLine runs one command line on the already-synced target.
func runRemoteLine(tr *testRun, t remote.Target, line string, aux bool) error {
	return runRemoteLineTee(tr, t, line, aux, nil)
}

// runRemoteLineTee is runRemoteLine with the line's stdout also written to tee,
// when there is one. Stderr stays out of it: ssh keeps the two apart, and a
// caller that reads what a line printed has asked for its stdout.
func runRemoteLineTee(tr *testRun, t remote.Target, line string, aux bool, tee io.Writer) error {
	ssh, err := remote.SSHArgs(t)
	if err != nil {
		return err
	}
	// The consented line runs under a shell on the far side too, so the
	// selector and the command mean there exactly what they mean here.
	script, err := remote.Script(t, []string{"sh", "-c", line})
	if err != nil {
		return err
	}
	tr.spawn(line+"  (on "+t.Host+")", aux)
	stdout := tr.out
	if tee != nil {
		stdout = io.MultiWriter(tr.out, tee)
	}
	if err := spawnRemote(ssh, script, stdout, tr.out); err != nil {
		tr.failed()
		return remoteFailure("ssh", t.Host, err)
	}
	return nil
}

// exitCoder is what both *exec.ExitError and a test double expose: the status
// the spawned process ended with. Matched as an interface rather than as the
// concrete type so this classification is reachable from a test without a live
// host — a rule about network failures that can only be exercised over a
// network is a rule nothing checks.
type exitCoder interface{ ExitCode() int }

// remoteFailure turns a spawn failure into a tagged error, keeping the two
// outcomes apart all the way to the exit code.
//
// They mean opposite things to whoever is deciding whether to commit. A red
// suite is information ABOUT THE CODE. An unreachable host is information about
// nothing — the run did not happen, nothing was measured, and treating it as a
// verdict is the false-green this whole seam exists to prevent.
//
// The message names which leg failed and on what host, because "command
// failed" sends the reader to the source when the answer is that a machine is
// down.
func remoteFailure(bin, host string, err error) error {
	var ec exitCoder
	if errors.As(err, &ec) {
		classified := remote.Classify(bin, host, ec.ExitCode())
		switch {
		case errors.Is(classified, remote.ErrPartial):
			// The connection held but the tree did not all arrive, so whatever
			// ran, ran against an incomplete checkout. Not a verdict either.
			return &ExitCodeError{Code: exitPartial, Err: fmt.Errorf("incomplete transfer to %s — the suite did not run against the full tree: %w", host, classified)}
		case errors.Is(classified, remote.ErrRemoteCommand):
			// The remote program spoke: this is the suite, and it is red.
			return &ExitCodeError{Code: exitSuiteFailed, Err: fmt.Errorf("test suite failed on %s: %w", host, classified)}
		default:
			return &ExitCodeError{Code: exitTransport, Err: fmt.Errorf("could not reach %s — the suite did not run: %w", host, classified)}
		}
	}
	// The local binary is missing or could not start: nothing ran on the
	// remote, which is a transport failure by any useful definition.
	return &ExitCodeError{Code: exitTransport, Err: fmt.Errorf("could not reach %s: remote %s did not start: %w: %v", host, bin, remote.ErrTransport, err)}
}

// ranOn collects the machines a run spawned its suite on, for the green
// record: "local", or a granted host's name. A nil set collects nothing.
type ranOn map[string]bool

func (r ranOn) add(t *remote.Target) {
	if r == nil {
		return
	}
	if t == nil {
		r["local"] = true
		return
	}
	r[t.Host] = true
}

func (r ranOn) String() string {
	names := make([]string, 0, len(r))
	for n := range r {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// greenStderr is where the green recorder's notes go; a test swaps it.
var greenStderr io.Writer = os.Stderr

// greenRecorder writes .dross/gate/green.json for a full run — the record the
// commit gate admits a commit against (green_run_definition). It fingerprints
// the tree before the suite spawns and again after a green: a tree that moved
// during the run was not the tree that went green, so nothing is recorded and
// one line names what moved — a suite that writes an untracked file would
// otherwise send the agent back to `dross test` forever. A red full run on the
// recorded tree clears the record, and any scoped record on that tree with it; a
// run that never happened (exit 3–8, a refusal) leaves both, since it measured
// nothing either way.
//
// It never changes the run's outcome: a recorder failure is one warning.
type greenRecorder struct {
	repoDir string
	before  string
	sites   ranOn
	active  bool
}

// startGreen fingerprints the tree when the run about to start can vouch for
// it: a full run, or (through startScoped) a run in a repo with a vouching lane.
// Outside a git work tree there is nothing a commit could be judged against,
// so it records nothing and says nothing.
func startGreen(repoDir string, vouches bool) *greenRecorder {
	r := &greenRecorder{repoDir: repoDir}
	if !vouches {
		return r
	}
	if out, err := gitrun.Trim(repoDir, "rev-parse", "--is-inside-work-tree"); err != nil || out != "true" {
		return r
	}
	tree, err := treefp.WorkingTree(repoDir)
	if err != nil {
		r.warn(err)
		return r
	}
	r.before, r.sites, r.active = tree, ranOn{}, true
	return r
}

func (r *greenRecorder) warn(err error) {
	fmt.Fprintf(greenStderr, "warning: dross test could not record this run for the commit gate: %v\n", err)
}

// finish records the run's verdict against the tree it measured.
func (r *greenRecorder) finish(runErr error) {
	if !r.active {
		return
	}
	switch {
	case runErr == nil:
		after, ok := r.settled()
		if !ok {
			return
		}
		if err := gatestate.SaveGreen(r.repoDir, gatestate.Green{Tree: after, At: time.Now().UTC(), Runner: r.sites.String()}); err != nil {
			r.warn(err)
		}
	case isRed(runErr):
		r.clearScoped()
		g, err := gatestate.LoadGreen(r.repoDir)
		if err != nil {
			r.warn(err)
			return
		}
		if g != nil && g.Tree == r.before {
			if err := gatestate.ClearGreen(r.repoDir); err != nil {
				r.warn(err)
			}
		}
	}
}

// settled fingerprints the tree after a green and reports whether it is still
// the tree the run started on. A tree that moved is named in one line.
func (r *greenRecorder) settled() (string, bool) {
	after, err := treefp.WorkingTree(r.repoDir)
	if err != nil {
		r.warn(err)
		return "", false
	}
	if after == r.before {
		return after, true
	}
	paths, err := treefp.Diff(r.repoDir, r.before, after)
	if err != nil {
		r.warn(err)
		return "", false
	}
	fmt.Fprintf(greenStderr, "dross test: green, but not recorded for the commit gate — these paths changed while the suite ran: %s\n",
		strings.Join(paths, " "))
	return "", false
}

// clearScoped removes a scoped record standing on the tree this run went red on.
// A record on another tree is about code this run did not measure.
func (r *greenRecorder) clearScoped() {
	s, err := gatestate.LoadScoped(r.repoDir)
	if err != nil {
		r.warn(err)
		return
	}
	if s == nil || s.Tree != r.before {
		return
	}
	if err := gatestate.ClearScoped(r.repoDir); err != nil {
		r.warn(err)
	}
}

// isRed reports whether err is a suite that ran and failed. An untagged error
// exits 1 too, and it is never a verdict about the code.
func isRed(err error) bool {
	var ec *ExitCodeError
	return errors.As(err, &ec) && ec.Code == exitSuiteFailed
}
