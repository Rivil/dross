package remote

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// awkwardLog has what a log must come through with: lines that read as frame
// lines, bytes that are no text, and no newline at the end.
var awkwardLog = []byte("lock=acquired\nrunlog=end\nrunlog=missing\n\x00\x00\xff\xfe\r\n  spaced  \n" +
	strings.Repeat("      KILLED CONDITIONALS_NEGATION at a.go:1:2\n", 50) + "Gathering coverage... ")

// logHost is a fakeHost, and a target for it.
func logHost(t *testing.T) (*fakeHost, Target) {
	h := newFakeHost(t)
	return h, Target{Host: host, Workdir: h.work}
}

// runLog runs the real RunLogScript and returns what it printed.
func (h *fakeHost) runLog(tgt Target) string {
	h.t.Helper()
	script, err := RunLogScript(tgt, h.run)
	if err != nil {
		h.t.Fatal(err)
	}
	cmd := exec.Command(h.bash, "-s")
	cmd.Dir = h.path // not the workdir: ssh starts in the home directory
	cmd.Stdin = strings.NewReader(script)
	cmd.Env = append(os.Environ(), "PATH="+h.path+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("the script failed: %v\n%s", err, out)
	}
	return string(out)
}

func TestRunLogComesBackWhole(t *testing.T) {
	const banner = "Welcome to helicon\nLast login: today" // no newline after it
	for name, log := range map[string][]byte{"awkward": awkwardLog, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			h, tgt := logHost(t)
			h.files(map[string]string{"log": string(log)})
			out := h.runLog(tgt)
			for _, out := range []string{out, banner + out, strings.ReplaceAll(out, "\n", "\r\n")} {
				got, found, err := ParseRunLog(out)
				if err != nil || !found || !bytes.Equal(got, log) {
					t.Errorf("ParseRunLog = %q, %v, %v; want the log as it was", got, found, err)
				}
			}
		})
	}
}

// TestRunLogThatIsNotThere is told apart from an empty one, and is no error.
func TestRunLogThatIsNotThere(t *testing.T) {
	for name, gone := range map[string]func(h *fakeHost) string{
		"no log":           func(h *fakeHost) string { return filepath.Join(h.work, h.run, "log") },
		"no run directory": func(h *fakeHost) string { return filepath.Join(h.work, h.run) },
		"no workdir":       func(h *fakeHost) string { return h.work },
	} {
		t.Run(name, func(t *testing.T) {
			h, tgt := logHost(t)
			if err := os.RemoveAll(gone(h)); err != nil {
				t.Fatal(err)
			}
			if log, found, err := ParseRunLog("hello" + h.runLog(tgt)); err != nil || found || log != nil {
				t.Errorf("ParseRunLog = %q, %v, %v; want no log and no error", log, found, err)
			}
		})
	}
}

// TestRunLogCutAnywhereIsAnError: at every point before the closing line is
// complete, and never a shorter log.
func TestRunLogCutAnywhereIsAnError(t *testing.T) {
	h, tgt := logHost(t)
	for _, log := range []string{string(awkwardLog), ""} {
		h.files(map[string]string{"log": log})
		out := h.runLog(tgt)
		for n := range len(strings.TrimSuffix(out, "\n")) {
			if got, found, err := ParseRunLog(out[:n]); !errors.Is(err, ErrRunLogCut) || found || got != nil {
				t.Fatalf("cut after %d of %d bytes: %q, %v, %v; want ErrRunLogCut", n, len(out), got, found, err)
			}
		}
	}
}

// TestRunLogTheHostCannotRead: base64 fails after some of the log is out.
func TestRunLogTheHostCannotRead(t *testing.T) {
	h, tgt := logHost(t)
	h.files(map[string]string{"log": "a log\n"})
	h.put(filepath.Join(h.path, "base64"), "#!"+h.bash+"\nprintf YSBs\nexit 1\n")
	if log, found, err := ParseRunLog(h.runLog(tgt)); err == nil || errors.Is(err, ErrRunLogCut) || found || log != nil {
		t.Errorf("ParseRunLog = %q, %v, %v; want an error of its own", log, found, err)
	}
}

func TestRunLogDamagedOnTheWay(t *testing.T) {
	if log, found, err := ParseRunLog("runlog=begin\nYSBs!!\nrunlog=end\n"); err == nil || errors.Is(err, ErrRunLogCut) || found || log != nil {
		t.Errorf("ParseRunLog = %q, %v, %v; want an error of its own", log, found, err)
	}
}

func TestRunLogScriptRefusesAnotherDirectory(t *testing.T) {
	tgt := Target{Host: host, Workdir: "/srv/dross"}
	for _, dir := range []string{"", ".", "..", "/etc", "../other", RunsDirName, RunsDirName + "/..",
		RunsDirName + "/../x", RunsDirName + "/r-1/..", RunsDirName + "/r-1/../../..", RunsDirName + "/r-1/x",
		RunsDirName + "/r-1/", "./" + RunsDirName + "/r-1", "/srv/dross/" + RunsDirName + "/r-1", "r-1"} {
		if out, err := RunLogScript(tgt, dir); !errors.Is(err, ErrUnsafeTarget) || out != "" {
			t.Errorf("RunLogScript for %q = %q, %v; want ErrUnsafeTarget and no script", dir, out, err)
		}
	}
	if out, err := RunLogScript(Target{Host: host, Workdir: "/srv/../x"}, RunsDirName+"/r-1"); !errors.Is(err, ErrUnsafeTarget) || out != "" {
		t.Errorf("RunLogScript on a bad workdir = %q, %v", out, err)
	}
	if out, err := RunLogScript(tgt, RunsDirName+"/r-1"); err != nil || !strings.Contains(out, "/srv/dross/"+RunsDirName+"/r-1/log") {
		t.Errorf("RunLogScript for a run's own directory = %q, %v", out, err)
	}
}
