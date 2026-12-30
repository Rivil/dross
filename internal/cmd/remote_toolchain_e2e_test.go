package cmd

// What no single command shows: that a version bootstrap installs is the one every
// kind of run gets afterwards. The commands, the scripts and the pushes are the
// real ones, on one fake host whose own go, node and dotnet are old.

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/toolchain"
)

// e2eLanes is one lane with a line of each kind. record is a program of the host.
const e2eLanes = `[[runtime.test_lane]]
name = "web"
match = ["src/**"]
toolchain = ["go", "node", "dotnet"]
prepare = "record prepare"
command = "record lane"
selector = "path"
vouch = true
relate = "record relate"`

// versions is what a run found: go, node and dotnet.
type versions [3]string

var (
	e2eOld = versions{"1.20", "20.1.0", "8.0.100"}
	e2eNew = versions{"1.27.5", "24.20.0", "9.0.100"}
)

// e2eHost is bootHost with every kind of run on it. Each run records what versions
// it found, under the name of what ran.
type e2eHost struct {
	*bootHost
	runs *fakeRuns
	root string
}

func newE2EHost(t *testing.T) *e2eHost {
	t.Helper()
	t.Setenv(mutation.ScratchMinFreeEnv, "0")
	b := newBootHost(t, e2eLanes, "gremlins", "stryker")
	e := &e2eHost{bootHost: b, runs: &fakeRuns{t: t, tgt: b.tgt}, root: filepath.Join(b.repo, RootDirName)}

	// A suite does not make the granted workdir. Bootstrap and legs do without.
	e.makeWorkdir(b.tgt)

	origHold, origRegister := testHold, testRegister
	t.Cleanup(func() { testHold, testRegister = origHold, origRegister })
	testHold, testRegister = realTestHold, realTestRegister

	// The user's own things, which nothing here may touch.
	home := filepath.Join(b.host.Root, "home")
	for _, rel := range []string{".bashrc", "go/bin/gopls", ".npmrc", ".cache/go-build/x"} {
		mustWrite(t, filepath.Join(home, rel), "the user's "+rel)
	}
	t.Setenv("HOME", home)

	mustRunSet(t, "runtime.test_command", "record suite")
	mustRunSet(t, "stack.package_manager", "npm")
	if err := GrantConsent(e.root, "record suite"); err != nil {
		t.Fatal(err)
	}
	grantLaneLines(t)
	for name, body := range map[string]string{
		"a.go": "package x\n", "src/a.ts": "x\n", "src/a.test.ts": "x\n",
		"package.json": `{"name":"app"}`, "package-lock.json": "{}\n", ".gitignore": "node_modules/\nreports/\n",
		"payload.json": timingPayload(1, 3, "KILLED"), "exitcode": "0\n",
	} {
		mustWrite(t, filepath.Join(b.repo, name), body)
	}

	for name, body := range map[string]string{
		"record": `echo "$1 $(go version | cut -d' ' -f3) $(node --version) $(dotnet --list-sdks | cut -d' ' -f1)" >> 'ROOT/ran.log'
if [ "$1" = relate ]; then printf 'src/a.ts\tsrc/a.test.ts\n'; fi
if [ "$1" = lane ]; then find . -name '*.go' > 'ROOT/found.log'; fi`,
		"dotnet": dotnetProgram(e2eOld[2]),
		"npm":    "exit 64",
		"npx":    "exit 64",
		"gremlins": `record gremlins
echo "$GOCACHE" > 'ROOT/cache.log'
mkdir -p "$GOCACHE" && echo x > "$GOCACHE/x"
while [ $# -gt 0 ]; do
if [ "$1" = --output ]; then out=$2; fi
shift
done
cp payload.json "$out"`,
	} {
		b.host.Tool(t, name, e.script(body))
	}
	b.publishGo(e2eNew[0])
	e.publishNode(e2eNew[1])
	e.publishDotnet(e2eNew[2])
	return e
}

func (e *e2eHost) makeWorkdir(tgt remote.Target) {
	e.t.Helper()
	if err := os.MkdirAll(tgt.Workdir, 0o755); err != nil {
		e.t.Fatal(err)
	}
}

func (e *e2eHost) script(body string) string {
	return "#!/bin/sh\n" + strings.ReplaceAll(body, "ROOT", e.host.Root) + "\n"
}

// dotnetProgram answers as dotnet does when asked for its SDKs.
func dotnetProgram(version string) string { return `echo "` + version + ` [/sdk]"` }

// publishNode offers a node with an npm and an npx that a Stryker leg can use.
func (e *e2eHost) publishNode(version string) {
	e.t.Helper()
	e.publish(toolchain.Node, version, map[string]string{
		"node": e.script(`if [ "$1" = - ]; then echo '{"dross_scope":{"files":["src/a.ts"],"verdicts":["mutate"]}}'; else echo v` + version + `; fi`),
		"npm": e.script(`case "$1" in
--version) echo 9.9.9 ;;
config) echo false ;;
*) record restore; mkdir -p node_modules/a && echo dep > node_modules/a/index.js ;;
esac`),
		"npx": e.script(`record stryker
mkdir -p reports/mutation
echo '{"schemaVersion":"1.0","files":{"src/a.ts":{"language":"typescript","source":"x","mutants":[{"id":"1","mutatorName":"BooleanLiteral","replacement":"false","status":"Killed","location":{"start":{"line":1,"column":1},"end":{"line":1,"column":2}}}]}}}' > reports/mutation/mutation.json`),
	})
}

// publishDotnet is publish for an archive that has no directory around its files.
func (e *e2eHost) publishDotnet(version string) {
	e.t.Helper()
	src := e.t.TempDir()
	mustWrite(e.t, filepath.Join(src, "dotnet"), e.script(dotnetProgram(version)))
	if err := os.Chmod(filepath.Join(src, "dotnet"), 0o755); err != nil {
		e.t.Fatal(err)
	}
	r := toolchain.Release{Runtime: toolchain.Dotnet, Version: version, File: "dotnet-sdk-" + version + ".tar.gz", Algo: "sha256"}
	r.URL = "https://dl.example/" + r.File
	archive := filepath.Join(e.host.Root, "www", r.File)
	if out, err := exec.Command("tar", "-czf", archive, "-C", src, ".").CombinedOutput(); err != nil {
		e.t.Fatalf("tar: %v\n%s", err, out)
	}
	r.Sum = fmt.Sprintf("%x", sha256.Sum256([]byte(mustRead(e.t, archive))))
	e.releases = append(e.releases, r)
}

// ran does something that runs on the host, and wants each of names to have run
// there, in that order and with these versions.
func (e *e2eHost) ran(what string, do func(), want versions, names ...string) {
	e.t.Helper()
	log := filepath.Join(e.host.Root, "ran.log")
	if err := os.RemoveAll(log); err != nil {
		e.t.Fatal(err)
	}
	do()
	var lines []string
	for _, name := range names {
		lines = append(lines, fmt.Sprintf("%s go%s v%s %s", name, want[0], want[1], want[2]))
	}
	got, err := os.ReadFile(log)
	if err != nil {
		e.t.Errorf("%s: nothing ran on the host: %v", what, err)
		return
	}
	if g, w := string(got), strings.Join(lines, "\n")+"\n"; g != w {
		e.t.Errorf("%s ran as\n%swant\n%s", what, g, w)
	}
}

func (e *e2eHost) test(args ...string) {
	e.t.Helper()
	if err := runCmd(e.t, Test(), append([]string{"--wait", "0"}, args...)...); err != nil {
		e.t.Errorf("dross test %v: %v", args, err)
	}
}

// tests runs the suite and the lane. Each syncs the repo first.
func (e *e2eHost) tests(want versions) {
	e.t.Helper()
	e.ran("dross test", func() { e.test() }, want, "suite")
	e.ran("the lane", func() { e.test("--files", "src/a.ts") }, want, "prepare", "relate", "lane")
}

// attached runs a mutation leg with each adapter the repo is configured for.
func (e *e2eHost) attached(want versions) {
	e.t.Helper()
	p, err := project.Load(filepath.Join(e.root, project.File))
	if err != nil {
		e.t.Fatal(err)
	}
	adapters, _, err := configuredAdaptersFor(p, e.root, false, "p", remote.Forever)
	if err != nil {
		e.t.Fatal(err)
	}
	legs := map[string]struct {
		file string
		ran  []string
	}{"gremlins": {"a.go", []string{"gremlins"}}, "stryker": {"src/a.ts", []string{"restore", "stryker"}}}
	if len(adapters) != len(legs) {
		e.t.Fatalf("%d adapters, want %d", len(adapters), len(legs))
	}
	for _, a := range adapters {
		leg := legs[a.Name()]
		e.ran("an attached "+a.Name()+" leg", func() {
			if rep, err := a.Run([]string{leg.file}); err != nil || rep.Killed == 0 {
				e.t.Errorf("the %s leg: %+v, %v", a.Name(), rep, err)
			}
		}, want, leg.ran...)
	}
}

// doctor is the rows of the three runtimes.
func (e *e2eHost) doctor() string {
	e.t.Helper()
	var out string
	_ = runCmdCapturing(e.t, &out, Doctor()) // the fixture has findings of its own
	var rows []string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, " pins") {
			rows = append(rows, line)
		}
	}
	return strings.Join(rows, "\n")
}

func (e *e2eHost) wantDoctor(match int, mismatches ...string) {
	e.t.Helper()
	rows := e.doctor()
	if n := strings.Count(rows, "✓"); n != match || strings.Count(rows, "version mismatch") != len(mismatches) {
		e.t.Errorf("doctor finds %d matches, want %d and %d mismatches:\n%s", n, match, len(mismatches), rows)
	}
	for _, want := range mismatches {
		if !strings.Contains(rows, want) {
			e.t.Errorf("doctor does not say %q:\n%s", want, rows)
		}
	}
}

// login is the versions a session of the user's own finds.
func (e *e2eHost) login() versions {
	e.t.Helper()
	out, err := remote.ExecScript(e.tgt, "go version\nnode --version\ndotnet --list-sdks\n")
	if err != nil {
		e.t.Fatalf("%v\n%s", err, out)
	}
	f := strings.Fields(out)
	if len(f) != 7 {
		e.t.Fatalf("a login session says %q", out)
	}
	return versions{strings.TrimPrefix(f[2], "go"), strings.TrimPrefix(f[4], "v"), f[5]}
}

// home is every file of the user's, without the state dross itself keeps on the
// machine it is started from, which here is the same one.
func (e *e2eHost) home() map[string]string {
	e.t.Helper()
	got := e.disk()
	dir := filepath.Join(e.host.Root, "home")
	for p := range got {
		if !strings.HasPrefix(p, dir+"/") || strings.HasPrefix(p, dir+"/.claude") {
			delete(got, p)
		}
	}
	return got
}

// repin moves the pins of the repo.
func (e *e2eHost) repin(v versions) {
	e.t.Helper()
	e.pinGo(v[0])
	mustWrite(e.t, filepath.Join(e.repo, ".nvmrc"), v[1]+"\n")
	mustWrite(e.t, filepath.Join(e.repo, "global.json"), `{"sdk": {"version": "`+v[2]+`"}}`)
}

func TestEveryKindOfRunUsesThePins(t *testing.T) {
	e := newE2EHost(t)
	home := e.home()
	e.tests(e2eOld)
	e.wantDoctor(0, "go: found 1.20 (the host's own), go.mod pins 1.27.5",
		"node: found 20.1.0 (the host's own), .nvmrc pins 24", "dotnet: found 8.0.100 (the host's own), global.json pins 9.0.100")

	e.apply()
	e.wantDoctor(3)
	e.tests(e2eNew)
	installed := e.toolchainDisk()
	e.attached(e2eNew)

	// The leg's build cache was where a Go leg keeps it, and only that is gone.
	cache := strings.TrimSpace(mustRead(t, filepath.Join(e.host.Root, "cache.log")))
	if !strings.HasPrefix(cache, filepath.Dir(e.runs.toolchain())+"/") {
		t.Errorf("the leg's build cache was %q, want one beside the toolchain", cache)
	}
	e.runs.wantGone(cache)
	if got := e.toolchainDisk(); len(installed) == 0 || !reflect.DeepEqual(got, installed) {
		t.Errorf("after the legs the toolchain is\n%v\nwant\n%v", got, installed)
	}

	// A walk of the whole workdir finds the repo's one Go file.
	e.tests(e2eNew)
	if got := strings.Fields(mustRead(t, filepath.Join(e.host.Root, "found.log"))); !slices.Equal(got, []string{"./a.go"}) {
		t.Errorf("a lane that walks the workdir finds %v", got)
	}
	if got := e.login(); got != e2eOld {
		t.Errorf("the user's own session finds %v, want %v as before", got, e2eOld)
	}
	if got := e.home(); len(home) == 0 || !reflect.DeepEqual(got, home) {
		t.Errorf("the user's home is now\n%v\nwant\n%v", got, home)
	}
}

// TestADetachedRunUsesThePins, with nobody connected to the host. Its script starts
// in the granted workdir and changes into the run's tree from there, so unlike an
// attached leg it finds the toolchain whether or not RunTree remembers the workdir.
func TestADetachedRunUsesThePins(t *testing.T) {
	e := newE2EHost(t)
	f := &isoHost{fakeRuns: e.runs, h: e.host}
	f.needJobs()
	e.apply()
	e.ran("a detached leg", func() {
		rec := f.dispatch(e.root, "p")
		if st := f.finished(rec); st.ExitCode != 0 {
			t.Errorf("the run ended with %+v", st)
		}
		f.close(e.root, "p")
	}, e2eNew, "gremlins")
	e.wantToolchain(true)
	e.tests(e2eNew)
}

// TestTwoWorkdirsOnOneHostKeepTheirOwnVersions. The second is granted to the same
// repo after its pins have moved.
func TestTwoWorkdirsOnOneHostKeepTheirOwnVersions(t *testing.T) {
	e := newE2EHost(t)
	other := versions{"1.26.9", "22.11.0", "9.0.200"}
	e.publishGo(other[0])
	e.publishNode(other[1])
	e.publishDotnet(other[2])
	e.apply()

	// The file has the consents too, so only the workdir in it changes.
	grant := func(from, to remote.Target) {
		t.Helper()
		local := filepath.Join(e.root, LocalFile)
		was := mustRead(t, local)
		now := strings.ReplaceAll(was, from.Workdir, to.Workdir)
		if now == was {
			t.Fatalf("%s does not name %s", local, from.Workdir)
		}
		mustWrite(t, local, now)
	}
	second := e.host.Target("other")
	e.makeWorkdir(second)
	grant(e.tgt, second)
	e.repin(other)
	e.tests(e2eOld) // Nothing of the first workdir's is seen from here.
	e.apply()
	e.tests(other)
	e.attached(other)

	grant(second, e.tgt)
	e.tests(e2eNew)
	e.attached(e2eNew)
}

// TestARuntimeTheHostHasIsNotInstalled: the host's own go is the pinned one.
func TestARuntimeTheHostHasIsNotInstalled(t *testing.T) {
	e := newE2EHost(t)
	e.host.Tool(t, "go", e.goProgram(e2eNew[0]))
	e.apply()
	if got := e.toolchain("go"); got != nil {
		t.Errorf("the toolchain has %v of go", got)
	}
	if len(e.toolchain("node")) == 0 {
		t.Error("node was not installed either")
	}
	e.wantDoctor(3)
	e.tests(e2eNew)
	e.attached(e2eNew)
	// The host's, and not a copy: a go that changes there changes for runs.
	e.host.Tool(t, "go", e.goProgram("1.27.9"))
	e.tests(versions{"1.27.9", e2eNew[1], e2eNew[2]})
}

func TestRunsFollowAMovedPinAndAClean(t *testing.T) {
	e := newE2EHost(t)
	e.apply()
	e.tests(e2eNew)

	moved := versions{"1.27.6", e2eNew[1], e2eNew[2]}
	e.publishGo(moved[0])
	e.repin(moved)
	e.wantDoctor(2, "go: found 1.27.5 (dross's copy), go.mod pins 1.27.6")
	e.apply()
	if got := e.toolchain("go"); !slices.Equal(got, []string{"1.27.6", "current"}) {
		t.Errorf("the toolchain has these copies of go: %v", got)
	}
	e.tests(moved)
	e.attached(moved)

	mustClean(t, "--apply")
	e.wantToolchain(false)
	e.tests(e2eOld)

	e.apply()
	e.tests(moved)
	mustClean(t, "--all", "--apply")
	e.runs.wantEmptied()
	if left, err := os.ReadDir(filepath.Dir(e.runs.toolchain())); err != nil || len(left) != 0 {
		t.Errorf("beside the workdir there is still %v, %v", left, err)
	}
	e.tests(e2eOld)
}
