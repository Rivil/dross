package remote

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/notify"
)

// A real detached job that sends its push through the stub curl. setsid and flock
// are stood in for where the machine has none, so all but the lock itself is
// proven on macOS too.

const pushRun = RunsDirName + "/r-1"

type pushJob struct {
	*pusher
	env []string
}

func newPushJob(t *testing.T, answers ...string) *pushJob {
	t.Helper()
	useTempLock(t)
	j := &pushJob{pusher: newPusher(t, answers...)}
	// The dispatch makes the run directory and the private copy itself.
	if err := os.RemoveAll(j.dir); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"setsid": `exec "$@"`, LockTool: "exit 0"} {
		if _, err := exec.LookPath(name); err != nil {
			j.program(name, body)
		}
	}
	return j
}

// program puts a stand-in first on the job's PATH.
func (j *pushJob) program(name, body string) {
	j.t.Helper()
	file := filepath.Join(j.bin, name)
	j.write(file, "#!"+j.bash+"\n"+body+"\n")
	if err := os.Chmod(file, 0o755); err != nil {
		j.t.Fatal(err)
	}
}

// without leaves the job a PATH that has every program but one. It is all of them
// because bash may read the user's startup files, and what those miss they
// complain about in the log.
func (j *pushJob) without(missing string) {
	j.t.Helper()
	bin := j.t.TempDir()
	for _, dir := range append([]string{j.bin}, filepath.SplitList(os.Getenv("PATH"))...) {
		programs, err := os.ReadDir(dir)
		if err != nil {
			continue // a PATH may name a directory that is not there
		}
		for _, p := range programs {
			if p.Name() == missing {
				continue
			}
			// The first directory that has a program is the one that counts.
			if err := os.Symlink(filepath.Join(dir, p.Name()), filepath.Join(bin, p.Name())); err != nil && !os.IsExist(err) {
				j.t.Fatal(err)
			}
		}
	}
	j.env = append(j.env, "PATH="+bin)
}

// dispatch runs the real script, after pre.
func (j *pushJob) dispatch(pre string, argv []string, push ...PushSpec) {
	j.t.Helper()
	tgt := lockedTarget()
	tgt.Workdir = j.work
	script, err := DetachScript(tgt, pushRun, argv, time.Time{}, push...)
	if err != nil {
		j.t.Fatal(err)
	}
	if out := j.sh(pre+script, j.env...); out != "" {
		j.t.Errorf("the dispatch printed %q", out)
	}
	pid := j.pid()
	j.t.Cleanup(func() { killGroup(pid) })
}

func (j *pushJob) pid() int {
	j.t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(j.read(filepath.Join(j.dir, "pid"))))
	if err != nil || pid <= 1 {
		j.t.Fatalf("the dispatch recorded pid %d (%v)", pid, err)
	}
	return pid
}

func (j *pushJob) until(what string, ok func() bool) {
	j.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	j.t.Fatalf("never saw %s\nlog:\n%s", what, j.read(filepath.Join(j.dir, logFile)))
}

// sent waits for the sender to be done.
func (j *pushJob) sent() {
	j.t.Helper()
	j.until("a push result", func() bool { return j.read(filepath.Join(j.dir, pushResultFile)) != "" })
}

func (j *pushJob) status() RunStatus {
	j.t.Helper()
	return statusOf(j.t, j.bash, j.work, pushRun, j.bin)
}

// left is every file of the run directory but the push's own, and but those that
// differ between any two runs.
func (j *pushJob) left() map[string]string {
	j.t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(j.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		switch d.Name() {
		case "pid", selfFile, "started", pushConfFile, pushResultFile:
			return nil
		}
		rel, err := filepath.Rel(j.dir, p)
		got[rel] = j.read(p)
		return err
	})
	if err != nil {
		j.t.Fatal(err)
	}
	return got
}

// reports is a tool whose one package leaves a report, and which ends with code.
func reports(code string) []string {
	return []string{"bash", "-c", "echo measuring; mkdir " + pushRun + "/reports; echo '{}' > " + pushRun + "/reports/a.json; " +
		"echo '0 yes ./a' >> " + pushRun + "/" + packagesFile + "; exit " + code}
}

// TestDetachScriptWithoutAPush holds the script to the bytes it had before there
// were pushes.
func TestDetachScriptWithoutAPush(t *testing.T) {
	got, err := DetachScript(lockedTarget(), ".dross-runs/r1", []string{"gremlins", "un leash"}, time.Unix(1800000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	lock, err := LockPrelude(LockSpec{Holder: lockedTarget().Lock.Holder, Wait: Forever})
	if err != nil {
		t.Fatal(err)
	}
	inner := `printf '%s\n' "$$" > '.dross-runs/r1/self.tmp' && mv -f '.dross-runs/r1/self.tmp' '.dross-runs/r1/self'
__t=1800000000; __n=$(date +%s); if [ "$__t" -gt "$__n" ]; then sleep $((__t - __n)); fi
` + lock + `if [ "$__lock" = noflock ]; then printf '%s\n' 'flock is not installed on this host — the host lock needs it and the run did not start; run dross doctor'; printf '%s\n' 127 > '.dross-runs/r1/exit.tmp' && mv -f '.dross-runs/r1/exit.tmp' '.dross-runs/r1/exit'; printf '%s' finished > '.dross-runs/r1/state.tmp' && mv -f '.dross-runs/r1/state.tmp' '.dross-runs/r1/state'; elif [ "$__lock" != acquired ]; then printf '%s\n' 'the host lock could not be taken and the run did not start; see the lock= line above'; printf '%s\n' 126 > '.dross-runs/r1/exit.tmp' && mv -f '.dross-runs/r1/exit.tmp' '.dross-runs/r1/exit'; printf '%s' finished > '.dross-runs/r1/state.tmp' && mv -f '.dross-runs/r1/state.tmp' '.dross-runs/r1/state'; else
date +%s > '.dross-runs/r1/started.tmp' && mv -f '.dross-runs/r1/started.tmp' '.dross-runs/r1/started'; printf '%s' running > '.dross-runs/r1/state.tmp' && mv -f '.dross-runs/r1/state.tmp' '.dross-runs/r1/state'; 'gremlins' 'un leash'; __c=$?; printf '%s\n' "$__c" > '.dross-runs/r1/exit.tmp' && mv -f '.dross-runs/r1/exit.tmp' '.dross-runs/r1/exit'; printf '%s' finished > '.dross-runs/r1/state.tmp' && mv -f '.dross-runs/r1/state.tmp' '.dross-runs/r1/state'; fi`
	want := `cd '/srv/x' || exit 1
mkdir -p '.dross-runs/r1' || exit 1
printf '%s' 'scheduled' > '.dross-runs/r1/state.tmp' && mv -f '.dross-runs/r1/state.tmp' '.dross-runs/r1/state' || exit 1
: > '.dross-runs/r1/packages' || exit 1
cat '/proc/sys/kernel/random/boot_id' 2>/dev/null > '.dross-runs/r1/boot.tmp' && mv -f '.dross-runs/r1/boot.tmp' '.dross-runs/r1/boot'
setsid nohup bash -c ` + shellQuote(inner) + ` > '.dross-runs/r1/log' 2>&1 < /dev/null &
printf '%s\n' "$!" > '.dross-runs/r1/pid.tmp' && mv -f '.dross-runs/r1/pid.tmp' '.dross-runs/r1/pid'
`
	if got := withoutToolchain(t, withoutRegistration(t, got)); got != want {
		t.Errorf("the script is\n%s\nwant\n%s", got, want)
	}
}

// withoutRegistration takes the two steps that register lockedTarget()'s run out
// of a dispatch: the one it begins with, and the one that adds the job.
func withoutRegistration(t *testing.T, script string) string {
	t.Helper()
	register, err := registerOrStop(lockedTarget())
	if err != nil {
		t.Fatal(err)
	}
	addJob, err := registerJob(lockedTarget())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(script, register) {
		t.Fatalf("the script does not begin with the registration:\n%s", script)
	}
	for _, step := range []string{register, addJob} {
		if n := strings.Count(script, step); step == "" || n != 1 {
			t.Fatalf("a registration step is there %d times, want once:\n%s\nin\n%s", n, step, script)
		}
		script = strings.Replace(script, step, "", 1)
	}
	return script
}

// TestDetachScriptKeepsTheChannelOutOfTheJob: the job's text is an argv, which
// every user of the host can read. The text before the push is the same as for a
// run without one.
func TestDetachScriptKeepsTheChannelOutOfTheJob(t *testing.T) {
	build := func(push ...PushSpec) string {
		t.Helper()
		script, err := DetachScript(lockedTarget(), ".dross-runs/r1", []string{"gremlins"}, time.Time{}, push...)
		if err != nil {
			t.Fatal(err)
		}
		return script
	}
	with := build(pushSpec)
	job := detachInner(t, with)
	for _, secret := range []string{pushToken, pushTopic, "canaryserver"} {
		if strings.Contains(job, secret) {
			t.Errorf("%s is in the job's argv:\n%s", secret, job)
		}
		if n := strings.Count(with, secret); n != 1 {
			t.Errorf("%s is in the script %d times, want once", secret, n)
		}
	}
	if !strings.HasPrefix(job, detachInner(t, build())) {
		t.Errorf("a push changes the run itself:\n%s", job)
	}

	for name, push := range map[string][]PushSpec{"no channel": {{}}, "two": {pushSpec, pushSpec}} {
		if script, err := DetachScript(lockedTarget(), ".dross-runs/r1", []string{"gremlins"}, time.Time{}, push...); err == nil {
			t.Errorf("%s: accepted:\n%s", name, script)
		} else if strings.Contains(err.Error(), "CANARY") {
			t.Errorf("%s: the error carries the channel: %v", name, err)
		}
	}
}

// TestPushFollowsEveryEnd once, in the words the laptop has for it.
func TestPushFollowsEveryEnd(t *testing.T) {
	for _, tc := range []struct {
		name    string
		argv    []string
		prepare func(j *pushJob)
		reason  string // empty for a run that finished
		started bool
	}{
		{name: "finished", argv: reports("0"), started: true},
		{name: "no flock", argv: reports("0"), prepare: func(j *pushJob) { j.without(LockTool) },
			reason: "exited 127 and no package wrote a report"},
		{name: "lock not taken", argv: reports("0"), prepare: func(j *pushJob) { j.program(LockTool, "exit 1") },
			reason: "exited 126 and no package wrote a report"},
		{name: "tool cannot be run", argv: []string{"bash", "-c", "exit 126"}, started: true,
			reason: "exited 126 and no package wrote a report"},
		{name: "no such tool", argv: []string{"no-such-tool-of-dross"}, started: true,
			reason: "exited 127 and no package wrote a report"},
		{name: "cannot enter the tree", argv: []string{"bash", "-c", "cd /no/such/tree || exit 1"}, started: true,
			reason: "exited 1 and no package wrote a report"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := newPushJob(t, "0 200 0.01")
			if tc.prepare != nil {
				tc.prepare(j)
			}
			j.dispatch("", tc.argv, pushSpec)
			j.sent()
			j.want(1, "delivered")

			end := notify.End{Run: notify.Run{Project: "dross", Phase: "p", Host: host}, Reason: tc.reason}
			if tc.reason == "" {
				end.Outcome = notify.Finished
			}
			if tc.started {
				end.Started = time.Now()
				end.Ended = end.Started
			}
			title, body := end.Text()
			if got := j.read(filepath.Join(j.stub, "body.1")); got != body {
				t.Errorf("body\n%s\nwant\n%s", got, body)
			}
			if argv := j.read(filepath.Join(j.stub, "argv.1")); !strings.Contains(argv, "\nTitle: "+title+"\n") {
				t.Errorf("want title %q:\n%s", title, argv)
			}
		})
	}
}

// TestPushStartsWhenTheRunIsOver: when curl starts, the end is on record and the
// host lock is free for another process.
func TestPushStartsWhenTheRunIsOver(t *testing.T) {
	needFlock(t)
	j := newPushJob(t, "0 200 0.01")
	seen := shellQuote(filepath.Join(j.stub, "seen"))
	ask := "flock -n -E 75 " + shellQuote(HostLockPath) + " true; echo \"lock $?\" >> " + seen
	j.write(filepath.Join(j.stub, "during"), "{ cat "+shellQuote(filepath.Join(j.dir, "exit"))+" "+
		shellQuote(filepath.Join(j.dir, "state"))+"; echo; } >> "+seen+"\n"+ask+"\n")
	j.dispatch("", []string{"bash", "-c", ask + "; exit 3"}, pushSpec)
	j.sent()
	if got := j.read(filepath.Join(j.stub, "seen")); got != "lock 75\n3\nfinished\nlock 0\n" {
		t.Errorf("saw %q, want the lock held by the run, then its end on record, then the lock free", got)
	}
}

// TestPushThatFailsChangesNothing that the run is judged or collected by.
func TestPushThatFailsChangesNothing(t *testing.T) {
	for _, code := range []string{"0", "3"} {
		t.Run("exit "+code, func(t *testing.T) {
			plain := newPushJob(t)
			plain.dispatch("", reports(code))
			plain.until("the end", func() bool { return plain.read(filepath.Join(plain.dir, "state")) == "finished" })
			want := plain.left()
			if want["exit"] != code+"\n" || want["reports/a.json"] != "{}\n" || want[packagesFile] != "0 yes ./a\n" ||
				!strings.Contains(want[logFile], "measuring\n") {
				t.Fatalf("control: the run left %q", want)
			}
			same := func(t *testing.T, j *pushJob) {
				t.Helper()
				if got := j.left(); !reflect.DeepEqual(got, want) {
					t.Errorf("the run left\n%q\nwant\n%q", got, want)
				}
			}

			t.Run("refused", func(t *testing.T) {
				j := newPushJob(t, "0 403 0.01")
				j.dispatch("", reports(code), pushSpec)
				j.sent()
				j.want(1, "failed http 403")
				same(t, j)
			})
			t.Run("no curl", func(t *testing.T) {
				j := newPushJob(t)
				j.without("curl")
				j.dispatch("", reports(code), pushSpec)
				j.sent()
				j.want(0, "failed no-curl")
				same(t, j)
			})
			// The outer script's printf stops half-way, as on a full disk.
			t.Run("no private copy", func(t *testing.T) {
				j := newPushJob(t, "0 200 0.01")
				j.dispatch("printf() { case \"$*\" in *'url = '*) builtin printf half; return 1 ;; esac; builtin printf \"$@\"; }\n",
					reports(code), pushSpec)
				j.sent()
				j.want(0, "failed no-config")
				same(t, j)
				if got := j.status().Push; got != (PushStatus{Claimed: true, Result: PushFailedNoConfig}) {
					t.Errorf("Push = %+v, want why nothing was sent", got)
				}
			})
			t.Run("hanging", func(t *testing.T) {
				j := newPushJob(t, "28 000 0.01")
				release := filepath.Join(j.stub, "release")
				j.write(filepath.Join(j.stub, "during"), "for ((i = 0; i < 200; i++)); do [ -e "+shellQuote(release)+" ] && break; sleep 0.1; done\n")
				j.dispatch("", reports(code), pushSpec)
				j.until("the call", func() bool { return j.calls() == 1 })

				same(t, j)
				st := j.status()
				if st.State != "finished" || !st.HasExit || strconv.Itoa(st.ExitCode) != code {
					t.Errorf("a job that is sending reads as %+v, want finished with exit %s", st, code)
				}
				if st.Liveness == LivenessDead || st.Liveness == LivenessRebooted {
					t.Errorf("a job that is sending reads as %v", st.Liveness)
				}
				if st.Push != (PushStatus{Claimed: true}) {
					t.Errorf("Push = %+v, want claimed by the host with no result", st.Push)
				}

				j.write(release, "")
				j.sent()
				j.want(1, "failed curl 28")
				same(t, j)
				if got := j.status().Push; got != (PushStatus{Claimed: true, Result: PushFailedCurl, Code: 28}) {
					t.Errorf("Push = %+v, want curl's failure", got)
				}
			})
		})
	}
}

// TestKilledJobSendsNothing, and the laptop can still claim its push.
func TestKilledJobSendsNothing(t *testing.T) {
	j := newPushJob(t, "0 200 0.01")
	file := func(name string) string { return filepath.Join(j.stub, name) }
	exists := func(name string) func() bool {
		return func() bool { _, err := os.Stat(file(name)); return err == nil }
	}
	j.dispatch("", []string{"bash", "-c", ": > " + shellQuote(file("began")) + "; for ((i = 0; i < 200; i++)); do [ -e " +
		shellQuote(file("release")) + " ] && break; sleep 0.1; done; : > " + shellQuote(file("ended"))}, pushSpec)
	j.until("the tool start", exists("began"))
	if err := syscall.Kill(j.pid(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// A job that was still there would go on to its push once the tool ends.
	j.write(file("release"), "")
	j.until("the tool end", exists("ended"))
	time.Sleep(300 * time.Millisecond)
	if st := j.status(); st.HasExit || st.Push != (PushStatus{}) || j.calls() != 0 {
		t.Errorf("after %d calls the killed run is %+v, want no exit code and no push", j.calls(), st)
	}
	if got := j.claim(); got != PushWon {
		t.Errorf("the laptop's claim = %q, want won", got)
	}
	if got := j.status().Push; got != (PushStatus{Claimed: true, ByLaptop: true}) {
		t.Errorf("Push = %+v, want claimed by the laptop", got)
	}
}

// TestStatusAsksForTheProcessBeforeThePush: a sender records its result and
// leaves in between. Asked the other way round, the result is missed and then
// nobody is there: a push that arrived, reported as cut short.
func TestStatusAsksForTheProcessBeforeThePush(t *testing.T) {
	h := newFakeHost(t)
	h.files(map[string]string{"state": "finished", "exit": "0\n", "pid": "4242\n", "self": "4242\n", "boot": bootNow, "packages": ""})
	h.mkdir(filepath.Join(h.work, h.run, pushClaimDir))
	h.process(livePID, "S (sleeping)", jobArgv(t)...)
	h.hook("state", pushResultFile, "echo delivered > "+shellQuote(filepath.Join(h.work, h.run, pushResultFile))+
		"; rm -r "+shellQuote(filepath.Join(h.proc, strconv.Itoa(livePID))))
	st := h.status()
	h.fired()
	if st.Push != (PushStatus{Claimed: true, Result: PushDelivered}) || st.Liveness != LivenessAlive {
		t.Errorf("Push = %+v with the process %v; want it alive when asked, and the push delivered", st.Push, st.Liveness)
	}
}

// TestStatusSaysWhenTheRunEnded and when its log was last written.
func TestStatusSaysWhenTheRunEnded(t *testing.T) {
	h := newFakeHost(t)
	stamp := func(name string, ago time.Duration) time.Time {
		t.Helper()
		when := time.Now().Add(-ago).Truncate(time.Second)
		if err := os.Chtimes(filepath.Join(h.work, h.run, name), when, when); err != nil {
			t.Fatal(err)
		}
		return when
	}
	h.files(map[string]string{"state": "running", logFile: "x\n"})
	logged := stamp(logFile, time.Hour)
	if st := h.status(); !st.Ended.IsZero() || !st.LastLog.Equal(logged) {
		t.Errorf("ended %v, last log %v; want no end and %v", st.Ended, st.LastLog, logged)
	}
	h.files(map[string]string{"exit": "0\n"})
	ended := stamp("exit", 8*time.Hour)
	st := h.status()
	if !st.Ended.Equal(ended) || !st.LastLog.Equal(logged) {
		t.Errorf("ended %v, last log %v; want %v and %v", st.Ended, st.LastLog, ended, logged)
	}
	if ago := st.Now.Sub(st.Ended); ago < 8*time.Hour || ago > 8*time.Hour+time.Minute {
		t.Errorf("the run has been over for %v, want 8h", ago)
	}
}
