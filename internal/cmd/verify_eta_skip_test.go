package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationtiming"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// skipFatalLeg is a gremlins-named leg a --skip-mutation run may name but
// never run: Run fails the test outright.
type skipFatalLeg struct {
	t       *testing.T
	workers int
}

func (l *skipFatalLeg) Name() string              { return "gremlins" }
func (l *skipFatalLeg) Supports(file string) bool { return strings.HasSuffix(file, ".go") }
func (l *skipFatalLeg) EffectiveWorkers() int     { return l.workers }
func (l *skipFatalLeg) Run(files []string) (*mutation.Report, error) {
	l.t.Fatalf("--skip-mutation ran an adapter over %v", files)
	return nil, nil
}

// skipResolve stands in for adapter resolution as Configured does it: a
// skipped run is handed no adapters at all, and an unskipped one gets a
// skipFatalLeg at 3 workers on local, or err.
func skipResolve(t *testing.T, err error) {
	t.Helper()
	prev := configuredAdaptersFn
	configuredAdaptersFn = func(_ *project.Project, _ string, skip bool, _ string, _ remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
		if skip {
			return nil, mutationTuning{}, nil
		}
		if err != nil {
			return nil, mutationTuning{}, err
		}
		return []mutation.Adapter{&skipFatalLeg{t: t, workers: 3}}, mutationTuning{}, nil
	}
	t.Cleanup(func() { configuredAdaptersFn = prev })
}

// skipNoDispatch makes any prepare, push or spawn toward a host fail the test.
func skipNoDispatch(t *testing.T) {
	t.Helper()
	prevSpawn, prevSync, prevTree := detachSpawn, detachSync, detachTreeScript
	detachTreeScript = func(remote.Target, string) (string, error) {
		t.Fatal("--skip-mutation prepared a tree on a host")
		return "", nil
	}
	detachSpawn = func(remote.Target, string) (string, error) {
		t.Fatal("--skip-mutation spawned a detached run")
		return "", nil
	}
	detachSync = func(remote.Target, string) error {
		t.Fatal("--skip-mutation pushed the tree to a host")
		return nil
	}
	t.Cleanup(func() { detachSpawn, detachSync, detachTreeScript = prevSpawn, prevSync, prevTree })
}

// skipETARun runs `dross verify --skip-mutation` over the detachcmd fixture
// (a.go holding `1 > 0`: two sites in the root package), with resolution
// failing by resolveErr when it is set. prepare runs after the fixture is
// built and before verify.
func skipETARun(t *testing.T, resolveErr error, prepare func(dir string)) (dir, out string, err error) {
	t.Helper()
	dir = detachCmdRepo(t, "detachcmd", mutationTuning{})
	if prepare != nil {
		prepare(dir)
	}
	skipResolve(t, resolveErr)
	skipNoDispatch(t)
	output := etaStdout(t)
	err = runCmd(t, Verify(), "detachcmd", "--skip-mutation")
	return dir, output(), err
}

// etaBlockBody is the block under the first header ending in verb, header
// left out: the package lines, the total and the ETA line. ok is false when
// no such header was printed.
func etaBlockBody(out, verb string) (body []string, ok bool) {
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if !strings.HasPrefix(l, "gremlins "+verb+" on ") {
			continue
		}
		for _, b := range lines[i+1:] {
			body = append(body, b)
			if strings.HasPrefix(b, "ETA ~") || strings.HasPrefix(b, "no ETA - ") {
				return body, true
			}
		}
		return body, true
	}
	return nil, false
}

// TestVerifySkipMutationETAMatchesDetach is c-8: over the same tree, history
// and host, --skip-mutation prints the block --detach prints before it
// spawns, line for line below the header, and dispatches nothing.
func TestVerifySkipMutationETAMatchesDetach(t *testing.T) {
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, dir string)
	}{
		{"history", func(t *testing.T, dir string) { etaSeed(t, dir, "local", "r-1", 2, 1, 3) }},
		{"first run", func(*testing.T, string) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// --detach to helicon, with a local gremlins leg at the skip
			// run's 3 workers: the block is estimated on local, as the skip
			// run's is, and no worker mismatch tells the two apart.
			tuning := mutationTuning{Target: &remote.Target{Host: "helicon", Workdir: "/srv/x", Cores: 12}}
			dir := detachCmdRepo(t, "detachcmd", tuning)
			etaUseAdapters(t, tuning, &mutation.Gremlins{ProjectRoot: dir, Workers: 3})
			tc.seed(t, dir)
			recorder := &detachRecorder{}
			recorder.install(t)
			detachOut := etaStdout(t)
			if err := runCmd(t, Verify(), "detachcmd", "--detach"); err != nil {
				t.Fatalf("verify --detach: %v\n%s", err, detachOut())
			}
			if len(recorder.scripts) != 1 {
				t.Fatalf("the --detach half dispatched %d times, want 1", len(recorder.scripts))
			}
			want, ok := etaBlockBody(detachOut(), "will mutate")
			if !ok {
				t.Fatalf("--detach printed no block:\n%s", detachOut())
			}

			_, out, err := skipETARun(t, nil, func(dir string) { tc.seed(t, dir) })
			if err != nil {
				t.Fatalf("verify --skip-mutation: %v\n%s", err, out)
			}
			got, ok := etaBlockBody(out, "would mutate")
			if !ok {
				t.Fatalf("--skip-mutation printed no \"would mutate\" block:\n%s", out)
			}
			if !slices.Equal(got, want) {
				t.Errorf("--skip-mutation block:\n%s\n--detach block:\n%s",
					strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if !strings.Contains(out, "gremlins would mutate on local (3 workers):\n") {
				t.Errorf("the header does not name the resolved host and workers:\n%s", out)
			}
			if strings.Contains(out, "will mutate") {
				t.Errorf("a run that dispatches nothing said it will mutate:\n%s", out)
			}
		})
	}
}

// TestVerifyCorruptTimingKeepsExitCode is c-6 under --skip-mutation: a
// corrupt history and a package that will not parse are one note each, and
// verify still returns nil and writes verify.toml.
func TestVerifyCorruptTimingKeepsExitCode(t *testing.T) {
	dir, out, err := skipETARun(t, nil, func(dir string) {
		mustWrite(t, filepath.Join(dir, filepath.FromSlash(mutationtiming.File)), "{not json")
		writeScopeFile(t, dir, "c.go", "package x\n\nfunc C( {\n")
		mustGit(t, dir, "add", "c.go")
		mustGit(t, dir, "commit", "-qm", "phase adds c.go")
		if err := runCmd(t, Changes(), "record", "detachcmd", "t-2", "--files", "c.go"); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatalf("verify --skip-mutation returned %v over a corrupt history and a broken package\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".dross/phases/detachcmd/verify.toml")); err != nil {
		t.Errorf("verify.toml was not written: %v", err)
	}
	notes := noteLines(out)
	if len(notes) != 2 {
		t.Fatalf("want two notes (package, history), got %d:\n%s", len(notes), out)
	}
	if !strings.Contains(notes[0], "c.go:3") {
		t.Errorf("the first note does not name c.go:3: %q", notes[0])
	}
	if !strings.Contains(notes[1], "not valid timing history") {
		t.Errorf("the second note is not about the history: %q", notes[1])
	}
	if !strings.Contains(out, "  .  uncounted (see note)\n") {
		t.Errorf("the package line does not say it is uncounted:\n%s", out)
	}
}

// TestVerifySkipMutationResolveErrorIsOneNote: a skip run whose adapters do
// not resolve still prints the block, on local, under one note naming the
// failure — and still records every file as skipped.
func TestVerifySkipMutationResolveErrorIsOneNote(t *testing.T) {
	dir, out, err := skipETARun(t, errors.New("helicon refused the grant"), nil)
	if err != nil {
		t.Fatalf("verify --skip-mutation: %v\n%s", err, out)
	}
	notes := noteLines(out)
	if len(notes) != 1 || !strings.Contains(notes[0], "helicon refused the grant") {
		t.Errorf("want one note naming the resolution failure, got %q:\n%s", notes, out)
	}
	// No worker count: none was resolved, so none is claimed.
	if !strings.Contains(out, "gremlins would mutate on local:\n") {
		t.Errorf("the block is not on local with no worker count:\n%s", out)
	}
	if !strings.Contains(out, "total 2 sites\n") {
		t.Errorf("the counts were not printed:\n%s", out)
	}
	tests, err := verify.LoadTests(filepath.Join(dir, ".dross/phases/detachcmd/tests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var skipped []string
	for _, s := range tests.Skipped {
		skipped = append(skipped, s.File)
	}
	if !slices.Contains(skipped, "a.go") {
		t.Errorf("tests.json does not list a.go as skipped: %v", skipped)
	}
}

// TestVerifySkipMutationResolveErrorWithoutGremlinsPrintsNoBlock: a project
// whose [mutation] adapters leave gremlins out never runs a gremlins leg, so a
// skip run whose adapters do not resolve keeps the one note naming the failure
// and prints no gremlins block — not a local estimate of a leg it never
// dispatches.
func TestVerifySkipMutationResolveErrorWithoutGremlinsPrintsNoBlock(t *testing.T) {
	_, out, err := skipETARun(t, errors.New("helicon refused the grant"), func(dir string) {
		mustRunSet(t, "mutation.adapters", "stryker")
		// With no file for the one leg there is, nothing would be resolved.
		writeScopeFile(t, dir, "c.ts", "export const c = 1 > 0;\n")
		mustGit(t, dir, "add", "c.ts")
		mustGit(t, dir, "commit", "-qm", "phase adds c.ts")
	})
	if err != nil {
		t.Fatalf("verify --skip-mutation: %v\n%s", err, out)
	}
	if strings.Contains(out, "gremlins would mutate") || strings.Contains(out, "total ") {
		t.Errorf("a project without a gremlins leg printed a gremlins block:\n%s", out)
	}
	notes := noteLines(out)
	if len(notes) != 1 || !strings.Contains(notes[0], "helicon refused the grant") {
		t.Errorf("want one note naming the resolution failure, got %q:\n%s", notes, out)
	}
	if strings.Contains(out, "estimated on") {
		t.Errorf("the note claims an estimate no block was printed for:\n%s", out)
	}
}

// TestSkipMutationWithNothingToMeasureResolvesNoAdapters: with every file
// carried there is no leg to estimate, so no host is asked for one. An edit
// brings the preview back.
func TestSkipMutationWithNothingToMeasureResolvesNoAdapters(t *testing.T) {
	const id = "skipcarried"
	dir := carryRepo(t, id, "a.go", "b.go")
	leg := goLeg()
	host := useCarryLegs(t, leg)
	carryVerify(t, id)
	leg.last(t)

	host.asked = 0
	out := carryVerify(t, id, "--skip-mutation")
	if !strings.Contains(out, "re-measuring 0 file(s), carrying 2\n") {
		t.Fatalf("fixture: not every file was carried:\n%s", out)
	}
	if host.asked != 0 || strings.Contains(out, "would mutate") {
		t.Errorf("adapters were resolved %d times with nothing to measure, want 0:\n%s", host.asked, out)
	}

	writeScopeFile(t, dir, "b.go", carrySource("b.go", "2 > 1"))
	out = carryVerify(t, id, "--skip-mutation")
	if host.asked != 1 || !strings.Contains(out, "would mutate") {
		t.Errorf("adapters were resolved %d times with one file to measure, want 1 and a preview:\n%s", host.asked, out)
	}
	if len(leg.runs) != 0 {
		t.Errorf("--skip-mutation launched gremlins over %v", leg.runs)
	}
}
