package cmd

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// notifiedRun records a run of phase verify-eta on helicon that was promised
// channels and has come to deliveries.
func notifiedRun(t *testing.T, channels []string, checkError string, deliveries ...localstore.Delivery) (string, detachedRun) {
	t.Helper()
	root := etaFixture(t, time.Now().UTC(), 100, etaBasis)
	rec := recordOf(t, root, "verify-eta")
	rec.Channels, rec.Deliveries, rec.CheckError = channels, deliveries, checkError
	rerecord(t, root, rec)
	return root, rec
}

// addedToStatus is what `verify status` prints of the recorded run beyond what it
// prints of the same run without a channel. The two must agree up to there.
func addedToStatus(t *testing.T, root string, rec detachedRun) string {
	t.Helper()
	got := statusOut(t)
	plain := rec
	plain.Channels, plain.Deliveries, plain.CheckError = nil, nil, ""
	rerecord(t, root, plain)
	today := statusOut(t)
	added, ok := strings.CutPrefix(got, today)
	if !ok {
		t.Fatalf("status changed what it says of the run itself:\n%s\nwithout a channel:\n%s", got, today)
	}
	return added
}

func failedDelivery(channel, reason string) localstore.Delivery {
	return localstore.Delivery{Channel: channel, State: localstore.DeliveryFailed, Reason: reason, At: time.Now().UTC()}
}

func claimedDelivery(channel string) localstore.Delivery {
	return localstore.Delivery{Channel: channel, State: localstore.DeliveryClaimed, At: time.Now().UTC()}
}

func deliveredDelivery(channel string) localstore.Delivery {
	return localstore.Delivery{Channel: channel, State: localstore.DeliveryDelivered, At: time.Now().UTC()}
}

const cutShortText = "sending was cut short, it may not have arrived"

// TestStatusShowsTheHostsPush: a push is reported when it failed or was cut short,
// and in every other case status is as it is for a run without a channel.
func TestStatusShowsTheHostsPush(t *testing.T) {
	result := func(r remote.PushResult, code int) remote.PushStatus {
		return remote.PushStatus{Claimed: true, Result: r, Code: code}
	}
	pushOnly := []string{localstore.ChannelPush}
	over, _ := finishedStatus()
	// A job sends its push once its exit code is written, so it still lives then.
	sending := over
	sending.Liveness = remote.LivenessAlive
	gone := over
	gone.DirExists = false

	for _, tc := range []struct {
		name     string
		st       remote.RunStatus
		push     remote.PushStatus
		channels []string
		record   []localstore.Delivery
		want     string
	}{
		{"http 403", over, result(remote.PushFailedHTTP, 403), pushOnly, nil,
			"  push from helicon failed: the server does not allow sending to this topic (HTTP 403)\n"},
		{"no address", over, result(remote.PushFailedCurl, 6), pushOnly, nil,
			"  push from helicon failed: the server's name was not found (curl exit 6)\n"},
		{"no proxy address", over, result(remote.PushFailedCurl, 5), pushOnly, nil,
			"  push from helicon failed: the proxy's name was not found (curl exit 5)\n"},
		{"no connection", over, result(remote.PushFailedCurl, 7), pushOnly, nil,
			"  push from helicon failed: no connection to the server could be made (curl exit 7)\n"},
		{"timed out", over, result(remote.PushFailedCurl, 28), pushOnly, nil,
			"  push from helicon failed: timed out, though it may have arrived (curl exit 28)\n"},
		{"no TLS", over, result(remote.PushFailedCurl, 35), pushOnly, nil,
			"  push from helicon failed: no secure connection to the server could be made (curl exit 35)\n"},
		{"connection lost", over, result(remote.PushFailedCurl, 56), pushOnly, nil,
			"  push from helicon failed: the connection was lost before the server answered, though it may have arrived (curl exit 56)\n"},
		{"certificate", over, result(remote.PushFailedCurl, 60), pushOnly, nil,
			"  push from helicon failed: the server's certificate is not trusted there (curl exit 60)\n"},
		{"another curl error", over, result(remote.PushFailedCurl, 3), pushOnly, nil,
			"  push from helicon failed: curl could not send it (curl exit 3)\n"},
		{"no curl", over, result(remote.PushFailedNoCurl, 0), pushOnly, nil,
			"  push from helicon failed: curl is not installed there\n"},
		{"no config", over, result(remote.PushFailedNoConfig, 0), pushOnly, nil,
			"  push from helicon failed: the host had no copy of the channel to send it with\n"},
		{"no claim", over, remote.PushStatus{Result: remote.PushFailedNoClaim}, pushOnly, nil,
			"  push from helicon failed: the host could not write to the run's directory\n"},
		{"unknown", over, result(remote.PushResultUnknown, 0), pushOnly, nil,
			"  push from helicon: the host recorded a result that this dross does not know, it may not have arrived\n"},
		{"cut short", over, remote.PushStatus{Claimed: true}, pushOnly, nil,
			"  push from helicon: " + cutShortText + "\n"},

		{"failed, and still ending", sending, result(remote.PushFailedHTTP, 403), pushOnly, nil,
			"  push from helicon failed: the server does not allow sending to this topic (HTTP 403)\n"},
		{"being sent", sending, remote.PushStatus{Claimed: true}, pushOnly, nil, ""},
		{"not sent yet", over, remote.PushStatus{}, pushOnly, nil, ""},
		{"delivered", over, result(remote.PushDelivered, 0), pushOnly, nil, ""},
		{"stopped", over, result(remote.PushStopped, 0), pushOnly, nil, ""},
		{"no push promised", over, result(remote.PushFailedHTTP, 403), []string{localstore.ChannelDesktop}, nil, ""},
		{"directory gone", gone, remote.PushStatus{Claimed: true}, pushOnly, nil, ""},
		{"claimed for the laptop", over, remote.PushStatus{Claimed: true, ByLaptop: true}, pushOnly, nil, ""},
		{"no claim, so the laptop took it", over,
			remote.PushStatus{Claimed: true, ByLaptop: true, Result: remote.PushFailedNoClaim}, pushOnly, nil, ""},
		{"delivered by the laptop", over, remote.PushStatus{Result: remote.PushFailedNoClaim}, pushOnly,
			[]localstore.Delivery{deliveredDelivery(localstore.ChannelPush)}, ""},
		{"failed from the laptop", over, remote.PushStatus{Claimed: true, ByLaptop: true}, pushOnly,
			[]localstore.Delivery{failedDelivery(localstore.ChannelPush, "timed out")},
			"  push notification from this machine failed: timed out\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, rec := notifiedRun(t, tc.channels, "", tc.record...)
			tc.st.Push = tc.push
			stubStatus(t, tc.st, nil)
			if got := addedToStatus(t, root, rec); got != tc.want {
				t.Errorf("status adds %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCollectIsTheSameAfterAFailedPush: neither the exit code nor the records of a
// collect can tell that the push failed.
func TestCollectIsTheSameAfterAFailedPush(t *testing.T) {
	const id = "collect"
	collected := func(push remote.PushStatus, deliveries ...localstore.Delivery) (tests, verdict string, err error) {
		root := filepath.Join(collectRepo(t, id), RootDirName)
		rec := recordOf(t, root, id)
		rec.Channels, rec.Deliveries = bothChannels, deliveries
		rerecord(t, root, rec)
		st, _ := finishedStatus()
		st.Push = push
		stubStatus(t, st, nil)
		if out := statusOut(t); strings.Contains(out, "failed") != (len(deliveries) > 0) {
			t.Errorf("fixture: status shows no failed delivery, or one that is not there:\n%s", out)
		}
		captureStderr(t, func() { captureStdout(t, func() { err = collectDetached(id) }) })

		testsPath, verifyPath := verify.FilePaths(root, id)
		return sameInEveryRepo(t, testsPath), sameInEveryRepo(t, verifyPath), err
	}
	wantTests, wantVerdict, wantErr := collected(remote.PushStatus{Claimed: true, Result: remote.PushDelivered})
	tests, verdict, err := collected(remote.PushStatus{Claimed: true, Result: remote.PushFailedHTTP, Code: 403},
		failedDelivery(localstore.ChannelDesktop, "timed out"))
	if wantErr != nil || err != nil {
		t.Fatalf("collect = %v after a failed push and %v after a delivered one, want neither to fail", err, wantErr)
	}
	if tests != wantTests {
		t.Errorf("tests.json is\n%s\nafter a failed push, and after a delivered one\n%s", tests, wantTests)
	}
	if verdict != wantVerdict {
		t.Errorf("verify.toml is\n%s\nafter a failed push, and after a delivered one\n%s", verdict, wantVerdict)
	}
}

// ofThisRepo matches what differs between two repos made alike: commits, and when
// things were written.
var ofThisRepo = regexp.MustCompile(`\b[0-9a-f]{40}\b|\b\d{4}-\d\d-\d\dT[0-9:.]+Z`)

// sameInEveryRepo is the file at path without what is only this repo's.
func sameInEveryRepo(t *testing.T, path string) string {
	t.Helper()
	return ofThisRepo.ReplaceAllString(mustRead(t, path), "X")
}

// TestStatusShowsThisMachinesDeliveries, whether or not the host answers.
func TestStatusShowsThisMachinesDeliveries(t *testing.T) {
	over, _ := finishedStatus()
	failed := failedDelivery(localstore.ChannelDesktop, "osascript exited 1")
	const failedLine = "  desktop notification from this machine failed: osascript exited 1\n"
	for _, tc := range []struct {
		name       string
		state      string
		st         remote.RunStatus
		err        error
		deliveries []localstore.Delivery
		want       string
	}{
		{"failed", "running", over, nil, []localstore.Delivery{failed}, failedLine},
		{"failed, host unreachable", "running", remote.RunStatus{}, errUnreachable, []localstore.Delivery{failed}, failedLine},
		{"failed, host of a dead run unreachable", stateDead, remote.RunStatus{}, errUnreachable, []localstore.Delivery{failed}, failedLine},
		{"cut short", "running", over, nil, []localstore.Delivery{claimedDelivery(localstore.ChannelDesktop)},
			"  desktop notification from this machine: " + cutShortText + "\n"},
		{"both", "running", over, nil, []localstore.Delivery{failed, claimedDelivery(localstore.ChannelPush)},
			failedLine + "  push notification from this machine: " + cutShortText + "\n"},
		{"all delivered", "running", over, nil,
			[]localstore.Delivery{deliveredDelivery(localstore.ChannelDesktop), deliveredDelivery(localstore.ChannelPush)}, ""},
		{"none sent", "running", over, nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, rec := notifiedRun(t, bothChannels, "", tc.deliveries...)
			rec.State = tc.state
			rerecord(t, root, rec)
			stubStatus(t, tc.st, tc.err)
			if got := addedToStatus(t, root, rec); got != tc.want {
				t.Errorf("status adds %q, want %q", got, tc.want)
			}
		})
	}
}

// TestStatusWaitsForASendUnderWay: a claim whose sender is still at work is not one
// that was cut short. Status says what the send came to.
func TestStatusWaitsForASendUnderWay(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(root string, rec detachedRun) error
		want string
	}{
		{"delivered", func(root string, rec detachedRun) error {
			return localstore.FinishNotification(root, filepath.Dir(root), rec.Phase, rec.RunID, deliveredDelivery(localstore.ChannelDesktop))
		}, ""},
		{"failed", func(root string, rec detachedRun) error {
			return localstore.FinishNotification(root, filepath.Dir(root), rec.Phase, rec.RunID, failedDelivery(localstore.ChannelDesktop, "timed out"))
		}, "  desktop notification from this machine failed: timed out\n"},
		{"delivered, and another begun", func(root string, rec detachedRun) error {
			repoDir := filepath.Dir(root)
			if err := localstore.FinishNotification(root, repoDir, rec.Phase, rec.RunID, deliveredDelivery(localstore.ChannelDesktop)); err != nil {
				return err
			}
			return localstore.ClaimNotification(root, repoDir, rec.Phase, rec.RunID, localstore.ChannelPush, time.Now().UTC())
		}, ""},
		{"retired meanwhile", func(root string, rec detachedRun) error {
			_, err := localstore.ClearDetachedRun(root, filepath.Dir(root), rec.Phase)
			return err
		}, ""},
		{"replaced meanwhile", func(root string, rec detachedRun) error {
			repoDir := filepath.Dir(root)
			if _, err := localstore.ClearDetachedRun(root, repoDir, rec.Phase); err != nil {
				return err
			}
			rec.RunID = "r-next"
			return recordDetachedRun(root, repoDir, rec)
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, rec := notifiedRun(t, bothChannels, "", claimedDelivery(localstore.ChannelDesktop))
			over, _ := finishedStatus()
			held, asked, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			orig := detachStatus
			t.Cleanup(func() { detachStatus = orig })
			detachStatus = func(remote.Target, string) (remote.RunStatus, error) {
				close(asked)
				return over, nil
			}
			go func() {
				done <- gatestate.WithNotify(filepath.Dir(root), func() error {
					close(held)
					<-asked // status has read the claim by now
					time.Sleep(200 * time.Millisecond)
					return tc.end(root, rec)
				})
			}()
			<-held
			got := statusOut(t)
			if err := <-done; err != nil {
				t.Fatalf("the sender: %v", err)
			}
			stubStatus(t, over, nil)
			rec.Channels, rec.Deliveries = nil, nil
			rerecord(t, root, rec)
			if want := statusOut(t) + tc.want; got != want {
				t.Errorf("status said\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// TestStatusWithoutTheNotifyLock cannot tell a send under way from one cut short. It
// says so, and still shows what is certain.
func TestStatusWithoutTheNotifyLock(t *testing.T) {
	root, _ := notifiedRun(t, bothChannels, "",
		claimedDelivery(localstore.ChannelPush), failedDelivery(localstore.ChannelDesktop, "timed out"))
	// A directory is where the lock's file goes.
	mustWrite(t, filepath.Join(gatestate.Path(filepath.Dir(root), "notify.lock"), "x"), "")
	over, _ := finishedStatus()
	stubStatus(t, over, nil)
	var out string
	errOut := captureStderr(t, func() { out = statusOut(t) })
	if !strings.Contains(errOut, "warning: ") || !strings.Contains(errOut, "r-eta") {
		t.Errorf("no warning names the run:\n%s", errOut)
	}
	if strings.Contains(out, "cut short") || !strings.Contains(out, "  desktop notification from this machine failed: timed out\n") {
		t.Errorf("status claims what it could not check, or leaves out what it knows:\n%s", out)
	}
}

// TestStatusShowsTheWatchersLastError: it is on record here, so it is shown with the
// host out of reach as well as when only the watcher cannot reach it.
func TestStatusShowsTheWatchersLastError(t *testing.T) {
	over, _ := finishedStatus()
	for _, tc := range []struct {
		name  string
		st    remote.RunStatus
		err   error
		error string
		want  string
	}{
		{"host answers", over, nil, "ssh: permission denied", "  the watcher could not reach helicon: ssh: permission denied\n"},
		{"host unreachable", remote.RunStatus{}, errUnreachable, "ssh: permission denied", "  the watcher could not reach helicon: ssh: permission denied\n"},
		{"several lines", over, nil, "ssh:\n  denied\x1b[2J\r\n", "  the watcher could not reach helicon: ssh: denied [2J\n"},
		{"none", over, nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, rec := notifiedRun(t, bothChannels, tc.error)
			stubStatus(t, tc.st, tc.err)
			if got := addedToStatus(t, root, rec); got != tc.want {
				t.Errorf("status adds %q, want %q", got, tc.want)
			}
		})
	}
}

// TestStatusWithoutAChannelIsUnchanged, which a run of an earlier dross is too: there
// is nothing that such a run could have been told of, whatever else is there.
func TestStatusWithoutAChannelIsUnchanged(t *testing.T) {
	stubStatusNow(t, time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
	etaFixture(t, time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC), 100, etaBasis)
	st, _ := finishedStatus()
	st.Push = remote.PushStatus{Claimed: true}
	stubStatus(t, st, nil)
	want := "verify-eta  r-eta on helicon  dispatched 2026-12-24T11:00:00Z\n" +
		"  state    finished (exit 0) — collect with `dross verify results verify-eta`\n"
	if got := statusOut(t); got != want {
		t.Errorf("status prints\n%s\nwant\n%s", got, want)
	}
}
