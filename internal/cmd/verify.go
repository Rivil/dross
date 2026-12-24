package cmd

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/boardsync"
	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/deferred"
	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationcfg"
	"github.com/Rivil/dross/internal/mutationtiming"
	"github.com/Rivil/dross/internal/notify"
	"github.com/Rivil/dross/internal/pathfence"
	"github.com/Rivil/dross/internal/phase"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/runlog"
	"github.com/Rivil/dross/internal/stack"
	"github.com/Rivil/dross/internal/state"
	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/telemetry"
	"github.com/Rivil/dross/internal/testlane"
	"github.com/Rivil/dross/internal/treefp"
	"github.com/Rivil/dross/internal/verify"
)

// Verify registers `dross verify <phase>`.
//
// What this command does (mechanical only — LLM does criterion mapping):
//  1. Read project.toml; with a vouching lane, refuse a HEAD tree no full green ran on
//  2. Read phases/<id>/spec.toml + phases/<id>/changes.json
//  3. Group touched files by language
//  4. For each language with an adapter: run mutation testing over the files
//     that changed since an earlier run measured them, or over all with --full.
//     A detached run that died or failed counts as one, for the files it finished
//  5. Aggregate into tests.json, with the earlier results of the other files
//  6. Write a verify.toml skeleton (verdict = pending) for /dross-verify
//     to fill in criterion-to-test mappings + final verdict.
func Verify() *cobra.Command {
	var skipMutation bool
	var detach bool
	var noWait bool
	var detachAt string
	var reuseReport bool
	var baseOverride string
	var full bool
	c := &cobra.Command{
		Use:   "verify <phase-id>",
		Short: "Run mutation testing per language and write tests.json + verify.toml skeleton",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			// First, before any I/O. verify is the command that actually spawns
			// the suite (configuredAdapters -> gremlins -> the repo's go test), so
			// a refusal that had already written tests.json would have done the
			// work it was declining to authorize.
			if err := requireExecConsent(); err != nil {
				return err
			}
			phaseID := args[0]
			// A flag pair with no coherent meaning, refused before any I/O:
			// a detached run waits on the host by design (there is no session
			// to hold), so "do not wait" has nothing to apply to.
			if noWait && detach {
				return errors.New("--no-wait with --detach: a detached run waits for the host by design; drop one of the two")
			}
			// Likewise: one asks for every file to be measured now, the other to
			// take what some earlier run measured.
			if full && reuseReport {
				return errors.New("--full with --reuse-report: a reused report is a leg that is not measured again; drop one of the two")
			}
			var startAt time.Time
			if detach {
				if skipMutation {
					return errors.New("--skip-mutation with --detach: nothing runs under --skip-mutation, so there is nothing to start on a host; drop one of the two")
				}
				if reuseReport {
					// No adapter is needed to refuse the pair, and none is built.
					return applyReuseReport(nil, false, true)
				}
				var err error
				if startAt, err = parseDetachAt(detachAt, time.Now()); err != nil {
					return err
				}
			}
			// The attached leg's lock policy (locked attached_busy_policy):
			// wait for the host, unless told to refuse instead.
			wait := remote.Forever
			if noWait {
				wait = remote.WaitPolicy{}
			}
			root, err := FindRoot()
			if err != nil {
				return err
			}
			// Held from here until this run returns, success or error — before
			// the tree capture and before a detached push — so `dross phase
			// insert` and `dross phase create` refuse for this run's whole life
			// (locked verify_in_flight). The lock dies with the process, so a
			// killed verify leaves nothing that reads as running. A marker that
			// cannot be taken costs only that protection, never the run.
			if release, herr := gatestate.HoldVerify(filepath.Dir(root), phaseID); herr != nil {
				fmt.Fprintf(os.Stderr, "warning: could not mark the verify of %s as running (%v); a phase insert or create will not see it\n", phaseID, herr)
			} else {
				defer release()
			}
			proj, err := project.Load(filepath.Join(root, project.File))
			if err != nil {
				return err
			}
			if detach {
				// dispatchPlanned checks this too, but by then a host has been asked
				// about the recorded run, and the granted one has been probed.
				if err := notify.RefuseRepoChannels(filepath.Dir(root)); err != nil {
					return err
				}
			}
			// On the path every flag shares, so --detach and --skip-mutation
			// take this check too, and before the phase is read, so no adapter
			// is built and no tree pushed for a run it would refuse.
			if err := requireFullGreen(proj, filepath.Dir(root)); err != nil {
				return err
			}
			specPath := filepath.Join(phase.Dir(root, phaseID), "spec.toml")
			spec, err := phase.LoadSpec(specPath)
			if err != nil {
				return fmt.Errorf("read spec: %w (run /dross-spec first)", err)
			}

			changesPath := changes.FilePath(root, phaseID)
			ch, err := changes.Load(changesPath, phaseID)
			if err != nil {
				return err
			}
			filesByTask := map[string][]string{}
			for taskID, rec := range ch.Tasks {
				filesByTask[taskID] = rec.Files
			}
			recorded := verify.FilesFromChanges(filesByTask)

			// Scoping is unconditional — there is no flag for it. It is a
			// correctness fix, not a mode: without it a survivor in an
			// untouched file of the same package gates this phase, and a
			// neighbour's kills inflate its score.
			scope, err := phaseScope(filepath.Dir(root),
				scopeBase{Branch: ch.Base, ForkPoint: ch.BaseCommit, Override: baseOverride}, recorded)
			if err != nil {
				return err
			}

			// The UNION is what gets mutated, not just the recorded files. A
			// file git saw change but no task recorded would otherwise never
			// be mutated at all, so its survivors could not gate anything —
			// the same escape hatch this phase closes on the attribution side.
			// Widening happens here, at dispatch; the post-Report filter never
			// narrows it back.
			candidates, err := containScope(filepath.Dir(root), scope)
			if err != nil {
				return err
			}
			files, gone := mutationCandidates(candidates)
			if len(files) == 0 && len(gone) == 0 {
				Print("verify: no changes recorded for this phase and nothing changed since the base.")
				Print("Run /dross-execute first, or record changes manually with `dross changes record`.")
				return nil
			}

			repoDir := filepath.Dir(root)
			// The tree is taken BEFORE the run, so the verdict names what the
			// run measured: an edit made while a long leg runs lands after the
			// capture and reads as a change since, never as measured. The plan is
			// made against this capture too, so a file it carries is unchanged in
			// the tree the record names.
			measured, err := captureMeasuredTree(repoDir)
			if err != nil {
				return err
			}
			settings := verify.SettingsFingerprints(proj.Mutation)
			// A run that measures nothing reuses nothing either.
			var earlier *recordedRun
			if !skipMutation {
				earlier = readRecordedRun(root, phaseID, detach, full)
			}
			run, err := planMeasureRun(proj, root, phaseID, verify.CarryInput{
				Salvaged: earlier.results(),
				Tree:     measured.Tree,
				Files:    files,
				Scope:    scope,
				Settings: settings,
				Full:     full,
			}, reuseReport)
			if err != nil {
				return err
			}
			run.recorded = earlier
			if detach {
				if len(run.measure()) > 0 || len(run.carry()) == 0 {
					return detachVerify(proj, root, phaseID, run, dispatchedWith{
						measured: measured, scope: scope, settings: settings, gone: gone, startAt: startAt,
					})
				}
				Print("verify: nothing has to be measured, so nothing is dispatched and the record is written here")
			}
			launch := !skipMutation && len(run.measure()) > 0

			// With nothing to measure the plan's own adapters stand in: the files
			// left only have to be recorded as skipped, so no host is asked for.
			adapters, tuning, handed := run.adapters, mutationTuning{}, run.files
			if skipMutation {
				handed = files
			}
			if launch || skipMutation {
				// A refusal or an unreachable remote aborts HERE, before
				// RunMeasured — so neither tests.json nor verify.toml is written,
				// and the run never falls back to a local-only adapter list.
				adapters, tuning, err = configuredAdaptersFn(proj, root, skipMutation, phaseID, wait)
				if err != nil {
					return err
				}
			}
			if reuseReport {
				if err := applyReuseReport(adapters, skipMutation, false); err != nil {
					return err
				}
			}

			if tuning.FellBackFrom != "" {
				// Announced before the run, not buried in the artefact. The
				// operator watching this decides whether to wait for the host.
				Printf("remote: %s\n", tuning.FallbackWhy)
			}
			run.print()
			legsDone := func() {}
			switch {
			case launch:
				sweepOwed(root, tuning.Target)
				g := announceGremlinsETA(repoDir, handed, adapters)
				announceStrykerETAs(repoDir, handed, adapters, run.partialLegs(), g != nil)
				useMeasuredSource(adapters, repoDir, measured)
				legsDone = streamLegs(repoDir, phaseID, adapters)
			case skipMutation && len(run.measure()) > 0:
				previewGremlinsETA(proj, root, phaseID, wait, run.files)
			}
			t, err := verify.RunMeasured(phaseID, handed, adapters, scope, verify.Origin{
				Commit:   measured.Commit,
				Tree:     measured.Tree,
				Settings: settings,
			})
			legsDone()
			if err != nil {
				if errors.Is(err, remote.ErrHostBusy) {
					// The host is held and --no-wait said not to wait: a
					// refusal with its own code, naming the holder, and
					// nothing written — no leg ran, so there is no run to
					// record. RunMeasured returns this one rather than
					// recording it as a leg failure for exactly that reason.
					return &ExitCodeError{Code: exitVerifyHostBusy, Err: fmt.Errorf(
						"refusing to measure: %w\nWait for it (drop --no-wait), or measure elsewhere", err)}
				}
				return err
			}
			if skipMutation {
				// Nothing is carried into a run that was told to measure nothing:
				// it is recorded as skipped, and keeps the last results beside it.
				verify.KeepLastMeasured(t, run.prior, scope)
				return finishVerify(root, phaseID, spec, t, measuredOnOf(adapters, tuning), gone)
			}
			// Stamped from the adapters the run actually used, not from the
			// grant on disk: a --local run has a grant and ignores it, and a
			// fallback has one it could not reach. Reading config here would
			// label both as remote measurements.
			var ran []mutation.Adapter
			if launch {
				run.recordTimings(repoDir, adapters, t)
				ran = adapters
			}
			t = run.merge(t, scope)
			err = finishVerify(root, phaseID, spec, t, run.measuredOn(ran, tuning, t), gone)
			if !run.usedUpRecorded(t) {
				return err
			}
			rec := run.recorded.rec
			// What the host said of the run's push is not kept that long.
			return retireRun(root, rec, remote.PushStatus{}, err, fmt.Sprintf("verify: recorded the results of run %s on %s", rec.RunID, rec.Host))
		},
	}
	c.Flags().BoolVar(&skipMutation, "skip-mutation", false,
		"do not run mutation tests (record what would have been mutated, skip execution)")
	c.Flags().BoolVar(&detach, "detach", false,
		"start the run on the granted host and return immediately; collect it later with `dross verify results <phase>`")
	c.Flags().BoolVar(&noWait, "no-wait", false,
		"refuse (exit 15, naming the holder) instead of waiting when another run holds the granted host")
	c.Flags().StringVar(&detachAt, "at", "",
		"with --detach, start the run at HH:MM (next occurrence) or an RFC3339 instant, on the host's clock")
	c.Flags().BoolVar(&reuseReport, "reuse-report", false,
		"stryker only: parse the report already on disk instead of launching a run (path + mtime are printed; other legs still run)")
	c.Flags().StringVar(&baseOverride, "base", "",
		"diff from this commit instead of the resolved fork point (a merged phase falls back to changes.json's base_commit automatically; use this when it has none)")
	c.Flags().BoolVar(&full, "full", false,
		"measure every in-scope file, instead of carrying the results of the files that have not changed since they were measured")
	c.AddCommand(verifyFinalize())
	c.AddCommand(verifyResults())
	c.AddCommand(verifyRescore())
	c.AddCommand(verifyStatus())
	c.AddCommand(verifyScope())
	return c
}

// dispatchedWith is what verify --detach worked out before it needed a host, for
// the run to be started with and its record to keep.
type dispatchedWith struct {
	measured treefp.Measured
	scope    *verify.Scope
	settings map[string]string
	// gone is the in-scope files the phase had deleted by then.
	gone []string
	// startAt is --at, zero for now.
	startAt time.Time
}

// detachVerify is verify --detach: it starts the gremlins run over the files run
// has to measure on the granted host, and returns. What run carries stays here,
// in the dispatch record, until the collect.
func detachVerify(proj *project.Project, root, phaseID string, run *measureRun, with dispatchedWith) error {
	old, err := run.recorded.replaces()
	if err != nil {
		return err
	}
	// Before a host is asked for.
	if err := run.refuseOtherLegs(phaseID); err != nil {
		return err
	}
	// Waits forever: --no-wait with --detach is refused before this.
	adapters, tuning, err := configuredAdaptersFn(proj, root, false, phaseID, remote.Forever)
	if err != nil {
		return err
	}
	// Refused rather than run locally. The whole point of the flag
	// is that the run outlives this process, and a local run cannot
	// — falling back would hold the session for the full leg while
	// having been asked not to, which is the one outcome the flag
	// exists to prevent.
	if err := detachRequiresAHost(tuning); err != nil {
		return err
	}
	g, err := gremlinsAdapter(adapters)
	if err != nil {
		return err
	}
	files := run.measure()
	steps, err := g.DetachSteps(files)
	if err != nil {
		return err
	}
	if len(steps) == 0 {
		return fmt.Errorf("nothing to mutate for phase %s — no Go files in scope besides tests and fixtures", phaseID)
	}
	repoDir := filepath.Dir(root)
	plan, err := run.detachPlan(repoDir, phaseID, with)
	if err != nil {
		return err
	}
	run.print()
	eta := announceGremlinsETA(repoDir, files, adapters)
	return dispatchPlanned(root, proj.Project.Name, phaseID, steps, tuning.Target, with.startAt, &plannedDispatch{
		measured: with.measured, plan: plan, eta: eta, old: old,
	})
}

// applyReuseReport turns --reuse-report on for every stryker adapter in the
// list. It is an explicit opt-in that changes what a run measures, so the two
// flags that make it meaningless refuse: --skip-mutation runs no adapter at
// all, and --detach launches on the host — a reused report is precisely a run
// that is NOT launched.
func applyReuseReport(adapters []mutation.Adapter, skip, detach bool) error {
	if skip {
		return errors.New("--reuse-report with --skip-mutation: nothing runs under --skip-mutation, so there is no leg to reuse a report for")
	}
	if detach {
		return errors.New("--reuse-report with --detach: a reused report is a run that is not launched; drop one of the two")
	}
	applied := false
	for _, a := range adapters {
		if s, ok := a.(*mutation.Stryker); ok {
			s.ReuseReport = true
			applied = true
		}
	}
	if !applied {
		return errors.New("--reuse-report: no stryker adapter is configured for this project, so there is no report to reuse")
	}
	return nil
}

// detachSpawn is the seam every detached dispatch goes through, swapped in
// tests so "returned without waiting" is asserted rather than assumed.
var detachSpawn = remote.ExecScript

// detachTreeScript runs the scripts that make a run's tree on the host and keep
// its sources for the next leg, and returns what they printed. Swapped in tests.
var detachTreeScript = remote.ExecScript

// detachSync is the push into the run's own tree, held separately from the spawn
// so a test can assert the ORDER: a run started against an unsynced tree
// measures whatever the host had left over from last time and reports it as this
// phase's. The rules are the ones every leg's push needs (remote.LegPushRules).
var detachSync = func(tree remote.Target, localRoot string) error {
	// Absolute, because where .git is a file its objects are sent through a link
	// to them, and a relative path in a link is read from where the link is.
	root, err := filepath.Abs(localRoot)
	if err != nil {
		return err
	}
	steps, cleanup, err := remote.SyncSteps(tree, root, remote.LegPushRules()...)
	if err != nil {
		return err
	}
	// Failing to remove the staged files does not change what the push did, so
	// it is said and not returned.
	defer func() {
		if err := cleanup(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
		}
	}()
	for _, argv := range steps {
		if err := runDetachArgv(argv); err != nil {
			return err
		}
	}
	return nil
}

// runDetachArgv is the transport seam a detached push and collect run their
// built argv through — verify.RunDetachArgv, behind this file's consent checks.
var runDetachArgv = verify.RunDetachArgv

// detachRequiresAHost refuses a detached run that has nowhere to detach to.
//
// A local fallback is exactly wrong here. Everywhere else in verify, falling
// back to this machine is the right call — the numbers still get measured. With
// --detach the user has said the one thing they will not accept is holding this
// session for the length of the leg, and a local run does precisely that while
// reporting success. Refusing is the only honest answer.
func detachRequiresAHost(tuning mutationTuning) error {
	if tuning.Target != nil {
		return nil
	}
	why := "no remote host is granted"
	if tuning.FellBackFrom != "" {
		why = fmt.Sprintf("%s could not be reached: %s", tuning.FellBackFrom, tuning.FallbackWhy)
	}
	return fmt.Errorf("--detach needs a reachable granted host, but %s.\n"+
		"Grant one with `dross remote grant`, or run without --detach", why)
}

// newRunID mints the identity a detached run is found by afterwards.
//
// It starts with the time because a human reads it in `verify status` hours
// later. The random end is for everyone else who mints one in the same second:
// the id names directories on a host that other checkouts and machines share.
func newRunID(now time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:]) // never fails: crypto/rand ends the process instead
	return "r-" + now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}

// detachSequence renders the per-package steps as one shell line, run in
// treeDir. packages is the run's packages file, as an absolute path: it is in the
// run directory, which is not in the tree.
//
// The job starts in the granted workdir. When the cd fails it ends there and
// then, so no tool is ever let loose on sources somebody else synced.
//
// Joined with `;` rather than `&&` deliberately, mirroring the attached loop:
// a package whose mutation run fails does not stop the packages after it, and
// its absent report is read as "nothing was learned about this package" — the
// same reading the local path gives. `&&` would silently truncate the run at
// the first failure and report the remainder as unmeasured.
//
// The stale report is removed immediately before its package runs, so a report
// left by a previous dispatch can never be collected as this one's.
// Each step's OWN exit code is taken immediately after its argv and before
// anything else can overwrite `$?`. The code the run records is this line's, and
// says only that it got to its end, so without a per-package code a failed
// package is invisible: its absent report reads as "nothing to measure here"
// rather than "this failed before it measured anything". That is the false-green
// ReportlessExit refuses, and it needs a code to refuse on.
//
// It is recorded twice. The exit file beside the report is fetched with it at
// collect. The line in packages is what a status read has, before anything is
// fetched: the code, whether there is a report, and the package.
//
// The log is marked as run runID's: where each package starts and ends, and the
// time every few seconds in between (see mutation.LogMarks). Should the run die,
// that is what says which files it had finished. The end mark comes before the
// packages line, so that the sequence still exits with the last one's status: a
// line that could not be written must not end in a 0 (see judgeEnded).
func detachSequence(runID, treeDir, packages string, steps []mutation.PackageStep) string {
	marks := mutation.LogMarks{RunID: runID}
	parts := []string{"cd " + testlane.ShellQuote(treeDir) + " || exit 1", "mkdir -p reports/gremlins", marks.Begin()}
	for _, s := range steps {
		parts = append(parts, marks.Start(s.Package), "rm -f "+testlane.ShellQuote(s.ReportRel))
		if s.ExitRel != "" {
			// Cleared with the report and for the same reason: a code left by
			// a previous dispatch would be read as this run's.
			parts = append(parts, "rm -f "+testlane.ShellQuote(s.ExitRel))
		}
		words := make([]string, len(s.Argv))
		for i, a := range s.Argv {
			words[i] = testlane.ShellQuote(a)
		}
		parts = append(parts, strings.Join(words, " "), "__c=$?")
		if s.ExitRel != "" {
			parts = append(parts, "printf '%s\\n' \"$__c\" > "+testlane.ShellQuote(s.ExitRel))
		}
		parts = append(parts,
			"if [ -s "+testlane.ShellQuote(s.ReportRel)+" ]; then __r=yes; else __r=no; fi",
			marks.End(s.Package, "__c", "__r"),
			"printf '%s %s %s\\n' \"$__c\" \"$__r\" "+testlane.ShellQuote(packageLabel(s.Package))+" >> "+testlane.ShellQuote(packages))
	}
	return strings.Join(append(parts, marks.Finish()), "; ")
}

// maxPackageLabel is the longest name, in bytes, that remote.ParseStatus takes
// from a packages line. It refuses the whole status over a longer one, or one
// with an unprintable character in it, and the run could then never be judged.
const maxPackageLabel = 200

// packageLabel is pkg as its packages line names it: whole when that can be read
// back, and otherwise its end, which is the part that tells packages apart.
func packageLabel(pkg string) string {
	pkg = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, pkg)
	if len(pkg) <= maxPackageLabel {
		return pkg
	}
	const cut = "..."
	end := pkg[len(pkg)-(maxPackageLabel-len(cut)):]
	for !utf8.RuneStart(end[0]) {
		end = end[1:]
	}
	return cut + end
}

// sweepableOn is the ids of the leftovers a sweep of t's workdir may remove.
// Only the entries for this host AND workdir: the script goes by run id alone,
// and the same id can be one a record still needs elsewhere.
func sweepableOn(root string, t remote.Target) ([]string, error) {
	owed, err := localstore.SweepableLeftovers(root, filepath.Dir(root))
	var ids []string
	for _, d := range owed {
		if d.Host == t.Host && d.Workdir == t.Workdir {
			ids = append(ids, d.RunID)
		}
	}
	return ids, err
}

// prepareDetachedTree makes runID's tree on the host, filled with what is there
// already, and removes the trees of runs that are over on the way.
//
// What the host says goes to the terminal and not into the error, as for an
// attached leg. Nothing about the cleanup fails the dispatch: what is still owed
// stays noted.
func prepareDetachedTree(root string, t remote.Target, runID string) error {
	warn := func(err error) {
		fmt.Fprintf(os.Stderr, "warning: could not clean up after earlier runs on %s: %v\n", t.Host, err)
	}
	owed, err := sweepableOn(root, t)
	if err != nil {
		warn(err)
	}
	script, err := remote.PrepareTreeScript(t, runID, remote.DetachedLeg, owed...)
	if err != nil {
		return err
	}
	out, err := detachTreeScript(t, script)
	fmt.Fprint(os.Stderr, out)
	// Read even when the script failed: what it removed by then is gone.
	if finished, _ := remote.ParseSweep(out); len(finished) > 0 {
		if err := localstore.RemoveLeftovers(root, filepath.Dir(root), t.Host, t.Workdir, finished...); err != nil {
			warn(err)
		}
	}
	return err
}

// keepAsSeed makes the sources just pushed the next leg's starting point. They
// only save transfer, so a run whose own have arrived goes on without it.
func keepAsSeed(t remote.Target, runID string) {
	script, err := remote.RefreshSeedScript(t, runID)
	if err == nil {
		var out string
		out, err = detachTreeScript(t, script)
		fmt.Fprint(os.Stderr, out)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not keep this run's sources on %s: %v — the next leg there has more to send\n", t.Host, err)
	}
}

// abandonDispatch undoes a dispatch that failed with cause, which it returns.
//
// The host is asked to cancel and not just to delete, because a connection that
// drops while the job is being started says nothing about whether it was. The run
// is forgotten only when the host confirmed that it is over. When it could not, or
// did not answer, the step that was cut off may still be going on there, and make
// the tree or start the job after the cancel has looked: the run stays noted as a
// leftover, and the next leg there removes what it finds. started says the job may
// exist, which is when an outcome the host could not confirm is worth a warning.
func abandonDispatch(root string, rec localstore.DetachedRun, started bool, cause error) error {
	own := hostDirsOf(rec)[0]
	outcome, _, err := cancelOnHost(rec)
	switch {
	case err != nil:
		warnLeftover(own, err)
	case outcome == remote.CancelUnconfirmed:
		// Stays noted. Whether that is worth a word depends on started, below.
	default:
		// Killed, already ended, or its pid is somebody else's by now: over.
		forgetLeftover(root, own)
	}
	if started && (outcome == "" || outcome == remote.CancelUnconfirmed) {
		fmt.Fprintf(os.Stderr, "warning: run %s may still be running on %s: the host could not confirm that it ended\n", rec.RunID, rec.Host)
	}
	return cause
}

// dispatchDetached starts a phase's mutation run on the granted host and
// returns without waiting for it.
//
// The ORDER here is the contract. The record is written after the host has
// accepted the script: a record written first would name a run that never
// started, and the one-run-per-phase guard would then refuse the retry that
// would have fixed it.
//
// Until then the run's directories on the host are noted as a leftover, so that
// a dispatch killed half-way leaves something to clean them up by. The dispatch
// lock is what keeps every other leg from this checkout from doing that while
// the dispatch is still going. So the lock is taken before the note is written
// and let go only after the run is recorded: in between, one or the other always
// says whose the directories are. A dispatch that fails cancels what it may have
// started (see abandonDispatch).
//
// A phase whose recorded run is over and cannot be collected has it replaced, and
// only once the new run is recorded is anything of the old one removed. Any other
// recorded run is a refusal (see runToReplace), and so is one that is not the run
// the dispatch was planned from (see requirePlannedRun).
//
// The host lock's holder is stamped HERE, with the run id this dispatch mints,
// so the identity a waiter sees on the host is the identity `verify status`
// looks the run up by. Stamping it anywhere else would let the two drift —
// and DetachScript refuses an anonymous holder, so the stamp and its only
// caller land together.
func dispatchDetached(root, projectName, phaseID string, steps []mutation.PackageStep, target *remote.Target, notBefore time.Time) error {
	return dispatchPlanned(root, projectName, phaseID, steps, target, notBefore, nil)
}

// plannedDispatch is what verify --detach knows of a run before it is started,
// and the run's record keeps.
type plannedDispatch struct {
	// measured is the tree plan was made against, which is the one to record.
	measured treefp.Measured
	plan     *detachPlan
	// eta is the estimate that was printed, nil when there was none.
	eta *gremlinsETA
	// old is the recorded run plan was made from, which the new one replaces. It is
	// nil when the phase had none.
	old *replacedRun
}

// dispatchPlanned is dispatchDetached for a run that was planned. With p nil it
// looks at the recorded run and takes the tree itself, and records neither a plan
// nor an estimate.
//
// The repo is checked for channels of its own before any host is contacted. Whatever
// else goes wrong with the notifications of the run costs a warning (see
// dispatchNotices).
func dispatchPlanned(root, projectName, phaseID string, steps []mutation.PackageStep, target *remote.Target, notBefore time.Time, p *plannedDispatch) error {
	repoDir := filepath.Dir(root)
	notices, err := noticesFor(repoDir)
	if err != nil {
		return err
	}

	// Checked before the push, which is the expensive part: a phase that
	// already has a run in flight must not rsync a tree to a host first.
	var old *replacedRun
	if p == nil {
		old, err = runToReplace(root, phaseID)
	} else {
		old, err = p.old, requirePlannedRun(root, phaseID, p.old)
	}
	if err != nil {
		return err
	}

	// The lock tool is probed before the push, through the same seam doctor
	// probes through, so a flock-less host is refused on the laptop with the
	// doctor wording — not discovered in a host log hours later. The script
	// itself refuses too (exit 127), but that refusal is only readable after
	// a status round trip.
	ready, err := remoteProbeFn(*target, append([]string{remote.LockTool}, notices.tools()...))
	if err != nil {
		return fmt.Errorf("probe %s for %s: %w", target.Host, remote.LockTool, err)
	}
	for _, m := range ready.Missing {
		if m == remote.LockTool {
			return fmt.Errorf("%s is not installed on %s — the host lock needs it; run dross doctor",
				remote.LockTool, target.Host)
		}
	}
	notices.probed(target.Host, ready.Missing)

	// The tree is taken before the push, so the record names what the host
	// measures: an edit made while the tree crosses lands after the capture
	// and reads as a change since, never as measured.
	if p == nil {
		measured, err := captureTreeFn(repoDir)
		if err != nil {
			return err
		}
		p = &plannedDispatch{measured: measured}
	}

	runID := newRunID(time.Now())
	runDir, err := remote.RunDir(runID)
	if err != nil {
		return err
	}
	stamped := *target
	stamped.Lock = remote.LockSpec{
		Holder: remote.Holder{Project: projectName, Phase: phaseID, RunID: runID},
		Wait:   remote.Forever,
	}
	// The tree is only where the sources are. The run's state stays in the
	// granted workdir, so every script but the push is for that one.
	tree, err := remote.RunTree(stamped, runID)
	if err != nil {
		return err
	}
	script, err := remote.DetachScript(stamped, runDir, []string{"bash", "-c",
		detachSequence(runID, tree.Workdir, path.Join(target.Workdir, runDir, "packages"), steps)}, notBefore, notices.push()...)
	if err != nil {
		return err
	}
	rec := localstore.DetachedRun{
		Phase:        phaseID,
		RunID:        runID,
		Host:         target.Host,
		Workdir:      target.Workdir,
		RunDir:       runDir,
		TreeDir:      tree.Workdir,
		ScheduledFor: notBefore,
		// Every detached run starts as scheduled: the job takes the host lock
		// before it runs, so "dispatched, not yet started" is the initial state
		// whether or not there is an --at. The host's state file says when it
		// actually started.
		State:          "scheduled",
		MeasuredCommit: p.measured.Commit,
		MeasuredTree:   p.measured.Tree,
		// Read off the steps dispatched, so it cannot disagree with the report
		// names they write to.
		FileScoped: slices.ContainsFunc(steps, func(s mutation.PackageStep) bool { return isScopedReport(s.ReportRel) }),
		Channels:   notices.channels(),
	}
	if p.plan != nil {
		if err := rec.SetPlan(p.plan); err != nil {
			return err
		}
	}
	if p.eta != nil {
		p.eta.stamp(&rec)
	}

	release, err := gatestate.HoldDispatch(repoDir, runID)
	if err != nil {
		return err
	}
	defer release()
	own := hostDirsOf(rec)
	if err := noteLeftovers(root, own); err != nil {
		return err
	}

	if err := prepareDetachedTree(root, stamped, runID); err != nil {
		err = fmt.Errorf("make the run's own tree on %s: %w", target.Host, err)
		// 1 is the script's own refusal. It has taken back what it made by then,
		// and a run directory that was there already is somebody else's, so
		// there is nothing here to cancel.
		var ee *remote.ExitError
		if errors.As(err, &ee) && ee.Code == 1 {
			forgetLeftover(root, own[0])
			return err
		}
		return abandonDispatch(root, rec, false, err)
	}
	if err := detachSync(tree, repoDir); err != nil {
		return abandonDispatch(root, rec, false, fmt.Errorf("push the tree to %s: %w", target.Host, err))
	}
	// Here, before the tool has written anything into the tree.
	keepAsSeed(stamped, runID)
	if _, err := detachSpawn(stamped, script); err != nil {
		return abandonDispatch(root, rec, true, fmt.Errorf("start the detached run on %s: %w", target.Host, err))
	}

	rec.DispatchedAt = time.Now().UTC()
	owed, err := recordDispatch(root, rec, old)
	if err != nil {
		// Without a record nothing could collect it, or stop it.
		return abandonDispatch(root, rec, true, fmt.Errorf("run %s was started on %s but not recorded: %w", runID, target.Host, err))
	}
	forgetLeftover(root, own[0])

	Printf("detached: %s dispatched to %s as %s\n", phaseID, target.Host, runID)
	if !notBefore.IsZero() {
		Printf("  starts:  %s (host clock)\n", notBefore.Format(time.RFC3339))
	}
	Printf("  notify:  %s\n", notices.line(notices.watch(repoDir)))
	if old != nil {
		Printf("  replaces: %s on %s, which %s\n", old.rec.RunID, old.rec.Host, old.why)
		old.cleanUp(root, rec, owed)
	}
	return nil
}

// parseDetachAt reads --at.
//
// Accepts a full RFC3339 instant or a bare HH:MM, which resolves to the NEXT
// occurrence of that time — 02:00 typed at 23:00 means tomorrow morning, which
// is the only reading that is ever useful for an off-hours run. A bare time
// that resolved to today would schedule a run four hours in the past and start
// it immediately, which is the opposite of what was asked.
func parseDetachAt(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		return ts, nil
	}
	hm, err := time.Parse("15:04", s)
	if err != nil {
		return time.Time{}, fmt.Errorf(
			"--at %q is neither HH:MM nor an RFC3339 instant", s)
	}
	at := time.Date(now.Year(), now.Month(), now.Day(), hm.Hour(), hm.Minute(), 0, 0, now.Location())
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	return at, nil
}

// gremlinsAdapter picks the Go leg out of the configured adapters.
//
// Detach is gremlins-only for now, and says so by name rather than silently
// dispatching a partial run: a phase whose changes are half TypeScript would
// otherwise get a detached run measuring only its Go half, collected later as
// though it were the whole thing.
func gremlinsAdapter(adapters []mutation.Adapter) (*mutation.Gremlins, error) {
	for _, a := range adapters {
		if g, ok := a.(*mutation.Gremlins); ok {
			return g, nil
		}
	}
	return nil, fmt.Errorf(
		"--detach currently supports the gremlins (Go) leg only, and this phase " +
			"configured none.\nRun it attached, or narrow the phase to its Go files")
}

// Exit codes for `dross verify results`, one per state.
//
// Distinct codes rather than prose, so a caller can poll without parsing
// output — and so the two that mean "no verdict was produced" (still waiting,
// could not reach the host) can never be mistaken by a script for the one that
// means the artefacts are on disk.
//
// Failed covers a run that died as well as one that ended with nothing to
// collect. Unreachable covers a host that answered without enough to say
// whether the run is alive: either way its state is unknown, and asking again
// is the next step.
const (
	exitResultsScheduled   = 10
	exitResultsRunning     = 11
	exitResultsFailed      = 12
	exitResultsUnreachable = 13
	exitResultsGone        = 14
)

// exitVerifyHostBusy is `dross verify --no-wait` finding the granted host held
// by another run. Its own code, outside test.go's 1–8 and the results band
// above: nothing was measured and nothing was written, and a caller polling
// on the number must not mistake it for a verdict or for a results state.
const exitVerifyHostBusy = 15

// detachStatus reads a run's host-side state. Swapped in tests.
var detachStatus = func(t remote.Target, runDir string) (remote.RunStatus, error) {
	script, err := remote.StatusScript(t, runDir)
	if err != nil {
		return remote.RunStatus{}, err
	}
	out, err := remote.ExecScript(t, script)
	if err != nil {
		return remote.RunStatus{}, err
	}
	return remote.ParseStatus(out)
}

// detachFetchReports pulls the run's reports back, one file per package.
// Swapped in tests.
//
// PER FILE, not as a directory, and each local copy is REMOVED first. Both
// halves are load-bearing, and a live collection from helicon proved it:
//
//   - Fetching the directory nests it. FetchArgs passes the source through
//     Target.In, which cleans the path and so strips the trailing slash rsync
//     needs to mean "the contents of"; the reports landed in
//     reports/gremlins/gremlins/. SyncArgs carries a comment about that exact
//     slash — FetchArgs had only ever been used per-file, where it does not
//     arise. Fetching per file is also what the attached path does, so the two
//     now agree.
//
//   - Removing the local copy first turns a failed fetch into a MISSING report
//     rather than a stale one. Collect reads local paths, so without this a
//     fetch that silently did nothing is read as a complete run of whatever was
//     last left on this machine. That is precisely what happened: a report from
//     nine days earlier was parsed as this run's, producing a plausible 0.96
//     over a file this phase had since grown by 238 lines. A missing report is
//     recorded as unmeasured and is visible; a stale one is a wrong answer that
//     looks exactly like a right one.
var detachFetchReports = func(t remote.Target, localRoot string, steps []mutation.PackageStep) error {
	for _, s := range steps {
		local := filepath.Join(localRoot, s.ReportRel)
		if err := os.Remove(local); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("clear stale report %s: %w", s.ReportRel, err)
		}
		// rsync does not make the directory, and a checkout that never ran a leg
		// of its own has none. The exit code goes beside the report.
		if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return fmt.Errorf("make the report directory: %w", err)
		}
		argv, err := remote.FetchArgs(t, s.ReportRel, local)
		if err != nil {
			return err
		}
		// A package that produced no report is not a fetch failure — the
		// attached path reads that as "gremlins gathered no covered mutants"
		// and so must this one. Only the ABSENCE is tolerated; the local file
		// is already gone, so nothing stale can survive it.
		if ferr := classifyFetch(t.Host, runDetachArgv(argv)); ferr != nil {
			if !errors.Is(ferr, remote.ErrPartial) {
				return fmt.Errorf("fetching %s's report from %s: %w", s.Package, t.Host, ferr)
			}
			Printf("collect: %s\n", remote.NoReportNote(s.Package, ferr))
		}

		// The exit code travels with the report, and its absence is tolerated
		// the same way: a step killed before it recorded one leaves nothing to
		// fetch. It is cleared first for the same reason the report is — a
		// code left from a previous collect would be read as this run's, and
		// this one decides whether an absent report is benign.
		if s.ExitRel == "" {
			continue
		}
		localExit := filepath.Join(localRoot, s.ExitRel)
		if err := os.Remove(localExit); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("clear stale exit code %s: %w", s.ExitRel, err)
		}
		exitArgv, err := remote.FetchArgs(t, s.ExitRel, localExit)
		if err != nil {
			return err
		}
		if ferr := classifyFetch(t.Host, runDetachArgv(exitArgv)); ferr != nil {
			if !errors.Is(ferr, remote.ErrPartial) {
				return fmt.Errorf("fetching %s's exit code from %s: %w", s.Package, t.Host, ferr)
			}
			// Absent: the step never recorded one. Collect reads that as a
			// skip, which is the pre-exit-file reading and stays correct.
		}
	}
	return nil
}

// classifyFetch turns runDetachArgv's raw error into a transport judgement, so
// a collect can tell "the file is not there" from "the connection died".
//
// That distinction is c-6: a transport failure at fetch time must read as "the
// run did not report", never as a package with nothing to measure. Without it
// a connection dropping mid-collect scores whichever packages arrived first and
// says nothing about the rest — the same false-green as a package that failed
// before measuring, arriving through a different door.
//
// An error that is already classified passes through, so a test can hand this
// an rsync verdict without spawning rsync. An error that is neither classified
// nor an exit status means rsync did not run at all, which is not an absent
// report either. The exit status is read through ExitCode() alone — os/exec's
// ExitError carries it — so this file needs no process API of its own.
func classifyFetch(host string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, remote.ErrPartial) || errors.Is(err, remote.ErrTransport) ||
		errors.Is(err, remote.ErrRemoteCommand) {
		return err
	}
	var ee interface{ ExitCode() int }
	if errors.As(err, &ee) {
		return remote.Classify("rsync", host, ee.ExitCode())
	}
	return err
}

// verifyResults registers `dross verify results <phase>`.
func verifyResults() *cobra.Command {
	var baseOverride string
	c := &cobra.Command{
		Use:   "results <phase-id>",
		Short: "Collect a detached mutation run and write tests.json + verify.toml",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			// FIRST. `verify results` reads like the harmless half of a
			// detached run — it collects rather than measures — but
			// detachFetchReports rsyncs from the recorded host per package,
			// and the artefacts it then writes are this phase's verdict. The
			// enumerator found it reaching verify.go's spawn seam with no
			// grant of its own, which made every mutation spawn MIXED:
			// covered when `verify` reached it, uncovered when this did.
			if err := requireExecConsent(); err != nil {
				return err
			}
			return collectDetachedFrom(args[0], baseOverride)
		},
	}
	// Only a run dispatched before there were plans needs it: its scope is
	// rebuilt here, so it has to be collected with the --base it was given then.
	c.Flags().StringVar(&baseOverride, "base", "",
		"diff from this commit instead of the resolved fork point; a run keeps the base it was dispatched with, and any other is refused")
	return c
}

// collectDetached is `verify results`: read the record, ask the host it names,
// and — only when the run actually finished — turn its reports into this
// phase's artefacts through the same pipeline an attached run uses.
//
// Nothing is written for any state but finished. A verify.toml produced from a
// half-finished run would carry a score computed over the packages that
// happened to be done, and it would look exactly like a complete one.
func collectDetached(phaseID string) error {
	return collectDetachedFrom(phaseID, "")
}

// collectDetachedFrom is collectDetached with an explicit --base, which a run
// that kept its plan only takes when it is the base it was dispatched with.
func collectDetachedFrom(phaseID, baseOverride string) error {
	root, err := FindRoot()
	if err != nil {
		return err
	}
	repoDir := filepath.Dir(root)

	rec, err := localstore.FindDetachedRun(root, repoDir, phaseID)
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("phase %q has no detached run recorded on this machine.\n"+
			"Start one with `dross verify %s --detach`", phaseID, phaseID)
	}
	// Before the host is asked anything: a plan that cannot be used is no better
	// once the run is over.
	var plan *detachPlan
	if rec.Plan != "" {
		if plan, err = openDetachPlan(repoDir, *rec, baseOverride); err != nil {
			return err
		}
	}

	// The host comes from the RECORD, never from today's grant. That is c-5:
	// a pool reordered, a grant edited, or a host that came back up between
	// dispatch and now must not redirect this fetch to a machine that measured
	// nothing — or, worse, one holding another run's report.
	target := remote.Target{Host: rec.Host, Workdir: rec.Workdir}

	st, err := detachStatus(target, rec.RunDir)
	if err != nil {
		// An unreachable host is not a verdict. The run may well be finishing
		// perfectly well on a machine this laptop currently cannot see.
		return &ExitCodeError{Code: exitResultsUnreachable, Err: fmt.Errorf(
			"could not reach %s to read run %s — the run's state is unknown, not failed: %w",
			rec.Host, rec.RunID, err)}
	}
	noteRunOver(root, *rec, st)
	switch v := judgeRun(*rec, st); v.outcome {
	case outcomeFinished:
		// The one outcome there is something to collect from.
	case outcomeGone:
		return &ExitCodeError{Code: exitResultsGone, Err: fmt.Errorf(
			"run %s is gone from %s: its directory %s no longer exists.\n"+
				"Nothing was collected. Clear the record and dispatch again",
			rec.RunID, rec.Host, rec.RunDir)}
	case outcomeScheduled:
		// Scheduled is every detached run's initial state now — the job takes
		// the host lock before it runs — so the guard is on the host's word
		// alone, and the REASON it has not started is what varies: a future
		// --at, or another run holding the host. Same exit code either way
		// (locked detached_waiting_state).
		return &ExitCodeError{Code: exitResultsScheduled, Err: fmt.Errorf(
			"run %s on %s has not started yet — %s",
			rec.RunID, rec.Host, scheduledReason(*rec, st, time.Now()))}
	case outcomeRunning:
		return &ExitCodeError{Code: exitResultsRunning, Err: fmt.Errorf(
			"run %s on %s is still running (dispatched %s)",
			rec.RunID, rec.Host, rec.DispatchedAt.Format(time.RFC3339))}
	case outcomeFailedPackage, outcomeFailedEarly, outcomeDead:
		// The reports are not fetched, but the host's log is: it is where the
		// tool said what went wrong. The record stays, since it is what
		// --cancel finds the run by, and what a resume goes by.
		collectHostLog(repoDir, phaseID, (&mutation.Gremlins{}).Name(), *rec)
		p := readProgress(root, *rec, st, nil)
		next := fmt.Sprintf("Dispatch again with `dross verify %s --detach`, which replaces it, or", phaseID)
		switch {
		case p.resumes:
			// The line before has said how to go on.
			next = "To give up what it finished,"
		case st.GroupLeft:
			next = "Dispatch again once that has ended, or"
		case p.connectionLost:
			next = "Ask again once " + rec.Host + " answers, or"
		}
		return &ExitCodeError{Code: exitResultsFailed, Err: fmt.Errorf(
			"run %s on %s failed — %s.\n"+
				"It %s.\n"+
				"Nothing was collected. %s clear it with `dross verify status --cancel %s`",
			rec.RunID, rec.Host, v.why, p.said, next, phaseID)}
	default:
		return &ExitCodeError{Code: exitResultsUnreachable, Err: fmt.Errorf(
			"run %s on %s can't be confirmed — %s.\n"+
				"Nothing was collected, and it may still be running: ask again later, "+
				"or give it up and clear its record with `dross verify status --cancel %s`",
			rec.RunID, rec.Host, v.why, phaseID)}
	}

	spec, err := phase.LoadSpec(filepath.Join(phase.Dir(root, phaseID), "spec.toml"))
	if err != nil {
		return fmt.Errorf("read spec: %w", err)
	}
	var c *collection
	if plan != nil {
		c, err = plan.collection(repoDir)
	} else {
		c, err = rebuiltCollection(root, phaseID, *rec, baseOverride)
	}
	if err != nil {
		return err
	}
	g, scope, files := c.g, c.scope, c.files
	measured := treefp.Measured{Commit: rec.MeasuredCommit, Tree: rec.MeasuredTree}
	// As it was dispatched, whatever the project's gremlins config says today: it
	// decides which report names to look for.
	g.FileScoped = rec.FileScoped
	steps, err := g.DetachSteps(files)
	if err != nil {
		return err
	}

	// Only the reports are in the run's tree. Its state and log are in the run
	// directory, which is the granted workdir's, so target stays for those.
	if err := detachFetchReports(reportTarget(*rec), repoDir, steps); err != nil {
		return &ExitCodeError{Code: exitResultsUnreachable, Err: fmt.Errorf(
			"could not fetch run %s's reports from %s: %w", rec.RunID, rec.Host, err)}
	}
	collectHostLog(repoDir, phaseID, g.Name(), *rec)

	useMeasuredSource([]mutation.Adapter{g}, repoDir, measured)

	// rec.Host, not the grant: Collect names the machine that MEASURED these
	// reports when it refuses one, and c-5 turns on that being the recorded
	// host rather than whatever the pool resolves to now.
	report, err := g.Collect(steps, rec.Host)
	if err != nil {
		// Collect refuses for one reason: a package failed before it reported.
		markUncollectable(root, *rec)
		return err
	}
	if report.Killed+report.Survived+report.Timeout == 0 && st.ExitCode != 0 {
		// The tool exited non-zero and left nothing measurable. Calling that a
		// clean run of zero mutants is the false-green the whole seam exists
		// to prevent.
		markUncollectable(root, *rec)
		return &ExitCodeError{Code: exitResultsFailed, Err: fmt.Errorf(
			"run %s on %s exited %d and produced no measurable report — nothing was collected",
			rec.RunID, rec.Host, st.ExitCode)}
	}
	// After the refusal, so a run that measured nothing records nothing.
	recordCollectedTimings(repoDir, *rec, wholePackageTimings(g.Timings, c.run.carry()))

	t := &verify.Tests{
		Phase:       phaseID,
		GeneratedAt: time.Now().UTC(),
		Scope:       scope,
		Skipped:     c.skipped,
	}
	if lost := c.run.takeNewer(root, phaseID, scope); len(lost) > 0 {
		fmt.Fprintf(os.Stderr, "warning: the phase's record has a newer result than the one run %s reused for %s, but that record can't be used, "+
			"so nothing is recorded for them: they count as not measured, and the next verify measures them\n", rec.RunID, cappedNames(lost))
		// In the leg and without a row, like a file the run itself missed.
		files = slices.Concat(files, lost)
		slices.Sort(files)
		report.NotMeasured = slices.Concat(report.NotMeasured, lost)
	}
	leg, dropped := detachedLeg(*rec, files, report, scope, c.settings)
	t.Languages = append(t.Languages, leg)
	t.OutOfScope = append(t.OutOfScope, dropped...)

	// The verdict covers the tree the dispatch pushed, never the one found here
	// at collect (locked detached_baseline); finishVerify names whatever moved
	// in between.
	t.MeasuredCommit, t.MeasuredTree = rec.MeasuredCommit, rec.MeasuredTree
	if rec.MeasuredTree == "" {
		Print("verify: this run was dispatched before trees were recorded — no measured tree, so this verdict's freshness will read as unknown")
	}
	t = c.run.merge(t, scope)
	// The recorded host once more, and the machines the carried results are from.
	measuredOn := c.run.measuredOn([]mutation.Adapter{&mutation.Gremlins{Remote: &target}}, mutationTuning{}, t)
	return retireRun(root, *rec, st.Push, finishVerifyFrom(c.run.collectedSource(repoDir, t), root, phaseID, spec, t, measuredOn, c.gone),
		fmt.Sprintf("collected run %s from %s", rec.RunID, rec.Host))
}

// retireRun ends rec's run once its results are in the phase's record: the run's own
// record goes, a notification of it that is being sent is waited for, and then its
// directories go. push is what the host said of the run's push, finishErr is what
// finishVerify returned, and said is printed when the run's record is gone.
//
// Nothing is touched unless the verdict is on disk, since until then the host's copy
// is the only one. A board failure comes after the verdict was written, so the run is
// retired all the same: otherwise a 500 on the tracker would strand it.
//
// An error from here is returned beside the board's, never instead of it: the board's
// exit code is what tells a caller that the verdict was written.
func retireRun(root string, rec localstore.DetachedRun, push remote.PushStatus, finishErr error, said string) error {
	var ec *ExitCodeError
	if finishErr != nil && !(errors.As(finishErr, &ec) && ec.Code == exitVerifyBoardFailed) {
		return finishErr
	}
	dirs := hostDirsOf(rec)
	if err := noteLeftovers(root, dirs); err != nil {
		return errors.Join(finishErr, err)
	}
	pushOpen := pushIsOpen(root, rec, push)
	var replaced *localstore.RunReplacedError
	// Whether there was still a record is not asked: with the verdict written, one
	// that a cancel took away meanwhile comes to the same as one cleared here.
	switch _, err := localstore.ClearDetachedRunID(root, filepath.Dir(root), rec.Phase, rec.RunID); {
	case err == nil:
	case errors.As(err, &replaced):
		// The reports this run kept are the new run's to keep or let go, and so are
		// this run's own when the new one keeps those.
		needed := hostDirsOf(replaced.Now)
		dirs = slices.DeleteFunc(dirs[:1], func(d localstore.HostLeftover) bool {
			return slices.ContainsFunc(needed, func(n localstore.HostLeftover) bool {
				return n.Host == d.Host && n.Workdir == d.Workdir && n.RunID == d.RunID
			})
		})
		fmt.Fprintf(os.Stderr, "warning: run %s was replaced while its results were being recorded: %v — that run is left as it is\n", rec.RunID, replaced)
	default:
		return errors.Join(finishErr, err)
	}
	awaitSender(root, rec)
	Printf("%s\n", said)
	unstopped := dropLeftovers(root, dirs)
	if pushOpen && slices.ContainsFunc(unstopped, func(d localstore.HostLeftover) bool { return d.RunID == rec.RunID }) {
		warnPush(rec)
	}
	return finishErr
}

// detachedLeg is the record of what the detached run rec measured of files, and the
// survivors it found outside scope. A collect and the salvage of a run that did not
// end well (salvageRun) both build it here, so a file cannot come to be recorded
// differently by the two.
//
// The same planner the attached path runs, so a detached leg carries the same
// provenance an attached one would — whole_file for every file, with its reason —
// rather than nothing. A ZERO Gremlins, not the tuned constructor: PlanRanges is
// pure and only type-asserts RangeRunner, and this path must not build anything
// that could run.
//
// Only the files gremlins can mutate: the attached path groups by Dispatch before
// it plans, so its leg never lists README.md; the detached leg must say the same,
// or its whole-file count over-reads by every non-Go file in scope.
func detachedLeg(rec localstore.DetachedRun, files []string, report *mutation.Report, scope *verify.Scope, settings map[string]string) (verify.LanguageRun, []verify.OutOfScopeMutant) {
	g := &mutation.Gremlins{}
	legFiles := mutation.Supported(g, files)
	return verify.NewLeg(verify.LegResult{
		Tool: g.Name(),
		// rec.Host, not the grant: this leg's numbers came off the machine the
		// dispatch record named, and re-deriving it here would stamp today's
		// pool onto a report measured hours ago somewhere else.
		Host:   rec.Host,
		Files:  legFiles,
		Plan:   verify.PlanRanges(g, legFiles, scope, nil),
		Report: report,
	}, scope, verify.Origin{Commit: rec.MeasuredCommit, Tree: rec.MeasuredTree, At: rec.DispatchedAt, Settings: settings})
}

// collection is what collectDetachedFrom needs to know of a run besides its
// reports.
type collection struct {
	// g reads the reports, and launches nothing.
	g     *mutation.Gremlins
	scope *verify.Scope
	files []string
	gone  []string
	// skipped is the files the run left out before it started.
	skipped []verify.SkippedFile
	// settings is the fingerprints the run was dispatched under, nil when the
	// record does not keep them: today's may differ.
	settings map[string]string
	// run holds what the record carries from the runs before it.
	run *measureRun
}

// rebuiltCollection is the collection of a run whose record keeps no plan. The
// scope is rebuilt from the inputs the dispatch had, changes.json and the base,
// which is right as long as neither has moved since. Nothing is carried.
func rebuiltCollection(root, phaseID string, rec localstore.DetachedRun, baseOverride string) (*collection, error) {
	repoDir := filepath.Dir(root)
	proj, err := project.Load(filepath.Join(root, project.File))
	if err != nil {
		return nil, err
	}
	ch, err := changes.Load(changes.FilePath(root, phaseID), phaseID)
	if err != nil {
		return nil, err
	}
	filesByTask := map[string][]string{}
	for taskID, r := range ch.Tasks {
		filesByTask[taskID] = r.Files
	}
	scope, err := phaseScope(repoDir,
		scopeBase{Branch: ch.Base, ForkPoint: ch.BaseCommit, Override: baseOverride},
		verify.FilesFromChanges(filesByTask))
	if err != nil {
		return nil, err
	}
	candidates, err := containScope(repoDir, scope)
	if err != nil {
		return nil, err
	}
	files, gone := mutationCandidates(candidates)
	measured := treefp.Measured{Commit: rec.MeasuredCommit, Tree: rec.MeasuredTree}
	deleted, gone, err := deletedSinceDispatch(openMeasuredSource(repoDir, measured), gone)
	if err != nil {
		return nil, err
	}
	files = append(files, deleted...)
	slices.Sort(files)

	adapters, _, err := configuredAdaptersFn(proj, root, false, phaseID, remote.Forever)
	if err != nil {
		return nil, err
	}
	g, err := gremlinsAdapter(adapters)
	if err != nil {
		return nil, err
	}
	return &collection{g: g, scope: scope, files: files, gone: gone, run: &measureRun{}}, nil
}

// deletedSinceDispatch splits gone, the in-scope files missing from the work
// tree, into those that were there when src's run was dispatched and the rest.
// The run measured the first kind, and their package's report is collected even
// when the whole package has been deleted here since. The rest were deleted by
// the phase before the dispatch, and the run never had them. Without a measured
// tree to look in, every file is taken for one of those.
func deletedSinceDispatch(src *measuredSource, gone []string) (deleted, rest []string, err error) {
	for _, f := range gone {
		_, err := src.Read(f)
		if errors.Is(err, survivor.ErrSubjectGone) {
			rest = append(rest, f)
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("could not tell whether %s was there when the run was dispatched: %w", f, err)
		}
		deleted = append(deleted, f)
	}
	return deleted, rest, nil
}

// verifyStatus registers `dross verify status`.
func verifyStatus() *cobra.Command {
	var cancel string
	c := &cobra.Command{
		Use:   "status",
		Short: "List detached mutation runs this machine dispatched",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if cancel != "" {
				return cancelDetached(cancel)
			}
			return printDetachedStatus()
		},
	}
	c.Flags().StringVar(&cancel, "cancel", "",
		"cancel the named phase's detached run: kill it on the host and drop the record")
	return c
}

// statusNow is the laptop clock `verify status` reads. Elapsed time comes from
// the host's own clock whenever the host stamped a start; this is only the
// fallback for a run that has none, and the reference for whether an --at
// instant is still ahead. A seam so both are testable.
var statusNow = time.Now

// printDetachedStatus lists what this machine has in flight.
//
// The recorded fields are printed WITHOUT asking the host, and the live state
// is added only when the host answers. A status that needed the network would
// be useless in the one situation it is most wanted — a laptop somewhere else,
// wondering whether last night's run is worth waiting for.
//
// A scheduled run carries the ETA stated at dispatch, and a running one sets
// its elapsed time beside it. Any other outcome — finished, failed, gone, or
// one that can't be confirmed — prints no ETA: there is nothing left to plan
// around. An unreachable host is the one exception: its recorded ETA is all
// status has, so it is printed beside the labelled recorded state, unless that
// state says that the run is over.
//
// A run that died or failed has its log read as well, to say how much of it a
// resume can use.
//
// Notifications that did not get through come last, and change nothing above them
// (printNotifications).
func printDetachedStatus() error {
	root, err := FindRoot()
	if err != nil {
		return err
	}
	runs, err := localstore.ReadDetachedRuns(root, filepath.Dir(root))
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		Print("no detached runs dispatched from this machine.")
		return nil
	}
	for _, r := range runs {
		Printf("%s  %s on %s  dispatched %s\n", r.Phase, r.RunID, r.Host,
			r.DispatchedAt.Format(time.RFC3339))
		if r.Scheduled() {
			Printf("  scheduled for %s (host clock)\n", r.ScheduledFor.Format(time.RFC3339))
		}
		st, serr := detachStatus(remote.Target{Host: r.Host, Workdir: r.Workdir}, r.RunDir)
		if serr != nil {
			// Recorded state, explicitly labelled as stale. Printing the
			// recorded value unqualified would present a dispatch-time guess
			// as an observation.
			Printf("  state    %s (recorded — %s did not answer)\n", r.State, r.Host)
			if r.State == stateDead || r.State == stateFailed {
				Printf("  %s\n", readProgress(root, r, st, serr).said)
			} else {
				// The ETA is the record's own, so it survives an unreachable
				// host; elapsed needs the host's clock and does not.
				Printf("  %s\n", statedETA(r))
			}
			printNotifications(root, r, remote.RunStatus{})
			continue
		}
		noteRunOver(root, r, st)
		switch v := judgeRun(r, st); v.outcome {
		case outcomeGone:
			Printf("  state    gone (the run directory is no longer on %s)\n", r.Host)
		case outcomeFinished:
			Printf("  state    finished (exit %d) — collect with `dross verify results %s`\n", st.ExitCode, r.Phase)
		case outcomeFailedPackage, outcomeFailedEarly, outcomeDead:
			Printf("  state    failed — %s\n", v.why)
			Printf("  %s\n", readProgress(root, r, st, nil).said)
		case outcomeScheduled:
			Printf("  state    scheduled\n")
			// One reason per line: the --at line above already explains a
			// run waiting for its instant, so only a run past that (or with
			// none) says what else it waits on.
			if why := scheduledWaitLine(r, st, statusNow()); why != "" {
				Printf("  %s\n", why)
			}
			// Not started, so nothing has elapsed: however long ago the
			// dispatch was, the time went on the lock or the --at wait.
			Printf("  %s\n", statedETA(r))
		case outcomeRunning:
			Printf("  state    running\n")
			Printf("  %s\n", runningETALine(r, st, statusNow()))
		default:
			Printf("  state    can't be confirmed — %s\n", v.why)
		}
		printNotifications(root, r, st)
	}
	return nil
}

// runProgress is how far a detached run that died or failed got, for the user.
type runProgress struct {
	// said is one line, which reads on from "it " as well as on its own.
	said string
	// resumes is whether said promises that --detach uses what the run finished.
	resumes bool
	// connectionLost is salvagedRun's: the run may have finished more than said has.
	connectionLost bool
}

// readProgress is the runProgress of rec, by what detachStatus says of it: st and
// statusErr. It writes no file. A phase record that is there and cannot be read is
// a warning on stderr, the one the verify itself gives (loadEarlierRun).
//
// The files are the ones the run was to answer for, those it was told to reuse
// included. Whether one was edited since is not looked at here. The verify that
// resumes the run does that, and says so.
func readProgress(root string, rec localstore.DetachedRun, st remote.RunStatus, statusErr error) runProgress {
	repoDir := filepath.Dir(root)
	got := salvageRun(repoDir, rec, st, statusErr)
	p := runProgress{connectionLost: got.connectionLost}
	if len(got.finished) == 0 {
		p.said = "can't be resumed: " + got.reason
		return p
	}
	plan, err := salvagePlan(repoDir, rec)
	if err != nil {
		// salvageRun has just read it, so this takes a bug.
		p.said = "can't be resumed: " + err.Error()
		return p
	}
	files := slices.Concat(plan.Files, plan.Carry)
	slices.Sort(files)
	n, m := len(got.finished), len(slices.Compact(files))
	count := fmt.Sprintf("%d of %d in-scope files", n, m)
	if got.connectionLost {
		// No promise: --detach refuses, or goes on without what could not be read.
		p.said = fmt.Sprintf("finished at least %s: %s", count, got.reason)
		return p
	}

	// By the rule a verify goes by (CombinedPrior), which resumes a run only for a
	// result that the phase's record does not have. A record that cannot be read has
	// none, there as here. One that needs nothing of the run comes back as it is.
	var recorded *verify.Tests
	var verdict *verify.Verify
	phases, err := phase.List(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not list the phases to read what is on record for %s: %v\n", rec.Phase, err)
	}
	if i := slices.Index(phases, rec.Phase); i >= 0 {
		// The name as the directory has it: the record's is never made into a path.
		recorded, verdict, _ = loadEarlierRun(root, phases[i])
	}
	combined := verify.CombinedPrior(recorded, verdict, got.legs, plan.Scope)
	p.resumes = combined != nil && combined != recorded
	switch {
	case !p.resumes:
		p.said = "finished " + count + ", all of them on record already, so there is nothing to resume"
	case n == m:
		p.said = fmt.Sprintf("finished all %d in-scope files, so nothing is left to measure; `dross verify %s --detach` writes the record from them", m, rec.Phase)
	default:
		p.said = fmt.Sprintf("finished %s; `dross verify %s --detach` resumes it", count, rec.Phase)
	}
	if got.reason != "" {
		p.said += " (" + got.reason + ")"
	}
	return p
}

// statedETA renders the estimate a run's record kept from dispatch: the
// rounded figure with its basis, or why there was none. An ETA is only ever
// printed with its basis, so a record holding minutes but no basis — which
// stamp never writes — reads as no ETA rather than a bare number. A record
// with neither predates the estimate.
func statedETA(r localstore.DetachedRun) string {
	switch {
	case r.ETAMinutes > 0 && r.ETABasis != "":
		return fmt.Sprintf("ETA ~%s (%s, stated at dispatch)", mutationtiming.FormatMinutes(r.ETAMinutes), r.ETABasis)
	case r.ETAMinutes == 0 && r.ETABasis != "":
		return "no ETA (" + r.ETABasis + ")"
	default:
		return "no ETA was stated at dispatch"
	}
}

// runningETALine sets a running run's elapsed time beside its stated ETA.
//
// Elapsed is host now − host started, both read in the one status round trip,
// so neither the wait for the host lock nor skew between this machine and the
// host is counted. A run whose host wrote no started stamp — dispatched by a
// dross from before the stamp existed — falls back to now − DispatchedAt on
// this machine's clock, labelled "since dispatch". That figure includes any
// lock wait, so it is never judged past the ETA: a run that queued for an hour
// is not late.
func runningETALine(r localstore.DetachedRun, st remote.RunStatus, now time.Time) string {
	elapsed, since := st.Now.Sub(st.Started), ""
	if st.Started.IsZero() || st.Now.IsZero() {
		elapsed, since = now.Sub(r.DispatchedAt), " since dispatch"
	}
	mins := max(int(elapsed/time.Minute), 0)
	head := "elapsed " + mutationtiming.FormatMinutes(mins) + since
	eta := statedETA(r)
	switch {
	case r.ETAMinutes == 0 || r.ETABasis == "":
		return head + "; " + eta
	case since != "":
		return head + ", " + eta
	case mins > r.ETAMinutes:
		return head + ", past " + eta
	default:
		return head + " of " + eta
	}
}

// scheduledWaitLine is what a scheduled run is waiting on, beyond a future
// --at — or "" when the --at line has already said it.
//
// The lock state comes from the SAME status round trip (StatusScript carries
// LockStatusScript), so naming the holder costs no second probe. The holder
// is only named when it is someone else: a lock held by this record's own run
// id is the job racing its own state write, not a wait. A stale record is
// nobody's, its own run id included: the process that wrote it is gone, so
// whatever holds the lock is something else, and the run is waiting on that.
func scheduledWaitLine(rec localstore.DetachedRun, st remote.RunStatus, now time.Time) string {
	if rec.Scheduled() && rec.ScheduledFor.After(now) {
		return ""
	}
	return scheduledReason(rec, st, now)
}

// scheduledReason renders why a scheduled run has not started, for the
// results verb's one-line refusal and the status listing alike.
func scheduledReason(rec localstore.DetachedRun, st remote.RunStatus, now time.Time) string {
	switch {
	case rec.Scheduled() && rec.ScheduledFor.After(now):
		return fmt.Sprintf("scheduled for %s (host clock)", rec.ScheduledFor.Format(time.RFC3339))
	case !st.HasLock:
		// The probe's lock lines were absent (ParseStatus tolerates that).
		// The listing stays useful; the reason is honestly unknown.
		return "not started yet (could not read the host lock)"
	case !st.Lock.Held:
		return "not started yet"
	case st.Lock.Holder.Stale:
		// Ahead of the run id: a leftover record can carry this run's own.
		return remote.WaitLine(st.Lock.Holder)
	case st.Lock.Holder.RunID == rec.RunID:
		return "starting (holds the host lock)"
	case st.Lock.Holder.IsZero():
		return "waiting on the host lock (holder not yet recorded)"
	default:
		return remote.WaitLine(st.Lock.Holder)
	}
}

// cancelDetached stops a run on its host, removes what it left there and drops
// the record.
//
// The record is cleared only after the host teardown is attempted, and the
// teardown reaches the host it was DISPATCHED to for the same reason the fetch
// does — cancelling on whichever host is preferred today would leave the real
// run alive while reporting it stopped.
//
// Only a run the host showed to be alive, and saw end, is reported cancelled.
func cancelDetached(phaseID string) error {
	root, err := FindRoot()
	if err != nil {
		return err
	}
	repoDir := filepath.Dir(root)
	rec, err := localstore.FindDetachedRun(root, repoDir, phaseID)
	if err != nil {
		return err
	}
	if rec == nil {
		// An error rather than a silent success: a mistyped phase id would
		// otherwise report a cancellation that never happened, while the real
		// run keeps burning the host's night.
		return fmt.Errorf("phase %q has no detached run to cancel on this machine", phaseID)
	}

	dirs := hostDirsOf(*rec)
	if err := noteLeftovers(root, dirs); err != nil {
		return fmt.Errorf("run %s was not cancelled: %w", rec.RunID, err)
	}
	outcome, pushStopped, cerr := cancelOnHost(*rec)
	if cerr == nil {
		forgetLeftover(root, dirs[0])
	}

	pushOpen := !pushStopped && pushIsOpen(root, *rec, remote.PushStatus{})

	removed, err := localstore.ClearDetachedRunID(root, repoDir, phaseID, rec.RunID)
	var replaced *localstore.RunReplacedError
	if err == nil || errors.As(err, &replaced) {
		awaitSender(root, *rec)
	}
	if pushOpen {
		warnPush(*rec)
	}
	if replaced != nil {
		if cerr != nil {
			warnLeftover(dirs[0], cerr)
		}
		// The reports this run kept are the new run's to keep or let go.
		return fmt.Errorf("this cancel was for run %s on %s (%s), which a dispatch replaced meanwhile: %w.\n"+
			"That run was left alone. To cancel it as well, run `dross verify status --cancel %s` again",
			rec.RunID, rec.Host, cmp.Or(string(outcome), "the host gave no answer"), replaced, phaseID)
	}
	// Beside what the host said, if that was an error: the run may still be going.
	if err != nil {
		return errors.Join(err, cerr)
	}
	if !removed {
		return errors.Join(fmt.Errorf("phase %q had a run recorded but it could not be cleared", phaseID), cerr)
	}
	dropLeftovers(root, dirs[1:])
	if outcome == "" {
		// The record is gone either way — keeping it would block a re-dispatch
		// over a host that may simply be down — but the user is told plainly
		// that something may still be running there.
		if !errors.Is(cerr, remote.ErrTransport) {
			return fmt.Errorf("dropped the record for %s, but could not stop run %s on %s: %w\n"+
				"It may still be running there", phaseID, rec.RunID, rec.Host, cerr)
		}
		return fmt.Errorf("dropped the record for %s, but could not reach %s to stop run %s: %w\n"+
			"If that host comes back, %s may still be running there",
			phaseID, rec.Host, rec.RunID, cerr, rec.RunID)
	}
	if cerr != nil {
		warnLeftover(dirs[0], cerr)
	}
	switch outcome {
	case remote.CancelKilled:
		Printf("cancelled %s (%s on %s)\n", phaseID, rec.RunID, rec.Host)
	case remote.CancelNothing:
		Printf("nothing was killed: %s's run had already ended (%s on %s). Its record is cleared\n",
			phaseID, rec.RunID, rec.Host)
	case remote.CancelNotOurs:
		Printf("nothing was killed: %s's run had already ended (%s on %s), and its process id now belongs to something else. Its record is cleared\n",
			phaseID, rec.RunID, rec.Host)
	default:
		Printf("%s's record is cleared, but run %s may still be running on %s: the host could not confirm that it ended\n",
			phaseID, rec.RunID, rec.Host)
	}
	return nil
}

// finishVerify turns a completed mutation run into this phase's artefacts:
// stamps where it was measured, records the files that no longer exist,
// classifies every survivor's lifecycle, writes tests.json and the verify.toml
// skeleton, and reports the run.
//
// It is a SEAM rather than a tidy-up. The attached run reaches it having just
// blocked on RunScoped; a detached run reaches it hours later, in a different
// session, holding a report fetched off a host. Everything after the mutants
// stop moving must be identical for the two, because a detached verdict that
// differed from an attached one in any of these steps would be a second-class
// artefact the /dross-verify judgement step could not read the same way — and
// the difference would be invisible, since both produce a plausible file.
//
// measuredOn is passed IN rather than derived here. The attached path knows it
// from the adapters that actually ran; the detached path knows it from the
// record written at dispatch, which is the host that measured the report — and
// re-deriving it at fetch time would read today's grant rather than the machine
// whose numbers these are.
func finishVerify(root, phaseID string, spec *phase.Spec, t *verify.Tests, measuredOn string, gone []string) error {
	src := openMeasuredSource(filepath.Dir(root), treefp.Measured{Commit: t.MeasuredCommit, Tree: t.MeasuredTree})
	return finishVerifyFrom(src, root, phaseID, spec, t, measuredOn, gone)
}

// finishVerifyFrom is finishVerify with the survivors identified by what src reads.
func finishVerifyFrom(src *measuredSource, root, phaseID string, spec *phase.Spec, t *verify.Tests, measuredOn string, gone []string) error {
	t.MeasuredOn = measuredOn
	// Deleted paths stay in the record — they are part of what the phase did —
	// but as a skip with an honest reason rather than as an argument to a
	// mutation tool. It replaces a skip kept from a run when the file was there.
	t.Skipped = slices.DeleteFunc(slices.Clone(t.Skipped), func(s verify.SkippedFile) bool { return slices.Contains(gone, s.File) })
	for _, f := range gone {
		t.Skipped = append(t.Skipped, verify.SkippedFile{
			File:   f,
			Reason: "file no longer exists in the working tree",
		})
	}

	// Lifecycle classification runs BEFORE tests.json is written, so the
	// persisted record carries each survivor's key and state. The store is read
	// from the repo root, never from the phase dir: an acceptance recorded
	// during one phase has to keep suppressing in the next one.
	store, accepted, routed, err := currentDispositions(root)
	if err != nil {
		return err
	}
	repoRoot := filepath.Dir(root)
	lc := verify.ApplyLifecycle(t, accepted, routed, src)

	testsPath, verifyPath := verify.FilePaths(root, phaseID)
	// The one place tests.json is written, called twice and only ever after the
	// survivors are classified: here, because building a profile runs the Go
	// toolchain and a run that took hours has to be on disk before anything that
	// can die; and again once the split has stamped each placement.
	saveTests := func() error { return t.Save(testsPath) }
	if err := saveTests(); err != nil {
		return err
	}

	ids := make([]string, 0, len(spec.Criteria))
	for _, c := range spec.Criteria {
		ids = append(ids, c.ID)
	}
	v := verify.Skeleton(t, ids)
	// The one step that reads the work tree whatever was measured: a profile can
	// only be built from files on disk. An edit since the run can move survivors
	// between the uncoverable and test-gap counts, and changes nothing else.
	var prof *survivor.Profile
	if pkgs := verify.NotCoveredPackages(t); len(pkgs) > 0 {
		prof = notCoveredProfileFn(repoRoot, pkgs)
	}
	verify.SplitNotCovered(v, t, profileClassifier{repoRoot: repoRoot, prof: prof})
	if err := saveTests(); err != nil {
		return err
	}
	appendStalenessNotes(v, repoRoot, store)
	if err := v.Save(verifyPath); err != nil {
		return err
	}

	printVerifySummary(t, v)
	printLifecycleSummary(lc, v.Summary.UnclassifiedInScope)
	src.printWorkTreeReads(t)
	if t.MeasuredTree != "" {
		reportTreeDrift(repoRoot, t.MeasuredTree)
	}
	recordVerifyOutcome(t, v)
	// absorbs: dross issue phase sync <phase> --status uat
	return verifyBoardUAT(phaseID)
}

// exitVerifyBoardFailed is a verify whose artefacts were written but whose
// board could not be moved to uat: the measurement stands, so it must not
// read as a mutation-tool failure (1) or as any results or host state.
const exitVerifyBoardFailed = 16

// verifyBoardUAT moves the phase's board issue to uat once tests.json and
// verify.toml are on disk, narrating on a `board:` line. A failure is
// reported after the artefacts, never instead of them; board sync off says so.
func verifyBoardUAT(phaseID string) error {
	ctx, enabled, err := openBoard()
	if err == nil && !enabled {
		Printf("board: off\n")
		return nil
	}
	if err == nil {
		ctx.Out = &labelWriter{label: "board: "}
		err = boardsync.SyncPhase(ctx, phaseID, "uat", false)
	}
	if err != nil {
		Printf("board: FAILED: %v — the verify artefacts are written; retry with `dross issue phase sync %s --status uat`\n", err, phaseID)
		return &ExitCodeError{Code: exitVerifyBoardFailed, Err: fmt.Errorf("board uat sync: %w", err)}
	}
	return nil
}

// measuredTreeFn takes the tree a verify run measures (treefp.MeasuredTree). A
// seam so a test can make the capture fail.
var measuredTreeFn = treefp.MeasuredTree

// captureTreeFn is the whole capture a detached dispatch runs — git or not —
// so a dispatch test can see where it falls among probe, push and spawn.
var captureTreeFn = captureMeasuredTree

// captureMeasuredTree takes the tree a run is about to measure in repoDir.
//
// In a git work tree a failure refuses: a verdict written without its tree
// reads as one recorded before trees were kept, and ship would let it through
// with only a warning. Outside git there is no tree to take, and nothing a
// stale verdict could ship from: the run records none and says so once.
//
// "Outside git" is decided by the absence of any .git above repoDir, never by
// a git command failing: a missing git binary, a safe.directory refusal or a
// corrupt repository all fail that command inside a real work tree, and
// reading any of them as "not git" would let the run record no tree.
func captureMeasuredTree(repoDir string) (treefp.Measured, error) {
	if !underGitDir(repoDir) {
		Print("verify: not a git work tree — no measured tree recorded, so this verdict's freshness will read as unknown")
		return treefp.Measured{}, nil
	}
	m, err := measuredTreeFn(repoDir)
	if err != nil {
		return treefp.Measured{}, fmt.Errorf("refusing to measure: could not fingerprint the tree this run would measure: %w", err)
	}
	return m, nil
}

// underGitDir reports whether dir or any directory above it holds a .git —
// a repository's directory or a linked worktree's file.
func underGitDir(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return true // cannot rule git out, so do not
	}
	for {
		if _, err := os.Lstat(filepath.Join(abs, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return false
		}
		abs = parent
	}
}

// reportTreeDrift re-takes the tree after the run and names every path that
// moved since it was measured — an edit made while the run was going, or
// output a tool wrote outside .gitignore. The verdict stands for the tree as
// measured, so ship will read it stale until those paths are re-measured.
func reportTreeDrift(repoDir, measured string) {
	now, err := measuredTreeFn(repoDir)
	if err != nil {
		Printf("verify: could not re-check the tree after the run (%v) — ship will compare it\n", err)
		return
	}
	if now.Tree == measured {
		return
	}
	paths, err := treefp.Diff(repoDir, measured, now.Tree)
	if err != nil {
		Printf("verify: the tree changed since it was measured, and the changed files could not be listed: %v\n", err)
		return
	}
	Printf("verify: %d file(s) changed since the tree was measured — this verdict covers the tree as measured:\n", len(paths))
	for _, p := range paths {
		Printf("  %s\n", p)
	}
	Print("  A path a mutation tool wrote belongs in .gitignore; any other change needs a re-verify before ship.")
}

// verifyFinalize records a telemetry outcome event with the resolved
// verdict from a verify.toml that the LLM (via /dross-verify) has
// filled in. The mechanical `dross verify <phase>` always emits a
// pending-verdict event; this is the second event closing the loop.
//
// Verdict must be pass | partial | fail. Pending or unknown verdicts
// are rejected so the slash command can't accidentally finalize a
// half-filled skeleton.
func verifyFinalize() *cobra.Command {
	return &cobra.Command{
		Use:   "finalize <phase-id>",
		Short: "Record the resolved verdict from verify.toml as a telemetry outcome event",
		Long: "Reads .dross/phases/<phase>/verify.toml after /dross-verify (the LLM step) " +
			"has written the final verdict, and emits a telemetry outcome event so " +
			"`dross stats` and downstream gates can see the pass/partial/fail resolution.\n\n" +
			"Verdict must be pass | partial | fail. Pending or unknown is rejected — " +
			"finalize the verify.toml first.",
		Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			phaseID := args[0]
			root, err := FindRoot()
			if err != nil {
				return err
			}
			recorded, verdict, err := finalizeVerify(root, phaseID)
			if err != nil {
				return err
			}
			if !recorded {
				// A markVerified that failed after the marker landed leaves the
				// phase at complete; heal it here, never past complete.
				s, err := state.Load(filepath.Join(root, state.File))
				if err != nil {
					return err
				}
				if s.CurrentPhase != phaseID || s.CurrentPhaseStatus != "complete" {
					Printf("verify finalize: %s — verdict=%s already recorded\n", phaseID, verdict)
					return nil
				}
				Printf("verify finalize: %s — verdict=%s already recorded; status not verified — healing\n", phaseID, verdict)
				return markVerified(root, phaseID, verdict)
			}
			Printf("verify finalize: %s — verdict=%s recorded\n", phaseID, verdict)
			// Here and not in finalizeVerify: ship and phase complete heal
			// through that, and must not walk a shipped phase back.
			// absorbs: dross state set current_phase_status verified
			// absorbs: dross state touch "verified <phase-id>: <verdict> (<criteria-covered>/<total>, mutation <score>)"
			return markVerified(root, phaseID, verdict)
		},
	}
}

// markVerified sets current_phase_status=verified and appends the verified
// history entry: "verified <id>: <verdict> (<covered>/<total>, mutation <score>)".
// The status belongs to the current phase, so it is left alone when that is a
// different one: a rescored phase is often finalized after the work moved on.
func markVerified(root, phaseID, verdict string) error {
	_, verifyPath := verify.FilePaths(root, phaseID)
	v, err := verify.LoadVerify(verifyPath)
	if err != nil {
		return fmt.Errorf("read verify.toml: %w", err)
	}
	if v == nil {
		return fmt.Errorf("verify.toml not found at %s", verifyPath)
	}
	covered, total := v.Summary.CriteriaCovered, v.Summary.CriteriaTotal
	if len(v.Criteria) > 0 {
		covered, total = 0, len(v.Criteria)
		for _, c := range v.Criteria {
			if c.Status == "covered" {
				covered++
			}
		}
	}
	score := v.Summary.MutationStatus
	if score == "measured" {
		score = strconv.FormatFloat(v.Summary.MutationScore, 'f', 2, 64)
	}
	path := filepath.Join(root, state.File)
	s, err := state.Load(path)
	if err != nil {
		return err
	}
	if s.CurrentPhase == "" || s.CurrentPhase == phaseID {
		s.CurrentPhaseStatus = "verified"
	}
	s.Touch(fmt.Sprintf("verified %s: %s (%d/%d, mutation %s)", phaseID, verdict, covered, total, score))
	return s.Save(path)
}

// finalizeVerify records the resolved verdict from a phase's
// verify.toml as a telemetry outcome event, exactly once. The
// `finalized` marker in verify.toml is the idempotency guard: a second
// call (manual re-run, or a downstream gate healing after a manual
// finalize) is a no-op. Callers: `dross verify finalize`, plus the
// auto-heal in `dross ship` and `dross phase complete`.
//
// Returns recorded=true when this call emitted the event, false when
// it was already recorded. Errors on a missing verify.toml or an
// unresolved verdict — healing must never invent a verdict — and on a
// pass over an orphaned acceptance or a failed mutation leg.
func finalizeVerify(root, phaseID string) (recorded bool, verdict string, err error) {
	testsPath, verifyPath := verify.FilePaths(root, phaseID)
	v, err := verify.LoadVerify(verifyPath)
	if err != nil {
		return false, "", fmt.Errorf("read verify.toml: %w", err)
	}
	if v == nil {
		return false, "", fmt.Errorf("verify.toml not found at %s — run `dross verify %s` first", verifyPath, phaseID)
	}
	switch v.Verify.Verdict {
	case "pass", "partial", "fail":
		// ok — accepted final verdicts
	case "pending", "":
		return false, v.Verify.Verdict, fmt.Errorf("verify.toml verdict is %q — fill in pass | partial | fail before finalizing", v.Verify.Verdict)
	default:
		return false, v.Verify.Verdict, fmt.Errorf("verify.toml verdict %q is not one of pass | partial | fail", v.Verify.Verdict)
	}
	if v.Verify.Finalized {
		return false, v.Verify.Verdict, nil
	}
	// Optional: absent (nil, no error) after a manual cleanup. Unreadable only
	// stops a pass; partial and fail are recorded from verify.toml's summary.
	t, testsErr := verify.LoadTests(testsPath)
	if v.Verify.Verdict == "pass" {
		if err := refuseOrphanedAcceptances(root); err != nil {
			return false, v.Verify.Verdict, err
		}
		if err := refuseFailedLegs(phaseID, v, t, testsPath, testsErr); err != nil {
			return false, v.Verify.Verdict, err
		}
	}
	recordVerifyOutcome(t, v)
	v.Verify.Finalized = true
	v.Verify.FinalizedAt = time.Now().UTC()
	if err := v.Save(verifyPath); err != nil {
		return true, v.Verify.Verdict, fmt.Errorf("write finalized marker to verify.toml: %w", err)
	}
	return true, v.Verify.Verdict, nil
}

// refuseOrphanedAcceptances is finalize's half of the structural-orphan gate:
// a pass verdict cannot be recorded while the LIVE store holds an acceptance
// whose file is gone or whose text is no whole line of it.
//
// It re-derives the orphans from the tree rather than trusting verify.toml's
// BLOCKING findings, because the record is editable and the tree is the fact —
// deleting the finding by hand must not unlock pass. It uses the same
// predicate verify reports with (survivor.StructuralOrphans, nil observed), so
// run-scoped staleness never blocks here either. partial and fail are not
// gated: recording an honest non-pass verdict is always allowed. Ship and
// phase complete inherit this through their finalize auto-heal.
func refuseOrphanedAcceptances(root string) error {
	store, err := survivor.Load(survivor.Path(root))
	if err != nil {
		return err
	}
	orphans := survivor.StructuralOrphans(filepath.Dir(root), store)
	if len(orphans) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "verdict=pass refused: %d orphaned acceptance(s) in .dross/%s suppress nothing and no run can revive them — retire each first:",
		len(orphans), survivor.StoreFile)
	for _, o := range orphans {
		fmt.Fprintf(&b, "\n  %s (%s) — %s — dross survivor retire %s", o.File, o.Key, o.Reason, o.Key)
	}
	return errors.New(b.String())
}

// verifyStdoutIsTTY decides whether a leg's tool stream also reaches the
// terminal live (a human) or only its run log (an agent). A test swaps it.
var verifyStdoutIsTTY = runlog.StdoutIsTerminal

// streamLegs gives every adapter that can stream (mutation.Streamer) its own
// run log, verify-<phase>-<adapter>-<ts>.log, so the per-mutant stream lands
// there rather than in the conversation; a human on a terminal still watches
// it live. The returned func closes the logs and prints each kept one's path.
// A leg that never ran never wrote, so it leaves no log (the file is lazy).
func streamLegs(repoDir, phaseID string, adapters []mutation.Adapter) func() {
	type leg struct {
		name string
		log  *runlog.Log
	}
	var legs []leg
	for _, a := range adapters {
		s, ok := a.(mutation.Streamer)
		if !ok {
			continue
		}
		l := runlog.Open(repoDir, runlog.Name{Kind: runlog.KindVerify, Phase: phaseID, Leg: a.Name()},
			runlog.Options{Terminal: runlog.Stderr, Echo: verifyStdoutIsTTY()})
		s.SetStream(l)
		legs = append(legs, leg{a.Name(), l})
	}
	return func() {
		for _, lg := range legs {
			lg.log.Close()
			if p := lg.log.Path(); p != "" {
				Printf("verify log (%s): %s\n", lg.name, p)
			}
		}
	}
}

// detachFetchLog pulls a detached run's host-side stream (<runDir>/log, which
// the run's script writes) to local, through the same audited fetch the
// reports take.
var detachFetchLog = func(t remote.Target, runDir, local string) error {
	argv, err := remote.FetchArgs(t, path.Join(runDir, "log"), local)
	if err != nil {
		return err
	}
	return classifyFetch(t.Host, runDetachArgv(argv))
}

// collectHostLog copies a detached run's host-side stream into a fresh verify
// run log and prints its path. The log is a convenience, never evidence: a
// fetch that fails is a note, and the collect carries on.
//
// The copy is for a person to read, so the run's beats are left out: there is one
// every few seconds, for hours.
func collectHostLog(repoDir, phaseID, leg string, rec localstore.DetachedRun) {
	dir, err := os.MkdirTemp("", "dross-host-log-")
	if err != nil {
		Printf("log unavailable: %v\n", err)
		return
	}
	defer os.RemoveAll(dir)
	local := filepath.Join(dir, "log")
	if err := detachFetchLog(remote.Target{Host: rec.Host, Workdir: rec.Workdir}, rec.RunDir, local); err != nil {
		Printf("log unavailable: %v\n", err)
		return
	}
	text, err := os.ReadFile(local)
	if err != nil {
		Printf("log unavailable: %v\n", err)
		return
	}
	l := runlog.Open(repoDir, runlog.Name{Kind: runlog.KindVerify, Phase: phaseID, Leg: leg}, runlog.Options{Terminal: runlog.Stderr})
	if text = mutation.WithoutLogBeats(text, rec.RunID); len(text) > 0 {
		l.Write(text)
	}
	l.Close()
	// The log file is created on its first Write, so a fetch that copied an
	// empty host log leaves no path — and printing nothing would read as a
	// collect that never tried. Exactly one of the two lines prints, always.
	switch p := l.Path(); {
	case l.Err() != nil:
		Printf("log unavailable: %v\n", l.Err())
	case p == "":
		Printf("log unavailable: the host log was empty\n")
	default:
		Printf("verify log (%s, from %s): %s\n", leg, rec.Host, p)
	}
}

// configuredAdaptersFn is the seam a refusal test substitutes to prove verify
// did not shell out. It is what makes "refused" different from "refused after
// spawning gremlins" — and gremlins runs the untrusted repo's Go tests, which is
// the code execution the consent gate exists to prevent.
var configuredAdaptersFn = configuredAdaptersFor

// mutationTuning is the in-package name for mutationcfg.Tuning — the
// machine-local half of every adapter's construction, resolved once by
// mutationcfg.ResolveTuning and applied at both construction sites (verify
// here, the survivor drain's gremlins run).
type mutationTuning = mutationcfg.Tuning

// hostLock mints the run's identity on the host lock, once, for both
// construction sites: the project name, the phase (empty for a drain, which
// has none) and a fresh run id, with the caller's wait policy. Every adapter
// built from the resulting tuning shares the one Target, so a waiter on the
// host sees one identity for the whole run — and a remote target with no
// holder is refused by the launcher, so there is no path from this table to
// an unnamed hold.
func hostLock(p *project.Project, phaseID string, wait remote.WaitPolicy) remote.LockSpec {
	return remote.LockSpec{
		Holder: remote.Holder{Project: p.Project.Name, Phase: phaseID, RunID: newRunID(time.Now())},
		Wait:   wait,
	}
}

// localSource is the Source cmd hands mutationcfg: grants and tuning knobs
// from local.toml, the remote pool walk (with its notices) for host selection,
// the stack profile's cache vars, and the lock identity a selected host is
// held under. The pool walk stays here on purpose — it narrates skipped hosts
// to the user, which is a command's concern.
func localSource(root string, lock remote.LockSpec) mutationcfg.Source {
	repoDir := filepath.Dir(root)
	return mutationcfg.Source{
		Lock:   lock,
		Grants: func() ([]*remote.Target, error) { return localstore.ReadRemoteGrants(root, repoDir) },
		Tuning: func() (int, int, error) { return localstore.ReadMutationTuning(root) },
		Select: func(targets []*remote.Target) (*remote.Target, mutationcfg.Selection, error) {
			target, pool, err := selectRemoteTarget(targets, nil)
			if err != nil {
				return nil, mutationcfg.Selection{}, err
			}
			if target == nil {
				return nil, mutationcfg.Selection{Fallback: true, Why: pool.Why}, nil
			}
			return target, mutationcfg.Selection{Cores: pool.Candidates[0].Ready.Cores}, nil
		},
		CacheVars: profileCacheVars,
	}
}

// measuredOnOf resolves a run's provenance from the adapters it used and the
// tuning that produced them.
//
// The adapter walk lives in internal/verify (MeasuredOnAdapters), where the
// per-leg stamp is also taken. Asking the same question twice, from two type
// switches, is how a run's summary comes to disagree with its own legs — and
// the disagreement is silent, since both produce a plausible string.
//
// A fallback is the case the adapters alone cannot express: they are local, so
// the adapter walk would call it a plain local run and lose the fact that a
// remote measurement was expected and did not happen. The tuning is the only
// thing that still remembers.
func measuredOnOf(adapters []mutation.Adapter, mt mutationTuning) string {
	if mt.FellBackFrom != "" {
		return verify.MeasuredAfterFallback(mt.FellBackFrom, mt.FallbackWhy)
	}
	return verify.MeasuredOnAdapters(adapters)
}

// profileCacheVars reads the toolchain cache variables the detected stack
// profile declares, so the mutation runner never holds a per-language table of
// its own (the locked cache_var_source decision).
//
// Every failure path returns nil rather than an error, deliberately. This is
// disk hygiene: a repo whose stack does not resolve, or whose user profile
// directory is unreadable, must still be verifiable. Failing a verify because
// the build cache could not be redirected would trade a bounded disk problem
// for an unusable command.
func profileCacheVars(p *project.Project, repoDir string) []string {
	if p == nil {
		return nil
	}
	profiles, err := stack.LoadAll()
	if err != nil {
		return nil
	}
	// The recorded id wins when there is one. Falling back to DETECTION when
	// there is not is what keeps this from being dead config: stack.profile is
	// newer than most project.toml files — dross's own does not carry it — and
	// a feature that silently does nothing for every repo onboarded before the
	// field existed is indistinguishable from one that was never wired up.
	id := strings.TrimSpace(p.Stack.Profile)
	if id == "" && repoDir != "" {
		id = stack.Detect(repoDir, profiles)
	}
	if id == "" || id == stack.Unsupported {
		return nil
	}
	sp := stack.ByID(profiles, id)
	if sp == nil {
		return nil
	}
	return sp.MutationCache.Vars
}

// configuredAdaptersFor is the production wrapper over mutationcfg.Configured
// with cmd's localSource: the adapters appropriate for the project, with the
// runtime prefix or the granted remote applied, plus the tuning it resolved —
// the caller needs the latter to record where the run's numbers actually came
// from. configuredAdaptersFn above is bound to it, so it stays a named
// function rather than a closure.
//
// phaseID and wait are the run's identity on the host lock: what a waiter is
// told it waits on, and how long this run waits for someone else.
func configuredAdaptersFor(p *project.Project, root string, skip bool, phaseID string, wait remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
	return mutationcfg.Configured(p, root, skip, localSource(root, hostLock(p, phaseID, wait)))
}

// configuredAdapters is configuredAdaptersFor with no phase and the waiting
// policy — the construction the wiring tests inspect, where which phase the
// run belongs to is not the question. Verify itself always goes through
// configuredAdaptersFn with the phase it was given.
func configuredAdapters(p *project.Project, root string, skip bool) ([]mutation.Adapter, mutationTuning, error) {
	return configuredAdaptersFor(p, root, skip, "", remote.Forever)
}

// mutationCandidates splits the scope's file set into what may be handed to a
// mutation adapter and what may not. The scope itself keeps every path —
// filtering a report has to recognise them all — but two kinds are held back:
//
//   - gone: paths no longer in the working tree. A deleted file cannot be
//     mutated, and passing one to `stryker --mutate` fails the whole leg. The
//     caller still records them, as skips with a reason.
//   - .dross/ bookkeeping: dropped entirely, from both lists. Every phase's
//     git diff necessarily contains its own spec.toml, plan.toml and
//     changes.json, so recording them as skips would seed four to six
//     permanent NOTEs into every verify.toml — a standing backlog no phase can
//     ever drain, which is what rule r-02 forbids.
//
// It takes []pathfence.Contained rather than []string because this is where a
// scope path meets the filesystem: the Stat below goes through the pathfence
// seam, so a caller that skipped the containment check has no value to pass and
// fails to build. containScope is the only way to get one.
//
// The RETURNS stay []string. dispatch feeds the mutation adapters and gone
// feeds the skip report, and both consume plain repo-relative paths — the
// containment guarantee is about what reached the filesystem, not about what
// the adapters are handed afterwards.
func mutationCandidates(files []pathfence.Contained) (dispatch, gone []string) {
	for _, c := range files {
		// Rel(), not String(): this is a repo-relative prefix test, and the
		// joined absolute form never carries a ".dross/" prefix. Neither
		// accessor reaches an os.* argument here, so both are legal under the
		// residual scan; only one of them is correct.
		f := c.Rel()
		if f == ".dross" || strings.HasPrefix(f, ".dross/") {
			continue
		}
		if _, err := pathfence.Stat(c); err != nil {
			gone = append(gone, f)
			continue
		}
		dispatch = append(dispatch, f)
	}
	return dispatch, gone
}

// recordVerifyOutcome writes a telemetry outcome event capturing the
// shape of this verify run — verdict, mutation score, file/criterion
// counts. Never logs file paths or criterion text.
//
// t may be nil (e.g. when finalizing after tests.json was cleaned up
// or never written). When nil, falls back to the summary block in
// verify.toml, which the LLM populates during /dross-verify.
func recordVerifyOutcome(t *verify.Tests, v *verify.Verify) {
	counts := map[string]int{
		"criteria": len(v.Criteria),
		"findings": len(v.Findings),
	}
	nums := map[string]float64{}

	if t != nil {
		counts["languages"] = len(t.Languages)
		counts["skipped"] = len(t.Skipped)
		files := 0
		killed := 0
		survived := 0
		timeouts := 0
		for _, lr := range t.Languages {
			files += len(lr.Files)
			if lr.Mutation != nil {
				killed += lr.Mutation.Killed
				survived += lr.Mutation.Survived
				timeouts += lr.Mutation.Timeout
			}
		}
		counts["files"] = files
		counts["mutants_killed"] = killed
		counts["mutants_survived"] = survived
		// Both counts are already post-filter — Tests carries the in-scope
		// reports — so this IS the in-scope score, and it is computed by the
		// same mutation.PooledScore that writes verify.toml's number. The two
		// used to diverge as soon as a run had two legs or a single timeout,
		// which meant a phase's judgement depended on which surface you read.
		counts["mutants_in_scope"] = v.Summary.MutantsInScope
		counts["out_of_scope"] = len(t.OutOfScope)
		counts["mutants_timeout"] = timeouts
		if score := mutation.PooledScore(killed, survived, timeouts); score > 0 {
			nums["mutation_score"] = score
		}
	} else {
		counts["mutants_killed"] = v.Summary.MutantsKilled
		counts["mutants_survived"] = v.Summary.MutantsSurvived
		if v.Summary.MutationScore > 0 {
			nums["mutation_score"] = v.Summary.MutationScore
		}
	}

	tags := map[string]string{
		"verdict": v.Verify.Verdict,
	}
	if v.Summary.MutationStatus != "" {
		tags["mutation_status"] = v.Summary.MutationStatus
	}
	// Which sources the scope came from, so a run of degraded verifies is
	// visible in aggregate. A source name, never a path.
	if t != nil && t.Scope != nil {
		tags["scope_source"] = t.Scope.Source
	}
	recordVerifyPhaseOutcome(v.Verify.Phase, counts, nums, tags)
}

// recordVerifyPhaseOutcome mirrors RecordOutcomeEvent but stamps the
// phase id on the event. Verify events (mechanical pending + resolved
// finalize) need phase identity so `dross stats` can match a later
// resolved event to the pending one it closes; without it every
// mechanical run inflates the pending count forever. Same
// swallow-on-error guarantee as RecordOutcomeEvent.
func recordVerifyPhaseOutcome(phaseID string, counts map[string]int, numbers map[string]float64, tags map[string]string) {
	if !telemetryEnabled() {
		return
	}
	repoHash := ""
	if root, _, err := LocateRoot(); err == nil {
		repoHash = telemetry.HashRepo(filepath.Dir(root))
	}
	_ = telemetry.Append(telemetryPath(), telemetry.Event{
		Kind:     "outcome",
		Command:  "verify",
		Phase:    phaseID,
		Counts:   counts,
		Numbers:  numbers,
		Tags:     tags,
		RepoHash: repoHash,
	})
}

func printVerifySummary(t *verify.Tests, v *verify.Verify) {
	Printf("verify: phase %s\n", t.Phase)
	if len(t.Languages) == 0 && len(t.Skipped) == 0 {
		Print("  (nothing to mutation-test)")
	}
	for _, lr := range t.Languages {
		if lr.Error != "" {
			Printf("  %s (%s): %d files — adapter FAILED: %s\n", lr.Name, lr.Tool, len(lr.Files), lr.Error)
			continue
		}
		if lr.Mutation == nil {
			Printf("  %s (%s): %d files — no mutation report\n", lr.Name, lr.Tool, len(lr.Files))
			continue
		}
		m := lr.Mutation
		Printf("  %s (%s): %d files — killed=%d survived=%d (not_covered=%d) timeout=%d errors=%d score=%.2f\n",
			lr.Name, lr.Tool, len(lr.Files), m.Killed, m.Survived, m.NotCovered, m.Timeout, m.Errors, m.Score)
		for _, l := range verify.LegLines(lr) {
			Print(l)
		}
		// No per-leg efficacy. It used to drop every NOT COVERED mutant from its
		// denominator, count-0 test gaps included, and printed 1.00 beside
		// printOverallScore's split. That split is the only efficacy figure.
	}
	for _, s := range t.Skipped {
		Printf("  skipped %s — %s\n", s.File, s.Reason)
	}
	printScopeSummary(t, v)
	printOverallScore(v)
	switch v.Summary.MutationStatus {
	case verify.MutationFailed:
		// No "criterion coverage alone" here: that advice is for a run with
		// nothing to measure, and this one had files it never got to.
		Printf("  mutation status: failed — %s failed and no leg measured these changes. "+
			"Fix the failure named above and re-run `dross verify %s`.\n",
			strings.Join(failedTools(t), ", "), t.Phase)
	case verify.MutationOutOfScope:
		Print("  mutation status: out-of-scope — the adapters found mutants, but every one of them " +
			"landed in a file this phase never touched. Nothing here measures these changes; " +
			"/dross-verify will base the verdict on criterion coverage alone.")
	case verify.MutationUnmeasurable:
		Print("  mutation status: unmeasurable — adapter ran but instrumented 0 mutants " +
			"(likely the project's mutation scope excludes every touched file). " +
			"Score is 0/0 — /dross-verify will base the verdict on criterion coverage alone.")
	case verify.MutationSkipped:
		if everyFileExcluded(t) {
			// An adapter WAS there for these files; it was told to leave every
			// one alone. "No adapter ran" would send the reader looking for a
			// missing tool, so the skipped lines above say why, file by file.
			Print("  mutation status: skipped — nothing measured: every changed file was skipped " +
				"(each is named above with its reason). " +
				"Score is 0/0 — /dross-verify will base the verdict on criterion coverage alone.")
			break
		}
		Print("  mutation status: skipped — no adapter ran. " +
			"Score is 0/0 — /dross-verify will base the verdict on criterion coverage alone.")
	}
	Printf("\nWrote tests.json + verify.toml (verdict=%s — /dross-verify will fill criterion mappings).\n", v.Verify.Verdict)
}

// failedTools names the tool of every leg that errored, in the run's order.
func failedTools(t *verify.Tests) []string {
	var tools []string
	for _, lr := range t.Languages {
		if lr.Error != "" {
			tools = append(tools, lr.Tool)
		}
	}
	return tools
}

// everyFileExcluded reports whether the run recorded no leg and at least one
// skipped file carries a leg's exclusion label (mutation.ExclusionReason) —
// files an adapter supported and deliberately left unmutated. A run whose
// skipped files only ever lacked an adapter (docs-only, --skip-mutation) is
// not this: there, no adapter ran is the truth.
func everyFileExcluded(t *verify.Tests) bool {
	if len(t.Languages) > 0 {
		return false
	}
	for _, s := range t.Skipped {
		if mutation.ExclusionReason(s.Reason).Valid() {
			return true
		}
	}
	return false
}

// printOverallScore states the number the phase is judged on, with what it was
// computed over.
//
// A bare ratio is not a measurement anyone can act on: 0.90 over 10 mutants and
// 0.90 over 400 are the same number and not the same evidence. And a survivor
// the tooling cannot reach is a different fact from one the tests missed — so
// the uncoverable count is named too, which is what makes "0.90" and "1.00 on
// everything reachable" both visible at once.
//
// Both distinctions were being written into verify.toml notes BY HAND on every
// run of this milestone. A convention that has to be re-typed each time is one
// that belongs in the code.
func printOverallScore(v *verify.Verify) {
	if v.Summary.MutationStatus != verify.MutationMeasured {
		// The other statuses print their own line explaining that the score is
		// 0/0 and why. Adding a denominator to a number that means nothing
		// would dress it up as a measurement.
		return
	}
	Printf("  score: %.2f over %d in-scope mutant(s) — killed=%d survived=%d\n",
		v.Summary.MutationScore, v.Summary.MutantsInScope,
		v.Summary.MutantsKilled, v.Summary.MutantsSurvived)
	// Only when there are any. A line that is always present stops being read,
	// and "0 uncoverable" is not news. Only a no-block survivor leaves the
	// reachable denominator; the rest of NOT COVERED is named and stays in it.
	s := v.Summary
	if s.MutantsNoBlock > 0 {
		Printf("    of which %d uncoverable by construction (no go-cover block holds them) — "+
			"efficacy over the %d reachable = %.2f\n",
			s.MutantsNoBlock, s.MutantsInScope-s.MutantsNoBlock,
			mutation.PooledScore(s.MutantsKilled, s.MutantsSurvived-s.MutantsNoBlock, 0))
	}
	if s.MutantsTestGap > 0 {
		Printf("    of which %d NOT COVERED in a coverage block no test ran — a test gap, counted as reachable\n",
			s.MutantsTestGap)
	}
	if rest := s.MutantsNotCovered - s.MutantsNoBlock - s.MutantsTestGap; rest > 0 {
		Printf("    of which %d NOT COVERED unplaced (no coverage profile, or it shows the line running) — "+
			"counted as reachable\n", rest)
	}
}

// notCoveredProfileFn builds the profile verify splits NOT COVERED survivors
// against. It compiles the packages' tests with coverage and runs none of them
// (-run=^$): the split needs only WHERE the blocks are, since gremlins already
// measured that the line never ran — and running the suites here would repeat
// the internal/cmd leg on whichever machine collects the run.
var notCoveredProfileFn = func(repoRoot string, pkgs []string) *survivor.Profile {
	return survivor.RunCoverageProfile(repoRoot, append([]string{"-run=^$"}, pkgs...))
}

// profileClassifier places a NOT COVERED survivor with survivor.DeriveAt, the
// one rule for which positions are uncoverable, rather than a copy of it.
type profileClassifier struct {
	repoRoot string
	prof     *survivor.Profile
}

func (c profileClassifier) ClassifyNotCovered(file string, line, column int, op string) mutation.Placement {
	if filepath.Ext(file) != ".go" {
		// A Go profile says nothing about another language's file. Asking it
		// would find the file absent and call that a test gap.
		return mutation.Unplaced
	}
	switch survivor.DeriveAt(c.repoRoot, file, line, column, op, c.prof, true).Coverage {
	case survivor.CoverageNoBlock:
		return mutation.PlacementNoBlock
	case survivor.CoverageNotCovered:
		return mutation.PlacementTestGap
	}
	return mutation.Unplaced
}

// Holds asks about line 0, which no block can touch: a file the profile has
// answers "no block" there, and one it lacks answers "not covered".
func (c profileClassifier) Holds(file string) bool {
	return survivor.DeriveAt(c.repoRoot, file, 0, 0, "", c.prof, true).Coverage == survivor.CoverageNoBlock
}

// scopeFileListCap bounds how many scoped files are named before the line
// collapses to a count. Naming them is the point — a reader has to be able to
// see the scope was what they expected — but a fifty-file phase should not
// bury the score under its own file list.
const scopeFileListCap = 12

// printScopeSummary reports what the run scoped to, how much it filtered, and
// whether that view was complete.
//
// The in-scope mutant count sits beside the score deliberately: 0.50 over two
// mutants and 0.50 over two hundred are the same number and not the same
// evidence, and the locked decision was to surface the sample size rather than
// add a threshold that could launder a real survivor.
func printScopeSummary(t *verify.Tests, v *verify.Verify) {
	if t.Scope == nil {
		return
	}
	names := t.Scope.Files
	suffix := ""
	if len(names) > scopeFileListCap {
		suffix = fmt.Sprintf(" (+%d more)", len(names)-scopeFileListCap)
		names = names[:scopeFileListCap]
	}
	base := "no base resolved"
	if t.Scope.Base != "" {
		base = "base " + short(t.Scope.Base)
	}
	Printf("  scope: %d file(s) from %s, %s — %s%s\n",
		len(t.Scope.Files), t.Scope.Source, base, strings.Join(names, ", "), suffix)
	if v.Summary.MutationStatus == verify.MutationFailed {
		// 0.00 is the score of a suite that killed nothing. No leg got as far
		// as a mutant of this phase's, so there is no score to state.
		Print("  in-scope mutants: none measured")
	} else {
		Printf("  in-scope mutants: %d (score %.2f)\n", v.Summary.MutantsInScope, v.Summary.MutationScore)
	}
	if n := len(t.OutOfScope); n > 0 {
		Printf("  filtered %d out-of-scope survivor(s) — see `out_of_scope` in tests.json\n", n)
	}
	for _, d := range t.Scope.Degraded {
		Printf("  scope degraded: %s\n", d)
	}
	printRangeProvenance(t)
}

// printRangeProvenance says, per leg, how the scope was applied: `ranged` for
// the files the tool was told to narrow, `whole-file` with its reason for the
// rest. A leg that ranged nothing never prints the word "ranged" — a run that
// measured whole files must not read as a ranged one.
// constructLabel is what a readout prints for a range: the construct it was
// widened to, or a placeholder for a record written before ranges carried
// one. The placeholder is a statement about the RECORD, not the run — an old
// tests.json still loads and still says what it measured.
func constructLabel(r verify.EffectiveRange) string {
	if r.Construct == "" {
		return "construct unrecorded"
	}
	return r.Construct
}

func printRangeProvenance(t *verify.Tests) {
	for _, lr := range t.Languages {
		if n := len(lr.Ranges); n > 0 {
			Printf("  ranged %s %d file(s)\n", lr.Tool, n)
			// One line per range naming what it was widened to: the
			// construct is the claim, and a reader checks it against the
			// raw hunk without opening tests.json.
			for _, f := range sortedMapKeys(lr.Ranges) {
				for _, r := range lr.Ranges[f] {
					Printf("    %s:%d-%d (%s)\n", f, r.Start, r.End, constructLabel(r))
				}
			}
		}
		byReason := map[string][]string{}
		for f, reason := range lr.WholeFile {
			byReason[reason] = append(byReason[reason], f)
		}
		reasons := make([]string, 0, len(byReason))
		for r := range byReason {
			reasons = append(reasons, r)
		}
		sort.Strings(reasons)
		for _, r := range reasons {
			files := byReason[r]
			sort.Strings(files)
			suffix := ""
			if len(files) > scopeFileListCap {
				suffix = fmt.Sprintf(" (+%d more)", len(files)-scopeFileListCap)
				files = files[:scopeFileListCap]
			}
			Printf("  whole-file %s ×%d — %s: %s%s\n", lr.Tool, len(byReason[r]), r, strings.Join(files, ", "), suffix)
		}
	}
}

// workTreeIdentifier resolves a survivor's identity against the working tree.
//
// It reads through repoRoot but keys on the path the tool reported, so the key
// a verify run computes is the same one `dross survivor accept` recorded from
// any working directory. Resolving on an absolute path would mint a key nothing
// could ever match again.
type workTreeIdentifier struct{ repoRoot string }

func (w workTreeIdentifier) Identify(file string, line int, op string) (string, bool, error) {
	rel := reportedRel(w.repoRoot, file)
	res, err := survivor.ResolveAt(w.repoRoot, rel, line, op)
	if err != nil {
		return "", false, err
	}
	return res.Key, res.Ambiguous, nil
}

// reportedRel is a path a tool reported, as survivor keys spell it: relative to
// repoRoot and slash-separated.
func reportedRel(repoRoot, file string) string {
	if filepath.IsAbs(file) {
		if r, err := filepath.Rel(repoRoot, file); err == nil {
			file = r
		}
	}
	return filepath.ToSlash(file)
}

// currentDispositions reads what has been decided about survivors so far: the
// acceptance store, its key→reason map, and the key→target map of every route.
func currentDispositions(root string) (store *survivor.Store, accepted, routed map[string]string, err error) {
	if store, err = survivor.Load(survivor.Path(root)); err != nil {
		return nil, nil, nil, err
	}
	if accepted, err = acceptedReasons(store); err != nil {
		return nil, nil, nil, err
	}
	if routed, err = routedSurvivors(root); err != nil {
		return nil, nil, nil, err
	}
	return store, accepted, routed, nil
}

// acceptedReasons flattens the store into the key→reason map the classifier
// takes. Resolution failures are surfaced rather than swallowed: an acceptance
// whose reason cannot be resolved must not silently suppress a survivor.
func acceptedReasons(store *survivor.Store) (map[string]string, error) {
	out := map[string]string{}
	for _, a := range store.Accepted {
		reason, err := store.ReasonFor(a)
		if err != nil {
			return nil, fmt.Errorf("load survivors: %w", err)
		}
		out[a.Key] = reason
	}
	return out, nil
}

// routedSurvivors builds the key→target map from every phase's [[deferred]]
// entries. It walks all specs (via deferred.Collect) rather than just the
// current phase's: a survivor routed while phase A was current is still routed
// when phase B runs, and a phase-local read would resurrect it as unclassified
// debt the moment the phase changed.
//
// Dismissed entries are skipped — a dismissed item is triaged away, not parked
// at a destination — as are entries with no target, which are "someday" and
// therefore still unclassified.
func routedSurvivors(root string) (map[string]string, error) {
	entries, err := deferred.Collect(root)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, e := range entries {
		if e.Survivor == "" || e.Target == "" || e.Dismissed {
			continue
		}
		out[e.Survivor] = e.Target
	}
	return out, nil
}

// appendStalenessNotes reports acceptances whose subject is gone (c-5).
//
// A STRUCTURAL orphan — file gone, or stored text no whole normalized line of
// it — is BLOCKING. It used to be a NOTE on the grounds that a stale entry is
// bookkeeping and failing the next phase over it punishes the wrong phase. That
// reasoning did not survive contact with a real store: 216 such NOTEs were
// re-listed unchanged by every verify for weeks, each one an acceptance that
// suppressed nothing (its key can never be produced again) while reading as a
// live disposition. A NOTE nobody has to act on is a NOTE nobody acts on. The
// fix is one command, so the finding names it.
//
// The `stale acceptance: <file> (<key>) — <reason>` prefix is kept verbatim:
// it is what callers grep for.
//
// Run-scoped staleness never reaches here — verify passes no observed set — and
// an entry that could not be checked stays a NOTE: "could not look" is not
// "gone", and blocking on a permissions blip would push a user to retire a live
// acceptance.
func appendStalenessNotes(v *verify.Verify, repoRoot string, store *survivor.Store) {
	rep := survivor.StaleAcceptances(repoRoot, store)
	for _, s := range rep.Stale {
		if !survivor.IsStructural(s.Reason) {
			// Unreachable with a nil observed set; kept so a future caller
			// that passes one cannot turn run-scoped staleness into a block.
			v.Findings = append(v.Findings, verify.Finding{
				Severity: "NOTE",
				Text:     fmt.Sprintf("stale acceptance: %s (%s) — %s", s.File, s.Key, s.Reason),
			})
			continue
		}
		v.Findings = append(v.Findings, verify.Finding{
			Severity: "BLOCKING",
			Text: fmt.Sprintf("stale acceptance: %s (%s) — %s — it suppresses nothing and no run can revive it; retire it: dross survivor retire %s",
				s.File, s.Key, s.Reason, s.Key),
		})
	}
	for _, u := range rep.Unverifiable {
		v.Findings = append(v.Findings, verify.Finding{
			Severity: "NOTE",
			Text:     fmt.Sprintf("acceptance could not be checked: %s (%s) — %v", u.File, u.Key, u.Err),
		})
	}
}

// printLifecycleSummary prints the one line that makes the drain measurable:
// how many survivors are this phase's own, how many have a destination, how
// many are accepted, and how many still need a decision. The four counts sum to
// the run's survivor total by construction.
//
// gateCount is verify.toml's summary.unclassified_in_scope — the number the
// verdict actually fails on — and it is PASSED IN rather than recomputed here.
// That is the whole point of this signature: the two surfaces used to derive
// the same fact separately and disagree about it, so a run with four
// undispositioned in-diff survivors printed "0 unclassified" on screen while
// the file next to it recorded unclassified_in_scope = 4. The line a human
// reads said all-clear while the gate was open. Sharing the value makes that
// disagreement unrepresentable.
func printLifecycleSummary(lc *verify.Lifecycle, gateCount int) {
	if lc == nil || lc.Total() == 0 {
		return
	}
	Printf("  survivors: %d in-diff, %d routed, %d accepted, %d out-of-diff unclassified\n",
		len(lc.InDiff), len(lc.Routed), len(lc.Accepted), len(lc.Unclassified))
	// The gate line, always printed when the lifecycle has anything to say —
	// including when it is zero, because "the gate is clear" is the fact a
	// reader is looking for and its absence is not the same statement.
	if gateCount > 0 {
		Printf("    ↳ %d undispositioned in scope — THE VERDICT GATE IS OPEN. "+
			"Clear each with `dross survivor accept <file>:<line> --op OP --reason ...` "+
			"or `dross survivor route <file>:<line> --op OP --target <phase>`\n", gateCount)
	} else {
		Print("    ↳ 0 undispositioned in scope — the verdict gate is clear")
	}
}
