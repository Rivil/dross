package remote

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/notify"
)

// What the shell says for each verdict is held to the laptop's words in
// internal/cmd (TestPushTextMatchesTheLaptop). Here are the parts no verdict
// decides: the time, the length, and names that try to break out.

var textRun = notify.Run{Project: "shop", Phase: "cart-totals", Host: "helicon"}

const textNow = 1_800_000_000

// pushText runs the shell on a run directory holding files, at textNow.
func pushText(t *testing.T, r notify.Run, files map[string]string) (title, body string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash on PATH")
	}
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bash, "-s")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(fmt.Sprintf("date() { echo %d; }\n", textNow) + PushText(r) +
		"__dross_push_text " + shellQuote(dir) + "\nprintf '%s\\001%s' \"$__title\" \"$__body\"\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	title, body, ok := strings.Cut(string(out), "\x01")
	if !ok {
		t.Fatalf("no text in %q", out)
	}
	return title, body
}

func TestPushTextElapsed(t *testing.T) {
	now := time.Unix(textNow, 0)
	for name, tc := range map[string]struct {
		started string
		since   time.Duration
		want    string
	}{
		"just started":       {since: 59 * time.Second, want: "0m"},
		"under an hour":      {since: 59*time.Minute + 59*time.Second, want: "59m"},
		"an hour":            {since: time.Hour, want: "1h"},
		"hours and minutes":  {since: 3*time.Hour + 5*time.Minute, want: "3h05m"},
		"many hours":         {since: 26*time.Hour + 10*time.Minute, want: "26h10m"},
		"clock stepped back": {since: -2 * time.Hour, want: "0m"},
		"never started":      {started: "none", want: notify.NeverStarted},
		"empty stamp":        {started: "\n", want: notify.NeverStarted},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"exit": "0\n", packagesFile: ""}
			end := notify.End{Run: textRun, Outcome: notify.Finished, Ended: now}
			switch tc.started {
			case "":
				end.Started = now.Add(-tc.since)
				files["started"] = fmt.Sprintf("%d\n", end.Started.Unix())
			case "none":
			default:
				files["started"] = tc.started
			}
			_, got := pushText(t, textRun, files)
			if _, want := end.Text(); got != want {
				t.Errorf("shell\n%s\nGo\n%s", got, want)
			}
			if !strings.Contains(got, "\nElapsed: "+tc.want+"\n") {
				t.Errorf("want elapsed %q:\n%s", tc.want, got)
			}
		})
	}
}

// TestPushTextCutsALongReason where Go cuts it, counting bytes.
func TestPushTextCutsALongReason(t *testing.T) {
	var lines, failed []string
	for i := range 200 {
		name := fmt.Sprintf("./internal/żółw%03d", i)
		lines = append(lines, "3 no "+name)
		failed = append(failed, name+" (exit 3)")
	}
	_, got := pushText(t, textRun, map[string]string{"exit": "0\n", packagesFile: strings.Join(lines, "\n") + "\n", "started": fmt.Sprint(textNow)})
	now := time.Unix(textNow, 0)
	_, want := notify.End{Run: textRun, Reason: "no report from " + strings.Join(failed, ", "), Started: now, Ended: now}.Text()
	if got != want {
		t.Errorf("shell\n%s\nGo\n%s", got, want)
	}
	if len(got) >= 4096 || !strings.Contains(got, notify.ReasonCut) {
		t.Errorf("%d bytes, and it has to say that it was cut:\n%s", len(got), got)
	}
}

func TestPushTextWithHostileNames(t *testing.T) {
	r := notify.Run{Project: "it's\n$(touch x) `touch x`\r\nX-Evil: 1", Phase: `a"b\n`, Host: "h$HOME"}
	title, body := pushText(t, r, map[string]string{"exit": "0\n", packagesFile: ""})
	wantTitle, wantBody := notify.End{Run: r, Outcome: notify.Finished, Ended: time.Unix(textNow, 0)}.Text()
	if title != wantTitle || body != wantBody {
		t.Errorf("shell\n%s\n%s\nGo\n%s\n%s", title, body, wantTitle, wantBody)
	}
	if strings.ContainsAny(title, "\r\n") || !strings.Contains(title, "$(touch x)") {
		t.Errorf("title %q, want one line with the name unexpanded", title)
	}
}
