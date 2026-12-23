// Package notify tells the user that a detached run has ended. Where a
// notification goes is this machine's setting, never a repo's: the channels
// live in ~/.claude/dross/notify.toml, out of reach of a cloned repo, and
// RefuseRepoChannels turns away a repo that names one (locked notify_config).
package notify

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/BurntSushi/toml"
)

// File is the channel config's name under ~/.claude/dross.
const File = "notify.toml"

// Config is the channels this machine sends to. The zero value is no channel.
type Config struct {
	Desktop bool `toml:"desktop" json:"desktop"`
	Ntfy    Ntfy `toml:"ntfy,omitempty" json:"ntfy,omitzero"`
}

// Ntfy is the push channel: one topic on ntfy.sh or a self-hosted server.
type Ntfy struct {
	Server string `toml:"server" json:"server"`
	Topic  string `toml:"topic" json:"topic"`
	Token  Token  `toml:"token,omitempty" json:"token,omitempty"`
}

// Token is an ntfy access token. fmt and encoding/json render it redacted, so
// a config that ends up in a message or in --json output does not carry it;
// string(t) is the way to the value. fmt cannot call Format through an
// unexported struct field, so never keep a Config in one that gets printed.
type Token string

// redactedToken stands in for a token that is set.
const redactedToken = "[redacted]"

func (t Token) redacted() string {
	if t == "" {
		return ""
	}
	return redactedToken
}

// Format redacts the token under every verb. The write's error is dropped
// because fmt.Formatter has no way to return one.
func (t Token) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, t.redacted()) }

// MarshalJSON redacts the token. The TOML encoder does not use it, so Save
// still writes the value.
func (t Token) MarshalJSON() ([]byte, error) { return []byte(`"` + t.redacted() + `"`), nil }

// PushConfigured reports whether there is a push channel.
func (c Config) PushConfigured() bool { return c.Ntfy != Ntfy{} }

// Configured reports whether there is any channel at all.
func (c Config) Configured() bool { return c.Desktop || c.PushConfigured() }

// topicShape is what ntfy accepts as a topic name.
var topicShape = regexp.MustCompile(`\A[A-Za-z0-9_-]{1,64}\z`)

// Validate refuses a push channel that could not work, or that could not be
// handed over safely: server and token end up in a curl config file on the
// host, where a quote or a line break would add an option of its own. Its
// errors never quote a value, because a token can be pasted into any field.
func (c Config) Validate() error {
	if !c.PushConfigured() {
		return nil
	}
	server, err := url.Parse(c.Ntfy.Server)
	switch {
	case err != nil || !plainASCII(c.Ntfy.Server) || server.Hostname() == "" ||
		(server.Scheme != "https" && server.Scheme != "http"):
		return errors.New("ntfy server: want an absolute http or https URL, such as https://ntfy.sh")
	case server.User != nil:
		return errors.New("ntfy server: the URL holds a user name or password; use an access token instead")
	case strings.ContainsAny(c.Ntfy.Server, "?#"):
		return errors.New("ntfy server: the URL must not have a query or a fragment")
	case !topicShape.MatchString(c.Ntfy.Topic):
		return errors.New("ntfy topic: want 1 to 64 letters, digits, - or _")
	case !plainASCII(string(c.Ntfy.Token)):
		return errors.New("ntfy token: it holds a quote, a backslash, whitespace or another character no token has")
	case c.Ntfy.Token != "" && server.Scheme != "https":
		return errors.New("ntfy token: it would be sent unencrypted; use an https server, or no token")
	}
	return nil
}

// plainASCII reports whether s is printable ASCII with no space, quote or
// backslash.
func plainASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		return r <= ' ' || r > '~' || r == '"' || r == '\'' || r == '\\'
	})
}

// Path is the channel config under home.
func Path(home string) string {
	return filepath.Join(home, ".claude", "dross", File)
}

// Load reads and validates the channel config. A missing file is no channel;
// every other failure is an error, so a broken file never reads as "off".
func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("read the notification channels: %w", err)
	}
	defer f.Close() // only read from, so a failed close loses nothing
	info, err := f.Stat()
	if err != nil {
		return Config{}, fmt.Errorf("read the notification channels: %w", err)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return Config{}, fmt.Errorf("read the notification channels: %w", err)
	}
	var c Config
	md, err := toml.Decode(string(b), &c)
	if err != nil {
		return Config{}, decodeError(path, err)
	}
	if len(md.Undecoded()) > 0 {
		return Config{}, fmt.Errorf("%s has a key dross does not know; it takes desktop, ntfy.server, ntfy.topic and ntfy.token", path)
	}
	// Windows has no such mode bits: Go reports every writable file as 0666.
	if c.Ntfy.Token != "" && runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return Config{}, fmt.Errorf("%s holds a token and other users of this machine can reach it (mode %04o); run: chmod 600 '%s'",
			path, info.Mode().Perm(), path)
	}
	if err := c.Validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// decodeError words a TOML failure without the decoder's own message, which
// quotes the text it stopped at, and that can be a token.
func decodeError(path string, err error) error {
	var pe toml.ParseError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s is not valid: TOML error on line %d", path, pe.Position.Line)
	}
	return fmt.Errorf("%s is not valid: a value has the wrong type", path)
}

// writeTemp puts the config's bytes in the temp file. A var so a test can look
// at the file before the first byte, and fail half-way.
var writeTemp = func(f *os.File, b []byte) error {
	_, err := f.Write(b)
	return err
}

// Save validates c and writes it through a temp file renamed into place, so a
// failed save leaves the old file whole. The temp file is 0600 from its
// creation, and the rename carries that mode over a file that had a wider one.
// A temp file that a failed save could not remove is named in the error, since
// it can hold the token.
func Save(path string, c Config) (err error) {
	if err := c.Validate(); err != nil {
		return err
	}
	var b strings.Builder
	if err := toml.NewEncoder(&b).Encode(c); err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+File+".*.tmp")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer func() {
		if err == nil {
			return // renamed into place: there is no temp file any more
		}
		if rmErr := os.Remove(tmp.Name()); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			err = fmt.Errorf("%w; a temp file that may hold the token is left, delete it: %w", err, rmErr)
		}
	}()
	if err := writeTemp(tmp, []byte(b.String())); err != nil {
		_ = tmp.Close() // the write error is the one to report; the file is removed
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close() // the sync error is the one to report; the file is removed
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
