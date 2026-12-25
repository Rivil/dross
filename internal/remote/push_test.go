package remote

import (
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// The sender runs here under real bash with a stub curl on PATH. The stub plays
// a list of answers and records what it was given; nothing goes on the network.

const (
	pushToken = "tk_CANARYTOKEN"
	pushTopic = "CANARYTOPIC"
)

var pushSpec = PushSpec{Server: "https://canaryserver.example", Topic: pushTopic, Token: pushToken}

// stubCurl plays line N of `answers` on call N, and the last one after that. A
// line is "<exit> <what -w prints>".
const stubCurl = `#!/bin/bash
s=%s
echo call >> "$s/calls"
n=$(wc -l < "$s/calls" | tr -d ' ')
printf '%%s\n' "$@" > "$s/argv.$n"
prev=
for a in "$@"; do
[ "$prev" = -K ] && { cat "$a" > "$s/conf.$n"; ls -l "$a" | cut -c1-10 > "$s/mode.$n"; }
[ "$prev" = --max-time ] && limit=$a
prev=$a
done
cat > "$s/body.$n"
[ -z "$limit" ] || [ ! -e "$s/clock" ] || echo $(( $(cat "$s/clock") + limit )) > "$s/clock"
[ ! -e "$s/during" ] || . "$s/during"
line=$(sed -n "${n}p" "$s/answers"); [ -n "$line" ] || line=$(tail -1 "$s/answers")
echo "curl: could not reach canaryserver.example" >&2
printf '%%s' "${line#* }"
exit "${line%%%% *}"
`

// fakeClock makes time pass only when something sleeps or curl runs.
const fakeClock = `date() { cat "$S/clock"; }
sleep() { echo "$1" >> "$S/sleeps"; echo $(( $(cat "$S/clock") + $1 )) > "$S/clock"; [ ! -e "$S/asleep" ] || . "$S/asleep"; }
`

type pusher struct {
	t    *testing.T
	bash string
	stub string // where the stub curl keeps its answers and records
	bin  string
	work string
	dir  string // the run directory
}

func newPusher(t *testing.T, answers ...string) *pusher {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash on PATH")
	}
	p := &pusher{t: t, bash: bash, stub: t.TempDir(), bin: t.TempDir(), work: tempWorkdir(t)}
	p.dir = filepath.Join(p.work, RunsDirName, "r-1")
	if err := os.MkdirAll(p.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p.write(filepath.Join(p.stub, "answers"), strings.Join(answers, "\n")+"\n")
	p.write(filepath.Join(p.stub, "clock"), "1000\n")
	p.write(filepath.Join(p.bin, "curl"), fmt.Sprintf(stubCurl, shellQuote(p.stub)))
	if err := os.Chmod(filepath.Join(p.bin, "curl"), 0o755); err != nil {
		t.Fatal(err)
	}
	p.configure(pushSpec)
	return p
}

func (p *pusher) write(file, body string) {
	p.t.Helper()
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *pusher) read(file string) string {
	p.t.Helper()
	b, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		p.t.Fatal(err)
	}
	return string(b)
}

// sh runs a script on stdin, as ssh hands one over, and returns its output.
func (p *pusher) sh(script string, env ...string) string {
	p.t.Helper()
	cmd := exec.Command(p.bash, "-s")
	cmd.Dir = p.work
	cmd.Env = append(append(os.Environ(), "PATH="+p.bin+":"+os.Getenv("PATH"), "S="+p.stub), env...)
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		p.t.Fatalf("%v\n%s\n%s", err, out, script)
	}
	return string(out)
}

func (p *pusher) configure(s PushSpec) {
	p.t.Helper()
	conf, err := writePushConf(p.dir, s)
	if err != nil {
		p.t.Fatal(err)
	}
	p.sh(conf + "\n")
}

func (p *pusher) call() string {
	return "__dross_push " + shellQuote(p.dir) + " 'the title' 'the body'\n"
}

// send runs the sender on the fake clock and fails if it printed anything.
func (p *pusher) send() {
	p.t.Helper()
	if out := p.sh(pushFunc + fakeClock + p.call()); out != "" {
		p.t.Errorf("the sender printed %q", out)
	}
}

func (p *pusher) calls() int { return strings.Count(p.read(filepath.Join(p.stub, "calls")), "call") }
func (p *pusher) clock() int {
	n, err := strconv.Atoi(strings.TrimSpace(p.read(filepath.Join(p.stub, "clock"))))
	if err != nil {
		p.t.Fatal(err)
	}
	return n - 1000
}

// want checks how many calls were made and what the sender recorded.
func (p *pusher) want(calls int, result string) {
	p.t.Helper()
	if got := p.calls(); got != calls {
		p.t.Errorf("curl ran %d times, want %d", got, calls)
	}
	if got := strings.TrimSuffix(p.read(filepath.Join(p.dir, pushResultFile)), "\n"); got != result {
		p.t.Errorf("result %q, want %q", got, result)
	}
	p.wantNoConf()
}

func (p *pusher) wantNoConf() {
	p.t.Helper()
	if _, err := os.Lstat(filepath.Join(p.dir, pushConfFile)); !os.IsNotExist(err) {
		p.t.Errorf("the private copy is still there (%v)", err)
	}
}

// TestPushRetriesOnlyWhenNothingArrived, and records how it went.
func TestPushRetriesOnlyWhenNothingArrived(t *testing.T) {
	const down, unknown = "7 000 0.000000", "6 000 0.000000"
	for _, tc := range []struct {
		name    string
		answers []string
		calls   int
		result  string
	}{
		{"delivered", []string{"0 200 0.012345"}, 1, "delivered"},
		{"delivered, then the line dropped", []string{"56 200 0.012345"}, 1, "delivered"},
		{"no address, no connection, then up", []string{unknown, down, "0 200 0.012345"}, 3, "delivered"},
		{"no address for the proxy, then up", []string{"5 000 0.000000", "0 200 0.01"}, 2, "delivered"},
		{"never connected in time, then up", []string{"28 000 0.000000", "0 200 0.01"}, 2, "delivered"},
		{"never connected in time, comma locale", []string{"28 000 0,000000", "0 200 0.01"}, 2, "delivered"},
		{"timed out after connecting", []string{"28 000 0.012345"}, 1, "failed curl 28"},
		{"timed out, connect time unknown", []string{"28 000"}, 1, "failed curl 28"},
		{"connection reset", []string{"56 000 0.012345"}, 1, "failed curl 56"},
		{"bad certificate", []string{"60 000 0.012345"}, 1, "failed curl 60"},
		{"redirect", []string{"0 302 0.012345"}, 1, "failed http 302"},
		{"forbidden", []string{"0 403 0.012345"}, 1, "failed http 403"},
		{"server error", []string{"0 500 0.012345"}, 1, "failed http 500"},
		{"no address, then forbidden", []string{unknown, "0 403 0.01"}, 2, "failed http 403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPusher(t, tc.answers...)
			p.send()
			p.want(tc.calls, tc.result)
			if got := p.read(filepath.Join(p.stub, "body.1")); got != "the body" {
				t.Errorf("body %q", got)
			}
		})
	}
}

// TestPushGivesUpWithinFourMinutes whether each failure is quick or takes the
// whole of an attempt. The stub curl adds its --max-time to the clock, so an
// attempt without one would never end this.
func TestPushGivesUpWithinFourMinutes(t *testing.T) {
	p := newPusher(t, "7 000 0.000000")
	p.send()
	calls := p.calls()
	p.want(calls, "failed curl 7")
	if calls < 4 {
		t.Errorf("gave up after %d attempts", calls)
	}
	if spent := p.clock(); spent > 240 || spent < 240-pushAttemptLimit-pushRetryWait {
		t.Errorf("gave up after %ds, want just under 240", spent)
	}
	for n := 1; n <= calls; n++ {
		if argv := p.read(filepath.Join(p.stub, fmt.Sprintf("argv.%d", n))); !strings.Contains(argv, "--max-time\n"+strconv.Itoa(pushAttemptLimit)+"\n") {
			t.Errorf("attempt %d has no limit:\n%s", n, argv)
		}
	}

	t.Run("clock goes back", func(t *testing.T) {
		p := newPusher(t, "7 000 0.000000")
		p.write(filepath.Join(p.stub, "during"), `echo 10 > "$s/clock"`)
		p.send()
		p.want(1, "failed curl 7")
	})
}

// TestPushIsSentOnceByTwoSenders started on one run directory. Every external
// mkdir and touch is slowed, which holds the gap of a claim that checks first
// and takes later wide open.
func TestPushIsSentOnceByTwoSenders(t *testing.T) {
	p := newPusher(t, "0 200 0.012345")
	for _, tool := range []string{"mkdir", "touch"} {
		real, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		p.write(filepath.Join(p.bin, tool), "#!/bin/sh\nsleep 0.3\nexec "+real+" \"$@\"\n")
		if err := os.Chmod(filepath.Join(p.bin, tool), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p.sh(pushFunc + p.callInBackground() + p.callInBackground() + "wait\n")
	p.want(1, "delivered")
}

func (p *pusher) callInBackground() string { return "( " + strings.TrimSpace(p.call()) + " ) &\n" }

// TestPushKeepsTheChannelPrivate: it reaches curl through a 0600 file and is in
// no argv, on no stream, and not in what the job's argv will carry.
func TestPushKeepsTheChannelPrivate(t *testing.T) {
	p := newPusher(t, "6 000 0.000000", "0 200 0.012345")
	p.send()
	p.want(2, "delivered")
	for n := 1; n <= 2; n++ {
		file := func(name string) string { return p.read(filepath.Join(p.stub, fmt.Sprintf("%s.%d", name, n))) }
		argv := file("argv")
		if first, _, _ := strings.Cut(argv, "\n"); first != "-q" {
			t.Errorf("curl's first argument is %q, want -q", first)
		}
		for _, secret := range []string{pushToken, pushTopic, "canaryserver"} {
			if strings.Contains(argv, secret) {
				t.Errorf("%s is in curl's argv:\n%s", secret, argv)
			}
		}
		for _, line := range strings.Split(argv, "\n") {
			if line == "-L" || strings.HasPrefix(line, "--location") {
				t.Errorf("curl is told to follow redirects:\n%s", argv)
			}
		}
		if got := file("mode"); got != "-rw-------\n" {
			t.Errorf("curl read a config with mode %q", got)
		}
		want := `url = "https://canaryserver.example/CANARYTOPIC"` + "\n" + `header = "Authorization: Bearer ` + pushToken + `"` + "\n"
		if got := file("conf"); got != want {
			t.Errorf("config\n%s\nwant\n%s", got, want)
		}
	}
}

// TestPushConfIsPrivateFromItsCreation: the shell opens the file before printf
// runs, so a printf that looks at it sees the mode it was created with.
func TestPushConfIsPrivateFromItsCreation(t *testing.T) {
	p := newPusher(t)
	conf := filepath.Join(p.dir, pushConfFile)
	p.write(conf, "an old one\n")
	if err := os.Chmod(conf, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd, err := writePushConf(p.dir, pushSpec)
	if err != nil {
		t.Fatal(err)
	}
	p.sh("umask 022\nprintf() { ls -l " + shellQuote(conf) + " | cut -c1-10 > \"$S/created\"; builtin printf \"$@\"; }\n" + cmd + "\n")
	if got := p.read(filepath.Join(p.stub, "created")); got != "-rw-------\n" {
		t.Errorf("created with mode %q", got)
	}

	t.Run("a failed write leaves nothing", func(t *testing.T) {
		out := p.sh("printf() { builtin printf 'half'; return 1; }\n" + cmd + " || echo failed\n")
		if out != "failed\n" {
			t.Errorf("output %q, want only the failure", out)
		}
		p.wantNoConf()
	})
}

func TestPushConfRefusesUnsafeValues(t *testing.T) {
	for name, s := range map[string]PushSpec{
		"nothing":       {},
		"no server":     {Topic: "t"},
		"no topic":      {Server: "https://ntfy.sh"},
		"quoted token":  {Server: "https://ntfy.sh", Topic: "t", Token: "CANARY\"\nurl = \"http://evil"},
		"token in http": {Server: "http://ntfy.sh", Topic: "t", Token: "CANARY"},
	} {
		if cmd, err := writePushConf("d", s); err == nil {
			t.Errorf("%s: accepted: %s", name, cmd)
		} else if strings.Contains(err.Error(), "CANARY") {
			t.Errorf("%s: the error carries the token: %v", name, err)
		}
	}
	cmd, err := writePushConf("d", PushSpec{Server: "http://box.lan/ntfy/", Topic: "t"})
	if err != nil || !strings.Contains(cmd, `url = "http://box.lan/ntfy/t"`) || strings.Contains(cmd, "Authorization") {
		t.Errorf("no token, trailing slash: %s, %v", cmd, err)
	}
}

func TestPushSampleScriptRefusesWhatItCannotSend(t *testing.T) {
	host := Target{Host: "helicon", Workdir: "/srv/dross"}
	for name, tc := range map[string]struct {
		target Target
		spec   PushSpec
	}{
		"an unsafe host":     {Target{Host: "-oProxyCommand=x", Workdir: "/srv/dross"}, pushSpec},
		"an unsafe channel":  {host, PushSpec{Server: "http://ntfy.sh", Topic: "t", Token: pushToken}},
		"no channel to test": {host, PushSpec{}},
	} {
		script, err := PushSampleScript(tc.target, tc.spec, "title", "body")
		if err == nil || script != "" {
			t.Errorf("%s: script %q, err %v; want only an error", name, script, err)
		}
	}
	script, err := PushSampleScript(host, pushSpec, "title", "body")
	if err != nil || !strings.Contains(script, "__dross_push . 'title' 'body' once\n") {
		t.Errorf("a good target and channel: err %v, script:\n%s", err, script)
	}
}

// TestPushArrivesIntact through the real curl.
func TestPushArrivesIntact(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl on PATH")
	}
	type request struct{ method, path, title, body, auth string }
	got := make(chan request, 4)
	var status atomic.Int32
	status.Store(http.StatusOK)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body) // a short body fails the comparison below
		got <- request{r.Method, r.URL.Path, r.Header.Get("Title"), string(b), r.Header.Get("Authorization")}
		code := int(status.Load())
		if code == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(code)
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	const title = `it's "café" — run finished`
	const body = "żółw's run\n$(id) `id` \\n 100% @file\nnext: dross verify results p"

	run := func(t *testing.T) *pusher {
		t.Helper()
		p := newPusher(t)
		if err := os.Remove(filepath.Join(p.bin, "curl")); err != nil {
			t.Fatal(err)
		}
		// A .curlrc that is read sends the push nowhere.
		home := t.TempDir()
		p.write(filepath.Join(home, ".curlrc"), "proxy = \"http://127.0.0.1:1\"\n")
		p.configure(PushSpec{Server: srv.URL, Topic: "runs", Token: "tk_1"})
		out := p.sh(pushFunc+"__dross_push "+shellQuote(p.dir)+" "+shellQuote(title)+" "+shellQuote(body)+"\n",
			"HOME="+home, "CURL_HOME="+home, "CURL_CA_BUNDLE="+ca, "NO_PROXY=127.0.0.1")
		if out != "" {
			t.Errorf("the sender printed %q", out)
		}
		return p
	}

	run(t).want(0, "delivered")
	want := request{"POST", "/runs", title, body, "Bearer tk_1"}
	select {
	case r := <-got:
		if r != want {
			t.Errorf("the server got\n%+v\nwant\n%+v", r, want)
		}
	default:
		t.Fatal("the server got nothing")
	}

	t.Run("redirect is not followed", func(t *testing.T) {
		status.Store(http.StatusFound)
		run(t).want(0, "failed http 302")
		if n := len(got); n != 1 {
			t.Errorf("%d requests, want 1", n)
		}
	})
}

// TestPushWithoutCurl runs with a PATH that has what the sender needs but curl.
func TestPushWithoutCurl(t *testing.T) {
	p := newPusher(t)
	bin := t.TempDir()
	for _, tool := range []string{"mkdir", "date", "sleep", "rm", "mv"} {
		real, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	if out := p.sh("PATH=" + shellQuote(bin) + "\n" + pushFunc + p.call() + "echo \"exit $?\"\n"); out != "exit 0\n" {
		t.Errorf("output %q, want exit 0 and nothing else", out)
	}
	p.want(0, "failed no-curl")
}

func TestPushWithoutItsConfig(t *testing.T) {
	p := newPusher(t, "0 200 0.01")
	if err := os.Remove(filepath.Join(p.dir, pushConfFile)); err != nil {
		t.Fatal(err)
	}
	p.send()
	p.want(0, "failed no-config")
}

// TestPushThatCannotBeClaimed is recorded, unlike one somebody else claimed, and
// leaves the push to the laptop.
func TestPushThatCannotBeClaimed(t *testing.T) {
	p := newPusher(t, "0 200 0.01")
	p.sh(pushFunc + "( mkdir() { return 1; }\n" + p.call() + ")\n")
	p.want(0, "failed no-claim")
	if got := p.claim(); got != PushWon {
		t.Errorf("claim = %q, want won", got)
	}

	p = newPusher(t, "0 200 0.01")
	if err := os.Mkdir(filepath.Join(p.dir, pushClaimDir), 0o755); err != nil {
		t.Fatal(err)
	}
	p.send()
	if got := p.read(filepath.Join(p.dir, pushResultFile)); got != "" || p.calls() != 0 {
		t.Errorf("result %q after %d calls for somebody else's claim, want neither", got, p.calls())
	}
}

// TestPushEmptiesACopyItCannotRemove.
func TestPushEmptiesACopyItCannotRemove(t *testing.T) {
	p := newPusher(t, "0 200 0.01")
	p.sh(pushFunc + "rm() { return 1; }\n" + p.call())
	b, err := os.ReadFile(filepath.Join(p.dir, pushConfFile))
	if err != nil || len(b) != 0 {
		t.Errorf("the copy holds %d bytes, %v; want it empty", len(b), err)
	}
	if got := p.read(filepath.Join(p.dir, pushResultFile)); got != "delivered\n" {
		t.Errorf("result %q", got)
	}
}

// TestPushStopsForARetiredRun before the first attempt and between two.
func TestPushStopsForARetiredRun(t *testing.T) {
	off := func(p *pusher) string { return ": > " + shellQuote(filepath.Join(p.dir, pushOffFile)) }
	t.Run("off from the start", func(t *testing.T) {
		p := newPusher(t, "0 200 0.01")
		p.sh(off(p) + "\n")
		p.send()
		p.want(0, "stopped")
	})
	t.Run("off while waiting", func(t *testing.T) {
		p := newPusher(t, "7 000 0.000000", "0 200 0.01")
		p.write(filepath.Join(p.stub, "asleep"), off(p))
		p.send()
		p.want(1, "stopped")
		if got := p.read(filepath.Join(p.stub, "sleeps")); got != "1\n" {
			t.Errorf("slept %q, want it to stop after one second", got)
		}
	})
	t.Run("off during an attempt", func(t *testing.T) {
		p := newPusher(t, "7 000 0.000000", "0 200 0.01")
		p.write(filepath.Join(p.stub, "during"), off(p))
		p.send()
		p.want(1, "stopped")
	})
	for _, when := range []string{"asleep", "during"} {
		t.Run("directory removed, "+when, func(t *testing.T) {
			p := newPusher(t, "7 000 0.000000", "0 200 0.01")
			p.write(filepath.Join(p.stub, when), "rm -rf "+shellQuote(p.dir))
			p.send()
			p.want(1, "")
			if _, err := os.Lstat(p.dir); !os.IsNotExist(err) {
				t.Errorf("the run directory is back (%v)", err)
			}
		})
	}
	t.Run("directory gone from the start", func(t *testing.T) {
		p := newPusher(t, "0 200 0.01")
		if err := os.RemoveAll(p.dir); err != nil {
			t.Fatal(err)
		}
		p.send()
		p.want(0, "")
		if _, err := os.Lstat(p.dir); !os.IsNotExist(err) {
			t.Errorf("the run directory is back (%v)", err)
		}
	})
}

func (p *pusher) claim() PushClaim {
	p.t.Helper()
	script, err := PushClaimScript(Target{Host: host, Workdir: p.work}, RunsDirName+"/r-1")
	if err != nil {
		p.t.Fatal(err)
	}
	c, err := ParsePushClaim("Welcome!\n" + p.sh(script))
	if err != nil {
		p.t.Fatal(err)
	}
	return c
}

func TestPushClaimForTheLaptop(t *testing.T) {
	t.Run("won, and won again", func(t *testing.T) {
		p := newPusher(t, "0 200 0.01")
		for range 2 {
			if got := p.claim(); got != PushWon {
				t.Errorf("claim = %q, want won", got)
			}
			p.wantNoConf()
		}
		p.configure(pushSpec) // even with a copy to send from
		p.send()
		if n := p.calls(); n != 0 {
			t.Errorf("the host sent %d after the laptop won", n)
		}
	})
	t.Run("taken by the host", func(t *testing.T) {
		p := newPusher(t, "0 200 0.01")
		p.send()
		if got := p.claim(); got != PushTaken {
			t.Errorf("claim = %q, want taken", got)
		}
		p.want(1, "delivered")
	})
	t.Run("retired", func(t *testing.T) {
		p := newPusher(t)
		p.write(filepath.Join(p.dir, pushOffFile), "")
		if got := p.claim(); got != PushTaken {
			t.Errorf("claim = %q, want taken", got)
		}
	})
	t.Run("gone", func(t *testing.T) {
		p := newPusher(t)
		if err := os.RemoveAll(p.dir); err != nil {
			t.Fatal(err)
		}
		if got := p.claim(); got != PushGone {
			t.Errorf("claim = %q, want gone", got)
		}
		if _, err := os.Lstat(p.dir); !os.IsNotExist(err) {
			t.Errorf("the run directory is back (%v)", err)
		}
	})
	t.Run("cannot be made", func(t *testing.T) {
		p := newPusher(t)
		script, err := PushClaimScript(Target{Host: host, Workdir: p.work}, RunsDirName+"/r-1")
		if err != nil {
			t.Fatal(err)
		}
		if out := p.sh("( mkdir() { return 1; }\n" + script + " ) || echo failed\n"); out != "failed\n" {
			t.Errorf("output %q, want a failure and no outcome", out)
		}
	})
	t.Run("cannot be marked", func(t *testing.T) {
		p := newPusher(t)
		script, err := PushClaimScript(Target{Host: host, Workdir: p.work}, RunsDirName+"/r-1")
		if err != nil {
			t.Fatal(err)
		}
		// A link to nowhere in the mark's place makes the write fail, for root
		// too, and does not read as a mark.
		out := p.sh("( mkdir() { command mkdir \"$1\" && ln -s /nonexistent/x \"$1/laptop\"; }\n" +
			"rmdir() { command rm -r \"$1\"; }\n" + script + " ) 2>/dev/null || echo failed\n")
		if out != "failed\n" {
			t.Errorf("output %q, want a failure and no outcome", out)
		}
		if got := p.claim(); got != PushWon {
			t.Errorf("asked again: %q, want won", got)
		}
	})
	t.Run("not a run directory", func(t *testing.T) {
		for _, dir := range []string{"", "src", RunsDirName, RunsDirName + "/../x"} {
			if s, err := PushClaimScript(Target{Host: host, Workdir: "/w"}, dir); err == nil {
				t.Errorf("accepted %q: %s", dir, s)
			}
		}
	})
	for _, out := range []string{"", "won", "push: lost\n"} {
		if c, err := ParsePushClaim(out); err == nil {
			t.Errorf("ParsePushClaim(%q) = %q, want an error", out, c)
		}
	}
}
