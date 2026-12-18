// Package remotetest stands a local directory in for the granted host, so a
// test can run dross's real remote scripts and real rsync pushes end to end.
//
// It is a normal (non-_test) package only so several packages' tests can share
// it. Nothing but tests may import it (TestNoProductionCodeImportsRemotetest).
package remotetest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/remote"
)

// HostName is the only host the shims answer for.
const HostName = "fakehost"

// FakeHost is a directory standing in for a host, with ssh and rsync shims on
// PATH that reach it. Host paths are real local paths below Root: nothing is
// translated, so what a script does can be read straight off the disk.
type FakeHost struct {
	// Root is the host's whole file system as far as a push is concerned.
	Root string
	// Bin holds the shims, first on PATH. A test may add tools of its own.
	Bin string
	// hasFlock is whether this machine has the real one.
	hasFlock bool
}

// New puts a fake host on PATH for the length of the test, and points the host
// lock at a file in it. The suite itself runs under the production lock on the
// remote gate, so a script that took that one would wait for its own test run.
//
// A machine with no flock gets a stand-in that always succeeds. Scripts then
// run, but nothing excludes anything: a test of exclusion calls NeedFlock.
func New(t testing.TB) *FakeHost {
	t.Helper()
	tools := map[string]string{}
	for _, name := range []string{"bash", "rsync"} {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s is not on PATH", name)
		}
		tools[name] = p
	}
	_, flockErr := exec.LookPath(remote.LockTool)

	// Not t.TempDir: it carries the test's name, and a subtest's punctuation is
	// refused in a workdir. EvalSymlinks because macOS's temp dir is a link, and
	// the shim compares paths as text.
	base, err := os.MkdirTemp("", "dross-fakehost-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Errorf("could not remove the fake host: %v", err)
		}
	})
	if base, err = filepath.EvalSymlinks(base); err != nil {
		t.Fatal(err)
	}
	h := &FakeHost{Root: filepath.Join(base, "root"), Bin: filepath.Join(base, "bin"), hasFlock: flockErr == nil}
	for _, dir := range []string{h.Root, h.Bin} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.Tool(t, "ssh", sshShim(tools["bash"], h.Root))
	h.Tool(t, "rsync", rsyncShim(tools["bash"], tools["rsync"], h.Root))
	if !h.hasFlock {
		h.Tool(t, remote.LockTool, "#!"+tools["bash"]+"\nexit 0\n")
	}

	old := remote.HostLockPath
	remote.HostLockPath = filepath.Join(h.Root, "host.lock")
	t.Cleanup(func() { remote.HostLockPath = old })
	t.Setenv("PATH", h.Bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return h
}

// Target is a granted workdir on this host, at Root/srv/<name>. The directory is
// not created: a first push to a host finds none.
func (h *FakeHost) Target(name string) remote.Target {
	return remote.Target{Host: HostName, Workdir: filepath.Join(h.Root, "srv", name)}
}

// Tool puts an executable on PATH, for the test and for every script it runs.
func (h *FakeHost) Tool(t testing.TB, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.Bin, name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// NeedFlock skips the test on a machine whose flock is the stand-in.
func (h *FakeHost) NeedFlock(t testing.TB) {
	t.Helper()
	if !h.hasFlock {
		t.Skip("no real flock on this machine")
	}
}

// sshShim runs the remote command on this machine. As real ssh does, it joins
// its arguments into one string for a shell to parse, starts outside the
// workdir, passes stdin through and ends with the command's own status. 255 is
// ssh's answer for a host it cannot reach.
func sshShim(bash, root string) string {
	return "#!" + bash + `
host=$1; shift
if [ "$host" != ` + quote(HostName) + ` ]; then echo "ssh shim: no route to $host" >&2; exit 255; fi
cd ` + quote(root) + ` || exit 255
exec ` + quote(bash) + ` -c "$*"
`
}

// rsyncShim runs the real rsync with the host part of an operand taken off. A
// host path outside root is refused rather than written to. A call with no host
// operand is a script copying on the host itself, and is passed through.
func rsyncShim(bash, rsync, root string) string {
	return "#!" + bash + `
args=()
for a in "$@"; do
case "$a" in
-*) ;;
` + HostName + `:*/..|` + HostName + `:*/../*) echo "rsync shim: refusing $a" >&2; exit 12 ;;
` + HostName + `:` + quote(root) + `/*) a=${a#` + HostName + `:} ;;
*:*) echo "rsync shim: $a is not on the fake host" >&2; exit 12 ;;
esac
args+=("$a")
done
exec ` + quote(rsync) + ` "${args[@]}"
`
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
