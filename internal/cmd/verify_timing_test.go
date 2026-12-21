package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationtiming"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// timedETALeg is an etaLeg that reports per-package timings for its run, as a
// leg that measures per package does.
type timedETALeg struct {
	etaLeg
	timings []mutation.PackageTiming
}

func (l *timedETALeg) PackageTimings() []mutation.PackageTiming { return l.timings }

// timingStorePath is the store's absolute path under dir.
func timingStorePath(dir string) string {
	return filepath.Join(dir, filepath.FromSlash(mutationtiming.File))
}

// timingLoad reads dir's store, failing the test unless it read cleanly.
func timingLoad(t *testing.T, dir string) mutationtiming.History {
	t.Helper()
	h, c := mutationtiming.Load(dir)
	if c != mutationtiming.OK {
		t.Fatalf("timing store condition = %s, want ok", c)
	}
	return h
}

// TestVerifyTimingAttachedRunRecordsUnderAdapterHost is c-3 on the attached
// path: the leg's timings land under the host it ran on, and the next verify
// estimates from them.
func TestVerifyTimingAttachedRunRecordsUnderAdapterHost(t *testing.T) {
	dir := detachCmdRepo(t, "detachcmd", mutationTuning{})
	output := etaStdout(t)
	leg := &timedETALeg{
		etaLeg:  etaLeg{workers: 3, output: output},
		timings: []mutation.PackageTiming{{Package: ".", ElapsedSec: 60, Rows: 2}},
	}
	etaUseAdapters(t, mutationTuning{}, leg)

	if err := runCmd(t, Verify(), "detachcmd"); err != nil {
		t.Fatalf("verify: %v\n%s", err, output())
	}
	h := timingLoad(t, dir)
	if len(h) != 1 {
		t.Errorf("want samples under local only, got hosts %v", h)
	}
	ss := h[timingHostLocal].Packages["."]
	if len(ss) != 1 {
		t.Fatalf("want one sample for . under local, got %+v", h)
	}
	s := ss[0]
	if s.ElapsedSec != 60 || s.Mutants != 2 || s.Workers != 3 {
		t.Errorf("sample = %+v, want elapsed 60, mutants 2, workers 3", s)
	}
	if !strings.HasPrefix(s.Run, "r-") || s.At.IsZero() {
		t.Errorf("sample carries no minted run id or time: %+v", s)
	}

	first := len(output())
	if err := runCmd(t, Verify(), "detachcmd", "--full"); err != nil {
		t.Fatalf("second verify: %v\n%s", err, output())
	}
	next := output()[first:]
	if !strings.Contains(next, "ETA ~5m  basis: local, per-package history, 1 prior run\n") {
		t.Errorf("the next verify did not estimate from the recorded run:\n%s", next)
	}
}

// TestVerifyTimingAttachedReadsTheGremlinsAdapter: a real gremlins leg is read
// through its Timings field, under its remote host with its own --workers; a
// leg that measured nothing records nothing — not even an empty store.
func TestVerifyTimingAttachedReadsTheGremlinsAdapter(t *testing.T) {
	t.Run("nothing measured", func(t *testing.T) {
		dir := t.TempDir()
		recordAttachedTimings(dir, []mutation.Adapter{&etaLeg{workers: 2}, &mutation.Gremlins{ProjectRoot: dir}})
		if _, err := os.Stat(timingStorePath(dir)); !os.IsNotExist(err) {
			t.Errorf("a run with no timings touched the store: %v", err)
		}
	})
	t.Run("remote gremlins", func(t *testing.T) {
		dir := t.TempDir()
		g := &mutation.Gremlins{
			ProjectRoot: dir,
			Remote:      &remote.Target{Host: "helicon", Cores: 12},
			Timings:     []mutation.PackageTiming{{Package: "./internal/x", ElapsedSec: 30, Rows: 9}},
		}
		recordAttachedTimings(dir, []mutation.Adapter{g, &etaLeg{workers: 2}})
		h := timingLoad(t, dir)
		if _, ok := h[timingHostLocal]; ok {
			t.Errorf("a timing-less leg recorded under local: %+v", h[timingHostLocal])
		}
		ss := h["helicon"].Packages["./internal/x"]
		if len(ss) != 1 {
			t.Fatalf("want one helicon sample, got %+v", h)
		}
		if s := ss[0]; s.ElapsedSec != 30 || s.Mutants != 9 || s.Workers != g.EffectiveWorkers() || s.Workers != 6 {
			t.Errorf("sample = %+v, want elapsed 30, mutants 9, workers 6", s)
		}
	})
}

// timingPayload is a gremlins report for a.go: rows rows of status, over
// elapsed seconds.
func timingPayload(elapsed float64, rows int, status string) string {
	muts := make([]string, rows)
	for i := range muts {
		muts[i] = fmt.Sprintf(`{"line": 3, "column": %d, "type": "CONDITIONALS_NEGATION", "status": %q}`, i+1, status)
	}
	return fmt.Sprintf(`{
  "go_module": "example.com/x",
  "elapsed_time": %g,
  "files": [{"file_name": "a.go", "mutations": [%s]}]
}`, elapsed, strings.Join(muts, ", "))
}

// timingRun is the detached run the collect tests record: r-7 on helicon at
// 5 workers.
func timingRun(phaseID string) localstore.DetachedRun {
	return localstore.DetachedRun{
		Phase: phaseID, RunID: "r-7", Host: "helicon", Workdir: "/srv/x",
		RunDir: ".dross-runs/r-7", DispatchedAt: time.Now().UTC(), State: "running",
		Workers: 5,
	}
}

// timingCollectRepo is collectRepo with rec as the recorded run, a fetch that
// drops payload for every package, and today's grant pointing at anachryon
// with 12 cores — 6 workers, not the record's. It returns the repo dir and the
// gremlins adapter the collect will use.
func timingCollectRepo(t *testing.T, phaseID string, rec localstore.DetachedRun, payload string) (string, *mutation.Gremlins) {
	t.Helper()
	dir := collectRepo(t, phaseID)
	root := filepath.Join(dir, RootDirName)
	if _, err := localstore.ClearDetachedRun(root, dir, phaseID); err != nil {
		t.Fatal(err)
	}
	if err := recordDetachedRun(root, dir, rec); err != nil {
		t.Fatal(err)
	}

	g := &mutation.Gremlins{ProjectRoot: dir, Remote: &remote.Target{Host: "anachryon", Workdir: "/srv/x", Cores: 12}}
	prevAdapters := configuredAdaptersFn
	t.Cleanup(func() { configuredAdaptersFn = prevAdapters })
	configuredAdaptersFn = func(*project.Project, string, bool, string, remote.WaitPolicy) ([]mutation.Adapter, mutationTuning, error) {
		return []mutation.Adapter{g}, mutationTuning{}, nil
	}

	prevFetch := detachFetchReports
	t.Cleanup(func() { detachFetchReports = prevFetch })
	detachFetchReports = func(_ remote.Target, localRoot string, steps []mutation.PackageStep) error {
		for _, s := range steps {
			p := filepath.Join(localRoot, s.ReportRel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte(payload), 0o644); err != nil {
				return err
			}
		}
		return nil
	}
	return dir, g
}

// TestVerifyTimingCollectRecordsUnderTheRecordedRun is c-3 at collect: the
// sample lands under the record's host, run id and workers — never today's
// grant — and the next estimate for that host reads it back.
func TestVerifyTimingCollectRecordsUnderTheRecordedRun(t *testing.T) {
	const id = "collect"
	dir, g := timingCollectRepo(t, id, timingRun(id), timingPayload(120, 240, "KILLED"))
	if g.EffectiveWorkers() == 5 {
		t.Fatal("fixture: today's grant must not carry the record's worker count")
	}

	if err := collectDetached(id); err != nil {
		t.Fatalf("collect: %v", err)
	}
	h := timingLoad(t, dir)
	if len(h) != 1 {
		t.Errorf("want samples under helicon only, got hosts %v", h)
	}
	ss := h["helicon"].Packages["."]
	if len(ss) != 1 {
		t.Fatalf("want one helicon sample for ., got %+v", h)
	}
	if s := ss[0]; s.Run != "r-7" || s.ElapsedSec != 120 || s.Mutants != 240 || s.Workers != 5 {
		t.Errorf("sample = %+v, want run r-7, elapsed 120, mutants 240, workers 5", s)
	}

	next := &mutation.Gremlins{ProjectRoot: dir, Remote: &remote.Target{Host: "helicon", Cores: 10}}
	e, ok := buildGremlinsETA(dir, []string{"a.go"}, []mutation.Adapter{next})
	if !ok {
		t.Fatal("no estimate for the next helicon run")
	}
	if got := e.Block.Render(); !strings.Contains(got, "basis: helicon, per-package history, 1 prior run\n") {
		t.Errorf("the next helicon block does not read the collected run:\n%s", got)
	}
}

// TestVerifyTimingCollectTwiceRecordsOnce is c-9: the same run collected again
// adds no second sample to any package.
func TestVerifyTimingCollectTwiceRecordsOnce(t *testing.T) {
	const id = "collect"
	rec := timingRun(id)
	dir, _ := timingCollectRepo(t, id, rec, timingPayload(120, 240, "KILLED"))
	writeScopeFile(t, dir, "sub/c.go", "package sub\n\nfunc C() bool { return 2 > 1 }\n")
	mustGit(t, dir, "add", "sub/c.go")
	mustGit(t, dir, "commit", "-qam", "phase edits sub/c.go")
	if err := runCmd(t, Changes(), "record", id, "t-2", "--files", "sub/c.go"); err != nil {
		t.Fatal(err)
	}

	if err := collectDetached(id); err != nil {
		t.Fatalf("first collect: %v", err)
	}
	if err := recordDetachedRun(filepath.Join(dir, RootDirName), dir, rec); err != nil {
		t.Fatal(err)
	}
	if err := collectDetached(id); err != nil {
		t.Fatalf("second collect: %v", err)
	}

	pkgs := timingLoad(t, dir)["helicon"].Packages
	for _, p := range []string{".", "./sub"} {
		if n := len(pkgs[p]); n != 1 {
			t.Errorf("%s has %d samples after collecting r-7 twice, want 1", p, n)
		}
	}
}

// TestVerifyTimingFailedCollectRecordsNothing: a run refused as failed records
// no sample, even though its reports parsed and timed — a run that measured
// nothing must not become a rate.
func TestVerifyTimingFailedCollectRecordsNothing(t *testing.T) {
	const id = "collect"
	dir, g := timingCollectRepo(t, id, timingRun(id), timingPayload(120, 4, "NOT COVERED"))
	stubStatus(t, remote.RunStatus{DirExists: true, State: "finished", HasExit: true, ExitCode: 1}, nil)

	err := collectDetached(id)
	if got := exitCodeOf(err); got != exitResultsFailed {
		t.Fatalf("exit code = %d (%v), want %d", got, err, exitResultsFailed)
	}
	if len(g.Timings) == 0 {
		t.Fatal("fixture: the refused run's reports produced no timings, so this test proves nothing")
	}
	if _, err := os.Stat(timingStorePath(dir)); !os.IsNotExist(err) {
		t.Errorf("a refused run touched the timing store: %v", err)
	}
}

// timingCollectOutcome is what a collect left behind, for comparison across
// a writable and an unwritable store.
type timingCollectOutcome struct {
	err        string
	killed     int
	cleared    bool
	notes      int
	storeNotes int
}

// timingCollectWith collects r-7 after breakStore (nil: leave the store
// writable) and reports what the collect did.
func timingCollectWith(t *testing.T, breakStore func(t *testing.T, dir string)) timingCollectOutcome {
	t.Helper()
	const id = "collect"
	dir, _ := timingCollectRepo(t, id, timingRun(id), timingPayload(120, 240, "KILLED"))
	root := filepath.Join(dir, RootDirName)
	if breakStore != nil {
		breakStore(t, dir)
	}

	var err error
	out := captureStdout(t, func() { err = collectDetached(id) })
	o := timingCollectOutcome{err: fmt.Sprint(err)}
	for _, n := range noteLines(out) {
		o.notes++
		if strings.Contains(n, mutationtiming.File) {
			o.storeNotes++
		}
	}
	testsPath, _ := verify.FilePaths(root, id)
	raw, rerr := os.ReadFile(testsPath)
	if rerr != nil {
		t.Fatalf("tests.json was not written: %v\n%s", rerr, out)
	}
	var tests verify.Tests
	if jerr := json.Unmarshal(raw, &tests); jerr != nil {
		t.Fatal(jerr)
	}
	if len(tests.Languages) == 1 && tests.Languages[0].Mutation != nil {
		o.killed = tests.Languages[0].Mutation.Killed
	}
	rec, ferr := findDetachedRun(root, dir, id)
	if ferr != nil {
		t.Fatal(ferr)
	}
	o.cleared = rec == nil
	return o
}

// TestVerifyTimingUnwritableStoreIsOneNote is c-6 at collect: a store that
// cannot be written is one note naming it, and the collect's exit, tests.json
// and record clearing are what they are with a writable one.
func TestVerifyTimingUnwritableStoreIsOneNote(t *testing.T) {
	var base timingCollectOutcome
	t.Run("writable", func(t *testing.T) {
		base = timingCollectWith(t, nil)
		if base.storeNotes != 0 || !base.cleared || base.killed == 0 || base.err != "<nil>" {
			t.Fatalf("baseline collect = %+v, want a clean collect with no store note", base)
		}
	})

	cases := []struct {
		name       string
		breakStore func(t *testing.T, dir string)
	}{
		{"newer version", func(t *testing.T, dir string) {
			mustWrite(t, timingStorePath(dir), `{"version": 99, "hosts": {}}`)
		}},
		{"path is a directory", func(t *testing.T, dir string) {
			if err := os.MkdirAll(timingStorePath(dir), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"read-only .dross", func(t *testing.T, dir string) {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				t.Skip("directory permissions are not enforced here")
			}
			d := filepath.Join(dir, RootDirName)
			if err := os.Chmod(d, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(d, 0o755) })
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := timingCollectWith(t, c.breakStore)
			if got.storeNotes != 1 {
				t.Errorf("want one note naming %s, got %d", mutationtiming.File, got.storeNotes)
			}
			if got.notes != base.notes+1 {
				t.Errorf("printed %d notes, want the baseline's %d plus one", got.notes, base.notes)
			}
			if got.err != base.err || got.killed != base.killed || got.cleared != base.cleared {
				t.Errorf("collect = %+v with an unwritable store, %+v with a writable one", got, base)
			}
		})
	}
}
