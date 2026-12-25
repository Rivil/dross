package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/notify"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
)

// The laptop's watcher. launchd runs `dross notify watch <repo>` every two minutes
// for as long as a run of that repo has news to come (notify.Install), and each time
// it makes one pass and exits. It shows the desktop notification of every run that
// ended, and sends the push of one whose host did not.
//
// A pass must not take longer than its limits below allow, however many hosts there
// are: with the pause between two passes they are what keeps news within 5 minutes.
// So the hosts are asked all at once, and so are the claims and sends that follow.

// NotifyWatch is the command launchd runs.
const NotifyWatch = "dross notify watch"

const (
	// pushGrace is how long after a run's end its push is left to the host, which
	// claims it before the first attempt to send.
	pushGrace = 60 * time.Second
	// hostAnswerLimit bounds each of the two things a pass asks of a host: how the
	// run is, and to leave its push to this machine.
	hostAnswerLimit = 45 * time.Second
)

// watchHostLimit is a var so a test need not wait that long.
var watchHostLimit = hostAnswerLimit

// claimHostPush asks a run's host to leave the run's push to this machine. Swapped in
// tests.
var claimHostPush = func(t remote.Target, runDir string) (remote.PushClaim, error) {
	script, err := remote.PushClaimScript(t, runDir)
	if err != nil {
		return "", err
	}
	out, err := remote.ExecScript(t, script)
	if err != nil {
		return "", err
	}
	return remote.ParsePushClaim(out)
}

// removeWatcher is a var so a test unloads no launchd job.
var removeWatcher = notify.Remove

func notifyWatch() *cobra.Command {
	return &cobra.Command{
		Use:    "watch <repo>",
		Short:  "Send word of the repo's detached runs that have ended, once; launchd runs this",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			return watchOnce(args[0])
		},
	}
}

// watchOnce makes one pass over the detached runs of repo, and removes the launchd
// job once there is nothing left for it to do. An error leaves the job in place: the
// next pass may fare better.
//
// The repo comes from the argument alone, since launchd starts the job in /.
func watchOnce(repo string) error {
	repoDir, err := filepath.Abs(repo)
	if err != nil {
		return err
	}
	w := &watcher{root: filepath.Join(repoDir, RootDirName), repoDir: repoDir}
	if _, err := os.Stat(w.root); errors.Is(err, fs.ErrNotExist) {
		// Without the lock: its file is in there, and taking it would make the
		// directory again.
		return removeWatcher(repoDir)
	} else if err != nil {
		return err
	}
	runs, err := localstore.ReadDetachedRuns(w.root, repoDir)
	if err != nil {
		return err
	}
	w.look(runs)

	release, err := holdNotify(repoDir)
	if err != nil {
		return err
	}
	defer release()
	// Read only now, so that a channel turned off while the hosts were asked is off.
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if w.cfg, err = notify.Load(notify.Path(home)); err != nil {
		return err
	}
	w.tell()

	// Read again, under the lock that a dispatch installs the job under: a run that
	// was recorded since the first read still needs it.
	if runs, err = localstore.ReadDetachedRuns(w.root, repoDir); err != nil {
		return err
	}
	if slices.ContainsFunc(runs, w.open) {
		return nil
	}
	// This may end the process, so nothing comes after it.
	return removeWatcher(repoDir)
}

// holdNotify takes the lock of gatestate.WithNotify and returns the function that
// lets it go.
//
// What is done under the lock starts processes, ssh and git among them. It is not
// passed to WithNotify as its fn, because the audit of spawn sites could then not tell
// which command starts them (TestEverySpawnSiteGatedOrExempt).
func holdNotify(repoDir string) (release func(), err error) {
	held, done := make(chan struct{}), make(chan struct{})
	ended := make(chan error, 1)
	go func() {
		ended <- gatestate.WithNotify(repoDir, func() error {
			close(held)
			<-done
			return nil
		})
	}()
	select {
	case <-held:
		return func() {
			close(done)
			<-ended
		}, nil
	case err := <-ended:
		return nil, err
	}
}

// watcher is one pass over a repo's runs.
type watcher struct {
	root, repoDir string
	cfg           notify.Config
	// seen is every run whose host answered in this pass.
	seen []*watchedRun
}

// watchedRun is a run as its host just told of it.
type watchedRun struct {
	rec     localstore.DetachedRun
	st      remote.RunStatus
	verdict runVerdict
	// hostSends is whether the push is the host's, however that went, or was stopped
	// there.
	hostSends bool
}

// look asks the hosts of runs, all at once, how each run is that has a notification
// still to come. Why one could not say goes into the run's record.
func (w *watcher) look(runs []localstore.DetachedRun) {
	answers := make([]*watchedRun, len(runs))
	var wg sync.WaitGroup
	for i, rec := range runs {
		if len(unsentChannels(rec)) == 0 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			// The target is the record's own. Today's grants also want every name in
			// mutation_remote_env set, which it is not under launchd.
			target := remote.Target{Host: rec.Host, Workdir: rec.Workdir}
			got, err := answerInTime(func() (hostAnswer, error) {
				st, err := detachStatus(target, rec.RunDir)
				return hostAnswer{status: st}, err
			})
			w.noteCheck(rec, err)
			if err != nil {
				return
			}
			st := got.status
			// A result can be there without a claim, which was looked for first.
			host := !st.Push.ByLaptop &&
				(st.Push.Claimed || st.Push.Result != "" && st.Push.Result != remote.PushFailedNoClaim)
			answers[i] = &watchedRun{rec: rec, st: st, verdict: judgeRun(rec, st), hostSends: host}
		}()
	}
	wg.Wait()
	for _, r := range answers {
		if r != nil {
			w.seen = append(w.seen, r)
		}
	}
}

// hostAnswer is what a host said to one of the two things it is asked.
type hostAnswer struct {
	status remote.RunStatus
	claim  remote.PushClaim
}

// answerInTime is what ask returns, or an error when that takes longer than a host is
// given. A late answer is dropped.
func answerInTime(ask func() (hostAnswer, error)) (hostAnswer, error) {
	type outcome struct {
		got hostAnswer
		err error
	}
	answered := make(chan outcome, 1) // buffered, so a late answer blocks nobody
	go func() {
		got, err := ask()
		answered <- outcome{got, err}
	}()
	select {
	case o := <-answered:
		return o.got, o.err
	case <-time.After(watchHostLimit):
		return hostAnswer{}, fmt.Errorf("no answer within %s", watchHostLimit)
	}
}

// noteCheck records why rec's host could not be asked, or with a nil failure that it
// could.
func (w *watcher) noteCheck(rec localstore.DetachedRun, failure error) {
	msg := ""
	if failure != nil {
		msg = failure.Error()
	}
	if err := localstore.SetCheckError(w.root, w.repoDir, rec.Phase, rec.RunID, msg); err != nil {
		warnWatch(rec, err)
	}
}

// tell sends what is due, all at once, and returns when every send has ended. The
// caller holds the notify lock.
func (w *watcher) tell() {
	var wg sync.WaitGroup
	for _, r := range w.seen {
		if !r.over() {
			continue
		}
		now, err := w.current(r.rec)
		if err != nil {
			warnWatch(r.rec, err)
		}
		if now == nil {
			continue
		}
		for _, channel := range unsentChannels(*now) {
			if !w.isOn(channel) {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				if channel == localstore.ChannelPush {
					w.push(r)
				} else {
					title, body := w.text(r)
					w.deliver(r.rec, channel, func() notify.Result { return sendDesktop(title, body) })
				}
			}()
		}
	}
	wg.Wait()
}

// current is rec's run as it is on record now, and nil when it is another one, or is
// being collected or cancelled. ClaimNotification asks the same again as it claims.
// Asking before the host is told to leave the push here spares a run its push when the
// cancel comes to nothing.
func (w *watcher) current(rec localstore.DetachedRun) (*localstore.DetachedRun, error) {
	now, err := localstore.FindDetachedRun(w.root, w.repoDir, rec.Phase)
	if err != nil || now == nil || now.RunID != rec.RunID {
		return nil, err
	}
	left, err := localstore.ReadLeftovers(w.root, w.repoDir)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(left, func(h localstore.HostLeftover) bool {
		return h.Host == rec.Host && h.Workdir == rec.Workdir && h.RunID == rec.RunID
	}) {
		return nil, nil
	}
	return now, nil
}

// push sends r's push if it has fallen to this machine.
//
// The host is asked to leave it here before the claim in the record is made. That one
// is final, so made first it would lose the push whenever the host did not answer. The
// host gives the push to this machine again when its reply to the first try was lost.
func (w *watcher) push(r *watchedRun) {
	if r.verdict.outcome == outcomeGone {
		// The host may have sent it, and cannot say. The entry ends the matter.
		w.deliver(r.rec, localstore.ChannelPush, func() notify.Result {
			return notify.Result{Reason: "not sent, because the run's directory is gone from " + r.rec.Host +
				" and with it whether the host had sent it"}
		})
		return
	}
	if !r.pushIsOurs() {
		return
	}
	target := remote.Target{Host: r.rec.Host, Workdir: r.rec.Workdir}
	got, err := answerInTime(func() (hostAnswer, error) {
		claim, err := claimHostPush(target, r.rec.RunDir)
		return hostAnswer{claim: claim}, err
	})
	if err != nil {
		w.noteCheck(r.rec, err)
		return
	}
	switch got.claim {
	case remote.PushWon:
		title, body := w.text(r)
		w.deliver(r.rec, localstore.ChannelPush, func() notify.Result { return sendPush(w.cfg.Ntfy, title, body) })
	case remote.PushTaken:
		r.hostSends = true
	default:
		// Gone since the status was read. The next pass will find it so.
	}
}

// deliver claims rec's notification on channel, sends it and records how that went.
// Without the claim nothing is sent.
func (w *watcher) deliver(rec localstore.DetachedRun, channel string, send func() notify.Result) {
	err := localstore.ClaimNotification(w.root, w.repoDir, rec.Phase, rec.RunID, channel, time.Now().UTC())
	if err != nil {
		if !errors.Is(err, localstore.ErrClaimRefused) {
			warnWatch(rec, err)
		}
		return
	}
	sent := send()
	d := localstore.Delivery{Channel: channel, State: localstore.DeliveryDelivered, At: time.Now().UTC()}
	if !sent.Delivered {
		d.State, d.Reason = localstore.DeliveryFailed, sent.Reason
	}
	if err := localstore.FinishNotification(w.root, w.repoDir, rec.Phase, rec.RunID, d); err != nil {
		warnWatch(rec, err)
	}
}

// text words how r ended, as the host's own push does (remote.PushText).
func (w *watcher) text(r *watchedRun) (title, body string) {
	// A project whose file cannot be read still has the name of its directory.
	name := filepath.Base(w.repoDir)
	if p, err := project.Load(filepath.Join(w.root, project.File)); err == nil {
		name = p.Project.Name
	}
	end := notify.End{
		Run:     notify.Run{Project: name, Phase: r.rec.Phase, Host: r.rec.Host},
		Reason:  r.verdict.why,
		Started: r.st.Started,
		Ended:   r.st.Ended,
	}
	switch r.verdict.outcome {
	case outcomeFinished:
		end.Outcome = notify.Finished
	case outcomeGone:
		end.Outcome = notify.Gone
	case outcomeDead:
		// Nobody recorded when. The last thing it wrote is the last sign of it.
		end.Ended = r.st.LastLog
	}
	return end.Text()
}

// open reports whether rec's run still needs the watcher.
func (w *watcher) open(rec localstore.DetachedRun) bool {
	left := unsentChannels(rec)
	i := slices.IndexFunc(w.seen, func(r *watchedRun) bool { return r.rec.RunID == rec.RunID })
	if i < 0 || !w.seen[i].over() {
		// A channel that is off now may be on again by the time the run ends.
		return len(left) > 0
	}
	return slices.ContainsFunc(left, func(channel string) bool {
		return w.isOn(channel) && !(channel == localstore.ChannelPush && w.seen[i].hostSends)
	})
}

// isOn reports whether this machine can still send on channel, which may have been
// turned off since the dispatch.
func (w *watcher) isOn(channel string) bool {
	switch channel {
	case localstore.ChannelDesktop:
		return w.cfg.Desktop
	case localstore.ChannelPush:
		return w.cfg.PushConfigured()
	}
	return false
}

// over reports whether the run has ended, in whatever way.
func (r *watchedRun) over() bool {
	switch r.verdict.outcome {
	case outcomeFinished, outcomeFailedPackage, outcomeFailedEarly, outcomeDead, outcomeGone:
		return true
	}
	return false
}

// pushIsOurs reports whether the push of a run that is over has fallen to this
// machine. A dead run's job was what would have sent it, so there is nothing to wait
// for. Otherwise the host has pushGrace to claim it, measured on the host's clock. An
// end that is not known, or lies ahead of that clock, cannot be waited for.
func (r *watchedRun) pushIsOurs() bool {
	if r.hostSends {
		return false
	}
	since := r.st.Now.Sub(r.st.Ended)
	return r.verdict.outcome == outcomeDead || since < 0 || since > pushGrace
}

// unsentChannels are the channels rec's run was promised that this machine has made
// no attempt on.
func unsentChannels(rec localstore.DetachedRun) []string {
	return slices.DeleteFunc(slices.Clone(rec.Channels), func(channel string) bool {
		return slices.ContainsFunc(rec.Deliveries, func(d localstore.Delivery) bool { return d.Channel == channel })
	})
}

// warnWatch says that something about rec's notifications went wrong, to whoever runs
// the command by hand. launchd drops it.
func warnWatch(rec localstore.DetachedRun, err error) {
	fmt.Fprintf(os.Stderr, "warning: notifications of run %s: %v\n", rec.RunID, err)
}
