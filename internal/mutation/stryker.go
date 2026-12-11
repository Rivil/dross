package mutation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Rivil/dross/internal/argfence"
	"github.com/Rivil/dross/internal/pathfence"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/runlog"
)

// Stryker adapter for TS/JS/Svelte mutation testing via stryker-mutator.
//
// Stryker writes its report to <project>/reports/mutation/mutation.json
// in the mutation-testing-report-schema format. We invoke stryker via
// the project's runtime (docker or native), then parse the report.
type Stryker struct {
	// Prefix is the runtime command prefix (e.g. "docker compose exec app").
	// Empty means run natively in cwd.
	Prefix string
	// ProjectRoot is the absolute path the runtime sees as the project root.
	// For native, this is the cwd. For docker, this is the cwd on the host
	// (we still read reports from the host filesystem).
	ProjectRoot string
	// Workdir is the repo-relative package that hosts stryker and its config
	// in a monorepo (e.g. "web" when vitest + stryker.config.json live in
	// web/, not the repo root). Empty means the repo root. The adapter runs
	// stryker there, strips the prefix from --mutate paths, and re-prefixes
	// report paths so tests.json stays repo-relative.
	Workdir string

	// Remote delegates the run to another machine. Nil runs locally, and a
	// local run is byte-identical to what it was before remoting existed.
	//
	// A NAMED field rather than an embedded Launcher — see launcher.go.
	Remote *remote.Target
	// CacheVars are the environment variable names this stack's toolchain reads
	// for its build cache (stack profile mutation_cache.vars). A run is pointed
	// at a scratch copy and the scratch is wiped when the run ends; empty leaves
	// the run exactly as it was.
	CacheVars []string

	// PackageManager is the project's own package manager
	// (stack.package_manager), and is only consulted for a REMOTE run: it keys
	// the lockfile-respecting install that has to happen on the host before
	// stryker runs there. Unset is an error rather than a guess at npm.
	PackageManager string

	// ReuseReport parses the report already at reportPath() instead of
	// launching stryker — nothing is spawned, locally or remotely. It exists
	// for one case: a long run that completed and was fetched, then refused
	// by a dross-side check, so the measurement is on disk and the only other
	// way to get it into tests.json is to run it again (7h48m on 2026-09-18).
	// The path and mtime are printed so a stale report cannot pass as fresh.
	ReuseReport bool

	// stream receives the tool's output; nil sends it to stderr, as before
	// run logs existed.
	stream *runlog.Log

	// leg times the last RunRanges for LegWall.
	leg legClock
}

var _ LegTimer = (*Stryker)(nil)

// SetStream routes the tool's stream to l (nil: back to stderr). The bounded
// failure head stays on stderr either way.
func (s *Stryker) SetStream(l *runlog.Log) { s.stream = l }

// LegWall reports how long the last RunRanges worked, net of any wait for the
// host lock. See LegTimer for when ok is false.
func (s *Stryker) LegWall() (time.Duration, bool) { return s.leg.wall() }

func (s *Stryker) Name() string { return "stryker" }

func (s *Stryker) Supports(file string) bool {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".svelte":
		return true
	}
	return false
}

// Run invokes stryker on the given files, then parses the JSON report.
//
// Whole-file scope: it is RunRanges with no ranges, which is the fail-open
// limb rather than a separate path. One body, so the ranged case cannot drift
// away from the case every other caller still uses.
func (s *Stryker) Run(files []string) (*Report, error) {
	return s.RunRanges(files, nil)
}

// RunRanges invokes stryker on the given files, restricted to the given line
// ranges where any were supplied, then parses the JSON report.
//
// A file absent from `ranges` is mutated WHOLE. That is deliberate and it is
// the contract RangeRunner documents: the caller's hunks may be incomplete —
// a degraded diff, a file recorded in changes.json that git never saw change —
// and mutating nothing because nothing was known is how a phase passes having
// measured nothing.
//
// A .svelte's ranges narrow the report, not the argv: see svelteRanges.
//
// Not every file handed over reaches --mutate. Test files and comma paths are
// excluded by path before anything runs (StaticExclusion), and the rest are
// put to the installed Stryker's own config through the scope helper before
// the tool (scopePartition). Each excluded file comes back in Report.Excluded
// with its reason, repo-relative; a leg left with nothing to mutate launches
// no tool and returns an empty Report that says only what it excluded. A leg
// whose directory holds no Stryker config file fails there too, before any
// mutant runs: stryker would otherwise fall back to its command runner.
//
// The leg is timed from here to the return, past the launcher's Close, so the
// scratch wipe and the lock release count as part of it.
func (s *Stryker) RunRanges(files []string, ranges map[string][]Range) (*Report, error) {
	s.leg.begin()
	report, err := s.runRanges(files, ranges)
	s.leg.finish(err)
	return report, err
}

// runRanges is RunRanges' body, split out so every return — the early ones
// included — passes through the one leg.finish.
func (s *Stryker) runRanges(files []string, ranges map[string][]Range) (*Report, error) {
	if len(files) == 0 {
		return &Report{Tool: s.Name()}, nil
	}
	// Refused before anything is spawned or read: the workdir is where the
	// report is cleared, fetched to and read from.
	if s.Workdir != "" {
		if _, err := ContainStrykerWorkdir(s.ProjectRoot, s.Workdir); err != nil {
			return nil, err
		}
	}
	// What a path alone excludes goes first, before any launcher exists.
	// Verify already filters these out; this is the defence for every other
	// caller, so a test file handed straight to Run still never reaches
	// --mutate, and a leg left with nothing spawns nothing — locally or on a
	// host it would otherwise have locked and pushed to.
	files, excluded := s.staticPartition(files)
	if len(files) == 0 {
		return &Report{Tool: s.Name(), Excluded: excluded}, nil
	}
	if s.ReuseReport {
		return s.reuseReport(files, ranges, excluded)
	}

	// Built before anything is spawned, and carrying Workdir: cmd.Dir on a
	// LOCAL ssh process says nothing about the remote cwd, so the monorepo knob
	// has to reach the remote as part of the command itself or stryker runs in
	// the wrong package.
	lr, err := newLauncher(s.Name(), s.Prefix, s.Remote, s.ProjectRoot, s.Workdir, s.CacheVars)
	if err != nil {
		return nil, err
	}

	defer func() { _ = lr.Close() }()
	// Registered after the Close so it runs before it; heldAt survives Close.
	defer func() { s.leg.held = lr.heldAt }()
	lr.PackageManager = s.PackageManager
	// Resolved BEFORE anything is spawned. An unset or unrecognised package
	// manager is a refusal the user can act on; discovering it after the tree
	// has been pushed is the same refusal with a wasted rsync in front of it.
	if _, err := lr.restoreArgv(); err != nil {
		return nil, err
	}

	// Ask the installed Stryker which of the rest it would mutate (locked
	// glob_source). It runs on this leg's own launcher, so a remote leg's scope
	// call shares the one hold, push and restore the tool call uses — and a
	// failure is the leg's failure: mutating everything instead would mutate
	// exactly what the config excludes.
	files, scoped, err := s.scopePartition(lr, files)
	if err != nil {
		return nil, err
	}
	excluded = append(excluded, scoped...)
	// Returned before the report is cleared and before the tool: a leg the
	// config left nothing to mutate measured nothing, and saying so with an
	// empty Report keeps its zero from reading as a clean score.
	if len(files) == 0 {
		return &Report{Tool: s.Name(), Excluded: excluded}, nil
	}

	// The trimmed, UNESCAPED request list — the form the report's file keys
	// come back in, which is what checkInstrumented diffs against below. The
	// argv carries the ESCAPED form; comparing THAT to report keys would find
	// every bracket path "missing".
	args, requested, err := s.runArgs(files, ranges)
	if err != nil {
		return nil, err
	}
	// The trimmed paths that were actually narrowed. checkInstrumented needs
	// it: a narrowed file can legitimately contribute NO mutants, and its
	// absence from the report is then a fact about the hunk, not a drop.
	narrowed := narrowedSet(requested, s.Workdir, ranges)
	reportPath := s.reportPath()
	if err := lr.clearReport("", reportPath); err != nil {
		return nil, err
	}
	cmd, err := lr.toolCmd(args, func(a []string) *exec.Cmd { return strykerBuildCmd(s, a) })
	if err != nil {
		return nil, err
	}
	if !lr.remoteRun() {
		// Only meaningful locally. Remotely the workdir is the `cd` inside the
		// ssh command, and setting it here would chdir the ssh client instead.
		cmd.Dir = s.workDir()
	}
	// TEED, not captured. The user still sees the whole stream as it arrives;
	// a bounded prefix is retained purely so a failure can quote the real cause
	// instead of guessing at it.
	head := &headBuffer{limit: strykerHeadBytes}
	var out io.Writer = os.Stderr
	if s.stream != nil {
		out = s.stream
	}
	sink := io.MultiWriter(out, head)
	cmd.Stdout = sink
	cmd.Stderr = sink
	s.leg.ran = true
	// Retained past the branch below: the exit status is the one fact about a
	// reportless run worth recording, and it is only available here.
	runErr := cmd.Run()
	exitStatus := 0
	if runErr != nil {
		// Stryker exits non-zero when surviving mutants exist —
		// that's a successful run with bad results, not an adapter
		// failure. We still try to read the report.
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return nil, fmt.Errorf("stryker invocation failed: %w (is stryker installed in the project? `npm i -D %s` or equivalent)", runErr, strykerPin)
		}
		exitStatus = exitErr.ExitCode()
	}

	if err := lr.fetchReport("", reportPath); err != nil {
		fmt.Fprintf(os.Stderr, "stryker: fetch report: %v\n", err)
	}

	b, err := os.ReadFile(reportPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// NOT "check stryker config". That advice was wrong in every case
			// it was actually hit: a dry run killed by a missing environment
			// variable, a --mutate list that resolved to nothing, a crash in
			// the instrumenter. The config was fine each time and the real
			// cause was sitting at the HEAD of the output, which the user had
			// just watched scroll past.
			//
			// The head goes to the TERMINAL, not into the error. The user
			// has already watched the whole stream scroll past, so the cause
			// is re-printed here, at the failure point, where they are
			// looking — and the error carries only facts ABOUT that output
			// (spec decision cut_point). Nothing downstream has to scrub,
			// because the string was never built.
			if report, ok := s.emptyDryRun(exitStatus, head, files, requested, ranges); ok {
				report.Excluded = excluded
				return report, nil
			}
			head.printHead(os.Stderr, "stryker", strykerHeadLines)
			fmt.Fprintln(os.Stderr)
			err := fmt.Errorf("stryker did not write a report at %s: %w",
				reportPath, RecordToolFailure("stryker", exitStatus, Observed(head.observed())).toLog(s.stream != nil))
			// Attached only on an initial-test-run abort. Unconditionally it
			// would claim a truncated failure list on aborts that never
			// printed one — a bad --mutate glob, a missing runner, a crash in
			// the instrumenter (locked decision note_trigger). Fixed
			// dross-authored prose, so it stays in the error.
			if head.contains(strykerInitialTestFailureText) {
				err = fmt.Errorf("%w\n%s", err, strykerInitialTestTruncationNote)
			}
			return nil, err
		}
		return nil, fmt.Errorf("read stryker report: %w", err)
	}
	report, err := s.parseRanged(b, requested, ranges)
	if err != nil {
		return nil, err
	}
	// BEFORE rePrefixFiles, which rewrites the report's keys from
	// workdir-relative to repo-relative. `requested` is the trimmed
	// workdir-relative form, so the two only speak the same paths on this side
	// of that call — one line later and every path would look dropped.
	if err := s.checkInstrumented(b, requested, narrowed, head); err != nil {
		return nil, err
	}
	s.dropExcluded(report, requested, excluded)
	s.rePrefixFiles(report)
	report.Excluded = excluded
	return report, nil
}

// strykerReuseNoConfigLine is the stderr line every reused-report leg prints:
// the reuse arm launches nothing, so the scope helper never runs and the
// config's exclusions cannot be applied (D-10, an accepted trade-off). A file
// the config excludes is therefore reported as measured rather than skipped,
// and this line is what says so.
const strykerReuseNoConfigLine = "stryker: --reuse-report: reuse cannot apply stryker config exclusions — no helper runs without a launch, so a file the config excludes is reported as measured, not skipped\n"

// reuseReport is the ReuseReport arm of RunRanges: the same request
// computation and the same post-report checks, with the launch cut out.
//
// LOUD BY DESIGN. A reused report is a measurement of whatever tree stryker
// saw when it ran, and nothing here can prove that was this tree. So the
// path and the file's mtime are printed at the point of use, and the head
// buffer handed to checkInstrumented is empty — no run, so nothing could
// have warned, and every absent file reads as "contributed no mutants".
//
// Only the static exclusions apply here: files arrives already filtered, and
// excluded names what the filter took. Their rows are dropped from the reused
// report, which may well hold them — it is whatever the earlier run measured.
// Config exclusions need the scope helper, which is a spawn; see
// strykerReuseNoConfigLine.
func (s *Stryker) reuseReport(files []string, ranges map[string][]Range, excluded []Exclusion) (*Report, error) {
	fmt.Fprint(os.Stderr, strykerReuseNoConfigLine)
	_, requested, err := s.runArgs(files, ranges)
	if err != nil {
		return nil, err
	}
	narrowed := narrowedSet(requested, s.Workdir, ranges)
	reportPath := s.reportPath()
	info, err := os.Stat(reportPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("--reuse-report: no stryker report at %s — nothing to reuse; run without the flag", reportPath)
		}
		return nil, fmt.Errorf("--reuse-report: stat %s: %w", reportPath, err)
	}
	fmt.Fprintf(os.Stderr,
		"stryker: REUSING existing report %s — written %s (%s ago); no run was launched, so this measures the tree as it was then\n",
		reportPath, info.ModTime().UTC().Format(time.RFC3339), time.Since(info.ModTime()).Round(time.Minute))
	b, err := os.ReadFile(reportPath)
	if err != nil {
		return nil, fmt.Errorf("read stryker report: %w", err)
	}
	report, err := s.parseRanged(b, requested, ranges)
	if err != nil {
		return nil, err
	}
	if err := s.checkInstrumented(b, requested, narrowed, &headBuffer{limit: strykerHeadBytes}); err != nil {
		return nil, err
	}
	s.dropExcluded(report, requested, excluded)
	s.rePrefixFiles(report)
	report.Excluded = excluded
	return report, nil
}

// strykerScopeTimeout bounds one scope helper call. Loading a config and
// matching a few globs takes seconds; the bound is for a node that hangs —
// a config that waits on the network, a broken install — which would
// otherwise hold the leg, and on a remote leg the host lock, indefinitely.
// A variable so tests can lower it.
var strykerScopeTimeout = 2 * time.Minute

// strykerScope is the scope seam: the production default is (*Stryker).scope.
// The package's TestMain parks it on keep-everything, as it parks the host
// lock, so a test that fakes the tool is not also made to fake the helper;
// tests of the scope itself opt back in.
var strykerScope = (*Stryker).scope

// staticPartition splits files into those a path alone lets through and
// those StaticExclusion excludes, both in the order given. Excluded paths are
// the caller's own, repo-relative.
func (s *Stryker) staticPartition(files []string) (kept []string, excluded []Exclusion) {
	for _, f := range files {
		if reason, ok := s.StaticExclusion(f); ok {
			excluded = append(excluded, Exclusion{File: f, Reason: reason})
			continue
		}
		kept = append(kept, f)
	}
	return kept, excluded
}

// inWorkdir reports whether a repo-relative file lies under the leg's Workdir
// — every file does when there is none.
func (s *Stryker) inWorkdir(file string) bool {
	return s.Workdir == "" || strings.HasPrefix(file, s.Workdir+"/")
}

// trimWorkdir is runArgs' trim: a repo-relative path made relative to the
// directory stryker runs in.
func (s *Stryker) trimWorkdir(file string) string {
	if s.Workdir == "" {
		return file
	}
	return strings.TrimPrefix(file, s.Workdir+"/")
}

// scopePartition asks the scope helper about the files under the leg's
// Workdir and splits files into the ones to mutate and the ones the config,
// or Stryker's defaults, leave out — both in the order given and in the
// caller's repo-relative form, so the kept list stays index-aligned with the
// request runArgs derives from it.
//
// A file OUTSIDE the Workdir is not put to it: the helper matches relative to
// the directory stryker runs in, and a path it would have to reach with "../"
// is not one its globs can speak for. Such a file goes to --mutate exactly as
// it always did. The helper still runs when every file is one of those, over
// an empty list: whether stryker has a config to run on at all is a question
// about the leg, not about any file.
func (s *Stryker) scopePartition(lr *Launcher, files []string) ([]string, []Exclusion, error) {
	// Never nil: the helper reads the list as an array, and nil marshals to null.
	ask := []string{}
	for _, f := range files {
		if s.inWorkdir(f) {
			ask = append(ask, s.trimWorkdir(f))
		}
	}
	_, out, err := strykerScope(s, lr, ask)
	if err != nil {
		return nil, nil, err
	}
	reasons := make(map[string]ExclusionReason, len(out))
	for _, e := range out {
		reasons[e.File] = e.Reason
	}
	var kept []string
	var excluded []Exclusion
	for _, f := range files {
		if s.inWorkdir(f) {
			if reason, ok := reasons[s.trimWorkdir(f)]; ok {
				excluded = append(excluded, Exclusion{File: f, Reason: reason})
				continue
			}
		}
		kept = append(kept, f)
	}
	return kept, excluded, nil
}

// scope runs strykerScopeScript over files — workdir-relative — and returns
// its verdicts through parseStrykerScope.
//
// It goes through the launcher's toolCmdStdin, the tool call's own route:
// locally through strykerBuildCmd, so a docker Prefix is honoured and the
// helper resolves the same node_modules stryker will; remotely as an ssh on
// the leg's hold, after the push and the restore, in the joined workdir. The
// script rides on stdin, never in argv.
//
// Every failure is ErrStrykerScope, and every one fails the leg. A helper
// that outlives strykerScopeTimeout is killed — the local node, or the local
// ssh carrying the remote one — so a hung config cannot keep the leg, or the
// host lock the leg's Close releases, held.
func (s *Stryker) scope(lr *Launcher, files []string) ([]string, []Exclusion, error) {
	prelude, err := json.Marshal(struct {
		Files []string `json:"files"`
	}{files})
	if err != nil {
		return nil, nil, strykerScopeError("the request could not be encoded")
	}
	payload := "const __dross = " + string(prelude) + ";\n" + strykerScopeScript
	cmd, err := lr.toolCmdStdin([]string{"node", "-"}, payload, func(a []string) *exec.Cmd { return strykerBuildCmd(s, a) })
	if err != nil {
		// The hold, the push and the restore: launcher errors whose identity
		// (a busy host, a transport failure) verify maps, so left unwrapped.
		return nil, nil, err
	}
	if !lr.remoteRun() {
		cmd.Dir = s.workDir()
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	// Stryker's own logging and anything the config prints: the helper routes
	// both to stderr, which is the tool stream's place.
	var errOut io.Writer = os.Stderr
	if s.stream != nil {
		errOut = s.stream
	}
	cmd.Stderr = errOut
	// A child node leaves behind would hold the stdout pipe open past the kill
	// below; WaitDelay bounds how long Wait waits for it.
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("%w: %s could not be started: %w", ErrStrykerScope, cmd.Args[0], err)
	}
	var timedOut atomic.Bool
	timer := time.AfterFunc(strykerScopeTimeout, func() {
		timedOut.Store(true)
		// Ignored: the process may already have exited between the timer
		// firing and the kill, and the timeout is reported through timedOut
		// either way.
		_ = cmd.Process.Kill()
	})
	waitErr := cmd.Wait()
	timer.Stop()
	if timedOut.Load() {
		return nil, nil, fmt.Errorf("%w: the helper gave no answer within %s and was killed", ErrStrykerScope, strykerScopeTimeout)
	}

	exit := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if !errors.As(waitErr, &ee) {
			return nil, nil, fmt.Errorf("%w: the helper did not run to completion", ErrStrykerScope)
		}
		exit = ee.ExitCode()
		// ssh's own 255 and the remote shell's 126/127: nothing was asked.
		if fatal := lr.remoteExitFatal("node", exit); fatal != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrStrykerScope, fatal)
		}
	}
	// `node -` with nothing on its stdin runs an empty program: exit 0, not a
	// byte out. That is a prefix that did not forward stdin — `docker exec`
	// without -i — and saying so beats "the helper gave no answer".
	if exit == 0 && len(bytes.TrimSpace(stdout.Bytes())) == 0 {
		return nil, nil, strykerScopeError("node ran no program and printed nothing — the helper is sent to `node -` on stdin, so the runtime prefix must forward stdin (docker exec needs -i)")
	}
	kept, excluded, err := parseStrykerScope(stdout.Bytes(), files)
	switch {
	case err != nil && exit != 0:
		return nil, nil, fmt.Errorf("%w (the helper exited %d)", err, exit)
	case err != nil:
		return nil, nil, err
	case exit != 0:
		return nil, nil, strykerScopeError(fmt.Sprintf("the helper answered but exited %d", exit))
	}
	return kept, excluded, nil
}

// dropExcluded removes the rows and survivors of excluded files from a report
// still keyed workdir-relative — before rePrefixFiles — and re-derives the
// aggregates and the score from what is left.
//
// A fresh run was never asked to mutate them, so this is normally a no-op; a
// reused report is whatever an earlier run measured, and may hold a test
// file's survivors. Each key is attributed by requestedFor over the kept and
// the excluded paths together, so a kept file whose path ends in an excluded
// one keeps its rows.
func (s *Stryker) dropExcluded(r *Report, requested []string, excluded []Exclusion) {
	if r == nil || len(excluded) == 0 {
		return
	}
	all := append([]string(nil), requested...)
	gone := make(map[string]bool, len(excluded))
	for _, e := range excluded {
		f := filepath.ToSlash(s.trimWorkdir(e.File))
		all = append(all, f)
		gone[f] = true
	}
	isGone := func(key string) bool { return gone[requestedFor(key, all)] }
	for key, st := range r.Files {
		if !isGone(key) {
			continue
		}
		r.Killed -= st.Killed
		r.Survived -= st.Survived
		r.Timeout -= st.Timeout
		r.Errors -= st.Errors
		r.NotCovered -= st.NotCovered
		delete(r.Files, key)
	}
	r.Surviving = slices.DeleteFunc(r.Surviving, func(m Mutant) bool { return isGone(m.File) })
	r.Score = PooledScore(r.Killed, r.Survived, r.Timeout)
}

const (
	// How much of the tool's output to retain, and how much of THAT to quote.
	// Bounded so a runaway run cannot be held in memory, generous enough that
	// a stack trace preceded by a banner still contains the cause.
	strykerHeadBytes = 64 << 10
	strykerHeadLines = 40
)

// strykerDropWarningText is Stryker's own wording when a --mutate glob resolves
// to no file (@stryker-mutator/core, src/fs/project-reader.ts). Named here so
// the constant and the error message that surfaces it cannot drift apart.
const strykerDropWarningText = "did not result in any files"

// strykerInitialTestFailureText is Stryker's own header for the list of tests
// that failed during its initial test run, verbatim off @stryker-mutator/core
// 9.6.1 (the value of strykerPin), trailing colon included. Named here for the
// same reason as strykerDropWarningText: so the constant and the message that
// depends on it cannot drift apart.
//
// It is keyed on rather than the Stryker-level "There were failed tests in the
// initial test run." because it is the truncated list's OWN header — gating on
// it cannot claim a list was truncated when none was printed. Both lines reach
// dross by the same route anyway: dross tolerates any *exec.ExitError, so
// Stryker's ConfigError never arrives as an error value and the tee'd head
// buffer is the only matchable thing.
//
// The truncation behind strykerInitialTestTruncationNote was OBSERVED, not
// inferred: two consecutive aborts on one unchanged config each named a single
// failing test, and the second offender had been failing throughout the first
// run without ever being mentioned.
const strykerInitialTestFailureText = "One or more tests failed in the initial test run:"

// strykerInitialTestTruncationNote is appended to the no-report error when the
// retained head matches strykerInitialTestFailureText. Without it the reader
// takes the one named test for the whole problem, fixes it, and is surprised
// by the next abort.
const strykerInitialTestTruncationNote = "stryker aborted on its initial test run and names ONLY the first failing test above — " +
	"that list is truncated by design, so an unknown number of further failures remain. " +
	"Fix the one it named, re-run, and expect it to name another.\n"

// strykerQuietRangedFormat is the line naming narrowed files that yielded no
// mutants: checkInstrumented's for a file absent from the report, parseRanged's
// for a .svelte whose mutants all fell outside its ranges.
const strykerQuietRangedFormat = "stryker: %d narrowed file(s) contributed no mutants in their changed lines: %s\n"

// strykerNoTestsText is Stryker's own line for a dry run that collected no
// test, verbatim off @stryker-mutator/core 9.6.1 (3-dry-run-executor). Named
// for the same reason as strykerDropWarningText.
const strykerNoTestsText = "No tests were found"

// emptyDryRun answers the one reportless run that is not a failure: a leg whose
// dry run collected no test — a .svelte no test imports, alone in its leg —
// and whose ranges hold no mutable code, like a style-only hunk.
//
// --allowEmpty lets that run finish, but Stryker then returns before any
// reporter runs (4-mutation-test-executor, 9.6.1), so there is no report and
// no instrumented mutant to narrow. The zero is therefore PROVED here rather
// than read: every requested file must be a ranged .svelte, and no construct
// of it — the spans every one of its mutants lies in — may touch its ranges.
//
// Anything short of that falls through to the reportless error. A .ts with no
// test, a .svelte measured whole, or a hunk inside a script function holds
// mutants no test reached, and a zero there would be a phase passing having
// measured nothing.
//
// files is the caller's repo-relative list and requested its workdir-trimmed
// form, index for index (runArgs). The resolver is handed files[i], never a
// path rebuilt from Workdir: that is the caller's own path, the one verify
// hands Constructs when it plans the ranges.
func (s *Stryker) emptyDryRun(exitStatus int, head *headBuffer, files, requested []string, ranges map[string][]Range) (*Report, bool) {
	if exitStatus != 0 || !head.contains(strykerNoTestsText) || head.contains(strykerDropWarningText) {
		return nil, false
	}
	held := svelteRanges(requested, s.Workdir, ranges)
	for i, f := range requested {
		rs := held[filepath.ToSlash(f)]
		if len(rs) == 0 {
			return nil, false
		}
		cs, err := s.Constructs(files[i])
		if err != nil {
			fmt.Fprintf(os.Stderr, "stryker: no test relates to %s, and its ranges could not be shown to hold no construct: %v\n", f, err)
			return nil, false
		}
		if slices.ContainsFunc(cs, func(c Construct) bool { return touchesAny(c, rs) }) {
			return nil, false
		}
	}
	fmt.Fprintf(os.Stderr, strykerQuietRangedFormat, len(requested), strings.Join(requested, ", "))
	return (&strykerReport{}).report(), true
}

// touchesAny reports whether c shares a line with any of rs.
func touchesAny(c Construct, rs []Range) bool {
	for _, r := range rs {
		if c.Start <= r.End && r.Start <= c.End {
			return true
		}
	}
	return false
}

// checkInstrumented hard-fails the run when stryker did not instrument a file
// it was asked to mutate (locked decision drop_behaviour).
//
// A PARTIAL SCORE IS WORSE THAN NO SCORE, because it looks complete. That is
// not hypothetical: on 2026-08-26 six SvelteKit bracket route paths were
// dropped from a --mutate list by a glob mismatch, and the run reported a
// perfectly ordinary score over the files that survived the drop. Nobody
// noticed, because nothing said anything.
//
// THE SIGNAL IS THE SET OF PATHS THE REPORT MENTIONS, not the set carrying
// counted mutants, and that distinction is load-bearing. A file whose glob
// matched but whose every mutant is Ignored — the `// Stryker disable all`
// case — appears in the report's `files` object with a mutants array, yet
// ParseStrykerJSON adds NO row for it (Ignored is not counted). Diffing
// against report.Files would therefore hard-fail on a file that was
// instrumented perfectly well, and such files are common enough to make the
// check unusable. Reading the raw keys tells the two apart exactly.
//
// ABSENCE ALONE IS NOT A DROP. A file can legitimately contribute ZERO mutants
// and then appear in no report key at all: a narrowed file whose hunk only
// touched comments, imports or a type annotation, and — the whole-file case —
// a declarations-only .d.ts or a .svelte whose script is imports and a Props
// interface. Stryker omits such files from the report's `files` object
// entirely, which is indistinguishable HERE from the drop this guard exists
// to catch. On 2026-09-18 a complete 7h48m run over 181 files was refused for
// two such files (feastahead src/app.d.ts, EmptyState.svelte), and the whole
// leg was lost.
//
// So the DISCRIMINATOR IS STRYKER'S OWN DROP WARNING, not the file's shape.
// A --mutate glob that resolves to nothing — the 2026-08-26 bracket-path
// case — makes stryker print strykerDropWarningText at project-read time,
// and while that line is in the head buffer every absent file refuses, as
// before. While it is absent, an absent file contributed no mutants and is
// named on stderr instead. The head is bounded (strykerHeadBytes), but the
// warning is printed before the dry run, well inside the first 64 KB of any
// run that got as far as writing a report.
func (s *Stryker) checkInstrumented(data []byte, requested []string, narrowed map[string]bool, head *headBuffer) error {
	var raw strykerReport
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("decode stryker report: %w", err)
	}
	mentioned := make(map[string]struct{}, len(raw.Files))
	for path := range raw.Files {
		mentioned[filepath.ToSlash(path)] = struct{}{}
	}

	var dropped []string
	for _, want := range requested {
		want = filepath.ToSlash(want)
		if _, ok := mentioned[want]; ok {
			continue
		}
		// Suffix fallback: a report keyed on absolute paths still names the
		// same file. A genuinely dropped path appears in no key at all, by
		// suffix or otherwise, so this cannot mask the fault it is checking.
		matched := false
		for got := range mentioned {
			if strings.HasSuffix(got, "/"+want) {
				matched = true
				break
			}
		}
		if !matched {
			dropped = append(dropped, want)
		}
	}
	if len(dropped) > 0 && !head.contains(strykerDropWarningText) {
		var quietRanged, quietWhole []string
		for _, d := range dropped {
			if narrowed[d] {
				quietRanged = append(quietRanged, d)
			} else {
				quietWhole = append(quietWhole, d)
			}
		}
		if len(quietRanged) > 0 {
			fmt.Fprintf(os.Stderr, strykerQuietRangedFormat, len(quietRanged), strings.Join(quietRanged, ", "))
		}
		if len(quietWhole) > 0 {
			fmt.Fprintf(os.Stderr,
				"stryker: %d whole file(s) contributed no mutants (nothing mutable — declarations, imports or types only): %s\n",
				len(quietWhole), strings.Join(quietWhole, ", "))
		}
		return nil
	}
	if len(dropped) == 0 {
		return nil
	}

	msg := fmt.Sprintf(
		"stryker instrumented none of %d file(s) it was asked to mutate: %s.\n"+
			"Refusing to report a score over the rest: a partial run looks exactly like a complete one,\n"+
			"which is how six route files vanished from a run unnoticed on 2026-08-26.\n",
		len(dropped), strings.Join(dropped, ", "))
	// Reached only with the warning in the head — absence without it returned
	// above — so the hint is unconditional.
	msg += "stryker said so itself — look for \"" + strykerDropWarningText + "\" below.\n"
	// The tool SUCCEEDED here — it wrote a report, it just did not instrument
	// everything. So there is no tool failure to record, and the dropped-path
	// list is the whole diagnostic. The head still goes to the terminal, where
	// the "did not result in any files" line the hint points at is readable.
	fmt.Fprintln(os.Stderr)
	head.printHead(os.Stderr, "stryker", strykerHeadLines)
	fmt.Fprintln(os.Stderr)
	return errors.New(msg)
}

// strykerPin is the exact @stryker-mutator/core version dross invokes.
//
// `npx --yes @stryker-mutator/core` with no version is a supply-chain hole, not
// a convenience: --yes suppresses the install prompt, so an unpinned spec means
// dross silently downloads and executes whatever the registry serves as latest
// at that moment — on a developer machine, inside the repo, with the repo's own
// test command wired in. That is the shape the 2025–2026 npm registry
// compromises took. A pinned version narrows it to one artifact that can be
// reviewed before it changes, and bumping it becomes a visible diff.
//
// Bump deliberately: read the release notes, then update this one constant.
// Both the invocation and the install hint read it, and TestStrykerHintUsesSamePin
// fails if they ever drift apart.
const strykerPin = "@stryker-mutator/core@9.6.1"

// runArgs builds the stryker invocation. The scoped package name matters:
// bare "stryker" on the npm registry is the ancient pre-scoped package and
// crashes on modern Node (MODULE_NOT_FOUND); npx resolves a project-local
// @stryker-mutator/core first and --yes fetches the right fallback.
// --mutate paths are workdir-relative because stryker runs in Workdir.
//
// npx has no end-of-options token — it consumes leading-dash arguments itself
// before the wrapped binary ever sees them — so a derived value beginning with
// a dash is refused rather than fenced. Both derived inputs are checked: the
// Workdir, which comes straight from project.toml, and each --mutate entry
// AFTER the prefix trim, because it is the trimmed form that lands in the argv.
//
// It returns the argv AND the trimmed, UNESCAPED request list. The second
// value is what the report's file keys can be compared against: the keys come
// back in the real path form, so a caller diffing them against the argv's
// escaped form would find every bracket path "missing".
//
// ORDER IS LOAD-BEARING. The escape runs last — after the workdir trim and
// after the argfence check, never instead of either. Escaping first would
// leave the fence inspecting a string the argv no longer contains.
func (s *Stryker) runArgs(files []string, ranges map[string][]Range) (argv []string, requested []string, err error) {
	if _, err := argfence.Fence("npx", "workdir", s.Workdir); err != nil {
		return nil, nil, err
	}
	requested = make([]string, 0, len(files))
	for _, f := range files {
		if s.Workdir != "" {
			f = strings.TrimPrefix(f, s.Workdir+"/")
		}
		requested = append(requested, f)
	}
	if _, err := argfence.Fence("npx", "mutate path", requested...); err != nil {
		return nil, nil, err
	}
	// A comma is the one character no escape can carry: Stryker's CLI splits
	// --mutate on "," before it globs anything, so "src/a,b.ts" would become
	// the two globs "src/a" and "b.ts" — the file dropped, a stranger maybe
	// mutated. The leg's static exclusion normally removes such a path before
	// it gets here; this is the backstop, and it refuses rather than guesses.
	for _, f := range requested {
		if strings.Contains(f, ",") {
			return nil, nil, fmt.Errorf("stryker: cannot pass %q to --mutate: the path contains a comma, and stryker splits --mutate on ',' before matching, so it would become two globs", f)
		}
	}
	mutate := make([]string, 0, len(requested))
	for _, f := range requested {
		// ORDER, again. The escape runs on the PATH, and the range is appended
		// to the escaped result — never the other way round. escapeGlobMeta
		// wraps the final segment in "@(...)", and a ":10-12" already glued on
		// would end up inside the wrapper, part of the filename. Stryker's own
		// spec is "<glob>:<start>-<end>", so the range is the suffix by
		// definition.
		escaped := escapeGlobMeta(f)
		rs := ranges[rangeKey(f, s.Workdir)]
		if len(rs) == 0 {
			mutate = append(mutate, escaped)
			continue
		}
		// VALIDATED AS A SET, before a single range is emitted. Emitting the
		// good ones and then falling back on the bad one would put both
		// "a.ts:1-2" and "a.ts" in the same --mutate list: harmless to the
		// result, but it makes the argv misdescribe the run, and an argv that
		// misdescribes the run is how a scope problem hides.
		bad := -1
		for i, r := range rs {
			if !r.Valid() {
				bad = i
				break
			}
		}
		if bad >= 0 {
			// A malformed range would silently select nothing, which is the
			// whole-file case wearing a narrowed file's clothes. Fall back to
			// the whole file, loudly enough to be greppable.
			fmt.Fprintf(os.Stderr,
				"stryker: ignoring malformed range %d-%d for %s; mutating the whole file\n",
				rs[bad].Start, rs[bad].End, f)
			mutate = append(mutate, escaped)
			continue
		}
		// Instrumented whole and narrowed from the report: see svelteRanges.
		if isSvelte(f) {
			mutate = append(mutate, escaped)
			continue
		}
		for _, r := range rs {
			mutate = append(mutate, fmt.Sprintf("%s:%d-%d", escaped, r.Start, r.End))
		}
	}
	// --allowEmpty: a dry run that collects no test finishes instead of
	// aborting. It still writes no report, so RunRanges decides what such a
	// run measured: see emptyDryRun.
	return []string{"npx", "--yes", strykerPin, "run",
		"--mutate", strings.Join(mutate, ","),
		"--reporters", "json",
		"--allowEmpty"}, requested, nil
}

// rangeKey maps a workdir-TRIMMED path back to the key the caller's range map
// uses, which is repo-relative. The trim is what runArgs did one step earlier;
// undoing it here keeps the map's keys in the caller's vocabulary rather than
// making every caller learn the adapter's workdir.
func rangeKey(trimmed, workdir string) string {
	if workdir == "" {
		return trimmed
	}
	return workdir + "/" + trimmed
}

// narrowedSet reports which of the trimmed request paths were range-scoped.
func narrowedSet(requested []string, workdir string, ranges map[string][]Range) map[string]bool {
	if len(ranges) == 0 {
		return nil
	}
	out := map[string]bool{}
	for _, f := range requested {
		if len(ranges[rangeKey(f, workdir)]) > 0 {
			out[f] = true
		}
	}
	return out
}

// isSvelte reports whether path is a Svelte component.
func isSvelte(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".svelte")
}

// svelteRanges returns the ranges runArgs held back from the argv, keyed by the
// trimmed request path.
//
// STRYKER CANNOT RANGE A .svelte ITSELF. Its instrumenter parses each <script>
// body and each template expression as a separate document, then compares a
// --mutate range to the node's line INSIDE that document, adding the document's
// offset only when it reports the mutant (@stryker-mutator/instrumenter 9.6.1,
// transformBabel against Mutant.toApiLocation). So "Widget.svelte:9-12" selects
// lines 9-12 of every block: the wrong function in the script, and nothing at
// all in a one-line template expression. No shift of the range fixes that,
// because one range applies to every block and each has its own offset.
//
// The report's locations ARE the file's own lines, the ones the construct spans
// are in. So a .svelte is instrumented whole and parseRanged drops every mutant
// outside its ranges. The tool does test the dropped mutants, which is the price
// of a scope that is right.
//
// A malformed range is left out: runArgs fell back to the whole file for it, and
// a file measured whole must be reported whole.
func svelteRanges(requested []string, workdir string, ranges map[string][]Range) map[string][]Range {
	out := map[string][]Range{}
	for _, f := range requested {
		rs := ranges[rangeKey(f, workdir)]
		if !isSvelte(f) || len(rs) == 0 || slices.ContainsFunc(rs, func(r Range) bool { return !r.Valid() }) {
			continue
		}
		out[filepath.ToSlash(f)] = rs
	}
	return out
}

// requestedFor names the request path a report key belongs to, or "" for none.
// The suffix limb is checkInstrumented's: a report keyed on absolute paths names
// the same file. It searches every requested path, not just the ranged ones, and
// the longest wins: otherwise a file requested whole, packages/x/src/Widget.svelte,
// would take the ranges of src/Widget.svelte, whose path is its suffix.
func requestedFor(key string, requested []string) string {
	key = filepath.ToSlash(key)
	var best string
	for _, want := range requested {
		want = filepath.ToSlash(want)
		if key == want {
			return want
		}
		if strings.HasSuffix(key, "/"+want) && len(want) > len(best) {
			best = want
		}
	}
	return best
}

// inRanges applies Stryker's own rule for a --mutate range: a mutant counts only
// when it sits wholly inside one, so a mutant spanning a construct's edge stays
// out here as it does for a .ts.
func inRanges(m strykerMutant, rs []Range) bool {
	for _, r := range rs {
		if m.Location.Start.Line >= r.Start && m.Location.End.Line <= r.End {
			return true
		}
	}
	return false
}

// parseRanged is ParseStrykerJSON with svelteRanges applied. The report on disk
// stays the tool's own, so --reuse-report can read it under any ranges, and
// checkInstrumented keeps reading it: an instrumented file whose mutants all
// fell outside its ranges was not dropped.
func (s *Stryker) parseRanged(data []byte, requested []string, ranges map[string][]Range) (*Report, error) {
	held := svelteRanges(requested, s.Workdir, ranges)
	if len(held) == 0 {
		return ParseStrykerJSON(data)
	}
	var raw strykerReport
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decode stryker report: %w", err)
	}
	var quiet []string
	for path, f := range raw.Files {
		rs := held[requestedFor(path, requested)]
		if len(rs) == 0 {
			continue
		}
		kept := make([]strykerMutant, 0, len(f.Mutants))
		for _, m := range f.Mutants {
			if inRanges(m, rs) {
				kept = append(kept, m)
			}
		}
		if len(kept) == 0 && len(f.Mutants) > 0 {
			quiet = append(quiet, path)
		}
		f.Mutants = kept
		raw.Files[path] = f
	}
	if len(quiet) > 0 {
		slices.Sort(quiet)
		fmt.Fprintf(os.Stderr, strykerQuietRangedFormat, len(quiet), strings.Join(quiet, ", "))
	}
	return raw.report(), nil
}

// escapeGlobMeta makes a literal path safe to hand Stryker as a --mutate glob.
//
// TWO layers rewrite this string on its way to the tool, and a fix for either
// one alone does nothing. Both were measured against the installed toolchain on
// 2026-08-26 rather than reasoned about.
//
// LAYER 1 — minimatch, inside Stryker. "[" opens a character class, so
// src/routes/recipes/[id]/+page.server.ts is read as "one of i, d" and matches
// nothing on disk. Stryker then drops the file from the run WITHOUT an error:
// it logs "did not result in any files" and reports a score over whatever
// remained, which looks exactly like a healthy run. Six real SvelteKit route
// files vanished that way on 2026-08-26.
//
// "[" is not the only character minimatch reads. "*" and "?" are wildcards, so
// star*.ts also matches starX.ts — the opposite failure, a file that is NOT in
// the diff mutated beside the one that is. "{" and "}" open a brace expansion
// ({1..3} is three globs). An extglob introducer — @ ! + ? * — directly before
// "(" makes a pattern list, so +page@(group).svelte is read as +pagegroup.svelte
// and the real file is dropped. A leading "!" is Stryker's own negation marker,
// checked on the raw pattern before any glob library sees it.
//
// The bracket-EXPRESSION form is the fix for every one of them: "[[]" is a class
// containing only "[", "[*]" one containing only "*", and so on. Backslash
// escaping is the obvious alternative and it is WRONG — Stryker builds its
// FileMatcher with normalizeFileName(path.resolve(pattern)) and
// normalizeFileName is replace(/\\/g, "/"), so every backslash becomes a forward
// slash before minimatch sees the pattern and "\\[id\\]" matches nothing either,
// silently. A leading "!" cannot be bracketed (Stryker tests the first byte, not
// a glob), so it gets a "./" prefix instead: the pattern no longer starts with
// "!", and path.resolve discards the "./" before matching.
//
// Parentheses are rewritten only where minimatch would read them: after an
// introducer, or inside the final-segment wrapper below, where they would close
// it early. A SvelteKit group like (app) is literal to minimatch everywhere
// else and stays byte-identical, so the commonest route shape is not churned.
// "|" is literal outside an extglob and an alternation inside one, so it too is
// bracketed only inside the wrapper. Spaces and a bare "@" mean nothing to
// either layer and are left alone.
//
// LAYER 2 — npm, before Stryker is even spawned. dross invokes stryker through
// `npx`, and npm runs the command via `sh -c` after escaping each argument with
// @npmcli/promise-spawn's sh(), which quotes only when the argument matches:
//
//	/[\t\n\r "#$&'()*;<>?\\`|~]/
//
// "[", "]", "{" and "}" are absent from that set. So a bracket-only path is
// handed to the shell UNQUOTED, the shell glob-expands "[[]id[]]" back to the
// real on-disk name "[id]" (and a bash-backed sh brace-expands "{1..3}"), and
// Stryker receives exactly the raw form layer 1 was escaping away. The cruelty
// is the condition: the shell only expands a glob that MATCHES, so the escape is
// undone precisely when the file exists — the one case that matters.
// (npm 11.14.1.)
//
// So whenever the path was rewritten at all, the last path segment is wrapped
// in an extglob, "@(name)". To minimatch that is a no-op — "@(x)" matches
// exactly x — while the parentheses put the argument inside npm's quoting set,
// so the shell never sees a glob at all. Measured: the wrapped form reaches
// Stryker byte-identical, and matches the target file while not matching an
// unrelated one. An extglob is matched within one path segment, so a wrapper
// spanning "/" would stop matching: the FINAL segment only.
//
// A comma cannot be expressed at all — Stryker splits --mutate on "," before it
// globs anything — so runArgs refuses such a path; it never reaches here.
//
// SINGLE PASS, deliberately. Sequential ReplaceAll calls corrupt nested
// brackets — a "]" pass rewrites the "]" a "[" pass just emitted, so "[[opt]]"
// comes out mangled instead of "[[][[]opt[]][]]".
//
// A path neither layer misbehaves on is returned byte-identical: rewriting it
// would change every existing measurement.
func escapeGlobMeta(path string) string {
	if !needsGlobEscape(path) {
		return path
	}
	final := strings.LastIndex(path, "/") + 1 // byte offset of the final segment

	var b strings.Builder
	b.Grow(len(path) + 16)
	if strings.HasPrefix(path, "!") {
		b.WriteString("./")
	}
	var prev rune
	// inGroup: this directory segment has had an introducer-paren bracketed,
	// so every later paren in it is bracketed too — the pair stays a pair.
	inGroup := false
	for i, r := range path {
		inFinal := i >= final
		switch {
		case r == '/':
			inGroup = false
			b.WriteRune(r)
		case strings.ContainsRune("[]*?{}", r),
			inFinal && strings.ContainsRune("()|", r):
			bracketRune(&b, r)
		case r == '(' && isExtglobIntroducer(prev):
			inGroup = true
			bracketRune(&b, r)
		case inGroup && (r == '(' || r == ')'):
			bracketRune(&b, r)
		default:
			b.WriteRune(r)
		}
		prev = r
	}
	escaped := b.String()

	cut := strings.LastIndex(escaped, "/")
	return escaped[:cut+1] + "@(" + escaped[cut+1:] + ")"
}

// needsGlobEscape reports whether minimatch or Stryker would read anything in
// path as more than a literal: a glob metacharacter, a leading negation, or a
// "(" an introducer turns into an extglob. "|" and other parentheses only
// matter inside an extglob, which a path that needs none of the above never
// gets.
func needsGlobEscape(path string) bool {
	if strings.ContainsAny(path, "[]*?{}") || strings.HasPrefix(path, "!") {
		return true
	}
	var prev rune
	for _, r := range path {
		if r == '(' && isExtglobIntroducer(prev) {
			return true
		}
		prev = r
	}
	return false
}

// isExtglobIntroducer reports whether r, directly before "(", makes minimatch
// read the parenthesised run as an extglob pattern list.
func isExtglobIntroducer(r rune) bool {
	return strings.ContainsRune("@!+?*", r)
}

// bracketRune writes r as a one-character class: "[" + r + "]".
func bracketRune(b *strings.Builder, r rune) {
	b.WriteByte('[')
	b.WriteRune(r)
	b.WriteByte(']')
}

// strykerBuildCmd is the process-construction seam — see gremlinsBuildCmd.
var strykerBuildCmd = (*Stryker).buildCmd

// workDir is the directory stryker runs in — ProjectRoot, or the monorepo
// package under it.
func (s *Stryker) workDir() string {
	if s.Workdir == "" {
		return s.ProjectRoot
	}
	c, err := ContainStrykerWorkdir(s.ProjectRoot, s.Workdir)
	if err != nil {
		// RunRanges refuses an escaping workdir before any of this runs; a
		// stray caller still lands inside the project root, where nothing is.
		return filepath.Join(s.ProjectRoot, "_refused")
	}
	dir := c.String()
	return dir
}

// ContainStrykerWorkdir contains the Stryker leg's workdir under the project
// root. It is project.toml's mutation.stryker.workdir — a hand-editable path
// the report is cleared at, fetched to and read from — so one that escapes the
// root is refused with pathfence.ErrEscapes.
func ContainStrykerWorkdir(projectRoot, workdir string) (pathfence.Contained, error) {
	return pathfence.Contain(projectRoot, "project.toml mutation.stryker.workdir", workdir)
}

// reportPath is where stryker's json reporter writes, under the workdir.
func (s *Stryker) reportPath() string {
	return filepath.Join(s.workDir(), "reports", "mutation", "mutation.json")
}

// rePrefixFiles restores repo-relative paths in a report parsed from a
// workdir run, so tests.json speaks the same paths as changes.json — and so
// diff scoping matches the same paths in the per-file rows it scores from.
// Both surfaces must move together: a Surviving entry the scope matches whose
// row key it doesn't would score the mutant out while still reporting it.
func (s *Stryker) rePrefixFiles(r *Report) {
	if s.Workdir == "" {
		return
	}
	for i := range r.Surviving {
		r.Surviving[i].File = s.Workdir + "/" + r.Surviving[i].File
	}
	if len(r.Files) == 0 {
		return
	}
	files := make(map[string]FileStat, len(r.Files))
	for name, st := range r.Files {
		k := s.Workdir + "/" + name
		files[k] = files[k].plus(st)
	}
	r.Files = files
}

// buildCmd returns an exec.Cmd that respects s.Prefix.
// If Prefix is empty, runs args natively. Otherwise prepends Prefix
// (split on whitespace) to args.
func (s *Stryker) buildCmd(args []string) *exec.Cmd {
	if s.Prefix == "" {
		return exec.Command(args[0], args[1:]...)
	}
	prefix := strings.Fields(s.Prefix)
	full := append(prefix, args...)
	return exec.Command(full[0], full[1:]...)
}

// strykerReport mirrors the subset of the Stryker JSON schema we care about.
// Schema: github.com/stryker-mutator/mutation-testing-elements
// (mutation-testing-report-schema)
type strykerReport struct {
	SchemaVersion string                 `json:"schemaVersion"`
	Files         map[string]strykerFile `json:"files"`
}

type strykerFile struct {
	Language string          `json:"language"`
	Source   string          `json:"source"`
	Mutants  []strykerMutant `json:"mutants"`
}

type strykerMutant struct {
	ID           string          `json:"id"`
	MutatorName  string          `json:"mutatorName"`
	Replacement  string          `json:"replacement"`
	Status       string          `json:"status"`
	StatusReason string          `json:"statusReason,omitempty"`
	Location     strykerLocation `json:"location"`
	Description  string          `json:"description,omitempty"`
}

type strykerLocation struct {
	Start strykerPos `json:"start"`
	End   strykerPos `json:"end"`
}

type strykerPos struct {
	Line   int `json:"line"`
	Column int `json:"column"`
}

// ParseStrykerJSON converts a Stryker mutation.json payload into the
// normalised Report shape verify uses.
//
// Status mapping (Stryker → Report):
//
//	Killed                  → killed
//	Survived                → survived (recorded with snippet)
//	Timeout                 → timeout
//	RuntimeError, CompileError → errors
//	NoCoverage              → survived AND not-covered (no test ran the mutant;
//	                          the subset verify reports as uncoverable)
//	Pending, Ignored        → ignored (not counted)
//
// Score uses Stryker's convention: killed / (killed + survived + timeout)
// — the "mutation score" excluding errors and ignored mutants.
func ParseStrykerJSON(data []byte) (*Report, error) {
	var raw strykerReport
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("decode stryker report: %w", err)
	}
	return raw.report(), nil
}

// report applies ParseStrykerJSON's status mapping to a decoded report.
func (raw *strykerReport) report() *Report {
	r := &Report{Tool: "stryker"}
	for path, f := range raw.Files {
		for _, m := range f.Mutants {
			switch m.Status {
			case "Killed":
				r.Killed++
				r.addFile(path, FileStat{Killed: 1})
			case "Survived", "NoCoverage":
				// NoCoverage is a survivor — the mutant was not killed — but
				// one no test reached, which is a different fact from one
				// the tests ran and missed. Folding it into Survived alone
				// (as this did until 2026-09-19) printed mutants_not_covered
				// = 0 against reports carrying thousands of them, so the
				// "uncoverable by construction" line lied for every
				// stryker leg.
				notCovered := m.Status == "NoCoverage"
				r.Survived++
				if notCovered {
					r.NotCovered++
					r.addFile(path, FileStat{Survived: 1, NotCovered: 1})
				} else {
					r.addFile(path, FileStat{Survived: 1})
				}
				r.Surviving = append(r.Surviving, Mutant{
					File:       path,
					Line:       m.Location.Start.Line,
					Column:     m.Location.Start.Column,
					Op:         m.MutatorName,
					Snippet:    m.Replacement,
					NotCovered: notCovered,
				})
			case "Timeout":
				r.Timeout++
				r.addFile(path, FileStat{Timeout: 1})
			case "RuntimeError", "CompileError":
				r.Errors++
				r.addFile(path, FileStat{Errors: 1})
			case "Pending", "Ignored", "":
				// not counted
			default:
				// future statuses — count as errors so they're visible
				r.Errors++
				r.addFile(path, FileStat{Errors: 1})
			}
		}
	}
	r.Score = PooledScore(r.Killed, r.Survived, r.Timeout)
	return r
}
