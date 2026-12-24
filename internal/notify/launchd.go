package notify

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Rivil/dross/internal/argfence"
)

// The laptop's watcher: one LaunchAgent per repo with runs in flight, which
// runs `dross notify watch <repo>` every checkInterval seconds until that
// command finds nothing left to watch and calls Remove (locked laptop_watcher).
//
// Install and Remove do not lock. Call both inside gatestate.WithNotify, or a
// watcher that is removing the job can undo a dispatch that is installing it.

// checkInterval is the seconds between two checks. One that comes due while the
// laptop sleeps is missed, so the next may come this long after it wakes.
const checkInterval = 120

// labelPrefix starts every watcher's launchd label; a hash of the repo path
// ends it.
const labelPrefix = "com.github.rivil.dross.notify."

// bootstrapTries and bootstrapPause bound the wait for an old job to finish
// unloading, during which launchd refuses the new one: 10 seconds.
const bootstrapTries = 21

var bootstrapPause = 500 * time.Millisecond

// goos is a var so a test can be on another system.
var goos = runtime.GOOS

// launchAgentsDir is where launchd looks for a user's jobs at login.
// Overridable from tests.
var launchAgentsDir = func() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents"), nil
}

// launchctl is overridable from tests. Its output is dropped: what a caller
// needs is the exit code.
var launchctl = func(args ...string) error {
	//dross:exec-exempt launchctl loads and unloads dross's own watcher job; the verb is a literal, the operands are a label dross derives and the plist it wrote, and that plist runs the dross binary, never a repo-authored line
	return exec.Command("launchctl", args...).Run()
}

// Install makes launchd run binary's `notify watch` on repo, now and every two
// minutes, across restarts of the laptop. Both paths must be absolute. The job
// carries this process's PATH and SSH_AUTH_SOCK, which ssh needs and launchd
// does not know.
//
// A job that is already loaded and would not change is left alone, because
// replacing it kills a check in progress. When launchd refuses the job the
// plist stays: the next login loads it, and the next Install tries again.
//
// Only macOS has launchd; elsewhere this does nothing.
func Install(binary, repo string) error {
	if goos != "darwin" {
		return nil
	}
	want, err := plist(binary, repo)
	if err != nil {
		return err
	}
	path, err := plistPath(repo)
	if err != nil {
		return err
	}
	have, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the watcher's launchd job: %w", err)
	}
	same := err == nil && bytes.Equal(have, want)
	known, err := loaded(repo)
	if known && same {
		return nil
	}
	if known || err != nil { // not being able to tell, it may be there
		// Before the new plist is written, so that being killed in between leaves
		// a file that differs, and the next Install starts over. The error is
		// dropped: if the old job did not go, bootstrap fails and says so.
		_ = runLaunchctl("bootout", serviceTarget(repo))
	}
	if !same {
		if err := writePlist(path, want); err != nil {
			return fmt.Errorf("write the watcher's launchd job: %w", err)
		}
	}
	for try := 1; ; try++ {
		err := runLaunchctl("bootstrap", domain(), path)
		if err == nil || try == bootstrapTries {
			return err
		}
		time.Sleep(bootstrapPause)
	}
}

// Remove deletes repo's job and unloads it. One that is not installed is not an
// error.
//
// The watcher calls this on itself, and unloading ends the job's processes, so
// it may not return. That is why the plist goes first: left behind, it would
// bring the job back at the next login.
func Remove(repo string) error {
	if goos != "darwin" {
		return nil
	}
	path, err := plistPath(repo)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the watcher's launchd job: %w", err)
	}
	if known, err := loaded(repo); !known {
		return err
	}
	err = runLaunchctl("bootout", serviceTarget(repo))
	if err == nil || exitedWith(err, exitUnloading) {
		return nil
	}
	// It also fails when the job went between the two calls.
	if known, lookErr := loaded(repo); !known && lookErr == nil {
		return nil
	}
	return err
}

const (
	// exitUnloading is EINPROGRESS, which is how launchctl says that the job has
	// been told to stop and has not stopped yet.
	exitUnloading = 36
	// exitNoJob is how launchctl print says that there is no such job.
	exitNoJob = 113
)

// exitedWith reports whether err is launchctl having exited with code.
func exitedWith(err error, code int) bool {
	var exit interface{ ExitCode() int }
	return errors.As(err, &exit) && exit.ExitCode() == code
}

// loaded reports whether launchd knows repo's job. An error means that launchctl
// did not say, which is not a no.
func loaded(repo string) (bool, error) {
	err := runLaunchctl("print", serviceTarget(repo))
	if exitedWith(err, exitNoJob) {
		return false, nil
	}
	return err == nil, err
}

// runLaunchctl runs one launchctl verb. Its error names the verb and the exit
// code.
func runLaunchctl(verb string, operands ...string) error {
	fenced, err := argfence.Fence("launchctl", verb+" operand", operands...)
	if err != nil {
		return err
	}
	if err := launchctl(append([]string{verb}, fenced...)...); err != nil {
		return fmt.Errorf("launchctl %s: %w", verb, err)
	}
	return nil
}

// domain is the launchd domain of the user's desktop session, the one that can
// show a notification.
func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

func serviceTarget(repo string) string { return domain() + "/" + label(repo) }

// label names repo's job. A label takes no arbitrary path, hence the hash.
func label(repo string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(repo)))
	return labelPrefix + hex.EncodeToString(sum[:8])
}

func plistPath(repo string) (string, error) {
	dir, err := launchAgentsDir()
	if err != nil {
		return "", fmt.Errorf("find the LaunchAgents directory: %w", err)
	}
	return filepath.Join(dir, label(repo)+".plist"), nil
}

// plist is the job's definition. The repo is an argument and not the job's
// WorkingDirectory: launchd would not start the job once that directory is
// gone, and then nothing would remove it.
func plist(binary, repo string) ([]byte, error) {
	for _, p := range []string{binary, repo} {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("the watcher's launchd job needs absolute paths, not %q", p)
		}
	}
	var b strings.Builder
	var bad error
	str := func(s string) string {
		esc, err := xmlText(s)
		if err != nil && bad == nil {
			bad = err
		}
		return "<string>" + esc + "</string>\n"
	}
	b.WriteString(xml.Header)
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	b.WriteString("<key>Label</key>\n" + str(label(repo)))
	b.WriteString("<key>ProgramArguments</key>\n<array>\n")
	for _, arg := range []string{binary, "notify", "watch", filepath.Clean(repo)} {
		b.WriteString(str(arg))
	}
	b.WriteString("</array>\n<key>EnvironmentVariables</key>\n<dict>\n")
	if path := os.Getenv("PATH"); path != "" {
		b.WriteString("<key>PATH</key>\n" + str(path))
	}
	if sock := os.Getenv("SSH_AUTH_SOCK"); filepath.IsAbs(sock) && !launchdSocket(sock) {
		b.WriteString("<key>SSH_AUTH_SOCK</key>\n" + str(sock))
	}
	b.WriteString("</dict>\n<key>StartInterval</key>\n<integer>" + strconv.Itoa(checkInterval) + "</integer>\n")
	b.WriteString("<key>RunAtLoad</key>\n<true/>\n</dict>\n</plist>\n")
	if bad != nil {
		return nil, bad
	}
	return []byte(b.String()), nil
}

// launchdSocket reports whether sock is the ssh-agent socket launchd makes, as
// in /private/tmp/com.apple.launchd.XXXX/Listeners. Its path changes at every
// boot, and launchd gives its jobs the current one unless the plist sets it.
func launchdSocket(sock string) bool {
	return strings.Contains(sock, "/com.apple.launchd.")
}

// xmlText escapes s for an XML text node. XML has no spelling for some control
// characters or for invalid UTF-8, and EscapeText puts U+FFFD in their place;
// that would name another path, so it is an error here.
func xmlText(s string) (string, error) {
	var b strings.Builder
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		return "", err
	}
	if strings.Count(b.String(), "\uFFFD") != strings.Count(s, "\uFFFD") {
		return "", fmt.Errorf("the watcher's launchd job cannot hold %q: it has a character XML does not allow", s)
	}
	return b.String(), nil
}

// writePlist writes the plist through a temp file renamed into place, so
// launchd never reads half of one. The temp file's name does not end in .plist,
// which is what launchd goes by at login. launchd wants the file to be writable
// by its owner alone.
func writePlist(path string, b []byte) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+labelPrefix+"*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name()) // holds no secret; the first error is the one to report
		}
	}()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close() // the write error is the one to report; the file is removed
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close() // the chmod error is the one to report; the file is removed
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
