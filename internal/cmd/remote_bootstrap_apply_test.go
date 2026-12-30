package cmd

// `dross remote bootstrap` end to end, on a directory that stands in for the
// host: the probe, the lock and every install script are the real ones. What a
// host would download comes from a stub curl.

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/remotetest"
	"github.com/Rivil/dross/internal/toolchain"
)

// bootHost is a host with an old go and an old node of its own, granted to a repo
// that pins later ones. Its publishers offer what publish put up.
type bootHost struct {
	t        *testing.T
	host     *remotetest.FakeHost
	tgt      remote.Target
	repo     string
	releases []toolchain.Release
	// holds counts the times a host lock was taken.
	holds int
	// beforeHold runs between the first look at the host and the lock.
	beforeHold func()
}

func newBootHost(t *testing.T, lanes string, adapters ...string) *bootHost {
	t.Helper()
	host := remotetest.New(t)
	flock, err := exec.LookPath(remote.LockTool)
	if err != nil {
		t.Fatal(err)
	}
	if to := filepath.Join(host.Bin, remote.LockTool); flock != to {
		if err := os.Symlink(flock, to); err != nil {
			t.Fatal(err)
		}
	}
	// Not this machine's own gremlins or npx, which the host would seem to have.
	t.Setenv("PATH", host.Bin+":/usr/bin:/bin:/usr/sbin:/sbin")

	root := bootstrapLaneFixture(t, lanes, adapters...)
	b := &bootHost{t: t, host: host, tgt: host.Target("dross"), repo: filepath.Dir(root), beforeHold: func() {}}
	mustWrite(t, filepath.Join(root, LocalFile), fmt.Sprintf("remote_host = %q\nremote_workdir = %q\n", b.tgt.Host, b.tgt.Workdir))
	withReleases(t, b)
	fakeProbe(t, remote.Probe)
	orig := toolchainHoldFn
	t.Cleanup(func() { toolchainHoldFn = orig })
	toolchainHoldFn = func(tgt remote.Target) (toolchainHold, error) {
		b.beforeHold()
		b.holds++
		return orig(tgt)
	}

	host.Tool(t, "go", b.goProgram("1.20"))
	host.Tool(t, "node", "#!/bin/sh\necho v20.1.0\n")
	host.Tool(t, "curl", `#!/bin/sh
echo "$*" >> '`+host.Root+`/curl.log'
while [ $# -gt 1 ]; do if [ "$1" = -o ]; then out=$2; fi; shift; done
cp '`+host.Root+`/www/'"${1##*/}" "$out" || exit 22
`)
	return b
}

// goProgram is a go of this version. What it installs says which go built it.
func (b *bootHost) goProgram(version string) string {
	return strings.NewReplacer("ROOT", b.host.Root, "VERSION", version).Replace(`#!/bin/sh
[ "$1" = version ] && { echo "go version goVERSION linux/amd64"; exit; }
echo "$2" >> 'ROOT/go.log'
[ -e 'ROOT/nobuild' ] && { echo "x.go:1: does not build" >&2; exit 1; }
name=${2%@*}; name=${name##*/}
mkdir -p "$GOBIN"
printf '#!/bin/sh\necho "%s by go VERSION"\n' "$2" > "$GOBIN/$name"; chmod +x "$GOBIN/$name"
`)
}

// npmProgram is the npm of a node of this version. All it installs is markdownlint,
// which says which node it came with.
func (b *bootHost) npmProgram(version string) string {
	return strings.NewReplacer("ROOT", b.host.Root, "VERSION", version).Replace(`#!/bin/sh
for spec; do :; done
while [ "$1" != --prefix ]; do shift || exit; done
echo "$spec" >> 'ROOT/go.log'
mkdir -p "$2/bin"
printf '#!/bin/sh\necho "%s by node VERSION"\n' "$spec" > "$2/bin/markdownlint"; chmod +x "$2/bin/markdownlint"
`)
}

// Lookup is the publishers: the first release that meets the pin.
func (b *bootHost) Lookup(_ context.Context, pin toolchain.Pin, _ toolchain.Platform) (toolchain.Release, error) {
	for _, r := range b.releases {
		if r.Runtime == pin.Runtime && pin.Satisfies(r.Version) {
			return r, nil
		}
	}
	return toolchain.Release{}, fmt.Errorf("%s %s is not published", pin.Runtime, pin.Text)
}

// publish offers a release that holds these programs in its bin directory.
func (b *bootHost) publish(rt toolchain.Runtime, version string, programs map[string]string) {
	b.t.Helper()
	src := b.t.TempDir()
	for name, body := range programs {
		file := filepath.Join(src, "wrap", "bin", name)
		mustWrite(b.t, file, body)
		if err := os.Chmod(file, 0o755); err != nil {
			b.t.Fatal(err)
		}
	}
	r := toolchain.Release{Runtime: rt, Version: version, File: fmt.Sprintf("%s-%s.tar.gz", rt, version), Algo: "sha256"}
	r.URL = "https://dl.example/" + r.File
	mustWrite(b.t, filepath.Join(b.host.Root, "www", ".keep"), "")
	archive := filepath.Join(b.host.Root, "www", r.File)
	if out, err := exec.Command("tar", "-czf", archive, "-C", src, "wrap").CombinedOutput(); err != nil {
		b.t.Fatalf("tar: %v\n%s", err, out)
	}
	body, err := os.ReadFile(archive)
	if err != nil {
		b.t.Fatal(err)
	}
	r.Sum = fmt.Sprintf("%x", sha256.Sum256(body))
	b.releases = append(b.releases, r)
}

func (b *bootHost) publishGo(version string) {
	b.t.Helper()
	b.publish(toolchain.Go, version, map[string]string{"go": b.goProgram(version)})
}

func (b *bootHost) publishNode(version string) {
	b.t.Helper()
	program := "#!/bin/sh\necho v" + version + "\n"
	b.publish(toolchain.Node, version, map[string]string{"node": program, "npm": program, "npx": program})
}

func (b *bootHost) pinGo(version string) {
	b.t.Helper()
	mustWrite(b.t, filepath.Join(b.repo, "go.mod"), "module x\n\ngo "+version+"\n")
}

// apply wants --apply to succeed.
func (b *bootHost) apply() string {
	b.t.Helper()
	out, err := runBootstrap(b.t, "--apply")
	if err != nil {
		b.t.Fatalf("--apply: %v\n%s", err, out)
	}
	return out
}

// did counts what the host downloaded and what it built.
func (b *bootHost) did() (downloads, builds int) {
	b.t.Helper()
	lines := func(name string) int {
		body, err := os.ReadFile(filepath.Join(b.host.Root, name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			b.t.Fatal(err)
		}
		return strings.Count(string(body), "\n")
	}
	return lines("curl.log"), lines("go.log")
}

func (b *bootHost) wantDid(downloads, builds int) {
	b.t.Helper()
	if d, n := b.did(); d != downloads || n != builds {
		b.t.Errorf("the host has made %d download(s) and %d build(s), want %d and %d", d, n, downloads, builds)
	}
}

// says is what a run on the host gets from argv.
func (b *bootHost) says(argv ...string) string {
	b.t.Helper()
	out, err := remote.Exec(b.tgt, argv)
	if err != nil {
		b.t.Fatalf("%v on the host: %v\n%s", argv, err, out)
	}
	return strings.TrimSpace(out)
}

// toolchain lists a directory of the toolchain.
func (b *bootHost) toolchain(rel string) []string {
	b.t.Helper()
	dir, err := remote.ToolchainDir(b.tgt)
	if err != nil {
		b.t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, rel))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		b.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// disk is everything there is on the host.
func (b *bootHost) disk() map[string]string {
	b.t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(b.host.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		got[path] = fmt.Sprint(info.Mode(), info.ModTime())
		if d.Type().IsRegular() {
			body, err := os.ReadFile(path)
			got[path] += string(body)
			return err
		}
		return nil
	})
	if err != nil {
		b.t.Fatal(err)
	}
	return got
}

func TestBootstrapDryRunShowsAMismatchAndLeavesTheHostAlone(t *testing.T) {
	b := newBootHost(t, "", "gremlins")
	b.publishGo("1.27.5")
	before := b.disk()
	out, err := runBootstrap(t)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	line := lineContaining(t, out, " go (")
	for _, want := range []string{"1.20", "1.27.5", "go.mod"} {
		if !strings.Contains(line, want) {
			t.Errorf("the line of go does not name %s: %q", want, line)
		}
	}
	if strings.Contains(line, "already installed") {
		t.Errorf("a mismatch reads as already installed: %q", line)
	}
	if b.holds != 0 {
		t.Error("a dry run took the host lock")
	}
	if after := b.disk(); !reflect.DeepEqual(after, before) {
		t.Errorf("a dry run changed the host's disk from\n%v\nto\n%v", before, after)
	}
}

func TestBootstrapApplyIsDoneOnce(t *testing.T) {
	b := newBootHost(t, "", "gremlins")
	b.publishGo("1.27.5")
	out := b.apply()
	b.wantDid(1, 1)
	if !strings.Contains(out, "2 installed, 0 refused, 0 failed") {
		t.Errorf("the report does not count two installs:\n%s", out)
	}
	if got := b.says("go", "version"); !strings.Contains(got, "go1.27.5 ") {
		t.Errorf("a run gets %q, want 1.27.5 although the host has 1.20", got)
	}
	if got, want := b.says("gremlins"), gremlinsPin+" by go 1.27.5"; got != want {
		t.Errorf("gremlins says %q, want %q", got, want)
	}

	out = b.apply()
	b.wantDid(1, 1)
	if b.holds != 1 {
		t.Errorf("the lock was taken %d times, want once: an empty plan locks nothing", b.holds)
	}
	if line := lineContaining(t, out, " go ("); !strings.Contains(line, "already installed — go: 1.27.5 (dross's copy) is what go.mod pins") {
		t.Errorf("the second run says %q of go", line)
	}
}

func TestBootstrapApplyFollowsAMovedPin(t *testing.T) {
	b := newBootHost(t, "", "gremlins")
	b.publishGo("1.27.5")
	b.publishGo("1.27.6")
	b.apply()
	b.pinGo("1.27.6")
	b.apply()
	b.wantDid(2, 2)
	if got := b.says("go", "version"); !strings.Contains(got, "go1.27.6 ") {
		t.Errorf("a run gets %q, want 1.27.6", got)
	}
	if got := b.toolchain("go"); !slices.Equal(got, []string{"1.27.6", "current"}) {
		t.Errorf("the toolchain has these copies of go: %v", got)
	}
	if got := b.says("gremlins"); !strings.HasSuffix(got, " by go 1.27.6") {
		t.Errorf("gremlins was not built again: %q", got)
	}

	// The host's own go catches up. Dross's copy goes, and what it built is built
	// again with the one that is left.
	b.pinGo("1.27.7")
	b.host.Tool(t, "go", b.goProgram("1.27.7"))
	out := b.apply()
	b.wantDid(2, 3)
	if !strings.Contains(out, "removing dross's copy") || !strings.Contains(out, "1 installed, 0 refused, 0 failed.\n1 of dross's copies removed") {
		t.Errorf("the report does not tell the removal from an install:\n%s", out)
	}
	if got := b.toolchain("go"); got != nil {
		t.Errorf("the toolchain still has %v of go", got)
	}
	if got := b.says("gremlins"); !strings.HasSuffix(got, " by go 1.27.7") {
		t.Errorf("gremlins was not built again: %q", got)
	}
	holds := b.holds
	b.apply()
	b.wantDid(2, 3)
	if b.holds != holds {
		t.Error("the run after that still found something to do")
	}
}

// breaks makes a program of the host misbehave until mend. $real is the program
// itself, and $to the last argument it was given.
func (b *bootHost) breaks(program, body string) (mend func()) {
	b.t.Helper()
	real, err := exec.LookPath(program)
	if err != nil {
		b.t.Fatal(err)
	}
	b.host.Tool(b.t, program, "#!/bin/sh\nreal='"+real+"'\nfor to; do :; done\n"+body+"\n")
	return func() {
		b.t.Helper()
		if err := os.Remove(filepath.Join(b.host.Bin, program)); err != nil {
			b.t.Fatal(err)
		}
	}
}

// diesAfterMoveTo is an mv that ends the change it is part of right after it has
// moved something to a path that ends in end.
func diesAfterMoveTo(end string) string {
	return `"$real" "$@" || exit; case "$to" in *` + end + `) kill -9 "$PPID"; exit 1 ;; esac`
}

// applyFails wants --apply to fail while the host is broken in this way.
func (b *bootHost) applyFails(program, body string) string {
	b.t.Helper()
	defer b.breaks(program, body)()
	out, err := runBootstrap(b.t, "--apply")
	if err == nil {
		b.t.Fatalf("--apply was not cut off:\n%s", out)
	}
	return out
}

// wantUnfinished wants the dry run to plan what again, saying why, and clean to
// list it with the version.
func (b *bootHost) wantUnfinished(what, version string) {
	b.t.Helper()
	out, err := runBootstrap(b.t)
	if err != nil {
		b.t.Errorf("%v\n%s", err, out)
	}
	line := lineContaining(b.t, out, " "+what+" (")
	if !strings.Contains(line, "→") || !strings.Contains(line, "did not finish") || strings.Contains(line, "already installed") || strings.Contains(line, ": found ") {
		b.t.Errorf("the dry run says %q of an unfinished %s", line, what)
	}
	if out := mustClean(b.t); !strings.Contains(out, "  → "+what+" "+version+"\n") {
		b.t.Errorf("clean does not list %s %s:\n%s", what, version, out)
	}
}

// wantDone wants an --apply that finds nothing to do.
func (b *bootHost) wantDone() {
	b.t.Helper()
	downloads, builds := b.did()
	holds := b.holds
	b.apply()
	b.wantDid(downloads, builds)
	if b.holds != holds {
		b.t.Error("one more --apply still found something to do")
	}
}

// TestBootstrapApplyFinishesACutOffReplacement: by then the pin is met, and the
// version that was replaced is still there.
func TestBootstrapApplyFinishesACutOffReplacement(t *testing.T) {
	for name, broken := range map[string][2]string{
		"killed after the switch":     {"mv", diesAfterMoveTo("/go/current")},
		"killed as the old copy goes": {"rm", `case "$to" in */go/1.27.5) kill -9 "$PPID"; exit 1 ;; esac; exec "$real" "$@"`},
		"the old copy stays":          {"rm", `case "$to" in */go/1.27.5) exit 1 ;; esac; exec "$real" "$@"`},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBootHost(t, "", "gremlins")
			b.publishGo("1.27.5")
			b.publishGo("1.27.6")
			b.apply()
			b.pinGo("1.27.6")
			b.applyFails(broken[0], broken[1])
			if got := b.toolchain("go"); !slices.Equal(got, []string{"1.27.5", "1.27.6", "current"}) {
				t.Fatalf("the toolchain has these copies of go: %v", got)
			}
			if got := b.says("go", "version"); !strings.Contains(got, "go1.27.6 ") {
				t.Fatalf("a run gets %q, want the switch done", got)
			}
			b.wantUnfinished("go", "1.27.6")

			b.apply()
			if got := b.toolchain("go"); !slices.Equal(got, []string{"1.27.6", "current"}) {
				t.Errorf("the toolchain has these copies of go: %v", got)
			}
			b.wantDid(3, 2)
			if got := b.says("gremlins"); !strings.HasSuffix(got, " by go 1.27.6") {
				t.Errorf("gremlins was not built again: %q", got)
			}
			b.wantDone()
		})
	}
}

// TestBootstrapApplyRetiresAnUnfinishedRuntime when the host's own copy meets the
// pin by the next run, whether dross's got as far as being in use or not.
func TestBootstrapApplyRetiresAnUnfinishedRuntime(t *testing.T) {
	for name, tc := range map[string]struct {
		cutOffAt string
		left     []string
	}{
		"in use":     {"/go/current", []string{"1.27.5", "current"}},
		"not in use": {"/manifest", []string{"1.27.5"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBootHost(t, "", "gremlins")
			b.publishGo("1.27.5")
			b.applyFails("mv", diesAfterMoveTo(tc.cutOffAt))
			if got := b.toolchain("go"); !slices.Equal(got, tc.left) {
				t.Fatalf("the toolchain has %v of go, want %v", got, tc.left)
			}
			b.host.Tool(t, "go", b.goProgram("1.27.5"))
			b.wantUnfinished("go", "1.27.5")

			if out := b.apply(); !strings.Contains(out, "removing dross's copy") || !strings.Contains(out, "1 of dross's copies removed") {
				t.Errorf("the report does not name the removal:\n%s", out)
			}
			if got := b.toolchain("go"); got != nil {
				t.Errorf("the toolchain still has %v of go", got)
			}
			if out := mustClean(t); strings.Contains(out, "→ go") {
				t.Errorf("clean still lists go:\n%s", out)
			}
			b.wantDid(1, 1)
			b.wantDone()
		})
	}
}

// TestACutOffRemovalIsNotCalledAnInstall, by bootstrap or by doctor.
func TestACutOffRemovalIsNotCalledAnInstall(t *testing.T) {
	b := newBootHost(t, "", "gremlins")
	b.publishGo("1.27.5")
	b.apply()
	// The pin moves to what the host has itself, so dross's copy is to go.
	b.pinGo("1.27.6")
	b.host.Tool(t, "go", b.goProgram("1.27.6"))
	// The removal moves the copy to old, in staging, and deletes it there.
	b.applyFails("mv", diesAfterMoveTo("old"))
	if got := b.toolchain("go"); got != nil {
		t.Fatalf("the toolchain still has %v of go, want the removal under way", got)
	}
	b.wantUnfinished("go", "1.27.5")

	dry, err := runBootstrap(t)
	if err != nil {
		t.Errorf("%v\n%s", err, dry)
	}
	var doctor string
	doctorIssues(t, &doctor)
	for name, out := range map[string]string{"bootstrap": dry, "doctor": doctor} {
		if line := lineContaining(t, out, "did not finish"); !strings.Contains(line, "go: dross's last change of it did not finish") || strings.Contains(line, "install") {
			t.Errorf("%s says %q of a removal", name, line)
		}
	}

	b.apply()
	b.wantDone()
}

// TestBootstrapApplyFinishesACutOffTool: a first install that was killed once the
// tool could be run is dross's all the same. The next --apply installs it again, at
// what the repo pins and with the runtime it pins by then.
func TestBootstrapApplyFinishesACutOffTool(t *testing.T) {
	const lane = `[[runtime.test_lane]]
name = "docs"
match = ["docs/**"]
command = "markdownlint docs"`
	npmAt := func(b *bootHost, version string) {
		b.publish(toolchain.Node, version, map[string]string{"node": "#!/bin/sh\necho v" + version + "\n", "npm": b.npmProgram(version)})
	}
	type tool struct {
		name, spec, with string
		host             func(t *testing.T) *bootHost
		// movesPin and movesRuntime change what the repo asks for, and return the
		// tool's answer after that.
		movesPin, movesRuntime func(b *bootHost) string
	}
	for _, tl := range []tool{
		{"gremlins", gremlinsPin, " by go 1.27.5", func(t *testing.T) *bootHost {
			b := newBootHost(t, "", "gremlins")
			b.publishGo("1.27.5")
			b.publishGo("1.27.6")
			return b
		}, func(b *bootHost) string {
			mustWrite(b.t, filepath.Join(b.repo, "go.mod"), "module x\n\ngo 1.27.5\n\nrequire github.com/go-gremlins/gremlins v0.7.0\n")
			return "github.com/go-gremlins/gremlins/cmd/gremlins@v0.7.0 by go 1.27.5"
		}, func(b *bootHost) string {
			b.pinGo("1.27.6")
			return gremlinsPin + " by go 1.27.6"
		}},
		{"markdownlint", markdownlintPin, " by node 24.20.0", func(t *testing.T) *bootHost {
			b := newBootHost(t, lane, "no-such-adapter")
			npmAt(b, "24.20.0")
			npmAt(b, "24.21.0")
			return b
		}, func(b *bootHost) string {
			mustWrite(b.t, filepath.Join(b.repo, "package.json"), `{"devDependencies": {"markdownlint-cli": "0.41.0"}}`)
			return "markdownlint-cli@0.41.0 by node 24.20.0"
		}, func(b *bootHost) string {
			mustWrite(b.t, filepath.Join(b.repo, ".nvmrc"), "24.21.0\n")
			return markdownlintPin + " by node 24.21.0"
		}},
	} {
		for name, moves := range map[string]func(b *bootHost) string{
			"nothing moved":     func(*bootHost) string { return tl.spec + tl.with },
			"the pin moved":     tl.movesPin,
			"the runtime moved": tl.movesRuntime,
		} {
			t.Run(tl.name+"/"+name, func(t *testing.T) {
				b := tl.host(t)
				b.applyFails("mv", diesAfterMoveTo("/bin/"+tl.name))
				if got, want := b.says(tl.name), tl.spec+tl.with; got != want {
					t.Fatalf("%s says %q, want %q: it was live", tl.name, got, want)
				}
				_, version, _ := strings.Cut(tl.spec, "@")
				b.wantUnfinished(tl.name, version)

				want := moves(b)
				b.apply()
				if got := b.says(tl.name); got != want {
					t.Errorf("%s says %q, want %q", tl.name, got, want)
				}
				if _, builds := b.did(); builds != 2 {
					t.Errorf("it was installed %d time(s), want 2", builds)
				}
				b.wantDone()
			})
		}
	}
}

// TestBootstrapApplyWithABadChecksum: that install fails and names the archive.
// What needs it is not attempted, what does not is still installed, and the next
// dry run plans the same.
func TestBootstrapApplyWithABadChecksum(t *testing.T) {
	b := newBootHost(t, "", "gremlins", "stryker")
	b.publishGo("1.27.5")
	b.publishNode("24.20.0")
	b.releases[0].Sum = strings.Repeat("0", 64)
	before, err := runBootstrap(t)
	if err != nil {
		t.Fatalf("%v\n%s", err, before)
	}

	out, err := runBootstrap(t, "--apply")
	var code *ExitCodeError
	if !errors.As(err, &code) || code.Code != 1 {
		t.Errorf("err = %v, want exit 1", err)
	}
	for _, want := range []string{
		"✗ the checksum of go-1.27.5.tar.gz is not the one its publisher lists",
		"gremlins (gremlins) not attempted — it needs go first",
		"1 installed, 0 refused, 1 failed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q from:\n%s", want, out)
		}
	}
	b.wantDid(2, 0)
	if got := b.says("node", "--version"); got != "v24.20.0" {
		t.Errorf("a run gets node %s, want 24.20.0", got)
	}

	after, err := runBootstrap(t)
	if err != nil {
		t.Errorf("%v\n%s", err, after)
	}
	for _, step := range []string{" go (", " gremlins ("} {
		if got, want := lineContaining(t, after, step), lineContaining(t, before, step); got != want {
			t.Errorf("the next dry run says %q, want %q as before", got, want)
		}
	}
}

// TestBootstrapApplyShowsWhyAToolDidNotInstall: the reason in the report, and what
// the installer printed on stderr.
func TestBootstrapApplyShowsWhyAToolDidNotInstall(t *testing.T) {
	b := newBootHost(t, "", "gremlins")
	b.publishGo("1.27.5")
	mustWrite(t, filepath.Join(b.host.Root, "nobuild"), "")
	var stderr strings.Builder
	orig := installStderr
	t.Cleanup(func() { installStderr = orig })
	installStderr = &stderr

	out, err := runBootstrap(t, "--apply")
	if err == nil || !strings.Contains(out, "✗ could not install gremlins v0.6.0") || !strings.Contains(out, "1 installed, 0 refused, 1 failed") {
		t.Errorf("err = %v:\n%s", err, out)
	}
	if !strings.Contains(stderr.String(), "x.go:1: does not build") || strings.Contains(stderr.String(), changeReason) {
		t.Errorf("stderr holds %q, want the installer's words and no reason of dross's", stderr.String())
	}
}

// echoToolLine is an install line that puts a tool called name in $GOBIN, which says
// what it is given. A copy of /bin/echo would not do: where coreutils is one program,
// as on Ubuntu 26.04, a copy under another name refuses to run, and macOS kills it.
// It has no single quote, so it fits a TOML literal string.
func echoToolLine(name string) string {
	return `{ echo "#!/bin/sh"; echo "echo \"\$@\""; } > "$GOBIN/` + name + `" && chmod +x "$GOBIN/` + name + `"`
}

func TestBootstrapApplyRunsATrustedLine(t *testing.T) {
	line := echoToolLine("bespoke")
	lane := `[[runtime.test_lane]]
name = "x"
match = ["x/**"]
command = "bespoke test"
install = '` + line + `'`
	b := newBootHost(t, lane, "no-such-adapter")
	// The probe makes do without a workdir only when it also asks for a runtime.
	if err := os.MkdirAll(b.tgt.Workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := runBootstrap(t, "--apply"); err == nil || !strings.Contains(out, "dross trust --lane-install x") || b.holds != 0 {
		t.Errorf("a line nobody trusts (%v, %d lock(s) taken):\n%s", err, b.holds, out)
	}
	mustGrantLaneInstall(t, "x")
	b.apply()
	if got := b.says("bespoke", "it", "runs"); got != "it runs" {
		t.Errorf("the lane's tool says %q", got)
	}
	in, err := remote.ListToolchain(b.tgt)
	if err != nil {
		t.Fatal(err)
	}
	want := remote.Installed{Kind: remote.InstalledLine, Name: "x", Spec: line}
	if !slices.Contains(in.Installed, want) {
		t.Errorf("the host's record holds %+v, want the line of lane x", in.Installed)
	}
}

// TestBootstrapApplyRefusesAHostInUse, whether the run there has the host lock or
// runs alongside whoever does. A dry run still answers.
func TestBootstrapApplyRefusesAHostInUse(t *testing.T) {
	for name, start := range map[string]func(remote.Target, remote.HoldEvents) (*remote.Hold, error){
		"a leg with the lock": remote.Acquire,
		"a suite without it":  remote.Register,
	} {
		t.Run(name, func(t *testing.T) {
			b := newBootHost(t, "", "gremlins")
			b.host.NeedFlock(t)
			b.publishGo("1.27.5")
			if err := os.MkdirAll(b.tgt.Workdir, 0o755); err != nil {
				t.Fatal(err)
			}
			run := b.tgt
			run.Lock.Holder = remote.Holder{Project: "other", RunID: "leg-7"}
			hold, err := start(run, remote.HoldEvents{})
			if err != nil {
				t.Fatal(err)
			}
			if out, err := runBootstrap(t); err != nil || !strings.Contains(out, "would install 1.27.5") {
				t.Errorf("the dry run beside a run: %v\n%s", err, out)
			}
			out, err := runBootstrap(t, "--apply")
			var code *ExitCodeError
			if !errors.As(err, &code) || code.Code != 1 || !strings.Contains(out, "leg-7") {
				t.Errorf("err = %v, want exit 1 and the run's name in:\n%s", err, out)
			}
			b.wantDid(0, 0)
			if err := hold.Release(); err != nil {
				t.Fatal(err)
			}

			b.apply()
			b.wantDid(1, 1)
			// And it has let go of the host.
			if hold, err = remote.Acquire(run, remote.HoldEvents{}); err != nil {
				t.Fatalf("the host lock is still held: %v", err)
			}
			if err := hold.Release(); err != nil {
				t.Error(err)
			}
		})
	}
}

// holdUnrecorded takes the host lock as a run called leg-7 that has not written its
// record yet. The record is there from the first time a refusal waits for it.
func (b *bootHost) holdUnrecorded() (release func()) {
	b.t.Helper()
	b.host.NeedFlock(b.t)
	release = holdLock(b.t, remote.HostLockPath)
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		b.t.Fatal(err)
	}
	rec := filepath.Join(b.host.Root, "record")
	mustWrite(b.t, rec, fmt.Sprintf("project=other\nphase=\nrun=leg-7\npid=%d\nuser=u\nsince=%d\n", os.Getpid(), time.Now().Unix()))
	// The holder itself sleeps too, for another length of time.
	b.host.Tool(b.t, "sleep", "#!/bin/sh\n[ \"$1\" = 0.2 ] && cat '"+rec+"' > '"+remote.HostLockPath+"'\nexec '"+sleep+"' \"$@\"\n")
	return release
}

// TestBootstrapApplyNamesARunThatHasJustTakenTheHost, whose record lands after the
// lock is found held.
func TestBootstrapApplyNamesARunThatHasJustTakenTheHost(t *testing.T) {
	b := newBootHost(t, "", "gremlins")
	b.publishGo("1.27.5")
	if err := os.MkdirAll(b.tgt.Workdir, 0o755); err != nil {
		t.Fatal(err)
	}
	release := b.holdUnrecorded()
	out, err := runBootstrap(t, "--apply")
	wantExit1(t, err, out)
	if !strings.Contains(out, "other run leg-7 ") {
		t.Errorf("the run is not named:\n%s", out)
	}
	b.wantDid(0, 0)
	release()
	b.apply()
	b.wantDid(1, 1)
}

// TestBootstrapApplyPlansUnderTheLock: what changed since the first look counts.
func TestBootstrapApplyPlansUnderTheLock(t *testing.T) {
	t.Run("the pin", func(t *testing.T) {
		b := newBootHost(t, "", "gremlins")
		b.publishGo("1.27.5")
		b.publishGo("1.27.6")
		b.beforeHold = func() { b.pinGo("1.27.6") }
		if out := b.apply(); strings.Contains(out, "1.27.5") {
			t.Errorf("the plan that was carried out is the first one:\n%s", out)
		}
		b.wantDid(1, 1)
		if got := b.says("go", "version"); !strings.Contains(got, "go1.27.6 ") {
			t.Errorf("a run gets %q, want 1.27.6", got)
		}
	})
	t.Run("the host", func(t *testing.T) {
		b := newBootHost(t, "", "gremlins")
		b.publishGo("1.27.5")
		b.beforeHold = func() { b.host.Tool(t, "go", b.goProgram("1.27.5")) }
		out := b.apply()
		b.wantDid(0, 1)
		if line := lineContaining(t, out, " go ("); !strings.Contains(line, "already installed") {
			t.Errorf("the report says %q of a go that is there by now", line)
		}
	})
}

func TestBootstrapApplyStopsWhenTheLockIsLost(t *testing.T) {
	bootstrapFixture(t, "gremlins", "stryker")
	probeMissing(t, "go", "gremlins", "node", "npx")
	rec := &execRecorder{}
	rec.fail = func(bootstrapStep) error { rec.hold.lost = true; return nil }
	rec.install(t)

	out, err := runBootstrap(t, "--apply")
	if err == nil || !strings.Contains(out, "the host lock was lost") || !strings.Contains(out, "1 installed, 0 refused, 1 failed") {
		t.Errorf("err = %v:\n%s", err, out)
	}
	if len(rec.argvs) != 1 {
		t.Errorf("ran %v, want the first step alone", rec.argvs)
	}
	if rec.hold.released != 1 {
		t.Errorf("the lock was released %d time(s)", rec.hold.released)
	}
}

func TestBootstrapApplyReleasesTheLockHoweverItEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		stepErr, secondLook error
	}{
		"done":                   {},
		"a step fails":           {stepErr: errors.New("no")},
		"the second look fails":  {secondLook: remote.Classify("ssh", "helicon", 255)},
		"the second look is bad": {secondLook: remote.Classify("ssh", "helicon", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			bootstrapFixture(t, "gremlins")
			rec := &execRecorder{err: tc.stepErr}
			rec.install(t)
			fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
				if rec.hold.taken > 0 && tc.secondLook != nil {
					return remote.Readiness{}, tc.secondLook
				}
				return remote.Readiness{Missing: []string{"gremlins"}}, nil
			})
			out, err := runBootstrap(t, "--apply")
			if failed := tc.stepErr != nil || tc.secondLook != nil; (err != nil) != failed {
				t.Errorf("err = %v:\n%s", err, out)
			}
			if tc.secondLook != nil && (len(rec.argvs) != 0 || !strings.Contains(out, "nothing was changed")) {
				t.Errorf("ran %v without a plan made under the lock:\n%s", rec.argvs, out)
			}
			if rec.hold.taken != 1 || rec.hold.released != 1 {
				t.Errorf("the lock was taken %d and released %d time(s)", rec.hold.taken, rec.hold.released)
			}
		})
	}
}

// TestEveryInstallingLineShowsItsVersionAndWhoChoseIt, in a dry run and as it
// installs, for every tool with a built-in recipe.
func TestEveryInstallingLineShowsItsVersionAndWhoChoseIt(t *testing.T) {
	tools := []string{"gremlins"}
	var lanes strings.Builder
	for tool, r := range laneInstallRecipes {
		if r.argv != nil {
			tools = append(tools, tool)
			fmt.Fprintf(&lanes, "[[runtime.test_lane]]\nname = \"l-%s\"\nmatch = [\"%s/**\"]\ncommand = \"%s x\"\n\n", tool, tool, tool)
		}
	}
	root := bootstrapLaneFixture(t, lanes.String(), "gremlins")
	mustWrite(t, filepath.Join(filepath.Dir(root), "package.json"), `{"packageManager": "pnpm@9.1.0"}`)
	probeMissing(t, append([]string{"go", "node"}, tools...)...)
	rec := &execRecorder{}
	rec.install(t)

	tool := regexp.MustCompile(`install.*: .*@(v?\d+\.\d+\.\d+) — (v?\d+\.\d+\.\d+), (the version dross ships|pinned by package\.json)$`)
	for _, args := range [][]string{nil, {"--apply"}} {
		out, err := runBootstrap(t, args...)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		for _, name := range tools {
			line := lineContaining(t, out, "→ "+name+" (")
			m := tool.FindStringSubmatch(line)
			if m == nil || m[1] != m[2] {
				t.Errorf("%v: no version, or not who chose it: %q", args, line)
				continue
			}
			if byRepo := strings.HasPrefix(m[3], "pinned"); byRepo != (name == "pnpm") {
				t.Errorf("%v: %q names the wrong side", args, line)
			}
		}
		for name, want := range map[string]string{"go": " 1.27.5 — go: not on the host, go.mod pins 1.27.5", "node": " 24.20.0 — node: not on the host, .nvmrc pins 24"} {
			if line := lineContaining(t, out, "→ "+name+" ("); !strings.HasSuffix(line, want) {
				t.Errorf("%v: %q, want it to end in %q", args, line, want)
			}
		}
	}
}

// TestBootstrapMismatchIsExactlyTheVerdicts is doctor's test of that name for the
// dry run: over every combination of copies.
func TestBootstrapMismatchIsExactlyTheVerdicts(t *testing.T) {
	adapters := map[toolchain.Runtime]string{toolchain.Go: "gremlins", toolchain.Node: "stryker", toolchain.Dotnet: "stryker-net"}
	for _, p := range pinnedRuntimes {
		bootstrapFixture(t, adapters[p.rt])
		copies := map[string]remote.RuntimeCopy{"none": {}, "matching": has(p.match), "other": has(p.other), "unreadable": has()}
		for hostName, host := range copies {
			for drossName, dross := range copies {
				t.Run(string(p.rt)+"/host "+hostName+", dross's "+drossName, func(t *testing.T) {
					fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
						return remote.Readiness{Runtimes: []remote.RuntimeStatus{{Name: string(p.rt), Host: host, Dross: dross}}}, nil
					})
					v := verdictOn(t, p.repo(t), p.rt, host, dross)
					out, err := runBootstrap(t)
					if err != nil {
						t.Fatalf("%v\n%s", err, out)
					}
					line := lineContaining(t, out, " "+string(p.rt)+" (")
					if got := strings.Contains(line, ": found "); got != v.Mismatch() {
						t.Errorf("prints a mismatch: %t, the verdict (%s) says %t: %q", got, v, v.Mismatch(), line)
					}
					if got := strings.Contains(line, "already installed"); got != (v.Action == runtimeMatch) {
						t.Errorf("action %s reads as %q", v.Action, line)
					}
				})
			}
		}
	}
}

// TestPlanRecordsTheRuntimeAToolIsBuiltWith: the version there will be once the
// runtime's own step is done, which is what the next plan compares.
func TestPlanRecordsTheRuntimeAToolIsBuiltWith(t *testing.T) {
	none := remote.RuntimeCopy{}
	for _, tc := range []struct {
		name        string
		pinned      bool
		host, dross remote.RuntimeCopy
		want        string // empty for a refusal
	}{
		{"installed first", true, has("1.24.1"), none, "1.27.5"},
		{"dross's copy", true, has("1.24.1"), has("1.27.5"), "1.27.5"},
		{"dross's copy gives way to the host's", true, has("1.27.5"), has("1.24.1"), "1.27.5"},
		{"not pinned", false, has("1.24.1"), none, "1.24.1"},
		{"not pinned, and it does not say", false, has(), none, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := bootstrapFixture(t, "gremlins")
			if !tc.pinned {
				unpin(t, root, "go.mod")
			}
			steps, err := planRemoteBootstrap(context.Background(), root, bootstrapProject("gremlins"), remote.Readiness{
				Missing:  []string{"gremlins"},
				Runtimes: []remote.RuntimeStatus{{Name: "go", Host: tc.host, Dross: tc.dross}},
			})
			if err != nil {
				t.Fatal(err)
			}
			s, _ := stepFor(steps, "gremlins")
			if tc.want == "" {
				if s.changes() || !strings.Contains(s.Refusal, "does not say which version") {
					t.Errorf("got %+v, want a refusal", s)
				}
				return
			}
			want := remote.ToolInstall{Name: "gremlins", Version: "v0.6.0", Runtime: "go", With: tc.want, Spec: gremlinsPin}
			if s.Package == nil || *s.Package != want {
				t.Errorf("got %+v, want to install %+v", s.Package, want)
			}
		})
	}
}
