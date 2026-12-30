package remote_test

import (
	"crypto/sha256"
	"crypto/sha512"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/remote"
)

// installs is a host that can download: its curl serves what publish put up.
type installs struct{ *legs }

func newInstalls(t *testing.T) *installs {
	t.Helper()
	l := &installs{newLegs(t)}
	if err := os.MkdirAll(l.tgt.Workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	l.host.Tool(t, "curl", `#!/bin/sh
echo "$*" >> '`+l.host.Root+`/curl.log'
while [ $# -gt 1 ]; do if [ "$1" = -o ]; then out=$2; fi; shift; done
cp '`+l.host.Root+`/www/'"${1##*/}" "$out" || exit 22
`)
	return l
}

func (l *installs) downloads() int {
	b, err := os.ReadFile(filepath.Join(l.host.Root, "curl.log"))
	if err != nil && !os.IsNotExist(err) {
		l.t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

// versionArg is what dross asks each runtime its version with.
var versionArg = map[string]string{"go": "version", "node": "--version", "dotnet": "--list-sdks"}

// answers is a runtime's program that says version when asked as dross asks it.
// As go does, it writes to its home whenever it runs.
func answers(name, version string) string {
	line := map[string]string{
		"go": "go version go" + version + " linux/amd64", "node": "v" + version, "dotnet": "8.0.100 [/x/sdk]\n" + version + " [/x/sdk]"}[name]
	return "#!/bin/sh\necho ran > \"$HOME/telemetry\"\n[ \"$1\" = " + versionArg[name] + " ] || exit 9\necho '" + line + "'\n"
}

// publish puts up an archive of name as its publisher packs it, holding program,
// and returns what a lookup would say about it.
func (l *installs) publish(name, version, program string) remote.RuntimeArchive {
	l.t.Helper()
	src := l.t.TempDir()
	a := remote.RuntimeArchive{Name: name, Version: version, File: name + "-" + version + ".tar.gz", Algo: "sha256"}
	a.URL = "https://dl.example/" + a.File
	rel, pack := map[string]string{"go": "go/bin/go", "node": "node-v" + version + "-linux-x64/bin/node", "dotnet": "dotnet"}[name], "."
	l.write(src, rel, program)
	l.write(src, filepath.Join(filepath.Dir(rel), "beside"), version)
	if err := os.Chmod(filepath.Join(src, rel), 0o755); err != nil {
		l.t.Fatal(err)
	}
	if name != "dotnet" {
		pack, _, _ = strings.Cut(rel, "/")
	}
	l.write(l.host.Root, "www/.keep", "")
	file := filepath.Join(l.host.Root, "www", a.File)
	if out, err := exec.Command("tar", "-czf", file, "-C", src, pack).CombinedOutput(); err != nil {
		l.t.Fatalf("tar: %v\n%s", err, out)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		l.t.Fatal(err)
	}
	a.Sum = fmt.Sprintf("%x", sha256.Sum256(b))
	if name == "dotnet" {
		a.Algo, a.Sum = "sha512", fmt.Sprintf("%x", sha512.Sum512(b))
	}
	return a
}

func (l *installs) stock(name, version string) remote.RuntimeArchive {
	l.t.Helper()
	return l.publish(name, version, answers(name, version))
}

func (l *installs) install(a remote.RuntimeArchive) {
	l.t.Helper()
	l.do(remote.InstallRuntimeScript(l.tgt, a))
}

// refuses wants the install of a to fail for a reason that holds why.
func (l *installs) refuses(a remote.RuntimeArchive, why string) {
	l.t.Helper()
	out, err := l.try(remote.InstallRuntimeScript(l.tgt, a))
	if !errors.Is(err, remote.ErrRemoteCommand) || !strings.HasPrefix(out, "toolchain: ") || !strings.Contains(out, why) {
		l.t.Errorf("installing %s %s = %q, %v; want a refusal that says %q", a.Name, a.Version, out, err, why)
	}
}

// refusesAndKeeps wants the install of a to fail for a reason that holds why, and
// old, an earlier version of the same runtime, to stay as it was: in use and
// recorded, with nothing beside it.
func (l *installs) refusesAndKeeps(old, a remote.RuntimeArchive, why string) {
	l.t.Helper()
	dir, manifest := filepath.Join(l.toolchain(), old.Name), filepath.Join(l.toolchain(), "manifest")
	files, record := l.snapshotLinks(dir), l.snapshot(manifest)

	l.refuses(a, why)
	if got := l.snapshotLinks(dir); !reflect.DeepEqual(got, files) {
		l.t.Errorf("%s is now\n%v\nwant\n%v", old.Name, got, files)
	}
	if got := l.snapshot(manifest); !reflect.DeepEqual(got, record) {
		l.t.Error("the manifest was written")
	}
	l.wantOnly(old)
	if got := execOn(l.t, l.tgt, old.Name, versionArg[old.Name]); !strings.Contains(got, old.Version) {
		l.t.Errorf("a run gets %q, want the old version, %s", got, old.Version)
	}
}

// unfinished is a row as it is until the change it is about is done.
func unfinished(i remote.Installed) remote.Installed {
	i.Spec = ""
	return i
}

func rowOf(a remote.RuntimeArchive) remote.Installed {
	return remote.Installed{Kind: remote.InstalledRuntime, Name: a.Name, Version: a.Version, Spec: a.URL}
}

// wantOnly wants a to be the one copy of its runtime, in use and recorded, and
// nothing left over.
func (l *installs) wantOnly(a remote.RuntimeArchive) {
	l.t.Helper()
	l.wantManifest(rowOf(a))
	l.wantFiles(a.Name, a.Version, "current")
	if to, err := os.Readlink(filepath.Join(l.toolchain(), a.Name, "current")); err != nil || to != a.Version {
		l.t.Errorf("current of %s is %q, %v; want %s", a.Name, to, err, a.Version)
	}
	l.wantFiles("", a.Name, "manifest")
}

// wantFiles wants exactly these entries in a directory of the toolchain.
func (l *installs) wantFiles(rel string, want ...string) {
	l.t.Helper()
	entries, err := os.ReadDir(filepath.Join(l.toolchain(), rel))
	if err != nil {
		l.t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		l.t.Errorf("the toolchain's %q holds %v, want %v", rel, got, want)
	}
}

func TestInstallPutsARuntimeInUse(t *testing.T) {
	for name, version := range map[string]string{"go": "1.27.5", "node": "24.21.0", "dotnet": "9.0.100"} {
		t.Run(name, func(t *testing.T) {
			l := newInstalls(t)
			a := l.stock(name, version)
			l.install(a)
			l.wantOnly(a)
			if got := execOn(t, l.tgt, name, versionArg[name]); !strings.Contains(got, version) {
				t.Errorf("a run gets %q, want %s", got, version)
			}
			log, err := os.ReadFile(filepath.Join(l.host.Root, "curl.log"))
			if err != nil || !strings.HasPrefix(string(log), "-q ") || !strings.Contains(string(log), "--proto =https --proto-redir =https ") {
				t.Errorf("curl ran as %q, %v; want no user settings and https only", log, err)
			}
		})
	}
}

func TestReplacingAVersionLeavesOne(t *testing.T) {
	l := newInstalls(t)
	old, next := l.stock("go", "1.27.4"), l.stock("go", "1.27.5")
	l.install(old)
	l.install(next)
	l.wantOnly(next)
	// Over itself, as after a copy that broke.
	l.install(next)
	l.wantOnly(next)
}

// TestAFailedInstallChangesNothing: whatever stops an install before the new copy
// has answered leaves the old one as it was, in use.
func TestAFailedInstallChangesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		archive func(l *installs) remote.RuntimeArchive
		why     string
	}{
		"not there to download": {func(l *installs) remote.RuntimeArchive {
			a := l.stock("go", "1.27.5")
			a.URL += ".gone"
			return a
		}, "could not download go-1.27.5.tar.gz"},
		"does not start": {func(l *installs) remote.RuntimeArchive {
			return l.publish("go", "1.27.5", "#!/no/such/ld-linux.so\n")
		}, "go 1.27.5 does not run on this host"},
		"another version": {func(l *installs) remote.RuntimeArchive {
			return l.publish("go", "1.27.5", answers("go", "1.27.50"))
		}, "does not hold go 1.27.5"},
		"not an archive": {func(l *installs) remote.RuntimeArchive {
			a := l.stock("go", "1.27.5")
			l.write(l.host.Root, "www/"+a.File, "<html>")
			a.Sum = fmt.Sprintf("%x", sha256.Sum256([]byte("<html>")))
			return a
		}, "could not unpack go-1.27.5.tar.gz"},
		"cannot be put in place": {func(l *installs) remote.RuntimeArchive {
			l.stub("mv", `for to; do :; done; case "$to" in */go/1.27.5) exit 1 ;; esac; exec "$real" "$@"`+"\n")
			return l.stock("go", "1.27.5")
		}, "could not put go 1.27.5 in place"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newInstalls(t)
			old := l.stock("go", "1.27.4")
			l.install(old)
			l.refusesAndKeeps(old, tc.archive(l), tc.why)
		})
	}
}

// TestAWrongChecksumIsRefused before anything is unpacked, by either algorithm and
// for a single digit.
func TestAWrongChecksumIsRefused(t *testing.T) {
	for _, tc := range []struct{ name, algo, old, next string }{
		{"go", "sha256", "1.27.4", "1.27.5"},
		{"node", "sha256", "24.20.0", "24.21.0"},
		{"dotnet", "sha512", "9.0.100", "9.0.101"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newInstalls(t)
			old, a := l.stock(tc.name, tc.old), l.stock(tc.name, tc.next)
			l.install(old)
			if a.Algo != tc.algo {
				t.Fatalf("%s is published with a %s sum, want %s", a.File, a.Algo, tc.algo)
			}
			good, last := a, len(a.Sum)-1
			a.Sum = a.Sum[:last] + map[bool]string{true: "1", false: "0"}[a.Sum[last] == '0']
			l.stub("tar", "touch '"+l.host.Root+"/unpacked'\nexec \"$real\" \"$@\"\n")

			l.refusesAndKeeps(old, a, "the checksum of "+a.File+" is not the one its publisher lists")
			if l.exists(l.host.Root + "/unpacked") {
				t.Error("it was unpacked")
			}
			// It was the sum alone that was wrong.
			l.install(good)
			l.wantOnly(good)
		})
	}
}

// dies is the part of a stub that ends the change without letting it clean up.
const dies = `kill -9 "$PPID"; exit 1; `

// TestAKilledInstallIsPickedUp: wherever the change is killed, current is a
// version that runs or is not there, and the next install completes.
func TestAKilledInstallIsPickedUp(t *testing.T) {
	afterMoveTo := func(end string) [2]string {
		return [2]string{"mv", `"$real" "$@" || exit; for to; do :; done; case "$to" in *` + end + `) ` + dies + `;; esac` + "\n"}
	}
	for name, stub := range map[string][2]string{
		"after the download":    {"tar", dies},
		"mid-unpack":            {"tar", `mkdir -p new/bin && echo half > new/bin/go; ` + dies},
		"after the unpack":      {"tar", `"$real" "$@"; ` + dies},
		"after the rename":      afterMoveTo("/go/1.27.5"),
		"after the manifest":    afterMoveTo("/manifest"),
		"after the link switch": afterMoveTo("/go/current"),
		"before the old goes":   {"rm", `for to; do :; done; case "$to" in */go/1.27.4) ` + dies + `;; esac; exec "$real" "$@"` + "\n"},
	} {
		for _, from := range []string{"1.27.4", "1.27.5", ""} {
			t.Run(name+" from "+from, func(t *testing.T) {
				l := newInstalls(t)
				if from != "" {
					l.install(l.stock("go", from))
				}
				next := l.stock("go", "1.27.5")
				if name == "before the old goes" && from != "1.27.4" {
					t.Skip("nothing is replaced")
				}
				path := os.Getenv("PATH")
				l.stub(stub[0], stub[1])
				if out, err := l.try(remote.InstallRuntimeScript(l.tgt, next)); err == nil {
					t.Fatalf("the change was not killed: %q", out)
				}
				t.Setenv("PATH", path)

				current := filepath.Join(l.toolchain(), "go", "current")
				if l.exists(current) {
					to, err := os.Readlink(current)
					if err != nil || to != from && to != next.Version {
						t.Errorf("current is %q, %v", to, err)
					}
					if got := execOn(t, l.tgt, "go", "version"); !strings.Contains(got, "go"+to+" ") {
						t.Errorf("current is %s and a run gets %q", to, got)
					}
				}
				l.install(next)
				l.wantOnly(next)
			})
		}
	}
}

// TestAReplacedVersionThatStaysLeavesTheRowUnfinished, whether the change was
// killed or the removal failed, and so does a full row that cannot be written. The
// listing and the probe both say so.
func TestAReplacedVersionThatStaysLeavesTheRowUnfinished(t *testing.T) {
	const atOld = `for to; do :; done; case "$to" in */go/1.27.4) `
	for name, tc := range map[string]struct {
		tool, body, why string
		left            []string
	}{
		"killed":         {"rm", atOld + dies + `;; esac; exec "$real" "$@"` + "\n", "", []string{"go/1.27.4", "staging"}},
		"not removed":    {"rm", atOld + `exit 1 ;; esac; exec "$real" "$@"` + "\n", "installed go 1.27.5, but could not remove what it replaced", []string{"go/1.27.4"}},
		"not recorded":   {"awk", `[ ! -e ../go/1.27.4 ] && exit 2; exec "$real" "$@"` + "\n", "installed go 1.27.5, but could not record it", []string{"manifest.tmp"}},
		"killed at last": {"awk", `[ ! -e ../go/1.27.4 ] && { ` + dies + `}; exec "$real" "$@"` + "\n", "", []string{"manifest.tmp", "staging"}},
	} {
		t.Run(name, func(t *testing.T) {
			l := newInstalls(t)
			l.host.Tool(t, "go", goSays("1.20"))
			l.install(l.stock("go", "1.27.4"))
			next := l.stock("go", "1.27.5")
			path := os.Getenv("PATH")
			l.stub(tc.tool, tc.body)
			out, err := l.try(remote.InstallRuntimeScript(l.tgt, next))
			if err == nil || !strings.Contains(out, tc.why) {
				t.Fatalf("got %q, %v; want a failure that says %q", out, err, tc.why)
			}
			t.Setenv("PATH", path)

			l.wantManifest(unfinished(rowOf(next)))
			l.wantListing([]remote.Installed{unfinished(rowOf(next))}, tc.left...)
			l.wantRuntimes(l.probe("go"), remote.RuntimeStatus{Name: "go", Host: copyAt("1.20"), Dross: copyAt("1.27.5"), Unfinished: true})
			l.install(next)
			l.wantOnly(next)
			if r := l.probe("go").Runtimes[0]; r.Unfinished {
				t.Error("the probe still calls it unfinished")
			}
		})
	}
}

// TestInstallNamesAMissingTool, before it writes anything.
func TestInstallNamesAMissingTool(t *testing.T) {
	for missing, hide := range map[string][]string{
		"curl": {"curl"}, "tar": {"tar"}, "sha256sum": {"sha256sum", "shasum"},
	} {
		t.Run(missing, func(t *testing.T) {
			l := newInstalls(t)
			a := l.stock("go", "1.27.5")
			l.without(hide...)
			l.refuses(a, missing+" is not installed on this host")
			if l.exists(l.toolchain()) {
				t.Error("the toolchain directory was made")
			}
		})
	}
}

// TestEitherSumToolWill: Linux has sha256sum, macOS has shasum.
func TestEitherSumToolWill(t *testing.T) {
	for _, tools := range [][2]string{{"sha256sum", "shasum"}, {"shasum", "sha256sum"}} {
		t.Run(tools[0], func(t *testing.T) {
			l := newInstalls(t)
			if _, err := exec.LookPath(tools[0]); err != nil {
				t.Skip(err)
			}
			a := l.stock("go", "1.27.5")
			l.without(tools[1])
			l.install(a)
			l.wantOnly(a)
		})
	}
}

// without leaves the host every program but these.
func (l *installs) without(names ...string) {
	l.t.Helper()
	l.withoutFlock()
	bin := os.Getenv("PATH")
	flock := filepath.Join(l.host.Bin, remote.LockTool)
	if !l.exists(flock) {
		var err error
		if flock, err = exec.LookPath(remote.LockTool); err != nil {
			// PATH holds everything but flock now, so look where it was.
			for _, dir := range []string{"/usr/bin", "/bin", "/usr/local/bin"} {
				if l.exists(filepath.Join(dir, remote.LockTool)) {
					flock = filepath.Join(dir, remote.LockTool)
				}
			}
		}
	}
	if err := os.Symlink(flock, filepath.Join(bin, remote.LockTool)); err != nil {
		l.t.Fatal(err)
	}
	for _, name := range names {
		if err := os.Remove(filepath.Join(bin, name)); err != nil && !os.IsNotExist(err) {
			l.t.Fatal(err)
		}
	}
}

// TestInstallLeavesTheHostUserAlone: the copy is run once to ask its version, and
// must not find the user's home then.
func TestInstallLeavesTheHostUserAlone(t *testing.T) {
	l := newInstalls(t)
	home := filepath.Join(l.host.Root, "home")
	for _, rel := range []string{"go/bin/gopls", ".npm-global/bin/tsc", ".npmrc", ".bashrc", ".profile", ".dotnet/x", ".curlrc"} {
		l.write(home, rel, "the user's "+rel)
	}
	t.Setenv("HOME", home)
	before := l.snapshot(home)
	where := func() string {
		t.Helper()
		return l.do("echo \"$PATH\"; command -v go node dotnet; true\n", nil)
	}
	login := where()
	for name, version := range map[string]string{"go": "1.27.5", "node": "24.21.0", "dotnet": "9.0.100"} {
		l.install(l.stock(name, version))
	}
	if got := l.snapshot(home); !reflect.DeepEqual(got, before) {
		t.Errorf("the user's home is now\n%v\nwant\n%v", got, before)
	}
	if got := where(); got != login {
		t.Errorf("a login finds %q, want %q", got, login)
	}
}

func TestInstallWaitsForNoRun(t *testing.T) {
	l := newInstalls(t)
	l.host.NeedFlock(t)
	a := l.stock("go", "1.27.5")
	l.install(l.stock("go", "1.27.4"))
	before := l.downloads()
	h := l.acquire(l.as("t-7"))
	l.refuses(a, inProgress("t-7"))
	if out, err := l.try(remote.RetireRuntimeScript(l.tgt, "go")); err == nil || !strings.Contains(out, inProgress("t-7")) {
		t.Errorf("retiring go = %q, %v; want the run named", out, err)
	}
	if l.downloads() != before {
		t.Error("it downloaded during a run")
	}
	l.release(h)
	l.install(a)
	l.wantOnly(a)
}

func TestRetireTakesOneRuntimeAway(t *testing.T) {
	l := newInstalls(t)
	retire := func() { t.Helper(); l.do(remote.RetireRuntimeScript(l.tgt, "go")) }
	retire()
	if l.exists(l.toolchain()) {
		t.Error("retiring nothing made a toolchain directory")
	}
	node := l.stock("node", "24.21.0")
	l.install(node)
	l.install(l.stock("go", "1.27.5"))
	retire()
	l.wantOnly(node)
	retire()
	l.wantOnly(node)

}

// TestARetirementCutOffIsFinishedByTheNext: until the files are gone the row stays,
// unfinished and with its version.
func TestARetirementCutOffIsFinishedByTheNext(t *testing.T) {
	for name, tc := range map[string]struct {
		tool, body string
		inUse      bool
	}{
		"before the copy leaves": {"mv", `"$real" "$@"; for to; do :; done; case "$to" in */manifest) ` + dies + `;; esac` + "\n", true},
		"once it has left":       {"mv", `"$real" "$@"; for to; do :; done; case "$to" in old) ` + dies + `;; esac` + "\n", false},
		"files that stay":        {"rm", `[ -e "${!#}/old" ] && exit 1; exec "$real" "$@"` + "\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newInstalls(t)
			node, goes := l.stock("node", "24.21.0"), l.stock("go", "1.27.5")
			l.install(node)
			l.install(goes)
			path := os.Getenv("PATH")
			l.stub(tc.tool, tc.body)
			if out, err := l.try(remote.RetireRuntimeScript(l.tgt, "go")); err == nil {
				t.Fatalf("the change was not cut off: %q", out)
			}
			t.Setenv("PATH", path)
			l.wantManifest(rowOf(node), unfinished(rowOf(goes)))
			if got := l.exists(filepath.Join(l.toolchain(), "go/current")); got != tc.inUse {
				t.Errorf("the copy is in use: %t, want %t", got, tc.inUse)
			}
			l.do(remote.RetireRuntimeScript(l.tgt, "go"))
			l.wantOnly(node)
		})
	}
}

func TestInstallRefusesWhatItCannotCheck(t *testing.T) {
	good := remote.RuntimeArchive{Name: "go", Version: "1.27.5", File: "go.tar.gz", URL: "https://dl.example/go.tar.gz", Algo: "sha256", Sum: strings.Repeat("a", 64)}
	tgt := remote.Target{Host: "h", Workdir: "/srv/dross"}
	if _, err := remote.InstallRuntimeScript(tgt, good); err != nil {
		t.Fatal(err)
	}
	for name, spoil := range map[string]func(a *remote.RuntimeArchive){
		"unknown runtime": func(a *remote.RuntimeArchive) { a.Name = "ruby" },
		"no version":      func(a *remote.RuntimeArchive) { a.Version = "" },
		"version a path":  func(a *remote.RuntimeArchive) { a.Version = "1.27.5/../.." },
		"version current": func(a *remote.RuntimeArchive) { a.Version = "current" },
		"http":            func(a *remote.RuntimeArchive) { a.URL = "http://dl.example/go.tar.gz" },
		"file":            func(a *remote.RuntimeArchive) { a.File = "-go.tar.gz" },
		"no sum":          func(a *remote.RuntimeArchive) { a.Sum = "" },
		"short sum":       func(a *remote.RuntimeArchive) { a.Sum = a.Sum[1:] },
		"sum of another":  func(a *remote.RuntimeArchive) { a.Algo = "sha512" },
		"md5":             func(a *remote.RuntimeArchive) { a.Algo = "md5" },
	} {
		a := good
		spoil(&a)
		if script, err := remote.InstallRuntimeScript(tgt, a); err == nil || script != "" {
			t.Errorf("%s: %q, %v; want a refusal", name, script, err)
		}
	}
	if _, err := remote.RetireRuntimeScript(tgt, "../x"); err == nil {
		t.Error("retired something that is no runtime")
	}
	tgt.Workdir = "/"
	if _, err := remote.InstallRuntimeScript(tgt, good); err == nil {
		t.Error("installed beside /")
	}
	if _, err := remote.RetireRuntimeScript(tgt, "go"); err == nil {
		t.Error("retired beside /")
	}
}
