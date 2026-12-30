package cmd

// The one test that contacts a real host and real publishers. It runs only when it
// is given both:
//
//	DROSS_LIVE_HOST=<host> DROSS_LIVE_WORKDIR=<a path not there yet> \
//	  go test -count=1 -v -timeout 2h -run TestLiveToolchain ./internal/cmd
//
// It downloads three runtimes and two tools into the toolchain directory of that
// workdir, runs them, and removes all of it again.

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/remotetest"
	"github.com/Rivil/dross/internal/toolchain"
)

const (
	liveGo, liveNode, liveDotnet = "1.27.5", "22.23.5", "9.0.320"

	// liveLane runs each program: that an archive unpacked says nothing about
	// whether what is in it can run on the host.
	liveLane = `[[runtime.test_lane]]
name = "live"
match = ["src/**"]
toolchain = ["go", "node", "dotnet", "staticcheck", "markdownlint"]
command = "sh live.sh"`
	liveScript = `set -e
{
echo "go $(go env GOVERSION)"
echo "node $(node --version)"
echo "npm by node $(npm version --json | sed -n 's/.*"node": "\([^"]*\)".*/\1/p')"
echo "dotnet $(dotnet --version)"
staticcheck -version | sed 's/^staticcheck .*(\(.*\))$/staticcheck \1/'
echo "markdownlint $(markdownlint --version)"
} > live.out
`
)

// checkLiveWorkdir refuses a workdir that is there, or has anything of dross's
// beside it: the test empties it. It changes nothing on the host.
func checkLiveWorkdir(tgt remote.Target) error {
	dir, err := remote.ToolchainDir(tgt)
	if err != nil {
		return err
	}
	runs, err := remote.RunsRoot(tgt)
	if err != nil {
		return err
	}
	// Validate allows no character in a workdir that a shell would read as more
	// than text.
	out, err := remote.ExecScript(tgt, fmt.Sprintf(`[ -d '%s' ] || { echo "its parent is not there"; exit 0; }
for p in '%s' '%s' '%s' '%s'; do
if [ -e "$p" ] || [ -L "$p" ]; then echo "$p is there already"; exit 0; fi
done
echo free
`, path.Dir(tgt.Workdir), tgt.Workdir, path.Join(path.Dir(dir), path.Base(tgt.Workdir)), dir, runs))
	if err != nil {
		return err
	}
	if out = strings.TrimSpace(out); out != "free" {
		return errors.New(out)
	}
	return nil
}

func TestLiveToolchainRefusesAWorkdirThatIsThere(t *testing.T) {
	const cache = ".dross-cache/scratch"
	for name, put := range map[string]func(srv string) error{
		"a directory":     func(srv string) error { return os.Mkdir(filepath.Join(srv, "scratch"), 0o755) },
		"a file":          func(srv string) error { return os.WriteFile(filepath.Join(srv, "scratch"), nil, 0o644) },
		"a dangling link": func(srv string) error { return os.Symlink("nowhere", filepath.Join(srv, "scratch")) },
		"a toolchain":     func(srv string) error { return os.MkdirAll(filepath.Join(srv, cache+".toolchain"), 0o755) },
		"a build cache":   func(srv string) error { return os.MkdirAll(filepath.Join(srv, cache), 0o755) },
		"runs":            func(srv string) error { return os.MkdirAll(filepath.Join(srv, cache+".runs"), 0o755) },
	} {
		t.Run(name, func(t *testing.T) {
			tgt := remotetest.New(t).Target("scratch")
			srv := filepath.Dir(tgt.Workdir)
			if err := checkLiveWorkdir(tgt); err == nil || !strings.Contains(err.Error(), "parent") {
				t.Errorf("with no parent: %v", err)
			}
			if err := os.Mkdir(srv, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := checkLiveWorkdir(tgt); err != nil {
				t.Errorf("a free one is refused: %v", err)
			}
			if left, err := os.ReadDir(srv); err != nil || len(left) != 0 {
				t.Errorf("the check left %v, %v", left, err)
			}
			if err := put(srv); err != nil {
				t.Fatal(err)
			}
			if err := checkLiveWorkdir(tgt); err == nil || !strings.Contains(err.Error(), "is there already") {
				t.Errorf("err = %v, want a refusal", err)
			}
		})
	}
}

// liveHost is the real host, and what of it may not change.
type liveHost struct {
	t   *testing.T
	tgt remote.Target
}

// sh runs a script in a session of the login user's, outside every workdir.
func (l liveHost) sh(script string) string {
	l.t.Helper()
	out, err := remote.ExecScript(l.tgt, script)
	if err != nil {
		l.t.Fatalf("%v\n%s", err, out)
	}
	return out
}

// own is what the host has of its own: what a login shell finds, and the names in
// the places an install could leave something.
func (l liveHost) own() string {
	l.t.Helper()
	return l.sh(`bash -lc 'echo "$PATH"; for p in go node npm npx dotnet staticcheck markdownlint gremlins; do echo "$p: $(command -v $p)"; done; go version; node --version' 2>&1
cd && for d in . go go/bin go/pkg .local .local/bin .config .cache .npm .npm-global .dotnet .nuget; do
if [ -d "$d" ]; then echo "$d:"; ls -A "$d"; fi
done
`)
}

// beside is what the workdir's directory and its .dross-cache hold, and what dross
// keeps for the workdir called dross, if there is one.
func (l liveHost) beside() string {
	l.t.Helper()
	return l.sh(fmt.Sprintf(`cd '%s' && ls -A . && for d in .dross-cache .dross-cache/dross.runs .dross-cache/dross.toolchain dross/.dross-runs dross/.dross-runs/.use; do
echo "$d:"; if [ -d "$d" ]; then ls -A "$d"; fi
done
`, path.Dir(l.tgt.Workdir)))
}

func (l liveHost) step(what string, do func()) {
	l.t.Helper()
	start := time.Now()
	do()
	l.t.Logf("%s took %s", what, time.Since(start).Round(100*time.Millisecond))
}

func TestLiveToolchain(t *testing.T) {
	host, workdir := os.Getenv("DROSS_LIVE_HOST"), os.Getenv("DROSS_LIVE_WORKDIR")
	if host == "" || workdir == "" {
		t.Skip("DROSS_LIVE_HOST and DROSS_LIVE_WORKDIR name no host to use")
	}
	l := liveHost{t, remote.Target{Host: host, Workdir: workdir}}
	if err := checkLiveWorkdir(l.tgt); err != nil {
		t.Fatalf("%s on %s: %v", workdir, host, err)
	}
	own, beside := l.own(), l.beside()
	if l.sh("if [ -d '"+path.Dir(workdir)+"/dross' ]; then echo there; fi\n") == "" {
		t.Logf("NOT CHECKED: no workdir called dross is beside %s, so nothing shows that clean leaves a neighbour alone", workdir)
	}
	dir, err := remote.ToolchainDir(l.tgt)
	if err != nil {
		t.Fatal(err)
	}

	root := bootstrapLaneFixture(t, liveLane, "gremlins")
	repo := filepath.Dir(root)
	mustWrite(t, filepath.Join(root, LocalFile), fmt.Sprintf("remote_host = %q\nremote_workdir = %q\n", host, workdir))
	for name, body := range map[string]string{
		"go.mod": "module x\n\ngo " + liveGo + "\n", ".nvmrc": liveNode + "\n",
		"global.json": `{"sdk": {"version": "` + liveDotnet + `"}}`,
		"live.sh":     liveScript, "src/a.ts": "x\n",
	} {
		mustWrite(t, filepath.Join(repo, name), body)
	}
	grantLaneLines(t)
	withReleases(t, toolchain.NewPublishers(toolchain.DefaultEndpoints(), 30*time.Second))
	origHold, origRegister := testHold, testRegister
	t.Cleanup(func() { testHold, testRegister = origHold, origRegister })
	testHold, testRegister = realTestHold, realTestRegister
	// The commands refuse a host in use. This one is shared, so ask again.
	hold := toolchainHoldFn
	t.Cleanup(func() { toolchainHoldFn = hold })
	toolchainHoldFn = func(tgt remote.Target) (toolchainHold, error) {
		start := time.Now()
		for {
			h, err := hold(tgt)
			if !errors.Is(err, remote.ErrHostBusy) || time.Since(start) > 40*time.Minute {
				if waited := time.Since(start); waited > 5*time.Second {
					t.Logf("waited %s for the host lock", waited.Round(time.Second))
				}
				return h, err
			}
			time.Sleep(3 * time.Second)
		}
	}

	bootstrap := func(args ...string) string {
		t.Helper()
		var err error
		out := captureStdout(t, func() { err = runCmd(t, Remote(), append([]string{"bootstrap"}, args...)...) })
		if err != nil {
			t.Fatalf("bootstrap %v: %v\n%s", args, err, out)
		}
		return out
	}

	// From here on there is something to remove.
	done := false
	t.Cleanup(func() {
		if err := checkLiveWorkdir(l.tgt); !done && err != nil {
			t.Logf("LEFT ON %s: %v (look at %s and %s)", host, err, workdir, dir)
		}
	})
	var first, plan string
	l.step("the dry run", func() { plan = bootstrap() })
	t.Logf("the plan:\n%s", plan)
	l.step("bootstrap --apply", func() { first = bootstrap("--apply") })
	t.Logf("the install:\n%s", first)
	if !strings.Contains(first, "5 installed, 0 refused, 0 failed") {
		t.Errorf("the report does not count five installs")
	}
	t.Logf("sizes:\n%s", l.sh("cd '"+dir+"' && for d in . go node dotnet bin npm; do du -sh $d; done\n"))

	l.step("the lane", func() {
		if err := runCmd(t, Test(), "--files", "src/a.ts"); err != nil {
			t.Errorf("dross test: %v", err)
		}
	})
	_, staticcheck, _ := strings.Cut(staticcheckPin, "@")
	_, markdownlint, _ := strings.Cut(markdownlintPin, "@")
	want := "go go" + liveGo + "\nnode v" + liveNode + "\nnpm by node " + liveNode + "\ndotnet " + liveDotnet +
		"\nstaticcheck " + strings.TrimPrefix(staticcheck, "v") + "\nmarkdownlint " + markdownlint + "\n"
	if got := l.sh("cat '" + workdir + "/live.out'\n"); got != want {
		t.Errorf("the lane ran\n%swant\n%s", got, want)
	}

	manifest := l.sh("cat '" + dir + "/manifest'; ls -lR '" + dir + "' | cksum\n")
	l.step("a second --apply", func() {
		if out := bootstrap("--apply"); !strings.Contains(out, "0 installed, 0 refused, 0 failed") {
			t.Errorf("the second --apply found something to do:\n%s", out)
		}
	})
	if got := l.sh("cat '" + dir + "/manifest'; ls -lR '" + dir + "' | cksum\n"); got != manifest {
		t.Errorf("the second --apply changed the toolchain from\n%s\nto\n%s", manifest, got)
	}

	l.step("clean --apply", func() { mustClean(t, "--apply") })
	if got := l.sh("if [ -e '" + dir + "' ]; then echo there; else echo gone; fi\n"); got != "gone\n" {
		t.Errorf("after clean the toolchain is %s", got)
	}
	if got := l.own(); got != own {
		t.Errorf("the host's own is now\n%s\nwant\n%s", got, own)
	}

	l.step("bootstrap --apply again", func() { bootstrap("--apply") })
	l.step("clean --all --apply", func() { mustClean(t, "--all", "--apply") })
	if got := l.sh("ls -A '" + workdir + "'; cd '" + path.Dir(dir) + "' && ls -A | grep -F '" + path.Base(workdir) + ".' || true\n"); got != "" {
		t.Errorf("after clean --all there is still\n%s", got)
	}
	// Only when it is empty, which is what was just checked.
	l.sh("rmdir '" + workdir + "'\n")
	done = !t.Failed()
	if got := l.own(); got != own {
		t.Errorf("the host's own is now\n%s\nwant\n%s", got, own)
	}
	if got := l.beside(); got != beside {
		t.Errorf("beside the workdir there is now\n%s\nwant\n%s", got, beside)
	}
}
