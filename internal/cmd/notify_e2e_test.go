//go:build unix

package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Rivil/dross/internal/localstore"
	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/notify"
	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// Notifications from the dispatch to the end of the run's record, on a fake host. The
// scripts, the jobs and the watcher's passes are the real ones. Only the tool, curl,
// launchd and the laptop's two senders are stand-ins, and each send leaves a file, so
// it is counted whichever process made it.

const (
	// toldJobEnv has the id of the run in the environment of its job, and of nothing
	// else on the host.
	toldJobEnv    = "DROSS_TEST_TOLD_JOB"
	toldHelperEnv = "DROSS_TEST_TOLD_PASS"
	// toldFor is how long every run says it took.
	toldFor = 3*time.Hour + 5*time.Minute
)

// The gates a job stops at while the file of that name is there. It says that it has
// come to one with a file "at-<gate>-<run id>".
const (
	holdTool = "hold-tool" // the tool has started
	holdSend = "hold-send" // the end is on record, and the push is not claimed
	holdCurl = "hold-curl" // the push is under way
)

// toldHost is a repo on a machine with both channels on, and the host of its runs.
type toldHost struct {
	*isoHost
	dir, root string
	sends     string // has one file for every send
}

const toldGate = `gate() {
	local n=0
	: > "$root/at-$1-$job"
	while [ -e "$root/$1" ]; do n=$((n+1)); if [ $n -gt 3000 ]; then exit 9; fi; '%[1]s' 0.02; done
}
`

func newToldHost(t *testing.T, id string) *toldHost {
	t.Helper()
	notifyHome(t)
	setNotifyGOOS(t, "darwin")
	h := &toldHost{isoHost: newIsoHost(t), sends: t.TempDir()}
	h.channels(true)
	tgt := h.tgt
	h.dir = detachCmdRepo(t, id, mutationTuning{Target: &tgt})
	h.root = filepath.Join(h.dir, RootDirName)
	writeScopeFile(t, h.dir, ".gitignore", "/reports/\n")
	h.standIns()

	spawn, status, install, remove := detachSpawn, detachStatus, installWatcher, removeWatcher
	desktop, push := sendDesktop, sendPush
	t.Cleanup(func() {
		detachSpawn, detachStatus, installWatcher, removeWatcher = spawn, status, install, remove
		sendDesktop, sendPush = desktop, push
	})
	detachSpawn = func(tg remote.Target, script string) (_ string, err error) {
		if err := os.Setenv(toldJobEnv, tg.Lock.Holder.RunID); err != nil {
			return "", err
		}
		defer func() { err = errors.Join(err, os.Unsetenv(toldJobEnv)) }()
		if runtime.GOOS == "darwin" {
			// See newResumeHosts: no lock ever looks held there.
			script = strings.ReplaceAll(script, "-ef /dev/fd/9", "-nt /dev/null/none")
		}
		return spawn(tg, script)
	}
	installWatcher = func(string, string) error { return nil }
	toldSeams(h.sends)
	return h
}

// toldSeams puts the counting senders in place, for a test or for the process of a
// pass of its own.
func toldSeams(sends string) {
	send := func(channel, title, body string) notify.Result {
		f, err := os.CreateTemp(sends, channel+"-*")
		if err == nil {
			_, err = f.WriteString(title + "\n" + body)
			err = errors.Join(err, f.Close())
		}
		if err != nil {
			panic(err)
		}
		if _, err := os.Stat(filepath.Join(sends, "refuse")); err == nil {
			return notify.Result{Reason: "refused"}
		}
		return notify.Result{Delivered: true}
	}
	sendDesktop = func(title, body string) notify.Result { return send(channelDesktop, title, body) }
	sendPush = func(n notify.Ntfy, title, body string) notify.Result {
		if n.Token != notifyCanary {
			title = "with the wrong token: " + title
		}
		return send(channelPush, title, body)
	}
	removeWatcher = func(string) error { return nil }
	status := detachStatus
	detachStatus = func(tg remote.Target, runDir string) (remote.RunStatus, error) {
		st, err := status(tg, runDir)
		// With no /proc the host cannot say that a process is gone.
		if err == nil && !st.HasExit && st.Liveness == remote.LivenessUnknown && st.PID > 0 && processEnded(st.PID) {
			st.Liveness = remote.LivenessDead
		}
		return st, err
	}
}

// processEnded reports whether pid runs no more. A zombie does not run.
func processEnded(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return errors.Is(err, syscall.ESRCH)
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		// There is no /proc here, so the signal's answer is all there is, or the process
		// went just now. Whoever asks again gets that from the signal. An early "no" only
		// makes them wait, where an early "yes" would let them go on too soon.
		return false
	}
	_, state, _ := strings.Cut(string(b), ") ")
	return strings.HasPrefix(state, "Z")
}

func (h *toldHost) standIns() {
	h.t.Helper()
	path := func(name string) string {
		p, err := exec.LookPath(name)
		if err != nil {
			h.t.Skipf("%s is not on PATH", name)
		}
		return p
	}
	bash, sleep, date := path("bash"), path("sleep"), path("date")
	tool := func(name, body string) {
		h.h.Tool(h.t, name, "#!"+bash+"\nroot='"+h.h.Root+"' sends='"+h.sends+"' job=$"+toldJobEnv+"\n"+
			fmt.Sprintf(toldGate, sleep)+body)
	}
	if _, err := exec.LookPath("setsid"); err != nil {
		tool("setsid", "exec '"+path("perl")+`' -e 'use POSIX (); POSIX::setsid(); exec @ARGV' "$@"`+"\n")
	}
	// The first package always gets its report. What becomes of any other is in "how".
	tool("gremlins", `while [ $# -gt 0 ]; do
if [ "$1" = --output ]; then out=$2; fi
pkg=$1; shift
done
gate `+holdTool+`
case "$(cat "$root/how") $pkg" in
"finished "*|*" ./internal/cmd") cp "$root/payload" "$out" ;;
"cut "*) kill -9 $PPID ;;
*) exit 2 ;;
esac
`)
	// A job asks for the time once between its end and its claim: for the elapsed time.
	tool("date", `if [ -n "$job" ] && [ -s "$root/srv/dross/.dross-runs/$job/exit" ]; then gate `+holdSend+`; fi
exec '`+date+`' "$@"
`)
	// Line n of "answers" is for call n: curl's exit code, and what -w prints.
	tool("curl", `n=1; while ! mkdir "$sends/call-$job.$n" 2>/dev/null; do n=$((n+1)); done
prev=
for a in "$@"; do
case "$prev $a" in "-H Title: "*) title=${a#Title: } ;; esac
prev=$a
done
{ printf '%s\n' "$title"; cat; } > "$sends/host-$job.$n"
gate `+holdCurl+`
line=$(sed -n "${n}p" "$root/answers")
: > "$root/answered-$job.$n"
printf '%s' "${line#* }"
exit "${line%% *}"
`)
	ssh := filepath.Join(h.h.Bin, "ssh")
	if err := os.Rename(ssh, ssh+"-shim"); err != nil {
		h.t.Fatal(err)
	}
	tool("ssh", `if [ -e "$root/down" ]; then echo "ssh: no route" >&2; exit 255; fi
exec '`+ssh+`-shim' "$@"
`)
	h.set("payload", isoPayload(3))
}

func (h *toldHost) set(name, body string) { h.t.Helper(); mustWrite(h.t, h.file(name), body) }

func (h *toldHost) open(gates ...string) {
	h.t.Helper()
	for _, g := range gates {
		if err := os.Remove(h.file(g)); err != nil {
			h.t.Fatal(err)
		}
	}
}

// at waits for the job of rec to come to a gate.
func (h *toldHost) at(rec detachedRun, gate string) {
	h.t.Helper()
	waitFor(h.t, rec.Phase+"'s job to come to "+gate, func() bool { return h.exists(h.file("at-" + gate + "-" + rec.RunID)) })
}

// during has h report to the subtest t until it ends, with no send counted yet.
func (h *toldHost) during(t *testing.T) {
	was := h.t
	h.t = t
	t.Cleanup(func() { h.t = was })
	entries, err := os.ReadDir(h.sends)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(h.sends, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

func (h *toldHost) channels(on bool) {
	h.t.Helper()
	if !on {
		mustNotify(h.t, "", "off")
		return
	}
	mustNotify(h.t, "", "set", "desktop")
	mustNotify(h.t, notifyCanary, "set", "push", "--topic", "runs", "--server", "https://ntfy.example", "--token-stdin")
}

// quietly runs a command that has to work, and drops what it prints.
func (h *toldHost) quietly(run func() error) {
	h.t.Helper()
	var err error
	errOut := captureStderr(h.t, func() { captureStdout(h.t, func() { err = run() }) })
	if err != nil {
		h.t.Fatalf("%v\n%s", err, errOut)
	}
}

func (h *toldHost) dispatchRun(phaseID string, steps []mutation.PackageStep) detachedRun {
	h.t.Helper()
	p, err := project.Load(filepath.Join(h.root, project.File))
	if err != nil {
		h.t.Fatal(err)
	}
	tgt := h.tgt
	h.quietly(func() error { return dispatchDetached(h.root, p.Project.Name, phaseID, steps, &tgt, time.Time{}) })
	return recordOf(h.t, h.root, phaseID)
}

// start dispatches a run that will end as how says, "finished", "failed" or "cut", and
// returns once its tool has been told that it has been at it for toldFor. The run
// stops at each of the gates.
func (h *toldHost) start(phaseID, how string, steps []mutation.PackageStep, gates ...string) detachedRun {
	h.t.Helper()
	h.set("how", how)
	h.set("answers", "0 200 0.01\n")
	h.set(holdTool, "")
	for _, g := range gates {
		h.set(g, "")
	}
	rec := h.dispatchRun(phaseID, steps)
	pid := h.pid(rec)
	h.t.Cleanup(func() {
		// A job that has ended is what there should be: no such group, or on macOS one
		// that may not be signalled because only zombies are left in it.
		if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, syscall.EPERM) {
			h.t.Errorf("could not end the job: %v", err)
		}
		for _, g := range []string{holdTool, holdSend, holdCurl} {
			if err := os.RemoveAll(h.file(g)); err != nil {
				h.t.Error(err)
			}
		}
	})
	h.at(rec, holdTool)
	h.startedBefore(rec, time.Now())
	if conf := h.inRun(rec, "push-conf"); len(rec.Channels) > 0 && !strings.Contains(mustRead(h.t, conf), notifyCanary) {
		h.t.Fatal("fixture: the host was not given the token, so nothing could leak it")
	}
	return rec
}

func (h *toldHost) inRun(rec detachedRun, name string) string {
	return filepath.Join(h.runDir(rec.RunID), name)
}

func (h *toldHost) pid(rec detachedRun) int {
	h.t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(mustRead(h.t, h.inRun(rec, "pid"))))
	if err != nil || pid <= 1 {
		h.t.Fatalf("the job's pid is %d (%v)", pid, err)
	}
	return pid
}

func (h *toldHost) jobEnds(pid int) {
	h.t.Helper()
	waitFor(h.t, "the job to end", func() bool { return processEnded(pid) })
}

// kill ends the job and everything it started, at once.
func (h *toldHost) kill(rec detachedRun) {
	h.t.Helper()
	pid := h.pid(rec)
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		h.t.Fatal(err)
	}
	h.jobEnds(pid)
}

// killBeforeItsSend ends a run that is over on record and has not claimed its push, and
// moves all of it so far back that the host has had its chance.
func (h *toldHost) killBeforeItsSend(rec detachedRun) {
	h.t.Helper()
	h.at(rec, holdSend)
	h.kill(rec)
	ended := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(h.inRun(rec, "exit"), ended, ended); err != nil {
		h.t.Fatal(err)
	}
	h.startedBefore(rec, ended)
}

// startedBefore makes the run have started toldFor before end, and some seconds: the
// text is in whole minutes.
func (h *toldHost) startedBefore(rec detachedRun, end time.Time) {
	h.t.Helper()
	mustWrite(h.t, h.inRun(rec, "started"), fmt.Sprintln(end.Add(-toldFor-5*time.Second).Unix()))
}

// pass is one of launchd's.
func (h *toldHost) pass() {
	h.t.Helper()
	if out := mustNotify(h.t, "", "watch", h.dir); out != "" {
		h.t.Errorf("a pass printed %q", out)
	}
}

// TestToldPassHelper is not a test. It is a pass in a process of its own.
func TestToldPassHelper(t *testing.T) {
	sends := os.Getenv(toldHelperEnv)
	if sends == "" {
		t.Skip("only runs as another test's process")
	}
	t.Setenv("HOME", os.Getenv(toldHelperEnv+"_HOME"))
	remote.HostLockPath = os.Getenv(toldHelperEnv + "_LOCK")
	toldSeams(sends)
	if err := watchOnce(os.Getenv(toldHelperEnv + "_REPO")); err != nil {
		t.Fatal(err)
	}
}

func (h *toldHost) passElsewhere() {
	h.t.Helper()
	self, err := os.Executable()
	if err != nil {
		h.t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestToldPassHelper$")
	cmd.Env = append(os.Environ(), toldHelperEnv+"="+h.sends, toldHelperEnv+"_HOME="+os.Getenv("HOME"),
		toldHelperEnv+"_REPO="+h.dir, toldHelperEnv+"_LOCK="+remote.HostLockPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("the pass in another process: %v\n%s", err, out)
	}
}

// sent is the text of every notification sent by who: channelDesktop and channelPush
// for the laptop's, or "host".
func (h *toldHost) sent(who string) []string {
	h.t.Helper()
	files, err := filepath.Glob(filepath.Join(h.sends, who+"-*"))
	if err != nil {
		h.t.Fatal(err)
	}
	var texts []string
	for _, f := range files {
		texts = append(texts, mustRead(h.t, f))
	}
	return texts
}

func (h *toldHost) want(when string, desktop, host, laptop int) {
	h.t.Helper()
	d, p, l := len(h.sent(channelDesktop)), len(h.sent("host")), len(h.sent(channelPush))
	if d != desktop || p != host || l != laptop {
		h.t.Errorf("%s: %d desktop notifications and %d pushes from the host and %d from the laptop, want %d, %d and %d",
			when, d, p, l, desktop, host, laptop)
	}
}

// wantNoToken fails if any file on the host has the token.
func (h *toldHost) wantNoToken() {
	h.t.Helper()
	seen := 0
	err := filepath.WalkDir(h.h.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		seen++
		if strings.Contains(mustRead(h.t, p), "CANARY") {
			h.t.Errorf("the host still has the token, in %s", p)
		}
		return nil
	})
	if err != nil || seen == 0 {
		h.t.Fatalf("read %d files of the host: %v", seen, err)
	}
}

// TestEveryEndIsToldOnce on each channel, whichever of the passes is the first to see
// the end, and in the same words from the host and from the laptop.
func TestEveryEndIsToldOnce(t *testing.T) {
	h := newToldHost(t, "p")
	const before, sending, after, elsewhere = "before the host's send", "during the host's send", "after the host's send", "in a new process"
	hosts, orphans := []string{before, sending, after, elsewhere}, []string{before, after, elsewhere}
	n := 0
	for _, end := range []struct {
		name, how, reason string
		// killed is the gate the job is killed at, and empty for one that sends.
		killed string
		first  []string
	}{
		{"finished", "finished", "", "", hosts},
		{"a package failed", "failed", "no report from ./internal/remote (exit 2)", "", hosts[:3]},
		{"cut short", "cut", "exited 137 before all its packages had run (1 had)", "", hosts[:3]},
		{"killed", "finished", "process gone, and it recorded no exit code", holdTool, orphans},
		{"killed between its end and its send", "finished", "", holdSend, orphans},
	} {
		for _, first := range end.first {
			t.Run(end.name+"/first seen "+first, func(t *testing.T) {
				h.during(t)
				n++
				rec := h.start(fmt.Sprintf("p%d", n), end.how, detachStepsFixture(), holdSend, holdCurl)
				if first == before {
					h.pass()
					h.want("while it runs", 0, 0, 0)
				}
				looked := 0 // whether a pass has seen the end
				look := func(when string) {
					h.pass()
					h.pass()
					looked = 1
					h.want(when, 1, 0, 0)
				}
				host, laptop := 1, 0
				if end.killed != "" {
					host, laptop = 0, 1
				}
				if end.killed == holdTool {
					h.kill(rec)
				} else {
					h.open(holdTool)
					h.at(rec, holdSend)
					if first == before {
						look(before)
					}
				}
				switch end.killed {
				case "":
					h.open(holdSend)
					h.at(rec, holdCurl)
					h.want("once the host sends", looked, 1, 0)
					if first == sending {
						h.pass()
						h.pass()
						h.want(sending, 1, 1, 0)
					}
					pid := h.pid(rec)
					h.open(holdCurl)
					h.jobEnds(pid)
				case holdSend:
					h.killBeforeItsSend(rec)
				}
				if first == elsewhere {
					h.passElsewhere()
					h.want(first, 1, host, laptop)
				}
				h.pass()
				h.pass()
				h.passElsewhere()
				h.want("in the end", 1, host, laptop)
				h.wantNoToken()

				texts := slices.Concat(h.sent(channelDesktop), h.sent("host"), h.sent(channelPush))
				for _, text := range texts {
					if text != texts[0] {
						t.Errorf("the channels do not say the same:\n%s\nand\n%s", texts[0], text)
					}
				}
				if len(texts) == 0 {
					return
				}
				if !strings.Contains(texts[0], "\nElapsed: 3h05m\n") {
					t.Errorf("want 3h05m elapsed:\n%s", texts[0])
				}
				_, reason, _ := strings.Cut(texts[0], "\nReason: ")
				if reason, _, _ = strings.Cut(reason, "\n"); reason != end.reason {
					t.Errorf("the reason is %q, want %q:\n%s", reason, end.reason, texts[0])
				}
				if out := statusOut(t); end.reason != "" && !strings.Contains(out, end.reason) {
					t.Errorf("verify status does not give the reason %q:\n%s", end.reason, out)
				}
				h.quietly(func() error { return cancelDetached(rec.Phase) })
			})
		}
	}
}

// TestTheHostTellsWithoutTheLaptop: from just after the dispatch until long after the
// end, every ssh fails.
func TestTheHostTellsWithoutTheLaptop(t *testing.T) {
	h := newToldHost(t, "p")
	for _, how := range []string{"finished", "failed"} {
		t.Run(how, func(t *testing.T) {
			h.during(t)
			rec := h.start(how, how, detachStepsFixture())
			h.set("down", "")
			defer func() {
				if err := os.Remove(h.file("down")); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the host stays out of reach for the next run: %v", err)
				}
			}()
			h.pass()
			pid := h.pid(rec)
			h.open(holdTool)
			h.jobEnds(pid)
			h.pass()
			h.want("with the host out of reach", 0, 1, 0)
			if got := recordOf(t, h.root, rec.Phase).CheckError; got == "" {
				t.Error("fixture: the passes reached the host")
			}
			h.open("down")
			h.pass()
			h.want("on the first pass that reaches it", 1, 1, 0)
			h.pass()
			h.want("in the end", 1, 1, 0)
			h.quietly(func() error { return cancelDetached(rec.Phase) })
		})
	}
}

// TestARetiredRunIsSilent: nothing is sent for a run once the command that retired it
// has returned, whatever its notification had come to by then.
func TestARetiredRunIsSilent(t *testing.T) {
	const id = "p"
	h := newToldHost(t, id)
	for _, verb := range []struct {
		name, how string
		run       func()
	}{
		{"cancel", "finished", func() { h.quietly(func() error { return cancelDetached(id) }) }},
		{"collect", "finished", func() { h.quietly(func() error { return collectDetached(id) }) }},
		{"replace", "failed", func() {
			// The new run has no channel, so that all that is sent is the old one's.
			// The machine has them on again when the next pass asks.
			h.channels(false)
			defer h.channels(true)
			h.set("how", "finished")
			h.dispatchRun(id, rootSteps(h.t, h.dir))
		}},
	} {
		// retired makes the run and the command, and checks what is there after it.
		retired := func(name string, sent int, do func(t *testing.T)) {
			t.Run(verb.name+"/"+name, func(t *testing.T) {
				h.during(t)
				do(t)
				h.want("when the command has returned", 0, sent, 0)
				h.pass()
				h.pass()
				h.want("after more passes", 0, sent, 0)
				h.wantNoToken()
				if now, err := findDetachedRun(h.root, h.dir, id); err != nil {
					t.Fatal(err)
				} else if now != nil {
					h.jobEnds(h.pid(*now))
					h.quietly(func() error { return cancelDetached(id) })
				}
				h.want("in the end", 0, sent, 0)
			})
		}
		retired("before the send", 0, func(*testing.T) {
			rec := h.start(id, verb.how, rootSteps(h.t, h.dir), holdSend)
			pid := h.pid(rec)
			h.open(holdTool)
			h.at(rec, holdSend)
			verb.run()
			h.open(holdSend)
			h.jobEnds(pid)
		})
		retired("between two attempts", 1, func(t *testing.T) {
			rec := h.start(id, verb.how, rootSteps(h.t, h.dir))
			pid := h.pid(rec)
			h.set("answers", "7 000 0.000000\n0 200 0.01\n")
			h.open(holdTool)
			waitFor(t, "the first attempt", func() bool { return h.exists(h.file("answered-" + rec.RunID + ".1")) })
			time.Sleep(200 * time.Millisecond)
			if processEnded(pid) || h.exists(h.inRun(rec, "push-result")) {
				t.Fatal("fixture: the host does not mean to try again")
			}
			verb.run()
			h.want("when the command returns", 0, 1, 0)
			h.jobEnds(pid)
		})
		retired("between a pass's look and its claim", 0, func(t *testing.T) {
			rec := h.start(id, verb.how, rootSteps(h.t, h.dir), holdSend)
			h.open(holdTool)
			h.killBeforeItsSend(rec)
			h.open(holdSend)
			status := detachStatus
			defer func() { detachStatus = status }()
			looked, goOn := make(chan struct{}), make(chan struct{})
			detachStatus = func(tg remote.Target, runDir string) (remote.RunStatus, error) {
				detachStatus = status
				st, err := status(tg, runDir)
				if v := judgeRun(rec, st); err != nil || v.outcome == outcomeRunning || st.Push.Claimed {
					t.Errorf("fixture: the pass was told %+v, %v", st, err)
				}
				close(looked)
				<-goOn
				return st, err
			}
			// The pass has the goroutine of its own, since the command may end the test.
			passed := make(chan error, 1)
			go func() { passed <- watchOnce(h.dir) }()
			select {
			case <-looked:
			case err := <-passed:
				t.Fatalf("fixture: the pass ended without a look: %v", err)
			}
			func() {
				defer close(goOn)
				verb.run()
			}()
			if err := <-passed; err != nil {
				t.Errorf("the pass: %v", err)
			}
		})
	}
}

// TestNotificationsLeaveNoMarkOnTheRecord: the phase's two files are the same with
// notifications off, delivered and failing.
func TestNotificationsLeaveNoMarkOnTheRecord(t *testing.T) {
	const id = "p"
	h := newToldHost(t, id)
	want := map[string]map[string]any{}
	for _, tc := range []struct {
		name, answer, result string
		on, refuse           bool
		desktop              string
	}{
		{"off", "0 200 0.01\n", "", false, false, ""},
		{"delivered", "0 200 0.01\n", "delivered\n", true, false, localstore.DeliveryDelivered},
		{"failing", "0 403 0.01\n", "failed http 403\n", true, true, localstore.DeliveryFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.during(t)
			h.channels(tc.on)
			if tc.refuse {
				mustWrite(t, filepath.Join(h.sends, "refuse"), "")
			}
			rec := h.start(id, "finished", rootSteps(t, h.dir))
			h.set("answers", tc.answer)
			pid := h.pid(rec)
			h.open(holdTool)
			h.jobEnds(pid)
			h.pass()

			// That it went as the test says.
			result, err := os.ReadFile(h.inRun(rec, "push-result"))
			if err != nil && !os.IsNotExist(err) || string(result) != tc.result {
				t.Errorf("fixture: the host's push came to %q (%v), want %q", result, err, tc.result)
			}
			desktop := ""
			for _, d := range recordOf(t, h.root, id).Deliveries {
				desktop += string(d.State)
			}
			if desktop != tc.desktop {
				t.Errorf("fixture: the laptop's deliveries came to %q, want %q", desktop, tc.desktop)
			}

			h.quietly(func() error { return collectDetached(id) })
			h.wantNoToken()
			testsPath, tomlPath := verify.FilePaths(h.root, id)
			var tests, verdict map[string]any
			if err := json.Unmarshal([]byte(mustRead(t, testsPath)), &tests); err != nil {
				t.Fatal(err)
			}
			if _, err := toml.Decode(mustRead(t, tomlPath), &verdict); err != nil {
				t.Fatal(err)
			}
			for name, record := range map[string]map[string]any{"tests.json": tests, "verify.toml": verdict} {
				got := withoutFields(record, []string{"generated_at", "measured_at"}).(map[string]any)
				if len(got) == 0 {
					t.Fatalf("%s says nothing", name)
				}
				if want[name] == nil {
					want[name] = got
				} else if !reflect.DeepEqual(got, want[name]) {
					t.Errorf("%s is\n%v\nwant what it is with notifications off:\n%v", name, got, want[name])
				}
			}
			for _, p := range []string{testsPath, tomlPath} {
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
