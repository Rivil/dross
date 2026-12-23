package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// canary stands in for a token wherever a test looks for a leak.
const canary = "CANARY-value"

func pushConfig() Config {
	return Config{Desktop: true, Ntfy: Ntfy{Server: "https://ntfy.sh", Topic: "my-runs_1", Token: canary}}
}

// writeRaw puts body at a fresh config path with exactly mode.
func writeRaw(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), File)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func stubWriteTemp(t *testing.T, fn func(*os.File, []byte) error) {
	t.Helper()
	old := writeTemp
	writeTemp = fn
	t.Cleanup(func() { writeTemp = old })
}

func TestSaveRoundTrip(t *testing.T) {
	path := Path(t.TempDir())
	if want := filepath.Join(".claude", "dross", "notify.toml"); !strings.HasSuffix(path, want) {
		t.Fatalf("Path = %s, want it to end in %s", path, want)
	}
	for _, want := range []Config{pushConfig(), {Desktop: true}, {}} {
		if err := Save(path, want); err != nil {
			t.Fatal(err)
		}
		got, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Error("the loaded config is not the saved one")
		}
	}
}

func TestSaveIsPrivate(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })

	path := Path(t.TempDir())
	if err := Save(path, pushConfig()); err != nil {
		t.Fatal(err)
	}
	if m := modeOf(t, path); m != 0o600 {
		t.Errorf("new file: mode %04o, want 0600", m)
	}

	path = writeRaw(t, "desktop = true\n", 0o644)
	if err := Save(path, pushConfig()); err != nil {
		t.Fatal(err)
	}
	if m := modeOf(t, path); m != 0o600 {
		t.Errorf("replacing a 0644 file: mode %04o, want 0600", m)
	}
}

func TestSaveTempIsPrivateBeforeTheFirstByte(t *testing.T) {
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })

	path := filepath.Join(t.TempDir(), File)
	real := writeTemp
	called := false
	stubWriteTemp(t, func(f *os.File, b []byte) error {
		called = true
		if f.Name() == path {
			t.Error("the config is written in place, not through a temp file")
		}
		info, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 || info.Size() != 0 {
			t.Errorf("before the write: mode %04o, %d bytes; want 0600 and empty", info.Mode().Perm(), info.Size())
		}
		return real(f, b)
	})
	if err := Save(path, pushConfig()); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("Save did not go through writeTemp, so nothing was checked")
	}
}

func TestFailedSaveKeepsThePreviousFile(t *testing.T) {
	const before = "# mine\ndesktop = true\n"
	path := writeRaw(t, before, 0o600)
	stubWriteTemp(t, func(f *os.File, b []byte) error {
		if _, err := f.Write(b[:len(b)/2]); err != nil {
			t.Fatal(err)
		}
		return errors.New("disk full")
	})
	err := Save(path, pushConfig())
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v, want the write failure", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != before {
		t.Error("the previous file changed")
	}
	left, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 {
		t.Errorf("%d files left, want only the config: a half-written temp file holds part of a token", len(left))
	}
}

// TestFailedSaveNamesATempFileItCannotRemove puts a non-empty directory where
// the temp file was, which os.Remove refuses for every user, root included.
func TestFailedSaveNamesATempFileItCannotRemove(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	var left string
	stubWriteTemp(t, func(f *os.File, _ []byte) error {
		left = f.Name()
		if err := os.Remove(left); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(left, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		return errors.New("disk full")
	})
	err := Save(path, pushConfig())
	if err == nil {
		t.Fatal("a failed save returned no error")
	}
	for _, want := range []string{"disk full", left, "delete it"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), canary) {
		t.Error("the error quotes the token")
	}
}

func TestSaveRefusesAnInvalidConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	c := pushConfig()
	c.Ntfy.Topic = "no spaces"
	if err := Save(path, c); err == nil {
		t.Error("saved a config that Validate refuses")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat: %v, want no file", err)
	}
}

func TestLoadRefusesAReachableToken(t *testing.T) {
	const push = "[ntfy]\nserver = \"https://ntfy.sh\"\ntopic = \"runs\"\n"
	const token = "token = \"" + canary + "\"\n"
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604} {
		path := writeRaw(t, push+token, mode)
		_, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), "chmod 600 '"+path+"'") {
			t.Errorf("mode %04o: err = %v, want a refusal naming the chmod", mode, err)
		}
	}
	if _, err := Load(writeRaw(t, push+token, 0o600)); err != nil {
		t.Errorf("0600 with a token: %v", err)
	}
	if _, err := Load(writeRaw(t, push, 0o644)); err != nil {
		t.Errorf("0644 without a token: %v", err)
	}
}

func TestLoadMissingIsNoChannel(t *testing.T) {
	c, err := Load(Path(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Configured() || c.PushConfigured() {
		t.Error("a missing file reads as a channel")
	}
}

func TestLoadBrokenIsAnError(t *testing.T) {
	cases := map[string]string{
		"not TOML":       "desktop = \n",
		"wrong type":     "desktop = \"yes\"\n",
		"misspelt table": "[nfty]\ntopic = \"runs\"\n",
		"invalid value":  "[ntfy]\nserver = \"ntfy.sh\"\ntopic = \"runs\"\n",
	}
	for name, body := range cases {
		path := writeRaw(t, body, 0o600)
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err = %v, want an error naming %s", name, err, path)
		}
	}
	// A path that exists and cannot be read as a file is not "missing".
	dir := t.TempDir()
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("a directory: err = %v, want an error naming it", err)
	}
}

func TestValidate(t *testing.T) {
	const ok = "https://ntfy.sh"
	cases := []struct {
		name string
		ntfy Ntfy
		want string // in the error; "" is accepted
	}{
		{"hosted", Ntfy{Server: ok, Topic: "runs"}, ""},
		{"hosted with token", Ntfy{Server: ok, Topic: "runs", Token: "tk_abc123"}, ""},
		{"self-hosted, port and path", Ntfy{Server: "https://box.lan:8443/ntfy", Topic: "runs", Token: "tk_abc123"}, ""},
		{"http without token", Ntfy{Server: "http://192.168.1.5", Topic: "runs"}, ""},
		{"topic of 64", Ntfy{Server: ok, Topic: strings.Repeat("a", 64)}, ""},

		{"no server", Ntfy{Topic: "runs"}, "ntfy server"},
		{"no scheme", Ntfy{Server: "ntfy.sh", Topic: "runs"}, "ntfy server"},
		{"scheme-relative", Ntfy{Server: "//ntfy.sh", Topic: "runs"}, "ntfy server"},
		{"no host", Ntfy{Server: "https://", Topic: "runs"}, "ntfy server"},
		{"port only", Ntfy{Server: "https://:443", Topic: "runs"}, "ntfy server"},
		{"other scheme", Ntfy{Server: "ftp://ntfy.sh", Topic: "runs"}, "ntfy server"},
		{"userinfo", Ntfy{Server: "https://me:pw@ntfy.sh", Topic: "runs"}, "ntfy server"},
		{"empty userinfo", Ntfy{Server: "https://@ntfy.sh", Topic: "runs"}, "ntfy server"},
		{"query", Ntfy{Server: ok + "/?auth=x", Topic: "runs"}, "ntfy server"},
		{"empty query", Ntfy{Server: ok + "?", Topic: "runs"}, "ntfy server"},
		{"fragment", Ntfy{Server: ok + "/#x", Topic: "runs"}, "ntfy server"},
		{"quote in server", Ntfy{Server: ok + `/a"b`, Topic: "runs"}, "ntfy server"},
		{"newline in server", Ntfy{Server: ok + "/a\nb", Topic: "runs"}, "ntfy server"},

		{"no topic", Ntfy{Server: ok}, "ntfy topic"},
		{"token alone", Ntfy{Server: ok, Token: "tk_abc123"}, "ntfy topic"},
		{"topic of 65", Ntfy{Server: ok, Topic: strings.Repeat("a", 65)}, "ntfy topic"},
		{"slash in topic", Ntfy{Server: ok, Topic: "a/b"}, "ntfy topic"},
		{"dot in topic", Ntfy{Server: ok, Topic: "a.b"}, "ntfy topic"},
		{"non-ASCII topic", Ntfy{Server: ok, Topic: "é"}, "ntfy topic"},
		{"topic with a newline", Ntfy{Server: ok, Topic: "runs\n"}, "ntfy topic"},

		{"token over http", Ntfy{Server: "http://ntfy.sh", Topic: "runs", Token: "tk_abc123"}, "https"},
		{"double quote in token", Ntfy{Server: ok, Topic: "runs", Token: `a"b`}, "ntfy token"},
		{"single quote in token", Ntfy{Server: ok, Topic: "runs", Token: "a'b"}, "ntfy token"},
		{"backslash in token", Ntfy{Server: ok, Topic: "runs", Token: `a\b`}, "ntfy token"},
		{"space in token", Ntfy{Server: ok, Topic: "runs", Token: "a b"}, "ntfy token"},
		{"tab in token", Ntfy{Server: ok, Topic: "runs", Token: "a\tb"}, "ntfy token"},
		{"trailing newline in token", Ntfy{Server: ok, Topic: "runs", Token: "ab\n"}, "ntfy token"},
		{"carriage return in token", Ntfy{Server: ok, Topic: "runs", Token: "a\rb"}, "ntfy token"},
		{"NUL in token", Ntfy{Server: ok, Topic: "runs", Token: "a\x00b"}, "ntfy token"},
		{"DEL in token", Ntfy{Server: ok, Topic: "runs", Token: "a\x7fb"}, "ntfy token"},
		{"non-breaking space in token", Ntfy{Server: ok, Topic: "runs", Token: "a\u00a0b"}, "ntfy token"},
	}
	for _, c := range cases {
		err := Config{Ntfy: c.ntfy}.Validate()
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: err = %v, want one about %q", c.name, err, c.want)
		}
	}
	if err := (Config{Desktop: true}).Validate(); err != nil {
		t.Errorf("desktop only: %v", err)
	}
}

// TestTokenIsInNoError puts the canary where each error could quote it.
func TestTokenIsInNoError(t *testing.T) {
	const ok = "https://ntfy.sh"
	for name, n := range map[string]Ntfy{
		"bad token":          {Server: ok, Topic: "runs", Token: canary + "\n"},
		"token over http":    {Server: "http://ntfy.sh", Topic: "runs", Token: canary},
		"bad topic":          {Server: ok, Topic: "a b", Token: canary},
		"pasted as topic":    {Server: ok, Topic: canary + "!"},
		"password in server": {Server: "https://me:" + canary + "@ntfy.sh", Topic: "runs"},
		"token in query":     {Server: ok + "/?auth=" + canary, Topic: "runs"},
		"unparseable server": {Server: "https://" + canary + ":port", Topic: "runs"},
	} {
		err := Config{Ntfy: n}.Validate()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), canary) {
			t.Errorf("%s: the error quotes the value", name)
		}
	}
	const push = "[ntfy]\nserver = \"https://ntfy.sh\"\ntopic = \"runs\"\n"
	for name, f := range map[string]struct {
		body string
		mode os.FileMode
	}{
		"unquoted":      {push + "token = " + canary + "\n", 0o600},
		"unterminated":  {push + "token = \"" + canary + "\n", 0o600},
		"bare line":     {push + canary + "\n", 0o600},
		"used as key":   {push + canary + " = 1\n", 0o600},
		"wrong type":    {push + "token = [\"" + canary + "\"]\n", 0o600},
		"wide mode":     {push + "token = \"" + canary + "\"\n", 0o644},
		"invalid token": {push + "token = \"" + canary + " x\"\n", 0o600},
	} {
		_, err := Load(writeRaw(t, f.body, f.mode))
		if err == nil {
			t.Errorf("%s: loaded", name)
			continue
		}
		if strings.Contains(err.Error(), canary) {
			t.Errorf("%s: the error quotes the token", name)
		}
	}
}

func TestTokenIsInNoRendering(t *testing.T) {
	c := pushConfig()
	js, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{"JSON": string(js)}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		out[verb] = fmt.Sprintf(verb, c)
		out["pointer "+verb] = fmt.Sprintf(verb, &c)
		out["token "+verb] = fmt.Sprintf(verb, c.Ntfy.Token)
	}
	hex := fmt.Sprintf("%x", canary)
	for how, s := range out {
		if strings.Contains(s, canary) || strings.Contains(s, hex) {
			t.Errorf("%s shows the token", how)
		}
		if !strings.Contains(s, redactedToken) {
			t.Errorf("%s does not show that a token is set", how)
		}
	}

	c.Ntfy.Token = ""
	if s := fmt.Sprintf("%+v", c); strings.Contains(s, redactedToken) {
		t.Errorf("no token set, and %%+v reads %s", s)
	}
}
