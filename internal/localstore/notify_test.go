package localstore

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/gatestate"
)

// notify_test.go holds the tests of the notifications recorded beside a detached run.

var (
	claimedAt  = time.Date(2026, 12, 23, 3, 4, 5, 0, time.UTC)
	finishedAt = claimedAt.Add(7 * time.Second)
)

// promisedRun is the sample run with every field set and both channels promised.
func promisedRun() DetachedRun {
	r := sampleDetachedRun()
	r.TreeDir = "/srv/tree"
	r.MeasuredCommit, r.MeasuredTree = "c0ffee", "7ree"
	r.ETAMinutes, r.ETABasis, r.Workers, r.FileScoped = 90, "3 runs on helicon", 6, true
	r.Plan = `{"files":["a.go"]}`
	r.Retained = &RetainedRun{Host: "anachryon", Workdir: "/srv/pool", RunDir: ".dross-runs/r-old"}
	r.Channels = []string{ChannelDesktop, ChannelPush}
	r.CheckError = "ssh: connect timed out"
	return r
}

func claim(root string, r DetachedRun, channel string) error {
	return ClaimNotification(root, filepath.Dir(root), r.Phase, r.RunID, channel, claimedAt)
}

func mustClaim(t *testing.T, root string, r DetachedRun, channel string) {
	t.Helper()
	if err := claim(root, r, channel); err != nil {
		t.Fatalf("claim %s of %s: %v", channel, r.RunID, err)
	}
}

// mustRefuse checks that a claim is refused and leaves the file as it was.
func mustRefuse(t *testing.T, root string, r DetachedRun, channel string) error {
	t.Helper()
	before := mustRead(t, Path(root))
	err := claim(root, r, channel)
	if !errors.Is(err, ErrClaimRefused) {
		t.Errorf("claim %s of %s gave %v, want a refusal", channel, r.RunID, err)
	}
	if after := mustRead(t, Path(root)); after != before {
		t.Errorf("a refused claim changed local.toml:\n--- before\n%s\n--- after\n%s", before, after)
	}
	return err
}

func onlyRun(t *testing.T, root string) DetachedRun {
	t.Helper()
	runs := recordedRuns(t, root)
	if len(runs) != 1 {
		t.Fatalf("runs = %+v, want one", runs)
	}
	return runs[0]
}

// TestConcurrentClaimsHaveOneWinner: all callers are let go together, after a caller
// that loaded the store before locking it would have done so.
func TestConcurrentClaimsHaveOneWinner(t *testing.T) {
	root := storeRoot(t)
	run := promisedRun()
	mustRecord(t, root, run)

	const callers = 20
	type result struct {
		channel string
		err     error
	}
	results := make(chan result, 2*callers)
	err := gatestate.WithLocalStore(filepath.Dir(root), func() error {
		for range callers {
			for _, ch := range run.Channels {
				go func() { results <- result{ch, claim(root, run, ch)} }()
			}
		}
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	won := map[string]int{}
	for range 2 * callers {
		r := <-results
		if r.err == nil {
			won[r.channel]++
		} else if !errors.Is(r.err, ErrClaimRefused) {
			t.Errorf("a losing claim gave %v, want a refusal", r.err)
		}
	}
	if want := map[string]int{ChannelDesktop: 1, ChannelPush: 1}; !reflect.DeepEqual(won, want) {
		t.Errorf("claims won = %v, want %v", won, want)
	}
	if got := onlyRun(t, root).Deliveries; len(got) != 2 {
		t.Errorf("deliveries = %+v, want one per channel", got)
	}
}

// TestClaimRefusedForARetiredRun: the caller read the record before the run was
// cleared or replaced.
func TestClaimRefusedForARetiredRun(t *testing.T) {
	t.Run("cleared", func(t *testing.T) {
		root := storeRoot(t)
		run := promisedRun()
		mustRecord(t, root, run, otherPhaseRun())
		if _, err := ClearDetachedRunID(root, filepath.Dir(root), run.Phase, run.RunID); err != nil {
			t.Fatal(err)
		}
		mustRefuse(t, root, run, ChannelPush)
	})
	t.Run("replaced", func(t *testing.T) {
		root := storeRoot(t)
		run, next := promisedRun(), promisedRun()
		next.RunID = "r-next"
		mustRecord(t, root, run)
		if err := ReplaceDetachedRun(root, filepath.Dir(root), run.RunID, next); err != nil {
			t.Fatal(err)
		}
		err := mustRefuse(t, root, run, ChannelPush)
		var replaced *RunReplacedError
		if !errors.As(err, &replaced) || replaced.Now.RunID != next.RunID {
			t.Errorf("the refusal %v does not carry the run recorded now", err)
		}
		mustClaim(t, root, next, ChannelPush)
	})
}

// TestClaimRefusedWhileTheRunIsRetired: a cancel or collect notes the run's
// directories, goes to the host, and only then clears the record.
func TestClaimRefusedWhileTheRunIsRetired(t *testing.T) {
	root := storeRoot(t)
	run := promisedRun()
	mustRecord(t, root, run)
	note := HostLeftover{Host: run.Host, Workdir: run.Workdir, RunDir: run.RunDir, TreeDir: run.TreeDir, RunID: run.RunID}
	mustAddLeftover(t, root, note)
	mustRefuse(t, root, run, ChannelDesktop)

	if err := RemoveLeftovers(root, filepath.Dir(root), note.Host, note.Workdir, note.RunID); err != nil {
		t.Fatal(err)
	}
	mustClaim(t, root, run, ChannelDesktop)
}

// TestClaimIgnoresOtherRunsLeftovers: only the run's own note stops its claim, and
// the same id under another host or workdir is another run.
func TestClaimIgnoresOtherRunsLeftovers(t *testing.T) {
	root := storeRoot(t)
	run := promisedRun()
	mustRecord(t, root, run)
	mustAddLeftover(t, root,
		HostLeftover{Host: run.Host, Workdir: run.Workdir, RunID: "r-other"},
		HostLeftover{Host: "anachryon", Workdir: run.Workdir, RunID: run.RunID},
		HostLeftover{Host: run.Host, Workdir: "/srv/pool", RunID: run.RunID})
	mustClaim(t, root, run, ChannelPush)
}

// TestClaimRefusedForAChannelNotPromised: the run was dispatched before the channel
// was configured.
func TestClaimRefusedForAChannelNotPromised(t *testing.T) {
	root := storeRoot(t)
	run := promisedRun()
	run.Channels = []string{ChannelDesktop}
	mustRecord(t, root, run)
	mustRefuse(t, root, run, ChannelPush)
}

// claimHelperEnv makes TestClaimHelper, re-executed alone, a sender that claims the
// sample run's push in the .dross root it names and never finishes.
const claimHelperEnv = "DROSS_LOCALSTORE_CLAIM_HELPER"

// TestClaimHelper is not a test: TestClaimOutlivesItsSender runs the test binary with
// only this function selected and claimHelperEnv set. Without it, it returns at once.
func TestClaimHelper(t *testing.T) {
	root := os.Getenv(claimHelperEnv)
	if root == "" {
		return
	}
	// The write errors are dropped: the parent fails its test when the line it waits
	// for does not arrive.
	err := gatestate.WithNotify(filepath.Dir(root), func() error {
		if err := claim(root, promisedRun(), ChannelPush); err != nil {
			return err
		}
		_, _ = os.Stdout.WriteString("claimed\n")
		time.Sleep(10 * time.Minute)
		return nil
	})
	if err != nil {
		_, _ = os.Stdout.WriteString("error: " + err.Error() + "\n")
	}
	os.Exit(2)
}

// TestClaimOutlivesItsSender: the sender is killed between its claim and its result.
// Its push may have gone out, so nobody gets to send it again.
func TestClaimOutlivesItsSender(t *testing.T) {
	root := storeRoot(t)
	run := promisedRun()
	mustRecord(t, root, run)

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestClaimHelper$")
	cmd.Env = append(os.Environ(), claimHelperEnv+"="+root)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	sender := &helper{cmd: cmd, out: bufio.NewReader(out)}
	t.Cleanup(sender.kill)
	if line := sender.line(t); line != "claimed" {
		t.Fatalf("the sender said %q, want claimed", line)
	}
	sender.kill()

	entered := make(chan error, 1)
	go func() { entered <- gatestate.WithNotify(filepath.Dir(root), func() error { return nil }) }()
	select {
	case err := <-entered:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the killed sender still holds the notify lock")
	}

	got := onlyRun(t, root).Deliveries
	if len(got) != 1 || got[0].Channel != ChannelPush || got[0].State != DeliveryClaimed || !got[0].At.Equal(claimedAt) {
		t.Fatalf("deliveries after the sender died = %+v, want its claim", got)
	}
	if text := got[0].Describe(); text != "cut short, it may not have arrived" {
		t.Errorf("a claim with no result reads as %q", text)
	}
	mustRefuse(t, root, run, ChannelPush)
}

// TestFailedDeliveryChangesNothingElse: a notification's failure is not the run's.
func TestFailedDeliveryChangesNothingElse(t *testing.T) {
	root := storeRoot(t)
	run := promisedRun()
	mustRecord(t, root, run, otherPhaseRun())
	mustClaim(t, root, run, ChannelPush)
	mustClaim(t, root, run, ChannelDesktop)
	failed := Delivery{Channel: ChannelPush, State: DeliveryFailed, Reason: "http 403", At: finishedAt}
	if err := FinishNotification(root, filepath.Dir(root), run.Phase, run.RunID, failed); err != nil {
		t.Fatal(err)
	}

	want := run
	want.Deliveries = []Delivery{failed, {Channel: ChannelDesktop, State: DeliveryClaimed, At: claimedAt}}
	if got := recordedRuns(t, root); !reflect.DeepEqual(got, []DetachedRun{want, otherPhaseRun()}) {
		t.Errorf("runs after a failed delivery:\n got %+v\nwant %+v", got, []DetachedRun{want, otherPhaseRun()})
	}
	if text := failed.Describe(); text != "failed: http 403" {
		t.Errorf("a failed delivery reads as %q", text)
	}
	if text := (Delivery{State: DeliveryDelivered}).Describe(); text != "delivered" {
		t.Errorf("a delivered one reads as %q", text)
	}
	mustRefuse(t, root, run, ChannelPush)
}

// TestFinishNotificationNeedsAClaim: a result is only the claimer's to give, once,
// and it is taken while the run is being cancelled, when no new claim is.
func TestFinishNotificationNeedsAClaim(t *testing.T) {
	root := storeRoot(t)
	repoDir := filepath.Dir(root)
	run := promisedRun()
	mustRecord(t, root, run)
	finish := func(runID, state string) error {
		return FinishNotification(root, repoDir, run.Phase, runID, Delivery{Channel: ChannelPush, State: state, At: finishedAt})
	}
	if err := finish(run.RunID, DeliveryDelivered); err == nil {
		t.Error("a result with no claim was recorded")
	}
	mustClaim(t, root, run, ChannelPush)
	if err := finish(run.RunID, DeliveryClaimed); err == nil {
		t.Error("claimed was recorded as a result")
	}
	if err := finish("r-other", DeliveryDelivered); err == nil {
		t.Error("another run's result was recorded")
	}
	mustAddLeftover(t, root, HostLeftover{Host: run.Host, Workdir: run.Workdir, RunID: run.RunID})
	if err := finish(run.RunID, DeliveryDelivered); err != nil {
		t.Errorf("the result of a send that was under way when the cancel began: %v", err)
	}
	if err := finish(run.RunID, DeliveryFailed); err == nil {
		t.Error("a second result was recorded over the first")
	}
	if got := onlyRun(t, root).Deliveries; len(got) != 1 || got[0].State != DeliveryDelivered {
		t.Errorf("deliveries = %+v, want the one delivered", got)
	}
}

// TestStaleSaveKeepsDeliveries: `dross local set` can load the store before a claim
// and save it after. Losing the entry would send the notification twice.
func TestStaleSaveKeepsDeliveries(t *testing.T) {
	root := storeRoot(t)
	run := promisedRun()
	mustRecord(t, root, run)
	stale, err := Load(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	mustClaim(t, root, run, ChannelPush)
	stale.QuickBase = "develop"
	if err := stale.Save(Path(root)); err != nil {
		t.Fatal(err)
	}
	want := run
	want.Deliveries = []Delivery{{Channel: ChannelPush, State: DeliveryClaimed, At: claimedAt}}
	if got := onlyRun(t, root); !reflect.DeepEqual(got, want) {
		t.Errorf("the run after a stale save:\n got %+v\nwant %+v", got, want)
	}
}

// TestRunWithoutChannelsWritesNoKeys: a run from an earlier dross, or one dispatched
// with no channel configured.
func TestRunWithoutChannelsWritesNoKeys(t *testing.T) {
	root := storeRoot(t)
	const body = `[[detached_run]]
  phase = "p"
  run_id = "r1"
  host = "helicon"
  workdir = "/srv/dross"
  run_dir = ".dross-runs/r1"
  dispatched_at = 2026-08-30T22:01:05Z
  state = "running"
`
	writeLocalStore(t, root, body)
	run := onlyRun(t, root)
	if run.Channels != nil || run.Deliveries != nil || run.CheckError != "" {
		t.Fatalf("an earlier record loaded with notifications: %+v", run)
	}
	l, err := Load(Path(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Save(Path(root)); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, Path(root)); got != body {
		t.Errorf("a save changed an earlier record:\n--- got\n%s\n--- want\n%s", got, body)
	}
}

// TestSetCheckError: the last error stands until a check succeeds, and belongs to
// the run that was looked at.
func TestSetCheckError(t *testing.T) {
	root := storeRoot(t)
	run := promisedRun()
	run.CheckError = ""
	mustRecord(t, root, run)
	set := func(runID, msg string) error {
		return SetCheckError(root, filepath.Dir(root), run.Phase, runID, msg)
	}
	if err := set(run.RunID, "ssh exited 255"); err != nil {
		t.Fatal(err)
	}
	want := run
	want.CheckError = "ssh exited 255"
	if got := onlyRun(t, root); !reflect.DeepEqual(got, want) {
		t.Errorf("after a failed check:\n got %+v\nwant %+v", got, want)
	}
	if err := set("r-other", "x"); err == nil {
		t.Error("another run's check error was recorded")
	}
	if err := set(run.RunID, ""); err != nil {
		t.Fatal(err)
	}
	if got := onlyRun(t, root); !reflect.DeepEqual(got, run) {
		t.Errorf("after a good check:\n got %+v\nwant %+v", got, run)
	}
}

// TestForeignTextLeavesTheStoreReadable: a reason or an error can quote another
// program, and a byte that is not UTF-8 makes the whole file unreadable.
func TestForeignTextLeavesTheStoreReadable(t *testing.T) {
	root := storeRoot(t)
	run := promisedRun()
	mustRecord(t, root, run)
	mustClaim(t, root, run, ChannelPush)
	const foreign = "caf\xe9 \x1b[31m\"down\"\n"
	if err := SetCheckError(root, filepath.Dir(root), run.Phase, run.RunID, foreign); err != nil {
		t.Fatal(err)
	}
	if err := FinishNotification(root, filepath.Dir(root), run.Phase, run.RunID,
		Delivery{Channel: ChannelPush, State: DeliveryFailed, Reason: foreign, At: finishedAt}); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(foreign, "\xe9", "?", 1)
	got := onlyRun(t, root)
	if got.CheckError != want || got.Deliveries[0].Reason != want {
		t.Errorf("stored %q and %q, want %q", got.CheckError, got.Deliveries[0].Reason, want)
	}
}

// TestNotificationWritesRefuseATrackedStore: a committed record must not decide what
// this machine sends, or be changed by it.
func TestNotificationWritesRefuseATrackedStore(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir, "")
	root := filepath.Join(dir, ".dross")
	run := promisedRun()
	mustRecord(t, root, run)
	mustGit(t, dir, "add", "-f", ".dross/"+File)
	before := mustRead(t, Path(root))
	for name, err := range map[string]error{
		"ClaimNotification": claim(root, run, ChannelPush),
		"FinishNotification": FinishNotification(root, dir, run.Phase, run.RunID,
			Delivery{Channel: ChannelPush, State: DeliveryDelivered}),
		"SetCheckError": SetCheckError(root, dir, run.Phase, run.RunID, "x"),
	} {
		if err == nil || !strings.Contains(err.Error(), "tracked") {
			t.Errorf("%s on a tracked local.toml gave %v, want the refusal", name, err)
		}
	}
	if after := mustRead(t, Path(root)); after != before {
		t.Errorf("a refused call changed the tracked file:\n%s", after)
	}
}
