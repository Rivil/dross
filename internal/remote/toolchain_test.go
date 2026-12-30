package remote_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/remotetest"
)

// stubRuntime says which copy of a runtime ran, and with what environment.
func stubRuntime(version string) string {
	return "#!/bin/sh\necho \"" + version + " GOROOT=${GOROOT-unset} GOTOOLCHAIN=${GOTOOLCHAIN-unset} DOTNET_ROOT=${DOTNET_ROOT-unset}\"\n"
}

// newToolchainHost is a host whose login PATH and environment lead to runtimes of
// its own.
func newToolchainHost(t *testing.T) *legs {
	t.Helper()
	l := newLegs(t)
	for _, name := range []string{"go", "node", "dotnet"} {
		l.host.Tool(t, name, stubRuntime("host-"+name))
	}
	t.Setenv("GOROOT", "/host/go")
	t.Setenv("GOTOOLCHAIN", "auto")
	t.Setenv("DOTNET_ROOT", "/host/dotnet")
	return l
}

func (l *legs) toolchain() string {
	l.t.Helper()
	dir, err := remote.ToolchainDir(l.tgt)
	if err != nil {
		l.t.Fatal(err)
	}
	return dir
}

// program writes an executable into the toolchain directory.
func (l *legs) program(rel, body string) {
	l.t.Helper()
	l.write(l.toolchain(), rel, body)
	if err := os.Chmod(filepath.Join(l.toolchain(), rel), 0o755); err != nil {
		l.t.Fatal(err)
	}
}

// runtime installs a stub runtime and makes it the current one.
func (l *legs) runtime(name, version string) {
	l.t.Helper()
	bin := "bin/"
	if name == "dotnet" {
		bin = ""
	}
	l.program(name+"/"+version+"/"+bin+name, stubRuntime(version))
	if err := os.Symlink(version, filepath.Join(l.toolchain(), name, "current")); err != nil {
		l.t.Fatal(err)
	}
}

func execOn(t *testing.T, tgt remote.Target, argv ...string) string {
	t.Helper()
	out, err := remote.Exec(tgt, argv)
	if err != nil {
		t.Fatalf("%v in %s: %v", argv, tgt.Workdir, err)
	}
	return strings.TrimSpace(out)
}

// roots is every way a target of this grant can be rooted.
func (l *legs) roots() map[string]remote.Target {
	l.t.Helper()
	l.shared()
	l.prepare("r-1")
	must := func(t remote.Target, err error) remote.Target {
		l.t.Helper()
		if err != nil {
			l.t.Fatal(err)
		}
		return t
	}
	tree := must(remote.RunTree(l.tgt, "r-1"))
	return map[string]remote.Target{
		"granted":              l.tgt,
		"a subdirectory":       must(l.tgt.In("sub")),
		"a leg's tree":         tree,
		"below a leg's tree":   must(tree.In("sub")),
		"the workdir by a dot": must(l.tgt.In(".")),
	}
}

func TestScriptRunsTheInstalledRuntimeEverywhere(t *testing.T) {
	l := newToolchainHost(t)
	l.runtime("go", "1.27.5")
	for name, tgt := range l.roots() {
		if got := execOn(t, tgt, "go", "version"); !strings.HasPrefix(got, "1.27.5 ") {
			t.Errorf("%s runs go %q, want 1.27.5", name, got)
		}
	}
}

func TestDetachedJobRunsTheInstalledRuntime(t *testing.T) {
	l := newToolchainHost(t)
	if _, err := exec.LookPath("setsid"); err != nil {
		l.host.Tool(t, "setsid", "#!/bin/sh\nexec \"$@\"\n")
	}
	l.runtime("go", "1.27.5")
	n := 1
	for name, tgt := range l.roots() {
		// Two of them are the same directory.
		n++
		run := remote.RunsDirName + "/r-" + strconv.Itoa(n)
		l.do(remote.DetachScript(tgt, run, []string{"go", "version"}, time.Time{}))
		dir := filepath.Join(tgt.Workdir, run)
		for end := time.Now().Add(30 * time.Second); !l.exists(filepath.Join(dir, "exit")); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: the job never ended", name)
			}
		}
		log, err := os.ReadFile(filepath.Join(dir, "log"))
		if err != nil || !strings.Contains(string(log), "1.27.5 GOROOT=unset GOTOOLCHAIN=local ") {
			t.Errorf("%s: the job's log is %q, %v; want go 1.27.5", name, log, err)
		}
	}
}

// TestInstalledRuntimeWinsOverTheRunsEnvironment: the exports carry whatever the
// project says its runs need, and that can be a PATH.
func TestInstalledRuntimeWinsOverTheRunsEnvironment(t *testing.T) {
	l := newToolchainHost(t)
	l.shared()
	l.runtime("go", "1.27.5")
	l.tgt.Env = []remote.EnvVar{{Name: "PATH", Value: os.Getenv("PATH")}, {Name: "GOTOOLCHAIN", Value: "go1.20"}, {Name: "GOROOT", Value: "/env/go"}}
	if got := execOn(t, l.tgt, "go"); !strings.HasPrefix(got, "1.27.5 GOROOT=unset GOTOOLCHAIN=local ") {
		t.Errorf("go says %q", got)
	}
}

// TestOnlyAnInstalledRuntimeChangesTheEnvironment goes from an untouched host to
// a full toolchain, one step at a time.
func TestOnlyAnInstalledRuntimeChangesTheEnvironment(t *testing.T) {
	const (
		hostEnv = " GOROOT=/host/go GOTOOLCHAIN=auto DOTNET_ROOT=/host/dotnet"
		goEnv   = " GOROOT=unset GOTOOLCHAIN=local DOTNET_ROOT=/host/dotnet"
	)
	l := newToolchainHost(t)
	l.shared()
	want := func(when, name, says string) {
		t.Helper()
		if got := execOn(t, l.tgt, name); got != says {
			t.Errorf("%s, %s says %q, want %q", when, name, got, says)
		}
	}
	want("with no toolchain", "go", "host-go"+hostEnv)
	want("with no toolchain", "dotnet", "host-dotnet"+hostEnv)
	path := os.Getenv("PATH")
	if got := execOn(t, l.tgt, "sh", "-c", `echo "$PATH"`); got != path {
		t.Errorf("with no toolchain, PATH is %q, want %q", got, path)
	}

	// Installed tools are found, and none of them stands in for a runtime.
	l.program("bin/staticcheck", stubRuntime("staticcheck"))
	l.program("npm/bin/pnpm", stubRuntime("pnpm"))
	want("with tools only", "staticcheck", "staticcheck"+hostEnv)
	want("with tools only", "pnpm", "pnpm"+hostEnv)
	want("with tools only", "go", "host-go"+hostEnv)
	l.program("npm/bin/node", stubRuntime("a package's node"))

	l.runtime("node", "24.21.0")
	want("with node", "node", "24.21.0"+hostEnv)
	want("with node", "go", "host-go"+hostEnv)
	l.runtime("go", "1.27.5")
	want("with go", "go", "1.27.5"+goEnv)
	want("with go", "dotnet", "host-dotnet"+goEnv)
	l.runtime("dotnet", "9.0.100")
	root := " GOROOT=unset GOTOOLCHAIN=local DOTNET_ROOT=" + l.toolchain() + "/dotnet/current"
	want("with dotnet", "dotnet", "9.0.100"+root)

	// A version whose link is gone is not in use.
	if err := os.Remove(filepath.Join(l.toolchain(), "go", "current")); err != nil {
		t.Fatal(err)
	}
	want("with go unlinked", "go", "host-go"+strings.Replace(root, "GOROOT=unset GOTOOLCHAIN=local", "GOROOT=/host/go GOTOOLCHAIN=auto", 1))
}

func TestToolchainDirComesFromTheGrantAlone(t *testing.T) {
	const want = "/srv/.dross-cache/dross.toolchain"
	tgt := remote.Target{Host: "h", Workdir: "/srv/dross"}
	moved := tgt
	moved.ScratchBase = "/mnt/big"
	for _, tg := range []remote.Target{tgt, moved} {
		sub, err := tg.In("web")
		if err != nil {
			t.Fatal(err)
		}
		tree, err := remote.RunTree(tg, "r-1")
		if err != nil {
			t.Fatal(err)
		}
		for _, at := range []remote.Target{tg, sub, tree} {
			if dir, err := remote.ToolchainDir(at); err != nil || dir != want {
				t.Errorf("ToolchainDir at %s = %q, %v; want %q", at.Workdir, dir, err, want)
			}
		}
	}
	runs, err := remote.RunsRoot(tgt)
	if err != nil || runs == want {
		t.Errorf("the runs root is %q, %v", runs, err)
	}
	// Beside / there is nothing, and beside a .dross-cache is inside it.
	for _, bad := range []string{"/", "/srv/.dross-cache", "", "srv/dross"} {
		if dir, err := remote.ToolchainDir(remote.Target{Host: "h", Workdir: bad}); !errors.Is(err, remote.ErrUnsafeTarget) {
			t.Errorf("ToolchainDir for workdir %q = %q, %v; want a refusal", bad, dir, err)
		}
	}
}

// snapshotLinks is snapshot for a directory that has links in it. A link counts
// with what it names.
func (l *legs) snapshotLinks(dir string) map[string]string {
	l.t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[p] = info.Mode().String() + info.ModTime().String()
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			to, err := os.Readlink(p)
			out[p] += to
			return err
		case d.IsDir():
			return nil
		}
		b, err := os.ReadFile(p)
		out[p] += string(b)
		return err
	})
	if err != nil {
		l.t.Fatal(err)
	}
	return out
}

func TestScriptRunsInTheRootDirectory(t *testing.T) {
	remotetest.New(t)
	if got := execOn(t, remote.Target{Host: remotetest.HostName, Workdir: "/"}, "pwd"); got != "/" {
		t.Errorf("pwd says %q", got)
	}
}

// TestSyncsLeaveTheToolchainAlone: a sync deletes what it did not send, a prepare
// copies the workdir and sweeps what is beside it, and a leg's end removes the
// build cache.
func TestSyncsLeaveTheToolchainAlone(t *testing.T) {
	l := newToolchainHost(t)
	l.shared()
	l.runtime("go", "1.27.5")
	l.program("bin/marker-tool", "tool\n")
	l.write(l.toolchain(), "manifest", "row\n")
	before := l.snapshotLinks(l.toolchain())

	l.shared()
	l.prepare("r-1")
	l.push("r-1")
	l.refresh("r-1")
	for _, dir := range []string{l.tgt.Workdir, l.tree("r-1")} {
		for p := range l.snapshot(dir) {
			switch filepath.Base(p) {
			case "marker-tool", "1.27.5", "manifest", filepath.Base(l.toolchain()):
				t.Errorf("%s holds %s of the toolchain", dir, p)
			}
		}
	}
	l.drop("r-1")
	l.do("rm -rf '"+strings.TrimSuffix(l.toolchain(), ".toolchain")+"'\n", nil)
	if after := l.snapshotLinks(l.toolchain()); !reflect.DeepEqual(after, before) {
		t.Errorf("the toolchain changed:\n%v\nwant\n%v", after, before)
	}
}

// --- the manifest ---------------------------------------------------------------

func (l *legs) put(i remote.Installed) {
	l.t.Helper()
	l.do(remote.ManifestPut(l.tgt, i))
}

func (l *legs) wantManifest(want ...remote.Installed) {
	l.t.Helper()
	b, err := os.ReadFile(filepath.Join(l.toolchain(), "manifest"))
	if err != nil {
		l.t.Fatal(err)
	}
	if got := remote.ParseManifest(string(b)); !reflect.DeepEqual(got, want) {
		l.t.Errorf("the manifest holds\n%q\nwant\n%q", got, want)
	}
}

func TestManifestGivesBackWhatTheShellWrote(t *testing.T) {
	l := newLegs(t)
	const odd = "it's \"quoted\"\tand\nsplit $(touch ran) `touch ran` \\n %s + é \xff ."
	rows := []remote.Installed{
		{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5"},
		{Kind: remote.InstalledTool, Name: "staticcheck", Version: "v0.6.1", Spec: "honnef.co/go/tools/cmd/staticcheck@v0.6.1", With: "1.27.5"},
		{Kind: remote.InstalledLine, Name: odd, Spec: odd},
		{Kind: remote.InstalledTool, Name: odd, Version: odd, Spec: odd, With: odd},
	}
	for _, r := range rows {
		l.put(r)
	}
	l.wantManifest(rows...)
	if l.exists(filepath.Join(l.host.Root, "ran")) {
		t.Error("writing the manifest ran what was in it")
	}
}

func TestManifestKeepsOneRowOfEach(t *testing.T) {
	l := newLegs(t)
	row := func(kind remote.InstalledKind, name, version, spec string) remote.Installed {
		return remote.Installed{Kind: kind, Name: name, Version: version, Spec: spec}
	}
	// Names awk would take for the same number.
	one, oneToo := row(remote.InstalledTool, "1", "a", ""), row(remote.InstalledTool, "1.0", "a", "")
	line, other, lane := row(remote.InstalledLine, "lint", "", "make a"), row(remote.InstalledLine, "lint", "", "make b"), row(remote.InstalledLine, "web", "", "make a")
	goTool := row(remote.InstalledTool, "go", "v1", "")
	for _, r := range []remote.Installed{row(remote.InstalledRuntime, "go", "1.27.4", ""), goTool, one, oneToo, line, other, lane, line} {
		l.put(r)
	}
	newGo := row(remote.InstalledRuntime, "go", "1.27.5", "")
	l.put(newGo)
	l.wantManifest(goTool, one, oneToo, other, lane, line, newGo)

	drop := func(r remote.Installed) { t.Helper(); l.do(remote.ManifestDrop(l.tgt, r)) }
	drop(row(remote.InstalledRuntime, "go", "", ""))
	drop(row(remote.InstalledRuntime, "node", "", ""))
	drop(line)
	l.wantManifest(goTool, one, oneToo, other, lane)
}

// TestOnlyARuntimeOrAToolIsUnfinished, and only without a Spec: a line is recorded
// before it runs, whatever it is.
func TestOnlyARuntimeOrAToolIsUnfinished(t *testing.T) {
	for _, tc := range []struct {
		row  remote.Installed
		want bool
	}{
		{remote.Installed{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5"}, true},
		{remote.Installed{Kind: remote.InstalledTool, Name: "x", Version: "v1", With: "1.27.5"}, true},
		{remote.Installed{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5", Spec: "https://dl.example/go"}, false},
		{remote.Installed{Kind: remote.InstalledTool, Name: "x", Version: "v1", Spec: "x@v1"}, false},
		{remote.Installed{Kind: remote.InstalledLine, Name: "lint"}, false},
	} {
		if got := tc.row.Unfinished(); got != tc.want {
			t.Errorf("%+v: Unfinished() = %t", tc.row, got)
		}
	}
}

// TestManifestCutOffKeepsTheWholeRows, and the next row written is not joined to
// the half one.
func TestManifestCutOffKeepsTheWholeRows(t *testing.T) {
	l := newLegs(t)
	first := remote.Installed{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5"}
	second := remote.Installed{Kind: remote.InstalledTool, Name: "gremlins", Version: "v0.6.0", Spec: "x@v0.6.0", With: "1.27.5"}
	l.put(first)
	l.put(second)
	file := filepath.Join(l.toolchain(), "manifest")
	whole, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(whole), "\n") + 1
	// Up to the closing field; the newline after it adds nothing.
	for n := start; n < len(whole)-2; n++ {
		if got := remote.ParseManifest("Welcome\n" + string(whole[:n])); !reflect.DeepEqual(got, []remote.Installed{first}) {
			t.Fatalf("cut at %d, the manifest reads %q", n, got)
		}
	}
	if err := os.WriteFile(file, whole[:len(whole)-4], 0o644); err != nil {
		t.Fatal(err)
	}
	node := remote.Installed{Kind: remote.InstalledRuntime, Name: "node", Version: "24.21.0"}
	l.put(node)
	l.wantManifest(first, node)
}

// TestManifestThatCannotBeReadIsNotReplaced: a new one would have lost the rows.
func TestManifestThatCannotBeReadIsNotReplaced(t *testing.T) {
	l := newLegs(t)
	l.put(remote.Installed{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5"})
	before := l.snapshot(l.toolchain())[filepath.Join(l.toolchain(), "manifest")]
	l.stub("awk", "exit 2\n")
	node := remote.Installed{Kind: remote.InstalledRuntime, Name: "node", Version: "24.21.0"}
	for name, build := range map[string]func(remote.Target, remote.Installed) (string, error){"put": remote.ManifestPut, "drop": remote.ManifestDrop} {
		if out, err := l.try(build(l.tgt, node)); err == nil {
			t.Errorf("%s succeeded: %s", name, out)
		}
		if after := l.snapshot(l.toolchain())[filepath.Join(l.toolchain(), "manifest")]; after != before {
			t.Errorf("%s changed the manifest to %q", name, after)
		}
	}
}

func TestManifestRefusesWhatItCouldNotReadBack(t *testing.T) {
	tgt := remote.Target{Host: "h", Workdir: "/srv/dross"}
	for _, i := range []remote.Installed{{}, {Kind: "other", Name: "go"}, {Kind: remote.InstalledTool}} {
		for name, build := range map[string]func(remote.Target, remote.Installed) (string, error){"put": remote.ManifestPut, "drop": remote.ManifestDrop} {
			if script, err := build(tgt, i); err == nil || script != "" {
				t.Errorf("%s of %+v = %q, %v; want a refusal", name, i, script, err)
			}
		}
	}
	atRoot := remote.Target{Host: "h", Workdir: "/"}
	if _, err := remote.ManifestPut(atRoot, remote.Installed{Kind: remote.InstalledRuntime, Name: "go"}); !errors.Is(err, remote.ErrUnsafeTarget) {
		t.Errorf("a manifest beside /: %v", err)
	}
}
