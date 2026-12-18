package cmd

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/Rivil/dross/internal/remote"
)

// remoteRecorder replaces the remote-spawn seam and records every argv and
// script it was handed, in order. Order is half of what these tests assert: a
// run that reached the host before the sync measured the previous run's code.
type remoteRecorder struct {
	mu      sync.Mutex
	argvs   [][]string
	scripts []string
	err     error
}

func (r *remoteRecorder) spawn(argv []string, stdin string, _, _ io.Writer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.argvs = append(r.argvs, append([]string(nil), argv...))
	r.scripts = append(r.scripts, stdin)
	return r.err
}

func (r *remoteRecorder) bins() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.argvs))
	for _, a := range r.argvs {
		if len(a) > 0 {
			out = append(out, a[0])
		}
	}
	return out
}

func installRemoteRecorder(t *testing.T, err error) *remoteRecorder {
	t.Helper()
	rec := &remoteRecorder{err: err}
	orig := spawnRemote
	t.Cleanup(func() { spawnRemote = orig })
	spawnRemote = rec.spawn
	return rec
}

// grantedTestFixture is a consented repo with a remote granted, which is the
// state every test here is about.
//
// The probe seam is stubbed REACHABLE by default. The run now preflights the
// host before pushing anything, so a fixture that left the seam live would send
// a real ssh at a host named "helicon" and fall back to local — turning every
// test here into a local run. A test that wants an unreachable host replaces
// the seam after calling this.
func grantedTestFixture(t *testing.T, testCmd string) string {
	t.Helper()
	testFixture(t, testCmd)
	trustFixture(t)
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8}, nil
	})
	root, err := FindRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := runCmd(t, Remote(), "grant", "helicon", "/srv/dross"); err != nil {
		t.Fatalf("dross remote grant: %v", err)
	}
	return root
}

// TestGrantedHostRunsRemotely is c-2: with a grant, the suite runs there and
// nothing spawns here.
//
// The local spawn count is the criterion, stated directly. "It also ran
// remotely" would be satisfied by a run that did both, and doing both is not
// offload.
func TestGrantedHostRunsRemotely(t *testing.T) {
	grantedTestFixture(t, "go test -count=1 ./...")
	local := installSpawnRecorder(t, nil)
	rem := installRemoteRecorder(t, nil)

	if err := runCmd(t, Test()); err != nil {
		t.Fatalf("dross test: %v", err)
	}
	if n := local.count(); n != 0 {
		t.Errorf("%d test process(es) spawned locally — with a grant the laptop must stay free", n)
	}
	bins := rem.bins()
	if len(bins) == 0 {
		t.Fatal("nothing was spawned remotely either — the run vanished")
	}
	if bins[len(bins)-1] != "ssh" {
		t.Errorf("the suite was not run over ssh: %v", bins)
	}
}

// TestLocalFlagForcesLocalRun: the escape hatch. A remote that is down or a
// tree mid-edit must always be answerable with "run it here".
func TestLocalFlagForcesLocalRun(t *testing.T) {
	grantedTestFixture(t, "go test -count=1 ./...")
	local := installSpawnRecorder(t, nil)
	rem := installRemoteRecorder(t, nil)

	if err := runCmd(t, Test(), "--local"); err != nil {
		t.Fatalf("dross test --local: %v", err)
	}
	if local.count() != 1 {
		t.Errorf("--local spawned %d local command(s), want 1", local.count())
	}
	if bins := rem.bins(); len(bins) != 0 {
		t.Errorf("--local still opened a connection: %v", bins)
	}
}

// TestRemoteRunSyncsBeforeExecuting: running before the sync measures whatever
// the remote tree happened to hold, which is the previous run's code — a green
// that says nothing about the change in hand.
func TestRemoteRunSyncsBeforeExecuting(t *testing.T) {
	grantedTestFixture(t, "go test -count=1 ./...")
	installSpawnRecorder(t, nil)
	rem := installRemoteRecorder(t, nil)

	if err := runCmd(t, Test()); err != nil {
		t.Fatalf("dross test: %v", err)
	}
	bins := rem.bins()
	if len(bins) < 2 {
		t.Fatalf("expected a sync and a run, got %v", bins)
	}
	if bins[0] != "rsync" {
		t.Errorf("the first remote step was %q, want rsync — the tree must be pushed before the suite runs", bins[0])
	}
	if bins[1] != "ssh" {
		t.Errorf("the second remote step was %q, want ssh", bins[1])
	}
}

// TestSelectorReachesTheRemoteUnchanged is c-3's other half: the same selector
// must mean the same thing on both transports, or a targeted re-run measures
// different code depending on where it ran.
func TestSelectorReachesTheRemoteUnchanged(t *testing.T) {
	grantedTestFixture(t, "go test -count=1")
	installSpawnRecorder(t, nil)
	rem := installRemoteRecorder(t, nil)

	if err := runCmd(t, Test(), "./internal/cmd/..."); err != nil {
		t.Fatalf("dross test: %v", err)
	}

	rem.mu.Lock()
	defer rem.mu.Unlock()
	var script string
	for i, a := range rem.argvs {
		if len(a) > 0 && a[0] == "ssh" {
			script = rem.scripts[i]
		}
	}
	if script == "" {
		t.Fatal("no ssh script was sent")
	}
	if !strings.Contains(script, "./internal/cmd/...") {
		t.Errorf("the selector did not reach the remote script:\n%s", script)
	}
	if !strings.Contains(script, "go test -count=1") {
		t.Errorf("the consented command did not reach the remote script:\n%s", script)
	}
	// The script must cd into the granted workdir; without it the suite runs in
	// whatever directory the login shell starts in.
	if !strings.Contains(script, "/srv/dross") {
		t.Errorf("the script does not cd into the granted workdir:\n%s", script)
	}
}

// TestUnsafeTargetIsRefusedBeforeSpawn: the argv builders return an error
// INSTEAD of an argv for a target that would not be safe to hand to a shell, so
// an unsafe host cannot reach one.
//
// The grant verb validates too, so this fixture writes the store directly —
// which is also the real path such a value would arrive by, since local.toml is
// hand-editable.
func TestUnsafeTargetIsRefusedBeforeSpawn(t *testing.T) {
	testFixture(t, "go test -count=1")
	trustFixture(t)
	root, err := FindRoot()
	if err != nil {
		t.Fatal(err)
	}
	writeLocalStore(t, root, "remote_host = \"-oProxyCommand=touch /tmp/pwned\"\nremote_workdir = \"/srv/dross\"\n")

	local := installSpawnRecorder(t, nil)
	rem := installRemoteRecorder(t, nil)

	if err := runCmd(t, Test()); err == nil {
		t.Fatal("an unsafe host was accepted")
	}
	if rem.bins() != nil && len(rem.bins()) != 0 {
		t.Errorf("an unsafe host reached a spawn: %v", rem.bins())
	}
	if local.count() != 0 {
		t.Errorf("the refusal fell back to a local run — a refused remote is not a reason to run somewhere else")
	}
}

// TestNoGrantRunsLocally: the ordinary case. Most repos have no remote, and
// that is not a failure.
func TestNoGrantRunsLocally(t *testing.T) {
	testFixture(t, "go test -count=1")
	trustFixture(t)
	local := installSpawnRecorder(t, nil)
	rem := installRemoteRecorder(t, nil)

	if err := runCmd(t, Test()); err != nil {
		t.Fatalf("dross test with no grant: %v", err)
	}
	if local.count() != 1 {
		t.Errorf("spawned %d local command(s), want 1", local.count())
	}
	if len(rem.bins()) != 0 {
		t.Errorf("a repo with no grant opened a connection: %v", rem.bins())
	}
}

// TestRunRemoteCommandPipesTheScript exercises the real spawn function rather
// than the seam every other test here replaces.
//
// Without it the `stdin != ""` guard is never executed by anything: negating it
// would stop piping the script to ssh — the script being the ONLY thing that
// distinguishes one remote invocation from another, since the argv is the same
// four elements every time — and every test above would still pass, because
// they all record the argv instead of running it.
//
// `sh -c cat` stands in for ssh: same shape (a command that reads its work from
// stdin), no network.
func TestRunRemoteCommandPipesTheScript(t *testing.T) {
	var out strings.Builder
	if err := runRemoteCommand([]string{"sh", "-c", "cat"}, "the script\n", &out, &out); err != nil {
		t.Fatalf("runRemoteCommand: %v", err)
	}
	if got := out.String(); !strings.Contains(got, "the script") {
		t.Errorf("the script was not piped to the command's stdin, got %q", got)
	}
}

// TestRunRemoteCommandWithoutScriptReadsNoStdin is the other side of the same
// guard: the sync leg passes no script and must not be left waiting on a
// stdin nobody closes.
func TestRunRemoteCommandWithoutScriptReadsNoStdin(t *testing.T) {
	var out strings.Builder
	if err := runRemoteCommand([]string{"sh", "-c", "cat; echo done"}, "", &out, &out); err != nil {
		t.Fatalf("runRemoteCommand: %v", err)
	}
	if got := out.String(); !strings.Contains(got, "done") {
		t.Errorf("a command with no script did not complete, got %q", got)
	}
}

// TestInFlightRunWarningNamesTheRunOnThisHost: a sync that lands on the host
// and workdir of a recorded, uncollected run says so — once, naming the run —
// and stays silent for a run elsewhere or one already finished. The sync
// itself is safe (remote.SyncArgs protects the runs directory); the warning
// is about the suite competing with the leg for cores, so it must not become
// a refusal and must not fire when no contest exists.
func TestInFlightRunWarningNamesTheRunOnThisHost(t *testing.T) {
	here := remote.Target{Host: "helicon", Workdir: "/srv/dross"}
	runs := []detachedRun{
		{Phase: "elsewhere", RunID: "r-1", Host: "other", Workdir: "/srv/dross", State: "running"},
		{Phase: "done", RunID: "r-2", Host: "helicon", Workdir: "/srv/dross", State: "finished"},
		{Phase: "other-tree", RunID: "r-3", Host: "helicon", Workdir: "/srv/else", State: "running"},
	}
	asked := []string{}
	alive := func(r detachedRun) (remote.RunStatus, error) {
		asked = append(asked, r.RunID)
		return remote.RunStatus{DirExists: true, State: "running", Liveness: remote.LivenessAlive}, nil
	}
	if w := inFlightRunWarning(runs, here, defaultTestWait, alive); w != "" {
		t.Errorf("warned with nothing in flight on this host+workdir: %q", w)
	}

	runs = append(runs, detachedRun{Phase: "lossless", RunID: "r-4", Host: "helicon", Workdir: "/srv/dross", State: "running"})
	w := inFlightRunWarning(runs, here, defaultTestWait, alive)
	if len(asked) != 1 || asked[0] != "r-4" {
		t.Errorf("asked the host about %v, want only the run that may be in the way", asked)
	}
	for _, want := range []string{"warning:", "r-4", "lossless", "running", "helicon", "leaves it alone"} {
		if !strings.Contains(w, want) {
			t.Errorf("warning %q does not say %q", w, want)
		}
	}
	if strings.Contains(w, "r-1") || strings.Contains(w, "r-2") || strings.Contains(w, "r-3") {
		t.Errorf("warning names a run that is not on this host+workdir: %q", w)
	}
}

// TestInFlightRunWarningGoesByTheHost: a record says running until its run is
// collected, however long ago that run ended.
func TestInFlightRunWarningGoesByTheHost(t *testing.T) {
	here := remote.Target{Host: "helicon", Workdir: "/srv/dross"}
	rec := func(id, state string) detachedRun {
		return detachedRun{Phase: "p", RunID: id, RunDir: ".dross-runs/" + id, Host: here.Host, Workdir: here.Workdir, State: state}
	}
	there := func(st remote.RunStatus) remote.RunStatus { st.DirExists = true; return st }
	for _, tc := range []struct {
		name     string
		recorded string
		st       remote.RunStatus
		err      error
		want     string // how the sentence about the run goes on; "" for no warning
	}{
		{"running", "running", there(remote.RunStatus{State: "running", Liveness: remote.LivenessAlive}), nil, "is running on helicon —"},
		{"started since it was recorded", "scheduled", there(remote.RunStatus{State: "running", Liveness: remote.LivenessAlive}), nil, "is running on helicon —"},
		{"waiting for its turn", "running", there(remote.RunStatus{State: "scheduled", Liveness: remote.LivenessAlive}), nil, "is scheduled on helicon —"},
		{"finished", "running", there(remote.RunStatus{State: "finished", HasExit: true}), nil, ""},
		{"failed", "running", there(remote.RunStatus{State: "finished", HasExit: true, ExitCode: 12, HasPackages: true}), nil, ""},
		{"dead", "running", there(remote.RunStatus{State: "running", Liveness: remote.LivenessDead}), nil, ""},
		{"rebooted", "scheduled", there(remote.RunStatus{State: "scheduled", Liveness: remote.LivenessRebooted}), nil, ""},
		{"gone from the host", "running", remote.RunStatus{}, nil, ""},
		{"dead, its tool still going", "running", there(remote.RunStatus{State: "running", Liveness: remote.LivenessDead, GroupLeft: true}), nil,
			"is dead on helicon, but left a process running there —"},
		{"the host cannot tell", "running", there(remote.RunStatus{State: "running"}), nil,
			"was last recorded as running on helicon, which can't confirm that it still is —"},
		{"no state recorded, and the host cannot be asked", "", remote.RunStatus{}, errUnreachable,
			"was last recorded as running on helicon, which could not be asked about it —"},
		{"the host cannot be asked", "scheduled", remote.RunStatus{}, errUnreachable,
			"was last recorded as scheduled on helicon, which could not be asked about it —"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A second run, alive behind the one in question: no answer about the
			// first may end the search.
			runs := []detachedRun{rec("r-1", tc.recorded), rec("r-2", "running")}
			w := inFlightRunWarning(runs, here, defaultTestWait, func(r detachedRun) (remote.RunStatus, error) {
				if r.RunID == "r-2" {
					return there(remote.RunStatus{State: "running", Liveness: remote.LivenessAlive}), nil
				}
				return tc.st, tc.err
			})
			want := "detached run r-1 (p) " + tc.want
			if tc.want == "" {
				want = "detached run r-2 (p) is running on helicon"
			}
			if !strings.Contains(w, want) {
				t.Errorf("warning = %q, want it to say %q", w, want)
			}
		})
	}
}

// TestOrdinaryCheckoutSpawnsOneRsyncToTheSharedWorkdir: a checkout with a real
// .git directory is pushed by one rsync, to the granted workdir itself, and
// then the suite runs.
func TestOrdinaryCheckoutSpawnsOneRsyncToTheSharedWorkdir(t *testing.T) {
	root := grantedTestFixture(t, "go test -count=1 ./...")
	gitInit(t, filepath.Dir(root), "")
	installSpawnRecorder(t, nil)
	rem := installRemoteRecorder(t, nil)

	if err := runCmd(t, Test()); err != nil {
		t.Fatalf("dross test: %v", err)
	}
	if bins := rem.bins(); !reflect.DeepEqual(bins, []string{"rsync", "ssh"}) {
		t.Fatalf("spawned %v, want one rsync and the suite", bins)
	}
	push := rem.argvs[0]
	if dst := push[len(push)-1]; dst != "helicon:/srv/dross" {
		t.Errorf("the tree was pushed to %q, want the shared workdir", dst)
	}
}

// linkedWorktreeFixture is grantedTestFixture whose directory is a linked
// worktree: its .git is a file pointing into another repository.
func linkedWorktreeFixture(t *testing.T) string {
	t.Helper()
	dir := filepath.Dir(grantedTestFixture(t, "go test -count=1 ./..."))
	main, wt := t.TempDir(), filepath.Join(t.TempDir(), "wt")
	gitInit(t, main, "")
	mustGit(t, main, "commit", "-q", "--allow-empty", "-m", "init")
	mustGit(t, main, "worktree", "add", "-q", "-b", "feat", wt)
	mustWrite(t, filepath.Join(dir, ".git"), mustRead(t, filepath.Join(wt, ".git")))
	if got := mustGit(t, dir, "rev-parse", "--abbrev-ref", "HEAD"); got != "feat" {
		t.Fatalf("the fixture is on %q, want the worktree's branch", got)
	}
	return dir
}

// TestFailedSyncStepStopsBeforeTheSuite: whichever step of a worktree's push
// fails, no later step and no suite line is spawned. A suite run after a
// half-finished push would measure a tree nobody has.
func TestFailedSyncStepStopsBeforeTheSuite(t *testing.T) {
	const steps = 3
	for failAt := 1; failAt <= steps+1; failAt++ {
		linkedWorktreeFixture(t)
		installSpawnRecorder(t, nil)
		rem := installRemoteRecorder(t, nil)
		spawnRemote = func(argv []string, stdin string, out, errw io.Writer) error {
			if err := rem.spawn(argv, stdin, out, errw); err != nil {
				return err
			}
			if len(rem.bins()) == failAt {
				return &remote.ExitError{Bin: argv[0], Host: "helicon", Code: 12}
			}
			return nil
		}

		err := runCmd(t, Test())
		bins := rem.bins()
		if len(bins) != failAt {
			t.Errorf("step %d failed and %d commands were spawned: %v", failAt, len(bins), bins)
		}
		if err == nil {
			t.Errorf("step %d failed and dross test reported success", failAt)
		}
		// The last round is the control: with every rsync through, the next
		// spawn is the suite, so the rounds before it really stopped early.
		for i, b := range bins {
			want := "rsync"
			if i == steps {
				want = "ssh"
			}
			if b != want {
				t.Errorf("spawn %d with step %d failing is %s, want %s", i+1, failAt, b, want)
			}
		}
	}
}

// TestSyncTreeToHandsItsFiltersToTheTreePush: the red-proof's excludes sit
// ahead of the source in the step that sends the tree, and the staging files
// are gone once the push returns.
func TestSyncTreeToHandsItsFiltersToTheTreePush(t *testing.T) {
	dir := linkedWorktreeFixture(t)
	rem := installRemoteRecorder(t, nil)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	err := syncTreeTo(openTestRun(dir), remote.Target{Host: "helicon", Workdir: "/srv/dross"}, dir,
		redProofSyncFilters([]string{"node_modules"})...)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, argv := range rem.argvs {
		if argv[len(argv)-2] != dir+"/" {
			continue
		}
		for _, a := range argv[:len(argv)-2] {
			found = found || a == "--exclude=/node_modules"
		}
	}
	if !found {
		t.Errorf("no step sends the tree with the filter ahead of its source: %v", rem.argvs)
	}
	left, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("the push left %v behind", left)
	}
}

// TestSyncTreeToReportsAStagedGitItCouldNotRemove: the staging directory holds
// a copy of the repository's config, so one left behind is named to the user.
// The push itself went through, and is not failed for it.
func TestSyncTreeToReportsAStagedGitItCouldNotRemove(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes files from a read-only directory")
	}
	dir := linkedWorktreeFixture(t)
	installRemoteRecorder(t, nil)
	prev := suiteWarn
	t.Cleanup(func() { suiteWarn = prev })
	var warned []string
	suiteWarn = func(msg string) { warned = append(warned, msg) }
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Cleanup(func() {
		if err := os.Chmod(tmp, 0o700); err != nil {
			t.Error(err)
		}
	})
	spawnRemote = func([]string, string, io.Writer, io.Writer) error { return os.Chmod(tmp, 0o500) }

	if err := syncTreeTo(openTestRun(dir), remote.Target{Host: "helicon", Workdir: "/srv/dross"}, dir); err != nil {
		t.Fatalf("a push whose steps all passed failed: %v", err)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], filepath.Join(tmp, "dross-gitsync-")) || !strings.Contains(warned[0], "credentials") {
		t.Errorf("warnings = %q, want one naming the directory left behind and why it matters", warned)
	}
}
