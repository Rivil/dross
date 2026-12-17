package mutation

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The same as deps_test.go, with the real pnpm and npm: what they ask, answer and
// write is theirs, and a fake only repeats what dross believes about them. They
// install from a registry inside the test, so nothing here needs a network.

// testRegistry is an npm registry of a few packages, each with the versions
// published so far.
type testRegistry struct {
	t   *testing.T
	url string

	mu       sync.Mutex
	packages map[string]map[string]published
}

type published struct {
	manifest map[string]any
	tarball  []byte
}

func newTestRegistry(t *testing.T) *testRegistry {
	t.Helper()
	r := &testRegistry{t: t, packages: map[string]map[string]published{}}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	r.url = srv.URL
	return r
}

// publish adds a version of a package. more is merged into its package.json.
func (r *testRegistry) publish(name, version string, more map[string]any, files map[string]string) {
	r.t.Helper()
	m := map[string]any{"name": name, "version": version, "main": "index.js"}
	for k, v := range more {
		m[k] = v
	}
	manifest, err := json.Marshal(m)
	if err != nil {
		r.t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	add := func(name string, body []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: "package/" + name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			r.t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			r.t.Fatal(err)
		}
	}
	add("package.json", manifest)
	for name, body := range files {
		add(name, []byte(body))
	}
	if err := tw.Close(); err != nil {
		r.t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		r.t.Fatal(err)
	}
	sum := sha512.Sum512(buf.Bytes())
	m["dist"] = map[string]any{
		"tarball":   r.url + "/" + name + "/-/" + name + "-" + version + ".tgz",
		"integrity": "sha512-" + base64.StdEncoding.EncodeToString(sum[:]),
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.packages[name] == nil {
		r.packages[name] = map[string]published{}
	}
	r.packages[name][version] = published{manifest: m, tarball: buf.Bytes()}
}

func (r *testRegistry) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name, file, isFile := strings.Cut(strings.Trim(q.URL.Path, "/"), "/-/")
	versions := r.packages[name]
	if versions == nil {
		http.NotFound(w, q)
		return
	}
	if isFile {
		p, ok := versions[strings.TrimSuffix(strings.TrimPrefix(file, name+"-"), ".tgz")]
		if !ok {
			http.NotFound(w, q)
			return
		}
		if _, err := w.Write(p.tarball); err != nil {
			r.t.Logf("registry: %v", err)
		}
		return
	}
	all, latest := map[string]any{}, ""
	for v, p := range versions {
		all[v] = p.manifest
		latest = max(latest, v)
	}
	w.Header().Set("Content-Type", "application/json")
	err := json.NewEncoder(w).Encode(map[string]any{"name": name, "dist-tags": map[string]string{"latest": latest}, "versions": all})
	if err != nil {
		r.t.Logf("registry: %v", err)
	}
}

// realDeps is depsLegs with the real node and package manager on the host, and a
// project whose dependencies come from reg.
type realDeps struct {
	*depsLegs
	reg  *testRegistry
	real string // the package manager's own program
}

func newRealDeps(t *testing.T, pm string) *realDeps {
	t.Helper()
	// Looked up before the host puts its fakes ahead of them.
	programs := map[string]string{}
	for _, name := range []string{"node", pm} {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Skip("no real " + name + " on this machine")
		}
		programs[name] = p
	}
	isolateNode(t)
	if out, err := exec.Command(programs[pm], "--version").CombinedOutput(); err != nil {
		t.Skipf("%s cannot run without a network here: %v\n%s", pm, err, out)
	}

	d := &realDeps{depsLegs: newDepsLegs(t), reg: newTestRegistry(t), real: programs[pm]}
	d.pm = pm
	d.remove(filepath.Join(d.src, "pnpm-lock.yaml"))
	d.host.Tool(t, "node", "#!/bin/sh\nexec '"+programs["node"]+"' \"$@\"\n")
	d.host.Tool(t, pm, `#!/bin/sh
case "$1" in
install|ci) pwd >> '`+d.file("installs")+`' ;;
rebuild) shift; echo "$@" >> '`+d.file("rebuilds")+`'; set -- rebuild "$@" ;;
esac
exec '`+d.real+`' "$@"
`)

	// outer needs leaf, and has a program. gen makes part of itself from a file of
	// the project's, as @prisma/client does.
	d.reg.publish("leaf", "1.0.0", nil, map[string]string{"index.js": "module.exports = 'leaf'\n"})
	d.publishOuter("1.0.0")
	d.reg.publish("gen", "1.0.0", map[string]any{"scripts": map[string]string{"postinstall": "node make.js"}}, map[string]string{
		"index.js": "module.exports = require('./made.js')\n",
		"make.js": `const fs = require('fs'), path = require('path')
const schema = fs.readFileSync(path.join(process.env.INIT_CWD, 'schema.txt'), 'utf8').trim()
fs.writeFileSync('made.js', 'module.exports = ' + JSON.stringify(schema) + '\n')
`,
	})
	d.write(d.src, ".npmrc", "registry="+d.reg.url+"/\n")
	d.write(d.src, ".gitignore", "node_modules/\nprepared.txt\n")
	d.write(d.src, "schema.txt", "one\n")
	d.dependOn(`"outer":"^1.0.0"`)
	// What the tool sees of its dependencies: what they say, and which files did.
	d.tool(`node -p "require('outer') + (fs.existsSync('node_modules/gen') ? ' ' + require('gen') : '')" > '` + d.file("dep") + `' &&
node -p "require('fs').realpathSync(require.resolve('outer'))" > '` + d.file("from") + `' &&
node_modules/.bin/outer > '` + d.file("program") + `' &&
cp prepared.txt '` + d.file("prepared") + `' || exit 1
grep -rlF -- "$(cat '` + d.file("first-tree") + `')" node_modules > '` + d.file("old-paths") + `'`)
	d.write(d.host.Root, "first-tree", "/no/tree/yet")
	return d
}

// isolateNode keeps the user's npm settings, credentials and caches out of it, and
// corepack from downloading a package manager.
func isolateNode(t *testing.T) {
	t.Helper()
	cache := os.Getenv("XDG_CACHE_HOME")
	if cache == "" {
		cache = filepath.Join(os.Getenv("HOME"), ".cache")
	}
	corepack := os.Getenv("COREPACK_HOME")
	if corepack == "" {
		corepack = filepath.Join(cache, "node", "corepack")
	}
	home := t.TempDir()
	for k, v := range map[string]string{
		"COREPACK_HOME":              corepack,
		"COREPACK_ENABLE_NETWORK":    "0",
		"COREPACK_DEFAULT_TO_LATEST": "0",
		"HOME":                       home,
		"XDG_CACHE_HOME":             filepath.Join(home, "cache"),
		"XDG_CONFIG_HOME":            filepath.Join(home, "config"),
		"XDG_DATA_HOME":              filepath.Join(home, "data"),
		"XDG_STATE_HOME":             filepath.Join(home, "state"),
		"npm_config_userconfig":      filepath.Join(home, "npmrc"),
		"npm_config_globalconfig":    filepath.Join(home, "global-npmrc"),
		"npm_config_cache":           filepath.Join(home, "npm"),
		"npm_config_store_dir":       filepath.Join(home, "store"),
		"npm_config_audit":           "false",
		"npm_config_fund":            "false",
		"npm_config_update_notifier": "false",
		"npm_config_fetch_retries":   "0",
		"NO_PROXY":                   "127.0.0.1",
		"no_proxy":                   "127.0.0.1",
	} {
		t.Setenv(k, v)
	}
}

func (d *realDeps) publishOuter(version string) {
	d.t.Helper()
	d.reg.publish("outer", version, map[string]any{"bin": map[string]string{"outer": "bin.js"}, "dependencies": map[string]string{"leaf": "1.0.0"}}, map[string]string{
		"index.js": "module.exports = 'outer " + version + " with ' + require('leaf')\n",
		"bin.js":   "#!/usr/bin/env node\nconsole.log(__filename)\n",
	})
}

// dependOn writes the project's package.json and a lockfile for it.
func (d *realDeps) dependOn(dependencies string) {
	d.t.Helper()
	d.write(d.src, "package.json", `{"name":"app","version":"1.0.0",
"scripts":{"prepare":"outer > prepared.txt"},
"dependencies":{`+dependencies+`},
"pnpm":{"onlyBuiltDependencies":["gen"]}}`)
	d.lock()
}

// lock has the package manager write the checkout's lockfile anew.
func (d *realDeps) lock() {
	d.t.Helper()
	name, flag := "pnpm-lock.yaml", "--lockfile-only"
	if d.pm == "npm" {
		name, flag = "package-lock.json", "--package-lock-only"
	}
	if err := os.RemoveAll(filepath.Join(d.src, name)); err != nil {
		d.t.Fatal(err)
	}
	cmd := exec.Command(d.real, "install", flag, "--ignore-scripts")
	cmd.Dir = d.src
	if out, err := cmd.CombinedOutput(); err != nil {
		d.t.Fatalf("%s install %s: %v\n%s", d.pm, flag, err, out)
	}
}

// check is one leg, whose tool must find the dependencies saying dep, every one of
// them in this leg's own tree.
func (d *realDeps) check(dep string) {
	d.t.Helper()
	for _, name := range []string{"dep", "from", "program", "prepared"} {
		d.write(d.host.Root, name, "")
	}
	d.mustLeg()
	if got := strings.TrimSpace(d.read(d.file("dep"))); got != dep {
		d.t.Errorf("leg %d's dependencies say %q, want %q", d.runs, got, dep)
	}
	// prepared is what the project's own prepare wrote, with the program.
	for _, name := range []string{"from", "program", "prepared"} {
		if got := d.read(d.file(name)); !strings.HasPrefix(got, d.tree()+"/node_modules/") {
			d.t.Errorf("leg %d: %s is %q, want a file below %s", d.runs, name, got, d.tree())
		}
	}
	for _, f := range d.lines("old-paths") {
		if strings.Contains(f, "/.bin/") {
			d.t.Errorf("leg %d's launcher %s still names the first leg's tree", d.runs, f)
		}
	}
}

// TestRealPackageManagersInstallOnce: the second leg installs nothing, and what it
// measures is what an install would have given it.
func TestRealPackageManagersInstallOnce(t *testing.T) {
	for _, pm := range []string{"pnpm", "npm"} {
		t.Run(pm, func(t *testing.T) {
			d := newRealDeps(t, pm)
			d.check("outer 1.0.0 with leaf")
			d.wantInstalls(1)
			d.write(d.host.Root, "first-tree", d.tree())
			d.check("outer 1.0.0 with leaf")
			d.wantInstalls(1)
			if got := d.lines("rebuilds"); len(got) != 0 {
				t.Errorf("rebuilt %v, want nothing: no dependency has a script", got)
			}

			// Only the lockfile changes: package.json's ^1.0.0 allows both.
			d.publishOuter("1.1.0")
			d.lock()
			d.check("outer 1.1.0 with leaf")
			d.wantInstalls(2)

			// gen is made from a file the lockfile says nothing about.
			d.dependOn(`"outer":"^1.0.0","gen":"1.0.0"`)
			d.check("outer 1.1.0 with leaf one")
			d.wantInstalls(3)
			d.write(d.src, "schema.txt", "two\n")
			d.check("outer 1.1.0 with leaf two")
			d.wantInstalls(3)
			if got := d.lines("rebuilds"); len(got) != 1 || got[0] != "gen" {
				t.Errorf("rebuilt %v, want gen alone", got)
			}
		})
	}
}
