package cmd

import (
	"fmt"
	"go/constant"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/notify"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/remotetest"
)

// hostStart is when a watched run began, on its host's clock.
var hostStart = time.Unix(1_800_000_000, 0)

const watchedFor = 3*time.Hour + 5*time.Minute

// endedAgo is a run that finished after watchedFor, asked about age after its end. Its
// host sent the push as push says.
func endedAgo(age time.Duration, push remote.PushStatus) remote.RunStatus {
	end := hostStart.Add(watchedFor)
	return remote.RunStatus{
		DirExists: true, State: "finished", HasExit: true, HasPackages: true,
		Packages: []remote.PackageResult{{Reported: true, Name: "./a"}},
		Started:  hostStart, Ended: end, LastLog: end, Now: end.Add(age), Push: push,
	}
}

// diedOf is a run that went quiet after two hours and was found nine hours after its
// start.
func diedOf(how remote.Liveness) remote.RunStatus {
	return remote.RunStatus{
		DirExists: true, State: "running", Liveness: how, HasPackages: true,
		Started: hostStart, LastLog: hostStart.Add(2 * time.Hour), Now: hostStart.Add(9 * time.Hour),
	}
}

// stillGoing is a run an hour after its start.
func stillGoing() remote.RunStatus {
	return remote.RunStatus{
		DirExists: true, State: "running", Liveness: remote.LivenessAlive,
		Started: hostStart, Now: hostStart.Add(time.Hour),
	}
}

var (
	hostPushed  = remote.PushStatus{Claimed: true, Result: remote.PushDelivered}
	justDesktop = []string{localstore.ChannelDesktop}
	justPush    = []string{localstore.ChannelPush}
)

// watching is a machine with both channels on, a repo, and hosts that answer what the
// test says. Every pass starts in /, as launchd's do.
type watching struct {
	t    *testing.T
	root string // the repo's .dross

	mu      sync.Mutex
	sent    []string // "<channel>: <title>\n<body>"
	asked   []string // the run directories whose status was read
	claimed []string // the run directories whose push was asked for
	removed int

	// status and claim answer for a host, claim with "won" when it is nil. onSend is
	// run in the middle of a send.
	status func(runDir string) (remote.RunStatus, error)
	claim  func(runDir string) (remote.PushClaim, error)
	onSend func()
}

func newWatching(t *testing.T) *watching {
	t.Helper()
	notifyHome(t)
	setNotifyGOOS(t, "darwin")
	mustNotify(t, "", "set", "desktop")
	mustNotify(t, notifyCanary, "set", "push", "--topic", "runs", "--server", "https://ntfy.example", "--token-stdin")
	w := &watching{t: t, root: chdirDross(t)}
	mustWrite(t, filepath.Join(w.root, "project.toml"), "[project]\nname = \"shop\"\n")
	chdir(t, "/")

	origStatus, origClaim, origRemove := detachStatus, claimHostPush, removeWatcher
	origDesktop, origPush := sendDesktop, sendPush
	t.Cleanup(func() {
		detachStatus, claimHostPush, removeWatcher = origStatus, origClaim, origRemove
		sendDesktop, sendPush = origDesktop, origPush
	})
	detachStatus = func(_ remote.Target, runDir string) (remote.RunStatus, error) {
		w.note(&w.asked, runDir)
		return w.status(runDir)
	}
	claimHostPush = func(_ remote.Target, runDir string) (remote.PushClaim, error) {
		w.note(&w.claimed, runDir)
		if w.claim == nil {
			return remote.PushWon, nil
		}
		return w.claim(runDir)
	}
	removeWatcher = func(repo string) error {
		if want := filepath.Dir(w.root); repo != want {
			t.Errorf("the job of %s was removed, want %s's", repo, want)
		}
		w.removed++
		return nil
	}
	send := func(channel, title, body string) notify.Result {
		w.note(&w.sent, channel+": "+title+"\n"+body)
		if w.onSend != nil {
			w.onSend()
		}
		return notify.Result{Delivered: true}
	}
	sendDesktop = func(title, body string) notify.Result { return send(channelDesktop, title, body) }
	sendPush = func(n notify.Ntfy, title, body string) notify.Result {
		if n.Topic != "runs" || n.Server != "https://ntfy.example" || n.Token != notifyCanary {
			t.Errorf("the push went to %+v, want the configured topic", n)
		}
		return send(channelPush, title, body)
	}
	return w
}

func (w *watching) note(list *[]string, what string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	*list = append(*list, what)
}

// watchedRecord is the record of phase's run r-<phase>.
func watchedRecord(phase string, channels []string) detachedRun {
	return detachedRun{
		Phase: phase, RunID: "r-" + phase, Host: "helicon", Workdir: "/srv/x", RunDir: ".dross-runs/r-" + phase,
		DispatchedAt: time.Now().UTC().Truncate(time.Second), State: "scheduled", Channels: channels,
	}
}

func (w *watching) record(phase string, channels []string) detachedRun {
	w.t.Helper()
	rec := watchedRecord(phase, channels)
	if err := recordDetachedRun(w.root, filepath.Dir(w.root), rec); err != nil {
		w.t.Fatal(err)
	}
	return rec
}

// always makes every host answer st.
func (w *watching) always(st remote.RunStatus) {
	w.status = func(string) (remote.RunStatus, error) { return st, nil }
}

// pass runs the command as launchd does.
func (w *watching) pass() {
	w.t.Helper()
	if out := mustNotify(w.t, "", "watch", filepath.Dir(w.root)); out != "" {
		w.t.Errorf("a pass printed %q", out)
	}
}

// want fails unless this many notifications went out in all.
func (w *watching) want(desktop, push int) {
	w.t.Helper()
	got := map[string]int{}
	for _, s := range w.sent {
		channel, _, _ := strings.Cut(s, ":")
		got[channel]++
	}
	if got[channelDesktop] != desktop || got[channelPush] != push {
		w.t.Errorf("sent %d desktop and %d push notifications, want %d and %d:\n%s",
			got[channelDesktop], got[channelPush], desktop, push, strings.Join(w.sent, "\n"))
	}
}

func (w *watching) wantRemoved(want bool) {
	w.t.Helper()
	if (w.removed > 0) != want {
		w.t.Errorf("the job was removed %d times, want it removed: %v", w.removed, want)
	}
}

// statusOf is what `verify status` prints in the repo.
func (w *watching) statusOf() string {
	w.t.Helper()
	chdir(w.t, filepath.Dir(w.root))
	defer chdir(w.t, "/")
	return statusOut(w.t)
}

const (
	watchHelperEnv = "DROSS_TEST_WATCH"
	helperSent     = "helper sent "
)

// TestWatchHelper is not a test. It is a pass in a process of its own, over runs that
// ended ten minutes ago. Told to die, it does so in the middle of the push.
func TestWatchHelper(t *testing.T) {
	mode := os.Getenv(watchHelperEnv)
	if mode == "" {
		t.Skip("only runs as another test's process")
	}
	t.Setenv("HOME", os.Getenv(watchHelperEnv+"_HOME"))
	detachStatus = func(remote.Target, string) (remote.RunStatus, error) {
		return endedAgo(10*time.Minute, remote.PushStatus{}), nil
	}
	claimHostPush = func(remote.Target, string) (remote.PushClaim, error) { return remote.PushWon, nil }
	removeWatcher = func(string) error { return nil }
	sendDesktop = func(string, string) notify.Result {
		fmt.Println(helperSent + channelDesktop)
		return notify.Result{Delivered: true}
	}
	sendPush = func(notify.Ntfy, string, string) notify.Result {
		fmt.Println(helperSent + channelPush)
		if mode == "die" {
			self, err := os.FindProcess(os.Getpid())
			if err == nil {
				err = self.Kill()
			}
			if err != nil {
				panic(err)
			}
			select {}
		}
		return notify.Result{Delivered: true}
	}
	if err := watchOnce(os.Getenv(watchHelperEnv + "_REPO")); err != nil {
		t.Fatal(err)
	}
}

// passElsewhere makes a pass in a fresh process and returns the channels it sent on.
func (w *watching) passElsewhere(mode string) []string {
	w.t.Helper()
	self, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestWatchHelper$")
	cmd.Env = append(os.Environ(), watchHelperEnv+"="+mode, watchHelperEnv+"_HOME="+os.Getenv("HOME"),
		watchHelperEnv+"_REPO="+filepath.Dir(w.root),
		// One that is killed leaves its temp files behind.
		"TMPDIR="+w.t.TempDir())
	out, err := cmd.Output()
	if (err != nil) != (mode == "die") {
		w.t.Fatalf("the pass in another process ended with %v:\n%s", err, out)
	}
	var sent []string
	for _, line := range strings.Split(string(out), "\n") {
		if channel, ok := strings.CutPrefix(line, helperSent); ok {
			sent = append(sent, channel)
		}
	}
	return sent
}

func TestWatchTellsOfARunOnce(t *testing.T) {
	w := newWatching(t)
	w.record("cart", justDesktop)
	w.always(endedAgo(time.Minute, remote.PushStatus{}))
	for range 10 {
		w.pass()
	}
	if sent := w.passElsewhere("pass"); len(sent) > 0 {
		t.Errorf("a pass from a fresh process sent %v again", sent)
	}
	w.want(1, 0)

	// That process does send what has not been sent.
	w.record("other", justDesktop)
	if sent := w.passElsewhere("pass"); !slices.Equal(sent, justDesktop) {
		t.Errorf("a pass from a fresh process sent %v of a new run, want %v", sent, justDesktop)
	}
}

// TestWatchTellsOfADeadRun: the host sends nothing for one, so both channels are the
// laptop's.
func TestWatchTellsOfADeadRun(t *testing.T) {
	for name, how := range map[string]remote.Liveness{"dead": remote.LivenessDead, "rebooted": remote.LivenessRebooted} {
		t.Run(name, func(t *testing.T) {
			w := newWatching(t)
			w.record("cart", bothChannels)
			w.always(diedOf(how))
			w.pass()
			w.pass()
			w.want(1, 1)
			w.wantRemoved(true)
			if got := recordOf(t, w.root, "cart").State; got != "scheduled" {
				t.Errorf("a pass changed the recorded state to %q", got)
			}

			_, reason, ok := strings.Cut(w.statusOf(), "  state    failed — ")
			reason, _, _ = strings.Cut(reason, "\n")
			if !ok || reason == "" {
				t.Fatal("fixture: verify status gives no reason")
			}
			for _, s := range w.sent {
				_, text, _ := strings.Cut(s, ": ")
				want := "shop: cart failed on helicon\n" +
					"The detached run of cart on helicon failed.\n" +
					"Reason: " + reason + "\nElapsed: 2h\nNext: dross verify cart --detach"
				if text != want {
					t.Errorf("sent\n%s\nwant\n%s", s, want)
				}
			}
		})
	}
}

func TestWatchGivesTheRunsOwnDuration(t *testing.T) {
	w := newWatching(t)
	w.record("cart", bothChannels)
	w.always(endedAgo(8*time.Hour, hostPushed))
	w.pass()
	want := []string{"desktop: shop: cart finished on helicon\n" +
		"The detached run of cart on helicon finished. It has no verdict until it is collected.\n" +
		"Elapsed: 3h05m\nNext: dross verify results cart"}
	if !slices.Equal(w.sent, want) {
		t.Errorf("sent\n%s\nwant\n%s", strings.Join(w.sent, "\n"), want[0])
	}
}

func TestWatchLeavesTheHostsPush(t *testing.T) {
	for _, tc := range []struct {
		name string
		push remote.PushStatus
	}{
		{"delivered", hostPushed},
		{"failed", remote.PushStatus{Claimed: true, Result: remote.PushFailedHTTP, Code: 403}},
		{"being sent, or cut short", remote.PushStatus{Claimed: true}},
		{"claimed as the status was read", remote.PushStatus{Result: remote.PushDelivered}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWatching(t)
			w.record("cart", bothChannels)
			w.always(endedAgo(10*time.Minute, tc.push))
			w.pass()
			w.pass()
			w.want(1, 0)
			w.wantRemoved(true)
			if len(w.claimed) > 0 {
				t.Error("the host was asked to give up its push")
			}
		})
	}
	t.Run("claimed since the status was read", func(t *testing.T) {
		w := newWatching(t)
		w.record("cart", bothChannels)
		w.always(endedAgo(10*time.Minute, remote.PushStatus{}))
		w.claim = func(string) (remote.PushClaim, error) { return remote.PushTaken, nil }
		w.pass()
		w.want(1, 0)
		w.wantRemoved(true)
	})
	// The host's sender could not make the claim, so it sent nothing.
	t.Run("never claimed", func(t *testing.T) {
		w := newWatching(t)
		w.record("cart", bothChannels)
		w.always(endedAgo(10*time.Minute, remote.PushStatus{Result: remote.PushFailedNoClaim}))
		w.pass()
		w.want(1, 1)
	})
}

func TestWatchGivesTheHostAMinuteToPush(t *testing.T) {
	w := newWatching(t)
	w.record("cart", bothChannels)
	for _, age := range []time.Duration{59 * time.Second, 60 * time.Second} {
		w.always(endedAgo(age, remote.PushStatus{}))
		w.pass()
		w.want(1, 0)
		w.wantRemoved(false)
	}
	w.always(endedAgo(61*time.Second, remote.PushStatus{}))
	w.pass()
	w.pass()
	w.want(1, 1)
	w.wantRemoved(true)
}

// TestWatchLimitsAddUp: the longest way a push can take, from the run's end. It just
// misses a pass at the end of the host's minute, and then everything takes all the time
// it is given.
func TestWatchLimitsAddUp(t *testing.T) {
	var interval time.Duration
	for _, p := range liveView(t).Pkgs {
		if p.Path != "github.com/Rivil/dross/internal/notify" {
			continue
		}
		c, ok := p.Types.Scope().Lookup("checkInterval").(*types.Const)
		if !ok {
			t.Fatal("internal/notify has no constant checkInterval")
		}
		s, ok := constant.Int64Val(constant.ToInt(c.Val()))
		if !ok {
			t.Fatalf("checkInterval is %v", c.Val())
		}
		interval = time.Duration(s) * time.Second
	}
	if interval == 0 {
		t.Fatal("internal/notify is not in the program")
	}
	if watchHostLimit != hostAnswerLimit {
		t.Fatalf("a host is given %s, not %s", watchHostLimit, hostAnswerLimit)
	}
	if sum := pushGrace + interval + 2*hostAnswerLimit + notify.SendLimit; sum >= 300*time.Second {
		t.Errorf("a push can take %s, want less than 5 minutes", sum)
	}
}

func TestWatchSaysOnceThatARunIsGone(t *testing.T) {
	w := newWatching(t)
	w.record("cart", bothChannels)
	other := w.record("other", bothChannels) // keeps the watcher at work
	w.status = func(runDir string) (remote.RunStatus, error) {
		if runDir == other.RunDir {
			return stillGoing(), nil
		}
		return remote.RunStatus{}, nil
	}
	for range 3 {
		w.pass()
	}
	w.want(1, 0)
	if want := "desktop: shop: cart is gone from helicon\n"; len(w.sent) == 1 && !strings.HasPrefix(w.sent[0], want) {
		t.Errorf("sent %q, want it to begin %q", w.sent[0], want)
	}
	looked := 0
	for _, dir := range w.asked {
		if dir != other.RunDir {
			looked++
		}
	}
	if looked != 1 {
		t.Errorf("the host was asked about it %d times, want once", looked)
	}
	recordOf(t, w.root, "cart") // still there
	w.wantRemoved(false)

	w.always(remote.RunStatus{})
	w.pass()
	w.wantRemoved(true)
}

func TestWatchWaitsForARunThatIsNotOver(t *testing.T) {
	scheduled := stillGoing()
	scheduled.State, scheduled.Started = "scheduled", time.Time{}
	for _, tc := range []struct {
		name  string
		st    remote.RunStatus
		err   error
		check string
	}{
		{"scheduled", scheduled, nil, ""},
		{"running", stillGoing(), nil, ""},
		{"can't be confirmed", remote.RunStatus{DirExists: true, State: "running"}, nil, ""},
		{"unreachable", remote.RunStatus{}, errUnreachable, errUnreachable.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWatching(t)
			w.record("cart", bothChannels)
			w.status = func(string) (remote.RunStatus, error) { return tc.st, tc.err }
			w.pass()
			w.want(0, 0)
			w.wantRemoved(false)
			rec := recordOf(t, w.root, "cart")
			if rec.CheckError != tc.check {
				t.Errorf("the check error is %q, want %q", rec.CheckError, tc.check)
			}
			if rec.State != "scheduled" || len(rec.Deliveries) > 0 {
				t.Errorf("a pass changed the record: %+v", rec)
			}
			w.always(stillGoing())
			w.pass()
			if got := recordOf(t, w.root, "cart").CheckError; got != "" {
				t.Errorf("after a good check the check error is still %q", got)
			}
		})
	}
}

// TestWatchIsNotHeldUpByAHost: four hosts hang. Asked one after the other they would
// take four times the limit.
func TestWatchIsNotHeldUpByAHost(t *testing.T) {
	for _, at := range []string{"status", "claim"} {
		t.Run(at, func(t *testing.T) {
			w := newWatching(t)
			orig := watchHostLimit
			t.Cleanup(func() { watchHostLimit = orig })
			watchHostLimit = 3 * time.Second
			let := make(chan struct{})
			t.Cleanup(func() { close(let) })

			for i := range 4 {
				w.record(fmt.Sprintf("hangs-%d", i), justPush)
			}
			w.record("news", justPush)
			hang := func(where, runDir string) {
				if at == where && strings.Contains(runDir, "hangs") {
					<-let
				}
			}
			w.status = func(runDir string) (remote.RunStatus, error) {
				hang("status", runDir)
				return endedAgo(10*time.Minute, remote.PushStatus{}), nil
			}
			w.claim = func(runDir string) (remote.PushClaim, error) {
				hang("claim", runDir)
				return remote.PushWon, nil
			}
			start := time.Now()
			w.pass()
			if took := time.Since(start); took > 3*watchHostLimit {
				t.Errorf("the pass took %s with a limit of %s", took, watchHostLimit)
			}
			w.want(0, 1)
			w.wantRemoved(false)
			for i := range 4 {
				rec := recordOf(t, w.root, fmt.Sprintf("hangs-%d", i))
				if rec.CheckError != "no answer within 3s" || len(rec.Deliveries) > 0 {
					t.Errorf("the record of a run whose host hangs: check error %q, deliveries %+v", rec.CheckError, rec.Deliveries)
				}
			}
		})
	}
}

func TestWatchLeavesARetiredRunAlone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		retire  func(root, repoDir string, rec detachedRun) error
		removed bool
	}{
		{"collected or cancelled", func(root, repoDir string, rec detachedRun) error {
			_, err := localstore.ClearDetachedRun(root, repoDir, rec.Phase)
			return err
		}, true},
		{"replaced", func(root, repoDir string, rec detachedRun) error {
			next := rec
			next.RunID, next.RunDir = "r-next", ".dross-runs/r-next"
			return localstore.ReplaceDetachedRun(root, repoDir, rec.RunID, next)
		}, false},
		{"half cancelled", func(root, repoDir string, rec detachedRun) error {
			return localstore.AddLeftover(root, repoDir, localstore.HostLeftover{
				Host: rec.Host, Workdir: rec.Workdir, RunDir: rec.RunDir, RunID: rec.RunID,
			})
		}, false},
	} {
		t.Run(tc.name+" while the status is read", func(t *testing.T) {
			w := newWatching(t)
			rec := w.record("cart", bothChannels)
			w.status = func(string) (remote.RunStatus, error) {
				if err := tc.retire(w.root, filepath.Dir(w.root), rec); err != nil {
					t.Error(err)
				}
				return diedOf(remote.LivenessDead), nil
			}
			w.pass()
			w.want(0, 0)
			w.wantRemoved(tc.removed)
			if len(w.claimed) > 0 {
				t.Error("the host was asked for the push of a run that is being retired")
			}
		})
		t.Run(tc.name+" while the push is claimed", func(t *testing.T) {
			w := newWatching(t)
			rec := w.record("cart", justPush)
			w.always(diedOf(remote.LivenessDead))
			w.claim = func(string) (remote.PushClaim, error) {
				if err := tc.retire(w.root, filepath.Dir(w.root), rec); err != nil {
					t.Error(err)
				}
				return remote.PushWon, nil
			}
			w.pass()
			w.want(0, 0)
		})
	}
}

func TestWatchRemovesItsJobWhenNothingIsLeft(t *testing.T) {
	finished := endedAgo(10*time.Minute, hostPushed)
	t.Run("told and not collected", func(t *testing.T) {
		w := newWatching(t)
		w.record("cart", bothChannels)
		w.always(finished)
		w.pass()
		w.want(1, 0)
		w.wantRemoved(true)
		recordOf(t, w.root, "cart") // still there
	})
	t.Run("a run recorded after the runs were read", func(t *testing.T) {
		w := newWatching(t)
		w.record("cart", justDesktop)
		w.always(finished)
		w.onSend = func() {
			if err := recordDetachedRun(w.root, filepath.Dir(w.root), watchedRecord("late", justDesktop)); err != nil {
				t.Error(err)
			}
		}
		w.pass()
		w.want(1, 0)
		w.wantRemoved(false)
	})
	t.Run("the repo is gone", func(t *testing.T) {
		w := newWatching(t)
		w.record("cart", bothChannels)
		if err := os.RemoveAll(filepath.Dir(w.root)); err != nil {
			t.Fatal(err)
		}
		w.pass()
		w.wantRemoved(true)
		if _, err := os.Stat(filepath.Dir(w.root)); !os.IsNotExist(err) {
			t.Errorf("the pass made the directory again (%v)", err)
		}
	})
	for _, name := range []string{"local.toml", "notify.toml"} {
		t.Run(name+" can't be read", func(t *testing.T) {
			w := newWatching(t)
			w.record("cart", bothChannels)
			w.always(finished)
			path := localstore.Path(w.root)
			if name == "notify.toml" {
				path = notify.Path(os.Getenv("HOME"))
			}
			mustWrite(t, path, "not toml")
			if _, err := runNotify(t, "", "watch", filepath.Dir(w.root)); err == nil {
				t.Error("the pass reports no error")
			}
			w.want(0, 0)
			w.wantRemoved(false)
		})
	}
}

func TestWatchHeedsAChannelTurnedOff(t *testing.T) {
	w := newWatching(t)
	w.record("cart", bothChannels)
	mustNotify(t, "", "off", "desktop")
	w.always(diedOf(remote.LivenessDead))
	w.pass()
	w.want(0, 1)
	w.wantRemoved(true)
}

// TestWatchWithoutTheRunsEnvironment: launchd's has none of the names that a run's
// tests need.
func TestWatchWithoutTheRunsEnvironment(t *testing.T) {
	w := newWatching(t)
	w.record("cart", bothChannels)
	st, err := localstore.Load(localstore.Path(w.root))
	if err != nil {
		t.Fatal(err)
	}
	st.RemoteHost, st.RemoteWorkdir, st.MutationRemoteEnv = "helicon", "/srv/x", "DROSS_TEST_NEVER_SET"
	if err := st.Save(localstore.Path(w.root)); err != nil {
		t.Fatal(err)
	}
	if _, err := localstore.ReadRemoteGrants(w.root, filepath.Dir(w.root)); err == nil {
		t.Fatal("fixture: the grants can be read")
	}
	w.always(diedOf(remote.LivenessDead))
	w.pass()
	w.want(1, 1)
}

// TestWatchTakesOverThePush, with the real scripts on a host whose sender never came
// to its claim.
func TestWatchTakesOverThePush(t *testing.T) {
	for _, tc := range []struct {
		name string
		// made is whether the host made the claim before the connection was lost.
		made bool
	}{
		{"ssh failed", false},
		{"the reply was lost", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			realStatus, realClaim := detachStatus, claimHostPush
			w := newWatching(t)
			target := remotetest.New(t).Target("shop")
			rec := w.record("cart", justPush)
			rec.Host, rec.Workdir = target.Host, target.Workdir
			rerecord(t, w.root, rec)

			runDir := filepath.Join(target.Workdir, rec.RunDir)
			mustWrite(t, filepath.Join(runDir, "state"), "finished\n")
			mustWrite(t, filepath.Join(runDir, "packages"), "0 yes ./a\n")
			mustWrite(t, filepath.Join(runDir, "push-conf"), "url = \"x\"\n")
			mustWrite(t, filepath.Join(runDir, "exit"), "0\n")
			ended := time.Now().Add(-10 * time.Minute)
			if err := os.Chtimes(filepath.Join(runDir, "exit"), ended, ended); err != nil {
				t.Fatal(err)
			}

			detachStatus = realStatus
			lose := true
			claimHostPush = func(tg remote.Target, dir string) (remote.PushClaim, error) {
				if !lose {
					return realClaim(tg, dir)
				}
				if tc.made {
					if got, err := realClaim(tg, dir); err != nil || got != remote.PushWon {
						t.Errorf("fixture: the claim = %q, %v", got, err)
					}
				}
				return "", errUnreachable
			}
			w.pass()
			w.want(0, 0)
			w.wantRemoved(false)
			if got := recordOf(t, w.root, "cart"); len(got.Deliveries) > 0 || got.CheckError != errUnreachable.Error() {
				t.Errorf("after the lost connection: deliveries %+v, check error %q", got.Deliveries, got.CheckError)
			}
			if _, err := os.Stat(filepath.Join(runDir, "push-claim")); (err == nil) != tc.made {
				t.Errorf("the host's claim: %v, want one: %v", err, tc.made)
			}

			lose = false
			w.pass()
			w.pass()
			w.want(0, 1)
			w.wantRemoved(true)
			if got := recordOf(t, w.root, "cart").CheckError; got != "" {
				t.Errorf("after a good check the check error is still %q", got)
			}
			if _, err := os.Stat(filepath.Join(runDir, "push-conf")); !os.IsNotExist(err) {
				t.Errorf("the host still has its copy of the channel (%v)", err)
			}
		})
	}
}

func TestWatchKilledDuringItsPush(t *testing.T) {
	w := newWatching(t)
	w.record("cart", justPush)
	if sent := w.passElsewhere("die"); !slices.Equal(sent, justPush) {
		t.Fatalf("the killed pass sent %v, want it to have begun the push", sent)
	}
	w.always(endedAgo(10*time.Minute, remote.PushStatus{Claimed: true, ByLaptop: true}))
	w.pass()
	w.pass()
	w.want(0, 0)
	if want := "  push notification from this machine: " + cutShortText + "\n"; !strings.Contains(w.statusOf(), want) {
		t.Errorf("verify status does not say %q", want)
	}
}
