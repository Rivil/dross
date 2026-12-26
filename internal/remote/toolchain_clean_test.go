package remote_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/remote"
)

func (l *legs) list() remote.ToolchainContents {
	l.t.Helper()
	c, err := remote.ListToolchain(l.tgt)
	if err != nil {
		l.t.Fatalf("ListToolchain = %v", err)
	}
	if c.Dir != l.toolchain() {
		l.t.Errorf("the listing is of %s, want %s", c.Dir, l.toolchain())
	}
	return c
}

func (l *legs) wantListing(installed []remote.Installed, leftover ...string) {
	l.t.Helper()
	c := l.list()
	if !c.Present || !reflect.DeepEqual(c.Installed, installed) || !reflect.DeepEqual(c.Leftover, leftover) {
		l.t.Errorf("the listing is\n%+v\nwant installed %+v\nand leftover %q", c, installed, leftover)
	}
}

func (l *legs) remove() { l.t.Helper(); l.do(remote.RemoveToolchainScript(l.tgt)) }

// removeRefused wants the removal to fail with a reason that holds why.
func (l *legs) removeRefused(why string) {
	l.t.Helper()
	out, err := l.try(remote.RemoveToolchainScript(l.tgt))
	if !errors.Is(err, remote.ErrRemoteCommand) || !strings.HasPrefix(out, "toolchain: ") || !strings.Contains(out, why) {
		l.t.Errorf("the removal = %q, %v; want a refusal that says %q", out, err, why)
	}
}

func (l *legs) wantGone() {
	l.t.Helper()
	if l.exists(l.toolchain()) {
		l.t.Errorf("%s is still there", l.toolchain())
	}
	if c := l.list(); c.Present || c.Installed != nil || c.Leftover != nil {
		l.t.Errorf("the listing is %+v, want an empty one", c)
	}
}

var (
	goRow   = remote.Installed{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5", Spec: "https://dl.example/go.tar.gz"}
	toolRow = remote.Installed{Kind: remote.InstalledTool, Name: "staticcheck", Version: "0.8.2", Spec: "x/staticcheck@v0.8.2", With: "1.27.5"}
	lineRow = remote.Installed{Kind: remote.InstalledLine, Name: "lint", Spec: "npm i -g x &&\n\techo \"$(x)\""}
)

// fill puts a runtime, a tool and what a lane's line left into the toolchain.
func (l *legs) fill() []remote.Installed {
	l.t.Helper()
	l.runtime("go", "1.27.5")
	l.program("bin/staticcheck", "tool\n")
	l.program("npm/bin/x", "x\n")
	rows := []remote.Installed{goRow, toolRow, lineRow}
	for _, row := range rows {
		l.put(row)
	}
	return rows
}

// TestRemovalTakesTheToolchainAndNothingElse.
func TestRemovalTakesTheToolchainAndNothingElse(t *testing.T) {
	l := newToolchainHost(t)
	home := filepath.Join(l.host.Root, "home")
	l.write(home, "go/bin/staticcheck", "the user's own")
	t.Setenv("HOME", home)
	l.shared()
	l.write(l.run("r-1"), "exit", "0\n")
	beside := filepath.Join(filepath.Dir(l.toolchain()), "other.toolchain")
	l.write(beside, "manifest", "another grant's")
	rows := l.fill()

	keep := []string{home, l.tgt.Workdir, beside, l.host.Bin}
	before := map[string]map[string]string{}
	for _, dir := range keep {
		before[dir] = l.snapshotLinks(dir)
	}
	toolchain := l.snapshotLinks(l.toolchain())
	l.wantListing(rows)
	if got := l.snapshotLinks(l.toolchain()); !reflect.DeepEqual(got, toolchain) {
		t.Errorf("listing changed the toolchain:\n%v\nwant\n%v", got, toolchain)
	}

	l.remove()
	l.wantGone()
	l.remove()
	for _, dir := range keep {
		if got := l.snapshotLinks(dir); !reflect.DeepEqual(got, before[dir]) {
			t.Errorf("%s is now\n%v\nwant\n%v", dir, got, before[dir])
		}
	}
	if got := execOn(t, l.tgt, "go", "version"); !strings.HasPrefix(got, "host-go ") {
		t.Errorf("a run gets %q, want the host's go", got)
	}
}

// TestARemovalCutOffIsFinishedByTheNext: whenever it is killed, the manifest
// still names everything, and a run gets a whole runtime or the host's.
func TestARemovalCutOffIsFinishedByTheNext(t *testing.T) {
	for name, stub := range map[string][2]string{
		"before the first rename": {"mv", dies},
		"after the runtime went":  {"mv", `"$real" "$@"; case "$*" in */go\ *) ` + dies + `;; esac` + "\n"},
		"before the deletion":     {"rm", `for to; do :; done; if [ -e "$to/go" ]; then ` + dies + `fi; exec "$real" "$@"` + "\n"},
		"during the deletion":     {"rm", `for to; do :; done; if [ -e "$to/go" ]; then "$real" -rf "$to/go/1.27.5"; ` + dies + `fi; exec "$real" "$@"` + "\n"},
		"after the deletion":      {"rm", `for to; do :; done; "$real" "$@"; case "$to" in */staging) [ -e "$to/../go" ] || ` + `{ ` + dies + `} ;; esac` + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newToolchainHost(t)
			rows := l.fill()
			path := os.Getenv("PATH")
			l.stub(stub[0], stub[1])
			if out, err := l.try(remote.RemoveToolchainScript(l.tgt)); err == nil {
				t.Fatalf("the removal was not killed: %q", out)
			}
			t.Setenv("PATH", path)

			if c := l.list(); !reflect.DeepEqual(c.Installed, rows) {
				t.Errorf("the listing has %+v, want every row", c.Installed)
			}
			if got := execOn(t, l.tgt, "go", "version"); !strings.HasPrefix(got, "1.27.5 ") && !strings.HasPrefix(got, "host-go ") {
				t.Errorf("a run gets %q", got)
			}
			l.remove()
			l.wantGone()
		})
	}
}

// TestLeftoversAreListedAndRemoved: what is there without a row in the manifest.
func TestLeftoversAreListedAndRemoved(t *testing.T) {
	l := newToolchainHost(t)
	l.runtime("go", "1.27.5")
	l.put(goRow)
	l.wantListing([]remote.Installed{goRow})

	l.write(l.toolchain(), "go/1.27.4/bin/go", "replaced")
	l.write(l.toolchain(), "node/24.21.0/bin/node", "never recorded")
	l.write(l.toolchain(), "staging/archive", "half")
	l.write(l.toolchain(), "bin/x", "no tool is recorded")
	l.write(l.toolchain(), "manifest.tmp", "cut off")
	l.write(l.toolchain(), ".hidden", "")
	l.write(l.toolchain(), "two\nlines", "")
	l.wantListing([]remote.Installed{goRow},
		"bin", "go/1.27.4", "manifest.tmp", "node/24.21.0", "staging", `$'two\nlines'`, ".hidden")
	l.remove()
	l.wantGone()

	// A crashed first install, with no manifest at all.
	l.write(l.toolchain(), "staging/archive", "half")
	l.wantListing(nil, "staging")
	l.remove()
	l.wantGone()
}

func TestOnlyADirectoryOfItsOwnIsRemoved(t *testing.T) {
	l := newToolchainHost(t)
	target := filepath.Join(l.host.Root, "elsewhere")
	l.write(target, "staging/precious", "the user's")
	l.write(target, "manifest", "the user's")
	before := l.snapshotLinks(target)
	if err := os.MkdirAll(filepath.Dir(l.toolchain()), 0o755); err != nil {
		t.Fatal(err)
	}
	listRefused := func(why string) {
		t.Helper()
		if c, err := remote.ListToolchain(l.tgt); !errors.Is(err, remote.ErrUnsafeTarget) || !strings.Contains(err.Error(), why) || c.Present {
			t.Errorf("ListToolchain = %+v, %v; want it refused: %s", c, err, why)
		}
	}
	if err := os.Symlink(target, l.toolchain()); err != nil {
		t.Fatal(err)
	}
	listRefused("symbolic link")
	l.removeRefused(l.toolchain() + " is a symbolic link")
	if got := l.snapshotLinks(target); !reflect.DeepEqual(got, before) || !l.exists(l.toolchain()) {
		t.Errorf("the link's target is now\n%v\nwant\n%v", got, before)
	}

	// A link inside is only a link.
	if err := os.Remove(l.toolchain()); err != nil {
		t.Fatal(err)
	}
	l.write(l.toolchain(), "bin/x", "x")
	for _, rel := range []string{"npm", "bin/away", "staging"} {
		if err := os.Symlink(target, filepath.Join(l.toolchain(), rel)); err != nil {
			t.Fatal(err)
		}
	}
	l.remove()
	l.wantGone()
	if got := l.snapshotLinks(target); !reflect.DeepEqual(got, before) {
		t.Errorf("the target of a link inside is now\n%v\nwant\n%v", got, before)
	}

	if err := os.WriteFile(l.toolchain(), []byte("a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	listRefused("not a directory")
	l.removeRefused(l.toolchain() + " is not a directory")
	if !l.exists(l.toolchain()) {
		t.Error("a file dross did not write is gone")
	}
}

func TestReadOnlyDirectoriesAreRemoved(t *testing.T) {
	l := newToolchainHost(t)
	rows := l.fill()
	mod := filepath.Join(l.toolchain(), "bin", "mod", "x@v1")
	l.write(mod, "x.go", "package x")
	for _, dir := range []string{mod, filepath.Dir(mod)} {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	// Until it can be made writable. A stub, because root removes anything.
	path := os.Getenv("PATH")
	l.stub("rm", `for to; do :; done
if [ -e "$to/bin/mod" ]; then echo "rm: cannot remove '$to/bin/mod/x@v1/x.go': Permission denied" >&2; echo more >&2; exit 1; fi
exec "$real" "$@"
`)
	l.removeRefused("could not remove the toolchain: rm: cannot remove '" + l.toolchain() + "/staging/bin/mod/x@v1/x.go': Permission denied\n")
	if c := l.list(); !reflect.DeepEqual(c.Installed, rows) {
		t.Errorf("the listing has %+v, want every row", c.Installed)
	}
	t.Setenv("PATH", path)
	l.remove()
	l.wantGone()
}

func TestRemovalWaitsForNoRun(t *testing.T) {
	l := newUse(t)
	rows := l.fill()
	before := l.snapshotLinks(l.toolchain())
	h := l.acquire(l.as("t-7"))
	l.removeRefused(inProgress("t-7"))
	if got := l.snapshotLinks(l.toolchain()); !reflect.DeepEqual(got, before) {
		t.Errorf("the toolchain is now\n%v\nwant\n%v", got, before)
	}
	l.wantListing(rows)
	l.release(h)
	l.remove()
	l.wantGone()
}

func TestAManifestThatCannotBeReadIsNotAnEmptyOne(t *testing.T) {
	l := newToolchainHost(t)
	if err := os.MkdirAll(filepath.Join(l.toolchain(), "manifest"), 0o755); err != nil {
		t.Fatal(err)
	}
	if c, err := remote.ListToolchain(l.tgt); !errors.Is(err, remote.ErrRemoteCommand) {
		t.Errorf("ListToolchain = %+v, %v; want it to fail", c, err)
	}
}

func TestNoToolchainBesideTheRoot(t *testing.T) {
	tgt := remote.Target{Host: "h", Workdir: "/"}
	if script, err := remote.RemoveToolchainScript(tgt); err == nil {
		t.Errorf("a removal beside /: %q", script)
	}
	if _, err := remote.ListToolchain(tgt); err == nil {
		t.Error("a listing beside /")
	}
}
