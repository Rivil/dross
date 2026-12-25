package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/notify"
	"github.com/Rivil/dross/internal/remote"
)

// printNotifications says, below a run's state in `verify status`, which of its
// notifications failed or were cut short, and why the watcher's last look at the run
// failed. Of anything else it says nothing: a delivered one is no news, and one still
// to come has not failed.
//
// st is what the host answered, and zero when it did not. The host's own push is only
// known from there, the rest is on record here.
func printNotifications(root string, rec localstore.DetachedRun, st remote.RunStatus) {
	if len(rec.Channels) == 0 {
		return
	}
	if line := hostPushLine(rec, st); line != "" {
		Printf("  %s\n", line)
	}
	for _, d := range settledDeliveries(root, rec) {
		what := d.Channel + " notification from this machine"
		switch d.State {
		case localstore.DeliveryDelivered:
		case localstore.DeliveryFailed:
			Printf("  %s %s\n", what, d.Describe())
		default:
			Printf("  %s: sending was %s\n", what, d.Describe())
		}
	}
	if rec.CheckError != "" {
		Printf("  the watcher could not reach %s: %s\n", rec.Host, onOneLine(rec.CheckError))
	}
}

// settledDeliveries is what became of the notifications this machine sent for rec's
// run, without one that is being sent.
//
// A claim in rec is a send under way or one that was cut short. Its sender has held
// gatestate.WithNotify since before the claim, so once that lock has been ours the send
// is over, and a claim that is still there was cut short. One that is not in rec may be
// a later sender's, and is left out. A run retired by then has nothing left to say.
//
// The record is read after the lock is let go and not inside it: reading asks git
// whether local.toml is tracked, and nothing run under gatestate's locks starts a
// process (TestEverySpawnSiteGatedOrExempt).
func settledDeliveries(root string, rec localstore.DetachedRun) []localstore.Delivery {
	if !slices.ContainsFunc(rec.Deliveries, isClaimed) {
		return rec.Deliveries
	}
	repoDir := filepath.Dir(root)
	var now *localstore.DetachedRun
	err := gatestate.WithNotify(repoDir, func() error { return nil })
	if err == nil {
		now, err = localstore.FindDetachedRun(root, repoDir, rec.Phase)
	}
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "warning: could not check whether a notification of run %s is still being sent: %v\n", rec.RunID, err)
		return slices.DeleteFunc(slices.Clone(rec.Deliveries), isClaimed)
	case now == nil || now.RunID != rec.RunID:
		return nil
	}
	return slices.DeleteFunc(now.Deliveries, func(d localstore.Delivery) bool {
		return isClaimed(d) && !slices.ContainsFunc(rec.Deliveries, func(had localstore.Delivery) bool {
			return had.Channel == d.Channel
		})
	})
}

// isClaimed reports whether d is a send that has no result yet.
func isClaimed(d localstore.Delivery) bool { return d.State == localstore.DeliveryClaimed }

// hostPushLine says how the push that rec's host sent went wrong, and is empty when it
// did not, or is not known to have.
//
// It is empty too once the laptop has taken the push over, which it does only for one
// the host did not send: how that went is in the laptop's record. So it is for a push
// that was stopped, since whoever retired the run asked for that, and for a run
// directory that is gone, whose files may have been read half removed.
func hostPushLine(rec localstore.DetachedRun, st remote.RunStatus) string {
	push := st.Push
	taken := push.ByLaptop || slices.ContainsFunc(rec.Deliveries, func(d localstore.Delivery) bool {
		return d.Channel == localstore.ChannelPush
	})
	if taken || !st.DirExists || !slices.Contains(rec.Channels, localstore.ChannelPush) {
		return ""
	}
	what := "push from " + rec.Host
	switch push.Result {
	case remote.PushDelivered, remote.PushStopped:
		return ""
	case "":
		// The job is what sends it, so while that lives the sender is at work.
		if !push.Claimed || st.Liveness == remote.LivenessAlive {
			return ""
		}
		return what + ": sending was " + localstore.Delivery{State: localstore.DeliveryClaimed}.Describe()
	case remote.PushResultUnknown:
		return what + ": the host recorded a result that this dross does not know, it may not have arrived"
	}
	return what + " failed: " + hostPushReason(push)
}

// hostPushReason words a failed result of the host's sender. All the host gives is
// which result it was and a number.
func hostPushReason(push remote.PushStatus) string {
	switch push.Result {
	case remote.PushFailedHTTP:
		return notify.HTTPReason(push.Code)
	case remote.PushFailedCurl:
		return fmt.Sprintf("%s (curl exit %d)", curlReason(push.Code), push.Code)
	case remote.PushFailedNoCurl:
		return "curl is not installed there"
	case remote.PushFailedNoConfig:
		return "the host had no copy of the channel to send it with"
	case remote.PushFailedNoClaim:
		return "the host could not write to the run's directory"
	default:
		return "no reason was recorded"
	}
}

// curlReason says what curl's exit code means for a push. After some of them the
// server may have taken the push all the same.
func curlReason(code int) string {
	switch code {
	case 5:
		return "the proxy's name was not found"
	case 6:
		return "the server's name was not found"
	case 7:
		return "no connection to the server could be made"
	case 28:
		return "timed out, though it may have arrived"
	case 35:
		return "no secure connection to the server could be made"
	case 52, 55, 56:
		return "the connection was lost before the server answered, though it may have arrived"
	case 60:
		return "the server's certificate is not trusted there"
	default:
		return "curl could not send it"
	}
}

// onOneLine is text that another program had a part in, as one line that a terminal
// only displays.
func onOneLine(s string) string {
	return oneLine(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s))
}
