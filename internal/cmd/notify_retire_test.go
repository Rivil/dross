package cmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/remote"
)

// retiring is a command about to retire run runID, which rec is the record of.
type retiring struct {
	root string
	rec  detachedRun
	// run is the command. It returns an error only when that is how it ends once it
	// has retired the run.
	run func() error
	// meanwhile is run while the command is under way, before it notes or clears
	// anything. Nil does nothing.
	meanwhile func()
}

func (r *retiring) during() {
	if r.meanwhile != nil {
		r.meanwhile()
	}
}

func (r *retiring) claim(channel string) error {
	return localstore.ClaimNotification(r.root, filepath.Dir(r.root), r.rec.Phase, r.rec.RunID, channel, time.Now().UTC())
}

// deliver has the laptop send channel's notification.
func (r *retiring) deliver(t *testing.T, channel string) {
	t.Helper()
	if err := r.claim(channel); err != nil {
		t.Fatal(err)
	}
	if err := localstore.FinishNotification(r.root, filepath.Dir(r.root), r.rec.Phase, r.rec.RunID,
		localstore.Delivery{Channel: channel, State: localstore.DeliveryDelivered, At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
}

// hostEnd is how a run's host stands to the command that retires the run: its push,
// and what it answers to the script that stops it.
type hostEnd struct {
	push remote.PushStatus
	err  error
	// silent is a script that does not say that the push is stopped.
	silent bool
}

// answer is what a script prints and ends with, with rest after what it says of the
// push. A host that was not reached prints nothing.
func (h hostEnd) answer(rest string) (string, error) {
	if errors.Is(h.err, remote.ErrTransport) {
		return "", h.err
	}
	if h.silent {
		return rest, h.err
	}
	return "welcome\nnotification stopped\n" + rest, h.err
}

var bothChannels = []string{localstore.ChannelDesktop, localstore.ChannelPush}

func retiringCollect(t *testing.T, channels []string, h hostEnd) *retiring {
	const id = "collect"
	r := &retiring{root: filepath.Join(collectRepo(t, id), RootDirName)}
	r.rec = recordOf(t, r.root, id)
	r.rec.Channels = channels
	rerecord(t, r.root, r.rec)
	st, _ := finishedStatus()
	st.Push = h.push
	stubStatus(t, st, nil)
	fetch := detachFetchReports // collectRepo restores it
	detachFetchReports = func(tg remote.Target, localRoot string, steps []mutation.PackageStep) error {
		r.during()
		return fetch(tg, localRoot, steps)
	}
	stubCleanup(t, func(hostCall) (string, error) { return h.answer("") })
	r.run = func() error { return collectDetached(id) }
	return r
}

func retiringCancel(t *testing.T, channels []string, h hostEnd) *retiring {
	r := &retiring{root: cancelFixture(t)}
	r.rec = recordOf(t, r.root, "p")
	r.rec.Channels = channels
	rerecord(t, r.root, r.rec)
	stubCleanup(t, func(hostCall) (string, error) {
		if h.err != nil {
			return h.answer("")
		}
		return h.answer("cancel: killed\n")
	})
	r.run = func() error {
		r.during()
		return cancelDetached("p")
	}
	return r
}

// retiringReplace dispatches over a run that has come to status.
func retiringReplace(status func() (remote.RunStatus, error), state string) func(*testing.T, []string, hostEnd) *retiring {
	return func(t *testing.T, channels []string, h hostEnd) *retiring {
		r := &retiring{root: chdirDross(t), rec: oldRun()}
		r.rec.Channels, r.rec.State = channels, state
		rerecord(t, r.root, r.rec)
		d := &detachRecorder{status: func() (remote.RunStatus, error) {
			st, err := status()
			st.Push = h.push
			return st, err
		}}
		d.onStep = func(step string) {
			if step == "spawn" {
				r.during()
			}
		}
		d.install(t)
		stubCleanup(t, func(hostCall) (string, error) { return h.answer("") })
		r.run = func() error { return redispatch(r.root) }
		return r
	}
}

func retiringReuse(t *testing.T, channels []string, h hostEnd) *retiring {
	l, run, e, _ := reusable(t, "pkg/a.go")
	r := &retiring{root: l.root(), rec: *run}
	r.rec.Channels = channels
	rerecord(t, r.root, r.rec)
	e.st = cutShort()
	e.st.Push = h.push
	r.run = func() error {
		// As in twoLegs.over, but a drop is answered by h.
		l.rec = &detachRecorder{status: func() (remote.RunStatus, error) { return e.st, e.stErr }}
		l.rec.install(t)
		stubCleanup(t, func(c hostCall) (string, error) {
			if strings.Contains(c.script, "runlog=") {
				return e.log, e.logErr
			}
			return h.answer("")
		})
		var out string
		return runCmdCapturing(t, &out, Verify(), l.id)
	}
	return r
}

// TestRetiringWaitsForTheSender: the sender lets go of the lock only a while after the
// run is off the record. So a command that does not wait returns too early, and one
// that waits before it clears the record leaves the sender waiting for that.
func TestRetiringWaitsForTheSender(t *testing.T) {
	replaced := func(setup func(*testing.T, []string, hostEnd) *retiring) func(*testing.T, []string, hostEnd) *retiring {
		return func(t *testing.T, channels []string, h hostEnd) *retiring {
			r := setup(t, channels, h)
			r.meanwhile = func() { replaceMeanwhile(t, r.root, r.rec.Phase) }
			return r
		}
	}
	// Replaced after the cancel has read the record, which is when it asks the host.
	cancelReplaced := func(t *testing.T, channels []string, h hostEnd) *retiring {
		r := retiringCancel(t, channels, h)
		stubCleanup(t, func(hostCall) (string, error) {
			replaceMeanwhile(t, r.root, r.rec.Phase)
			return "cancel: nothing to kill\n", nil
		})
		return r
	}
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, []string, hostEnd) *retiring
		fails bool
	}{
		{"collect", retiringCollect, false},
		{"cancel", retiringCancel, false},
		{"replace", retiringReplace(failedStatus, "running"), false},
		{"verify that used up the results", retiringReuse, false},
		{"collect, replaced meanwhile", replaced(retiringCollect), false},
		{"cancel, replaced meanwhile", cancelReplaced, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.setup(t, bothChannels, hostEnd{})
			repoDir := filepath.Dir(r.root)
			held, done := make(chan struct{}), make(chan struct{})
			var sent atomic.Bool
			go func() {
				defer close(done)
				if err := gatestate.WithNotify(repoDir, func() error {
					err := r.claim(localstore.ChannelDesktop)
					close(held)
					if err != nil {
						return err
					}
					deadline := time.Now().Add(30 * time.Second)
					for {
						now, err := localstore.FindDetachedRun(r.root, repoDir, r.rec.Phase)
						if err != nil {
							return err
						}
						if now == nil || now.RunID != r.rec.RunID {
							break
						}
						if time.Now().After(deadline) {
							return errors.New("the run stayed on record for as long as the sender held the lock")
						}
						time.Sleep(5 * time.Millisecond)
					}
					time.Sleep(400 * time.Millisecond)
					sent.Store(true)
					return nil
				}); err != nil {
					t.Errorf("the sender: %v", err)
				}
			}()
			<-held

			var err error
			captureStderr(t, func() { captureStdout(t, func() { err = r.run() }) })
			early := !sent.Load()
			<-done
			if (err != nil) != tc.fails {
				t.Fatalf("the command = %v, want an error: %v", err, tc.fails)
			}
			if early {
				t.Error("the command returned while a notification was still being sent")
			}
			if err := r.claim(localstore.ChannelPush); !errors.Is(err, localstore.ErrClaimRefused) {
				t.Errorf("a claim after the return = %v, want it refused", err)
			}
		})
	}
}

// TestCollectOfAFailedRunLeavesItsNotification for the watcher to send.
func TestCollectOfAFailedRunLeavesItsNotification(t *testing.T) {
	r := retiringCollect(t, bothChannels, hostEnd{})
	st, _ := failedStatus()
	stubStatus(t, st, nil)
	var err error
	captureStderr(t, func() { captureStdout(t, func() { err = r.run() }) })
	if exitCodeOf(err) != exitResultsFailed {
		t.Fatalf("collect = %v, want exit code %d", err, exitResultsFailed)
	}
	for _, channel := range bothChannels {
		if err := r.claim(channel); err != nil {
			t.Errorf("the %s notification can't be sent any more: %v", channel, err)
		}
	}
}

// TestRetiringSaysThatThePushMayStillCome: what a command says is compared with what
// it says of a run that was promised nothing. The one difference there can be is the
// warning, and it is there only when the host did not say that it stopped a push that
// it had still to send.
func TestRetiringSaysThatThePushMayStillCome(t *testing.T) {
	delivered := remote.PushStatus{Claimed: true, Result: remote.PushDelivered}
	refused := remote.PushStatus{Claimed: true, Result: remote.PushFailedHTTP, Code: 403}
	desktop := []string{localstore.ChannelDesktop}
	ran := remote.Classify("ssh", "helicon", 1)

	type variant struct {
		name     string
		channels []string
		push     remote.PushStatus
		laptop   bool // the laptop sends the push while the command is under way
		hostErr  error
		silent   bool // the script does not say that the push is stopped
		warns    bool
	}
	promised := variant{"promised", bothChannels, remote.PushStatus{}, false, errUnreachable, false, true}
	sending := variant{"claimed by the host", bothChannels, remote.PushStatus{Claimed: true}, false, errUnreachable, false, true}
	unpromised := variant{"desktop alone", desktop, remote.PushStatus{}, false, errUnreachable, false, false}
	hostSent := variant{"delivered by the host", bothChannels, delivered, false, errUnreachable, false, false}
	hostFailed := variant{"failed on the host", bothChannels, refused, false, errUnreachable, false, false}
	laptopHas := variant{"claimed for the laptop", bothChannels, remote.PushStatus{Claimed: true, ByLaptop: true}, false, errUnreachable, false, false}
	laptopSent := variant{"delivered by the laptop", bothChannels, remote.PushStatus{}, true, errUnreachable, false, false}
	// The script stopped the push before it did what failed here.
	scriptRan := variant{"the script failed at the tree", bothChannels, remote.PushStatus{}, false, ran, false, false}
	reachable := variant{"reachable", bothChannels, remote.PushStatus{}, false, nil, false, false}
	unstopped := variant{"the script could not stop it", bothChannels, remote.PushStatus{}, false, nil, true, true}
	unstoppedFailed := variant{"the script could not stop it, and failed", bothChannels, remote.PushStatus{}, false, ran, true, true}
	killed := variant{"ssh was killed", bothChannels, remote.PushStatus{}, false, remote.Classify("ssh", "helicon", -1), true, true}
	unpromisedUnstopped := variant{"desktop alone, not stopped", desktop, remote.PushStatus{}, false, nil, true, false}
	deadRun := promised
	deadRun.name, deadRun.warns = "never sent by a dead run", false

	answered := []variant{scriptRan, reachable, unstopped, unstoppedFailed, killed, unpromisedUnstopped}
	all := append([]variant{promised, sending, unpromised, hostSent, hostFailed, laptopHas, laptopSent}, answered...)
	for _, tc := range []struct {
		name     string
		setup    func(*testing.T, []string, hostEnd) *retiring
		variants []variant
	}{
		{"collect", retiringCollect, all},
		// It does not read the state of the run, so only the record can say.
		{"cancel", retiringCancel, append([]variant{promised, unpromised, laptopSent}, answered...)},
		{"replace a failed run", retiringReplace(failedStatus, "running"), all},
		{"replace one seen failed", retiringReplace(unreadStatus, stateFailed), append([]variant{promised, unpromised, laptopSent}, answered...)},
		{"replace one that can't be collected", retiringReplace(finishedStatus, stateUncollectable), all},
		{"replace one seen dead", retiringReplace(unreadStatus, stateDead), []variant{deadRun}},
		{"verify that used up the results", retiringReuse, append([]variant{promised, unpromised}, answered...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// said is what the command writes to stderr and returns, and the warning
			// that may be in it.
			said := func(t *testing.T, v variant) (string, string) {
				r := tc.setup(t, v.channels, hostEnd{v.push, v.hostErr, v.silent})
				if v.laptop {
					r.meanwhile = func() { r.deliver(t, localstore.ChannelPush) }
				}
				var err error
				errOut := captureStderr(t, func() { captureStdout(t, func() { err = r.run() }) })
				// A cancel that did not hear from the host clears the record and
				// says so in an error.
				if err != nil && (tc.name != "cancel" || v.hostErr == nil) {
					t.Fatalf("the command did not complete: %v", err)
				}
				now, ferr := localstore.FindDetachedRun(r.root, filepath.Dir(r.root), r.rec.Phase)
				if ferr != nil || now != nil && now.RunID == r.rec.RunID {
					t.Errorf("the run is still on record: %+v, %v", now, ferr)
				}
				out := fmt.Sprintf("%s%v", errOut, err)
				if now != nil {
					out = strings.ReplaceAll(out, now.RunID, "NEW")
				}
				return strings.ReplaceAll(out, r.rec.RunID, "OLD"),
					fmt.Sprintf("warning: %s may still send the push notification of run OLD: it could not be told to stop\n", r.rec.Host)
			}
			for _, v := range tc.variants {
				t.Run(v.name, func(t *testing.T) {
					var plain string
					t.Run("no channel", func(t *testing.T) {
						plain, _ = said(t, variant{hostErr: v.hostErr, silent: v.silent})
					})
					got, warning := said(t, v)
					n := strings.Count(got, warning)
					if want := map[bool]int{true: 1}[v.warns]; n != want {
						t.Errorf("warned %d times that the push may still come, want %d:\n%s", n, want, got)
					}
					if rest := strings.ReplaceAll(got, warning, ""); rest != plain {
						t.Errorf("besides the warning it says\n%s\nwant what it says without a channel:\n%s", rest, plain)
					}
				})
			}
		})
	}
}

// TestRetiringWithoutTheNotifyLock: a directory is where the lock's file goes.
func TestRetiringWithoutTheNotifyLock(t *testing.T) {
	r := retiringCollect(t, bothChannels, hostEnd{})
	repoDir := filepath.Dir(r.root)
	mustWrite(t, filepath.Join(gatestate.Path(repoDir, "notify.lock"), "x"), "")
	if err := gatestate.WithNotify(repoDir, func() error { return nil }); err == nil {
		t.Fatal("fixture: the lock can be taken")
	}
	var err error
	errOut := captureStderr(t, func() { captureStdout(t, func() { err = r.run() }) })
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	warned := slices.ContainsFunc(strings.Split(errOut, "\n"), func(line string) bool {
		return strings.HasPrefix(line, "warning: ") && strings.Contains(line, "notify.lock") && strings.Contains(line, r.rec.RunID)
	})
	if !warned {
		t.Errorf("no warning names the lock and the run:\n%s", errOut)
	}
	assertCollectArtefacts(t, repoDir, r.rec.Phase)
	assertRunCleared(t, r.root, r.rec.Phase)
	wantLeftovers(t, r.root)
}
