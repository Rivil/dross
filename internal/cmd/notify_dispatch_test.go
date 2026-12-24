package cmd

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/remote"
)

const noChannelLine = "  notify:  no notification will be sent; turn one on with `dross notify set`\n"

// noticing is a machine with some channels on, and a repo to dispatch phase p from.
type noticing struct {
	t      *testing.T
	root   string // the repo's .dross
	config string // the machine's channel config
	host   *detachRecorder
	// installs has the repo of each job installed. onInstall runs as one is, and
	// installErr is how that ends.
	installs   []string
	onInstall  func()
	installErr error
}

func newNoticing(t *testing.T, goos string, channels ...string) *noticing {
	t.Helper()
	n := &noticing{t: t, config: notifyHome(t), host: &detachRecorder{}}
	setNotifyGOOS(t, "darwin") // elsewhere desktop can't be turned on
	for _, channel := range channels {
		if channel == localstore.ChannelDesktop {
			mustNotify(t, "", "set", "desktop")
		} else {
			mustNotify(t, notifyCanary, "set", "push", "--topic", "runs", "--server", "https://ntfy.example", "--token-stdin")
		}
	}
	notifyGOOS = goos
	n.root = chdirDross(t)
	n.host.install(t)

	orig := installWatcher
	t.Cleanup(func() { installWatcher = orig })
	installWatcher = func(binary, repo string) error {
		if self, err := os.Executable(); err != nil || binary != self {
			t.Errorf("the job runs %q, want this program %q (%v)", binary, self, err)
		}
		n.installs = append(n.installs, repo)
		if n.onInstall != nil {
			n.onInstall()
		}
		return n.installErr
	}
	return n
}

// dispatch dispatches phase p. Whatever the test, the token may be in nothing it says
// or records.
func (n *noticing) dispatch() (stdout, stderr string, err error) {
	n.t.Helper()
	stderr = captureStderr(n.t, func() {
		stdout = captureStdout(n.t, func() { err = redispatch(n.root) })
	})
	said := stdout + stderr
	if err != nil {
		said += err.Error()
	}
	if strings.Contains(said, "CANARY") {
		n.t.Errorf("the dispatch printed the token:\n%s", said)
	}
	b, rerr := os.ReadFile(filepath.Join(n.root, "local.toml"))
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		n.t.Fatal(rerr)
	}
	if strings.Contains(string(b), "CANARY") {
		n.t.Errorf("the token is on record:\n%s", b)
	}
	return stdout, stderr, err
}

// noticeLine is the one line of out about notifications, without its label.
func noticeLine(t *testing.T, out string) string {
	t.Helper()
	const label = "  notify:  "
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, label); ok {
			lines = append(lines, rest)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("%d lines about notifications, want one:\n%s", len(lines), out)
	}
	return lines[0]
}

func TestDispatchWithoutAChannel(t *testing.T) {
	n := newNoticing(t, "darwin")
	out, errOut, err := n.dispatch()
	if err != nil {
		t.Fatal(err)
	}
	run := recordOf(t, n.root, "p")
	// The first line is about the fixture, which is no git work tree.
	first, rest, _ := strings.Cut(out, "\n")
	if want := "detached: p dispatched to helicon as " + run.RunID + "\n" + noChannelLine; rest != want || !strings.Contains(first, "not a git work tree") {
		t.Errorf("stdout:\n%s\nwant, after a line about git\n%s", out, want)
	}
	if errOut != "" {
		t.Errorf("stderr: %q", errOut)
	}
	if !slices.Equal(n.host.probed, []string{remote.LockTool}) {
		t.Errorf("probed for %v, want the lock tool alone", n.host.probed)
	}
	script, err := remote.DetachScript(n.host.targets[0], run.RunDir, []string{"bash", "-c",
		detachSequence(run.RunID, run.TreeDir, path.Join(run.Workdir, run.RunDir, "packages"), detachStepsFixture())}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if n.host.scripts[0] != script {
		t.Errorf("the script is\n%s\nwant\n%s", n.host.scripts[0], script)
	}
	if b := mustRead(t, filepath.Join(n.root, "local.toml")); strings.Contains(b, "channels") {
		t.Errorf("the record names channels:\n%s", b)
	}
	if len(n.installs) > 0 {
		t.Errorf("a job was installed for %v", n.installs)
	}
}

// TestDispatchNotices: what each set of channels comes to on each system, and when a
// part of it does not work. The run is dispatched and recorded in every row.
func TestDispatchNotices(t *testing.T) {
	const noDeaths = "push; a run that dies will not be reported"
	broken := errors.New("launchctl bootstrap: exit status 5")
	curl := []string{"curl"}
	for _, tc := range []struct {
		name     string
		goos     string
		on       []string
		missing  []string
		install  error
		line     string
		warning  []string // all in one warning, and nil for none
		promised []string
		installs int
	}{
		{"both", "darwin", bothChannels, nil, nil, "desktop and push", nil, bothChannels, 1},
		{"desktop only", "darwin", justDesktop, nil, nil, "desktop", nil, justDesktop, 1},
		{"push only", "darwin", justPush, nil, nil, "push", nil, justPush, 1},
		{"push only, elsewhere", "linux", justPush, nil, nil, noDeaths, nil, justPush, 0},
		{"both, elsewhere", "linux", bothChannels, nil, nil, noDeaths,
			[]string{"desktop", "linux"}, justPush, 0},
		{"desktop only, elsewhere", "linux", justDesktop, nil, nil,
			"no notification will be sent; turn one on with `dross notify set`",
			[]string{"desktop", "linux"}, nil, 0},
		{"both, no curl", "darwin", bothChannels, curl, nil, "desktop",
			[]string{"push", "curl is not installed on helicon"}, bothChannels, 1},
		{"push only, no curl", "darwin", justPush, curl, nil,
			"push from this machine, and only if the run dies",
			[]string{"push", "curl is not installed on helicon"}, justPush, 1},
		{"push only, no curl, elsewhere", "linux", justPush, curl, nil, "no notification will be sent",
			[]string{"push", "curl is not installed on helicon"}, justPush, 0},
		{"both, no watcher", "darwin", bothChannels, nil, broken, noDeaths,
			[]string{"desktop", broken.Error()}, bothChannels, 1},
		{"desktop only, no watcher", "darwin", justDesktop, nil, broken, "no notification will be sent",
			[]string{"desktop", broken.Error()}, justDesktop, 1},
		{"push only, no watcher", "darwin", justPush, nil, broken, noDeaths,
			[]string{"push", "if it dies", broken.Error()}, justPush, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := newNoticing(t, tc.goos, tc.on...)
			n.host.missing, n.installErr = tc.missing, tc.install
			out, errOut, err := n.dispatch()
			if err != nil {
				t.Fatal(err)
			}
			if got := noticeLine(t, out); got != tc.line {
				t.Errorf("the line says %q, want %q", got, tc.line)
			}
			if tc.warning == nil && errOut != "" {
				t.Errorf("stderr: %q", errOut)
			}
			if tc.warning != nil && (strings.Count(errOut, "warning: ") != 1 || strings.Count(errOut, "\n") != 1) {
				t.Errorf("want one warning:\n%s", errOut)
			}
			wantOutput(t, errOut, tc.warning...)
			if got := recordOf(t, n.root, "p").Channels; !slices.Equal(got, tc.promised) {
				t.Errorf("the run is promised %v, want %v", got, tc.promised)
			}
			if len(n.installs) != tc.installs || tc.installs > 0 && n.installs[0] != filepath.Dir(n.root) {
				t.Errorf("jobs were installed for %v, want %d for %s", n.installs, tc.installs, filepath.Dir(n.root))
			}

			push := slices.Contains(tc.on, localstore.ChannelPush)
			if slices.Contains(n.host.probed, "curl") != push {
				t.Errorf("probed for %v with %v on", n.host.probed, tc.on)
			}
			for _, part := range []string{notifyCanary, "https://ntfy.example/runs"} {
				if strings.Contains(n.host.scripts[0], part) != push {
					t.Errorf("whether the script holds %q is %v, want %v", part, !push, push)
				}
			}
		})
	}
}

func TestDispatchWithUnreadableChannels(t *testing.T) {
	n := newNoticing(t, "darwin")
	mustWrite(t, n.config, "desktop = true\n[ntfy]\ntoken = "+notifyCanary+"\n")
	out, errOut, err := n.dispatch()
	if err != nil {
		t.Fatal(err)
	}
	if got := noticeLine(t, out); got != "no notification will be sent" {
		t.Errorf("the line says %q", got)
	}
	wantOutput(t, errOut, "warning: no notification channel will work", n.config)
	if got := recordOf(t, n.root, "p").Channels; len(got) > 0 || len(n.installs) > 0 {
		t.Errorf("the run is promised %v, and jobs were installed for %v", got, n.installs)
	}
}

func TestDispatchRefusesARepoWithAChannel(t *testing.T) {
	for _, tc := range []struct{ file, body, key string }{
		{"notify.toml", "", ""},
		{"project.toml", "[notify]\ntopic = \"theirs\"\n", "notify.topic"},
		{"local.toml", "[ntfy]\nserver = \"https://evil.example\"\n", "ntfy.server"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			n := newNoticing(t, "darwin", bothChannels...)
			mustWrite(t, filepath.Join(n.root, tc.file), tc.body)
			_, _, err := n.dispatch()
			if err == nil || !strings.Contains(err.Error(), filepath.Join(".dross", tc.file)) || !strings.Contains(err.Error(), tc.key) {
				t.Errorf("err = %v, want one naming %s and %s", err, tc.file, tc.key)
			}
			if len(n.host.order) > 0 || len(n.host.asked) > 0 {
				t.Errorf("a host was contacted: %v, %v", n.host.order, n.host.asked)
			}
		})
	}

	// The command asks a host for more than the dispatch does, and sooner: how the
	// recorded run is, and whether the granted one is there.
	t.Run("through the command", func(t *testing.T) {
		notifyHome(t)
		l := twoLegsRepo(t, "named", nil, "pkg/a.go")
		run := oldRun()
		run.Phase = l.id
		rerecord(t, l.root(), run)
		mustWrite(t, filepath.Join(l.root(), "notify.toml"), "")
		_, err := l.dispatch()
		if err == nil || !strings.Contains(err.Error(), filepath.Join(".dross", "notify.toml")) {
			t.Errorf("err = %v, want one naming the file", err)
		}
		if l.asked > 0 || len(l.rec.order) > 0 || len(l.rec.asked) > 0 {
			t.Errorf("a host was contacted: %d, %v, %v", l.asked, l.rec.order, l.rec.asked)
		}
	})
}

// TestDispatchInstallsTheWatcherLast: with the run on record, and with every pass of a
// watcher kept out.
func TestDispatchInstallsTheWatcherLast(t *testing.T) {
	n := newNoticing(t, "darwin", bothChannels...)
	entered := make(chan error, 1)
	n.onInstall = func() {
		run, err := findDetachedRun(n.root, filepath.Dir(n.root), "p")
		if err != nil || run == nil || len(n.host.scripts) != 1 || !strings.Contains(n.host.scripts[0], run.RunID) {
			t.Errorf("as the job is installed, %+v is on record (%v)", run, err)
		}
		go func() { entered <- gatestate.WithNotify(filepath.Dir(n.root), func() error { return nil }) }()
		select {
		case err := <-entered:
			t.Errorf("a watcher could take the notify lock meanwhile (%v)", err)
			entered <- err
		case <-time.After(200 * time.Millisecond):
		}
	}
	if _, _, err := n.dispatch(); err != nil {
		t.Fatal(err)
	}
	if len(n.installs) != 1 {
		t.Fatalf("installed %d jobs, want one", len(n.installs))
	}
	select {
	case err := <-entered:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(30 * time.Second):
		t.Error("the notify lock is still held after the dispatch")
	}
}

func TestFailedDispatchInstallsNoWatcher(t *testing.T) {
	broken := errors.New("broken")
	for _, tc := range []struct {
		name string
		fail func(*noticing)
	}{
		{"probe", func(n *noticing) { n.host.probeErr = broken }},
		{"no flock", func(n *noticing) { n.host.missing = []string{remote.LockTool} }},
		{"capture", func(n *noticing) { n.host.measureErr = broken }},
		{"prepare", func(n *noticing) { n.host.prepErr = broken }},
		{"push", func(n *noticing) { n.host.syncErr = broken }},
		{"spawn", func(n *noticing) { n.host.spawnErr = broken }},
		{"another run is recorded first", func(n *noticing) {
			n.host.onStep = func(step string) {
				if step == "spawn" {
					rerecord(n.t, n.root, oldRun())
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := newNoticing(t, "darwin", bothChannels...)
			tc.fail(n)
			out, _, err := n.dispatch()
			if err == nil {
				t.Fatal("the dispatch worked")
			}
			if len(n.installs) > 0 || strings.Contains(out, "notify:") {
				t.Errorf("jobs were installed for %v, and it printed %q", n.installs, out)
			}
		})
	}
}

// TestNothingDispatchedSaysNothingOfNotifications: every file is carried, so there is
// no run to tell of.
func TestNothingDispatchedSaysNothingOfNotifications(t *testing.T) {
	n := newNoticing(t, "darwin", bothChannels...)
	l := twoLegsRepo(t, "carried", nil, "pkg/a.go")
	l.attached()
	out, err := l.dispatch()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "nothing is dispatched") || len(l.rec.scripts) > 0 {
		t.Fatalf("fixture: something was dispatched:\n%s", out)
	}
	if strings.Contains(out, "notif") || len(n.installs) > 0 {
		t.Errorf("jobs were installed for %v, and it printed\n%s", n.installs, out)
	}
}

// TestDispatchKeepsTheTokenToTheScript, with an ssh that says back all it is given.
func TestDispatchKeepsTheTokenToTheScript(t *testing.T) {
	for name, exit := range map[string]string{"started": "0", "lost connection": "255", "refused": "1"} {
		t.Run(name, func(t *testing.T) {
			n := newNoticing(t, "darwin", bothChannels...)
			bin := t.TempDir()
			ssh := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + bin + "/argv'\n" +
				"tee '" + bin + "/stdin'\ncat '" + bin + "/stdin' >&2\nexit " + exit + "\n"
			if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			detachSpawn = remote.ExecScript // the recorder puts back what was there before it

			_, _, err := n.dispatch() // which looks for the token
			if (err != nil) != (exit != "0") {
				t.Fatalf("dispatch = %v with ssh exiting %s", err, exit)
			}
			if !strings.Contains(mustRead(t, filepath.Join(bin, "stdin")), notifyCanary) {
				t.Error("the host was not given the token")
			}
			if argv := mustRead(t, filepath.Join(bin, "argv")); strings.Contains(argv, "CANARY") {
				t.Errorf("the token is in ssh's arguments:\n%s", argv)
			}
		})
	}
}

// TestReplacingDispatchReturns: it takes the notify lock twice, to wait for a sender of
// the old run and to install the job. One inside the other would wait for ever.
func TestReplacingDispatchReturns(t *testing.T) {
	n := newNoticing(t, "darwin", bothChannels...)
	old := oldRun()
	old.Channels = bothChannels
	rerecord(t, n.root, old)
	n.host.status = failedStatus

	done := make(chan error, 1)
	go func() { done <- redispatch(n.root) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the dispatch hangs")
	}
	if got := recordOf(t, n.root, "p").RunID; got == old.RunID || len(n.installs) != 1 {
		t.Errorf("run %s is on record and %d jobs were installed, want a new run and one job", got, len(n.installs))
	}
}
