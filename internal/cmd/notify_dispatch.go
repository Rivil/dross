package cmd

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/notify"
	"github.com/Rivil/dross/internal/remote"
)

// pushTool is what a host sends its push with.
const pushTool = "curl"

// installWatcher is a var so a test loads no launchd job.
var installWatcher = notify.Install

// dispatchNotices is what one dispatch does about notifications. Nothing in it fails
// the dispatch: a channel that will not work is a warning, and the run goes ahead.
//
// It holds the token, so it must never be printed (see notify.Token).
type dispatchNotices struct {
	// cfg is this machine's channels, without those it can't send on.
	cfg notify.Config
	// unread is whether the channels could not be read.
	unread bool
	// noCurl is whether the host lacks what it would send the push with.
	noCurl bool
}

// noticesFor reads this machine's channels for a dispatch from repoDir. The one error
// is the refusal of a repo that names a channel of its own.
func noticesFor(repoDir string) (*dispatchNotices, error) {
	if err := notify.RefuseRepoChannels(repoDir); err != nil {
		return nil, err
	}
	n := &dispatchNotices{}
	home, err := os.UserHomeDir()
	if err == nil {
		n.cfg, err = notify.Load(notify.Path(home))
	}
	if err != nil {
		n.unread = true
		warnNotice("no notification channel will work for this run: %v", err)
	}
	if n.cfg.Desktop && notifyGOOS != "darwin" {
		n.cfg.Desktop = false
		warnNotice("desktop notifications won't work for this run: they are sent by a macOS launchd job, and this machine runs %s", notifyGOOS)
	}
	return n, nil
}

func warnNotice(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "warning: "+format+"\n", args...)
}

// tools are the programs the host needs for notifications.
func (n *dispatchNotices) tools() []string {
	if n.cfg.PushConfigured() {
		return []string{pushTool}
	}
	return nil
}

// probed takes note of which of tools the host turned out to lack.
//
// The push is still handed over then. The host records why it could not send it, which
// is how `verify status` comes to show it.
func (n *dispatchNotices) probed(host string, missing []string) {
	if n.noCurl = n.cfg.PushConfigured() && slices.Contains(missing, pushTool); n.noCurl {
		warnNotice("push notifications won't work for this run: %s is not installed on %s, which sends them", pushTool, host)
	}
}

// push is the host's part, for remote.DetachScript.
func (n *dispatchNotices) push() []remote.PushSpec {
	if n.cfg.PushConfigured() {
		return []remote.PushSpec{remote.PushSpec(n.cfg.Ntfy)}
	}
	return nil
}

// channels are the ones the run is promised, for its record.
func (n *dispatchNotices) channels() []string {
	var on []string
	if n.cfg.Desktop {
		on = append(on, localstore.ChannelDesktop)
	}
	if n.cfg.PushConfigured() {
		on = append(on, localstore.ChannelPush)
	}
	return on
}

// watch installs the watcher for repoDir if the run needs it, and reports whether it
// is in place. A push alone needs it too: a run that dies sends none, so the watcher
// does.
//
// The run must be on record by now, or the watcher's first pass would find nothing to
// watch and remove the job. The caller must not hold the notify lock, which is taken
// here so that no pass is removing the job meanwhile.
func (n *dispatchNotices) watch(repoDir string) bool {
	if len(n.channels()) == 0 || notifyGOOS != "darwin" {
		return false
	}
	if err := installFor(repoDir); err != nil {
		what := "desktop notifications won't work for this run"
		if !n.cfg.Desktop {
			what = "push notifications won't work for this run if it dies"
		}
		warnNotice("%s, because its watcher could not be installed: %v", what, err)
		return false
	}
	return true
}

func installFor(repoDir string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	release, err := holdNotify(repoDir)
	if err != nil {
		return err
	}
	defer release()
	return installWatcher(self, repoDir)
}

// line says which notifications to expect of the run. watched is watch's answer.
func (n *dispatchNotices) line(watched bool) string {
	const none = "no notification will be sent"
	var works []string
	if n.cfg.Desktop && watched {
		works = append(works, localstore.ChannelDesktop)
	}
	if n.cfg.PushConfigured() && !n.noCurl {
		works = append(works, localstore.ChannelPush)
	}
	switch {
	case n.unread:
		return none
	case len(n.channels()) == 0:
		return none + "; turn one on with `dross notify set`"
	case len(works) == 0 && !watched:
		return none
	case len(works) == 0:
		return localstore.ChannelPush + " from this machine, and only if the run dies"
	case !watched:
		return strings.Join(works, " and ") + "; a run that dies will not be reported"
	}
	return strings.Join(works, " and ")
}
