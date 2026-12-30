package remote_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/Rivil/dross/internal/remote"
)

// newFilled is a host with all that dross puts there for a grant: the synced
// sources, an attached leg, a collected-by-nobody-needed run r-9, what the legs
// share, a build cache and a toolchain. Its login user's home is elsewhere.
func newFilled(t *testing.T) *legs {
	t.Helper()
	l := newToolchainHost(t)
	home := filepath.Join(l.host.Root, "home")
	l.write(home, ".profile", "the user's")
	t.Setenv("HOME", home)
	l.write(l.src, ".dross/project.toml", "[project]\n")
	l.git("add", "-A")
	l.git("commit", "-q", "-m", "dross")
	l.shared()
	l.prepare("r-1")
	l.push("r-1")
	l.refresh("r-1")
	l.write(l.root(), "deps/npm-1/x", "kept")
	l.ended("r-9")
	l.write(l.beside("dross"), "go-build/x", "cache")
	l.fill()
	return l
}

// cleaner is the run that empties a workdir. The legs belong to r-1.
const cleaner = "t-clean"

func (l *legs) beside(name string) string { return filepath.Join(filepath.Dir(l.root()), name) }

// ended is a detached run that finished, with its tree still there.
func (l *legs) ended(id string) {
	l.t.Helper()
	l.write(l.run(id), "owner", "detached "+id+"\n")
	l.write(l.run(id), "state", "finished")
	l.write(l.run(id), "exit", "0\n")
	l.write(l.tree(id), "reports/gremlins/a.json", "{}")
}

func (l *legs) empty(writtenOff ...string) {
	l.t.Helper()
	l.do(remote.EmptyWorkdirScript(l.as(cleaner), writtenOff))
}

// everything is all that is on the host, apart from the runs root itself: a
// refused removal may have made it to lock it.
func (l *legs) everything() map[string]string {
	l.t.Helper()
	out := map[string]string{}
	for p, v := range l.snapshotLinks(l.host.Root) {
		if v[0] != 'd' {
			out[p] = v
		}
	}
	return out
}

// emptyRefused wants the removal to end in exactly these lines, with everything
// still there.
func (l *legs) emptyRefused(writtenOff []string, want ...string) {
	l.t.Helper()
	before := l.everything()
	out, err := l.try(remote.EmptyWorkdirScript(l.as(cleaner), writtenOff))
	if !errors.Is(err, remote.ErrRemoteCommand) {
		l.t.Errorf("the removal ended with %v, want a refusal", err)
	}
	var lines string
	for _, line := range want {
		lines += "toolchain: " + line + "\n"
	}
	if out != lines {
		l.t.Errorf("the refusal is\n%swant\n%s", out, lines)
	}
	if after := l.everything(); !reflect.DeepEqual(after, before) {
		l.t.Errorf("a refused removal changed the host:\n%v\nwant\n%v", after, before)
	}
}

// wantEmptied wants the workdir there and empty, and nothing of it beside it.
func (l *legs) wantEmptied() {
	l.t.Helper()
	left, err := os.ReadDir(l.tgt.Workdir)
	if err != nil || len(left) != 0 {
		l.t.Errorf("the workdir holds %v, %v; want it there and empty", left, err)
	}
	for _, dir := range []string{l.toolchain(), l.root(), l.beside("dross")} {
		if l.exists(dir) {
			l.t.Errorf("%s is still there", dir)
		}
	}
	c, err := remote.ListWorkdir(l.tgt)
	if err != nil || c.Entries != nil || c.Runs != nil || c.Beside != nil {
		l.t.Errorf("the listing is %+v, %v; want an empty one", c, err)
	}
}

const uncollected = " is over, but its results have not been collected"

func TestEmptyingAWorkdirTakesItsOwnAndNothingElse(t *testing.T) {
	l := newFilled(t)
	l.write(l.tgt.Workdir, ".hidden/x", "x")
	l.write(l.tgt.Workdir, "mod/x@v1/x.go", "x")
	if err := os.Chmod(filepath.Join(l.tgt.Workdir, "mod/x@v1"), 0o555); err != nil {
		t.Fatal(err)
	}
	away := filepath.Join(l.host.Root, "away")
	l.write(away, "x", "behind a link")
	if err := os.Symlink(away, filepath.Join(l.tgt.Workdir, "link")); err != nil {
		t.Fatal(err)
	}
	l.tgt.ScratchBase = filepath.Join(l.host.Root, "volume")
	l.write(l.tgt.ScratchBase, ".dross-cache/dross/x", "cache")
	keep := []string{filepath.Join(l.host.Root, "home"), away, filepath.Join(l.host.Root, "srv", "other"),
		l.beside("other"), l.beside("other.runs"), l.beside("other.toolchain"), filepath.Join(l.tgt.ScratchBase, ".dross-cache/other")}
	before := map[string]map[string]string{}
	for _, dir := range keep {
		l.write(dir, "x", "somebody else's")
		before[dir] = l.snapshotLinks(dir)
	}

	l.empty("r-9")
	l.wantEmptied()
	if l.exists(filepath.Join(l.tgt.ScratchBase, ".dross-cache/dross")) {
		t.Error("the scratch cache on the other volume is still there")
	}
	for _, dir := range keep {
		if got := l.snapshotLinks(dir); !reflect.DeepEqual(got, before[dir]) {
			t.Errorf("%s is now\n%v\nwant\n%v", dir, got, before[dir])
		}
	}
	// Again with nothing there, and then a sync and a leg as on a new host.
	l.empty()
	l.wantEmptied()
	l.shared()
	l.prepare("r-2")
	l.want(l.tgt.Workdir, "a.txt", "one\n")
}

func TestListWorkdirNamesEveryEntry(t *testing.T) {
	l := newFilled(t)
	l.write(l.tgt.Workdir, "precious notes.txt", "somebody else's")
	l.write(l.tgt.Workdir, "two\nlines", "")
	before := l.snapshotLinks(l.host.Root)
	for name, tgt := range l.rooted() {
		c, err := remote.ListWorkdir(tgt)
		if err != nil {
			t.Fatal(err)
		}
		for _, names := range [][]string{c.Entries, c.Runs, c.Beside} {
			slices.Sort(names)
		}
		want := remote.WorkdirContents{
			Workdir: l.tgt.Workdir,
			Entries: []string{`$'two\nlines'`, ".dross", ".dross-runs", ".git", ".gitignore", "a.txt", "precious notes.txt", "sub"},
			Runs:    []string{"r-1", "r-9"},
			Beside:  []string{l.beside("dross"), l.root() + "/deps", l.root() + "/r-1", l.root() + "/r-9", l.root() + "/seed"},
		}
		if !reflect.DeepEqual(c, want) {
			t.Errorf("%s: the listing is\n%+v\nwant\n%+v", name, c, want)
		}
	}
	if got := l.snapshotLinks(l.host.Root); !reflect.DeepEqual(got, before) {
		t.Error("listing changed the host")
	}
}

// rooted is the grant, and the same grant from a subdirectory.
func (l *legs) rooted() map[string]remote.Target {
	l.t.Helper()
	sub, err := l.tgt.In("sub")
	if err != nil {
		l.t.Fatal(err)
	}
	return map[string]remote.Target{"granted": l.tgt, "a subdirectory": sub}
}

func TestAnUncollectedRunKeepsEverything(t *testing.T) {
	l := newFilled(t)
	l.emptyRefused(nil, "run r-9"+uncollected)
	l.emptyRefused([]string{"r-8", "r-99"}, "run r-9"+uncollected)
	// Every one of them is named, an earlier dross's without an owner too.
	l.write(l.run("r-5"), "exit", "1\n")
	l.emptyRefused(nil, "run r-5"+uncollected, "run r-9"+uncollected)
	l.emptyRefused([]string{"r-9"}, "run r-5"+uncollected)
	l.empty("r-5", "r-9")
	l.wantEmptied()
}

// TestARunBeingDispatchedKeepsEverything: it has a run directory and nothing else
// yet, and no registration speaks for it.
func TestARunBeingDispatchedKeepsEverything(t *testing.T) {
	l := newFilled(t)
	l.do(remote.PrepareTreeScript(l.tgt, "r-3", remote.DetachedLeg))
	const unsure = "run r-3 may not be over: nothing on this host says that it has ended"
	l.emptyRefused([]string{"r-9"}, unsure)
	l.empty("r-3", "r-9")
	l.wantEmptied()
}

// TestARunIsJudgedByItsProcess where it did not get to write down how it ended.
func TestARunIsJudgedByItsProcess(t *testing.T) {
	needProc(t)
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	run := func(l *legs, pid int, bootID string) {
		l.write(l.run("r-3"), "owner", "detached r-3\n")
		l.write(l.run("r-3"), "state", "running")
		l.write(l.run("r-3"), "pid", strconv.Itoa(pid)+"\n")
		l.write(l.run("r-3"), "self", strconv.Itoa(pid)+"\n")
		l.write(l.run("r-3"), "boot", bootID)
	}
	t.Run("dead", func(t *testing.T) {
		l := newFilled(t)
		run(l, gone.Process.Pid, string(boot))
		l.emptyRefused([]string{"r-9"}, "run r-3"+uncollected)
		l.empty("r-3", "r-9")
		l.wantEmptied()
	})
	t.Run("the host restarted", func(t *testing.T) {
		l := newFilled(t)
		run(l, os.Getpid(), "another boot\n")
		l.emptyRefused([]string{"r-9"}, "run r-3"+uncollected)
		l.empty("r-3", "r-9")
		l.wantEmptied()
	})
	t.Run("alive", func(t *testing.T) {
		l := newFilled(t)
		job := exec.Command("bash", "-c", "read -r _; : .dross-runs/r-3/self")
		job.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		in, err := job.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := job.Start(); err != nil {
			t.Fatal(err)
		}
		run(l, job.Process.Pid, string(boot))
		// Written off or not.
		for _, off := range [][]string{{"r-9"}, {"r-3", "r-9"}} {
			l.emptyRefused(off, inProgress("r-3"))
		}
		_ = in.Close()
		_ = job.Wait()
		l.empty("r-3", "r-9")
		l.wantEmptied()
	})
}

// TestALegThatMayBeRunningKeepsEverything, whether it is registered or not: it is
// judged by who has the host lock.
func TestALegThatMayBeRunningKeepsEverything(t *testing.T) {
	const mayRun = "run r-1 may still be in progress: run r-1, which it belongs to, may hold this host"
	// flock answers that somebody has the host lock, and that all else is free.
	busy := func(l *legs, record string) {
		l.t.Helper()
		l.stub(remote.LockTool, `for fd; do :; done; if [ "$fd" = 9 ]; then exit 75; fi; exit 0`+"\n")
		if err := os.WriteFile(remote.HostLockPath, []byte(record), 0o644); err != nil {
			l.t.Fatal(err)
		}
	}
	pid := "pid=" + strconv.Itoa(os.Getpid()) + "\n"
	for name, record := range map[string]string{
		"it holds the host":           "project=dross\nphase=p\nrun=r-1\n" + pid,
		"nobody can tell who does":    "",
		"it is the lock's last known": "project=dross\nphase=p\nrun=r-1\npid=999999999\n",
	} {
		t.Run(name, func(t *testing.T) {
			l := newFilled(t)
			busy(l, record)
			l.emptyRefused([]string{"r-9"}, mayRun)
		})
	}
	// With or without a /proc to look at.
	t.Run("the cleaner holds the host", func(t *testing.T) {
		l := newFilled(t)
		busy(l, "project=dross\nphase=p\nrun="+cleaner+"\n"+pid)
		l.empty("r-9")
		l.wantEmptied()
	})
}

func TestARunThatCannotBeLookedAtKeepsEverything(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can look at anything")
	}
	l := newFilled(t)
	shut := func(dir, why string) {
		t.Helper()
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		out, err := l.try(remote.EmptyWorkdirScript(l.as(cleaner), []string{"r-9"}))
		if err == nil || out != "toolchain: "+why+"\n" {
			t.Errorf("with %s shut the removal = %q, %v; want %q", dir, out, err, why)
		}
		if dir != l.run("r-9") {
			if c, err := remote.ListWorkdir(l.tgt); !errors.Is(err, remote.ErrRemoteCommand) {
				t.Errorf("with %s shut the listing is %+v, %v", dir, c, err)
			}
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	before := l.everything()
	shut(l.run("r-9"), "run r-9 cannot be looked at, so it may still be needed")
	shut(filepath.Dir(l.run("r-9")), "could not look at the runs in "+l.tgt.Workdir)
	if after := l.everything(); !reflect.DeepEqual(after, before) {
		t.Errorf("a refused removal changed the host:\n%v\nwant\n%v", after, before)
	}
}

func TestARegisteredRunKeepsEverything(t *testing.T) {
	l := newFilled(t)
	l.host.NeedFlock(t)
	h := l.acquire(l.as("t-7"))
	l.emptyRefused([]string{"r-9"}, inProgress("t-7"))
	l.release(h)
	l.empty("r-9")
	l.wantEmptied()
}

func TestOnlyDrossesOwnWorkdirIsEmptied(t *testing.T) {
	const notDross = " holds neither a synced dross project nor a run, so what is in it is not dross's to remove"
	const home = " is the home directory of the user dross logs in as, or has it inside, so it is not emptied"
	for name, at := range map[string]func(l *legs) string{
		"the home directory":    func(l *legs) string { return l.tgt.Workdir },
		"a parent of it":        func(l *legs) string { return l.tgt.Workdir + "/people/me" },
		"a home not made yet":   func(l *legs) string { return l.tgt.Workdir + "/people/nobody" },
		"no home to compare to": func(l *legs) string { return "" },
		"home behind a link": func(l *legs) string {
			link := filepath.Join(l.host.Root, "me")
			if err := os.Symlink(l.tgt.Workdir+"/people/me", link); err != nil {
				l.t.Fatal(err)
			}
			return link
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newFilled(t)
			l.write(l.tgt.Workdir, "people/me/x", "x")
			t.Setenv("HOME", at(l))
			l.emptyRefused([]string{"r-9"}, l.tgt.Workdir+home)
		})
	}
	t.Run("no mark of dross", func(t *testing.T) {
		l := newToolchainHost(t)
		l.fill()
		l.write(l.tgt.Workdir, "thesis.tex", "somebody else's")
		l.write(l.tgt.Workdir, ".dross/notes", "not a project")
		l.emptyRefused(nil, l.tgt.Workdir+notDross)
		// A hidden file counts.
		if err := os.Remove(filepath.Join(l.tgt.Workdir, "thesis.tex")); err != nil {
			t.Fatal(err)
		}
		l.emptyRefused(nil, l.tgt.Workdir+notDross)
		// Either mark will do.
		l.write(l.tgt.Workdir, ".dross/project.toml", "[project]\n")
		l.empty()
		l.wantEmptied()
	})
	t.Run("a linked runs directory", func(t *testing.T) {
		l := newToolchainHost(t)
		away := filepath.Join(l.host.Root, "away")
		l.write(away, "x/y", "somebody else's")
		l.write(l.tgt.Workdir, ".dross/project.toml", "[project]\n")
		if err := os.Symlink(away, filepath.Join(l.tgt.Workdir, remote.RunsDirName)); err != nil {
			t.Fatal(err)
		}
		l.emptyRefused(nil, l.tgt.Workdir+"/.dross-runs is a symbolic link, which dross never makes")
	})
	t.Run("a linked toolchain", func(t *testing.T) {
		l := newFilled(t)
		away := filepath.Join(l.host.Root, "away")
		if err := os.Rename(l.toolchain(), away); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(away, l.toolchain()); err != nil {
			t.Fatal(err)
		}
		l.emptyRefused([]string{"r-9"}, l.toolchain()+" is a symbolic link, and dross only removes a directory it made itself")
	})
}

// TestAnEmptyingCutOffIsFinishedByTheNext, wherever it was, and until then the
// workdir can still be told for dross's.
func TestAnEmptyingCutOffIsFinishedByTheNext(t *testing.T) {
	// Each stub fails or kills on the first path that ends like this.
	at := func(end, then string) string {
		return `for to; do :; done; case "$to" in *` + end + `) ` + then + `;; esac; exec "$real" "$@"` + "\n"
	}
	for name, stub := range map[string][2]string{
		"before the toolchain goes": {"rm", at(".toolchain", dies)},
		"before the trees go":       {"rm", at("/dross.runs", dies)},
		"half of the trees gone":    {"rm", at("/dross.runs", `"$real" -rf "$to/r-1"; `+dies)},
		"before the cache goes":     {"rm", at(".dross-cache/dross", dies)},
		"the project file gone":     {"rm", at("/dross/a.txt", dies)},
		"the last source stays":     {"rm", at("/dross/sub", dies)},
		"before a run moves":        {"mv", `case "$*" in */r-1\ *) ` + dies + `;; esac; exec "$real" "$@"` + "\n"},
		"between two runs":          {"mv", `case "$*" in */r-9\ *) ` + dies + `;; esac; exec "$real" "$@"` + "\n"},
		"half of a run gone":        {"rm", at("/.dross-runs", `"$real" -f "$to"/.removing/r-*/owner; `+dies)},
	} {
		t.Run(name, func(t *testing.T) {
			l := newFilled(t)
			path := os.Getenv("PATH")
			l.stub(stub[0], stub[1])
			if out, err := l.try(remote.EmptyWorkdirScript(l.as(cleaner), []string{"r-9"})); err == nil {
				t.Fatalf("the removal was not cut off: %q", out)
			}
			t.Setenv("PATH", path)
			if !l.exists(filepath.Join(l.tgt.Workdir, remote.RunsDirName)) {
				t.Error("nothing marks the workdir as dross's any more")
			}
			l.empty("r-9")
			l.wantEmptied()
		})
	}
}

func TestEmptyingSaysWhatItCouldNotRemove(t *testing.T) {
	l := newFilled(t)
	path := os.Getenv("PATH")
	l.stub("rm", `for to; do :; done
case "$to" in */dross/sub) echo "rm: cannot remove '$to/b.txt': Permission denied" >&2; echo more >&2; exit 1 ;; esac
exec "$real" "$@"
`)
	out, err := l.try(remote.EmptyWorkdirScript(l.as(cleaner), []string{"r-9"}))
	want := "toolchain: could not remove everything: rm: cannot remove '" + l.tgt.Workdir + "/sub/b.txt': Permission denied\n"
	if !errors.Is(err, remote.ErrRemoteCommand) || out != want {
		t.Errorf("the removal = %q, %v; want %q", out, err, want)
	}
	t.Setenv("PATH", path)
	l.empty("r-9")
	l.wantEmptied()
}

func TestEmptyingRefusesWhatItCannotSpell(t *testing.T) {
	for _, workdir := range []string{"/", "relative", "/srv/../x", "/srv/.dross-cache"} {
		tgt := remote.Target{Host: "h", Workdir: workdir}
		if script, err := remote.EmptyWorkdirScript(tgt, nil); err == nil {
			t.Errorf("%s would be emptied by %q", workdir, script)
		}
		if _, err := remote.ListWorkdir(tgt); err == nil {
			t.Errorf("%s was listed", workdir)
		}
	}
	for _, id := range []string{"", "r-1 r-2", "../x", "*", "x"} {
		if script, err := remote.EmptyWorkdirScript(remote.Target{Host: "h", Workdir: "/srv/dross"}, []string{id}); err == nil || strings.TrimSpace(script) != "" {
			t.Errorf("the id %q was taken", id)
		}
	}
}
