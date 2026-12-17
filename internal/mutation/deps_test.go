package mutation

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/remotetest"
)

// c-12 for a Node leg: an install is made once for a lockfile, and what every leg
// after it measures is the same as if it had installed. The legs here run the real
// scripts on a fake host, with package managers that count their installs.

// depsLegs is fakeLegs for the Stryker adapter.
type depsLegs struct {
	*fakeLegs
	pm      string
	workdir string
	runs    int
}

// installOne is an install of one package, for the tool's directory.
const installOne = `mkdir -p node_modules/a && echo dep > node_modules/a/index.js`

func newDepsLegs(t *testing.T) *depsLegs {
	t.Helper()
	d := &depsLegs{fakeLegs: newFakeLegs(t), pm: "pnpm"}
	d.write(d.src, "package.json", `{"name":"app"}`)
	d.write(d.src, "pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
	d.write(d.src, ".gitignore", "node_modules/\n.svelte-kit/\n")
	d.write(d.host.Root, "payload", strykerPayload)
	d.write(d.host.Root, "node-version", "v22.0.0\n")
	d.host.Tool(t, "node", "#!/bin/sh\ncat '"+d.file("node-version")+"'\n")
	// What each says when asked whether it runs scripts.
	d.write(d.host.Root, "config-npm", "false\n")
	d.write(d.host.Root, "config-pnpm", "{\n  \"registry\": \"https://registry.npmjs.org/\"\n}\n")
	d.write(d.host.Root, "config-yarn", "true\n")
	d.install(installOne)
	d.tool(`cat node_modules/a/index.js > '` + d.file("dep") + `'`)
	return d
}

// install is what every package manager does when asked to install. It notes where
// it ran, and whether the dependencies were there before it did.
//
// Asked about its settings it answers with a file, and fails when that is gone; its
// version is the file pm-version's. Asked to rebuild, it notes which packages and
// runs the script rebuild.sh.
func (d *depsLegs) install(body string) {
	d.t.Helper()
	d.write(d.host.Root, "pm-version", "9.9.9\n")
	for pm := range nodeRestores {
		d.host.Tool(d.t, pm, `#!/bin/sh
case "$1" in
--version) cat '`+d.file("pm-version")+`' ;;
config)
case "`+pm+` $2 $3" in
'npm get ignore-scripts'|'pnpm list --json'|'yarn get enableScripts') cat '`+d.file("config-"+pm)+`' ;;
*) exit 64 ;;
esac ;;
rebuild)
shift
echo "$@" >> '`+d.file("rebuilds")+`'
. '`+d.file("rebuild.sh")+`' ;;
install|ci)
if [ -e node_modules ]; then pwd >> '`+d.file("dirty")+`'; fi
pwd >> '`+d.file("installs")+`'
`+body+`
;;
*) exit 64 ;;
esac
`)
	}
}

func (d *depsLegs) remove(p string) {
	d.t.Helper()
	if err := os.Remove(p); err != nil {
		d.t.Fatal(err)
	}
}

// tool is what the fake Stryker does before it writes its report.
func (d *depsLegs) tool(body string) {
	d.t.Helper()
	d.host.Tool(d.t, "npx", `#!/bin/sh
pwd > '`+d.file("ran-in")+`'
`+body+`
cat '`+d.file("payload")+`' > reports/mutation/mutation.json
`)
}

// leg runs one leg, under a run id of its own, and returns what it printed.
func (d *depsLegs) leg() (string, error) {
	d.t.Helper()
	d.runs++
	d.tgt.Lock.Holder.RunID = fmt.Sprintf("r-%d", d.runs)
	s := &Stryker{ProjectRoot: d.src, Workdir: d.workdir, PackageManager: d.pm, Remote: d.tgt}
	out, _, err := captureStderr(d.t, func() (*Report, error) {
		return s.Run([]string{path.Join(d.workdir, "src/a.ts")})
	})
	d.wantNoTree()
	if got := d.lines("dirty"); len(got) != 0 {
		d.t.Errorf("leg %d installed over what was in %v", d.runs, got)
	}
	return out, err
}

func (d *depsLegs) mustLeg() string {
	d.t.Helper()
	out, err := d.leg()
	if err != nil {
		d.t.Fatalf("leg %d: %v\n%s", d.runs, err, out)
	}
	return out
}

// tree is the last leg's.
func (d *depsLegs) tree() string {
	return filepath.Join(d.runsRoot(), fmt.Sprintf("r-%d-stryker", d.runs), "tree")
}

func (d *depsLegs) deps() string { return filepath.Join(d.runsRoot(), "deps") }

// lines is a file on the host that a fake tool appends to, none when there is none.
func (d *depsLegs) lines(name string) []string {
	d.t.Helper()
	b, err := os.ReadFile(d.file(name))
	if err != nil && !os.IsNotExist(err) {
		d.t.Fatal(err)
	}
	return strings.Fields(string(b))
}

func (d *depsLegs) wantInstalls(n int) {
	d.t.Helper()
	if got := d.lines("installs"); len(got) != n {
		d.t.Errorf("after leg %d there were %d installs, want %d: %v", d.runs, len(got), n, got)
	}
}

// onHost runs a script there, as a leg would.
func (d *depsLegs) onHost(script string, err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
	argv, err := remote.SSHArgs(*d.tgt)
	if err != nil {
		d.t.Fatal(err)
	}
	if out, err := prodLauncherCommand(argv, script).CombinedOutput(); err != nil {
		d.t.Fatalf("%v\n%s", err, out)
	}
}

func TestUnchangedLockfileInstallsOnce(t *testing.T) {
	d := newDepsLegs(t)
	d.mustLeg()
	d.wantInstalls(1)
	first := d.tree()

	// What else uses this workdir in the meantime: a suite, and a detached Go leg.
	suite := t.TempDir()
	d.write(suite, "a/x.go", "package a // THE_SUITES\n")
	d.suiteSync(suite)
	other := *d.tgt
	other.Lock.Holder.RunID = "r-90"
	d.onHost(remote.PrepareTreeScript(other, "r-90", remote.DetachedLeg))
	d.onHost(remote.RefreshSeedScript(other, "r-90"))
	d.onHost(remote.DropScript(other, "r-90"))

	d.write(d.host.Root, "dep", "")
	d.mustLeg()
	d.wantInstalls(1)
	if d.tree() == first {
		t.Fatal("both legs had one tree, so the second one proves nothing")
	}
	if got := strings.TrimSpace(d.read(d.file("ran-in"))); got != d.tree() {
		t.Errorf("the tool ran in %s, want %s", got, d.tree())
	}
	if got := d.read(d.file("dep")); got != "dep\n" {
		t.Errorf("the second leg's dependency reads %q", got)
	}
}

// TestWhatReinstalls changes one thing between two legs.
func TestWhatReinstalls(t *testing.T) {
	edit := func(rel, body string) func(*depsLegs) {
		return func(d *depsLegs) { d.write(d.src, rel, body) }
	}
	nothing := func(*depsLegs) {}
	for _, tc := range []struct {
		name          string
		setup, change func(*depsLegs)
		installs      int
	}{
		{"nothing", nothing, nothing, 1},
		{"package.json's scripts", nothing, edit("package.json", `{"name":"app","scripts":{"test":"true"}}`), 1},
		{"a source file", nothing, edit("src/a.ts", "export {}\n"), 1},
		{"the lockfile", nothing, edit("pnpm-lock.yaml", "lockfileVersion: '9.1'\n"), 2},
		{"the package manager", edit("package-lock.json", "{}"), func(d *depsLegs) { d.pm = "npm" }, 2},
		{"the node version", nothing, func(d *depsLegs) { d.write(d.host.Root, "node-version", "v24.0.0\n") }, 2},
		{"the package manager's version", nothing, func(d *depsLegs) { d.write(d.host.Root, "pm-version", "10.0.0\n") }, 2},
		{"the package manager's settings", nothing, edit(".npmrc", "node-linker=hoisted\n"), 2},
		// The rest of package.json, which is compared once the copy is there.
		{"package.json's version", nothing, edit("package.json", `{"name":"app","version":"2.0.0"}`), 1},
		{"a dependency in package.json", nothing, edit("package.json", `{"name":"app","dependencies":{"a":"1"}}`), 2},
		{"an install setting in package.json", nothing, edit("package.json", `{"name":"app","pnpm":{"onlyBuiltDependencies":["a"]}}`), 2},
		// What is never kept.
		{"nothing, with no lockfile", func(d *depsLegs) { d.remove(filepath.Join(d.src, "pnpm-lock.yaml")) }, nothing, 2},
		{"nothing, with yarn classic", func(d *depsLegs) {
			d.pm = "yarn"
			d.write(d.src, "yarn.lock", "# yarn lockfile v1\n\na@1:\n  version \"1.0.0\"\n")
		}, nothing, 2},
		{"nothing, with bun", func(d *depsLegs) {
			d.pm = "bun"
			d.write(d.src, "bun.lock", "{\n}\n")
		}, nothing, 2},
		{"nothing, with a package.json that is not read", edit("package.json", `{"scripts":[]}`), nothing, 2},
		{"nothing, with a lockfile that is not pushed", edit(".gitignore", "node_modules/\npnpm-lock.yaml\n"), nothing, 2},
		{"nothing, with a package copied from a directory", edit("pnpm-lock.yaml",
			"packages:\n  b@file:packages/b:\n    resolution: {directory: packages/b, type: directory}\n"), nothing, 2},
		{"nothing, with an addon of its own", edit("binding.gyp", "{}"), nothing, 2},
		{"nothing, with an install that puts nothing in the tree", func(d *depsLegs) {
			d.install("true")
			d.tool("true")
		}, nothing, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDepsLegs(t)
			tc.setup(d)
			d.mustLeg()
			d.wantInstalls(1)
			tc.change(d)
			d.mustLeg()
			d.wantInstalls(tc.installs)
		})
	}
}

// TestLockfileIsFoundUpwards: for a tool in web/, the nearest lockfile is the one
// its install goes by.
func TestLockfileIsFoundUpwards(t *testing.T) {
	for _, tc := range []struct {
		name            string
		lockfile, other string
		// otherCounts is whether editing other reinstalls: it does when it is the
		// nearer of the two, having just appeared.
		otherCounts bool
	}{
		{"at the repo root", "pnpm-lock.yaml", "web/pnpm-lock.yaml", true},
		{"in web", "web/pnpm-lock.yaml", "pnpm-lock.yaml", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDepsLegs(t)
			d.workdir = "web"
			if err := os.Remove(filepath.Join(d.src, "pnpm-lock.yaml")); err != nil {
				t.Fatal(err)
			}
			d.write(d.src, "web/package.json", `{"name":"web"}`)
			d.write(d.src, tc.lockfile, "lockfileVersion: '9.0'\n")
			d.mustLeg()
			d.write(d.host.Root, "dep", "")
			d.mustLeg()
			d.wantInstalls(1)
			if got, want := strings.TrimSpace(d.read(d.file("ran-in"))), filepath.Join(d.tree(), "web"); got != want {
				t.Errorf("the tool ran in %s, want %s", got, want)
			}
			if got := d.read(d.file("dep")); got != "dep\n" {
				t.Errorf("the second leg's dependency reads %q", got)
			}
			d.write(d.src, tc.lockfile, "lockfileVersion: '9.1'\n")
			d.mustLeg()
			d.wantInstalls(2)
			d.write(d.src, tc.other, "lockfileVersion: '9.2'\n")
			d.mustLeg()
			want := 2
			if tc.otherCounts {
				want = 3
			}
			d.wantInstalls(want)
		})
	}
}

// TestOnlyDependenciesAreKept looks at the kept copy, and at a fresh tree made
// from it.
func TestOnlyDependenciesAreKept(t *testing.T) {
	d := newDepsLegs(t)
	d.write(d.src, "packages/b/package.json", `{"name":"b"}`)
	d.write(d.src, "packages/b/index.ts", "source\n")
	d.write(d.src, "src/a.ts", "source\n")
	d.install(`mkdir -p node_modules/a packages/b/node_modules/c .svelte-kit
echo a > node_modules/a/index.js
touch -t 200001010000 node_modules/a/index.js
ln -s a node_modules/link
echo c > packages/b/node_modules/c/index.js
echo made > .svelte-kit/made`)
	d.tool(`rm -rf '` + d.file("seen") + `' && cp -a . '` + d.file("seen") + `'`)
	d.mustLeg()
	d.mustLeg()
	d.wantInstalls(1)

	seen := d.file("seen")
	if got := d.read(filepath.Join(seen, "node_modules/a/index.js")) + d.read(filepath.Join(seen, "packages/b/node_modules/c/index.js")); got != "a\nc\n" {
		t.Errorf("the restored files read %q", got)
	}
	info, err := os.Stat(filepath.Join(seen, "node_modules/a/index.js"))
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2000, 1, 1, 0, 0, 0, 0, time.Local); !info.ModTime().Equal(want) {
		t.Errorf("the restored file is from %s, want %s", info.ModTime(), want)
	}
	if got, err := os.Readlink(filepath.Join(seen, "node_modules/link")); err != nil || got != "a" {
		t.Errorf("the restored link leads to %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(seen, ".svelte-kit")); !os.IsNotExist(err) {
		t.Errorf("what an install generated came back with the dependencies: %v", err)
	}

	var kept []string
	err = filepath.WalkDir(d.deps(), func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, err := filepath.Rel(d.deps(), p)
		if err != nil {
			return err
		}
		_, below, _ := strings.Cut(filepath.ToSlash(rel), "/")
		kept = append(kept, below)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".dross-manifests", ".dross-rebuild", ".dross-tree", "node_modules/a/index.js", "node_modules/link", "packages/b/node_modules/c/index.js"}
	if !reflect.DeepEqual(kept, want) {
		t.Errorf("kept %v, want %v", kept, want)
	}
}

// TestYarnsOwnFilesAreKept: these are what yarn installs beside node_modules, or
// in its place.
func TestYarnsOwnFilesAreKept(t *testing.T) {
	d := newDepsLegs(t)
	d.pm = "yarn"
	d.write(d.src, "yarn.lock", "__metadata:\n  version: 8\n")
	d.write(d.src, ".gitignore", ".pnp.*\n.yarn/*\n!.yarn/releases\n")
	d.write(d.src, ".yarn/releases/yarn.cjs", "pushed\n")
	files := []string{".pnp.cjs", ".pnp.loader.mjs", ".yarn/cache/a.zip", ".yarn/unplugged/a/index.js",
		".yarn/install-state.gz", ".yarn/build-state.yml"}
	d.install("mkdir -p .yarn/cache .yarn/unplugged/a\nfor f in " + strings.Join(files, " ") + `; do echo "$f" > "$f"; done`)
	d.tool(`rm -rf '` + d.file("seen") + `' && cp -a . '` + d.file("seen") + `'`)
	d.mustLeg()
	if err := os.RemoveAll(d.file("seen")); err != nil {
		t.Fatal(err)
	}
	d.mustLeg()
	d.wantInstalls(1)
	for _, f := range files {
		if b, err := os.ReadFile(filepath.Join(d.file("seen"), f)); err != nil || string(b) != f+"\n" {
			t.Errorf("the second leg's %s reads %q, %v", f, b, err)
		}
	}
}

// TestPushedNodeModulesAreNotDependencies: a fixture's node_modules is source, and
// a later leg has to see what was pushed and not what was there when the
// dependencies were kept.
func TestPushedNodeModulesAreNotDependencies(t *testing.T) {
	d := newDepsLegs(t)
	const fixture = "test/fixture/node_modules/x/index.js"
	d.write(d.src, ".gitignore", "/node_modules/\n")
	d.write(d.src, fixture, "one\n")
	d.tool(`cat ` + fixture + ` > '` + d.file("dep") + `'`)
	d.mustLeg()
	d.write(d.src, fixture, "two\n")
	d.mustLeg()
	d.wantInstalls(1)
	if got := d.read(d.file("dep")); got != "two\n" {
		t.Errorf("the second leg's fixture reads %q, want what it pushed", got)
	}

	// An install that writes among pushed files leaves nothing to tell them apart.
	d.write(d.src, "pnpm-lock.yaml", "lockfileVersion: '9.1'\n")
	d.install(installOne + ` && echo three > test/fixture/node_modules/y.js`)
	if out := d.mustLeg(); !strings.Contains(out, "which was pushed") {
		t.Errorf("nothing says why the dependencies were not kept:\n%s", out)
	}
	d.mustLeg()
	d.wantInstalls(3)
}

// TestHooksRunOnKeptDependencies: what a prepare script makes of the sources has to
// follow them, though the dependencies did not change.
func TestHooksRunOnKeptDependencies(t *testing.T) {
	d := newDepsLegs(t)
	const prepare = `mkdir -p .svelte-kit && cp src/x .svelte-kit/x`
	d.write(d.src, "package.json", `{"name":"app","scripts":{"prepare":"`+prepare+`"}}`)
	d.write(d.src, "src/x", "one\n")
	d.install(installOne + ` && ` + prepare)
	d.tool(`cat .svelte-kit/x > '` + d.file("dep") + `'`)
	d.mustLeg()
	d.write(d.src, "src/x", "two\n")
	d.mustLeg()
	d.wantInstalls(1)
	if got := d.read(d.file("dep")); got != "two\n" {
		t.Errorf("the tool found %q, want what this leg's source makes", got)
	}
}

// everyHook is each script some install runs, and two that none does.
var everyHook = []string{"pnpm:devPreinstall", "preinstall", "install", "postinstall", "prepublish",
	"preprepare", "prepare", "postprepare", "prepublishOnly", "test"}

// hookedPackage is a package.json with all of everyHook, each with the given body.
func hookedPackage(t *testing.T, name, body string, deps ...string) string {
	t.Helper()
	scripts, needs := map[string]string{}, map[string]string{}
	for _, h := range everyHook {
		scripts[h] = body
	}
	for _, d := range deps {
		needs[d] = "workspace:*"
	}
	b, err := json.Marshal(map[string]any{"name": name, "scripts": scripts, "dependencies": needs})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestHooksRunInTheInstallsOrder is a workspace whose member b depends on c, and
// whose fixture is a package of its own that no install looks at.
func TestHooksRunInTheInstallsOrder(t *testing.T) {
	six := []string{"preinstall", "install", "postinstall", "preprepare", "prepare", "postprepare"}
	of := func(pkg string, hooks ...string) (out []string) {
		for _, h := range hooks {
			out = append(out, pkg+"/"+h)
		}
		return out
	}
	for _, tc := range []struct {
		pm, lockfile, lock string
		want               [][]string
	}{
		{"pnpm", "pnpm-lock.yaml", `lockfileVersion: '9.0'

importers:

  .: {}

  packages/b:
    dependencies:
      c:
        specifier: workspace:*
        version: link:../c

  'packages/c': {}

packages:

  test/fixture:
    resolution: {integrity: x}
`, [][]string{of("app", "pnpm:devPreinstall"), of("c", six...), of("b", six...), of("app", six...)}},
		{"npm", "package-lock.json", `{"packages":{"":{},"packages/b":{},"packages/c":{},
"node_modules/b":{"resolved":"packages/b","link":true},"packages/b/node_modules/x":{}}}`, [][]string{
			{"c/preinstall", "b/preinstall", "c/install", "b/install", "c/postinstall", "b/postinstall", "c/prepare", "b/prepare"},
			of("app", "preinstall", "install", "postinstall", "prepublish", "preprepare", "prepare", "postprepare")}},
		{"yarn", "yarn.lock", `__metadata:
  version: 8

"app@workspace:.":
  resolution: "app@workspace:."

"b@workspace:packages/b":
  resolution: "b@workspace:packages/b"

"c@workspace:*, c@workspace:packages/c":
  resolution: "c@workspace:packages/c"
`, [][]string{of("c", six[:3]...), of("b", six[:3]...), of("app", six[:3]...)}},
	} {
		t.Run(tc.pm, func(t *testing.T) {
			d := newDepsLegs(t)
			d.pm = tc.pm
			body := `echo "$npm_package_name/$npm_lifecycle_event" >> '` + d.file("hooks") + `'`
			d.write(d.src, tc.lockfile, tc.lock)
			d.write(d.src, "package.json", hookedPackage(t, "app", body))
			d.write(d.src, "packages/b/package.json", hookedPackage(t, "b", body, "c"))
			d.write(d.src, "packages/c/package.json", hookedPackage(t, "c", body))
			d.write(d.src, "test/fixture/package.json", hookedPackage(t, "fixture", body))
			d.mustLeg()
			if got := d.lines("hooks"); len(got) != 0 {
				t.Fatalf("dross ran hooks the install had already run: %v", got)
			}
			d.mustLeg()
			d.wantInstalls(1)
			var want []string
			for _, w := range tc.want {
				want = append(want, w...)
			}
			if got := d.lines("hooks"); !reflect.DeepEqual(got, want) {
				t.Errorf("the hooks ran as\n%v\nwant\n%v", got, want)
			}
		})
	}
}

// TestEveryPackageManagerIsDecidedAbout: one that dross installs with is either kept
// for, and then its script order is known, or left out on purpose.
func TestEveryPackageManagerIsDecidedAbout(t *testing.T) {
	for pm := range nodeRestores {
		lockfiles, ok := nodeLockfiles[pm]
		if !ok {
			t.Errorf("nobody decided whether %s's dependencies are kept", pm)
		}
		if _, ok := nodeHookOrders[pm]; ok != (len(lockfiles) > 0) {
			t.Errorf("%s has the lockfiles %v, and a script order: %t", pm, lockfiles, ok)
		}
	}
	if len(nodeLockfiles) != len(nodeRestores) {
		t.Errorf("there are lockfiles for %d package managers, and dross installs with %d", len(nodeLockfiles), len(nodeRestores))
	}
}

// TestAPackageManagerSetToRunNoScripts is every answer to whether scripts run. Only
// a clear one lets a leg take the copy.
func TestAPackageManagerSetToRunNoScripts(t *testing.T) {
	const gone = "gone"
	for _, tc := range []struct {
		name, pm, answer string
		workspace        string // pnpm-workspace.yaml
		hooks, installs  int
		said             string
	}{
		{"npm runs them", "npm", "false\n", "", 1, 1, ""},
		{"npm does not", "npm", "true\n", "", 0, 1, ""},
		{"npm cannot be asked", "npm", gone, "", 0, 2, "npm does not tell whether it runs scripts"},
		{"npm says something else", "npm", "undefined\n", "", 0, 2, "npm does not say clearly"},
		{"pnpm runs them", "pnpm", "{\n  \"ignore-scripts\": false\n}\n", "", 1, 1, ""},
		{"pnpm does not", "pnpm", "{\n  \"ignore-scripts\": true\n}\n", "", 0, 1, ""},
		{"a later pnpm does not", "pnpm", "{\n  \"ignoreScripts\": true\n}\n", "", 0, 1, ""},
		{"a pnpm workspace does not", "pnpm", "{\n}\n", "packages:\n  - web\nignoreScripts: true\n", 0, 1, ""},
		{"pnpm cannot be asked", "pnpm", gone, "", 0, 2, "pnpm does not tell whether it runs scripts"},
		{"pnpm says nothing", "pnpm", "", "", 0, 2, "pnpm does not say clearly"},
		{"yarn runs them", "yarn", "true\n", "", 1, 1, ""},
		{"yarn does not", "yarn", "false\n", "", 0, 2, "yarn is set not to run"},
		{"yarn cannot be asked", "yarn", gone, "", 0, 2, "yarn does not tell whether it runs scripts"},
		{"yarn says something else", "yarn", "undefined\n", "", 0, 2, "yarn does not say clearly"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDepsLegs(t)
			d.pm = tc.pm
			d.write(d.src, "package-lock.json", `{"packages":{}}`)
			d.write(d.src, "yarn.lock", "__metadata:\n  version: 8\n")
			d.write(d.src, "package.json", `{"name":"app","scripts":{"postinstall":"echo ran >> '`+d.file("hooks")+`'"}}`)
			if tc.workspace != "" {
				d.write(d.src, "pnpm-workspace.yaml", tc.workspace)
			}
			if tc.answer == gone {
				d.remove(d.file("config-" + tc.pm))
			} else {
				d.write(d.host.Root, "config-"+tc.pm, tc.answer)
			}
			d.mustLeg()
			out := d.mustLeg()
			d.wantInstalls(tc.installs)
			if got := d.lines("hooks"); len(got) != tc.hooks {
				t.Errorf("dross ran %d hooks, want %d", len(got), tc.hooks)
			}
			if !strings.Contains(out, tc.said) {
				t.Errorf("stderr does not say %q:\n%s", tc.said, out)
			}
		})
	}
}

// TestDependenciesThatReadTheProjectAreRebuilt is a generator like @prisma/client:
// its install script reads a source of the project and writes into node_modules.
func TestDependenciesThatReadTheProjectAreRebuilt(t *testing.T) {
	setup := func(t *testing.T) *depsLegs {
		d := newDepsLegs(t)
		d.write(d.src, "schema", "one\n")
		// plain has an install script too, as esbuild has, and looks at nothing.
		d.install(`mkdir -p node_modules/@gen/client/scripts node_modules/plain node_modules/quiet
echo '{"name":"@gen/client","scripts":{"postinstall":"node scripts/gen.js"}}' > node_modules/@gen/client/package.json
echo 'chdir(process.env.INIT_CWD)' > node_modules/@gen/client/scripts/gen.js
echo '{"name":"plain","scripts":{"postinstall" : "node install.js"}}' > node_modules/plain/package.json
echo '{"name":"quiet"}' > node_modules/quiet/package.json
echo 'INIT_CWD' > node_modules/quiet/README
cp schema node_modules/@gen/client/generated`)
		d.write(d.host.Root, "rebuild.sh", "cp schema node_modules/@gen/client/generated\n")
		d.tool(`cat node_modules/@gen/client/generated > '` + d.file("dep") + `'`)
		d.mustLeg()
		d.write(d.src, "schema", "two\n")
		return d
	}
	wantGenerated := func(t *testing.T, d *depsLegs) {
		t.Helper()
		if got := d.read(d.file("dep")); got != "two\n" {
			t.Errorf("what was generated reads %q, want this leg's source", got)
		}
	}
	t.Run("again on every leg", func(t *testing.T) {
		d := setup(t)
		d.mustLeg()
		d.wantInstalls(1)
		wantGenerated(t, d)
		if got, want := d.lines("rebuilds"), []string{"@gen/client"}; !reflect.DeepEqual(got, want) {
			t.Errorf("rebuilt %v, want %v", got, want)
		}
	})
	t.Run("installed when that fails", func(t *testing.T) {
		d := setup(t)
		d.write(d.host.Root, "rebuild.sh", "echo the reason; exit 3\n")
		out := d.mustLeg()
		d.wantInstalls(2)
		wantGenerated(t, d)
		if !strings.Contains(out, "the reason") || !strings.Contains(out, "could not run the scripts of @gen/client again") {
			t.Errorf("nothing says why the leg installed:\n%s", out)
		}
	})
	t.Run("not where scripts do not run", func(t *testing.T) {
		d := setup(t)
		d.write(d.host.Root, "config-pnpm", "{\"ignore-scripts\":true}\n")
		d.mustLeg()
		d.wantInstalls(1)
		if got := d.lines("rebuilds"); len(got) != 0 {
			t.Errorf("rebuilt %v for a package manager set to run no scripts", got)
		}
	})
}

// TestTakingFailsPartWay: the host has copied the dependencies, and then dross does
// not learn that it has. An install has to start without them. d.leg checks that.
func TestTakingFailsPartWay(t *testing.T) {
	for _, tc := range []struct {
		name, then string
		cut        bool
	}{
		{"an answer that is not one", ` | sed 's/^restore: hit/gibberish/'`, false},
		{"a script that fails", `; exit 1`, false},
		{"a connection that is cut", `; exit 255`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDepsLegs(t)
			// Pushed, so it has to survive whatever is taken back.
			d.write(d.src, ".gitignore", "/node_modules/\n")
			d.write(d.src, "test/fixture/node_modules/x/index.js", "pushed\n")
			d.tool(`cat node_modules/a/index.js test/fixture/node_modules/x/index.js > '` + d.file("dep") + `'`)
			d.mustLeg()
			d.write(d.host.Root, "ran-in", "nowhere")
			d.before = func(argv []string, stdin string) *exec.Cmd {
				if !strings.Contains(stdin, "'dross-take' ") {
					return nil
				}
				cmd := exec.Command("sh", append([]string{"-c", `"$@"` + tc.then, "sh"}, argv...)...)
				cmd.Stdin = strings.NewReader(stdin)
				return cmd
			}
			out, err := d.leg()
			if tc.cut {
				if !errors.Is(err, remote.ErrTransport) {
					t.Errorf("the leg = %v, want the lost connection", err)
				}
				d.wantInstalls(1)
				if got := d.read(d.file("ran-in")); got != "nowhere" {
					t.Errorf("the tool ran in %s, on who knows what", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			d.wantInstalls(2)
			if got := d.read(d.file("dep")); got != "dep\npushed\n" {
				t.Errorf("the tool read %q", got)
			}
			if !strings.Contains(out, "could not take the kept dependencies") {
				t.Errorf("nothing says why the leg installed:\n%s", out)
			}
		})
	}
}

// TestDependenciesThatCannotBeTakenBackEndTheLeg: an install on top of them could
// leave a mixture, and the tool would measure with it.
func TestDependenciesThatCannotBeTakenBackEndTheLeg(t *testing.T) {
	d := newDepsLegs(t)
	d.mustLeg()
	d.write(d.src, "package.json", `{"name":"app","dependencies":{"a":"1"}}`)
	d.before = func(_ []string, stdin string) *exec.Cmd {
		if strings.Contains(stdin, "'dross-take-back' ") {
			return exitingCmd(1)
		}
		return nil
	}
	if _, err := d.leg(); err == nil || !strings.Contains(err.Error(), "remove the kept dependencies") {
		t.Errorf("the leg = %v, want it to say what is in the way", err)
	}
	d.wantInstalls(1)
}

// TestALockfileThatCannotBeLookedAtIsReported: it is not a project without one.
func TestALockfileThatCannotBeLookedAtIsReported(t *testing.T) {
	d := newDepsLegs(t)
	lockfile := filepath.Join(d.src, "pnpm-lock.yaml")
	d.remove(lockfile)
	if out := d.mustLeg(); strings.Contains(out, "lockfile") {
		t.Errorf("a project without a lockfile is complained about:\n%s", out)
	}
	if err := os.Symlink("pnpm-lock.yaml", lockfile); err != nil {
		t.Fatal(err)
	}
	if out := d.mustLeg(); !strings.Contains(out, "could not look for this project's lockfile") {
		t.Errorf("nothing says that the lockfile cannot be looked at:\n%s", out)
	}
	d.wantInstalls(2)
}

// TestAProjectWithoutHooksRunsNone: with the dependencies kept, all that is sent
// beside the leg's usual steps is the question whether they are.
func TestAProjectWithoutHooksRunsNone(t *testing.T) {
	d := newDepsLegs(t)
	d.mustLeg()
	d.sent = nil
	d.mustLeg()
	if want := []string{"prepare", "push", "seed", "rm", "run", "run", "fetch", "drop"}; !reflect.DeepEqual(d.sent, want) {
		t.Errorf("the second leg sent %v, want %v", d.sent, want)
	}
}

// TestHooksGetWhatTheInstallGivesThem: the tools in .bin, the member's own and the
// root's, and the name of the package manager, which `only-allow` goes by.
func TestHooksGetWhatTheInstallGivesThem(t *testing.T) {
	d := newDepsLegs(t)
	d.write(d.src, "pnpm-lock.yaml", "importers:\n\n  .: {}\n\n  packages/b: {}\n")
	d.write(d.src, "packages/b/package.json", `{"name":"b","version":"1.2.3","scripts":{"prepare":"own-tool && root-tool"}}`)
	d.install(`mkdir -p node_modules/.bin packages/b/node_modules/.bin
printf '#!/bin/sh\necho own >> "%s"\n' '` + d.file("hooks") + `' > packages/b/node_modules/.bin/own-tool
printf '#!/bin/sh\necho "${npm_config_user_agent%% *} $npm_package_version $INIT_CWD $PWD" >> "%s"\n' '` + d.file("hooks") + `' > node_modules/.bin/root-tool
chmod 755 node_modules/.bin/root-tool packages/b/node_modules/.bin/own-tool`)
	d.tool("true")
	d.mustLeg()
	d.mustLeg()
	d.wantInstalls(1)
	if got, want := d.lines("hooks"), []string{"own", "pnpm/9.9.9", "1.2.3", d.tree(), d.tree() + "/packages/b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the hook saw %v, want %v", got, want)
	}
}

// TestAPackageManagerWithoutAVersion is never given an empty one: the install is
// left to find out what is wrong with it, and a script does not start.
func TestAPackageManagerWithoutAVersion(t *testing.T) {
	d := newDepsLegs(t)
	d.write(d.src, "package.json", `{"name":"app","scripts":{"prepare":"echo ran >> '`+d.file("hooks")+`'"}}`)
	d.mustLeg()
	d.remove(d.file("pm-version"))
	if out := d.mustLeg(); !strings.Contains(out, "pnpm does not tell its version") {
		t.Errorf("nothing says why the leg installed:\n%s", out)
	}
	d.wantInstalls(2)

	d.write(d.host.Root, "pm-version", "9.9.9\n")
	d.before = func(_ []string, stdin string) *exec.Cmd {
		if strings.Contains(stdin, "'dross-hook' ") {
			d.remove(d.file("pm-version"))
		}
		return nil
	}
	if out, err := d.leg(); err == nil || !strings.Contains(out, "does not tell its version any more") {
		t.Errorf("the leg = %v, want it to fail and say why:\n%s", err, out)
	}
	if got := d.lines("hooks"); len(got) != 0 {
		t.Errorf("the script ran without a version: %v", got)
	}
}

// TestAFailingHookFailsTheLeg: by name, before the tool, and with what it said on
// the terminal only. The next leg installs, in case what was kept is the reason.
func TestAFailingHookFailsTheLeg(t *testing.T) {
	d := newDepsLegs(t)
	d.mustLeg()
	d.write(d.src, "package.json", `{"name":"app","scripts":{"preinstall":"true","prepare":"echo the reason; exit 7"}}`)
	d.write(d.host.Root, "ran-in", "nowhere")
	out, err := d.leg()
	if err == nil {
		t.Fatal("a failed hook was tolerated")
	}
	for _, want := range []string{"`prepare`", "package.json", remotetest.HostName} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not name %s: %v", want, err)
		}
	}
	if !strings.Contains(out, "the reason") || strings.Contains(err.Error(), "the reason") {
		t.Errorf("what the hook printed belongs on the terminal and nowhere else: %v\n%s", err, out)
	}
	if got := d.read(d.file("ran-in")); got != "nowhere" {
		t.Errorf("the tool ran after a failed hook, in %s", got)
	}
	d.wantInstalls(1)
	d.mustLeg()
	d.wantInstalls(2)
}

// TestAnUnfinishedCopyIsNotTaken: whatever stops an install or the copy of it, the
// next leg installs, and the one after that has the dependencies.
func TestAnUnfinishedCopyIsNotTaken(t *testing.T) {
	mv, err := exec.LookPath("mv")
	if err != nil {
		t.Fatal(err)
	}
	cp, err := exec.LookPath("cp")
	if err != nil {
		t.Fatal(err)
	}
	broken := func(d *depsLegs) string { return `[ -e '` + d.file("broken") + `' ]` }
	for _, tc := range []struct {
		name  string
		setup func(d *depsLegs)
		// fails is whether the first leg does.
		fails bool
	}{
		{"a failed install", func(d *depsLegs) {
			d.install(installOne + `; if ` + broken(d) + `; then exit 1; fi`)
		}, true},
		{"a copy that fails", func(d *depsLegs) {
			d.host.Tool(d.t, "cp", `#!/bin/sh
for to in "$@"; do :; done
case "$to" in */deps/new/*)
if `+broken(d)+`; then mkdir -p "$to/node_modules/a"; exit 1; fi ;;
esac
exec '`+cp+`' "$@"
`)
		}, false},
		{"a copy cut off before the rename", func(d *depsLegs) {
			d.host.Tool(d.t, "mv", `#!/bin/sh
case "$1" in */deps/new)
if `+broken(d)+`; then kill -9 $PPID; exit 1; fi ;;
esac
exec '`+mv+`' "$@"
`)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDepsLegs(t)
			tc.setup(d)
			d.write(d.host.Root, "broken", "")
			if out, err := d.leg(); (err != nil) != tc.fails {
				t.Fatalf("the first leg = %v, want an error: %t\n%s", err, tc.fails, out)
			} else if !tc.fails && !strings.Contains(out, "could not keep this leg's dependencies") {
				t.Errorf("nothing says that the dependencies were not kept:\n%s", out)
			}
			if err := os.Remove(d.file("broken")); err != nil {
				t.Fatal(err)
			}
			d.mustLeg()
			d.wantInstalls(2)
			d.mustLeg()
			d.wantInstalls(2)
			if got := d.ls(d.deps()); len(got) != 1 || got[0] == "new" {
				t.Errorf("the host keeps %v, want one whole copy", got)
			}
		})
	}
}

// TestAHalfRestoredTreeIsInstalled: a copy into the tree that fails part-way is
// taken back first, so the install starts with a clean one.
func TestAHalfRestoredTreeIsInstalled(t *testing.T) {
	cp, err := exec.LookPath("cp")
	if err != nil {
		t.Fatal(err)
	}
	d := newDepsLegs(t)
	d.mustLeg()
	d.host.Tool(t, "cp", `#!/bin/sh
for to in "$@"; do :; done
case "$to" in */tree/*) mkdir -p "$to/node_modules/a"; echo half > "$to/node_modules/a/index.js"; exit 1 ;; esac
exec '`+cp+`' "$@"
`)
	d.mustLeg()
	d.wantInstalls(2)
	if got := d.read(d.file("dep")); got != "dep\n" {
		t.Errorf("the dependency reads %q", got)
	}
}

// TestALegCannotChangeWhatIsKept: each leg has a copy to itself.
func TestALegCannotChangeWhatIsKept(t *testing.T) {
	d := newDepsLegs(t)
	d.tool(`cat node_modules/a/index.js > '` + d.file("dep") + `'
echo changed >> node_modules/a/index.js`)
	for i := 0; i < 3; i++ {
		d.mustLeg()
		if got := d.read(d.file("dep")); got != "dep\n" {
			t.Errorf("leg %d's dependency reads %q", d.runs, got)
		}
	}
	d.wantInstalls(1)
}

// TestOneCopyIsKeptPerWorkdir: a new lockfile's dependencies replace the old one's,
// and not those of a tool that runs elsewhere in the repo.
func TestOneCopyIsKeptPerWorkdir(t *testing.T) {
	d := newDepsLegs(t)
	d.write(d.src, "web/package.json", `{"name":"web"}`)
	d.write(d.src, "web/pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
	d.mustLeg()
	root := d.ls(d.deps())
	d.workdir = "web"
	d.mustLeg()
	if got := d.ls(d.deps()); len(root) != 1 || len(got) != 2 {
		t.Fatalf("after a leg in each the host keeps %v and then %v", root, got)
	}
	d.workdir = ""
	d.write(d.src, "pnpm-lock.yaml", "lockfileVersion: '9.1'\n")
	d.mustLeg()
	got := d.ls(d.deps())
	if len(got) != 2 || strings.Contains(strings.Join(got, " "), root[0]) {
		t.Errorf("the host keeps %v, want two without %s", got, root[0])
	}
	d.wantInstalls(3)
	d.workdir = "web"
	d.mustLeg()
	d.wantInstalls(3)
}

// TestLaunchersPointAtTheirOwnTree: pnpm writes the tree's path into what it puts
// in .bin, and that of an earlier leg is gone.
func TestLaunchersPointAtTheirOwnTree(t *testing.T) {
	d := newDepsLegs(t)
	d.install(`mkdir -p node_modules/.bin
printf '#!/bin/sh\necho "%s"\n\n' "$PWD/node_modules" > node_modules/.bin/where
chmod 755 node_modules/.bin/where`)
	d.tool(`node_modules/.bin/where > '` + d.file("dep") + `'`)
	for i := 0; i < 2; i++ {
		d.mustLeg()
		if got, want := strings.TrimSpace(d.read(d.file("dep"))), d.tree()+"/node_modules"; got != want {
			t.Errorf("leg %d's launcher looks in %s, want %s", d.runs, got, want)
		}
	}
	d.wantInstalls(1)
}

// TestParseTaken is the answers a real host can give and the fake one does not.
func TestParseTaken(t *testing.T) {
	key := strings.Repeat("0a", 32)
	for _, tc := range []struct {
		name, out string
		wantErr   bool
	}{
		{"a login shell that talks", "welcome\nrestore: hit " + key + " /t\nrestore: manifests m\nrestore: rebuild @s/x\nrestore: lock 2\n{}restore: file 2 ./a b/package.json\n{}", false},
		{"a package that is an option", "restore: hit " + key + " /t\nrestore: rebuild --global\n", true},
		{"a line nobody knows", "restore: hit " + key + " /t\nrestore: else\n", true},
		{"an answer cut short", "restore: hit " + key + " /t\nrestore: lock 20\n{}", true},
		{"a key that is a path", "restore: hit ../../x /t\n", true},
		{"a directory nobody asked about", "restore: hit " + key + " /\n", true},
		{"no answer", "welcome\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := parseTaken([]byte(tc.out), []string{"/t/web/pnpm-lock.yaml", "/t/pnpm-lock.yaml"})
			if tc.wantErr {
				if err == nil || got.hit || got.key != "" {
					t.Errorf("parseTaken = %+v, %v, want an error and nothing to take", got, err)
				}
				return
			}
			want := takenDeps{hit: true, key: key, at: "/t", manifests: "m", rebuild: []string{"@s/x"}, lock: []byte("{}"), files: map[string][]byte{"a b/package.json": []byte("{}")}}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("parseTaken = %+v, %v, want %+v", got, err, want)
			}
		})
	}
}
