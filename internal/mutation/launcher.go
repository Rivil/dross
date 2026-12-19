package mutation

// The remote seam the three adapters share.
//
// Gremlins, Stryker and Stryker.NET already shared one knob — Prefix, the
// runtime command prefix — and each carried its own near-copy of the two-line
// buildCmd that applies it. Remoting adds four more steps (push the tree, clear
// the stale report, wrap the tool argv in ssh, fetch the report back) with an
// ORDER that matters, and three near-copies of an ordered sequence is three
// places for the order to drift. This file is that sequence, written once.
//
// A remote leg runs in a tree of its own, never in the granted workdir: a
// `dross test` may sync other sources into that one while the leg measures. The
// tree, its seed and where they live are internal/remote/runtree.go's.
//
// The adapters hold the remote as a NAMED field (`Remote *remote.Target`) and
// keep their own `Prefix string`. That shape is deliberate: Go's keyed struct
// literals do not promote through an embedded field, so folding Prefix into an
// embedded Launcher would break every existing `&Stryker{Prefix: …}` site — in
// verify.go, survivor_drain.go and the adapters' own tests — and leave this
// change with no green commit to land on.
//
// What the launcher does NOT do is decide policy. Whether a remote is
// configured is read in internal/cmd; what a remote failure means for a verify
// report is decided in internal/verify. Here there is only: which machine does
// this command run on, and in what order.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Rivil/dross/internal/remote"
)

// Launcher owns where a mutation adapter's commands run.
//
// Prefix and Target are mutually exclusive and refused together at
// construction. The refusal is a defensive invariant rather than live
// behaviour: per the locked docker_prefix_under_remote decision the wiring
// DROPS the docker prefix when a remote is granted, so nothing upstream ever
// builds both. It stays because "unreachable" is a claim about today's callers,
// and a prefix silently wrapping an ssh invocation would run the mutation tool
// inside the local dev container against a tree that is not there.
type Launcher struct {
	// Prefix is the local runtime command prefix ("docker compose exec app").
	// Empty means run natively.
	Prefix string
	// Target is the machine to delegate to. Nil means run locally, and every
	// remote step below becomes a no-op — a local run's argv is byte-identical
	// to what it was before this file existed.
	//
	// Its Workdir is always the GRANTED one. The leg's own tree is derived from
	// it (legTree), so the scratch and the free-space probe, which belong to the
	// grant, cannot end up inside the tree.
	Target *remote.Target
	// Adapter is the adapter's Name(), which keys the remote-report table. An
	// adapter absent from that table cannot run remotely.
	Adapter string
	// ProjectRoot is the local tree pushed to the remote. It is the rsync
	// source verbatim, not a directory derived from it.
	ProjectRoot string
	// Workdir is the repo-relative directory the TOOL runs in — Stryker's
	// monorepo knob. Every remote path in the run is relative to it, because
	// cmd.Dir on the local ssh process says nothing about the remote cwd.
	Workdir string

	// CacheVars are the environment variable names this stack's toolchain reads
	// for its build cache, declared by the stack profile (stack.MutationCache).
	// Empty leaves the run exactly as it was before scratch caches existed.
	CacheVars []string

	// PackageManager is the project's own package manager (stack.package_manager),
	// which keys the Node restore. It is deliberately NOT defaulted: installing
	// with the wrong manager produces a tree the tool resolves differently, and
	// pnpm's symlinked layout is load-bearing — stryker.conf.json has to declare
	// its plugins explicitly BECAUSE that layout defeats auto-discovery.
	PackageManager string

	// remoteScratchGone records that Close already wiped the host side, so a
	// deferred Close and an explicit one do not each pay for an ssh round trip.
	remoteScratchGone bool

	// remoteSpaceChecked makes the host-side free-space probe once-per-run: it
	// is one ssh, and asking again before every package would pay a round trip
	// to re-learn an answer that cannot have changed enough to matter.
	remoteSpaceChecked bool

	// scratch is this run's private build cache, created on first use and
	// wiped by Close. Nil until something needs it.
	scratch *scratch

	// pushed records that the one-shot tree sync has happened, so the
	// per-package loop cannot re-push between packages. rsync is the expensive
	// step and a second push mid-run would also overwrite reports fetched from
	// earlier packages.
	pushed bool
	// pushErr is how that one attempt ended. A step that comes after a failed
	// push gets the same error, not a tree with half the sources in it.
	pushErr error
	// again tells this leg's tree from one an earlier leg of the same run and
	// adapter could not remove. Empty for nearly every leg. See leftTrees.
	again string
	// hasTree records that this leg's tree may exist on the host, so Close has
	// something to drop.
	hasTree bool
	// restored records the one-shot dependency restore, for the same reason.
	restored bool

	// hold is the host lock this run holds, taken once before the push and
	// released by Close — one acquisition per run, across every package (the
	// locked lock_granularity decision). Nil until taken, and nil again once
	// released, so a second Close releases nothing twice.
	hold hostHold
	// heldAt is when that hold was granted: the moment the run stopped waiting
	// on another and started working. A leg's wall time is measured from here
	// (see legClock), so an hour queued behind someone else's run is not
	// recorded as an hour of this one. Zero for a local run, which never waits.
	heldAt time.Time
}

// hostHold is the part of a remote.Hold the launcher uses. An interface so a
// test can stand in a hold whose Lost() it controls.
type hostHold interface {
	Lost() bool
	Release() error
}

// launcherHold is the host-lock seam: remote.Acquire, behind a var so tests
// can record the acquisition in the same sequence as the push and the runs.
var launcherHold = func(t remote.Target, ev remote.HoldEvents) (hostHold, error) {
	h, err := remote.Acquire(t, ev)
	if err != nil {
		return nil, err
	}
	return h, nil
}

// launcherLog is where a waiting run says what it waits on — the terminal,
// for an attached leg (c-3).
var launcherLog io.Writer = os.Stderr

// launcherHeartbeat is the interval between "still waiting" lines while
// another run holds the host: the locked attached_busy_policy's "one-line
// heartbeat every few minutes".
var launcherHeartbeat = 5 * time.Minute

// launcherNow is the clock leg timing reads — the hold-granted stamp and the
// Stryker adapters' start and return stamps alike. One seam, so a test can
// script a lock wait and a tool run without sleeping through either.
var launcherNow = time.Now

// LegTimer is implemented by an adapter that can report its last leg's wall
// time, for a duration-only ETA where mutants cannot be counted before a run
// (the locked stryker_legs decision).
//
// ok is false when there is nothing honest to report: before any Run, after
// a Run that returned an error, and after a run that launched no tool (a
// reused report, an empty file list). A zero there would be recorded as a
// sample, and a leg that measured nothing is not a leg time.
type LegTimer interface {
	LegWall() (time.Duration, bool)
}

// leftTrees counts the trees that could not be removed, by the target the legs of
// one run share and the adapter whose legs they were. One command runs an adapter
// more than once, over several sets of files, and a leg is refused a tree that is
// there already: without this a drop that failed would fail every leg after it.
var leftTrees = struct {
	sync.Mutex
	n map[leftTree]int
}{n: map[leftTree]int{}}

type leftTree struct {
	target  *remote.Target
	adapter string
}

// legClock is one leg's timing, held by each adapter that implements
// LegTimer.
//
// The wall is return − max(run start, hold granted). For a remote run the
// launcher's heldAt is later than the start by however long another run held
// the host; for a local run it is zero and the start wins. Either way the
// figure is how long THIS leg worked, which is what predicts the next one.
type legClock struct {
	start time.Time // the adapter's Run was entered
	held  time.Time // the host lock was granted; zero for a local run
	ran   bool      // the tool was launched
	end   time.Time // Run returned without error
	ok    bool
}

// begin resets the clock and stamps the run start, so nothing from an earlier
// Run on the same adapter can leak into this one.
func (c *legClock) begin() { *c = legClock{start: launcherNow()} }

// finish stamps the return, or clears the clock when the run failed or never
// launched the tool.
func (c *legClock) finish(err error) {
	if err != nil || !c.ran {
		*c = legClock{}
		return
	}
	c.end = launcherNow()
	c.ok = true
}

// wall is LegWall's answer for this clock.
func (c *legClock) wall() (time.Duration, bool) {
	if !c.ok {
		return 0, false
	}
	from := c.start
	if c.held.After(from) {
		from = c.held
	}
	return c.end.Sub(from), true
}

// remoteRestores is the CLOSED table of how each adapter restores its language's
// dependencies on the remote, before the tool runs.
//
// A nil argv means the language needs none — Go builds from the synced source.
// An adapter ABSENT from the table is an error rather than a skipped restore,
// on the same reasoning as remoteReportPaths: the failure mode of a silent
// no-op is a run that reports against a dependency-less tree, and every mutant
// dying for the wrong reason looks like a very good test suite.
var remoteRestores = map[string]func(pm string) ([]string, error){
	"gremlins": func(string) ([]string, error) {
		// The synced tree is the source; `go test` resolves modules itself.
		return nil, nil
	},
	"stryker": nodeRestoreArgv,
	"stryker-net": func(string) ([]string, error) {
		return []string{"dotnet", "restore"}, nil
	},
}

// nodeRestores maps a package manager to its LOCKFILE-RESPECTING install.
//
// The lockfile-respecting form, never the loose one. `npm install`, bare `pnpm
// install` and `yarn install` without --immutable all resolve fresh versions
// when the lockfile and manifest disagree — which measures a dependency tree
// the lockfile does not describe, on a machine nobody is looking at.
var nodeRestores = map[string][]string{
	"pnpm": {"pnpm", "install", "--frozen-lockfile"},
	"npm":  {"npm", "ci"},
	"yarn": {"yarn", "install", "--immutable"},
	"bun":  {"bun", "install", "--frozen-lockfile"},
}

// nodeRestoreArgv resolves the Node restore from the project's OWN package
// manager. It refuses to guess.
//
// Guessing npm is not a harmless default. pnpm's symlinked node_modules layout
// is load-bearing — a stryker.conf.json in a pnpm repo declares its plugins
// explicitly precisely BECAUSE that layout defeats auto-discovery — so
// installing with the wrong manager produces a tree stryker resolves
// differently. And `npm ci` in a pnpm repo with no package-lock.json simply
// fails, which is the concrete case that motivated this table.
func nodeRestoreArgv(pm string) ([]string, error) {
	if pm == "" {
		return nil, fmt.Errorf(
			"stack.package_manager is not set, so a remote run does not know how to restore " +
				"dependencies. Set it (`dross project set stack.package_manager pnpm`) — dross will " +
				"not guess, because installing with the wrong manager produces a tree stryker " +
				"resolves differently")
	}
	argv, ok := nodeRestores[pm]
	if !ok {
		known := make([]string, 0, len(nodeRestores))
		for name := range nodeRestores {
			known = append(known, name)
		}
		sort.Strings(known)
		return nil, fmt.Errorf(
			"stack.package_manager = %q has no remote restore command (known: %s) — "+
				"a skipped restore would report against a dependency-less tree",
			pm, strings.Join(known, ", "))
	}
	return argv, nil
}

// remoteReportPaths is the CLOSED table of where each adapter's report lands on
// the remote, relative to the tool's workdir.
//
// Closed, and an absent adapter is an error rather than a skipped step, because
// the failure mode of a silent no-op here is invisible and wrong in the worst
// direction: no rm means a stale remote report survives the run, and no fetch
// means the local report the adapter reads is whatever a previous run left. The
// score would then be computed from numbers nobody measured this time.
//
// The value is a function because a gremlins run writes one report per package.
// Its key is the step's own ReportRel: the path the tool was told to write to is
// the only one that can be cleared and fetched, and a path derived a second time
// from the package missed the reports of a file-scoped run.
var remoteReportPaths = map[string]func(key string) string{
	"gremlins": func(reportRel string) string {
		return filepath.ToSlash(reportRel)
	},
	"stryker": func(string) string {
		return path.Join("reports", "mutation", "mutation.json")
	},
	"stryker-net": func(outDir string) string {
		if outDir == "" {
			return "StrykerOutput"
		}
		return outDir
	},
}

// launcherCommand is the single process-construction seam for every command a
// REMOTE run spawns — the rsync push, the ssh rm, the ssh tool run and the
// rsync fetch alike. One seam rather than one per step is what lets a test
// assert the ORDER, which is the property most of this file exists to hold.
//
// Local runs keep going through each adapter's own buildCmd seam, untouched, so
// the existing argv-pinning tests keep measuring exactly what they measured.
// stdin, when non-empty, is the script the remote shell reads — it carries the
// workdir, the tool argv and every environment value, none of which appear in
// argv. The seam takes both so a test can assert on either, and so nothing can
// reach the remote through a channel the recorder does not see.
var launcherCommand = func(argv []string, stdin string) *exec.Cmd {
	cmd := exec.Command(argv[0], argv[1:]...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	return cmd
}

// newLauncher validates the combination before anything can be spawned.
func newLauncher(adapter, prefix string, target *remote.Target, projectRoot, workdir string, cacheVars []string) (*Launcher, error) {
	if prefix != "" && target != nil {
		return nil, fmt.Errorf(
			"mutation: adapter %q has both a runtime prefix (%q) and a remote host (%q) — "+
				"a prefix wraps the LOCAL ssh process, so the tool would run in this machine's "+
				"container against a tree that is not there",
			adapter, prefix, target.Host)
	}
	if target != nil {
		if err := target.Validate(); err != nil {
			return nil, err
		}
		if target.Lock.Holder.RunID == "" {
			// No bypass, for any adapter: a remote run holds the host, and a
			// hold nobody can name is one no waiter can be told about.
			return nil, fmt.Errorf(
				"mutation: adapter %q would run on %q with no lock holder — every remote run "+
					"must carry the run id it holds the host under", adapter, target.Host)
		}
		if _, ok := remoteReportPaths[adapter]; !ok {
			return nil, fmt.Errorf(
				"mutation: adapter %q has no entry in the remote report table — a remote run "+
					"would clear no stale report and fetch no new one, and would score whatever "+
					"the last run left behind", adapter)
		}
		if _, ok := remoteRestores[adapter]; !ok {
			return nil, fmt.Errorf(
				"mutation: adapter %q has no entry in the remote restore table — a remote run "+
					"would skip the dependency install and report against a tree that has none",
				adapter)
		}
	}
	l := &Launcher{
		Prefix:      prefix,
		Target:      target,
		Adapter:     adapter,
		ProjectRoot: projectRoot,
		Workdir:     workdir,
		CacheVars:   append([]string(nil), cacheVars...),
	}
	if l.remoteRun() {
		leftTrees.Lock()
		left := leftTrees.n[leftTree{target, adapter}]
		leftTrees.Unlock()
		if left > 0 {
			l.again = fmt.Sprintf("-%d", left+1)
		}
		// Resolved here only for the refusal: a workdir no tree can sit beside,
		// or a run id no tree can be named after, is found before the host is
		// held rather than after.
		if _, err := l.legTree(); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// remoteRun reports whether this launcher delegates.
func (l *Launcher) remoteRun() bool { return l != nil && l.Target != nil }

// legID names this leg's tree: the run that holds the host, the adapter, because
// every adapter of one run shares the run id, and which leg of that adapter it is
// when an earlier one's tree is still there.
func (l *Launcher) legID() string {
	return l.Target.Lock.Holder.RunID + "-" + l.Adapter + l.again
}

// legTree is the remote rooted at this leg's own copy of the sources.
func (l *Launcher) legTree() (remote.Target, error) { return remote.RunTree(*l.Target, l.legID()) }

// toolTarget is the remote rooted at the directory the TOOL runs in, inside
// this leg's tree.
func (l *Launcher) toolTarget() (remote.Target, error) {
	tree, err := l.legTree()
	if err != nil {
		return tree, err
	}
	t, err := tree.In(l.Workdir)
	if err != nil {
		return t, err
	}
	// The remote scratch sits beside the GRANTED WORKDIR, or on the volume
	// remote_scratch_base names, never in the host's default temp (the locked
	// scratch_location decision). helicon's /tmp is a
	// 32 GB RAM-backed tmpfs shared with a running LLM, so a build cache there
	// is an outage rather than a slowdown. Nor is it derived from t: beside a
	// tool Workdir is inside the checkout, where FindRoot would walk up into
	// the repo under test.
	//
	// TMPDIR rides along with the declared cache vars because gremlins copies
	// the whole module via os.MkdirTemp, which honours TMPDIR and not GOTMPDIR
	// — pointing the Go toolchain at a big volume covers the compiler and not
	// the harness wrapping it.
	if dir := l.remoteScratch(); dir != "" {
		for _, a := range remoteAssignments(dir, append(append([]string(nil), l.CacheVars...), "TMPDIR")) {
			name, value, _ := strings.Cut(a, "=")
			t.Env = append(t.Env, remote.EnvVar{Name: name, Value: value})
		}
	}
	return t, nil
}

// localCacheEnv creates this run's scratch on first use and returns its
// assignments. Nil when the stack declared no cache vars, so nothing about such
// a run changes.
func (l *Launcher) localCacheEnv() ([]string, error) {
	if len(l.CacheVars) == 0 {
		return nil, nil
	}
	if l.scratch == nil {
		// Beside the project — not inside it, and not in os.TempDir(). See
		// scratchDirFor: a cache inside the tree shows up in git status and in
		// the adapters' file scans, and one in the machine's temp is the
		// RAM-backed volume this exists to avoid.
		s, err := newScratch(scratchDirFor(l.ProjectRoot), l.CacheVars, os.Stderr)
		if err != nil {
			return nil, err
		}
		l.scratch = s
	}
	return l.scratch.Assignments(), nil
}

// Close wipes anything this launcher created. Every adapter defers it, so it
// runs on a clean finish, an adapter failure and an early return alike; it is
// idempotent because a deferred call must not fight an explicit one.
//
// The host lock is released LAST, after the remote scratch is wiped and the
// leg's tree dropped: both are commands on the host and belong inside the hold
// like every other one. A failed one never skips the release — a held lock
// nobody is using is the starvation this phase exists to end.
func (l *Launcher) Close() error {
	if l == nil {
		return nil
	}
	var errs []error
	if err := l.closeRemoteScratch(); err != nil {
		// Same policy as the local wipe (locked wipe_policy): reported, never
		// fatal. A completed measurement must not be lost to a cleanup error,
		// and a leak nobody sees is what filled the disk in the first place.
		fmt.Fprintf(os.Stderr, "mutation: could not remove the remote scratch build cache: %v\n", err)
		errs = append(errs, err)
	}
	l.remoteScratchGone = true
	if err := l.dropTree(); err != nil {
		// The same policy, for the same reasons. What is left is not lost track
		// of: the run directory beside it says whose it was.
		fmt.Fprintf(os.Stderr, "mutation: could not remove this leg's tree (run %s) from %s: %v — a later leg there removes it\n",
			l.legID(), l.Target.Host, err)
		errs = append(errs, err)
	}
	if l.hold != nil {
		if l.hold.Lost() {
			errs = append(errs, l.lockLost())
		} else if err := l.hold.Release(); err != nil {
			errs = append(errs, fmt.Errorf("mutation: release the host lock on %s: %w", l.Target.Host, err))
		}
		l.hold = nil
	}
	if err := l.scratch.Remove(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// ensureHeld takes the host lock, exactly once per run. It is the first
// remote step — before the free-space probe and before the push — because
// everything after it is work on a host that may be measuring for someone
// else. ErrHostBusy (the zero policy) and ErrLockTool propagate unchanged
// for the caller to map.
func (l *Launcher) ensureHeld() error {
	if !l.remoteRun() || l.hold != nil {
		return nil
	}
	h, err := launcherHold(*l.Target, remote.HoldEvents{Log: launcherLog, HeartbeatEvery: launcherHeartbeat})
	if err != nil {
		return err
	}
	l.hold = h
	// Stamped AFTER the grant, never before the call: Acquire is what blocks
	// while another run holds the host, and the wait is the part to exclude.
	l.heldAt = launcherNow()
	return nil
}

// checkHeld refuses to go on when the hold has been lost mid-run: the host
// may have been shared since, and a perturbed measurement must never be
// recorded. The dead session is released so its exit reason rides on the
// error rather than being swallowed by a later Close.
func (l *Launcher) checkHeld() error {
	if l.hold == nil || !l.hold.Lost() {
		return nil
	}
	err := l.lockLost()
	l.hold = nil
	return err
}

func (l *Launcher) lockLost() error {
	rel := l.hold.Release()
	return fmt.Errorf("mutation: host lock on %s lost mid-run (%v) — lock lost, the measurement may have been shared and is not recorded",
		l.Target.Host, rel)
}

// reportRel resolves the adapter's remote report path through the closed table.
func (l *Launcher) reportRel(key string) (string, error) {
	fn, ok := remoteReportPaths[l.Adapter]
	if !ok {
		return "", fmt.Errorf("mutation: adapter %q has no entry in the remote report table", l.Adapter)
	}
	return fn(key), nil
}

// runRemote runs a fully-built remote argv, classifying the failure by exit
// code rather than by stderr prose — stderr varies by ssh version, locale and
// remote shell; the code does not.
func (l *Launcher) runRemote(argv []string, stdin string) error {
	return l.classified(argv[0], launcherCommand(argv, stdin).Run())
}

// runTreeScript runs one of the scripts that make, keep or remove this leg's
// tree. They start outside any workdir, so they are sent as built.
//
// What such a script says goes to the terminal, not into the error: an error
// ends up in verify.toml and in a PR body, and no host output belongs there.
func (l *Launcher) runTreeScript(script string) error {
	argv, err := remote.SSHArgs(*l.Target)
	if err != nil {
		return err
	}
	cmd := launcherCommand(argv, script)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return l.classified(argv[0], cmd.Run())
}

// classified is the class of a finished remote command's error.
func (l *Launcher) classified(bin string, err error) error {
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return remote.Classify(bin, l.Target.Host, ee.ExitCode())
	}
	// The local ssh/rsync binary is missing or could not start. Nothing ran on
	// the remote, which is a transport failure by any useful definition.
	return fmt.Errorf("remote %s on %s: %w: %v", bin, l.Target.Host, remote.ErrTransport, err)
}

// ensurePushed makes this leg's tree on the remote and syncs the working tree
// into it, exactly once per Run.
//
// It is called at the top of every remote step rather than from one place, so
// the push cannot be skipped by a step that runs first — the rm is the first
// remote command in the per-package loop, and before the push it has no tree to
// run in.
func (l *Launcher) ensurePushed() error {
	if !l.remoteRun() {
		return nil
	}
	if l.pushed {
		return l.pushErr
	}
	// The lock first: the df probe, the copy that seeds the tree and the push
	// are already work on the host, and would slow the leg measuring there. The
	// lock is also what says this leg is alive: the tree of one that does not
	// hold it is swept.
	if err := l.ensureHeld(); err != nil {
		return err
	}
	// Before the tree, not after. Refusing here costs one df; refusing after
	// has already written the whole working tree onto the volume the check
	// exists to protect.
	if err := l.checkRemoteScratchSpace(); err != nil {
		return err
	}
	// Set before the exec, not after: a failed push must not be retried by the
	// next step, which would turn one transport failure into one per package.
	l.pushed = true
	l.pushErr = l.pushTree()
	return l.pushErr
}

// pushTree makes this leg's tree, pushes the sources into it, and keeps them as
// the next leg's seed.
func (l *Launcher) pushTree() error {
	if err := l.prepareTree(); err != nil {
		return err
	}
	tree, err := l.legTree()
	if err != nil {
		return err
	}
	// Absolute, because where .git is a file its objects are sent through a link
	// to them, and a relative path in a link is read from where the link is.
	root, err := filepath.Abs(l.ProjectRoot)
	if err != nil {
		return err
	}
	steps, cleanup, err := remote.SyncSteps(tree, root, remote.LegPushRules()...)
	if err != nil {
		return err
	}
	// The exclude list and a linked worktree's staged .git are temp files rsync
	// reads; they must outlive every spawn and not outlive this call. Failing to
	// remove them does not change what the push did, so it is said and not
	// returned.
	defer func() {
		if err := cleanup(); err != nil {
			fmt.Fprintf(os.Stderr, "mutation: %v\n", err)
		}
	}()
	for _, argv := range steps {
		if err := l.runRemote(argv, ""); err != nil {
			return err
		}
	}
	// Here, before the tool has written anything into the tree. The seed only
	// saves transfer, so a leg whose sources have arrived goes on without it.
	seed, err := remote.RefreshSeedScript(*l.Target, l.legID())
	if err != nil {
		return err
	}
	if err := l.runTreeScript(seed); err != nil {
		fmt.Fprintf(os.Stderr, "mutation: could not keep this leg's sources on %s: %v — the next leg there has more to send\n", l.Target.Host, err)
	}
	return nil
}

// prepareTree makes this leg's tree on the host and fills it with what is there
// already.
func (l *Launcher) prepareTree() error {
	script, err := remote.PrepareTreeScript(*l.Target, l.legID(), remote.AttachedLeg)
	if err != nil {
		return err
	}
	err = l.runTreeScript(script)
	// 1 is the script's own refusal. It has taken back what it made by then, and
	// where the run directory was there already, that is somebody else's. After
	// any other failure the tree may be there.
	var ee *remote.ExitError
	l.hasTree = !errors.As(err, &ee) || ee.Code != 1
	if err != nil {
		return fmt.Errorf("make this leg's own tree on %s: %w", l.Target.Host, err)
	}
	return nil
}

// dropTree removes this leg's tree from the host, if it may have one.
func (l *Launcher) dropTree() error {
	if !l.hasTree {
		return nil
	}
	l.hasTree = false // idempotent, as the scratch wipe is
	script, err := remote.DropScript(*l.Target, l.legID())
	if err != nil {
		return err
	}
	if err := l.runTreeScript(script); err != nil {
		leftTrees.Lock()
		leftTrees.n[leftTree{l.Target, l.Adapter}]++
		leftTrees.Unlock()
		return err
	}
	return nil
}

// toolCmd builds the command that runs the adapter's own argv.
//
// Local, it defers to the adapter's existing seam and the result is what it
// always was. Remote, argv[0] becomes "ssh" and the adapter's binary never
// reaches a local exec — which is what "the local machine spawns no compile or
// test process" means in practice.
func (l *Launcher) toolCmd(argv []string, local func([]string) *exec.Cmd) (*exec.Cmd, error) {
	if !l.remoteRun() {
		return l.localToolCmd(argv, local)
	}
	full, script, err := l.remoteToolScript(argv)
	if err != nil {
		return nil, err
	}
	return launcherCommand(full, script), nil
}

// toolCmdStdin is toolCmd for a command that reads a program from its stdin —
// `node -` running a helper script the adapter ships as a Go string.
//
// The script travels on stdin rather than as `node -e <script>` so node's
// argfence rule holds unchanged: its only positional is the literal `-`, and no
// argv ever carries code. That also keeps the payload out of every process list
// and clear of the per-argument length cap.
//
// Local, and under a runtime Prefix, the payload is the command's Stdin. The
// prefix is the adapter's own builder's business; this only guarantees the
// payload is attached to whatever that builder returned.
//
// Remote, ssh's stdin is ALREADY taken: it is the script `bash -s` reads. The
// payload is appended after that script, whose last line exec's the command.
// bash reads a script from a pipe one byte at a time precisely so that a child
// can inherit the unread rest, so the exec'd node is left reading exactly the
// payload and bash never sees a byte of it. The push, restore and host-lock
// gates are toolCmd's own, so a helper call and the tool call that follows it
// share one push and one restore.
func (l *Launcher) toolCmdStdin(argv []string, payload string, local func([]string) *exec.Cmd) (*exec.Cmd, error) {
	if !l.remoteRun() {
		cmd, err := l.localToolCmd(argv, local)
		if err != nil {
			return nil, err
		}
		cmd.Stdin = strings.NewReader(payload)
		return cmd, nil
	}
	full, script, err := l.remoteToolScript(argv)
	if err != nil {
		return nil, err
	}
	// ScriptAll ends its command line with a newline. Anything else means the
	// shape this handoff relies on has changed underneath it, and a payload
	// glued onto a line bash has not finished reading would run as shell.
	line, ok := strings.CutSuffix(script, "\n")
	if !ok {
		return nil, fmt.Errorf("mutation: the remote script for %s does not end its command line, so a stdin payload cannot follow it", l.Target.Host)
	}
	// `|| exit` closes the one path on which bash WOULD read the payload: a
	// step before the exec failing (the cd, the scratch mkdir) short-circuits
	// the `&&` chain, the exec never happens, and bash carries on reading
	// stdin — the helper's source — as shell commands. Exiting there ends the
	// run with that step's own status, and the payload is never interpreted.
	return launcherCommand(full, line+" || exit\n"+payload), nil
}

// localToolCmd is the local half of toolCmd and toolCmdStdin: the adapter's
// own builder, plus this run's scratch cache environment.
func (l *Launcher) localToolCmd(argv []string, local func([]string) *exec.Cmd) (*exec.Cmd, error) {
	cmd := local(argv)
	// The scratch is applied HERE rather than inside each adapter's own
	// buildCmd seam, because this is the one construction point both
	// transports pass through — an adapter that grew its own would be an
	// adapter whose runs quietly kept using the shared cache.
	assignments, err := l.localCacheEnv()
	if err != nil {
		return nil, err
	}
	if len(assignments) > 0 {
		// os.Environ() first so the assignments WIN: exec resolves a
		// repeated name to the last occurrence, which is what lets a
		// scratch override an ambient GOCACHE the developer exported.
		cmd.Env = append(append(os.Environ(), cmd.Env...), assignments...)
	}
	return cmd, nil
}

// remoteToolScript passes the push and restore gates and returns the ssh argv
// and the stdin script that runs argv on the remote, exec'd as the script's
// final command.
func (l *Launcher) remoteToolScript(argv []string) ([]string, string, error) {
	if err := l.ensurePushed(); err != nil {
		return nil, "", err
	}
	if err := l.ensureRestored(); err != nil {
		return nil, "", err
	}
	t, err := l.toolTarget()
	if err != nil {
		return nil, "", err
	}
	full, err := remote.SSHArgs(t)
	if err != nil {
		return nil, "", err
	}
	// mkdir FIRST, in the same script. The exported TMPDIR points here and
	// gremlins copies the module through os.MkdirTemp, which fails outright
	// against a directory that does not exist — "impossible to create the
	// workdir" and the run ends before measuring anything. Exporting a path
	// without creating it is not a redirection, it is a broken run.
	cmds := [][]string{argv}
	if dir := l.remoteScratch(); dir != "" {
		cmds = [][]string{{"mkdir", "-p", dir}, argv}
	}
	script, err := remote.ScriptAll(t, cmds)
	if err != nil {
		return nil, "", err
	}
	return full, script, nil
}

// remoteScratch is this run's scratch directory ON THE HOST, or "" when there
// is nothing to redirect.
func (l *Launcher) remoteScratch() string {
	if !l.remoteRun() || len(l.CacheVars) == 0 {
		return ""
	}
	if base := l.Target.ScratchBase; base != "" {
		return path.Join(base, ".dross-cache", path.Base(path.Clean(l.Target.Workdir)))
	}
	return remoteScratchDir(l.Target.Workdir)
}

// closeRemoteScratch wipes the host-side scratch if this run still holds the
// host. Every run on this workdir has the same one, and only the lock says whose
// it is: one that was refused the host, or lost it, would be deleting the cache
// another run may be compiling into.
func (l *Launcher) closeRemoteScratch() error {
	dir := l.remoteScratch()
	if dir == "" || l.remoteScratchGone {
		return nil
	}
	if l.hold != nil && !l.hold.Lost() {
		return l.removeRemoteScratch()
	}
	if !l.heldAt.IsZero() {
		fmt.Fprintf(os.Stderr, "mutation: left the scratch build cache at %s on %s, because this run no longer holds the host — the next leg there removes it\n",
			dir, l.Target.Host)
	}
	return nil
}

// checkRemoteScratchSpace refuses a remote run whose host-side scratch volume, or
// the volume its own tree goes on, is already too full, once per run. They are
// one volume unless remote_scratch_base moved the scratch.
//
// This is the half that matters most: the volume that filled was the HOST's,
// and a check that only ever measured the laptop would have missed the incident
// this exists for entirely. It asks the host, because only the host knows —
// /home there turned out to be part of a 75 GB root LV while the 300 GB volume
// provisioned for the work sat elsewhere, and nothing local could have seen
// that.
//
// One cheap `df` before the first mutant, not a campaign. A df that fails for
// any reason returns nil: an unanswerable check must not become a new way for a
// run not to happen.
//
// A stack that declares no cache is not checked, as before: the floor was
// measured on a compiler's build cache, and such a run writes none.
func (l *Launcher) checkRemoteScratchSpace() error {
	dir := l.remoteScratch()
	if dir == "" || l.remoteSpaceChecked {
		return nil
	}
	l.remoteSpaceChecked = true
	floor := scratchMinFreeBytes()
	if floor == 0 {
		return nil
	}
	runs, err := remote.RunsRoot(*l.Target)
	if err != nil {
		return err
	}
	// The bases, not the leaves: the leaves do not exist yet, and df on a
	// missing path answers nothing. Each pair is on the same volume.
	scratchBase, treeBase := path.Dir(dir), path.Dir(runs)
	// remote_scratch_base is the way out only for a cache that is alone there.
	// The tree stays beside the granted workdir whatever that setting says, so
	// its volume has to have the room.
	const (
		moveScratch = "  put the host's scratch elsewhere:   dross local set remote_scratch_base /path/on/a/bigger/volume\n"
		moveAll     = "  use a workdir on a bigger volume:   dross remote grant <host> <workdir>\n"
	)
	if scratchBase == treeBase {
		return l.refuseFullVolume(scratchBase, "the scratch build cache and this leg's copy of the sources", moveAll, floor)
	}
	if err := l.refuseFullVolume(scratchBase, "the scratch build cache", moveScratch, floor); err != nil {
		return err
	}
	return l.refuseFullVolume(treeBase, "this leg's copy of the sources", moveAll, floor)
}

// refuseFullVolume is the refusal when the host's volume under base has less than
// floor free. what would be written there, and remedy is the line that says how
// to put it somewhere else.
func (l *Launcher) refuseFullVolume(base, what, remedy string, floor uint64) error {
	free, ok := l.hostFreeBytes(base)
	if !ok || free >= floor {
		return nil
	}
	return fmt.Errorf(
		"mutation: refusing to start on %s — %s would land on %s, which has %.1f GB free (floor %.0f GB).\n\n"+
			"A mutation run writes tens of gigabytes; one measured run used ~60 GB at ~1.3 GB/min and came within minutes of filling the host.\n\n"+
			"%s"+
			"  lower or disable the floor:         %s=<gb>   (0 disables)",
		l.Target.Host, what, base, float64(free)/bytesPerGB, float64(floor)/bytesPerGB, remedy, ScratchMinFreeEnv)
}

// hostFreeBytes asks the host how much room there is at base, and is not ok when
// that cannot be told.
//
// It asks from the granted workdir. The probe is a `cd` and then df, and this
// leg's tree, where the tool will run, does not exist yet.
//
// base is made by the first leg on a host, so before that one df has nothing to
// answer for. Its parent is asked then: the directory will be made on that
// volume.
func (l *Launcher) hostFreeBytes(base string) (uint64, bool) {
	for _, dir := range []string{base, path.Dir(base)} {
		out, err := remoteSpaceProbe(*l.Target, []string{"df", "-Pk", dir})
		if err == nil {
			return parseDfAvailBytes(out)
		}
		if errors.Is(err, remote.ErrTransport) {
			return 0, false
		}
	}
	return 0, false
}

// remoteSpaceProbe is the seam the free-space check spawns through. remote.Exec
// captures stdout, which is what a probe wants and what the streaming spawner
// deliberately is not. Production never reassigns it.
var remoteSpaceProbe = remote.Exec

// parseDfAvailBytes reads the Available column out of `df -Pk` output.
//
// -P is the portable output format, which guarantees one line per filesystem
// and stops a long device name wrapping onto its own line — the wrap is exactly
// what makes ad-hoc df parsing wrong on the hosts where it matters.
func parseDfAvailBytes(out string) (uint64, bool) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return 0, false
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		return 0, false
	}
	kib, err := strconv.ParseUint(fields[3], 10, 64)
	if err != nil {
		return 0, false
	}
	return kib * 1024, true
}

// removeRemoteScratch wipes the host-side scratch.
//
// It builds an `rm -rf`, so on top of Target.Validate, which SSHArgs asks, the
// path has to look like a scratch: a name of its own directly below a
// .dross-cache, and at least three deep. A workdir or a base at the filesystem
// root gives neither, and is refused.
func (l *Launcher) removeRemoteScratch() error {
	dir := l.remoteScratch()
	if path.Base(path.Dir(dir)) != ".dross-cache" || strings.Count(dir, "/") < 3 {
		return fmt.Errorf("mutation: refusing to remove %q — not a scratch directory, or too close to the filesystem root", dir)
	}
	// Run from the granted workdir, not the tool's: after a push that failed
	// there is no tree to cd into, and the wipe would be lost with it.
	full, err := remote.SSHArgs(*l.Target)
	if err != nil {
		return err
	}
	script, err := remote.Script(*l.Target, []string{"rm", "-rf", dir})
	if err != nil {
		return err
	}
	return l.runRemote(full, script)
}

// restoreArgv resolves this adapter's dependency-restore command, or nil when
// the language needs none.
//
// Pure and idempotent, so callers may resolve it EARLY — before anything is
// spawned — to turn an unset or unrecognised package manager into a refusal
// rather than a failure discovered after the tree has been pushed.
func (l *Launcher) restoreArgv() ([]string, error) {
	if !l.remoteRun() {
		return nil, nil
	}
	fn, ok := remoteRestores[l.Adapter]
	if !ok {
		return nil, fmt.Errorf("mutation: adapter %q has no entry in the remote restore table", l.Adapter)
	}
	return fn(l.PackageManager)
}

// ensureRestored gives the leg's tree the language's dependencies, once,
// immediately before the first tool command: installed, or for Node taken from what
// an earlier leg's install left on the host (deps.go).
//
// It runs in the SAME joined directory the tool will — for a Stryker with
// Workdir="web", both cd into <this leg's tree>/web. Restoring at the repo root
// is how a monorepo run installs against the wrong lockfile, or none.
//
// A failed restore is fatal and named. A restore that fell through would leave
// the tool measuring a tree with no dependencies, where every mutant dies
// because nothing imports — which scores as an excellent test suite.
func (l *Launcher) ensureRestored() error {
	if !l.remoteRun() || l.restored {
		return nil
	}
	argv, err := l.restoreArgv()
	if err != nil {
		return err
	}
	l.restored = true
	if len(argv) == 0 {
		return nil
	}
	t, terr := l.toolTarget()
	if terr != nil {
		return terr
	}
	// Only Node's install fills the tree with something worth keeping. `dotnet
	// restore` writes a few files of metadata into it, and the packages themselves
	// stay in the host's own NuGet folder, so it runs for every leg.
	if l.Adapter == "stryker" {
		return l.restoreNode(t, argv)
	}
	return l.install(t, argv)
}

// install runs the language's own install, argv, in the directory t is rooted at.
func (l *Launcher) install(t remote.Target, argv []string) error {
	full, serr := remote.SSHArgs(t)
	if serr != nil {
		return serr
	}
	script, scerr := remote.Script(t, argv)
	if scerr != nil {
		return scerr
	}
	if rerr := l.runRemote(full, script); rerr != nil {
		return fmt.Errorf("remote dependency restore `%s` failed on %s: %w",
			strings.Join(argv, " "), l.Target.Host, rerr)
	}
	return nil
}

// clearReport removes the report location on BOTH machines before the tool runs.
//
// The leg's tree being its own does not cover the remote half. It starts without
// any other leg's reports, but where a project does not gitignore its report
// location the push carries in whatever earlier local runs left there.
//
// The local half matters for the same reason in reverse. If the remote produces
// no report this run, the fetch brings nothing back and the adapter would read
// whatever the previous run left at the local path — scoring yesterday's
// numbers as today's.
func (l *Launcher) clearReport(key, localPath string) error {
	// UNCONDITIONAL, and it did not used to be: this whole function returned
	// early for a local run, so a local tool that wrote no report left the
	// adapter reading whatever the PREVIOUS run had left at this path.
	//
	// Observed 2026-08-26 while proving the --mutate escaping fix: a run that
	// instrumented zero files and died with "No tests were executed" returned
	// a nil error and a Report parsed from a mutation.json two days old. The
	// doc above already described this hazard for the local half of a REMOTE
	// run; it is identical for a wholly local one, which had no such excuse.
	if err := os.RemoveAll(localPath); err != nil {
		return fmt.Errorf("clear local report %s: %w", localPath, err)
	}
	if !l.remoteRun() {
		return nil
	}
	if err := l.ensurePushed(); err != nil {
		return err
	}
	rel, err := l.reportRel(key)
	if err != nil {
		return err
	}
	t, err := l.toolTarget()
	if err != nil {
		return err
	}
	argv, err := remote.SSHArgs(t)
	if err != nil {
		return err
	}
	// The mkdir is the other half of the rm, and it is what makes a remote run
	// able to produce a report at all.
	//
	// reports/ is gitignored, and the locked `:- .gitignore` sync filter keeps
	// ignored paths off the wire — deliberately, so node_modules and build
	// output do not cross. The consequence is that the report DIRECTORY never
	// arrives either. Gremlins does not create parent dirs for --output: it
	// fails on the first mutant write with "impossible to write file" and
	// leaves nothing behind. The fetch then exits 23, which is correctly read
	// as UnmeasuredMissing, and every package reports "no report — gremlins
	// gathered no covered mutants". A fully working remote run scores 0/0 and
	// reads as nothing-to-measure.
	//
	// The local path has always done this (os.MkdirAll in gremlins.go); the
	// remote had no equivalent.
	script, serr := remote.ScriptAll(t, [][]string{
		{"rm", "-rf", rel},
		{"mkdir", "-p", path.Dir(rel)},
	})
	if serr != nil {
		return serr
	}
	return l.runRemote(argv, script)
}

// fetchReport copies the report the tool just wrote back to the local path the
// adapter reads it from.
//
// Per the locked report_fetch decision this happens immediately after the
// package's own run rather than in one batch at the end, so "no report for this
// package" keeps meaning exactly what it means for a local run: nothing was
// learned about it.
func (l *Launcher) fetchReport(key, localDest string) error {
	if !l.remoteRun() {
		return nil
	}
	// The fetch is the step after each package's tool call, so this is where
	// a hold lost during the run is caught before its report is read.
	if err := l.checkHeld(); err != nil {
		return err
	}
	rel, err := l.reportRel(key)
	if err != nil {
		return err
	}
	t, err := l.toolTarget()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(localDest), 0o755); err != nil {
		return fmt.Errorf("prepare local report dir: %w", err)
	}
	argv, err := remote.FetchArgs(t, rel, localDest)
	if err != nil {
		return err
	}
	return l.runRemote(argv, "")
}

// remoteExitFatal decides whether a mutation tool's non-zero exit ends the run.
//
// The distinction it draws is c-4's whole content, and today's adapters cannot
// draw it: they tolerate ANY *exec.ExitError, on the reasoning that a mutation
// tool exits non-zero when mutants survive — "ran, bad results". That reasoning
// is sound locally and wrong over ssh, because ssh relays the remote program's
// code through the SAME channel it reports its own failures on. Under the old
// rule an unreachable host and an uninstalled remote toolchain both become
// "gremlins wrote no report", which is UnmeasuredMissing — a non-fatal skip the
// score excludes. The leg then reports clean because nothing ran.
//
//   - 255 is ssh's own reserved code, chosen precisely so a transport failure is
//     distinguishable from whatever the remote program returned. Fatal.
//   - 126/127 are the remote SHELL saying it could not execute the command:
//     permission denied, or not found. The tool never ran, so any report present
//     is from an earlier run. Fatal, and named — "install gremlins on helicon"
//     is an action; "no report" is not.
//   - Everything else is the remote PROGRAM speaking. gremlins exits 1 when
//     mutants survive, and that is a successful measurement with bad results —
//     tolerated exactly as it is locally.
//
// A local run gets nil for every ExitError: whether its code is fatal turns on
// whether a report was written, which is reportlessExitFatal's question.
func (l *Launcher) remoteExitFatal(bin string, code int) error {
	if !l.remoteRun() || code == 0 {
		return nil
	}
	switch code {
	case 255:
		return fmt.Errorf("remote %s on %s: ssh exited 255 — the host is unreachable or the connection failed, so nothing was measured: %w",
			bin, l.Target.Host, remote.ErrTransport)
	case 126, 127:
		return fmt.Errorf("%s not found on %s (the remote shell exited %d) — install it there; `dross doctor` reports remote toolchains before a run: %w",
			bin, l.Target.Host, code, remote.ErrRemoteCommand)
	}
	return nil
}

// reportlessExitFatal closes the gap remoteExitFatal leaves: a tool that exited
// non-zero AND produced no report.
//
// remoteExitFatal judges the exit code alone, and it is right to let a non-zero
// code through — gremlins exits 1 when mutants survive, which is a successful
// measurement with bad results. But that judgement is only sound WITH a report
// in hand. Without one the same code means the tool failed before writing
// anything, and today that lands in UnmeasuredMissing and prints as "gremlins
// gathered no covered mutants" — a sentence that says the package was fine to
// skip.
//
// Found by running this phase against a real host: the remote tree failed
// `go test ./internal/cmd` (six git-dependent tests, see SyncArgs), so gremlins
// could not gather coverage, exited 1 and wrote nothing. Every layer below
// behaved exactly as designed and the run still reported a clean 0.95 with the
// package holding most of the phase's code silently unmeasured.
//
// The two states that already read correctly are preserved: exit 0 with no
// report stays a benign skip (gremlins found no covered mutants), and any exit
// WITH a report stays tolerated.
//
// The rule holds on both transports — a tool that fell over here measured as
// little as one that fell over there — and only the wording and the identity
// differ. A local failure names no host and wraps no remote sentinel, so a
// caller never blames a machine that took no part in the run.
//
// sig is the signal that ended the process, 0 when it exited by itself; see
// exitStatus. Over ssh the process that died is the local ssh client, so the
// message says that rather than claiming the host's tool was killed.
func (l *Launcher) reportlessExitFatal(bin string, code int, sig syscall.Signal) error {
	if !l.remoteRun() {
		return localReportlessExit(bin, code, sig)
	}
	if sig != 0 {
		return fmt.Errorf("the ssh session running %s on %s was killed by signal %d (%s) and no report came back, so this package is unmeasured rather than clean: %w",
			bin, l.Target.Host, int(sig), sig, remote.ErrRemoteCommand)
	}
	return ReportlessExit(bin, l.Target.Host, code)
}

// localReportlessExit is ReportlessExit for a tool this machine ran.
func localReportlessExit(bin string, code int, sig syscall.Signal) error {
	if code == 0 {
		return nil
	}
	how := fmt.Sprintf("exited %d", code)
	if sig != 0 {
		how = fmt.Sprintf("was killed by signal %d (%s)", int(sig), sig)
	}
	return fmt.Errorf("%s %s and wrote no report — it failed before measuring anything, so this package is unmeasured rather than clean; run it again to see why",
		bin, how)
}

// exitStatus reads how a process that started came to end.
//
// A process killed by a signal has no exit code and ExitCode() answers -1,
// which reads as a status the tool chose and is also what a toolFailure records
// for a tool that never started (exitDidNotStart). The shell's 128+n stands in
// for it, with the signal alongside so a message can say "killed".
func exitStatus(e *exec.ExitError) (code int, sig syscall.Signal) {
	if ws, ok := e.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), ws.Signal()
	}
	return e.ExitCode(), 0
}

// ReportlessExit is the remote rule itself, split out from reportlessExitFatal
// so the attached loop and a detached collect apply ONE rule rather than two
// copies of it.
//
// Two copies is not a hypothetical concern here — it is the bug's own history.
// The attached loop grew this guard after a false clean 0.95; the detached path
// shipped later without an equivalent and reproduced the same false-green,
// because nothing structural tied them together. A shared constructor is what
// makes a change to the rule reach both callers.
//
// The host is a parameter rather than read from a launcher because a detached
// collect must name the host that actually MEASURED the run — the one recorded
// at dispatch — and not whatever the grant resolves to now. That is c-5, and
// reaching for an ambient host here would quietly undo it.
//
// code 0 is not fatal: gremlins exiting 0 without a report means it found no
// covered mutants, which is a real and benign answer.
func ReportlessExit(bin, host string, code int) error {
	if code == 0 {
		return nil
	}
	return fmt.Errorf("remote %s on %s exited %d and wrote no report — it failed before measuring anything, so this package is unmeasured rather than clean; run it there to see why: %w",
		bin, host, code, remote.ErrRemoteCommand)
}

// fetchFatal reports whether a failed report fetch ends the run.
//
// Only ErrPartial is survivable, and only because it is what rsync reports when
// the source file is not there — which is the one remote failure that genuinely
// means what a missing local report means: the tool wrote nothing, so nothing
// was learned about this package. Everything else (a dead connection mid-copy, a
// refused host) is a fetch that tells us nothing about whether a report exists,
// and treating it as "no report" would score the package as unmeasured when it
// may have been measured fine.
func fetchFatal(err error) bool {
	return err != nil && !errors.Is(err, remote.ErrPartial)
}

// launcherWorkers is the worker default, read from the machine the run actually
// happens on.
//
// The halving rule is unchanged and stays deliberate — a clean 6-worker run
// measured 0 timeouts where 14 workers produced 539 false timeouts that masked
// real survivors. What changes under a remote is only WHICH machine's core
// count it halves. Reading runtime.NumCPU() for a remote run is the exact bug
// the locked remote_workers decision names: it would size a 32-core host's run
// by this laptop.
func launcherWorkers(t *remote.Target) int {
	if t != nil && t.Cores > 0 {
		if w := t.Cores / 2; w > 0 {
			return w
		}
		return 1
	}
	return defaultWorkers()
}
