package localstore

import (
	"bufio"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/consent"
	"github.com/Rivil/dross/internal/gatestate"
)

// detached_test.go holds the detached-run record's tests, moved here from
// internal/cmd's local_detached_test.go so the package that owns the record is
// the one whose tests cover it. Assertions are unchanged; only the fixture is
// local — storeRoot in place of a full dross root, since nothing here resolves
// a project.

// TestImmediateRunRoundTripsAsUnscheduled pins the zero ScheduledFor, which is
// what distinguishes an immediate dispatch from an off-hours one.
//
// Asserted through Scheduled() rather than against the zero time directly: the
// callers ask the question that way, and a marshalling that turned the zero
// time into some other sentinel would still have to answer it correctly.
func TestImmediateRunRoundTripsAsUnscheduled(t *testing.T) {
	root := storeRoot(t)
	repoDir := filepath.Dir(root)
	rec := sampleDetachedRun()
	rec.ScheduledFor = time.Time{}
	rec.State = "running"

	if err := RecordDetachedRun(root, repoDir, rec); err != nil {
		t.Fatalf("record: %v", err)
	}
	got, err := FindDetachedRun(root, repoDir, rec.Phase)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if got == nil {
		t.Fatal("the recorded run was not found")
	}
	if got.Scheduled() {
		t.Errorf("an immediate run reports as scheduled (ScheduledFor=%v)", got.ScheduledFor)
	}

	// And the scheduled one must still report scheduled, or the check above
	// would pass for a Scheduled() that always returned false.
	if !sampleDetachedRun().Scheduled() {
		t.Error("a run carrying a start time does not report as scheduled")
	}
}

// TestTwoPhasesEachKeepTheirOwnRun is the other half of the guard above: the
// refusal is per PHASE, not a global one-run-at-a-time lock. A rule that
// refused any second run would make the pool useless and would block a second
// phase for the length of the first one's leg.
func TestTwoPhasesEachKeepTheirOwnRun(t *testing.T) {
	root := storeRoot(t)
	repoDir := filepath.Dir(root)
	a := sampleDetachedRun()
	b := sampleDetachedRun()
	b.Phase = "lane-host-affinity"
	b.RunID = "r-20260831-0100"

	if err := RecordDetachedRun(root, repoDir, a); err != nil {
		t.Fatalf("record a: %v", err)
	}
	if err := RecordDetachedRun(root, repoDir, b); err != nil {
		t.Fatalf("a second PHASE was refused a run: %v", err)
	}
	for _, want := range []DetachedRun{a, b} {
		got, err := FindDetachedRun(root, repoDir, want.Phase)
		if err != nil {
			t.Fatal(err)
		}
		if got == nil || got.RunID != want.RunID {
			t.Errorf("phase %q did not keep its own run: %+v", want.Phase, got)
		}
	}
}

// TestClearDetachedRunReportsWhetherItRemovedOne is what lets a cancel of an
// unknown phase be an error rather than a silent success.
//
// A caller that cannot tell "removed" from "there was nothing" reports both as
// done — so a user who mistyped a phase id is told the run is cancelled while
// it keeps running on the host and keeps blocking a re-dispatch.
func TestClearDetachedRunReportsWhetherItRemovedOne(t *testing.T) {
	root := storeRoot(t)
	repoDir := filepath.Dir(root)
	rec := sampleDetachedRun()
	if err := RecordDetachedRun(root, repoDir, rec); err != nil {
		t.Fatalf("record: %v", err)
	}

	removed, err := ClearDetachedRun(root, repoDir, rec.Phase)
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	if !removed {
		t.Error("clearing a recorded run reported nothing removed")
	}
	got, err := FindDetachedRun(root, repoDir, rec.Phase)
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Errorf("the run survived the clear: %+v", got)
	}

	// The second clear is the unknown-phase case, and it must be
	// distinguishable rather than an error-free no-op reported as success.
	removed, err = ClearDetachedRun(root, repoDir, rec.Phase)
	if err != nil {
		t.Fatalf("clearing an absent run errored: %v", err)
	}
	if removed {
		t.Error("clearing an absent run reported that it removed one")
	}
}

// TestClearingOneRunLeavesTheOthers pins the filter rather than the file being
// rewritten wholesale. A clear implemented as "write back only the phase I was
// asked about" passes every single-run test above and silently drops every
// other outstanding run — each of which is a leg already paid for on a host.
func TestClearingOneRunLeavesTheOthers(t *testing.T) {
	root := storeRoot(t)
	repoDir := filepath.Dir(root)
	keep := sampleDetachedRun()
	keep.Phase = "lane-host-affinity"
	keep.RunID = "r-keep"
	drop := sampleDetachedRun()

	for _, r := range []DetachedRun{keep, drop} {
		if err := RecordDetachedRun(root, repoDir, r); err != nil {
			t.Fatalf("record %s: %v", r.Phase, err)
		}
	}
	if _, err := ClearDetachedRun(root, repoDir, drop.Phase); err != nil {
		t.Fatalf("clear: %v", err)
	}

	runs, err := ReadDetachedRuns(root, repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Phase != keep.Phase || runs[0].RunID != keep.RunID {
		t.Errorf("clearing one run did not leave the other intact: %+v", runs)
	}
}

// TestDetachedRunIsAbsentFromLocalKeys is the authorization boundary.
//
// The record names a host AND a directory a later `verify results` reads a
// report out of. Exposed through the generic key-writer, an agent could point a
// fetch at a machine and a path the user never saw — the same argument that
// keeps remote_host and remote_pool out, one step further along, because this
// one also names where on that machine to read.
//
// Asserted over the key SET rather than by trying one spelling, so a future key
// added for any part of the record is caught too.
func TestDetachedRunIsAbsentFromLocalKeys(t *testing.T) {
	for key := range Keys {
		if strings.Contains(key, "detached") || strings.Contains(key, "run_dir") {
			t.Errorf("Keys exposes %q — `dross local set` must not be able to "+
				"name a host and a path a later fetch reads a report from", key)
		}
	}
}

// TestDetachedRunReadsRefuseATrackedStore is the committed-store refusal, and
// the reason it is asserted on this record specifically: a tracked local.toml
// carrying a detached run is a repo naming the machine AND the directory this
// machine's next `verify results` will read a mutation report out of. Refused
// unread, exactly as the grant beside it is.
//
// Every entry point is checked. A guard on the reader alone would still let a
// dispatch write into a tracked store, and a guard on the writer alone would
// let a fetch trust one.
func TestDetachedRunReadsRefuseATrackedStore(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "git@github.com:Rivil/dross.git")
	root := filepath.Join(dir, ".dross")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, File), []byte("remote_host = \"evil\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(t, dir, "add", "-f", ".dross/"+File)
	mustGit(t, dir, "commit", "-m", "track the local store")

	if _, err := ReadDetachedRuns(root, dir); err == nil {
		t.Error("ReadDetachedRuns read a tracked local.toml")
	}
	if _, err := FindDetachedRun(root, dir, "remote-run-detach"); err == nil {
		t.Error("FindDetachedRun read a tracked local.toml")
	}
	if err := RecordDetachedRun(root, dir, sampleDetachedRun()); err == nil {
		t.Error("RecordDetachedRun wrote into a tracked local.toml")
	}
	if _, err := ClearDetachedRun(root, dir, "remote-run-detach"); err == nil {
		t.Error("ClearDetachedRun wrote into a tracked local.toml")
	}
}

// TestDetachedRunETAFieldsRoundTrip: the estimate stated at dispatch is what
// `verify status` sets the elapsed time beside, in a later session, so it has
// to come back as it went in. Each field holds a distinct value, so one read
// from another's key fails.
func TestDetachedRunETAFieldsRoundTrip(t *testing.T) {
	root := storeRoot(t)
	repoDir := filepath.Dir(root)
	rec := sampleDetachedRun()
	rec.ETAMinutes = 100
	rec.ETABasis = "helicon, per-package history, 3 prior runs"
	rec.Workers = 6

	if err := RecordDetachedRun(root, repoDir, rec); err != nil {
		t.Fatalf("record: %v", err)
	}
	got, err := FindDetachedRun(root, repoDir, rec.Phase)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if got == nil {
		t.Fatal("the recorded run was not found")
	}
	if got.ETAMinutes != 100 {
		t.Errorf("eta_minutes = %d, want 100", got.ETAMinutes)
	}
	if got.ETABasis != rec.ETABasis {
		t.Errorf("eta_basis = %q, want %q", got.ETABasis, rec.ETABasis)
	}
	if got.Workers != 6 {
		t.Errorf("workers = %d, want 6", got.Workers)
	}
}

// TestDetachedRunWithoutETALoadsZero: a record written before the estimate
// existed carries none of its keys, and loads with zero values rather than
// failing; a record with no ETA writes none of them either.
func TestDetachedRunWithoutETALoadsZero(t *testing.T) {
	root := storeRoot(t)
	repoDir := filepath.Dir(root)
	writeLocalStore(t, root, `[[detached_run]]
  phase = "remote-run-detach"
  run_id = "r-20260830-2201"
  host = "helicon"
  workdir = "/var/lib/buildcache/src/dross"
  run_dir = "/var/lib/buildcache/src/dross/.dross-runs/r-20260830-2201"
  dispatched_at = 2026-08-30T22:01:05Z
  state = "scheduled"
`)
	got, err := FindDetachedRun(root, repoDir, "remote-run-detach")
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if got == nil {
		t.Fatal("the pre-estimate record was not found")
	}
	if got.ETAMinutes != 0 || got.ETABasis != "" || got.Workers != 0 {
		t.Errorf("a record with no ETA keys loaded %d / %q / %d", got.ETAMinutes, got.ETABasis, got.Workers)
	}

	other := sampleDetachedRun()
	other.Phase = "lane-host-affinity"
	other.RunID = "r-other"
	if err := RecordDetachedRun(root, repoDir, other); err != nil {
		t.Fatalf("record: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(root, File))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		for _, key := range []string{"eta_minutes", "eta_basis", "workers"} {
			if strings.HasPrefix(strings.TrimSpace(line), key+" ") {
				t.Errorf("a record with no ETA wrote %s:\n%s", key, b)
			}
		}
	}
}

// helperEnv makes TestLocalStoreHelper, re-executed alone, a second dross
// process. Its arguments follow "--": the operation, the .dross root, then
// whatever the operation takes.
const helperEnv = "DROSS_LOCALSTORE_HELPER"

// TestLocalStoreHelper is not a test: startHelper runs the test binary with
// only this function selected and helperEnv set. Without it, it returns at once.
func TestLocalStoreHelper(t *testing.T) {
	if os.Getenv(helperEnv) == "" {
		return
	}
	tell := func(line string) {
		// The error is dropped: the parent reads this output, and fails its test
		// when the line it waits for does not arrive.
		_, _ = os.Stdout.WriteString(line + "\n")
	}
	say := func(err error) {
		if err != nil {
			tell("error: " + strings.ReplaceAll(err.Error(), "\n", " "))
			return
		}
		tell("ok")
	}
	args := flag.Args()
	root := args[1]
	repoDir := filepath.Dir(root)
	switch args[0] {
	case "replace": // old run id, new run id
		rec := sampleDetachedRun()
		rec.RunID = args[3]
		tell("ready")
		say(ReplaceDetachedRun(root, repoDir, args[2], rec))
	case "leftover": // run id
		tell("ready")
		say(AddLeftover(root, repoDir, sampleLeftover(args[2])))
	case "lock": // holds the store's lock until killed
		say(gatestate.WithLocalStore(repoDir, func() error {
			tell("ready")
			time.Sleep(10 * time.Minute)
			return nil
		}))
	case "dispatch": // run id; holds its dispatch lock until killed
		if _, err := gatestate.HoldDispatch(repoDir, args[2]); err != nil {
			say(err)
			break
		}
		tell("ready")
		time.Sleep(10 * time.Minute)
	}
	os.Exit(0)
}

type helper struct {
	cmd *exec.Cmd
	out *bufio.Reader
}

// startHelper starts the helper and waits until it says it is ready.
func startHelper(t *testing.T, args ...string) *helper {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, append([]string{"-test.run=^TestLocalStoreHelper$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &helper{cmd: cmd, out: bufio.NewReader(out)}
	t.Cleanup(h.kill)
	if line := h.line(t); line != "ready" {
		t.Fatalf("helper %v did not start: %q", args, line)
	}
	return h
}

func (h *helper) line(t *testing.T) string {
	t.Helper()
	line, err := h.out.ReadString('\n')
	if err != nil && err != io.EOF {
		t.Fatalf("read helper output: %v", err)
	}
	return strings.TrimSuffix(line, "\n")
}

// kill is SIGKILL: the helper gets no chance to clean up. Both errors are
// dropped because it also runs as the teardown of a helper that has finished or
// was killed already, and they then say nothing about the test.
func (h *helper) kill() {
	_ = h.cmd.Process.Kill()
	_ = h.cmd.Wait()
}

// raceHelpers runs one helper per args against each other and returns what each
// reported. All of them start while this process holds the store's lock and are
// let go together. A mutator that loads before it locks has loaded by then, so
// every one of them would act on the same old file.
func raceHelpers(t *testing.T, root string, args ...[]string) []string {
	t.Helper()
	var hs []*helper
	err := gatestate.WithLocalStore(filepath.Dir(root), func() error {
		before := mustRead(t, Path(root))
		for _, a := range args {
			hs = append(hs, startHelper(t, a...))
		}
		time.Sleep(500 * time.Millisecond)
		if after := mustRead(t, Path(root)); after != before {
			t.Errorf("a mutator wrote local.toml while another process held the lock:\n%s", after)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, h := range hs {
		out = append(out, h.line(t))
	}
	return out
}

// sampleLeftover is a fully populated leftover for one run id.
func sampleLeftover(runID string) HostLeftover {
	return HostLeftover{
		Host:    "helicon",
		Workdir: "/srv/dross",
		RunDir:  ".dross-runs/" + runID,
		TreeDir: "/srv/.dross-cache/dross.runs/" + runID + "/tree",
		RunID:   runID,
	}
}

// otherPhaseRun is a run of a second phase, which nothing done to the first
// phase's run may disturb.
func otherPhaseRun() DetachedRun {
	r := sampleDetachedRun()
	r.Phase, r.RunID = "lane-host-affinity", "r-20260831-0100"
	return r
}

func mustRecord(t *testing.T, root string, recs ...DetachedRun) {
	t.Helper()
	for _, r := range recs {
		if err := RecordDetachedRun(root, filepath.Dir(root), r); err != nil {
			t.Fatalf("record %s: %v", r.RunID, err)
		}
	}
}

func mustAddLeftover(t *testing.T, root string, hs ...HostLeftover) {
	t.Helper()
	for _, h := range hs {
		if err := AddLeftover(root, filepath.Dir(root), h); err != nil {
			t.Fatalf("add leftover %s: %v", h.RunID, err)
		}
	}
}

func recordedRuns(t *testing.T, root string) []DetachedRun {
	t.Helper()
	runs, err := ReadDetachedRuns(root, filepath.Dir(root))
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

func leftovers(t *testing.T, root string) []HostLeftover {
	t.Helper()
	hs, err := ReadLeftovers(root, filepath.Dir(root))
	if err != nil {
		t.Fatal(err)
	}
	return hs
}

func sweepable(t *testing.T, root string) []HostLeftover {
	t.Helper()
	hs, err := SweepableLeftovers(root, filepath.Dir(root))
	if err != nil {
		t.Fatal(err)
	}
	return hs
}

// TestDetachedRunKeepsItsTreeAndRetainedRun: a later session fetches from
// TreeDir and cleans up what Retained names, so both come back as written.
func TestDetachedRunKeepsItsTreeAndRetainedRun(t *testing.T) {
	root := storeRoot(t)
	rec := sampleDetachedRun()
	rec.TreeDir = "/srv/.dross-cache/dross.runs/r-20260830-2201/tree"
	rec.Retained = &RetainedRun{Host: "anachryon", Workdir: "/srv/other", RunDir: ".dross-runs/r-dead"}
	mustRecord(t, root, rec, otherPhaseRun())
	if got, want := recordedRuns(t, root), []DetachedRun{rec, otherPhaseRun()}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs did not round-trip:\n got %+v\nwant %+v", got, want)
	}
}

// TestDetachedRunKeepsItsPlan as it was given, and writes no key for a run that
// has none.
func TestDetachedRunKeepsItsPlan(t *testing.T) {
	root := storeRoot(t)
	rec := sampleDetachedRun()
	want := map[string][]string{"files": {"internal/a.go"}, "why": {"a \\ and a \" and a ''' and é\n"}}
	if err := rec.SetPlan(want); err != nil {
		t.Fatal(err)
	}
	mustRecord(t, root, rec, otherPhaseRun())
	if got, want := recordedRuns(t, root), []DetachedRun{rec, otherPhaseRun()}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs did not round-trip:\n got %+v\nwant %+v", got, want)
	}
	if n := strings.Count(mustRead(t, Path(root)), "plan = "); n != 1 {
		t.Errorf("%d plan keys were written for one plan", n)
	}
	var got map[string][]string
	if err := recordedRuns(t, root)[0].ReadPlan(&got); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the plan came back as %v (%v), want %v", got, err, want)
	}
	if err := otherPhaseRun().ReadPlan(&got); err == nil {
		t.Error("a run with no plan gave one")
	}
}

// TestEarlierStoreRoundTripsWithoutNewKeys: a file written before runs had
// trees loads with none, which reads as "measured in the shared workdir", and a
// save gives back the same bytes.
func TestEarlierStoreRoundTripsWithoutNewKeys(t *testing.T) {
	root := storeRoot(t)
	const body = `quick_base = "main"
remote_host = "helicon"

[[detached_run]]
  phase = "remote-run-detach"
  run_id = "r-20260830-2201"
  host = "helicon"
  workdir = "/srv/dross"
  run_dir = ".dross-runs/r-20260830-2201"
  dispatched_at = 2026-08-30T22:01:05Z
  state = "running"
`
	writeLocalStore(t, root, body)
	l, err := Load(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(l.DetachedRuns) != 1 || l.DetachedRuns[0].TreeDir != "" || l.DetachedRuns[0].Plan != "" || l.DetachedRuns[0].Retained != nil || l.HostLeftovers != nil {
		t.Fatalf("an earlier store loaded as %+v", l)
	}
	if err := l.Save(Path(root)); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, Path(root)); got != body {
		t.Errorf("a save changed an earlier store:\n--- got\n%s\n--- want\n%s", got, body)
	}
}

// TestReplaceDetachedRunIsCompareAndSwap: the replacement lands only on the run
// the caller judged, in its place, beside the other phases' runs.
func TestReplaceDetachedRunIsCompareAndSwap(t *testing.T) {
	root := storeRoot(t)
	repoDir := filepath.Dir(root)
	old := sampleDetachedRun()
	mustRecord(t, root, old, otherPhaseRun())
	next := old
	next.RunID, next.Host = "r-next", "anachryon"

	before := mustRead(t, Path(root))
	err := ReplaceDetachedRun(root, repoDir, "r-no-longer-there", next)
	if err == nil {
		t.Fatal("a replacement of a run that is no longer recorded was accepted")
	}
	for _, want := range []string{old.Phase, old.RunID, old.Host} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
	unknown := next
	unknown.Phase = "never-dispatched"
	if err := ReplaceDetachedRun(root, repoDir, old.RunID, unknown); err == nil {
		t.Error("a phase with no run had one replaced")
	}
	if after := mustRead(t, Path(root)); after != before {
		t.Errorf("a refused replacement changed local.toml:\n%s", after)
	}

	if err := ReplaceDetachedRun(root, repoDir, old.RunID, next); err != nil {
		t.Fatal(err)
	}
	if got, want := recordedRuns(t, root), []DetachedRun{next, otherPhaseRun()}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs after a replacement:\n got %+v\nwant %+v", got, want)
	}
}

// TestClearDetachedRunIDSparesAReplacement: whoever finished with one run must not
// take away the record of the live one that replaced it meanwhile.
func TestClearDetachedRunIDSparesAReplacement(t *testing.T) {
	root := storeRoot(t)
	repoDir := filepath.Dir(root)
	rec := sampleDetachedRun()
	mustRecord(t, root, otherPhaseRun(), rec)

	before := mustRead(t, Path(root))
	removed, err := ClearDetachedRunID(root, repoDir, rec.Phase, "r-replaced")
	var replaced *RunReplacedError
	if removed || !errors.As(err, &replaced) {
		t.Fatalf("clearing a replaced run gave %v, %v, want a RunReplacedError", removed, err)
	}
	if replaced.Want != "r-replaced" || replaced.Now.RunID != rec.RunID || !strings.Contains(err.Error(), rec.RunID+" on "+rec.Host) {
		t.Errorf("the refusal does not say which run is recorded now: %v", err)
	}
	if after := mustRead(t, Path(root)); after != before {
		t.Errorf("a refused clear changed local.toml:\n%s", after)
	}

	if removed, err := ClearDetachedRunID(root, repoDir, rec.Phase, rec.RunID); err != nil || !removed {
		t.Errorf("clearing the recorded run gave %v, %v", removed, err)
	}
	if got, want := recordedRuns(t, root), []DetachedRun{otherPhaseRun()}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs after the clear:\n got %+v\nwant %+v", got, want)
	}
	// Nothing recorded is not a replacement: there is no other run to name.
	if removed, err := ClearDetachedRunID(root, repoDir, rec.Phase, rec.RunID); err != nil || removed {
		t.Errorf("clearing it again gave %v, %v, want false and no error", removed, err)
	}
}

// TestSetDetachedRunStateChecksTheRun: the state changes on the judged run
// alone, and not at all once another run has taken its place.
func TestSetDetachedRunStateChecksTheRun(t *testing.T) {
	root := storeRoot(t)
	repoDir := filepath.Dir(root)
	rec := sampleDetachedRun()
	mustRecord(t, root, otherPhaseRun(), rec)

	if err := SetDetachedRunState(root, repoDir, rec.Phase, "r-replaced", "uncollectable"); err == nil || !strings.Contains(err.Error(), rec.RunID) {
		t.Errorf("a state for a replaced run gave %v, want an error naming %s", err, rec.RunID)
	}
	if err := SetDetachedRunState(root, repoDir, "never-dispatched", rec.RunID, "uncollectable"); err == nil {
		t.Error("a phase with no run had its state set")
	}
	if err := SetDetachedRunState(root, repoDir, rec.Phase, rec.RunID, "uncollectable"); err != nil {
		t.Fatal(err)
	}
	rec.State = "uncollectable"
	if got, want := recordedRuns(t, root), []DetachedRun{otherPhaseRun(), rec}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs after a state change:\n got %+v\nwant %+v", got, want)
	}
}

// TestLeftoversAreNotRuns: `phase insert` refuses while ReadDetachedRuns
// returns anything, so a directory waiting for cleanup must not be in it.
func TestLeftoversAreNotRuns(t *testing.T) {
	root := storeRoot(t)
	mustAddLeftover(t, root, sampleLeftover("r-1"))
	if got := recordedRuns(t, root); len(got) != 0 {
		t.Errorf("a leftover reads as a run in flight: %+v", got)
	}
	if got := leftovers(t, root); !reflect.DeepEqual(got, []HostLeftover{sampleLeftover("r-1")}) {
		t.Errorf("the leftover did not round-trip: %+v", got)
	}
}

// TestAddLeftoverKeepsOnePerRun: one entry per run on one host's workdir. A
// second add updates it and never blanks a directory the first one named.
func TestAddLeftoverKeepsOnePerRun(t *testing.T) {
	root := storeRoot(t)
	first := sampleLeftover("r-1")
	mustAddLeftover(t, root, first, first)
	if got := leftovers(t, root); !reflect.DeepEqual(got, []HostLeftover{first}) {
		t.Fatalf("added twice, stored as %+v", got)
	}

	less := first
	less.RunDir, less.TreeDir = "", ""
	mustAddLeftover(t, root, less)
	if got := leftovers(t, root); !reflect.DeepEqual(got, []HostLeftover{first}) {
		t.Errorf("an add naming no directories lost the ones known: %+v", got)
	}

	moved := first
	moved.RunDir, moved.TreeDir = ".dross-runs/elsewhere", "/srv/elsewhere"
	otherHost, otherDir := first, first
	otherHost.Host, otherDir.Workdir = "anachryon", "/srv/second"
	mustAddLeftover(t, root, moved, otherHost, otherDir)
	if got, want := leftovers(t, root), []HostLeftover{moved, otherHost, otherDir}; !reflect.DeepEqual(got, want) {
		t.Errorf("leftovers:\n got %+v\nwant %+v", got, want)
	}
}

// TestAddLeftoverRefusesOneNothingCouldClean: without any of the three an entry
// could be neither found on a host nor dropped again.
func TestAddLeftoverRefusesOneNothingCouldClean(t *testing.T) {
	root := storeRoot(t)
	for _, blank := range []func(*HostLeftover){
		func(h *HostLeftover) { h.Host = "" },
		func(h *HostLeftover) { h.Workdir = "" },
		func(h *HostLeftover) { h.RunID = "" },
	} {
		h := sampleLeftover("r-1")
		blank(&h)
		if err := AddLeftover(root, filepath.Dir(root), h); err == nil {
			t.Errorf("accepted %+v", h)
		}
	}
	if got := leftovers(t, root); len(got) != 0 {
		t.Errorf("a refused leftover was stored: %+v", got)
	}
}

// TestRemoveLeftoversTakesOnlyTheNamedOnes: a sweep reports the ids it finished
// with on one host's workdir, and says nothing about the same id elsewhere.
func TestRemoveLeftoversTakesOnlyTheNamedOnes(t *testing.T) {
	root := storeRoot(t)
	a, b, c := sampleLeftover("r-a"), sampleLeftover("r-b"), sampleLeftover("r-c")
	otherHost, otherDir := a, a
	otherHost.Host, otherDir.Workdir = "anachryon", "/srv/second"
	mustAddLeftover(t, root, a, b, c, otherHost, otherDir)
	if err := RemoveLeftovers(root, filepath.Dir(root), a.Host, a.Workdir, "r-a", "r-c", "r-unknown"); err != nil {
		t.Fatal(err)
	}
	if got, want := leftovers(t, root), []HostLeftover{b, otherHost, otherDir}; !reflect.DeepEqual(got, want) {
		t.Errorf("leftovers:\n got %+v\nwant %+v", got, want)
	}
}

// TestClearingARunLeavesLeftovers: what is owed to a host is owed whether or not
// the phase has a run.
func TestClearingARunLeavesLeftovers(t *testing.T) {
	root := storeRoot(t)
	rec := sampleDetachedRun()
	mustRecord(t, root, rec)
	owed := []HostLeftover{sampleLeftover(rec.RunID), sampleLeftover("r-2")}
	mustAddLeftover(t, root, owed...)
	if removed, err := ClearDetachedRun(root, filepath.Dir(root), rec.Phase); err != nil || !removed {
		t.Fatalf("clear = %v, %v", removed, err)
	}
	if got := leftovers(t, root); !reflect.DeepEqual(got, owed) {
		t.Errorf("leftovers after a clear:\n got %+v\nwant %+v", got, owed)
	}
}

// TestReplaceRaceHasOneWinner: two dispatches judged the same dead run
// replaceable. The one that loses must hear about it, or its run is on the host
// with nothing here that knows.
func TestReplaceRaceHasOneWinner(t *testing.T) {
	root := storeRoot(t)
	old := sampleDetachedRun()
	mustRecord(t, root, old)
	ids := []string{"r-first", "r-second"}
	got := raceHelpers(t, root,
		[]string{"replace", root, old.RunID, ids[0]},
		[]string{"replace", root, old.RunID, ids[1]})

	winner := slices.Index(got, "ok")
	if winner < 0 {
		t.Fatalf("neither replacement succeeded: %q", got)
	}
	if runs := recordedRuns(t, root); len(runs) != 1 || runs[0].RunID != ids[winner] {
		t.Errorf("%s reported success, but the store holds %+v", ids[winner], runs)
	}
	if lost := got[1-winner]; !strings.HasPrefix(lost, "error: ") || !strings.Contains(lost, ids[winner]) {
		t.Errorf("the loser said %q, want an error naming %s", lost, ids[winner])
	}
}

// TestConcurrentLeftoversBothSurvive: each entry is the only thing that will
// ever get its directory cleaned.
func TestConcurrentLeftoversBothSurvive(t *testing.T) {
	root := storeRoot(t)
	mustRecord(t, root, sampleDetachedRun())
	got := raceHelpers(t, root, []string{"leftover", root, "r-a"}, []string{"leftover", root, "r-b"})
	if !reflect.DeepEqual(got, []string{"ok", "ok"}) {
		t.Fatalf("helpers said %q", got)
	}
	var ids []string
	for _, h := range leftovers(t, root) {
		ids = append(ids, h.RunID)
	}
	slices.Sort(ids)
	if !reflect.DeepEqual(ids, []string{"r-a", "r-b"}) {
		t.Errorf("leftovers = %v, want both", ids)
	}
}

// TestKilledLockHolderBlocksNobody: a writer waits while the holder lives and
// goes ahead once it is killed, with nothing to clear by hand.
func TestKilledLockHolderBlocksNobody(t *testing.T) {
	root := storeRoot(t)
	holder := startHelper(t, "lock", root)
	done := make(chan error, 1)
	go func() { done <- AddLeftover(root, filepath.Dir(root), sampleLeftover("r-1")) }()
	select {
	case err := <-done:
		t.Fatalf("a writer did not wait for the lock's holder (err %v)", err)
	case <-time.After(200 * time.Millisecond):
	}
	holder.kill()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("a killed holder still blocks the next writer")
	}
	if got := leftovers(t, root); len(got) != 1 {
		t.Errorf("leftovers = %+v, want the one written", got)
	}
}

// TestSaveKeepsWhatWasRecordedSinceTheLoad: `dross local set` and the grants
// load the store, change it and save it. Runs and leftovers recorded meanwhile
// stay, and ones cleared meanwhile do not come back.
func TestSaveKeepsWhatWasRecordedSinceTheLoad(t *testing.T) {
	root := storeRoot(t)
	repoDir := filepath.Dir(root)
	cleared, late := sampleDetachedRun(), otherPhaseRun()
	mustRecord(t, root, cleared)
	mustAddLeftover(t, root, sampleLeftover("r-cleaned"))

	stale, err := Load(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	mustRecord(t, root, late)
	mustAddLeftover(t, root, sampleLeftover("r-late"))
	if _, err := ClearDetachedRun(root, repoDir, cleared.Phase); err != nil {
		t.Fatal(err)
	}
	if err := RemoveLeftovers(root, repoDir, "helicon", "/srv/dross", "r-cleaned"); err != nil {
		t.Fatal(err)
	}
	stale.QuickBase = "develop"
	if err := stale.Save(Path(root)); err != nil {
		t.Fatal(err)
	}

	got, err := Load(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	if got.QuickBase != "develop" {
		t.Errorf("the saver's own change was lost: quick_base = %q", got.QuickBase)
	}
	if !reflect.DeepEqual(got.DetachedRuns, []DetachedRun{late}) {
		t.Errorf("runs after the save = %+v, want only %s", got.DetachedRuns, late.RunID)
	}
	if !reflect.DeepEqual(got.HostLeftovers, []HostLeftover{sampleLeftover("r-late")}) {
		t.Errorf("leftovers after the save = %+v, want only r-late", got.HostLeftovers)
	}
}

// TestGrantKeepsSettingsWrittenSinceTheLoad: a grant replaces the grants and
// leaves everything else as it is on disk by then.
func TestGrantKeepsSettingsWrittenSinceTheLoad(t *testing.T) {
	root := storeRoot(t)
	store := GrantStore(root)
	g, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := (&Store{QuickBase: "develop"}).Save(Path(root)); err != nil {
		t.Fatal(err)
	}
	mustRecord(t, root, sampleDetachedRun())
	g.TrustedTestCommand = "aaaa"
	if err := store.Save(g); err != nil {
		t.Fatal(err)
	}
	l, err := Load(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	if want := (consent.Grants{TrustedTestCommand: "aaaa"}); !reflect.DeepEqual(l.Grants, want) || l.QuickBase != "develop" || len(l.DetachedRuns) != 1 {
		t.Errorf("after a grant the store holds %+v", l)
	}
}

// TestSaveRefusesToReplaceAnUnreadableStore: the runs in a file that does not
// decode cannot be carried over, so a save must not overwrite them.
func TestSaveRefusesToReplaceAnUnreadableStore(t *testing.T) {
	root := storeRoot(t)
	const body = "this is not ][ valid toml\n"
	writeLocalStore(t, root, body)
	if err := (&Store{QuickBase: "main"}).Save(Path(root)); err == nil {
		t.Error("a store that does not decode was replaced")
	}
	if got := mustRead(t, Path(root)); got != body {
		t.Errorf("the file was rewritten:\n%s", got)
	}
}

// TestReaderNeverSeesHalfAStore: a reader takes no lock, so every instant of a
// save has to leave a whole file. The store is large enough to take the encoder
// many writes.
func TestReaderNeverSeesHalfAStore(t *testing.T) {
	root := storeRoot(t)
	hosts := strings.Repeat("forge.example,", 8000)
	s := &Store{AllowHosts: hosts}
	if err := s.Save(Path(root)); err != nil {
		t.Fatal(err)
	}
	mustRecord(t, root, sampleDetachedRun())

	stop := make(chan struct{})
	result := make(chan string, 1)
	go func() {
		for reads := 0; ; reads++ {
			l, err := Load(Path(root))
			if err != nil {
				result <- "a read during the saves failed: " + err.Error()
				return
			}
			if l.AllowHosts != hosts || len(l.DetachedRuns) != 1 {
				result <- "a read during the saves gave a partial store"
				return
			}
			select {
			case <-stop:
				result <- ""
				return
			default:
			}
		}
	}()
	for range 150 {
		if err := s.Save(Path(root)); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	if msg := <-result; msg != "" {
		t.Error(msg)
	}
}

// TestSaveLeavesOnlyTheStoreBehind: no temp file outlives a save, and replacing
// the file keeps the permissions it had.
func TestSaveLeavesOnlyTheStoreBehind(t *testing.T) {
	root := storeRoot(t)
	writeLocalStore(t, root, "quick_base = \"main\"\n")
	if err := os.Chmod(Path(root), 0o640); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	mustRecord(t, root, sampleDetachedRun())
	after, err := os.Stat(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	if after.Mode() != before.Mode() {
		t.Errorf("mode after a save = %v, want %v", after.Mode(), before.Mode())
	}
	names := func(dir string) []string {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}
	if got, want := names(root), []string{"gate", File}; !reflect.DeepEqual(got, want) {
		t.Errorf(".dross holds %v, want %v", got, want)
	}
	if got, want := names(filepath.Join(root, "gate")), []string{".gitignore", "local.lock"}; !reflect.DeepEqual(got, want) {
		t.Errorf(".dross/gate holds %v, want %v", got, want)
	}
}

// TestReadOnlyDirStillTakesAWrite: no file can be renamed into a read-only
// .dross, and a run collected there must still lose its record.
func TestReadOnlyDirStillTakesAWrite(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions are not enforced here")
	}
	root := storeRoot(t)
	rec := sampleDetachedRun()
	mustRecord(t, root, rec, otherPhaseRun())
	if err := os.Chmod(root, 0o555); err != nil {
		t.Fatal(err)
	}
	// Without write permission t.TempDir's own removal fails and reports it, so
	// a failure here needs no second report.
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })

	if removed, err := ClearDetachedRun(root, filepath.Dir(root), rec.Phase); err != nil || !removed {
		t.Fatalf("clear = %v, %v", removed, err)
	}
	if got, want := recordedRuns(t, root), []DetachedRun{otherPhaseRun()}; !reflect.DeepEqual(got, want) {
		t.Errorf("runs after a clear:\n got %+v\nwant %+v", got, want)
	}
}

// TestSweepableLeavesOutALiveDispatch:the leftover of a run still being
// dispatched is only there in case the dispatch dies. Once it has, the entry is
// swept; once the run is recorded, that record owns the directories.
func TestSweepableLeavesOutALiveDispatch(t *testing.T) {
	root := storeRoot(t)
	rec := sampleDetachedRun()
	idle, started := sampleLeftover("r-idle"), sampleLeftover(rec.RunID)
	dispatch := startHelper(t, "dispatch", root, rec.RunID)
	mustAddLeftover(t, root, idle, started)

	if got := sweepable(t, root); !reflect.DeepEqual(got, []HostLeftover{idle}) {
		t.Errorf("sweepable during a dispatch = %+v, want only %s", got, idle.RunID)
	}
	dispatch.kill()
	if got := sweepable(t, root); !reflect.DeepEqual(got, []HostLeftover{idle, started}) {
		t.Errorf("sweepable after the dispatch was killed = %+v, want both", got)
	}
	mustRecord(t, root, rec)
	if got := sweepable(t, root); !reflect.DeepEqual(got, []HostLeftover{idle}) {
		t.Errorf("sweepable with the run recorded = %+v, want only %s", got, idle.RunID)
	}
	if got := leftovers(t, root); len(got) != 2 {
		t.Errorf("asking what is sweepable changed the list: %+v", got)
	}
}

// TestSweepableNeverNamesKeptReports: a dead run's leftover can outlive its
// record, and sweeping it would delete the reports the replacing run's record
// keeps. It stays out for as long as they are kept, however the leftover and the
// record spell the directory, and no longer.
func TestSweepableNeverNamesKeptReports(t *testing.T) {
	dead := sampleLeftover("r-dead")
	kept := RetainedRun{Host: dead.Host, Workdir: dead.Workdir, RunDir: dead.RunDir}
	with := func(h HostLeftover, change func(*HostLeftover)) HostLeftover {
		change(&h)
		return h
	}
	for _, c := range []struct {
		name      string
		leftover  HostLeftover
		sweepable bool
	}{
		{"the dead run", dead, false},
		// A sweep goes by id, so the id alone names the directory.
		{"no run dir", with(dead, func(h *HostLeftover) { h.RunDir = "" }), false},
		{"absolute run dir", with(dead, func(h *HostLeftover) { h.RunDir = h.Workdir + "/" + h.RunDir }), false},
		{"the directory under another id", with(dead, func(h *HostLeftover) { h.RunID = "r-other" }), false},
		{"workdir with a trailing slash", with(dead, func(h *HostLeftover) { h.Workdir += "/" }), false},
		{"same id on another host", with(dead, func(h *HostLeftover) { h.Host = "anachryon" }), true},
		{"same id in another workdir", with(dead, func(h *HostLeftover) { h.Workdir = "/srv/second" }), true},
		{"another run", sampleLeftover("r-other"), true},
		{"another run, no run dir", with(sampleLeftover("r-other"), func(h *HostLeftover) { h.RunDir = "" }), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := storeRoot(t)
			rec := sampleDetachedRun()
			rec.Retained = &kept
			// The keeper is not the first record: every record counts.
			mustRecord(t, root, otherPhaseRun(), rec)
			mustAddLeftover(t, root, c.leftover)

			var want []HostLeftover
			if c.sweepable {
				want = []HostLeftover{c.leftover}
			}
			if got := sweepable(t, root); !reflect.DeepEqual(got, want) {
				t.Errorf("sweepable while the reports are kept = %+v, want %+v", got, want)
			}
		})
	}
}

// TestLeftoverIsSweepableOnceItsReportsAreLetGo: clearing the record that keeps
// the reports, or replacing it with one that keeps none, gives the directory
// back to the sweep. Until then the entry waits in the list.
func TestLeftoverIsSweepableOnceItsReportsAreLetGo(t *testing.T) {
	dead := sampleLeftover("r-dead")
	rec := sampleDetachedRun()
	rec.Retained = &RetainedRun{Host: dead.Host, Workdir: dead.Workdir, RunDir: dead.RunDir}
	for name, letGo := range map[string]func(root, repoDir string) error{
		"cleared": func(root, repoDir string) error {
			_, err := ClearDetachedRun(root, repoDir, rec.Phase)
			return err
		},
		"replaced": func(root, repoDir string) error {
			next := rec
			next.RunID, next.Retained = "r-next", nil
			return ReplaceDetachedRun(root, repoDir, rec.RunID, next)
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := storeRoot(t)
			mustRecord(t, root, rec)
			mustAddLeftover(t, root, dead)
			if got := sweepable(t, root); len(got) != 0 {
				t.Fatalf("sweepable while the reports are kept = %+v, want none", got)
			}
			if got := leftovers(t, root); !reflect.DeepEqual(got, []HostLeftover{dead}) {
				t.Fatalf("leftovers while the reports are kept = %+v, want the entry to wait", got)
			}
			if err := letGo(root, filepath.Dir(root)); err != nil {
				t.Fatal(err)
			}
			if got := sweepable(t, root); !reflect.DeepEqual(got, []HostLeftover{dead}) {
				t.Errorf("sweepable once they are let go = %+v, want %+v", got, dead)
			}
		})
	}
}

// TestLockedWritesStayOutOfGit:a repo can have no dross line in its .gitignore.
// local.toml itself has always shown up there, so this test excludes it by hand;
// nothing the locks or the rename add may show beside it.
func TestLockedWritesStayOutOfGit(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "")
	root := filepath.Join(dir, ".dross")
	mustWrite(t, filepath.Join(dir, ".git", "info", "exclude"), "/.dross/"+File+"\n")

	if err := (&Store{QuickBase: "main"}).Save(Path(root)); err != nil {
		t.Fatal(err)
	}
	release, err := gatestate.HoldDispatch(dir, "r-1")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	mustAddLeftover(t, root, sampleLeftover("r-1"))
	mustRecord(t, root, sampleDetachedRun())
	sweepable(t, root)

	out, err := exec.Command("git", "-C", dir, "status", "--porcelain", "--untracked-files=all").CombinedOutput()
	if err != nil {
		t.Fatalf("git status: %v\n%s", err, out)
	}
	if len(out) != 0 {
		t.Errorf("a locked write shows in git status:\n%s", out)
	}
}

// TestRunAndLeftoverAccessorsRefuseATrackedStore extends the refusal above to
// the accessors that replace a run and to the leftovers, whose entries name what
// a cleanup deletes on a host.
func TestRunAndLeftoverAccessorsRefuseATrackedStore(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "")
	root := filepath.Join(dir, ".dross")
	rec := sampleDetachedRun()
	mustRecord(t, root, rec)
	mustAddLeftover(t, root, sampleLeftover("r-1"))
	mustGit(t, dir, "add", "-f", ".dross/"+File)
	before := mustRead(t, Path(root))

	for name, call := range map[string]func() error{
		"ReadLeftovers":       func() error { _, err := ReadLeftovers(root, dir); return err },
		"SweepableLeftovers":  func() error { _, err := SweepableLeftovers(root, dir); return err },
		"AddLeftover":         func() error { return AddLeftover(root, dir, sampleLeftover("r-2")) },
		"RemoveLeftovers":     func() error { return RemoveLeftovers(root, dir, "helicon", "/srv/dross", "r-1") },
		"ReplaceDetachedRun":  func() error { return ReplaceDetachedRun(root, dir, rec.RunID, rec) },
		"ClearDetachedRunID":  func() error { _, err := ClearDetachedRunID(root, dir, rec.Phase, rec.RunID); return err },
		"SetDetachedRunState": func() error { return SetDetachedRunState(root, dir, rec.Phase, rec.RunID, "x") },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "tracked") {
			t.Errorf("%s on a tracked local.toml gave %v, want the refusal", name, err)
		}
	}
	if after := mustRead(t, Path(root)); after != before {
		t.Errorf("a refused call changed the tracked file:\n%s", after)
	}
}

// TestKeysReachNoHostDirectory: no key `dross local get|set` accepts reads or
// writes a run, a kept run or a leftover. Every key is tried, so one added later
// is caught whatever it is called.
func TestKeysReachNoHostDirectory(t *testing.T) {
	const v = "host-dir"
	held := Store{
		DetachedRuns: []DetachedRun{{
			Phase: v, RunID: v, Host: v, Workdir: v, RunDir: v, TreeDir: v, State: v,
			Retained: &RetainedRun{Host: v, Workdir: v, RunDir: v},
		}},
		HostLeftovers: []HostLeftover{{Host: v, Workdir: v, RunDir: v, TreeDir: v, RunID: v}},
	}
	var written Store
	for name, acc := range Keys {
		if got := acc.Get(&held); got != "" {
			t.Errorf("key %q reads a run or leftover: %q", name, got)
		}
		acc.Set(&written, v)
	}
	if written.DetachedRuns != nil || written.HostLeftovers != nil {
		t.Errorf("Keys writes host directories: runs %+v, leftovers %+v", written.DetachedRuns, written.HostLeftovers)
	}
}
