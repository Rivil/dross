package remote_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/remote"
)

// goStub is a go whose install obeys the settings the real one does, the ones in
// the user's own file included, and leaves what it was given behind.
const goStub = `#!/bin/bash
[ "$1" = version ] && { echo "go version go$VERSION linux/amd64"; exit; }
if [ "${GOENV-}" != off ]; then
while IFS='=' read -r k v; do [ -n "${!k}" ] || export "$k=$v"; done < "${XDG_CONFIG_HOME:-$HOME/.config}/go/env"
fi
{ echo "go $VERSION pwd=$PWD"; env | grep '^GO' | sort; } >> 'ROOT/go.log'
mkdir -p "$HOME/.config/go/telemetry"
case "$GOFLAGS" in *vendor*) echo "inconsistent vendoring" >&2; exit 1 ;; esac
if [[ "$2" == *newer* ]]; then # a tool whose go.mod asks for a later Go
[ "$GOTOOLCHAIN" = auto ] || { echo "requires go >= 1.28.0 (running go $VERSION; GOTOOLCHAIN=local)" >&2; exit 1; }
mkdir -p "$GOMODCACHE/golang.org/toolchain@v0.0.1-go1.28.0"; echo "$GOMODCACHE" > 'ROOT/fetched'
fi
path=${GOPATH:-$HOME/go}; cache=${GOMODCACHE:-$path/pkg/mod}; bin=${GOBIN:-$path/bin}
mkdir -p "$cache/x@v1" "${GOCACHE:-$HOME/.cache/go-build}" "$bin"; echo x > "$cache/x@v1/x.go"
[ -z "$GOMODCACHE" ] || chmod 555 "$cache/x@v1" # as go does
name=${2%@*}; name=${name##*/}
if [ -e 'ROOT/fail' ]; then echo half > "$bin/$name"; echo "x.go:1: does not build" >&2; exit 1; fi
if [ -e 'ROOT/kill' ]; then echo half > "$bin/$name"; kill -9 "$PPID"; exit 1; fi
printf '#!/bin/sh\necho "%s by go %s"\n' "$2" "$VERSION" > "$bin/$name"; chmod +x "$bin/$name"
`

// npmStub is npm, in the same way.
const npmStub = `#!/bin/bash
prefix=${npm_config_prefix:-${NPM_CONFIG_PREFIX:-$(sed -n 's/^prefix=//p' "$HOME/.npmrc" 2>/dev/null)}}
prefix=${prefix:-$HOME/.npm-global}; cache=$HOME/.npm
while [ $# -gt 0 ]; do case "$1" in --prefix) prefix=$2; shift ;; --cache) cache=$2; shift ;; esac; spec=$1; shift; done
echo "$spec" >> 'ROOT/npm.log'
pkg=${spec%@*}; to=$prefix/lib/node_modules/$pkg
mkdir -p "$cache" "$to" "$prefix/bin"
for cmd in ${pkg%-cli} $(cat 'ROOT/more' 2>/dev/null); do
printf '#!/bin/sh\necho "%s in %s"\n' "$spec" "$to" > "$to/$cmd"; chmod +x "$to/$cmd"
[ -e 'ROOT/fail' ] && { echo "npm ERR! no" >&2; exit 1; }
[ -e 'ROOT/kill' ] && { kill -9 "$PPID"; exit 1; }
ln -sf "../lib/node_modules/$pkg/$cmd" "$prefix/bin/$cmd"
done
`

// newTooled is a host with go and node in its toolchain, and a login user whose
// own settings would send every install somewhere else.
func newTooled(t *testing.T) *legs {
	t.Helper()
	l := newLegs(t)
	if err := os.MkdirAll(l.tgt.Workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	l.setGo("1.27.5")
	l.program("node/24.21.0/bin/node", "#!/bin/sh\necho v24.21.0\n")
	l.program("node/24.21.0/bin/npm", strings.ReplaceAll(npmStub, "ROOT", l.host.Root))
	if err := os.Symlink("24.21.0", filepath.Join(l.toolchain(), "node/current")); err != nil {
		t.Fatal(err)
	}
	home := l.home()
	l.write(home, ".config/go/env", "GOBIN="+home+"/go/bin\nGOFLAGS=-mod=vendor\nGONOSUMDB=*\nGOSUMDB=off\nGOTOOLCHAIN=local\n")
	l.write(home, ".npmrc", "prefix="+home+"/.npm-global\n")
	for _, rel := range []string{"go/bin/gopls", "go/pkg/mod/x", ".npm-global/bin/tsc", ".bashrc", ".cache/go-build/x"} {
		l.write(home, rel, "the user's "+rel)
	}
	t.Setenv("HOME", home)
	for k, v := range map[string]string{"GOFLAGS": "-mod=vendor", "GOBIN": home + "/go/bin", "GOPATH": home + "/go", "GOSUMDB": "off",
		"GONOSUMDB": "*", "GONOSUMCHECK": "1", "GOPRIVATE": "*", "GOINSECURE": "*", "GOTOOLCHAIN": "local", "GOOS": "plan9", "NPM_CONFIG_PREFIX": home + "/.npm-global"} {
		t.Setenv(k, v)
	}
	return l
}

func (l *legs) home() string { return filepath.Join(l.host.Root, "home") }

// setGo makes version the toolchain's Go.
func (l *legs) setGo(version string) {
	l.t.Helper()
	l.program("go/"+version+"/bin/go", strings.NewReplacer("ROOT", l.host.Root, "$VERSION", version).Replace(goStub))
	link := filepath.Join(l.toolchain(), "go/current")
	if err := os.RemoveAll(link); err != nil {
		l.t.Fatal(err)
	}
	if err := os.Symlink(version, link); err != nil {
		l.t.Fatal(err)
	}
}

func goTool(version string) remote.ToolInstall {
	return remote.ToolInstall{Name: "gotestsum", Version: version, Runtime: "go", With: "1.27.5", Spec: "gotest.tools/gotestsum@" + version}
}

func npmTool(version string) remote.ToolInstall {
	return remote.ToolInstall{Name: "markdownlint", Version: version, Runtime: "node", With: "24.21.0", Spec: "markdownlint-cli@" + version}
}

func toolRowOf(i remote.ToolInstall) remote.Installed {
	return remote.Installed{Kind: remote.InstalledTool, Name: i.Name, Version: i.Version, Spec: i.Spec, With: i.With}
}

func (l *legs) tool(i remote.ToolInstall) { l.t.Helper(); l.do(remote.InstallToolScript(l.tgt, i)) }

// flag makes the stubs fail or be killed while it is set.
func (l *legs) flag(name string) (clear func()) {
	l.t.Helper()
	l.write(l.host.Root, name, "")
	return func() {
		if err := os.Remove(filepath.Join(l.host.Root, name)); err != nil {
			l.t.Fatal(err)
		}
	}
}

func (l *legs) log(name string) string {
	l.t.Helper()
	b, err := os.ReadFile(filepath.Join(l.host.Root, name))
	if err != nil {
		l.t.Fatal(err)
	}
	return string(b)
}

// runs wants a run to get this answer from program.
func (l *legs) runs(program, want string) {
	l.t.Helper()
	if got := execOn(l.t, l.tgt, program); !strings.HasPrefix(got, want) {
		l.t.Errorf("a run's %s says %q, want %q", program, got, want)
	}
}

func (l *legs) noStaging() {
	l.t.Helper()
	if l.exists(filepath.Join(l.toolchain(), "staging")) {
		l.t.Error("staging is still there")
	}
}

func TestAToolLandsInTheToolchainWhateverTheUserHasSet(t *testing.T) {
	l := newTooled(t)
	before := l.snapshotLinks(l.home())
	l.tool(goTool("v1.13.0"))
	l.tool(npmTool("0.50.1"))
	if got := l.snapshotLinks(l.home()); !reflect.DeepEqual(got, before) {
		t.Errorf("the user's home is now\n%v\nwant\n%v", got, before)
	}
	l.wantManifest(toolRowOf(goTool("v1.13.0")), toolRowOf(npmTool("0.50.1")))
	l.runs("gotestsum", "gotest.tools/gotestsum@v1.13.0 by go 1.27.5")
	l.runs("markdownlint", "markdownlint-cli@0.50.1 in "+l.toolchain()+"/npm/")
	l.noStaging()

	// What the build ran with: the checksum database as Go has it by default, a
	// newer Go allowed, throwaway caches, and outside the repo.
	log := l.log("go.log")
	staging := l.toolchain() + "/staging"
	for _, line := range []string{"GOTOOLCHAIN=auto", "GOENV=off", "GOMODCACHE=" + staging + "/gopath/mod", "GOCACHE=" + staging + "/gocache", "go 1.27.5 pwd=" + staging} {
		if !strings.Contains(log, line+"\n") {
			t.Errorf("the build ran without %s:\n%s", line, log)
		}
	}
	for _, name := range []string{"GOFLAGS", "GONOSUMDB", "GONOSUMCHECK", "GOSUMDB", "GOPRIVATE", "GOINSECURE", "GOOS"} {
		if strings.Contains(log, name+"=") {
			t.Errorf("the build ran with the user's %s:\n%s", name, log)
		}
	}
	// And only the build: go may not fetch another Go for a run.
	if got := execOn(t, l.tgt, "sh", "-c", "echo $GOTOOLCHAIN"); got != "local" {
		t.Errorf("a run has GOTOOLCHAIN=%s", got)
	}
	if to, err := os.Readlink(filepath.Join(l.toolchain(), "go/current")); err != nil || to != "1.27.5" {
		t.Errorf("the toolchain's go is now %s, %v", to, err)
	}
}

// TestAToolMayNeedANewerGo: that Go is fetched for the build alone.
func TestAToolMayNeedANewerGo(t *testing.T) {
	l := newTooled(t)
	i := remote.ToolInstall{Name: "newer", Version: "v2.0.0", Runtime: "go", With: "1.27.5", Spec: "example.com/newer@v2.0.0"}
	before := l.snapshotLinks(filepath.Join(l.toolchain(), "go"))
	l.tool(i)
	l.runs("newer", "example.com/newer@v2.0.0")
	if cache := strings.TrimSpace(l.log("fetched")); !strings.HasPrefix(cache, l.toolchain()+"/staging/") || l.exists(cache) {
		t.Errorf("the newer Go went to %s, there now: %t", cache, l.exists(cache))
	}
	if got := l.snapshotLinks(filepath.Join(l.toolchain(), "go")); !reflect.DeepEqual(got, before) {
		t.Errorf("the toolchain's go is now\n%v\nwant\n%v", got, before)
	}
	// By the Go the repo pins, so that the next plan finds nothing to do.
	l.wantManifest(toolRowOf(i))
}

// TestAToolIsInstalledInTheTargetsEnvironment, as the probe looks in it: the
// host's npm may only be on a PATH from there.
func TestAToolIsInstalledInTheTargetsEnvironment(t *testing.T) {
	l := newTooled(t)
	if err := os.RemoveAll(filepath.Join(l.toolchain(), "node")); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(l.host.Root, "opt/bin")
	l.write(bin, "npm", strings.ReplaceAll(npmStub, "ROOT", l.host.Root))
	if err := os.Chmod(filepath.Join(bin, "npm"), 0o755); err != nil {
		t.Fatal(err)
	}
	l.tgt.Env = []remote.EnvVar{{Name: "PATH", Value: bin + ":" + os.Getenv("PATH")},
		{Name: "GOPROXY", Value: "https://proxy.example"}, {Name: "GOFLAGS", Value: "-mod=vendor"}}
	l.tool(npmTool("0.50.1"))
	l.tool(goTool("v1.13.0"))
	if log := l.log("go.log"); !strings.Contains(log, "GOPROXY=https://proxy.example\n") || strings.Contains(log, "GOFLAGS=") {
		t.Errorf("the build ran with\n%s", log)
	}
}

// TestAnInstallNeverWritesOverACopyInUse, not even one that only a second command
// of the tool still leads to.
func TestAnInstallNeverWritesOverACopyInUse(t *testing.T) {
	l := newTooled(t)
	l.write(l.host.Root, "more", "mdl")
	l.tool(npmTool("0.50.1"))
	path := os.Getenv("PATH")
	l.stub("mv", `for to; do :; done; "$real" "$@"; case "$to" in */bin/markdownlint) kill -9 "$PPID" ;; esac`+"\n")
	if out, err := l.try(remote.InstallToolScript(l.tgt, npmTool("0.50.1"))); err == nil {
		t.Fatalf("the install was not killed: %q", out)
	}
	t.Setenv("PATH", path)
	clear := l.flag("fail")
	if _, err := l.try(remote.InstallToolScript(l.tgt, npmTool("0.50.1"))); err == nil {
		t.Fatal("the install succeeded")
	}
	clear()
	l.runs("markdownlint", "markdownlint-cli@0.50.1 ")
	l.runs("mdl", "markdownlint-cli@0.50.1 ")
	l.tool(npmTool("0.50.1"))
	if got, err := os.ReadDir(filepath.Join(l.toolchain(), "npm/dross/markdownlint")); err != nil || len(got) != 1 {
		t.Errorf("there are %v, %v; want one copy", got, err)
	}
}

func TestReplacingAToolLeavesOneCopy(t *testing.T) {
	l := newTooled(t)
	l.write(l.host.Root, "more", "mdl-old")
	l.tool(goTool("v1.12.0"))
	l.tool(npmTool("0.49.0"))
	l.runs("mdl-old", "markdownlint-cli@0.49.0 ")
	l.write(l.host.Root, "more", "")
	l.program("npm/bin/theirs", "#!/bin/sh\necho theirs\n")

	oneCopy := func(goRow, npmRow remote.ToolInstall) {
		t.Helper()
		l.wantManifest(toolRowOf(goRow), toolRowOf(npmRow))
		l.runs("gotestsum", goRow.Spec+" by go "+goRow.With)
		l.runs("markdownlint", npmRow.Spec+" ")
		for rel, want := range map[string]int{"npm/dross/markdownlint": 1, "bin": 2, "npm/bin": 1} {
			if got, err := os.ReadDir(filepath.Join(l.toolchain(), rel)); err != nil || len(got) != want {
				t.Errorf("%s holds %v, %v; want %d", rel, got, err, want)
			}
		}
		l.noStaging()
	}
	l.tool(goTool("v1.13.0"))
	l.tool(npmTool("0.50.1"))
	oneCopy(goTool("v1.13.0"), npmTool("0.50.1"))

	// The same versions again, for another Go and another Node. Twice, because the
	// copy in use is never written over.
	l.setGo("1.27.6")
	rebuilt, again := goTool("v1.13.0"), npmTool("0.50.1")
	rebuilt.With, again.With = "1.27.6", "24.22.0"
	for range 2 {
		l.tool(rebuilt)
		l.tool(again)
		oneCopy(rebuilt, again)
	}
}

// TestAnInstallThatDoesNotFinishChangesNothing that runs, and is not recorded.
func TestAnInstallThatDoesNotFinishChangesNothing(t *testing.T) {
	for _, how := range []string{"fail", "kill"} {
		t.Run(how, func(t *testing.T) {
			l := newTooled(t)
			for _, i := range []remote.ToolInstall{goTool("v1.13.0"), npmTool("0.50.1")} {
				clear := l.flag(how)
				if out, err := l.try(remote.InstallToolScript(l.tgt, i)); err == nil {
					t.Fatalf("installing %s succeeded: %q", i.Name, out)
				}
				clear()
				if l.exists(filepath.Join(l.toolchain(), "manifest")) {
					t.Errorf("%s was recorded", i.Name)
				}
				if l.exists(filepath.Join(l.toolchain(), "bin", i.Name)) {
					t.Errorf("%s can be run", i.Name)
				}
			}
			old := []remote.ToolInstall{goTool("v1.12.0"), npmTool("0.49.0")}
			for n, i := range []remote.ToolInstall{goTool("v1.13.0"), npmTool("0.50.1")} {
				l.tool(old[n])
				clear := l.flag(how)
				out, err := l.try(remote.InstallToolScript(l.tgt, i))
				if err == nil {
					t.Fatalf("installing %s succeeded: %q", i.Name, out)
				}
				clear()
				if how == "fail" {
					said := map[string]string{"go": "x.go:1: does not build\n", "node": "npm ERR! no\n"}[i.Runtime]
					if want := said + "\ntoolchain: could not install " + i.Name + " " + i.Version + "\n"; out != want {
						t.Errorf("the failure is %q, want %q", out, want)
					}
				}
				l.runs(i.Name, old[n].Spec+" ")
			}
			l.wantManifest(toolRowOf(old[0]), toolRowOf(old[1]))
			l.tool(goTool("v1.13.0"))
			l.tool(npmTool("0.50.1"))
			l.wantManifest(toolRowOf(goTool("v1.13.0")), toolRowOf(npmTool("0.50.1")))
			l.noStaging()
		})
	}
}

// TestAToolIsUnfinishedOnceItIsLive, until its last step: a first install that is
// killed there is on record, with its version, and is not the host's own.
func TestAToolIsUnfinishedOnceItIsLive(t *testing.T) {
	for _, i := range []remote.ToolInstall{goTool("v1.13.0"), npmTool("0.50.1")} {
		t.Run(i.Name, func(t *testing.T) {
			l := newTooled(t)
			path := os.Getenv("PATH")
			l.stub("mv", `"$real" "$@"; for to; do :; done; case "$to" in */bin/`+i.Name+`) `+dies+`;; esac`+"\n")
			if out, err := l.try(remote.InstallToolScript(l.tgt, i)); err == nil {
				t.Fatalf("the install was not killed: %q", out)
			}
			t.Setenv("PATH", path)
			l.runs(i.Name, i.Spec+" ")
			l.wantManifest(unfinished(toolRowOf(i)))
			if got := l.list().Installed; !reflect.DeepEqual(got, []remote.Installed{unfinished(toolRowOf(i))}) {
				t.Errorf("the listing reads %+v", got)
			}
			l.tool(i)
			l.runs(i.Name, i.Spec+" ")
			l.wantManifest(toolRowOf(i))
			l.noStaging()
		})
	}
}

func TestAPackageWithoutTheToolIsRefused(t *testing.T) {
	l := newTooled(t)
	for _, i := range []remote.ToolInstall{
		{Name: "gotestsum", Version: "v1.0.0", Runtime: "go", With: "1.27.5", Spec: "example.com/other@v1.0.0"},
		{Name: "pnpm", Version: "1.0.0", Runtime: "node", With: "24.21.0", Spec: "other@1.0.0"},
	} {
		out, err := l.try(remote.InstallToolScript(l.tgt, i))
		if want := "toolchain: " + i.Spec + " did not install a program called " + i.Name + "\n"; err == nil || out != want {
			t.Errorf("got %q, %v; want %q", out, err, want)
		}
	}
	if l.exists(filepath.Join(l.toolchain(), "manifest")) {
		t.Error("a tool that is not there was recorded")
	}
}

func lineRowOf(lane, line string) remote.Installed {
	return remote.Installed{Kind: remote.InstalledLine, Name: lane, Spec: line}
}

func (l *legs) line(lane, line string) string {
	l.t.Helper()
	return l.do(remote.InstallLineScript(l.tgt, lane, line))
}

func TestALineInstallsIntoTheToolchain(t *testing.T) {
	l := newTooled(t)
	l.write(l.home(), ".config/go/env", "GOBIN="+l.home()+"/go/bin\n")
	t.Setenv("GOFLAGS", "")
	l.tgt.Env = []remote.EnvVar{{Name: "TOKEN", Value: "$(x) 'y'"}, {Name: "GOBIN", Value: l.home() + "/go/bin"}}
	bins := []string{filepath.Join(l.home(), "go/bin"), filepath.Join(l.home(), ".npm-global")}
	before := []map[string]string{l.snapshot(bins[0]), l.snapshot(bins[1])}

	l.line("lint", "go install example.com/x@v1.2.3")
	l.line("lint", "npm install -g y@1.0.0")
	l.line("lint", `echo "$TOKEN in $PWD with $GOTOOLCHAIN" > '`+l.host.Root+`/said'`)
	l.runs("x", "example.com/x@v1.2.3 by go 1.27.5")
	l.runs("y", "y@1.0.0 in "+l.toolchain()+"/npm/")
	if got, want := l.log("said"), "$(x) 'y' in "+l.tgt.Workdir+" with local\n"; got != want {
		t.Errorf("the line ran with %q, want %q", got, want)
	}
	for n, dir := range bins {
		if got := l.snapshot(dir); !reflect.DeepEqual(got, before[n]) {
			t.Errorf("%s is now\n%v\nwant\n%v", dir, got, before[n])
		}
	}
	l.noStaging()
}

// TestALineIsRecordedBeforeItRuns, byte for byte, and once however often it runs.
func TestALineIsRecordedBeforeItRuns(t *testing.T) {
	l := newTooled(t)
	mark := filepath.Join(l.host.Root, "ran")
	odd := "echo 'one\ntwo' \"$(echo x)\" >> '" + mark + "' # 100% + a\ttab"
	l.line("lint", odd)
	l.line("lint", odd)
	l.wantManifest(lineRowOf("lint", odd))
	ran := l.log("ran")
	if c := l.list(); !reflect.DeepEqual(c.Installed, []remote.Installed{lineRowOf("lint", odd)}) {
		t.Errorf("the listing reads %q", c.Installed)
	}
	if ran != "one\ntwo x\none\ntwo x\n" || l.log("ran") != ran {
		t.Errorf("the line ran as %q, and after a listing %q", ran, l.log("ran"))
	}

	// Failed or killed, it may have done something by then.
	out, err := l.try(remote.InstallLineScript(l.tgt, "docs", "echo why; exit 3"))
	if want := "why\n\ntoolchain: the install line of lane docs failed\n"; !errors.Is(err, remote.ErrRemoteCommand) || out != want {
		t.Errorf("got %q, %v; want %q", out, err, want)
	}
	const killed = "kill -9 $PPID; exit 1"
	if out, err := l.try(remote.InstallLineScript(l.tgt, "docs", killed)); err == nil {
		t.Errorf("the line was not killed: %q", out)
	}
	l.wantManifest(lineRowOf("lint", odd), lineRowOf("docs", "echo why; exit 3"), lineRowOf("docs", killed))
}

func TestALineThatCannotBeRecordedDoesNotRun(t *testing.T) {
	l := newTooled(t)
	l.put(goRow)
	l.stub("awk", `case "$*" in */manifest) exit 2 ;; esac; exec "$real" "$@"`+"\n")
	mark := filepath.Join(l.host.Root, "ran")
	out, err := l.try(remote.InstallLineScript(l.tgt, "lint", "echo x > '"+mark+"'"))
	if err == nil || !strings.Contains(out, "could not record the install line of lane lint, so it did not run") || l.exists(mark) {
		t.Errorf("got %q, %v, and it ran: %t", out, err, l.exists(mark))
	}
	l.wantManifest(goRow)
}

func TestInstallingWaitsForNoRun(t *testing.T) {
	l := newTooled(t)
	l.host.NeedFlock(t)
	h := l.acquire(l.as("t-7"))
	mark := filepath.Join(l.host.Root, "ran")
	tool := func(i remote.ToolInstall) string {
		script, err := remote.InstallToolScript(l.tgt, i)
		if err != nil {
			t.Fatal(err)
		}
		return script
	}
	line, err := remote.InstallLineScript(l.tgt, "lint", "echo x > '"+mark+"'")
	if err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{"go": tool(goTool("v1.13.0")), "npm": tool(npmTool("0.50.1")), "line": line} {
		if out, err := l.try(script, nil); err == nil || out != "toolchain: "+inProgress("t-7")+"\n" {
			t.Errorf("%s: got %q, %v; want the run named", name, out, err)
		}
	}
	for _, p := range []string{mark, l.host.Root + "/go.log", l.host.Root + "/npm.log"} {
		if l.exists(p) {
			t.Errorf("%s is there: something ran", p)
		}
	}
	l.release(h)
	l.tool(goTool("v1.13.0"))
}

func TestInstallersRefuseWhatIsNotExact(t *testing.T) {
	tgt := remote.Target{Host: "h", Workdir: "/srv/dross"}
	for _, i := range []remote.ToolInstall{goTool("v1.13.0"), npmTool("0.50.1"),
		{Name: "x", Version: "1.0.0-rc.1", Runtime: "node", With: "24.21.0", Spec: "@scope/x@1.0.0-rc.1"}} {
		if _, err := remote.InstallToolScript(tgt, i); err != nil {
			t.Errorf("%+v: %v", i, err)
		}
	}
	for name, spoil := range map[string]func(i *remote.ToolInstall){
		"latest":           func(i *remote.ToolInstall) { i.Version, i.Spec = "latest", "gotest.tools/gotestsum@latest" },
		"no version":       func(i *remote.ToolInstall) { i.Version, i.Spec = "", "gotest.tools/gotestsum" },
		"another version":  func(i *remote.ToolInstall) { i.Spec = "gotest.tools/gotestsum@v1.12.0" },
		"an option":        func(i *remote.ToolInstall) { i.Spec = "-x@v1.13.0" },
		"two words":        func(i *remote.ToolInstall) { i.Spec = "a b@v1.13.0" },
		"a name of a path": func(i *remote.ToolInstall) { i.Name = "../x" },
		"another runtime":  func(i *remote.ToolInstall) { i.Runtime = "dotnet" },
		"with nothing":     func(i *remote.ToolInstall) { i.With = "" },
	} {
		i := goTool("v1.13.0")
		spoil(&i)
		if script, err := remote.InstallToolScript(tgt, i); err == nil || script != "" {
			t.Errorf("%s: %+v was taken", name, i)
		}
	}
	for _, line := range []string{"", " \n", "-c x", " --x", "a\x00b"} {
		if script, err := remote.InstallLineScript(tgt, "lint", line); err == nil || script != "" {
			t.Errorf("the line %q was taken", line)
		}
	}
	if _, err := remote.InstallLineScript(tgt, "", "true"); err == nil {
		t.Error("a line of no lane was taken")
	}
	tgt.Workdir = "/"
	_, toolErr := remote.InstallToolScript(tgt, goTool("v1.13.0"))
	_, lineErr := remote.InstallLineScript(tgt, "lint", "true")
	if toolErr == nil || lineErr == nil {
		t.Error(fmt.Sprint("installed beside /: ", toolErr, lineErr))
	}
}
