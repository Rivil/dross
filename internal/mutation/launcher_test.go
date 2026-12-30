package mutation

import (
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/remote"
)

// --- fixtures ---

func helicon(workdir string) *remote.Target {
	return &remote.Target{Host: "helicon", Workdir: workdir, Lock: testLock()}
}

// testLock is the holder every test target carries: a remote run without one
// is refused at construction (no-bypass), so the fixtures name themselves.
func testLock() remote.LockSpec {
	return remote.LockSpec{Holder: remote.Holder{Project: "dross", Phase: "p", RunID: "r-1"}, Wait: remote.Forever}
}

// recordRemote swaps the launcher's single process seam for one that records
// every argv, in order, and runs nothing.
//
// One seam for the push, the rm, the tool run and the fetch alike is what makes
// the ORDER assertable — and the order is most of what this launcher exists to
// hold. onCmd runs after the argv is recorded, so a fake fetch can materialize
// the file a real rsync would have delivered.
func recordRemote(t *testing.T, onCmd func(argv []string)) *[][]string {
	t.Helper()
	var rec [][]string
	orig := launcherCommand
	launcherCommand = func(argv []string, stdin string) *exec.Cmd {
		// The piped script is recorded as a trailing element, so one [][]string
		// still holds everything that crossed to the remote — argv AND stdin.
		// Nothing reaches the host through a channel the recorder cannot see.
		cp := append(append([]string(nil), argv...), stdin)
		rec = append(rec, cp)
		if onCmd != nil {
			onCmd(cp)
		}
		return exec.Command("true")
	}
	t.Cleanup(func() { launcherCommand = orig })
	return &rec
}

// failLocalSpawns makes every LOCAL adapter seam fail the test.
//
// This is c-1's "the local machine spawns no compile or test process" as an
// assertion rather than a claim: a remote run that quietly fell back to the
// local toolchain would produce a perfectly good-looking report measured on the
// wrong machine, and nothing else in the run would say so.
func failLocalSpawns(t *testing.T) {
	t.Helper()
	og, os_, on := gremlinsBuildCmd, strykerBuildCmd, strykerNetBuildCmd
	gremlinsBuildCmd = func(_ *Gremlins, a []string) *exec.Cmd {
		t.Fatalf("a remote run spawned the LOCAL gremlins: %v", a)
		return nil
	}
	strykerBuildCmd = func(_ *Stryker, a []string) *exec.Cmd {
		t.Fatalf("a remote run spawned the LOCAL stryker: %v", a)
		return nil
	}
	strykerNetBuildCmd = func(_ *StrykerNet, a []string) *exec.Cmd {
		t.Fatalf("a remote run spawned the LOCAL stryker.net: %v", a)
		return nil
	}
	t.Cleanup(func() { gremlinsBuildCmd, strykerBuildCmd, strykerNetBuildCmd = og, os_, on })
}

// isFetch distinguishes the per-report pull from the one-shot push: FetchArgs
// emits `rsync -a <host>:<path> <local>`, SyncArgs emits `rsync -az …`.
func isFetch(argv []string) bool {
	return argv[0] == "rsync" && argv[1] == "-a"
}

func isPush(argv []string) bool { return argv[0] == "rsync" && argv[1] == "-az" }

// remoteScript returns the script piped to an ssh command's stdin, or "".
// It is the recorder's trailing element — see recordRemote.
func remoteScript(argv []string) string {
	if argv[0] != "ssh" || len(argv) < 3 {
		return ""
	}
	return argv[len(argv)-1]
}

// legDir is the tree a leg of adapter runs in on a helicon target granted
// workdir, spelled out rather than asked of the code under test.
func legDir(workdir, adapter string) string {
	return path.Dir(workdir) + "/.dross-cache/" + path.Base(workdir) + ".runs/r-1-" + adapter + "/tree"
}

// treeStep names the script that makes, keeps or removes a leg's tree, or is ""
// for any other command.
func treeStep(argv []string) string {
	switch script := remoteScript(argv); {
	case strings.Contains(script, "printf 'prepare: "):
		return "prepare"
	case strings.Contains(script, "printf 'seed: "):
		return "seed"
	case strings.Contains(script, "\n__dross_remove '"):
		return "drop"
	}
	return ""
}

// legScripts are the remote scripts that run inside the leg's tree: every one
// but those that make, keep or remove it.
func legScripts(rec [][]string) []string {
	var out []string
	for _, argv := range rec {
		if s := remoteScript(argv); s != "" && treeStep(argv) == "" {
			out = append(out, s)
		}
	}
	return out
}

// kinds renders a recorded sequence as short tags, so an order mismatch reports
// what actually happened rather than four screens of argv.
func kinds(rec [][]string) []string {
	out := make([]string, 0, len(rec))
	for _, argv := range rec {
		switch {
		case treeStep(argv) != "":
			out = append(out, treeStep(argv))
		case isPush(argv):
			out = append(out, "push")
		case isFetch(argv):
			out = append(out, "fetch")
		case strings.Contains(remoteScript(argv), "'rm' '-rf'"):
			out = append(out, "rm")
		case argv[0] == "ssh":
			out = append(out, "run")
		case argv[0] == "hold" || argv[0] == "release" || argv[0] == "space":
			out = append(out, argv[0])
		default:
			out = append(out, "?"+argv[0])
		}
	}
	return out
}

const strykerPayload = `{"schemaVersion":"1.0","files":{"src/a.ts":{"language":"typescript","source":"x",
"mutants":[{"id":"1","mutatorName":"BooleanLiteral","replacement":"false","status":"Killed",
"location":{"start":{"line":1,"column":1},"end":{"line":1,"column":2}}}]}}}`

// --- c-1 / c-6: the gremlins leg, end to end ---

// TestGremlinsRemoteRunOrderAndArgv is the phase's central claim executed on one
// adapter: with a remote configured the local machine spawns nothing but ssh and
// rsync, the tree is pushed once before anything else, and each package is
// rm'd-run-fetched in that order.
//
// The merged report is compared against the LOCAL expectation from
// TestGremlinsRunRePrefixesPackagePaths — same per-file keys, same score. A
// remote run that produced a differently-shaped report would be a second code
// path for verify's diff scoping to disagree with.
func TestGremlinsRemoteRunOrderAndArgv(t *testing.T) {
	payload, err := os.ReadFile(filepath.Join("testdata", "gremlins_pkg_report.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	root := t.TempDir()
	failLocalSpawns(t)
	rec := recordRemote(t, func(argv []string) {
		if isFetch(argv) {
			if werr := os.WriteFile(argv[3], payload, 0o644); werr != nil {
				t.Fatalf("fake fetch write: %v", werr)
			}
		}
	})

	// The host lock rides the same recorder as pseudo-argv ("hold" /
	// "release"), so its place in the order is an assertion like every other.
	recordHold(t, rec, nil)
	g := &Gremlins{ProjectRoot: root, Remote: helicon("/srv/dross")}
	report, err := g.Run([]string{"internal/argfence/argfence.go"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	for _, argv := range *rec {
		if argv[0] != "ssh" && argv[0] != "rsync" && argv[0] != "hold" && argv[0] != "release" {
			t.Fatalf("a remote run spawned %q locally — c-1 requires argv[0] in {ssh, rsync}: %v", argv[0], argv)
		}
	}
	if got, want := kinds(*rec), []string{"hold", "prepare", "push", "seed", "rm", "run", "fetch", "drop", "release"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("recorded order = %v, want %v\nfull:\n%v", got, want, *rec)
	}

	// The rsync source is the adapter's ProjectRoot as a VALUE, not merely
	// something with a trailing slash: a push from any other local directory
	// would measure a tree the user is not looking at.
	// Counted back from the end, past the (empty) stdin script the recorder
	// appends: rsync's source and destination are always its last two real
	// arguments, whereas their offset from the front moves whenever a flag is
	// added or removed — which is exactly what dropping --exclude=.git did.
	//
	// The destination is the leg's own tree. The granted workdir is whoever's
	// synced into it last.
	tree := legDir("/srv/dross", "gremlins")
	push := (*rec)[2] // after the hold and the prepare
	src, dst := push[len(push)-3], push[len(push)-2]
	if src != root+"/" {
		t.Errorf("rsync source = %q, want %q (the adapter's ProjectRoot)", src, root+"/")
	}
	if dst != "helicon:"+tree {
		t.Errorf("rsync destination = %q, want helicon:%s", dst, tree)
	}

	// The tool argv reached the remote as the ssh payload, not as a local argv[0].
	if script := withoutRegistration(t, *g.Remote, remoteScript((*rec)[5])); !strings.Contains(script, "'gremlins' 'unleash'") ||
		!strings.HasPrefix(script, "cd '"+tree+"' && ") {
		t.Errorf("the gremlins invocation did not reach the remote as a cd'd script: %q", script)
	}
	if fetch := (*rec)[6]; !strings.HasPrefix(fetch[2], "helicon:"+tree+"/reports/gremlins/") {
		t.Errorf("the report is fetched from %q, not from the leg's tree", fetch[2])
	}

	// The report resolves at the path THIS adapter reads it from.
	reportAbs := GremlinsReportPath(root, "./internal/argfence")
	if _, serr := os.Stat(reportAbs); serr != nil {
		t.Fatalf("the fetched report is not at GremlinsReportPath: %v", serr)
	}
	want := map[string]FileStat{
		"internal/argfence/policy.go":   {Survived: 1, NotCovered: 1},
		"internal/argfence/argfence.go": {Killed: 2},
	}
	if !reflect.DeepEqual(report.Files, want) {
		t.Errorf("remote merge differs from the local expectation:\n got %+v\nwant %+v", report.Files, want)
	}
}

// TestGremlinsRemotePushesOnceAndFetchesPerPackage pins the two ordering
// properties a single-package run cannot see.
//
// The push is one-shot: a second rsync inside the loop would overwrite the
// reports already fetched for earlier packages. And each package's fetch is
// issued before the NEXT package runs, per the locked report_fetch decision —
// a batched end-of-run fetch would make "no report" stop meaning "nothing was
// learned about this package".
func TestGremlinsRemotePushesOnceAndFetchesPerPackage(t *testing.T) {
	root := t.TempDir()
	failLocalSpawns(t)
	rec := recordRemote(t, func(argv []string) {
		if isFetch(argv) {
			if werr := os.WriteFile(argv[3], []byte(fixtureGremlinsBareBasename), 0o644); werr != nil {
				t.Fatalf("fake fetch write: %v", werr)
			}
		}
	})

	recordHold(t, rec, nil)
	g := &Gremlins{ProjectRoot: root, Remote: helicon("/srv/dross")}
	if _, err := g.Run([]string{"a/x.go", "b/x.go"}); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// One hold before the push, one release after the last fetch: the lock
	// spans every package (locked lock_granularity).
	want := []string{"hold", "prepare", "push", "seed", "rm", "run", "fetch", "rm", "run", "fetch", "drop", "release"}
	if got := kinds(*rec); !reflect.DeepEqual(got, want) {
		t.Fatalf("recorded order = %v, want %v", got, want)
	}
	pushes := 0
	for _, argv := range *rec {
		if isPush(argv) {
			pushes++
		}
	}
	if pushes != 1 {
		t.Errorf("the tree was pushed %d times, want exactly 1", pushes)
	}
}

// --- c-1 / c-6: the other two adapters ---

// TestStrykerRemoteRunCdsIntoTheJoinedWorkdir is the monorepo case, and it is
// the one a local-run mental model gets wrong: cmd.Dir on the LOCAL ssh process
// says nothing about the remote cwd. If Workdir does not reach the remote as
// part of the command, stryker runs at the remote repo root and measures the
// wrong package — with no error anywhere.
func TestStrykerRemoteRunCdsIntoTheJoinedWorkdir(t *testing.T) {
	root := t.TempDir()
	failLocalSpawns(t)
	rec := recordRemote(t, func(argv []string) {
		if isFetch(argv) {
			if werr := os.WriteFile(argv[3], []byte(strykerPayload), 0o644); werr != nil {
				t.Fatalf("fake fetch write: %v", werr)
			}
		}
	})

	s := &Stryker{ProjectRoot: root, Workdir: "web", PackageManager: "pnpm", Remote: helicon("/srv/dross")}
	report, err := s.Run([]string{"web/src/a.ts"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	// The middle "run" is the dependency restore, which a remote Node run needs
	// before stryker can resolve anything — see restore_test.go.
	if got, want := kinds(*rec), []string{"prepare", "push", "seed", "rm", "run", "run", "fetch", "drop"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("recorded order = %v, want %v\nfull:\n%v", got, want, *rec)
	}
	for _, i := range []int{3, 4, 5} {
		if script := withoutRegistration(t, *s.Remote, remoteScript((*rec)[i])); !strings.HasPrefix(script, "cd '"+legDir("/srv/dross", "stryker")+"/web' && ") {
			t.Errorf("command %d does not cd into the joined workdir: %q", i, script)
		}
	}
	if script := remoteScript((*rec)[3]); !strings.Contains(script, "'rm' '-rf' 'reports/mutation/mutation.json'") {
		t.Errorf("the rm does not clear stryker's remote report: %q", script)
	}
	// The fetch lands at the path Run reads from — reportPath(), which carries
	// the workdir. A fetch that only got the gremlins path shape right would
	// leave this adapter reading nothing.
	if _, serr := os.Stat(filepath.Join(root, "web", "reports", "mutation", "mutation.json")); serr != nil {
		t.Fatalf("the fetched report is not at reportPath(): %v", serr)
	}
	if report.Killed != 1 {
		t.Errorf("the fetched report did not parse: %+v", report)
	}
}

// TestStrykerNetRemoteRunClearsTheWholeOutputTree covers the adapter whose
// staleness mode is the nastiest.
//
// findReport WALKS the output dir and returns the most recently modified
// mutation-report.json. So a run that produces nothing does not fail — it scores
// the previous run's report, which for a leg that never ran reads as clean. The
// rm is what makes the run error instead.
func TestStrykerNetRemoteRunClearsTheWholeOutputTree(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, "StrykerOutput", "reports", "mutation-report.json")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte(strykerPayload), 0o644); err != nil {
		t.Fatal(err)
	}

	failLocalSpawns(t)
	rec := recordRemote(t, nil) // the remote produces no new report

	s := &StrykerNet{ProjectRoot: root, Remote: helicon("/srv/dross")}
	_, err := s.Run([]string{"src/A.cs"})
	if err == nil {
		t.Fatal("a remote run that produced no report returned no error — findReport scored a stale tree as clean")
	}
	if _, serr := os.Stat(stale); !os.IsNotExist(serr) {
		t.Errorf("the previous run's report survived, stat err = %v", serr)
	}
	// The middle "run" is `dotnet restore` — see restore_test.go.
	if got, want := kinds(*rec), []string{"prepare", "push", "seed", "rm", "run", "run", "fetch", "drop"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("recorded order = %v, want %v\nfull:\n%v", got, want, *rec)
	}
	if script := remoteScript((*rec)[3]); !strings.Contains(script, "'rm' '-rf' 'StrykerOutput'") {
		t.Errorf("the rm does not clear the whole output tree: %q", script)
	}
}

// TestStrykerNetRemoteRefusesAbsoluteOutputDir: an absolute output dir names a
// path on THIS machine. Rooting it under the remote workdir anyway would be
// dross deciding the user meant something they did not write.
func TestStrykerNetRemoteRefusesAbsoluteOutputDir(t *testing.T) {
	failLocalSpawns(t)
	rec := recordRemote(t, nil)

	s := &StrykerNet{ProjectRoot: t.TempDir(), OutputDir: "/tmp/out", Remote: helicon("/srv/dross")}
	_, err := s.Run([]string{"src/A.cs"})
	if err == nil {
		t.Fatal("an absolute output dir was accepted for a remote run")
	}
	if !strings.Contains(err.Error(), "/tmp/out") || !strings.Contains(err.Error(), "helicon") {
		t.Errorf("the refusal names neither the dir nor the host: %v", err)
	}
	if len(*rec) != 0 {
		t.Errorf("a refused run still spawned %d commands: %v", len(*rec), *rec)
	}
}

// --- the local path is untouched ---

// TestRemoteNilSpawnsNothingThroughTheLauncherSeam is the regression half. Every
// existing argv-pinning test (TestStrykerRunArgsPinned,
// TestGremlinsBuildUnleashArgsDefault, TestStrykerNetRejectsDashOutputDir) still
// passes unmodified; this adds the property those cannot see — that a local run
// does not reach the remote seam at all, so no remote code path can alter it.
func TestRemoteNilSpawnsNothingThroughTheLauncherSeam(t *testing.T) {
	root := t.TempDir()
	rec := recordRemote(t, nil)

	var gotArgs []string
	orig := gremlinsBuildCmd
	gremlinsBuildCmd = func(g *Gremlins, args []string) *exec.Cmd {
		gotArgs = append([]string(nil), args...)
		for i, a := range args {
			if a == "--output" && i+1 < len(args) {
				_ = os.WriteFile(filepath.Join(g.ProjectRoot, args[i+1]), []byte(fixtureGremlinsBareBasename), 0o644)
			}
		}
		return exec.Command("true")
	}
	t.Cleanup(func() { gremlinsBuildCmd = orig })

	g := &Gremlins{ProjectRoot: root}
	if _, err := g.Run([]string{"a/x.go"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(*rec) != 0 {
		t.Errorf("a local run spawned %d commands through the remote seam: %v", len(*rec), *rec)
	}
	if len(gotArgs) == 0 || gotArgs[0] != "gremlins" {
		t.Errorf("the local seam did not receive the bare gremlins argv: %v", gotArgs)
	}
}

// TestExistingKeyedLiteralsStillCompile is a compile-time assertion with a
// runtime tail.
//
// The launcher is held by each adapter as a NAMED Remote field rather than as an
// embedded struct precisely so this stays true: Go's keyed literals do not
// promote through an embedded field, so `&Stryker{Prefix: …}` — the form used in
// verify.go, survivor_drain.go and the three adapters' own tests — would have
// stopped compiling, and this task would have had no green commit to land on.
func TestExistingKeyedLiteralsStillCompile(t *testing.T) {
	for _, a := range []Adapter{
		&Gremlins{Prefix: "docker compose exec app", ProjectRoot: "/x"},
		&Stryker{Prefix: "docker compose exec app", ProjectRoot: "/x", Workdir: "web"},
		&StrykerNet{Prefix: "docker compose exec app", ProjectRoot: "/x"},
	} {
		if a.Name() == "" {
			t.Errorf("%T has no name", a)
		}
	}
}

// --- the launcher's own refusals ---

// TestLauncherRefusesPrefixAndTargetTogether keeps the mutual exclusion a real
// refusal rather than a comment.
//
// Per the locked docker_prefix_under_remote decision the wiring DROPS the docker
// prefix when a remote is granted, so this is unreachable today. It stays
// because "unreachable" is a claim about today's callers: a prefix wrapping an
// ssh invocation would run the mutation tool inside THIS machine's container,
// against a tree that is not there.
func TestLauncherRefusesPrefixAndTargetTogether(t *testing.T) {
	rec := recordRemote(t, nil)

	_, err := newLauncher("gremlins", "docker compose exec app", helicon("/srv/dross"), "/x", "", nil)
	if err == nil {
		t.Fatal("a launcher with both a prefix and a remote was accepted")
	}
	for _, want := range []string{"docker compose exec app", "helicon"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
	if len(*rec) != 0 {
		t.Errorf("a refused launcher still built %d commands", len(*rec))
	}
}

// TestLauncherRefusesAdapterMissingFromTheReportTable: the table is closed, and
// an absent adapter is an error rather than a skipped step.
//
// A silent no-op here is invisible and wrong in the worst direction — no rm
// leaves a stale remote report to fetch, and no fetch leaves the adapter reading
// whatever the last run left locally. Either way the score is computed from
// numbers nobody measured this time.
func TestLauncherRefusesAdapterMissingFromTheReportTable(t *testing.T) {
	_, err := newLauncher("mutant-4000", "", helicon("/srv/dross"), "/x", "", nil)
	if err == nil {
		t.Fatal("an adapter absent from the remote report table was accepted for a remote run")
	}
	if !strings.Contains(err.Error(), "mutant-4000") {
		t.Errorf("the refusal does not name the adapter: %v", err)
	}

	// The same adapter runs LOCALLY without complaint: the table governs remote
	// report handling, not adapter registration.
	if _, err := newLauncher("mutant-4000", "", nil, "/x", "", nil); err != nil {
		t.Errorf("a local run of an unknown adapter was refused: %v", err)
	}

	// And every adapter that actually exists is in it, so the refusal above can
	// never fire for a real one.
	for _, a := range []Adapter{&Gremlins{}, &Stryker{}, &StrykerNet{}} {
		if _, ok := remoteReportPaths[a.Name()]; !ok {
			t.Errorf("adapter %q has no remote report path", a.Name())
		}
	}
}

// --- c-3: the worker default reads the right machine ---

// TestRemoteWorkersDeriveFromTheProbedHost is the locked remote_workers
// decision. The halving rule is unchanged — 6 workers measured 0 timeouts where
// 14 produced 539 false ones that masked real survivors — but under a remote it
// must halve the REMOTE's cores. Reading runtime.NumCPU() here would size a
// 32-core host's run by this laptop.
func TestRemoteWorkersDeriveFromTheProbedHost(t *testing.T) {
	remoteG := &Gremlins{Remote: &remote.Target{Host: "helicon", Workdir: "/srv/dross", Cores: 32, Lock: testLock()}}
	args, err := remoteG.buildUnleashArgs("reports/gremlins/x.json", []string{"./pkg"})
	if err != nil {
		t.Fatal(err)
	}
	if got := flagValue(t, args, "--workers"); got != "16" {
		t.Errorf("--workers = %s with a 32-core remote, want 16 (this machine has %d cores)", got, runtime.NumCPU())
	}

	localG := &Gremlins{}
	args, err = localG.buildUnleashArgs("reports/gremlins/x.json", []string{"./pkg"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := flagValue(t, args, "--workers"), strconv.Itoa(defaultWorkers()); got != want {
		t.Errorf("--workers = %s with no remote, want the local default %s", got, want)
	}

	// An explicit setting still wins on both.
	remoteG.Workers = 3
	args, err = remoteG.buildUnleashArgs("reports/gremlins/x.json", []string{"./pkg"})
	if err != nil {
		t.Fatal(err)
	}
	if got := flagValue(t, args, "--workers"); got != "3" {
		t.Errorf("an explicit Workers was overridden by the remote default: %s", got)
	}
}

func flagValue(t *testing.T, argv []string, flag string) string {
	t.Helper()
	for i, a := range argv {
		if a == flag && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	t.Fatalf("%s not present in %v", flag, argv)
	return ""
}

// TestRemoteRunCreatesTheReportDirectory is the regression test for the bug
// that made every remote run unmeasurable.
//
// reports/ is gitignored, and the locked `:- .gitignore` sync filter keeps
// ignored paths off the wire — so the report DIRECTORY never reaches the
// remote. Gremlins does not create parent dirs for --output; it fails on the
// first mutant write with "impossible to write file" and leaves nothing behind.
// The fetch then exits 23, which is read (correctly) as UnmeasuredMissing, and
// the run reports "no report — gremlins gathered no covered mutants" for every
// package. Nothing anywhere says the word "error": a fully working remote run
// scores 0/0 and reads as nothing-to-measure.
//
// That is why this asserts the mkdir rather than trusting the tool: every layer
// below already behaved correctly, and the result was still silence.
func TestRemoteRunCreatesTheReportDirectory(t *testing.T) {
	for _, tc := range []struct {
		name    string
		run     func(t *testing.T, root string) error
		wantDir string
	}{
		{
			name: "gremlins",
			run: func(t *testing.T, root string) error {
				g := &Gremlins{ProjectRoot: root, Remote: helicon("/srv/dross")}
				_, err := g.Run([]string{"internal/verify/verify.go"})
				return err
			},
			wantDir: "reports/gremlins",
		},
		{
			name: "stryker",
			run: func(t *testing.T, root string) error {
				s := &Stryker{ProjectRoot: root, PackageManager: "pnpm", Remote: helicon("/srv/dross")}
				_, err := s.Run([]string{"src/a.ts"})
				return err
			},
			wantDir: "reports/mutation",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			failLocalSpawns(t)
			rec := recordRemote(t, func(argv []string) {
				if isFetch(argv) {
					_ = os.WriteFile(argv[3], []byte(fixtureGremlinsBareBasename), 0o644)
				}
			})
			_ = tc.run(t, root)

			want := "'mkdir' '-p' '" + tc.wantDir + "'"
			if idx := indexOfScript(*rec, want); idx < 0 {
				t.Fatalf("no remote command creates the report directory %q:\n%v",
					tc.wantDir, remoteScripts(*rec))
			}
			// It must precede the tool, or the tool still has nowhere to write.
			mk := indexOfScript(*rec, want)
			tool := -1
			for i, argv := range *rec {
				s := remoteScript(argv)
				if strings.Contains(s, "'gremlins'") || strings.Contains(s, "'npx'") {
					tool = i
					break
				}
			}
			if tool < 0 {
				t.Fatalf("the tool was never invoked:\n%v", remoteScripts(*rec))
			}
			if mk > tool {
				t.Errorf("the report directory is created AFTER the tool runs (%d vs %d)", mk, tool)
			}
		})
	}
}

// TestRemoteReportDirIsCreatedInTheSameCommandAsTheRm pins the shape rather
// than only the effect: folding the mkdir into the rm's script keeps the
// per-package remote leg count at push/rm/run/fetch. A separate ssh call would
// double the round trips inside the package loop and would silently change the
// ordering every other test in this file asserts.
func TestRemoteReportDirIsCreatedInTheSameCommandAsTheRm(t *testing.T) {
	root := t.TempDir()
	failLocalSpawns(t)
	rec := recordRemote(t, func(argv []string) {
		if isFetch(argv) {
			_ = os.WriteFile(argv[3], []byte(fixtureGremlinsBareBasename), 0o644)
		}
	})

	g := &Gremlins{ProjectRoot: root, Remote: helicon("/srv/dross")}
	if _, err := g.Run([]string{"a/x.go"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got, want := kinds(*rec), []string{"prepare", "push", "seed", "rm", "run", "fetch", "drop"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the mkdir added a remote leg: %v, want %v", got, want)
	}
	script := remoteScript((*rec)[3])
	if !strings.Contains(script, "'rm' '-rf'") || !strings.Contains(script, "'mkdir' '-p'") {
		t.Errorf("the rm and the mkdir are not one command: %q", script)
	}
	if strings.Index(script, "'rm'") > strings.Index(script, "'mkdir'") {
		t.Errorf("the mkdir precedes the rm, so the rm deletes what it just made: %q", script)
	}
}

// --- c-3: node helper scripts carried on stdin ---

// stdinPayload stands in for a helper script. `touch $MARKER` comes FIRST so
// that if bash ever reads the payload as shell, the marker is created before
// any later line can stop it with a syntax error.
const stdinPayload = "touch $MARKER\n" +
	"const __dross = {\"files\":[\"src/routes/[slug]/+page.ts\"]};\n" +
	"process.stdout.write('it\\'s `not` $(shell)')\n"

// helperArgv is the only shape a helper call takes: node's argfence rule
// allows the literal `-` as its sole positional, and nothing else.
var helperArgv = []string{"node", "-"}

// noLocalBuild fails the test if a remote call reaches the adapter's builder.
func noLocalBuild(t *testing.T) func([]string) *exec.Cmd {
	return func(a []string) *exec.Cmd {
		t.Fatalf("a remote call reached the LOCAL builder: %v", a)
		return nil
	}
}

func readStdin(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	if cmd.Stdin == nil {
		t.Fatal("the command carries no stdin — the helper would read nothing")
	}
	b, err := io.ReadAll(cmd.Stdin)
	if err != nil {
		t.Fatalf("read stdin: %v", err)
	}
	return string(b)
}

// helperRemoteStdin builds a remote helper call on a fresh launcher and returns
// the stdin recorded for it.
func helperRemoteStdin(t *testing.T, workdir string) string {
	t.Helper()
	rec := recordRemote(t, nil)
	l, err := newLauncher("stryker", "", helicon(workdir), t.TempDir(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	l.PackageManager = "pnpm"
	if _, err := l.toolCmdStdin(helperArgv, stdinPayload, noLocalBuild(t)); err != nil {
		t.Fatalf("toolCmdStdin: %v", err)
	}
	last := (*rec)[len(*rec)-1]
	if !reflect.DeepEqual(last[:len(last)-1], []string{"ssh", "helicon", "bash", "-s"}) {
		t.Fatalf("the helper call is not the last ssh command: %v", *rec)
	}
	return remoteScript(last)
}

// TestLauncherStdinPayloadLocal: a local helper call is the adapter's own
// builder's command, untouched, with the payload as its stdin.
func TestLauncherStdinPayloadLocal(t *testing.T) {
	rec := recordRemote(t, nil)
	l, err := newLauncher("stryker", "", nil, t.TempDir(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var built *exec.Cmd
	cmd, err := l.toolCmdStdin(helperArgv, stdinPayload, func(a []string) *exec.Cmd {
		built = exec.Command(a[0], a[1:]...)
		return built
	})
	if err != nil {
		t.Fatalf("toolCmdStdin: %v", err)
	}
	if cmd != built {
		t.Fatal("the returned command is not the one the local builder built")
	}
	if !reflect.DeepEqual(cmd.Args, helperArgv) {
		t.Errorf("argv = %v, want exactly %v", cmd.Args, helperArgv)
	}
	if got := readStdin(t, cmd); got != stdinPayload {
		t.Errorf("stdin = %q, want the payload byte-for-byte %q", got, stdinPayload)
	}
	if len(*rec) != 0 {
		t.Errorf("a local helper call reached the remote seam: %v", *rec)
	}
}

// TestLauncherStdinPayloadFollowsTheExecLine: on a remote the payload rides
// ssh's stdin AFTER the line that exec's node. Before it, bash would run the
// helper's source as shell; twice, node would run it twice.
func TestLauncherStdinPayloadFollowsTheExecLine(t *testing.T) {
	stdin := helperRemoteStdin(t, "/srv/dross")

	if n := strings.Count(stdin, stdinPayload); n != 1 {
		t.Fatalf("the payload appears %d times in the ssh stdin, want exactly 1:\n%s", n, stdin)
	}
	if !strings.HasSuffix(stdin, stdinPayload) {
		t.Fatalf("the payload is not the tail of the ssh stdin:\n%s", stdin)
	}
	head := strings.TrimSuffix(stdin, stdinPayload)
	if !strings.HasSuffix(head, "\n") {
		t.Fatalf("the payload is glued onto a shell line rather than following it:\n%s", stdin)
	}
	lines := strings.Split(strings.TrimSuffix(head, "\n"), "\n")
	execLine := lines[len(lines)-1]
	if !strings.Contains(execLine, "exec 'node' '-'") {
		t.Errorf("the line before the payload does not exec node: %q", execLine)
	}
	if !strings.HasPrefix(execLine, "cd '"+legDir("/srv/dross", "stryker")+"' && ") {
		t.Errorf("the helper does not run in the tool's workdir: %q", execLine)
	}
	if strings.Count(stdin, "exec 'node' '-'") != 1 {
		t.Errorf("node is exec'd more than once:\n%s", stdin)
	}
}

// TestLauncherStdinPayloadReachesTheExecdProcess runs the generated stdin
// through a real local `bash -s`, which is what ssh hands it to on the host.
// The fake node cats its stdin, so its output IS what node would have read.
func TestLauncherStdinPayloadReachesTheExecdProcess(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "node"), []byte("#!/bin/sh\nexec cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runBash := func(t *testing.T, stdin string) (string, error) {
		t.Helper()
		marker := filepath.Join(t.TempDir(), "marker")
		sh := exec.Command("bash", "-s")
		sh.Stdin = strings.NewReader(stdin)
		sh.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "MARKER="+marker)
		out, err := sh.Output()
		if _, serr := os.Stat(marker); serr == nil {
			t.Errorf("bash executed the payload as shell: %s exists", marker)
		}
		return string(out), err
	}

	t.Run("exec'd", func(t *testing.T) {
		// The script cds into the leg's tree, which has to exist on this machine.
		granted := filepath.Join(t.TempDir(), "dross")
		if err := os.MkdirAll(legDir(granted, "stryker"), 0o755); err != nil {
			t.Fatal(err)
		}
		out, err := runBash(t, helperRemoteStdin(t, granted))
		if err != nil {
			t.Fatalf("bash -s: %v", err)
		}
		if out != stdinPayload {
			t.Errorf("the exec'd node read %q, want the payload %q", out, stdinPayload)
		}
	})

	// A step before the exec failing short-circuits the `&&` chain, so the
	// exec never replaces bash — which would then read the payload as shell
	// unless the line stops it. /dev/null/x cannot be cd'd into anywhere.
	t.Run("cd fails", func(t *testing.T) {
		out, err := runBash(t, helperRemoteStdin(t, "/dev/null/x"))
		if err == nil {
			t.Error("a failed cd still exited 0 — the run would read as a helper that printed nothing")
		}
		if out != "" {
			t.Errorf("a failed cd still produced output: %q", out)
		}
	})
}

// TestLauncherStdinCallSharesPushAndRestore: the helper call and the tool call
// that follows it are one remote run — one hold, one push, one restore.
func TestLauncherStdinCallSharesPushAndRestore(t *testing.T) {
	rec := recordRemote(t, nil)
	recordHold(t, rec, nil)
	l, err := newLauncher("stryker", "", helicon("/srv/dross"), t.TempDir(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	l.PackageManager = "pnpm"
	if _, err := l.toolCmdStdin(helperArgv, stdinPayload, noLocalBuild(t)); err != nil {
		t.Fatalf("toolCmdStdin: %v", err)
	}
	if _, err := l.toolCmd([]string{"npx", "stryker", "run"}, noLocalBuild(t)); err != nil {
		t.Fatalf("toolCmd: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	var got []string
	for _, argv := range *rec {
		s := remoteScript(argv)
		switch {
		case isPush(argv):
			got = append(got, "push")
		case strings.Contains(s, "'pnpm' 'install'"):
			got = append(got, "restore")
		case strings.Contains(s, "exec 'node' '-'"):
			got = append(got, "helper")
		case strings.Contains(s, "exec 'npx'"):
			got = append(got, "tool")
		default:
			got = append(got, kinds([][]string{argv})...)
		}
	}
	want := []string{"hold", "prepare", "push", "seed", "restore", "helper", "tool", "drop", "release"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("recorded order = %v, want %v\nfull:\n%v", got, want, *rec)
	}
	if strings.Contains(remoteScript((*rec)[6]), stdinPayload) {
		t.Error("the tool call's stdin carries the helper payload")
	}
}

// TestLauncherStdinPayloadUnderPrefix: a docker prefix wraps node, and the
// payload still reaches it on stdin — the prefixed builder's command is the
// one that carries it.
func TestLauncherStdinPayloadUnderPrefix(t *testing.T) {
	rec := recordRemote(t, nil)
	s := &Stryker{Prefix: "docker compose exec app", ProjectRoot: t.TempDir()}
	l, err := newLauncher(s.Name(), s.Prefix, nil, s.ProjectRoot, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := l.toolCmdStdin(helperArgv, stdinPayload, func(a []string) *exec.Cmd { return strykerBuildCmd(s, a) })
	if err != nil {
		t.Fatalf("toolCmdStdin: %v", err)
	}
	if want := []string{"docker", "compose", "exec", "app", "node", "-"}; !reflect.DeepEqual(cmd.Args, want) {
		t.Errorf("argv = %v, want %v", cmd.Args, want)
	}
	if got := readStdin(t, cmd); got != stdinPayload {
		t.Errorf("stdin = %q, want the payload byte-for-byte %q", got, stdinPayload)
	}
	if len(*rec) != 0 {
		t.Errorf("a prefixed local helper call reached the remote seam: %v", *rec)
	}
}
