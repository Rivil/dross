package remote_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/remote"
)

// says is a stub that answers one question and fails on any other.
func says(arg, answer string) string {
	return "#!/bin/sh\n[ \"$*\" = '" + arg + "' ] || exit 1\ncat <<'END'\n" + answer + "\nEND\n"
}

func goSays(version string) string { return says("version", "go version go"+version+" linux/amd64") }

// current installs body as the runtime in use in the toolchain directory.
func (l *legs) current(name, version, program, body string) {
	l.t.Helper()
	l.program(filepath.Join(name, version, program), body)
	if err := os.Symlink(version, filepath.Join(l.toolchain(), name, "current")); err != nil {
		l.t.Fatal(err)
	}
}

// newProbeHost is a host with a workdir. The test's machine may have runtimes of
// its own, so each test stubs those it asks about.
func newProbeHost(t *testing.T) *legs {
	t.Helper()
	l := newLegs(t)
	l.shared()
	l.host.Tool(t, "getconf", "#!/bin/sh\necho 8\n")
	l.host.Tool(t, "uname", "#!/bin/sh\ncase $1 in -s) echo Linux ;; -m) echo x86_64 ;; esac\n")
	return l
}

func (l *legs) probe(tools ...string) remote.Readiness {
	l.t.Helper()
	r, err := remote.Probe(l.tgt, tools)
	if err != nil {
		l.t.Fatalf("Probe(%v) = %v", tools, err)
	}
	return r
}

func copyAt(versions ...string) remote.RuntimeCopy {
	return remote.RuntimeCopy{Present: true, Versions: versions}
}

func (l *legs) wantRuntimes(r remote.Readiness, want ...remote.RuntimeStatus) {
	l.t.Helper()
	if !reflect.DeepEqual(r.Runtimes, want) {
		l.t.Errorf("Runtimes = %+v\nwant %+v", r.Runtimes, want)
	}
}

func TestProbeTellsTheHostsRuntimeFromDrosss(t *testing.T) {
	l := newProbeHost(t)
	l.host.Tool(t, "go", goSays("1.20"))
	l.host.Tool(t, "node", says("--version", "v22.3.0"))
	l.wantRuntimes(l.probe("go"), remote.RuntimeStatus{Name: "go", Host: copyAt("1.20")})

	l.current("go", "1.27.5", "bin/go", goSays("1.27.5"))
	l.current("node", "24.21.0", "bin/node", says("--version", "v24.21.0"))
	want := []remote.RuntimeStatus{
		{Name: "node", Host: copyAt("22.3.0"), Dross: copyAt("24.21.0")},
		{Name: "go", Host: copyAt("1.20"), Dross: copyAt("1.27.5")},
	}
	r := l.probe("node", "gremlins", "go", "node")
	l.wantRuntimes(r, want...)
	if r.Cores != 8 || r.OS != "Linux" || r.Arch != "x86_64" {
		t.Errorf("Probe = %+v", r)
	}
	// The run's own environment can carry a PATH. It leads to the host's copies.
	l.tgt.Env = []remote.EnvVar{{Name: "PATH", Value: os.Getenv("PATH")}, {Name: "GOTOOLCHAIN", Value: "auto"}}
	l.wantRuntimes(l.probe("node", "go"), want...)
}

// TestProbeAsksGoForItself: with GOTOOLCHAIN at anything else, an old go answers
// with the version go.mod names.
func TestProbeAsksGoForItself(t *testing.T) {
	l := newProbeHost(t)
	l.host.Tool(t, "go", "#!/bin/sh\nv=1.27.5\n[ \"$GOTOOLCHAIN\" = local ] && v=1.20\necho \"go version go$v linux/amd64\"\n")
	t.Setenv("GOTOOLCHAIN", "auto")
	l.tgt.Env = []remote.EnvVar{{Name: "GOTOOLCHAIN", Value: "auto"}}
	l.wantRuntimes(l.probe("go"), remote.RuntimeStatus{Name: "go", Host: copyAt("1.20")})
}

// TestProbeReadsAGoBuiltWithExperiments: Fedora's go lists them after its version.
func TestProbeReadsAGoBuiltWithExperiments(t *testing.T) {
	for said, want := range map[string][]string{
		"1.26.12-X:nodwarf5":            {"1.26.12"},
		"1.26.12-X:nodwarf5,noswissmap": {"1.26.12"},
		"1.27rc1-X:nodwarf5":            {"1.27rc1"},
		"1.26.12-custom":                {"1.26.12-custom"},
		"1.26.12-X:":                    nil,
		"1.26.12-Y:nodwarf5":            nil,
		"1.26.12:nodwarf5":              nil,
		"-X:nodwarf5":                   nil,
	} {
		t.Run(said, func(t *testing.T) {
			l := newProbeHost(t)
			l.host.Tool(t, "go", goSays(said))
			l.current("go", "x", "bin/go", goSays(said))
			l.wantRuntimes(l.probe("go"), remote.RuntimeStatus{Name: "go", Host: copyAt(want...), Dross: copyAt(want...)})
		})
	}
}

func TestProbeAsksFromTheWorkdir(t *testing.T) {
	l := newProbeHost(t)
	l.host.Tool(t, "node", "#!/bin/sh\nif [ -e a.txt ]; then echo v24.21.0; else echo v18.0.0; fi\n")
	l.current("go", "1.27.5", "bin/go", goSays("1.27.5"))
	l.host.Tool(t, "go", goSays("1.20"))
	goBoth := remote.RuntimeStatus{Name: "go", Host: copyAt("1.20"), Dross: copyAt("1.27.5")}
	l.wantRuntimes(l.probe("node", "go"), remote.RuntimeStatus{Name: "node", Host: copyAt("24.21.0")}, goBoth)

	// A host nothing was synced to yet, whether the grant or a directory in it is
	// asked about.
	if err := os.RemoveAll(l.tgt.Workdir); err != nil {
		t.Fatal(err)
	}
	granted := l.tgt
	sub, err := l.tgt.In("web")
	if err != nil {
		t.Fatal(err)
	}
	for _, l.tgt = range []remote.Target{granted, sub} {
		r := l.probe("node", "go", "no-such-tool")
		l.wantRuntimes(r, remote.RuntimeStatus{Name: "node", Host: copyAt("18.0.0")}, goBoth)
		if r.Cores != 8 || !reflect.DeepEqual(r.Missing, []string{"no-such-tool"}) {
			t.Errorf("with no workdir, Probe = %+v", r)
		}
	}
	if l.exists(granted.Workdir) {
		t.Error("the probe made the workdir")
	}
}

func TestProbeListsEveryDotnetSDK(t *testing.T) {
	l := newProbeHost(t)
	// Any other question, --version among them, fails.
	l.host.Tool(t, "dotnet", says("--list-sdks", "8.0.404 [/usr/share/dotnet/sdk]\n9.0.100 [/usr/share/my dotnet/sdk]\n10.0.100-preview.7.25380.108 [/usr/share/dotnet/sdk]"))
	l.current("dotnet", "9.0.105", "dotnet", says("--list-sdks", "9.0.105 [/t/sdk]"))
	l.write(l.tgt.Workdir, "global.json", `{"sdk": {"version": "9.0.999"}}`)
	l.wantRuntimes(l.probe("dotnet"), remote.RuntimeStatus{
		Name: "dotnet", Host: copyAt("8.0.404", "9.0.100", "10.0.100-preview.7.25380.108"), Dross: copyAt("9.0.105"),
	})
}

// TestProbeKeepsWhatItCannotRead: a runtime with no usable answer is present, has
// no version, and what it printed goes nowhere.
func TestProbeKeepsWhatItCannotRead(t *testing.T) {
	l := newProbeHost(t)
	long := strings.Repeat("9", 10000)
	for name, body := range map[string]string{
		"silent":               "#!/bin/sh\n",
		"fails":                "#!/bin/sh\necho v24.21.0\nexit 1\n",
		"only on stderr":       "#!/bin/sh\necho v24.21.0 >&2\n",
		"prose":                says("--version", "no version is set for node"),
		"no number":            says("--version", "vlatest"),
		"a control character":  "#!/bin/sh\nprintf 'v24.21.0\\033[31m\\n'\n",
		"a carriage return":    "#!/bin/sh\nprintf 'v24.21.0\\r\\n'\n",
		"10,000 characters":    says("--version", "v24."+long),
		"a line of the report": says("--version", "dross-probe:host.node=v24.21.0\ndross-probe:end="),
	} {
		l.host.Tool(t, "node", body)
		r := l.probe("node")
		l.wantRuntimes(r, remote.RuntimeStatus{Name: "node", Host: copyAt()})
		if len(r.Missing) != 0 {
			t.Errorf("%s: Missing = %v", name, r.Missing)
		}
	}
	// A version among other lines is still found.
	l.host.Tool(t, "node", says("--version", "a new release is out\nv24.21.0"))
	l.wantRuntimes(l.probe("node"), remote.RuntimeStatus{Name: "node", Host: copyAt("24.21.0")})

	// Dross's own copy that does not start is not taken for the host's.
	l.current("node", "24.9.0", "bin/other", "")
	l.wantRuntimes(l.probe("node"), remote.RuntimeStatus{Name: "node", Host: copyAt("24.21.0"), Dross: copyAt()})

	l.host.Tool(t, "uname", "#!/bin/sh\nprintf 'Li\\033nux\\n'\n")
	if r := l.probe("node"); r.OS != "" || r.Arch != "" {
		t.Errorf("OS, Arch = %q, %q", r.OS, r.Arch)
	}
}

// TestProbeFindsNoRuntime needs a PATH without the machine's own.
func TestProbeFindsNoRuntime(t *testing.T) {
	l := newProbeHost(t)
	bin := t.TempDir()
	for _, name := range []string{"sh", "cat", "getconf"} {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	l.tgt.Env = []remote.EnvVar{{Name: "PATH", Value: bin}}
	r := l.probe("dotnet")
	l.wantRuntimes(r, remote.RuntimeStatus{Name: "dotnet"})
	if !reflect.DeepEqual(r.Missing, []string{"dotnet"}) {
		t.Errorf("Missing = %v", r.Missing)
	}
	// In dross's directory it is not missing, and still not the host's.
	l.current("dotnet", "9.0.105", "dotnet", says("--list-sdks", "9.0.105 [/t/sdk]"))
	r = l.probe("dotnet")
	l.wantRuntimes(r, remote.RuntimeStatus{Name: "dotnet", Dross: copyAt("9.0.105")})
	if len(r.Missing) != 0 {
		t.Errorf("Missing = %v", r.Missing)
	}
}

func (l *legs) wantInstalled(want ...remote.Installed) {
	l.t.Helper()
	if got := l.probe("go").Installed; !reflect.DeepEqual(got, want) {
		l.t.Errorf("Installed =\n%q\nwant\n%q", got, want)
	}
}

func TestProbeReadsTheManifest(t *testing.T) {
	l := newProbeHost(t)
	l.host.Tool(t, "go", goSays("1.20"))
	l.wantInstalled()

	rows := []remote.Installed{
		{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5"},
		{Kind: remote.InstalledLine, Name: "lint", Spec: "echo \"it's\" $(touch ran) \\\n\t&& make é"},
		{Kind: remote.InstalledTool, Name: "gremlins", Version: "v0.6.0", Spec: "x@v0.6.0", With: "1.27.5"},
	}
	for _, i := range rows {
		l.put(i)
	}
	l.wantInstalled(rows...)

	// Cut off in its last row, which leaves no newline at its end.
	file := filepath.Join(l.toolchain(), "manifest")
	whole, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, whole[:len(whole)-4], 0o644); err != nil {
		t.Fatal(err)
	}
	l.wantInstalled(rows[:2]...)

	// One that cannot be read is not an empty one.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0o755); err != nil {
		t.Fatal(err)
	}
	if r, err := remote.Probe(l.tgt, []string{"go"}); !errors.Is(err, remote.ErrRemoteCommand) {
		t.Errorf("with a manifest that cannot be read, Probe = %+v, %v", r, err)
	}
}

// TestProbeTellsAnUnfinishedRuntime by its own row and no other's, whether its copy
// is in use or not.
func TestProbeTellsAnUnfinishedRuntime(t *testing.T) {
	l := newProbeHost(t)
	l.host.Tool(t, "go", goSays("1.20"))
	l.host.Tool(t, "node", says("--version", "v22.3.0"))
	both := func(unfinished bool, dross remote.RuntimeCopy) {
		t.Helper()
		l.wantRuntimes(l.probe("go", "node"),
			remote.RuntimeStatus{Name: "go", Host: copyAt("1.20"), Dross: dross, Unfinished: unfinished},
			remote.RuntimeStatus{Name: "node", Host: copyAt("22.3.0")})
	}
	l.put(remote.Installed{Kind: remote.InstalledTool, Name: "go", Version: "1"})
	l.put(remote.Installed{Kind: remote.InstalledRuntime, Name: "node", Version: "24.21.0", Spec: "https://dl.example/node"})
	both(false, remote.RuntimeCopy{})
	l.put(remote.Installed{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5"})
	both(true, remote.RuntimeCopy{})
	l.current("go", "1.27.5", "bin/go", goSays("1.27.5"))
	both(true, copyAt("1.27.5"))
	l.put(remote.Installed{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5", Spec: "https://dl.example/go"})
	both(false, copyAt("1.27.5"))
}

func TestProbeKeepsManifestRowsPrintable(t *testing.T) {
	l := newProbeHost(t)
	l.host.Tool(t, "go", goSays("1.20"))
	l.put(remote.Installed{Kind: remote.InstalledTool, Name: "a\x1b[2J", Version: "1\x1b[2J", Spec: "s\xff", With: strings.Repeat("9", 10000)})
	first := remote.Installed{Kind: remote.InstalledTool, Name: `"a\x1b[2J"`, Spec: `"s\xff"`}
	l.wantInstalled(first)

	// The very first character counts too.
	l.put(remote.Installed{Kind: remote.InstalledTool, Name: "\x1b[2Ja", Version: "1"})
	l.wantInstalled(first, remote.Installed{Kind: remote.InstalledTool, Name: `"\x1b[2Ja"`, Version: "1"})
}

// TestProbeIgnoresALoginBanner, also one that ends without a newline.
func TestProbeIgnoresALoginBanner(t *testing.T) {
	l := newProbeHost(t)
	l.host.Tool(t, "go", goSays("1.20"))
	l.put(remote.Installed{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5"})
	want := l.probe("go")
	l.stub("ssh", `script=$(cat)
case $script in *dross-probe:*) printf 'go version go9.9.9 linux/amd64\nnode=1 end= Welcome' ;; esac
printf '%s\n' "$script" | "$real" "$@"
exit
`)
	if got := l.probe("go"); !reflect.DeepEqual(got, want) {
		t.Errorf("behind a banner, Probe = %+v\nwant %+v", got, want)
	}
}

func TestProbeForARuntimeKeepsATransportFailure(t *testing.T) {
	l := newProbeHost(t)
	l.tgt.Host = "elsewhere"
	r, err := remote.Probe(l.tgt, []string{"go"})
	if !errors.Is(err, remote.ErrTransport) || !reflect.DeepEqual(r, remote.Readiness{}) {
		t.Errorf("Probe = %+v, %v; want ErrTransport", r, err)
	}
}

func TestProbeWritesNothingOnTheHost(t *testing.T) {
	l := newProbeHost(t)
	home := filepath.Join(l.host.Root, "home")
	l.write(home, ".profile", "# mine\n")
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", home)
	l.host.Tool(t, "go", goSays("1.20"))
	l.current("go", "1.27.5", "bin/go", goSays("1.27.5"))
	l.put(remote.Installed{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5"})
	before := l.snapshotLinks(l.host.Root)
	l.probe("go", "node", "dotnet")
	if after := l.snapshotLinks(l.host.Root); !reflect.DeepEqual(after, before) {
		t.Errorf("the host changed:\n%v\nwant\n%v", after, before)
	}
}
