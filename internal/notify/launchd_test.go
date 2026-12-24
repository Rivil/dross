package notify

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testBinary = "/usr/local/bin/dross"

// exitWith is launchctl having exited with this code.
type exitWith int

func (e exitWith) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitWith) ExitCode() int { return int(e) }

// fakeLaunchd stands in for launchctl and for the LaunchAgents directory.
type fakeLaunchd struct {
	t      *testing.T
	dir    string
	loaded map[string]bool // by service target
	calls  []string        // verbs, without print
	// refuse is how many bootstraps fail before one works.
	refuse int
	// bootout, when set, answers in place of the usual unloading.
	bootout func(target string) error
	// print, when set, is how every print fails.
	print error
}

func newFakeLaunchd(t *testing.T) *fakeLaunchd {
	t.Helper()
	l := &fakeLaunchd{t: t, dir: filepath.Join(t.TempDir(), "Library", "LaunchAgents"), loaded: map[string]bool{}}
	oldGOOS, oldDir, oldCtl, oldPause := goos, launchAgentsDir, launchctl, bootstrapPause
	t.Cleanup(func() { goos, launchAgentsDir, launchctl, bootstrapPause = oldGOOS, oldDir, oldCtl, oldPause })
	goos = "darwin"
	launchAgentsDir = func() (string, error) { return l.dir, nil }
	launchctl = l.run
	bootstrapPause = 0
	t.Setenv("PATH", "/opt/homebrew/bin:/usr/bin:/bin")
	t.Setenv("SSH_AUTH_SOCK", "/Users/me/.ssh/agent/s.1")
	return l
}

func (l *fakeLaunchd) run(args ...string) error {
	switch verb := args[0]; verb {
	case "print":
		if l.print != nil {
			return l.print
		}
		if !l.loaded[args[1]] {
			return exitWith(113)
		}
		return nil
	case "bootstrap":
		l.calls = append(l.calls, verb)
		if l.refuse > 0 {
			l.refuse--
			return exitWith(5)
		}
		target := args[1] + "/" + strings.TrimSuffix(filepath.Base(args[2]), ".plist")
		if l.loaded[target] {
			return exitWith(5)
		}
		if _, err := os.Stat(args[2]); err != nil {
			l.t.Errorf("bootstrap of a plist that is not there: %v", err)
		}
		l.loaded[target] = true
		return nil
	case "bootout":
		l.calls = append(l.calls, verb)
		if l.bootout != nil {
			return l.bootout(args[1])
		}
		if !l.loaded[args[1]] {
			return exitWith(3)
		}
		delete(l.loaded, args[1])
		return nil
	default:
		l.t.Errorf("unexpected launchctl %q", args)
		return nil
	}
}

// has reports whether repo's job is loaded.
func (l *fakeLaunchd) has(repo string) bool { return l.loaded[serviceTarget(repo)] }

func (l *fakeLaunchd) install(binary, repo string) {
	l.t.Helper()
	if err := Install(binary, repo); err != nil {
		l.t.Fatalf("Install: %v", err)
	}
}

// files lists the LaunchAgents directory, temp files included.
func (l *fakeLaunchd) files() []string {
	l.t.Helper()
	entries, err := os.ReadDir(l.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		l.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// raw returns the one installed plist.
func (l *fakeLaunchd) raw() []byte {
	l.t.Helper()
	files := l.files()
	if len(files) != 1 || !strings.HasSuffix(files[0], ".plist") {
		l.t.Fatalf("LaunchAgents holds %q, want one plist", files)
	}
	b, err := os.ReadFile(filepath.Join(l.dir, files[0]))
	if err != nil {
		l.t.Fatal(err)
	}
	return b
}

func (l *fakeLaunchd) wantCalls(want ...string) {
	l.t.Helper()
	if !slices.Equal(l.calls, want) {
		l.t.Errorf("launchctl calls = %q, want %q", l.calls, want)
	}
}

// parsePlist reads a plist into maps, slices, strings, ints and bools.
func parsePlist(t *testing.T, b []byte) map[string]any {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(string(b)))
	// next returns the next element's start, or nil at its parent's end.
	next := func() *xml.StartElement {
		for {
			tok, err := d.Token()
			if err != nil {
				t.Fatalf("the plist does not parse: %v\n%s", err, b)
			}
			switch tok := tok.(type) {
			case xml.StartElement:
				return &tok
			case xml.EndElement:
				return nil
			}
		}
	}
	text := func(start *xml.StartElement) string {
		var s string
		if err := d.DecodeElement(&s, start); err != nil {
			t.Fatal(err)
		}
		return s
	}
	var value func(start *xml.StartElement) any
	value = func(start *xml.StartElement) any {
		switch start.Name.Local {
		case "dict":
			m := map[string]any{}
			for key := next(); key != nil; key = next() {
				if key.Name.Local != "key" {
					t.Fatalf("a dict holds <%s> where a key belongs", key.Name.Local)
				}
				name := text(key)
				m[name] = value(next())
			}
			return m
		case "array":
			list := []any{}
			for e := next(); e != nil; e = next() {
				list = append(list, value(e))
			}
			return list
		case "true", "false":
			text(start)
			return start.Name.Local == "true"
		case "integer":
			n, err := strconv.Atoi(text(start))
			if err != nil {
				t.Fatal(err)
			}
			return n
		default:
			return text(start)
		}
	}
	root := next()
	if root == nil || root.Name.Local != "plist" {
		t.Fatalf("the root element is %+v, want plist", root)
	}
	m, ok := value(next()).(map[string]any)
	if !ok || next() != nil {
		t.Fatalf("the plist is not one dict:\n%s", b)
	}
	if _, err := d.Token(); err != io.EOF && err != nil {
		t.Fatalf("after the plist: %v", err)
	}
	return m
}

func TestPlistReadsBack(t *testing.T) {
	l := newFakeLaunchd(t)
	repo := `/Users/me/R&D <old> "it's" ünï` + "\ttab"
	l.install(testBinary, repo)

	want := map[string]any{
		"Label":            label(repo),
		"ProgramArguments": []any{testBinary, "notify", "watch", repo},
		"EnvironmentVariables": map[string]any{
			"PATH":          "/opt/homebrew/bin:/usr/bin:/bin",
			"SSH_AUTH_SOCK": "/Users/me/.ssh/agent/s.1",
		},
		"StartInterval": 120,
		"RunAtLoad":     true,
	}
	if got := parsePlist(t, l.raw()); !reflect.DeepEqual(got, want) {
		t.Errorf("plist = %#v\nwant %#v", got, want)
	}
	if mode := modeOf(t, filepath.Join(l.dir, l.files()[0])); mode != 0o644 {
		t.Errorf("the plist's mode is %04o, want 0644", mode)
	}
}

// macOS's own parser has to agree with the one above.
func TestPlistPassesPlutil(t *testing.T) {
	plutil, err := exec.LookPath("plutil")
	if err != nil {
		t.Skip("plutil is not installed")
	}
	l := newFakeLaunchd(t)
	repo := `/Users/me/R&D <old> "it's"`
	l.install(testBinary, repo)
	out, err := exec.Command(plutil, "-extract", "ProgramArguments.3", "raw", "-o", "-",
		filepath.Join(l.dir, l.files()[0])).CombinedOutput()
	if err != nil || strings.TrimSuffix(string(out), "\n") != repo {
		t.Errorf("plutil read the repo as %q, %v; want %q", out, err, repo)
	}
}

func TestPlistRefusesWhatItCannotCarry(t *testing.T) {
	cases := []struct{ name, binary, repo string }{
		{"relative repo", testBinary, "repo"},
		{"relative binary", "dross", "/repo"},
		{"control character", testBinary, "/re\x01po"},
		{"invalid UTF-8", testBinary, "/re\xffpo"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newFakeLaunchd(t)
			if err := Install(c.binary, c.repo); err == nil {
				t.Error("Install accepted it")
			}
			if files := l.files(); len(files) != 0 {
				t.Errorf("it left %q", files)
			}
			l.wantCalls()
		})
	}
}

func TestPlistCarriesNothingElse(t *testing.T) {
	l := newFakeLaunchd(t)
	t.Setenv("DROSS_TEST_TOKEN", canary)
	t.Setenv("HOME", t.TempDir())
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Desktop: true, Ntfy: Ntfy{Server: "https://CANARY-server.example", Topic: "CANARY-topic", Token: canary}}
	if err := Save(Path(home), c); err != nil {
		t.Fatal(err)
	}
	l.install(testBinary, "/repo")
	if strings.Contains(string(l.raw()), "CANARY") {
		t.Errorf("the plist holds a channel value or another variable:\n%s", l.raw())
	}
}

func TestPlistLeavesOutASocketThatWillNotLast(t *testing.T) {
	cases := []struct {
		sock string
		kept bool
	}{
		{"/private/tmp/com.apple.launchd.AbC123/Listeners", false},
		{"/var/run/com.apple.launchd.AbC123/Listeners", false},
		{"relative/agent.sock", false},
		{"", false},
		{"/Users/me/Library/Group Containers/x/agent.sock", true},
	}
	for _, c := range cases {
		l := newFakeLaunchd(t)
		t.Setenv("SSH_AUTH_SOCK", c.sock)
		l.install(testBinary, "/repo")
		env := parsePlist(t, l.raw())["EnvironmentVariables"].(map[string]any)
		if _, kept := env["SSH_AUTH_SOCK"]; kept != c.kept {
			t.Errorf("SSH_AUTH_SOCK=%q: in the plist = %v, want %v", c.sock, kept, c.kept)
		}
	}
}

func TestRemoveDeletesThePlistFirst(t *testing.T) {
	l := newFakeLaunchd(t)
	l.install(testBinary, "/repo")
	reached, release, done := make(chan []string, 1), make(chan struct{}), make(chan struct{})
	l.bootout = func(string) error {
		reached <- l.files()
		<-release // the caller has been killed
		return nil
	}
	go func() {
		defer close(done)
		_ = Remove("/repo")
	}()
	t.Cleanup(func() { close(release); <-done })
	select {
	case files := <-reached:
		if len(files) != 0 {
			t.Errorf("bootout was called with %q still there", files)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("bootout was never called")
	}
}

func TestInstallTwiceLeavesTheJobAlone(t *testing.T) {
	l := newFakeLaunchd(t)
	l.install(testBinary, "/repo")
	l.install(testBinary, "/repo/")
	l.wantCalls("bootstrap")
}

func TestInstallReplacesAChangedJob(t *testing.T) {
	l := newFakeLaunchd(t)
	l.install(testBinary, "/repo")
	l.install("/opt/dross", "/repo")
	l.wantCalls("bootstrap", "bootout", "bootstrap")
	if args := parsePlist(t, l.raw())["ProgramArguments"].([]any); args[0] != "/opt/dross" {
		t.Errorf("the job runs %v, want the new binary", args[0])
	}
}

// The plist alone does not make a job: an earlier bootstrap may have failed.
func TestInstallLoadsAJobThatIsOnlyOnDisk(t *testing.T) {
	l := newFakeLaunchd(t)
	l.install(testBinary, "/repo")
	clear(l.loaded)
	l.install(testBinary, "/repo")
	l.wantCalls("bootstrap", "bootstrap")
	if !l.has("/repo") {
		t.Error("the job is not loaded")
	}
}

func TestRemove(t *testing.T) {
	stuck := func(string) error { return exitWith(5) }
	cases := []struct {
		name    string
		prepare func(l *fakeLaunchd)
		wantErr string
	}{
		{"none installed", func(*fakeLaunchd) {}, ""},
		{"installed", func(l *fakeLaunchd) { l.install(testBinary, "/repo") }, ""},
		{"plist already gone", func(l *fakeLaunchd) {
			l.install(testBinary, "/repo")
			if err := os.RemoveAll(l.dir); err != nil {
				l.t.Fatal(err)
			}
		}, ""},
		{"still unloading", func(l *fakeLaunchd) {
			l.install(testBinary, "/repo")
			l.bootout = func(string) error { return exitWith(36) }
		}, ""},
		{"gone in between", func(l *fakeLaunchd) {
			l.install(testBinary, "/repo")
			l.bootout = func(target string) error { delete(l.loaded, target); return exitWith(3) }
		}, ""},
		{"refused", func(l *fakeLaunchd) { l.install(testBinary, "/repo"); l.bootout = stuck }, "launchctl bootout: exit status 5"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newFakeLaunchd(t)
			c.prepare(l)
			err := Remove("/repo")
			if c.wantErr == "" && err != nil || c.wantErr != "" && (err == nil || err.Error() != c.wantErr) {
				t.Errorf("Remove = %v, want %q", err, c.wantErr)
			}
			if files := l.files(); len(files) != 0 {
				t.Errorf("it left %q", files)
			}
			if l.bootout == nil && l.has("/repo") {
				t.Error("the job is still loaded")
			}
		})
	}
}

// printFailures are the ways print fails without saying that there is no job.
var printFailures = map[string]error{
	"another exit code": exitWith(1),
	"cannot be run":     exec.ErrNotFound,
}

func TestRemoveWhenLaunchctlDoesNotSay(t *testing.T) {
	for name, fail := range printFailures {
		t.Run(name, func(t *testing.T) {
			l := newFakeLaunchd(t)
			l.install(testBinary, "/repo")
			l.print = fail
			err := Remove("/repo")
			if !errors.Is(err, fail) || !strings.HasPrefix(err.Error(), "launchctl print: ") {
				t.Errorf("Remove = %v, want launchctl print's failure", err)
			}
			if files := l.files(); len(files) != 0 {
				t.Errorf("it left %q", files)
			}
		})
	}
	t.Run("only after bootout failed", func(t *testing.T) {
		l := newFakeLaunchd(t)
		l.install(testBinary, "/repo")
		l.bootout = func(string) error { l.print = exitWith(1); return exitWith(5) }
		if err := Remove("/repo"); err == nil || err.Error() != "launchctl bootout: exit status 5" {
			t.Errorf("Remove = %v, want bootout's failure", err)
		}
	})
}

func TestRemoveOfNoJobCallsNoBootout(t *testing.T) {
	l := newFakeLaunchd(t)
	if err := Remove("/repo"); err != nil {
		t.Errorf("Remove = %v", err)
	}
	l.wantCalls()
}

func TestInstallWhenLaunchctlDoesNotSay(t *testing.T) {
	for name, fail := range printFailures {
		for _, before := range []string{"", testBinary, "/opt/dross"} {
			t.Run(name+", installed before: "+before, func(t *testing.T) {
				l := newFakeLaunchd(t)
				if before != "" {
					l.install(before, "/repo")
				}
				l.print = fail
				l.install(testBinary, "/repo")
				if args := parsePlist(t, l.raw())["ProgramArguments"].([]any); !l.has("/repo") || args[0] != testBinary {
					t.Errorf("loaded: %t, running %v; want the new job", l.has("/repo"), args[0])
				}
			})
		}
		t.Run(name+", and bootstrap fails", func(t *testing.T) {
			l := newFakeLaunchd(t)
			l.print, l.refuse = fail, bootstrapTries
			if err := Install(testBinary, "/repo"); err == nil || err.Error() != "launchctl bootstrap: exit status 5" {
				t.Errorf("Install = %v, want bootstrap's failure", err)
			}
		})
	}
}

func TestInstallWaitsForTheOldJobToUnload(t *testing.T) {
	l := newFakeLaunchd(t)
	l.refuse = 3
	l.install(testBinary, "/repo")
	l.wantCalls("bootstrap", "bootstrap", "bootstrap", "bootstrap")
	if !l.has("/repo") {
		t.Error("the job is not loaded")
	}
}

// This one goes through the real seam, with a launchctl that talks.
func TestInstallFailureNamesTheExitCodeOnly(t *testing.T) {
	seam := launchctl
	newFakeLaunchd(t)
	launchctl = seam
	bin := t.TempDir()
	script := "#!/bin/sh\necho CANARY\necho CANARY >&2\nexit 5\n"
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	err := Install(testBinary, "/repo")
	if err == nil || err.Error() != "launchctl bootstrap: exit status 5" {
		t.Errorf("Install = %v, want launchctl's verb and exit code and nothing else", err)
	}
}

func TestTwoReposTwoJobs(t *testing.T) {
	l := newFakeLaunchd(t)
	l.install(testBinary, "/a/repo")
	l.install(testBinary, "/b/repo")
	if files := l.files(); len(files) != 2 || len(l.loaded) != 2 {
		t.Fatalf("plists %q, loaded %v; want two of each", files, l.loaded)
	}
	if err := Remove("/a/repo"); err != nil {
		t.Fatal(err)
	}
	if args := parsePlist(t, l.raw())["ProgramArguments"].([]any); args[3] != "/b/repo" {
		t.Errorf("the job left is for %v, want /b/repo", args[3])
	}
	if l.has("/a/repo") || !l.has("/b/repo") {
		t.Errorf("loaded = %v, want only /b/repo's", l.loaded)
	}
}

func TestLaunchdIsMacOSOnly(t *testing.T) {
	l := newFakeLaunchd(t)
	launchctl = func(args ...string) error {
		t.Errorf("launchctl %q was called", args)
		return nil
	}
	path, err := plistPath("/repo")
	if err != nil {
		t.Fatal(err)
	}
	if err := writePlist(path, []byte("not ours")); err != nil {
		t.Fatal(err)
	}
	goos = "linux"
	if err := Install(testBinary, "/repo"); err != nil {
		t.Errorf("Install = %v", err)
	}
	if err := Remove("/repo"); err != nil {
		t.Errorf("Remove = %v", err)
	}
	if string(l.raw()) != "not ours" {
		t.Error("the LaunchAgents directory was touched")
	}
}
