package cmd

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/phase"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/state"
)

// pointStateAt points state at phase with status, the way a phase mid-verify
// leaves it, keeping the rest of state (the current milestone) as it was.
func pointStateAt(t *testing.T, root, id, status string) {
	t.Helper()
	sPath := filepath.Join(root, state.File)
	s, err := state.Load(sPath)
	if err != nil {
		t.Fatal(err)
	}
	s.CurrentPhase, s.CurrentPhaseStatus = id, status
	if err := s.Save(sPath); err != nil {
		t.Fatal(err)
	}
}

// writeVerdict writes a phase's verify.toml with verdict, finalized or not.
func writeVerdict(t *testing.T, root, id, verdict string, finalized bool) {
	t.Helper()
	body := "[verify]\n  phase = \"" + id + "\"\n  verdict = \"" + verdict + "\"\n"
	if finalized {
		body += "  finalized = true\n"
	}
	mustWrite(t, filepath.Join(root, "phases", id, "verify.toml"), body)
}

// recordInflightRun stores a detached run for id, as a dispatch would have.
func recordInflightRun(t *testing.T, root, id, runID string) {
	t.Helper()
	if err := localstore.RecordDetachedRun(root, filepath.Dir(root), localstore.DetachedRun{
		Phase: id, RunID: runID, Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/" + runID, DispatchedAt: time.Now().UTC(), State: "scheduled",
	}); err != nil {
		t.Fatal(err)
	}
}

// inflightGitRepo is the lifecycle fixture (milestone v1 = [p1,p2,p3]) as a
// committed git repo with an origin, so a refused insert or create has a HEAD,
// branches and a work tree it could have moved.
func inflightGitRepo(t *testing.T) string {
	t.Helper()
	dir := setupLifecycleFixture(t)
	origin := t.TempDir()
	mustGit(t, origin, "init", "-q", "--bare", "-b", "main")
	gitInit(t, dir, origin)
	mustGit(t, dir, "add", "-A")
	mustGit(t, dir, "commit", "-q", "-m", "init")
	return dir
}

// worldSnapshot is everything a refused insert or create must leave as it
// found it: HEAD, the branch list, the work tree's status, the milestone's
// roadmap, state, and the phases on disk with their contents.
func worldSnapshot(t *testing.T, dir string) string {
	t.Helper()
	root := filepath.Join(dir, ".dross")
	slugs, err := phase.List(root)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("HEAD " + mustGit(t, dir, "rev-parse", "HEAD") + " " + mustGit(t, dir, "symbolic-ref", "HEAD") + "\n")
	b.WriteString("branches\n" + mustGit(t, dir, "branch", "--list", "--all") + "\n")
	b.WriteString("status\n" + mustGit(t, dir, "status", "--porcelain", "--untracked-files=all") + "\n")
	b.WriteString("milestone\n" + mustRead(t, filepath.Join(root, "milestones", "v1.toml")) + "\n")
	b.WriteString("state\n" + mustRead(t, filepath.Join(root, state.File)) + "\n")
	b.WriteString("phases " + strings.Join(slugs, ",") + "\n")
	// In listing order: the snapshot is a map, and ranging it would make two
	// identical worlds compare unequal.
	hashes := snapshotPhases(t, root)
	for _, slug := range slugs {
		b.WriteString(slug + "=" + hashes[slug] + "\n")
	}
	return b.String()
}

// TestInsertAndCreateRefuseTheSeptember22Replay is the incident itself: the
// current phase has its tests.json on disk, untracked, and a verify.toml no
// one finalized. Nothing is running — and still neither command may start a
// phase, and each refusal leaves every observable thing exactly as it was.
func TestInsertAndCreateRefuseTheSeptember22Replay(t *testing.T) {
	dir := inflightGitRepo(t)
	root := filepath.Join(dir, ".dross")
	pointStateAt(t, root, "p2", "executed")
	mustWrite(t, filepath.Join(root, "phases", "p2", "tests.json"), "{}\n")
	writeVerdict(t, root, "p2", "pending", false)
	before := worldSnapshot(t, dir)

	insertErr := runCmd(t, Phase(), "insert", "New Phase", "--after", "p1")
	if insertErr == nil {
		t.Fatal("insert started a phase over an unfinalized verify")
	}
	for _, want := range []string{"p2", "`dross verify finalize p2`"} {
		if !strings.Contains(insertErr.Error(), want) {
			t.Errorf("the refusal does not name %q:\n%v", want, insertErr)
		}
	}
	if after := worldSnapshot(t, dir); after != before {
		t.Errorf("a refused insert changed the repo:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	for _, args := range [][]string{
		{"create", "New Phase"},
		{"create", "New Phase", "--adopt"},
		{"create", "New Phase", "--no-branch"},
	} {
		err := runCmd(t, Phase(), args...)
		if err == nil {
			t.Errorf("phase %v started a phase over an unfinalized verify", args)
			continue
		}
		if err.Error() != insertErr.Error() {
			t.Errorf("phase %v refused in different words from insert:\ncreate: %v\ninsert: %v", args, err, insertErr)
		}
		if after := worldSnapshot(t, dir); after != before {
			t.Errorf("a refused phase %v changed the repo:\nbefore:\n%s\nafter:\n%s", args, before, after)
		}
	}
}

// TestDetachedRunOnAnotherPhaseRefusesUntilCancelled: a recorded detached run
// refuses whichever phase it belongs to, names both ways out, and cancelling it
// is enough for the insert to go through.
func TestDetachedRunOnAnotherPhaseRefusesUntilCancelled(t *testing.T) {
	dir := setupLifecycleFixture(t)
	root := filepath.Join(dir, ".dross")
	pointStateAt(t, root, "p2", "executed")
	recordInflightRun(t, root, "p3", "r-20261212-010000")

	err := runCmd(t, Phase(), "insert", "New Phase", "--after", "p1")
	if err == nil {
		t.Fatal("insert started a phase while p3's detached run was recorded")
	}
	for _, want := range []string{"p3", "`dross verify results p3`", "`dross verify status --cancel p3`"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q:\n%v", want, err)
		}
	}
	if isDir(filepath.Join(root, "phases", "new-phase")) {
		t.Error("the refused insert left phases/new-phase behind")
	}

	orig := detachCancel
	t.Cleanup(func() { detachCancel = orig })
	detachCancel = func(remote.Target, string, string) error { return nil }
	captureStdout(t, func() {
		if err := runCmd(t, Verify(), "status", "--cancel", "p3"); err != nil {
			t.Fatalf("verify status --cancel p3: %v", err)
		}
	})
	captureStdout(t, func() {
		if err := runCmd(t, Phase(), "insert", "New Phase", "--after", "p1"); err != nil {
			t.Fatalf("insert after the cancel: %v", err)
		}
	})
	if !isDir(filepath.Join(root, "phases", "new-phase")) {
		t.Error("the insert after the cancel created no phase")
	}
}

// TestLiveMarkerRefusesUntilReleased: a foreground verify holding its marker
// refuses by phase, telling the user to wait or interrupt; once it lets go the
// same insert passes.
func TestLiveMarkerRefusesUntilReleased(t *testing.T) {
	dir := setupLifecycleFixture(t)
	release, err := gatestate.HoldVerify(dir, "p3")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	err = runCmd(t, Phase(), "insert", "New Phase", "--after", "p1")
	if err == nil {
		t.Fatal("insert started a phase while a verify held its marker")
	}
	for _, want := range []string{"p3", "wait or interrupt"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q:\n%v", want, err)
		}
	}

	release()
	captureStdout(t, func() {
		if err := runCmd(t, Phase(), "insert", "New Phase", "--after", "p1"); err != nil {
			t.Fatalf("insert after the marker was released: %v", err)
		}
	})
}

// failingAdapter is a leg whose tool errors out, so verify returns an error.
type failingAdapter struct{}

func (failingAdapter) Name() string                           { return "gremlins" }
func (failingAdapter) Supports(file string) bool              { return strings.HasSuffix(file, ".go") }
func (failingAdapter) Run([]string) (*mutation.Report, error) { return nil, errors.New("tool crashed") }

// TestVerifyReleasesMarkerOnReturn: whether `dross verify` succeeds or fails,
// nothing reads as running once it has returned.
func TestVerifyReleasesMarkerOnReturn(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		dir := lockVerifyRepo(t, "markok")
		useStubAdapter(t, &stubMutationAdapter{name: "gremlins", exts: []string{".go"},
			report: goReport(map[string]mutation.FileStat{"a.go": {Killed: 1}})})
		captureStdout(t, func() {
			if err := runCmd(t, Verify(), "markok"); err != nil {
				t.Fatalf("verify: %v", err)
			}
		})
		assertNoHolders(t, dir)
	})
	t.Run("busy refusal", func(t *testing.T) {
		dir := lockVerifyRepo(t, "markbusy")
		useStubAdapter(t, &busyAdapter{holder: remote.Holder{Project: "o", Phase: "q", RunID: "r-1", PID: 7}})
		var err error
		captureStdout(t, func() { err = runCmd(t, Verify(), "markbusy", "--no-wait") })
		if err == nil {
			t.Fatal("verify --no-wait against a held host returned no error")
		}
		assertNoHolders(t, dir)
	})
	t.Run("leg error", func(t *testing.T) {
		dir := lockVerifyRepo(t, "markfail")
		useStubAdapter(t, failingAdapter{})
		captureStdout(t, func() {
			// The verdict for a crashed leg is the run's business; this test
			// only needs the command to have returned.
			_ = runCmd(t, Verify(), "markfail")
		})
		assertNoHolders(t, dir)
	})
}

// assertNoHolders fails the test when any verify marker in dir is still held.
func assertNoHolders(t *testing.T, dir string) {
	t.Helper()
	held, err := gatestate.VerifyHolders(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 0 {
		t.Errorf("verify returned but %v still read as running", held)
	}
}

// probeAdapter records who holds a verify marker at the moment verify hands it
// the files — the instant a measurement begins.
type probeAdapter struct {
	dir  string
	held []string
	err  error
}

func (p *probeAdapter) Name() string              { return "gremlins" }
func (p *probeAdapter) Supports(file string) bool { return strings.HasSuffix(file, ".go") }
func (p *probeAdapter) Run([]string) (*mutation.Report, error) {
	p.held, p.err = gatestate.VerifyHolders(p.dir)
	return goReport(map[string]mutation.FileStat{"a.go": {Killed: 1}}), nil
}

// TestVerifyHoldsMarkerDuringRun: the marker is already held when an attached
// run calls its adapter and when a detached dispatch pushes the tree — the two
// moments a phase switch would corrupt.
func TestVerifyHoldsMarkerDuringRun(t *testing.T) {
	t.Run("attached", func(t *testing.T) {
		dir := lockVerifyRepo(t, "holdattached")
		probe := &probeAdapter{dir: dir}
		useStubAdapter(t, probe)
		captureStdout(t, func() {
			if err := runCmd(t, Verify(), "holdattached"); err != nil {
				t.Fatalf("verify: %v", err)
			}
		})
		if probe.err != nil {
			t.Fatal(probe.err)
		}
		if strings.Join(probe.held, ",") != "holdattached" {
			t.Errorf("holders while the adapter ran = %v, want [holdattached]", probe.held)
		}
	})
	t.Run("detached", func(t *testing.T) {
		dir := detachCmdRepo(t, "holddetached", mutationTuning{Target: detachTarget()})
		rec := &detachRecorder{}
		var held []string
		var probeErr error
		rec.onSync = func() { held, probeErr = gatestate.VerifyHolders(dir) }
		rec.install(t)
		captureStdout(t, func() {
			if err := runCmd(t, Verify(), "holddetached", "--detach"); err != nil {
				t.Fatalf("verify --detach: %v", err)
			}
		})
		if len(rec.syncs) != 1 {
			t.Fatalf("want one push, got %d", len(rec.syncs))
		}
		if probeErr != nil {
			t.Fatal(probeErr)
		}
		if strings.Join(held, ",") != "holddetached" {
			t.Errorf("holders while the tree was pushed = %v, want [holddetached]", held)
		}
		assertNoHolders(t, dir)
	})
}

// TestTwoRunsInFlightAreBothNamed: one refusal lists every run it found.
func TestTwoRunsInFlightAreBothNamed(t *testing.T) {
	dir := setupLifecycleFixture(t)
	root := filepath.Join(dir, ".dross")
	recordInflightRun(t, root, "p1", "r-20261212-020000")
	release, err := gatestate.HoldVerify(dir, "p3")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	err = runCmd(t, Phase(), "create", "New Phase")
	if err == nil {
		t.Fatal("create started a phase with two runs in flight")
	}
	for _, want := range []string{"p1: detached run r-20261212-020000", "p3: `dross verify` is running"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q:\n%v", want, err)
		}
	}
}

// TestUnfinalizedVerdictRefusesUntilFinalized: pass, partial and fail alike
// refuse while unrecorded; `dross verify finalize` is the whole way out.
func TestUnfinalizedVerdictRefusesUntilFinalized(t *testing.T) {
	for _, verdict := range []string{"pass", "partial", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			dir := setupLifecycleFixture(t)
			root := filepath.Join(dir, ".dross")
			pointStateAt(t, root, "p2", "executed")
			writeVerdict(t, root, "p2", verdict, false)

			err := runCmd(t, Phase(), "insert", "New Phase", "--after", "p1")
			if err == nil {
				t.Fatalf("insert started a phase over an unfinalized %s verdict", verdict)
			}
			if !strings.Contains(err.Error(), "`dross verify finalize p2`") {
				t.Errorf("the refusal does not name the finalize command:\n%v", err)
			}

			captureStdout(t, func() {
				if err := runCmd(t, Verify(), "finalize", "p2"); err != nil {
					t.Fatalf("verify finalize p2: %v", err)
				}
			})
			captureStdout(t, func() {
				if err := runCmd(t, Phase(), "insert", "New Phase", "--after", "p1"); err != nil {
					t.Fatalf("insert after finalizing: %v", err)
				}
			})
		})
	}
}

// TestOnlyTheCurrentPhasesVerdictCounts: an older phase's unfinalized verdict
// is not what a branch switch strands, but the current phase's is, even once
// that phase reads as complete.
func TestOnlyTheCurrentPhasesVerdictCounts(t *testing.T) {
	t.Run("not current", func(t *testing.T) {
		dir := setupLifecycleFixture(t)
		root := filepath.Join(dir, ".dross")
		pointStateAt(t, root, "p2", "executed")
		writeVerdict(t, root, "p3", "pending", false)
		captureStdout(t, func() {
			if err := runCmd(t, Phase(), "insert", "New Phase", "--after", "p1"); err != nil {
				t.Fatalf("insert refused over a phase that is not current: %v", err)
			}
		})
	})
	t.Run("current and complete", func(t *testing.T) {
		dir := setupLifecycleFixture(t)
		root := filepath.Join(dir, ".dross")
		pointStateAt(t, root, "p2", "complete")
		writeVerdict(t, root, "p2", "pass", false)
		err := runCmd(t, Phase(), "insert", "New Phase", "--after", "p1")
		if err == nil || !strings.Contains(err.Error(), "p2: verify.toml") {
			t.Fatalf("a complete current phase's unfinalized verdict did not refuse: %v", err)
		}
	})
	t.Run("current and finalized", func(t *testing.T) {
		dir := setupLifecycleFixture(t)
		root := filepath.Join(dir, ".dross")
		pointStateAt(t, root, "p2", "verified")
		writeVerdict(t, root, "p2", "pass", true)
		captureStdout(t, func() {
			if err := runCmd(t, Phase(), "insert", "New Phase", "--after", "p1"); err != nil {
				t.Fatalf("insert refused over a finalized verdict: %v", err)
			}
		})
	})
}

// TestUnreadableStoresRefuseNamingTheFile: a store the check cannot read is a
// refusal, never "nothing in flight".
func TestUnreadableStoresRefuseNamingTheFile(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir, root string)
		want  string
	}{
		{"garbled local.toml", func(t *testing.T, dir, root string) {
			mustWrite(t, filepath.Join(root, "local.toml"), "= not toml\n")
		}, "local.toml"},
		{"tracked local.toml", func(t *testing.T, dir, root string) {
			origin := t.TempDir()
			mustGit(t, origin, "init", "-q", "--bare", "-b", "main")
			gitInit(t, dir, origin)
			mustWrite(t, filepath.Join(root, "local.toml"), "")
			mustGit(t, dir, "add", "-A")
			mustGit(t, dir, "add", "-f", ".dross/local.toml")
			mustGit(t, dir, "commit", "-q", "-m", "init")
		}, ".dross/local.toml"},
		{"garbled verify.toml", func(t *testing.T, dir, root string) {
			pointStateAt(t, root, "p2", "executed")
			mustWrite(t, filepath.Join(root, "phases", "p2", "verify.toml"), "[verify\n")
		}, filepath.Join("p2", "verify.toml")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := setupLifecycleFixture(t)
			root := filepath.Join(dir, ".dross")
			tc.setup(t, dir, root)
			for _, args := range [][]string{{"insert", "New Phase", "--after", "p1"}, {"create", "New Phase"}} {
				err := runCmd(t, Phase(), args...)
				if err == nil {
					t.Fatalf("phase %v went ahead over an unreadable store", args)
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Errorf("phase %v refused without naming %s:\n%v", args, tc.want, err)
				}
				if isDir(filepath.Join(root, "phases", "new-phase")) {
					t.Fatalf("phase %v left phases/new-phase behind", args)
				}
			}
		})
	}
}

// TestUncreatableMarkerWarnsAndVerifyRuns: losing the marker costs only the
// insert/create protection; the measurement still happens.
func TestUncreatableMarkerWarnsAndVerifyRuns(t *testing.T) {
	dir := lockVerifyRepo(t, "nomarker")
	// A file where the marker directory goes makes HoldVerify fail.
	mustWrite(t, filepath.Join(dir, filepath.FromSlash(gatestate.Dir), gatestate.VerifyDir), "")
	stub := &stubMutationAdapter{name: "gremlins", exts: []string{".go"},
		report: goReport(map[string]mutation.FileStat{"a.go": {Killed: 1}})}
	useStubAdapter(t, stub)

	var runErr error
	stderr := captureStderr(t, func() {
		captureStdout(t, func() { runErr = runCmd(t, Verify(), "nomarker") })
	})
	if runErr != nil {
		t.Fatalf("verify without a marker: %v", runErr)
	}
	if !strings.Contains(stderr, "warning:") || !strings.Contains(stderr, "nomarker") {
		t.Errorf("no warning naming the phase on stderr: %q", stderr)
	}
	if len(stub.got) == 0 {
		t.Error("the adapter never ran: a missing marker stopped the verify")
	}
}

// TestNoForceOnInsertOrCreate pins the locked in_flight_override: there is no
// flag that skips the refusal.
func TestNoForceOnInsertOrCreate(t *testing.T) {
	setupLifecycleFixture(t)
	for _, args := range [][]string{
		{"insert", "New Phase", "--after", "p1", "--force"},
		{"create", "New Phase", "--force"},
	} {
		err := runCmd(t, Phase(), args...)
		if err == nil || !strings.Contains(err.Error(), "unknown flag: --force") {
			t.Errorf("phase %v: want an unknown-flag error, got %v", args, err)
		}
	}
}
