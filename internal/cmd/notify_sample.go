package cmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/notify"
	"github.com/Rivil/dross/internal/remote"
)

// The laptop's two senders. Vars so a test sends nothing.
var (
	sendDesktop = notify.Desktop
	sendPush    = notify.Push
)

// sampleHostLimit bounds a host's whole part of a test: ssh, and one attempt to
// send, which has a limit of its own. A var so a test need not wait that long.
var sampleHostLimit = 45 * time.Second

const (
	sampleTitle = "dross: test notification"
	// sampleOrigin is what follows a channel's name in a line about this machine.
	sampleOrigin = " from this machine"
)

func notifyTest() *cobra.Command {
	return &cobra.Command{
		Use:   "test",
		Short: "Send a sample through every channel, from this machine and from each granted host",
		Long: `Prints one line for each channel and each place it is sent from: delivered, or
failed with the reason. Exits non-zero if any failed.

A run's host sends its own push, so every host granted to the repo you are in
sends one here too, the way a run does.`,
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			path, err := notifyPath()
			if err != nil {
				return err
			}
			cfg, err := notify.Load(path)
			if err != nil {
				return err
			}
			if !cfg.Configured() {
				return errors.New("no notification channel is configured, so there is nothing to test; turn one on with `dross notify set desktop` or `dross notify set push --topic <topic>`")
			}

			sent, failed := 0, 0
			report := func(what string, r notify.Result, note string) {
				sent++
				if r.Delivered {
					Printf("%s: delivered%s\n", what, note)
					return
				}
				failed++
				Printf("%s: failed: %s\n", what, r.Reason)
			}
			if cfg.Desktop {
				report(channelDesktop+sampleOrigin, sendDesktop(sampleTitle, sampleBody("this machine")),
					"; that means macOS accepted it, so check that it appeared: Focus, or notifications turned off for the app, can hide it")
			}
			if cfg.PushConfigured() {
				report(channelPush+sampleOrigin, sendPush(cfg.Ntfy, sampleTitle, sampleBody("the machine it was run on")), "")
				hosts, why, err := sampleHosts()
				switch {
				case err != nil:
					report(channelPush+" from the granted host", notify.Result{Reason: onOneLine(err.Error())}, "")
				case why != "":
					Printf("%s from a host: no host was tested, because %s\n", channelPush, why)
				}
				for _, h := range hosts {
					report(channelPush+" from "+h.Host, samplePushFrom(*h, cfg.Ntfy), "")
				}
			}
			if failed > 0 {
				return fmt.Errorf("%d of %d test notifications failed", failed, sent)
			}
			return nil
		},
	}
}

func sampleBody(origin string) string {
	return "Sent by `dross notify test` from " + origin + "."
}

// sampleHosts is every host this repo has been granted, because a run can go to any
// of them. With none, why says so.
//
// Without a repo there are no grants, which is no failure: the channels are this
// machine's and can be tested anywhere. A repo with a damaged .dross is still a
// repo, and may have granted a host that was not tested, so that is an error.
func sampleHosts() (hosts []*remote.Target, why string, err error) {
	root, err := FindRoot()
	// Asked for first, because it unwraps to ErrNoRoot.
	var damaged *IncompleteRootError
	switch {
	case errors.As(err, &damaged):
		return nil, "", err
	case errors.Is(err, ErrNoRoot):
		return nil, "hosts are granted per repo: " + onOneLine(err.Error()), nil
	case err != nil:
		return nil, "", err
	}
	hosts, err = localstore.ReadRemoteGrants(root, filepath.Dir(root))
	if err == nil && len(hosts) == 0 {
		why = "this repo has no granted host"
	}
	return hosts, why, err
}

// samplePushFrom has the host t send one push to n, with the sender that a run on
// it uses.
//
// A host that does not answer in time is left to itself: its script ends, and cleans
// up, without this machine.
func samplePushFrom(t remote.Target, n notify.Ntfy) notify.Result {
	script, err := remote.PushSampleScript(t, remote.PushSpec(n), sampleTitle, sampleBody(t.Host))
	if err != nil {
		return notify.Result{Reason: onOneLine(err.Error())}
	}
	type answer struct {
		out string
		err error
	}
	answered := make(chan answer, 1) // buffered, so a late answer blocks nobody
	go func() {
		out, err := remote.ExecScript(t, script)
		answered <- answer{out, err}
	}()
	var a answer
	select {
	case a = <-answered:
	case <-time.After(sampleHostLimit):
		return notify.Result{Reason: fmt.Sprintf("the host did not answer within %s; the push may still arrive", sampleHostLimit)}
	}
	switch {
	case errors.Is(a.err, remote.ErrTransport):
		return notify.Result{Reason: "the host could not be reached, or the connection to it was lost (" + onOneLine(a.err.Error()) + ")"}
	case a.err != nil:
		return notify.Result{Reason: "the host could not run the test (" + onOneLine(a.err.Error()) + ")"}
	}
	push, err := remote.ParsePushSample(a.out)
	switch {
	case err != nil:
		return notify.Result{Reason: "the host did not say how the push went"}
	case push.Result == remote.PushDelivered:
		return notify.Result{Delivered: true}
	}
	return notify.Result{Reason: hostPushReason(push)}
}
