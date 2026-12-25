package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/notify"
	"github.com/Rivil/dross/internal/remote"
)

// The host's part runs here under real bash, behind a stub ssh and with a stub curl.
// A file named after a host says how it behaves: down, no-curl, hangs, or the way its
// connection drops.

// sampleSSH stands in for ssh. The host gets a temp directory of its own and none of
// SAMPLE_PROXY, which only the script can bring it.
//
// No wait in it outlives its directory. The command leaves a hanging ssh behind, and
// one left by a test holds the files it inherited, the host lock of a mutation run too.
const sampleSSH = `s='%s'
bash='%s'
host=$1; shift
echo "$host" >> "$s/ssh-calls"
printf '%%s\n' "$@" >> "$s/argv"
unset SAMPLE_PROXY
export SAMPLE_HOST=$host TMPDIR="$s/tmp"
case "$(cat "$s/$host" 2>/dev/null)" in
down) exit 255 ;;
no-tmp) TMPDIR="$s/not-there" ;;
no-curl) PATH="$s/no-curl-bin" ;;
hangs) until [ -e "$s/let" ] || [ ! -d "$s" ]; do sleep 0.02; done; : > "$s/let-go"; exit 255 ;;
silent) exit 0 ;;
drop-hup)
"$bash" -s <&0 >/dev/null 2>&1 &
until [ -e "$s/curling" ] || [ ! -d "$s" ]; do sleep 0.02; done
kill -HUP $!
exit 255 ;;
drop-pipe)
"$bash" -s <&0 2>/dev/null | : &
until [ -e "$s/curling" ] || [ ! -d "$s" ]; do sleep 0.02; done
exit 255 ;;
esac
echo "welcome to $host"
exec "$bash" -c "$*"
`

// sampleCurl stands in for curl. It answers what the host's file in answers/ says, as
// "<exit> <what -w prints>", and 200 without one.
const sampleCurl = `s='%s'
echo "$SAMPLE_HOST" >> "$s/curl-calls"
pwd >> "$s/curl-dirs"
printf '%%s\n' "$@" >> "$s/argv"
echo "$SAMPLE_PROXY" > "$s/proxy"
cat push-conf > "$s/conf"
cat > "$s/body"
: > "$s/curling"
case "$(cat "$s/$SAMPLE_HOST" 2>/dev/null)" in drop-*) sleep 0.3 ;; esac
answer=$(cat "$s/answers/$SAMPLE_HOST" 2>/dev/null || echo "0 200 0.1")
echo "curl: could not reach ntfy.example with $(cat push-conf)" >&2
printf '%%s' "${answer#* }"
exit "${answer%%%% *}"
`

type sampler struct {
	t        *testing.T
	dir      string // where the stubs read how to behave and record what they were given
	root     string // the repo's .dross
	order    []string
	desktop  notify.Result
	push     notify.Result
	pushedTo notify.Ntfy
}

// newSampler is a machine with both channels on, in a repo with these granted hosts,
// where everything delivers.
func newSampler(t *testing.T, hosts ...string) *sampler {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash on PATH")
	}
	notifyHome(t)
	setNotifyGOOS(t, "darwin")
	mustNotify(t, "", "set", "desktop")
	mustNotify(t, notifyCanary, "set", "push", "--topic", "runs", "--server", "https://ntfy.example", "--token-stdin")

	s := &sampler{t: t, dir: realTempDir(t), root: chdirDross(t),
		desktop: notify.Result{Delivered: true}, push: notify.Result{Delivered: true}}
	for _, d := range []string{"tmp", "answers", "bin", "no-curl-bin"} {
		if err := os.Mkdir(filepath.Join(s.dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{
		"ssh":  fmt.Sprintf(sampleSSH, s.dir, bash),
		"curl": fmt.Sprintf(sampleCurl, s.dir),
	} {
		if err := os.WriteFile(filepath.Join(s.dir, "bin", name), []byte("#!"+bash+"\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// All that the script runs but curl, and the bash that ssh is told to start.
	for _, name := range []string{"bash", "cat", "date", "mkdir", "mktemp", "mv", "rm", "sleep"} {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p, filepath.Join(s.dir, "no-curl-bin", name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", filepath.Join(s.dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	s.grant(hosts...)

	origDesktop, origPush := sendDesktop, sendPush
	t.Cleanup(func() { sendDesktop, sendPush = origDesktop, origPush })
	sendDesktop = func(title, body string) notify.Result {
		s.order = append(s.order, "desktop")
		if title == "" || body == "" {
			t.Errorf("desktop was given title %q and body %q", title, body)
		}
		return s.desktop
	}
	sendPush = func(n notify.Ntfy, title, body string) notify.Result {
		s.order = append(s.order, "push")
		s.pushedTo = n
		if title == "" || body == "" {
			t.Errorf("push was given title %q and body %q", title, body)
		}
		return s.push
	}
	return s
}

func (s *sampler) grant(hosts ...string) {
	s.t.Helper()
	var st localstore.Store
	for i, h := range hosts {
		if i == 0 {
			st.RemoteHost, st.RemoteWorkdir = h, "/srv/not-there-yet"
			continue
		}
		st.RemotePool = append(st.RemotePool, localstore.RemoteCandidate{Host: h, Workdir: "/srv/not-there-yet"})
	}
	if err := st.Save(localstore.Path(s.root)); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sampler) write(name, body string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, name), []byte(body+"\n"), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

// read is a record of the stubs, empty when they made none.
func (s *sampler) read(name string) string {
	s.t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.t.Fatal(err)
	}
	return strings.TrimSuffix(string(b), "\n")
}

// run runs the command and returns its lines. runNotify looks for the token in them,
// and in what cobra says after them about an error, which is left out here.
func (s *sampler) run() ([]string, error) {
	s.t.Helper()
	out, err := runNotify(s.t, "", "test")
	out, _, _ = strings.Cut(out, "Error: ")
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n"), err
}

// noLeftovers checks that the host's temp directory is gone, once a curl was seen to
// run in one.
func (s *sampler) noLeftovers() {
	s.t.Helper()
	used := s.read("curl-dirs")
	if !strings.Contains(used, string(filepath.Separator)+"dross-notify.") {
		s.t.Fatalf("curl ran in %q, want a temp directory of its own", used)
	}
	if left := s.temps(); len(left) > 0 {
		s.t.Errorf("left on the host: %v", left)
	}
}

func (s *sampler) temps() []os.DirEntry {
	s.t.Helper()
	left, err := os.ReadDir(filepath.Join(s.dir, "tmp"))
	if err != nil {
		s.t.Fatal(err)
	}
	return left
}

func wantSampleLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%d lines, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("line %d = %q, want it to start with %q", i+1, got[i], want[i])
		}
	}
}

func TestNotifyTestDelivers(t *testing.T) {
	s := newSampler(t, "helicon")
	t.Setenv("SAMPLE_PROXY", "http://proxy.example")
	b, err := os.ReadFile(localstore.Path(s.root))
	if err != nil {
		t.Fatal(err)
	}
	writeLocalStore(t, s.root, "mutation_remote_env = \"SAMPLE_PROXY\"\n"+string(b))

	lines, err := s.run()
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	wantSampleLines(t, lines,
		"desktop from this machine: delivered",
		"push from this machine: delivered",
		"push from helicon: delivered")
	wantOutput(t, lines[0], "macOS accepted it", "check that it appeared")

	if want := (notify.Ntfy{Server: "https://ntfy.example", Topic: "runs", Token: notifyCanary}); s.pushedTo != want {
		t.Errorf("the laptop pushed to %+v, want %+v", s.pushedTo, want)
	}
	wantOutput(t, s.read("conf"), `url = "https://ntfy.example/runs"`, "Bearer "+notifyCanary)
	wantOutput(t, s.read("body"), "dross notify test", "helicon")
	wantOutput(t, s.read("argv"), "Title: "+sampleTitle)
	if strings.Contains(s.read("argv"), "CANARY") {
		t.Error("the token is in the argv of ssh or curl")
	}
	if got := s.read("proxy"); got != "http://proxy.example" {
		t.Errorf("curl saw SAMPLE_PROXY=%q, want the value a run would see", got)
	}
	s.noLeftovers()
}

// TestNotifyTestOneFailing: each fails alone, with the others still tried.
func TestNotifyTestOneFailing(t *testing.T) {
	const (
		desktop = "desktop from this machine: "
		push    = "push from this machine: "
		host    = "push from helicon: "
	)
	for _, tc := range []struct {
		name  string
		setup func(*sampler)
		want  []string
	}{
		{"desktop", func(s *sampler) { s.desktop = notify.Result{Reason: "osascript exited 1"} },
			[]string{desktop + "failed: osascript exited 1", push + "delivered", host + "delivered"}},
		{"push", func(s *sampler) { s.push = notify.Result{Reason: "timed out"} },
			[]string{desktop + "delivered", push + "failed: timed out", host + "delivered"}},
		{"host", func(s *sampler) { s.write("answers/helicon", "0 401 0.1") },
			[]string{desktop + "delivered", push + "delivered", host + "failed: "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSampler(t, "helicon")
			tc.setup(s)
			lines, err := s.run()
			if err == nil || !strings.Contains(err.Error(), "1 of 3") {
				t.Errorf("err = %v, want one saying 1 of 3", err)
			}
			wantSampleLines(t, lines, tc.want...)
			s.noLeftovers()
		})
	}
}

// TestNotifyTestHostReasons: the reason is the one `verify status` prints for the
// same answer to a run's push, and nothing is tried twice while the user waits.
func TestNotifyTestHostReasons(t *testing.T) {
	for _, tc := range []struct {
		answer string
		push   remote.PushStatus
	}{
		{"0 401 0.1", remote.PushStatus{Result: remote.PushFailedHTTP, Code: 401}},
		{"0 302 0.1", remote.PushStatus{Result: remote.PushFailedHTTP, Code: 302}},
		{"6 000 0.0", remote.PushStatus{Result: remote.PushFailedCurl, Code: 6}},
		{"7 000 0.0", remote.PushStatus{Result: remote.PushFailedCurl, Code: 7}},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			s := newSampler(t, "helicon")
			s.write("answers/helicon", tc.answer)
			lines, err := s.run()
			if err == nil {
				t.Error("exit 0")
			}
			tc.push.Claimed = true
			status := hostPushLine(
				localstore.DetachedRun{Host: "helicon", Channels: []string{localstore.ChannelPush}},
				remote.RunStatus{DirExists: true, Push: tc.push})
			_, reason, ok := strings.Cut(status, " failed: ")
			if !ok {
				t.Fatalf("status says %q", status)
			}
			if got, want := lines[len(lines)-1], "push from helicon: failed: "+reason; got != want {
				t.Errorf("got  %q\nwant %q", got, want)
			}
			if got := s.read("curl-calls"); got != "helicon" {
				t.Errorf("curl ran for %q, want once", got)
			}
			s.noLeftovers()
		})
	}
}

func TestNotifyTestEveryGrantedHost(t *testing.T) {
	for _, tc := range []struct{ name, how, want string }{
		{"both deliver", "", "delivered"},
		{"one is down", "down", "failed: the host could not be reached"},
		{"one has no curl", "no-curl", "failed: curl is not installed there"},
		{"one has no room", "no-tmp", "failed: the host could not run the test"},
		{"one says nothing", "silent", "failed: the host did not say how the push went"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSampler(t, "helicon", "anachryon")
			if tc.how != "" {
				s.write("helicon", tc.how)
			}
			lines, err := s.run()
			if (err != nil) != (tc.how != "") {
				t.Errorf("err = %v", err)
			}
			wantSampleLines(t, lines, "desktop", "push from this machine: delivered",
				"push from helicon: "+tc.want, "push from anachryon: delivered")
			s.noLeftovers()
		})
	}
}

func TestNotifyTestHostThatHangs(t *testing.T) {
	s := newSampler(t, "helicon", "anachryon")
	s.write("helicon", "hangs")
	// Before its directory goes: nothing else ends the stub.
	t.Cleanup(func() {
		s.write("let", "")
		waitFor(t, "the hanging ssh to end", func() bool {
			_, err := os.Stat(filepath.Join(s.dir, "let-go"))
			return err == nil
		})
	})
	orig := sampleHostLimit
	t.Cleanup(func() { sampleHostLimit = orig })
	// Long enough for the other host's part, on a busy machine too.
	sampleHostLimit = 5 * time.Second
	lines, err := s.run()
	if err == nil {
		t.Error("exit 0")
	}
	wantSampleLines(t, lines, "desktop", "push from this machine: delivered",
		"push from helicon: failed: the host did not answer within 5s", "push from anachryon: delivered")
}

// TestNotifyTestDroppedConnection: the host cleans up without the laptop, whether the
// loss reaches it as a signal or only as an output nobody reads.
func TestNotifyTestDroppedConnection(t *testing.T) {
	for _, how := range []string{"drop-hup", "drop-pipe"} {
		t.Run(how, func(t *testing.T) {
			s := newSampler(t, "helicon")
			s.write("helicon", how)
			lines, err := s.run()
			if err == nil {
				t.Error("exit 0")
			}
			wantSampleLines(t, lines, "desktop", "push from this machine: delivered",
				"push from helicon: failed: the host could not be reached, or the connection to it was lost")
			waitFor(t, "the host to remove its temp directory", func() bool { return len(s.temps()) == 0 })
			s.noLeftovers()
		})
	}
}

func TestNotifyTestWithoutAHost(t *testing.T) {
	const none = "push from a host: no host was tested, because "
	for _, tc := range []struct {
		name  string
		setup func(*sampler)
		want  string
	}{
		{"none granted", func(*sampler) {}, none + "this repo has no granted host"},
		{"no repo", func(s *sampler) { chdir(s.t, realTempDir(s.t)) }, none + "hosts are granted per repo: no .dross directory found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSampler(t)
			tc.setup(s)
			lines, err := s.run()
			if err != nil {
				t.Errorf("err = %v, want none when the rest delivered", err)
			}
			wantSampleLines(t, lines, "desktop", "push from this machine: delivered", tc.want)

			s.push = notify.Result{Reason: "timed out"}
			lines, err = s.run()
			if err == nil {
				t.Error("exit 0 with the laptop's push failed")
			}
			wantSampleLines(t, lines, "desktop", "push from this machine: failed", tc.want)
		})
	}

	// A damaged .dross is a repo still, and its grant may be sitting right there.
	for _, tc := range []struct {
		name   string
		damage func(*sampler) error
		want   string
	}{
		{"project.toml is missing", func(s *sampler) error {
			return os.Remove(filepath.Join(s.root, "project.toml"))
		}, "missing .dross/project.toml"},
		// A link into a directory that isn't there: missing to a reader, and no write
		// can create it, not even root's.
		{"state.json can't be written", func(s *sampler) error {
			path := filepath.Join(s.root, "state.json")
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return os.Symlink(filepath.Join(s.dir, "not-there", "state.json"), path)
		}, "state.json: no such file or directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSampler(t, "helicon")
			if err := tc.damage(s); err != nil {
				t.Fatal(err)
			}
			lines, err := s.run()
			if err == nil || !strings.Contains(err.Error(), "1 of 3") {
				t.Errorf("err = %v, want one saying 1 of 3", err)
			}
			wantSampleLines(t, lines, "desktop from this machine: delivered", "push from this machine: delivered",
				"push from the granted host: failed: ")
			wantOutput(t, lines[2], tc.want)
			if got := s.read("ssh-calls"); got != "" {
				t.Errorf("contacted %q from a damaged repo", got)
			}
		})
	}

	t.Run("grants that can't be read", func(t *testing.T) {
		s := newSampler(t, "helicon")
		b, err := os.ReadFile(localstore.Path(s.root))
		if err != nil {
			t.Fatal(err)
		}
		// Valid TOML, which the check for channels lets through: one it cannot parse is
		// refused there, before the first send.
		writeLocalStore(t, s.root, "mutation_remote_env = \"DROSS_TEST_UNSET_NAME\"\n"+string(b))
		lines, err := s.run()
		if err == nil {
			t.Error("exit 0")
		}
		wantSampleLines(t, lines, "desktop", "push from this machine: delivered", "push from the granted host: failed: ")
		wantOutput(t, lines[2], "DROSS_TEST_UNSET_NAME")
		if got := s.read("ssh-calls"); got != "" {
			t.Errorf("contacted %q without its grant", got)
		}
	})
	t.Run("push is off", func(t *testing.T) {
		s := newSampler(t, "helicon")
		mustNotify(t, "", "off", "push")
		lines, err := s.run()
		if err != nil {
			t.Errorf("err = %v", err)
		}
		wantSampleLines(t, lines, "desktop from this machine: delivered")
		if got := s.read("ssh-calls"); got != "" {
			t.Errorf("contacted %q with push off", got)
		}
	})
}

// TestNotifyTestContactsNobody: with nothing configured, or in a repo that names a
// channel, it stops before the first send.
func TestNotifyTestContactsNobody(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		setup      func(*sampler)
	}{
		{"no channel", "dross notify set", func(s *sampler) { mustNotify(s.t, "", "off") }},
		{"a repo that names one", "project.toml", func(s *sampler) {
			if err := os.WriteFile(filepath.Join(s.root, "project.toml"), []byte("[notify]\ntopic = \"theirs\"\n"), 0o644); err != nil {
				s.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSampler(t, "helicon")
			tc.setup(s)
			lines, err := s.run()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one naming %s", err, tc.want)
			}
			if len(s.order) > 0 || s.read("ssh-calls") != "" {
				t.Errorf("sent %v and called %q", s.order, s.read("ssh-calls"))
			}
			wantSampleLines(t, lines, "")
		})
	}
}
