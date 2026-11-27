package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationtiming"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
)

// etaStdout points os.Stdout at a file for the rest of the test and returns a
// reader of everything printed so far. A file rather than a pipe, so a seam
// called mid-run can read what was already printed before it was reached.
func etaStdout(t *testing.T) func() string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdout-*")
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = f
	t.Cleanup(func() {
		os.Stdout = orig
		_ = f.Close()
	})
	return func() string {
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
}

// etaLeg is a gremlins-named leg that runs nothing: it snapshots the output
// printed before it was entered, and reports one kill per dispatched file.
type etaLeg struct {
	workers int
	output  func() string
	ran     bool
	got     []string
	before  string
}

func (l *etaLeg) Name() string              { return "gremlins" }
func (l *etaLeg) Supports(file string) bool { return strings.HasSuffix(file, ".go") }
func (l *etaLeg) EffectiveWorkers() int     { return l.workers }
func (l *etaLeg) Run(files []string) (*mutation.Report, error) {
	l.ran = true
	l.got = append([]string(nil), files...)
	l.before = l.output()
	rep := &mutation.Report{Tool: "gremlins", Files: map[string]mutation.FileStat{}}
	for _, f := range files {
		rep.Files[f] = mutation.FileStat{Killed: 1}
		rep.Killed++
	}
	rep.Score = 1
	return rep, nil
}

// etaUseAdapters replaces the configured adapters and tuning for one test.
func etaUseAdapters(t *testing.T, tuning mutationTuning, adapters ...mutation.Adapter) {
	t.Helper()
	prev := configuredAdaptersFn
	configuredAdaptersFn = func(*project.Project, string, bool, string, remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
		return adapters, tuning, nil
	}
	t.Cleanup(func() { configuredAdaptersFn = prev })
}

// etaSeed records one sample for the root package under host: mutants over
// minutes, as run run, at workers.
func etaSeed(t *testing.T, dir, host, run string, mutants int, minutes float64, workers int) {
	t.Helper()
	note := mutationtiming.RecordPackages(dir, host, map[string]mutationtiming.Sample{
		".": {Run: run, At: time.Now().UTC(), ElapsedSec: minutes * 60, Mutants: mutants, Workers: workers},
	})
	if note != "" {
		t.Fatalf("seed %s history: %s", host, note)
	}
}

// noteLines is every `note:` line in out.
func noteLines(out string) []string {
	var notes []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "note: ") {
			notes = append(notes, l)
		}
	}
	return notes
}

// etaAttachedRun runs an attached `dross verify` over the detachcmd fixture
// (a.go holding `1 > 0`: two sites in the root package) with a local etaLeg
// at 3 workers. prepare runs after the fixture is built and before verify.
func etaAttachedRun(t *testing.T, tuning mutationTuning, prepare func(dir string)) (out string, leg *etaLeg, err error) {
	t.Helper()
	dir := detachCmdRepo(t, "detachcmd", tuning)
	if prepare != nil {
		prepare(dir)
	}
	output := etaStdout(t)
	leg = &etaLeg{workers: 3, output: output}
	etaUseAdapters(t, tuning, leg)
	err = runCmd(t, Verify(), "detachcmd")
	return output(), leg, err
}

// TestVerifyETAPrintedBeforeAttachedRun is c-1 and c-2 on the attached path:
// every line of the block is already out when the leg is entered — counts, the
// total, and an ETA with its basis — not printed after the hours it predicts.
func TestVerifyETAPrintedBeforeAttachedRun(t *testing.T) {
	out, leg, err := etaAttachedRun(t, mutationTuning{}, func(dir string) {
		etaSeed(t, dir, "local", "r-1", 2, 1, 3)
	})
	if err != nil {
		t.Fatalf("verify: %v\n%s", err, out)
	}
	if !leg.ran {
		t.Fatal("the gremlins leg never ran")
	}
	for _, want := range []string{
		"gremlins will mutate on local (3 workers):\n",
		"  .  2 sites\n",
		"total 2 sites\n",
		"ETA ~5m  basis: local, per-package history, 1 prior run\n",
	} {
		if !strings.Contains(leg.before, want) {
			t.Errorf("%q was not printed before the leg ran; output then:\n%s", want, leg.before)
		}
	}
	if n := len(noteLines(out)); n != 0 {
		t.Errorf("a clean tree and store printed %d notes:\n%s", n, out)
	}
}

// etaETALine matches the block's ETA line.
var etaETALine = regexp.MustCompile(`(?m)^ETA ~(\S+)  basis: (.+)$`)

// etaWorkersArg matches the --workers value in a dispatched script, through
// whatever quoting the script wraps the argv in.
var etaWorkersArg = regexp.MustCompile(`--workers['\\ ]*([0-9]+)`)

// etaDetach dispatches the detachcmd fixture to a helicon with 12 cores
// through the command, after prepare. It returns what was printed before the
// spawn seam was called, the record, and the dispatched script.
func etaDetach(t *testing.T, prepare func(dir string)) (before string, rec *localstore.DetachedRun, script string) {
	t.Helper()
	target := &remote.Target{Host: "helicon", Workdir: "/var/lib/buildcache/src/dross", Cores: 12}
	tuning := mutationTuning{Target: target}
	dir := detachCmdRepo(t, "detachcmd", tuning)
	if prepare != nil {
		prepare(dir)
	}
	etaUseAdapters(t, tuning, &mutation.Gremlins{ProjectRoot: dir, Remote: target})
	recorder := &detachRecorder{}
	recorder.install(t)
	output := etaStdout(t)
	spawn := detachSpawn
	detachSpawn = func(tg remote.Target, s string) (string, error) {
		before = output()
		return spawn(tg, s)
	}

	if err := runCmd(t, Verify(), "detachcmd", "--detach"); err != nil {
		t.Fatalf("verify --detach: %v\n%s", err, output())
	}
	if len(recorder.scripts) != 1 {
		t.Fatalf("want one dispatch, got %d", len(recorder.scripts))
	}
	rec, err := localstore.FindDetachedRun(filepath.Join(dir, RootDirName), dir, "detachcmd")
	if err != nil {
		t.Fatal(err)
	}
	if rec == nil {
		t.Fatal("the dispatch recorded no run")
	}
	return before, rec, recorder.scripts[0]
}

// TestDispatchStampsETAOnRecord is c-7's dispatch half: the block is out before
// the spawn, and the record keeps exactly the figure and basis printed, with
// the worker count the dispatched argv carries.
func TestDispatchStampsETAOnRecord(t *testing.T) {
	t.Run("history", func(t *testing.T) {
		before, rec, script := etaDetach(t, func(dir string) {
			etaSeed(t, dir, "helicon", "r-1", 2, 1, 6)
		})
		m := etaETALine.FindStringSubmatch(before)
		if m == nil {
			t.Fatalf("no ETA line was printed before the spawn:\n%s", before)
		}
		if m[1] != "5m" || m[2] != "helicon, per-package history, 1 prior run" {
			t.Errorf("printed ETA ~%s basis %q, want ~5m on helicon's own history", m[1], m[2])
		}
		if !strings.Contains(before, "gremlins will mutate on helicon (6 workers):\n") {
			t.Errorf("the header does not name helicon and 6 workers:\n%s", before)
		}
		if got := mutationtiming.FormatMinutes(rec.ETAMinutes); rec.ETAMinutes == 0 || got != m[1] {
			t.Errorf("record eta_minutes = %d (%s), printed ~%s", rec.ETAMinutes, got, m[1])
		}
		if rec.ETABasis != m[2] {
			t.Errorf("record eta_basis = %q, printed %q", rec.ETABasis, m[2])
		}
		w := etaWorkersArg.FindStringSubmatch(script)
		if w == nil {
			t.Fatalf("the dispatched script carries no --workers:\n%s", script)
		}
		if argv, _ := strconv.Atoi(w[1]); rec.Workers != argv || argv != 6 {
			t.Errorf("record workers = %d, argv --workers = %s, want both 6", rec.Workers, w[1])
		}
	})
	t.Run("first run", func(t *testing.T) {
		before, rec, _ := etaDetach(t, nil)
		if !strings.Contains(before, "no ETA - first run on helicon\n") {
			t.Errorf("a host with no history did not say so before the spawn:\n%s", before)
		}
		if strings.Contains(before, "ETA ~") {
			t.Errorf("an ETA was printed with no history:\n%s", before)
		}
		if rec.ETAMinutes != 0 {
			t.Errorf("a first-run dispatch stored eta_minutes = %d", rec.ETAMinutes)
		}
		if rec.ETABasis != "first run on helicon" {
			t.Errorf("record eta_basis = %q, want the reason no ETA was stated", rec.ETABasis)
		}
		if rec.Workers != 6 {
			t.Errorf("record workers = %d, want 6", rec.Workers)
		}
	})
}

// TestVerifyETAStampNeverRecordsETAWithoutBasis: Render will not print an ETA
// that has no basis, so the record must not keep one either.
func TestVerifyETAStampNeverRecordsETAWithoutBasis(t *testing.T) {
	var rec localstore.DetachedRun
	gremlinsETA{Block: mutationtiming.Block{Host: "helicon", Workers: 4, HasETA: true, ETAMinutes: 45}}.stamp(&rec)
	if rec.ETAMinutes != 0 || rec.ETABasis != "" {
		t.Errorf("a basis-less ETA was recorded: %+v", rec)
	}
	if rec.Workers != 4 {
		t.Errorf("workers = %d, want 4", rec.Workers)
	}
}

// TestVerifyETAUnparseablePackageIsOneNote is c-6 for the counter: a package
// that will not parse is one note naming file:line, the leg still runs over
// it, and verify returns what it returns for a tree that parses.
func TestVerifyETAUnparseablePackageIsOneNote(t *testing.T) {
	addC := func(body string) func(string) {
		return func(dir string) {
			writeScopeFile(t, dir, "c.go", body)
			mustGit(t, dir, "add", "c.go")
			mustGit(t, dir, "commit", "-qm", "phase adds c.go")
			if err := runCmd(t, Changes(), "record", "detachcmd", "t-2", "--files", "c.go"); err != nil {
				t.Fatal(err)
			}
		}
	}
	var goodErr, badErr error
	t.Run("parses", func(t *testing.T) {
		_, leg, err := etaAttachedRun(t, mutationTuning{}, addC("package x\n\nfunc C() int { return 1 }\n"))
		goodErr = err
		if !leg.ran {
			t.Error("the leg did not run over a parseable tree")
		}
	})
	t.Run("broken", func(t *testing.T) {
		out, leg, err := etaAttachedRun(t, mutationTuning{}, addC("package x\n\nfunc C( {\n"))
		badErr = err
		if !leg.ran {
			t.Fatal("an unparseable package stopped the leg")
		}
		if !strings.Contains(strings.Join(leg.got, " "), "c.go") {
			t.Errorf("the leg was not handed the unparseable file: %v", leg.got)
		}
		notes := noteLines(out)
		var named []string
		for _, n := range notes {
			if strings.Contains(n, "c.go:3") {
				named = append(named, n)
			}
		}
		if len(named) != 1 {
			t.Errorf("want exactly one note naming c.go:3, got %d:\n%s", len(named), out)
		}
		if !strings.Contains(leg.before, "  .  uncounted (see note)\n") {
			t.Errorf("the package line does not say it is uncounted:\n%s", leg.before)
		}
	})
	if fmt.Sprint(goodErr) != fmt.Sprint(badErr) {
		t.Errorf("verify returned %v for a broken package, %v for a parseable one", badErr, goodErr)
	}
}

// TestVerifyETACorruptHistoryStillDispatches is c-6 for the store: a corrupt
// history file is one note, the counts still print, the leg still runs, and
// verify returns what it returns with no history at all.
func TestVerifyETACorruptHistoryStillDispatches(t *testing.T) {
	var cleanErr error
	t.Run("absent", func(t *testing.T) {
		_, _, cleanErr = etaAttachedRun(t, mutationTuning{}, nil)
	})
	t.Run("corrupt", func(t *testing.T) {
		out, leg, err := etaAttachedRun(t, mutationTuning{}, func(dir string) {
			mustWrite(t, filepath.Join(dir, filepath.FromSlash(mutationtiming.File)), "{not json")
		})
		if !leg.ran {
			t.Fatal("a corrupt history stopped the leg")
		}
		if fmt.Sprint(err) != fmt.Sprint(cleanErr) {
			t.Errorf("verify returned %v with a corrupt history, %v without one", err, cleanErr)
		}
		notes := noteLines(out)
		if len(notes) != 1 || !strings.Contains(notes[0], "not valid timing history") {
			t.Errorf("want one note about the history, got %q:\n%s", notes, out)
		}
		if !strings.Contains(leg.before, "total 2 sites\n") {
			t.Errorf("the counts were not printed:\n%s", leg.before)
		}
	})
}

// TestVerifyETAFallbackEstimatesOnLocal: a run that fell back from helicon
// runs here, so it is estimated from this machine's history — never from the
// host it could not reach.
func TestVerifyETAFallbackEstimatesOnLocal(t *testing.T) {
	fellBack := mutationTuning{FellBackFrom: "helicon", FallbackWhy: "helicon did not answer"}
	t.Run("local history", func(t *testing.T) {
		// local: 2 sites at 0.1/min → ~20m. helicon at 2/min would say ~5m.
		out, _, err := etaAttachedRun(t, fellBack, func(dir string) {
			etaSeed(t, dir, "local", "r-1", 1, 10, 3)
			etaSeed(t, dir, "helicon", "r-2", 2, 1, 6)
		})
		if err != nil {
			t.Fatalf("verify: %v\n%s", err, out)
		}
		if !strings.Contains(out, "ETA ~20m  basis: local, per-package history, 1 prior run\n") {
			t.Errorf("the estimate is not local's own:\n%s", out)
		}
		if !strings.Contains(out, "gremlins will mutate on local (3 workers):\n") {
			t.Errorf("the header does not name local:\n%s", out)
		}
	})
	t.Run("helicon history only", func(t *testing.T) {
		out, _, err := etaAttachedRun(t, fellBack, func(dir string) {
			etaSeed(t, dir, "helicon", "r-2", 2, 1, 6)
		})
		if err != nil {
			t.Fatalf("verify: %v\n%s", err, out)
		}
		if !strings.Contains(out, "no ETA - first run on local\n") {
			t.Errorf("helicon's history was borrowed for a local run:\n%s", out)
		}
		if strings.Contains(out, "ETA ~") {
			t.Errorf("an ETA was printed with no local history:\n%s", out)
		}
	})
}
