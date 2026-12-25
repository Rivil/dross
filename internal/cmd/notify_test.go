package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/notify"
)

// notifyCanary stands in for a token wherever a test looks for a leak.
const notifyCanary = "tk_CANARY0123456789"

// notifyHome gives the test a machine of its own, with the working directory
// outside any repo, and returns the channel config's path.
func notifyHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	chdir(t, realTempDir(t))
	return notify.Path(home)
}

// runNotify runs `dross notify args...` with stdin, and returns all it printed
// and its error. Whatever the test, no token may be in either.
func runNotify(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	c := Notify()
	c.SetIn(strings.NewReader(stdin))
	c.SetArgs(args)
	var cobraOut bytes.Buffer
	c.SetOut(&cobraOut)
	c.SetErr(&cobraOut)
	var err error
	out := captureStdout(t, func() { err = c.Execute() }) + cobraOut.String()
	if strings.Contains(out, "CANARY") {
		t.Errorf("notify %v printed the token:\n%s", args, out)
	}
	if err != nil && strings.Contains(err.Error(), "CANARY") {
		t.Errorf("notify %v has the token in its error: %v", args, err)
	}
	return out, err
}

func mustNotify(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	out, err := runNotify(t, stdin, args...)
	if err != nil {
		t.Fatalf("notify %v: %v", args, err)
	}
	return out
}

func loadChannels(t *testing.T, path string) notify.Config {
	t.Helper()
	cfg, err := notify.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func wantOutput(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// TestNotifyTokenReachesOnlyTheFile: runNotify looks for the token in every
// output and error here.
func TestNotifyTokenReachesOnlyTheFile(t *testing.T) {
	for _, tc := range []struct{ name, stdin string }{
		{"no line break", notifyCanary},
		{"newline", notifyCanary + "\n"},
		{"CRLF", notifyCanary + "\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := notifyHome(t)
			out := mustNotify(t, tc.stdin, "set", "push", "--topic", "runs", "--token-stdin")
			wantOutput(t, out, "server https://ntfy.sh, topic runs, token set")
			want := notify.Ntfy{Server: "https://ntfy.sh", Topic: "runs", Token: notifyCanary}
			if got := loadChannels(t, path).Ntfy; got != want {
				t.Fatalf("saved %+v (token right: %t), want %+v", got, got.Token == want.Token, want)
			}
			wantOutput(t, mustNotify(t, "", "show"), "token set")

			var doc struct {
				Ntfy struct{ Server, Topic, Token string }
			}
			out = mustNotify(t, "", "show", "--json")
			if err := json.Unmarshal([]byte(out), &doc); err != nil {
				t.Fatalf("show --json: %v\n%s", err, out)
			}
			if doc.Ntfy.Server != want.Server || doc.Ntfy.Topic != "runs" || doc.Ntfy.Token == "" {
				t.Errorf("show --json = %s", out)
			}
			mustNotify(t, "", "off")
		})
	}
}

// TestNotifyTokenErrorsDoNotQuoteIt: a token that is refused, or that was put
// on the command line, is not echoed.
func TestNotifyTokenErrorsDoNotQuoteIt(t *testing.T) {
	path := notifyHome(t)
	for _, tc := range []struct {
		name, stdin, want string
		args              []string
	}{
		{"with a space", notifyCanary + " x", "ntfy token", []string{"--token-stdin"}},
		{"over http", notifyCanary, "unencrypted", []string{"--server", "http://ntfy.example", "--token-stdin"}},
		{"too long", strings.Repeat(notifyCanary, 1000), "more than 4096 bytes", []string{"--token-stdin"}},
		{"as an argument", "", "on stdin", []string{"--token-stdin", notifyCanary}},
		{"as the flag's value", "", "takes no value", []string{"--token-stdin=" + notifyCanary}},
		{"as the topic", "", "ntfy topic", []string{"--topic", notifyCanary + "!"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runNotify(t, tc.stdin, append([]string{"set", "push", "--topic", "runs"}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one saying %q", err, tc.want)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a refused set left a file: %v", err)
			}
		})
	}
}

func TestNotifySetPushTokenFlagTakesNoValue(t *testing.T) {
	fs := notifySetPush().Flags()
	if f := fs.Lookup("token-stdin"); f == nil || f.Value.Type() != "bool" {
		t.Errorf("--token-stdin = %+v, want a bool flag", f)
	}
	if fs.Lookup("token") != nil {
		t.Error("there is a --token flag; a token on the command line is in the shell's history and in ps")
	}
}

func TestNotifySetPushKeepsTheTokenForTheSameServerOnly(t *testing.T) {
	const own = "https://ntfy.example"
	for _, tc := range []struct {
		name       string
		args       []string
		wantServer string
		wantToken  notify.Token
	}{
		{"same server", []string{"--server", own}, own, notifyCanary},
		{"same server with a slash", []string{"--server", own + "/"}, own + "/", notifyCanary},
		{"no server named", nil, own, notifyCanary},
		{"another server", []string{"--server", "https://ntfy.sh"}, "https://ntfy.sh", ""},
		{"the same host over http", []string{"--server", "http://ntfy.example"}, "http://ntfy.example", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := notifyHome(t)
			mustNotify(t, notifyCanary, "set", "push", "--topic", "old", "--server", own, "--token-stdin")

			out := mustNotify(t, "", append([]string{"set", "push", "--topic", "new"}, tc.args...)...)
			want := notify.Ntfy{Server: tc.wantServer, Topic: "new", Token: tc.wantToken}
			if got := loadChannels(t, path).Ntfy; got != want {
				t.Errorf("saved %+v, want %+v", got, want)
			}
			if said := strings.Contains(out, "has been dropped"); said != (tc.wantToken == "") {
				t.Errorf("says the token was dropped: %t\n%s", said, out)
			}
		})
	}

	t.Run("no token to drop", func(t *testing.T) {
		notifyHome(t)
		mustNotify(t, "", "set", "push", "--topic", "old")
		if out := mustNotify(t, "", "set", "push", "--topic", "old", "--server", own); strings.Contains(out, "dropped") {
			t.Errorf("says a token was dropped when none was set:\n%s", out)
		}
	})
}

func TestNotifySetPushRefusesBadStdin(t *testing.T) {
	path := notifyHome(t)
	mustNotify(t, notifyCanary, "set", "push", "--topic", "runs", "--token-stdin")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, stdin, want string }{
		{"empty", "", "stdin is empty"},
		{"only a line break", "\n", "stdin is empty"},
		{"two lines", notifyCanary + "\nsecond\n", "more than one line"},
		{"a blank second line", notifyCanary + "\n\n", "more than one line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runNotify(t, tc.stdin, "set", "push", "--topic", "other", "--token-stdin")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one saying %q", err, tc.want)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Error("the file changed")
			}
		})
	}
}

func TestNotifySetPushTokenLimit(t *testing.T) {
	longest := notify.Token(notifyCanary + strings.Repeat("x", 4096-len(notifyCanary)))
	path := notifyHome(t)
	mustNotify(t, string(longest), "set", "push", "--topic", "runs", "--token-stdin")
	if got := loadChannels(t, path).Ntfy.Token; got != longest {
		t.Fatalf("saved a token of %d bytes, want all 4096", len(got))
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The line break counts: it is one of the bytes on stdin.
	for _, over := range []string{"x", "\n"} {
		_, err = runNotify(t, string(longest)+over, "set", "push", "--topic", "other", "--token-stdin")
		if err == nil || !strings.Contains(err.Error(), "more than 4096 bytes") {
			t.Errorf("4097 bytes: err = %v, want them refused", err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("the file changed")
	}
}

func TestNotifySetPushRefusesATerminal(t *testing.T) {
	path := notifyHome(t)
	orig := isTerminal
	t.Cleanup(func() { isTerminal = orig })
	isTerminal = func(io.Reader) bool { return true }
	_, err := runNotify(t, notifyCanary, "set", "push", "--topic", "runs", "--token-stdin")
	if err == nil || !strings.Contains(err.Error(), "stdin is a terminal") {
		t.Errorf("err = %v, want the terminal refused", err)
	}
	if loadChannels(t, path).Configured() {
		t.Error("a channel was saved")
	}
}

func setNotifyGOOS(t *testing.T, goos string) {
	t.Helper()
	orig := notifyGOOS
	t.Cleanup(func() { notifyGOOS = orig })
	notifyGOOS = goos
}

func TestNotifySetDesktopIsMacOSOnly(t *testing.T) {
	path := notifyHome(t)
	setNotifyGOOS(t, "linux")
	_, err := runNotify(t, "", "set", "desktop")
	if err == nil || !strings.Contains(err.Error(), "macOS") || !strings.Contains(err.Error(), "linux") {
		t.Errorf("err = %v, want one naming macOS and linux", err)
	}
	if loadChannels(t, path).Desktop {
		t.Error("desktop was turned on")
	}

	setNotifyGOOS(t, "darwin")
	mustNotify(t, "", "set", "push", "--topic", "runs")
	wantOutput(t, mustNotify(t, "", "set", "desktop"), "desktop: on")
	if got := loadChannels(t, path); !got.Desktop || got.Ntfy.Topic != "runs" {
		t.Errorf("saved %+v, want desktop on and push kept", got)
	}
}

func TestNotifyOff(t *testing.T) {
	const stillPush = "Runs already dispatched with push on still push from their host."
	both := func(t *testing.T) string {
		t.Helper()
		path := notifyHome(t)
		setNotifyGOOS(t, "darwin")
		mustNotify(t, "", "set", "desktop")
		mustNotify(t, notifyCanary, "set", "push", "--topic", "runs", "--token-stdin")
		return path
	}
	noToken := func(t *testing.T, path string) {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte("CANARY")) {
			t.Error("the token is still in the file")
		}
	}

	t.Run("push", func(t *testing.T) {
		path := both(t)
		wantOutput(t, mustNotify(t, "", "off", "push"), "desktop: on", "push:    off", stillPush)
		if got := loadChannels(t, path); got != (notify.Config{Desktop: true}) {
			t.Errorf("left %+v, want desktop alone", got)
		}
		noToken(t, path)
	})
	t.Run("desktop", func(t *testing.T) {
		path := both(t)
		if out := mustNotify(t, "", "off", "desktop"); strings.Contains(out, stillPush) {
			t.Errorf("speaks of dispatched pushes when only desktop went off:\n%s", out)
		}
		if got := loadChannels(t, path); got.Desktop || got.Ntfy.Token != notifyCanary {
			t.Errorf("left %+v, want push alone, with its token", got)
		}
	})
	t.Run("all", func(t *testing.T) {
		path := both(t)
		want := "# " + path + "\ndesktop: off\npush:    off\n" + stillPush + "\n"
		if out := mustNotify(t, "", "off"); out != want {
			t.Errorf("printed\n%s\nwant\n%s", out, want)
		}
		if got := loadChannels(t, path); got.Configured() {
			t.Errorf("left %+v, want nothing", got)
		}
		noToken(t, path)
	})
	t.Run("nothing configured", func(t *testing.T) {
		path := notifyHome(t)
		wantOutput(t, mustNotify(t, "", "off"), "Already off", stillPush)
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("off made a file: %v", err)
		}
	})
	t.Run("a file that can't be loaded", func(t *testing.T) {
		path := both(t)
		broken := "desktop = \n[ntfy]\ntoken = \"" + notifyCanary + "\"\n"
		if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := runNotify(t, "", "off", "push"); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("off push: err = %v, want one naming the file", err)
		}
		wantOutput(t, mustNotify(t, "", "off"),
			"Replaced a file that could not be loaded: "+path+" is not valid: TOML error on line 1\n", "push:    off")
		noToken(t, path)
	})
	t.Run("a file that others can read", func(t *testing.T) {
		path := both(t)
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		wantOutput(t, mustNotify(t, "", "off"),
			"Replaced a file that could not be loaded: "+path+" holds a token and other users of this machine can reach it", "push:    off")
		noToken(t, path)
	})
	t.Run("an unknown channel", func(t *testing.T) {
		path := both(t)
		if _, err := runNotify(t, "", "off", "email"); err == nil {
			t.Error("off email passed")
		}
		if got := loadChannels(t, path); !got.Desktop || !got.PushConfigured() {
			t.Errorf("left %+v, want both channels", got)
		}
	})
}

// notifyRepo makes a repo whose project.toml ends in extra.
func notifyRepo(t *testing.T, extra string) string {
	t.Helper()
	dir := realTempDir(t)
	if err := MustWriteFile(filepath.Join(dir, ".dross", "project.toml"), []byte("[project]\nname = \"x\"\n"+extra)); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestNotifyConfigIsTheMachines(t *testing.T) {
	notifyHome(t)
	wantOutput(t, mustNotify(t, "", "show"), "desktop: off", "push:    off", "dross notify set push")

	chdir(t, notifyRepo(t, ""))
	mustNotify(t, "", "set", "push", "--topic", "from-a")
	inA := mustNotify(t, "", "show")
	wantOutput(t, inA, "topic from-a, no token")

	chdir(t, notifyRepo(t, ""))
	if got := mustNotify(t, "", "show"); got != inA {
		t.Errorf("repo B shows\n%s\nwant what repo A shows\n%s", got, inA)
	}
	chdir(t, realTempDir(t))
	if got := mustNotify(t, "", "show"); got != inA {
		t.Errorf("outside a repo it shows\n%s\nwant what repo A shows\n%s", got, inA)
	}
}

func TestNotifyRefusesARepoThatNamesAChannel(t *testing.T) {
	path := notifyHome(t)
	setNotifyGOOS(t, "darwin")
	mustNotify(t, "", "set", "push", "--topic", "mine")
	before := loadChannels(t, path)

	repo := notifyRepo(t, "\n[notify]\ntopic = \"theirs\"\n")
	sub := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{repo, sub} {
		chdir(t, dir)
		for _, args := range [][]string{
			{"set", "desktop"}, {"set", "push", "--topic", "x"}, {"show"}, {"show", "--json"}, {"off"},
		} {
			out, err := runNotify(t, "", args...)
			if err == nil || !strings.Contains(err.Error(), filepath.Join(repo, ".dross", "project.toml")) {
				t.Errorf("in %s, notify %v: err = %v, want one naming project.toml", dir, args, err)
			}
			if strings.Contains(out, "mine") {
				t.Errorf("in %s, notify %v printed the channels:\n%s", dir, args, out)
			}
		}
	}
	if got := loadChannels(t, path); got != before {
		t.Errorf("a refused command changed the config to %+v", got)
	}

	// A .dross/ with no project.toml is no root to the other commands. Its
	// notify.toml is refused all the same.
	half := realTempDir(t)
	own := filepath.Join(half, ".dross", "notify.toml")
	if err := MustWriteFile(own, nil); err != nil {
		t.Fatal(err)
	}
	chdir(t, half)
	if _, err := runNotify(t, "", "show"); err == nil || !strings.Contains(err.Error(), own) {
		t.Errorf("err = %v, want one naming %s", err, own)
	}
}
