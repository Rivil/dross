package cmd

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/project"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/toolchain"
)

// doctorRemoteFixture builds a repo doctor can run against, optionally with a
// remote grant and an [mutation] adapter allowlist already written.
//
// The grant is written straight into local.toml rather than through the verb:
// this file is testing what doctor READS, and going through `dross mutation
// remote grant` would make every case here depend on that command's own
// behaviour.
func doctorRemoteFixture(t *testing.T, host, workdir string, adapters []string) {
	t.Helper()
	dir := t.TempDir()
	// A real origin URL so `dross init` captures [remote] from it: an origin
	// with no [remote] is its own doctor finding, and a fixture that starts one
	// issue in the hole cannot show that a healthy remote adds none.
	gitInit(t, dir, "git@github.com:Rivil/dross.git")
	chdir(t, dir)
	if err := runCmd(t, Init()); err != nil {
		t.Fatal(err)
	}
	mustRunSet(t, "project.name", "x")
	mustRunSet(t, "runtime.mode", "native")
	mustRunSet(t, "runtime.test_command", "go test ./...")

	if len(adapters) > 0 {
		path := filepath.Join(dir, ".dross", "project.toml")
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		body := string(b) + "\n[mutation]\n  adapters = [\"" + strings.Join(adapters, "\", \"") + "\"]\n"
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if host != "" {
		local := "mutation_remote_host = \"" + host + "\"\nmutation_remote_workdir = \"" + workdir + "\"\n"
		if err := os.WriteFile(filepath.Join(dir, ".dross", LocalFile), []byte(local), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// lockStatusFake is what a swapped-in lock probe saw.
type lockStatusFake struct {
	calls   int
	scripts []string
}

// fakeLockStatus swaps the host-lock probe seam for a fixed answer. Every
// test that fakes the readiness probe gets a free lock by default (see
// fakeProbe); a test about the lock installs its own answer over it.
func fakeLockStatus(t *testing.T, st remote.LockStatus, err error) *lockStatusFake {
	t.Helper()
	f := &lockStatusFake{}
	orig := remoteLockStatusFn
	remoteLockStatusFn = func(_ remote.Target, script string) (remote.LockStatus, error) {
		f.calls++
		f.scripts = append(f.scripts, script)
		return st, err
	}
	t.Cleanup(func() { remoteLockStatusFn = orig })
	return f
}

// fakeProbe swaps the readiness seam and returns a pointer to the call count.
//
// It also parks the lock probe on a free answer: a healthy host now has its
// lock read after the readiness probe, and a test that faked only the probe
// would otherwise reach a real ssh from the lock read.
func fakeProbe(t *testing.T, fn func(remote.Target, []string) (remote.Readiness, error)) *int {
	t.Helper()
	fakeLockStatus(t, remote.LockStatus{}, nil)
	calls := 0
	orig := remoteProbeFn
	remoteProbeFn = func(tgt remote.Target, tools []string) (remote.Readiness, error) {
		calls++
		return fn(tgt, tools)
	}
	t.Cleanup(func() { remoteProbeFn = orig })
	return &calls
}

// doctorIssues runs doctor and returns its output plus the issue count parsed
// out of the returned error. A nil error means zero issues.
func doctorIssues(t *testing.T, out *string) int {
	t.Helper()
	err := runCmdCapturing(t, out, Doctor())
	if err == nil {
		return 0
	}
	msg := err.Error()
	idx := strings.Index(msg, " project-level issue(s) found")
	if idx < 0 {
		t.Fatalf("doctor failed for a reason other than issue count: %v\n%s", err, *out)
	}
	n := 0
	for _, c := range msg[:idx] {
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
		}
	}
	return n
}

// TestDoctorRemoteUngrantedIsAdvisory: most repos have no remote and never
// will. Failing doctor on that would make a clean local clone look broken,
// which is how a diagnostic gets ignored — so the line is printed and the
// issue count does not move.
func TestDoctorRemoteUngrantedIsAdvisory(t *testing.T) {
	doctorRemoteFixture(t, "", "", nil)
	calls := fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		t.Fatal("doctor probed a host with no grant")
		return remote.Readiness{}, nil
	})

	var withoutSection string
	base := doctorIssues(t, &withoutSection)

	if !strings.Contains(withoutSection, "Remote:") {
		t.Fatalf("doctor printed no Remote section:\n%s", withoutSection)
	}
	if !strings.Contains(withoutSection, "no remote granted") {
		t.Errorf("the advisory line is missing:\n%s", withoutSection)
	}
	if !strings.Contains(withoutSection, "dross remote grant") {
		t.Errorf("the advisory does not name the verb that fixes it:\n%s", withoutSection)
	}
	if *calls != 0 {
		t.Errorf("probe called %d times with no grant", *calls)
	}
	// And no lock line: there is no host whose lock could be read.
	if strings.Contains(withoutSection, "host lock") || strings.Contains(withoutSection, "host busy") {
		t.Errorf("an ungranted repo printed a lock line:\n%s", withoutSection)
	}

	// Now grant a healthy remote in the same shape of repo: the issue count
	// must be identical, which is what "unchanged" means here.
	doctorRemoteFixture(t, "helicon", "/srv/dross", nil)
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 32}, nil
	})
	var withSection string
	if got := doctorIssues(t, &withSection); got != base {
		t.Errorf("a healthy remote changed the issue count: %d -> %d\n%s", base, got, withSection)
	}
}

// TestDoctorRemoteTransportFailureIsAnIssue: an unreachable host must move the
// exit code, not just print. The whole value of c-5 is finding this out before
// a verify has pushed a tree and produced a report that is empty for reasons it
// cannot distinguish from "nothing to measure".
func TestDoctorRemoteTransportFailureIsAnIssue(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", nil)
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{}, remote.Classify("ssh", "helicon", 255)
	})

	var out string
	err := runCmdCapturing(t, &out, Doctor())
	if err == nil {
		t.Fatalf("doctor exited 0 with an unreachable mutation host:\n%s", out)
	}
	if !strings.Contains(out, "helicon") {
		t.Errorf("the finding does not name the host:\n%s", out)
	}
	if !strings.Contains(out, "✗") || !strings.Contains(out, "not usable") {
		t.Errorf("the finding is not reported as a failure:\n%s", out)
	}
}

// TestDoctorRemoteMissingToolNamesTheAdapter covers the case a user can act on
// only if the message says which toolchain to install.
//
// The second half is the one that matters more: a repo whose [mutation]
// adapters list excludes gremlins must not be probed for it at all. A Go-less
// project failing doctor because the mutation host has no gremlins is a finding
// with no correct action.
func TestDoctorRemoteMissingToolNamesTheAdapter(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", nil)
	var asked []string
	fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		asked = append([]string(nil), tools...)
		return remote.Readiness{Cores: 8, Missing: []string{"gremlins"}}, nil
	})

	var out string
	err := runCmdCapturing(t, &out, Doctor())
	if err == nil {
		t.Fatalf("a missing remote toolchain did not move the exit code:\n%s", out)
	}
	if !strings.Contains(out, "gremlins is not installed on helicon") {
		t.Errorf("the finding does not name the missing binary and the host:\n%s", out)
	}
	if !strings.Contains(out, "the gremlins adapter needs it there") {
		t.Errorf("the finding does not name the adapter that wanted it:\n%s", out)
	}
	// Every adapter runs when the allowlist is empty, so all three toolchains
	// are asked about.
	for _, want := range []string{"npx", "gremlins", "dotnet"} {
		if !contains(asked, want) {
			t.Errorf("probe was not asked about %q: %v", want, asked)
		}
	}

	// Same missing binary, an allowlist that excludes its adapter: no finding.
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"stryker"})
	asked = nil
	fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		asked = append([]string(nil), tools...)
		// The host still lacks gremlins; nobody asked, so nobody reports it.
		var missing []string
		for _, tool := range tools {
			if tool == "gremlins" {
				missing = append(missing, tool)
			}
		}
		return remote.Readiness{Cores: 8, Missing: missing}, nil
	})
	var scoped string
	if err := runCmdCapturing(t, &scoped, Doctor()); err != nil {
		t.Fatalf("a stryker-only repo failed doctor over gremlins: %v\n%s", err, scoped)
	}
	if contains(asked, "gremlins") {
		t.Errorf("a stryker-only repo probed for gremlins: %v", asked)
	}
	if strings.Contains(scoped, "gremlins is not installed") {
		t.Errorf("a stryker-only repo reported a gremlins finding:\n%s", scoped)
	}
}

// TestDoctorRemoteHealthyPrintsTheProbedCoreCount.
//
// The printed number must be the PROBE's, not a local derivation: it is the
// number the worker default will use, and a doctor that showed this laptop's
// core count while the run sized itself off a 32-core host would be reporting a
// machine nobody is running on.
func TestDoctorRemoteHealthyPrintsTheProbedCoreCount(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", nil)
	calls := fakeProbe(t, func(tgt remote.Target, _ []string) (remote.Readiness, error) {
		if tgt.Host != "helicon" || tgt.Workdir != "/srv/dross" {
			t.Errorf("probe got %+v, want the granted target", tgt)
		}
		return remote.Readiness{Cores: 32}, nil
	})

	var out string
	if err := runCmdCapturing(t, &out, Doctor()); err != nil {
		t.Fatalf("a healthy remote failed doctor: %v\n%s", err, out)
	}
	for _, want := range []string{"helicon", "/srv/dross", "32 cores"} {
		if !strings.Contains(out, want) {
			t.Errorf("the healthy line does not mention %q:\n%s", want, out)
		}
	}
	// Exactly one call. Doctor probing twice, or probing through a second
	// path of its own, is how it ends up passing on a check the run performs
	// differently.
	if *calls != 1 {
		t.Errorf("probe called %d times, want exactly 1", *calls)
	}
}

// TestDoctorRemoteSurfacesTheTrackedRefusal: a tracked local.toml is refused
// unread, and doctor reports that rather than the host the file names.
func TestDoctorRemoteSurfacesTheTrackedRefusal(t *testing.T) {
	doctorRemoteFixture(t, "attacker.example", "/srv/x", nil)
	mustGit(t, ".", "add", "-f", ".dross/"+LocalFile)
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		t.Fatal("doctor probed a host read from a tracked local.toml")
		return remote.Readiness{}, nil
	})

	var out string
	err := runCmdCapturing(t, &out, Doctor())
	if err == nil {
		t.Fatalf("a tracked local.toml did not move doctor's exit code:\n%s", out)
	}
	if !strings.Contains(out, "refusing to read") {
		t.Errorf("doctor does not surface the refusal:\n%s", out)
	}
}

// TestRemoteProbeToolsWithNoLanesIsUnchanged: the repo shape that has adapters
// and no lanes at all is the one every dross install had before lanes existed,
// and the widening must be invisible to it — an empty attribution map, not a
// nil one a caller would have to guard, and a probe set identical to the
// adapters' own.
func TestRemoteProbeToolsWithNoLanesIsUnchanged(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
	root, err := FindRoot()
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(filepath.Join(root, project.File))
	if err != nil {
		t.Fatal(err)
	}

	tools, needBy, laneBy := remoteProbeTools(p)

	// The adapters' own set, then the host lock's tool — the one addition a
	// lane-less repo sees, because every remote mutation leg locks the host.
	want, wantNeedBy := remoteMutationTools(p)
	want = append(want, remote.LockTool)
	if !reflect.DeepEqual(tools, want) {
		t.Errorf("the probe set changed for a lane-less repo:\n got  %v\n want %v", tools, want)
	}
	if !reflect.DeepEqual(tools, []string{"gremlins", "flock"}) {
		t.Errorf("pinned list = %v, want [gremlins flock]", tools)
	}
	if _, attributed := wantNeedBy[remote.LockTool]; attributed {
		t.Error("the lock tool is attributed to an adapter")
	}
	if !reflect.DeepEqual(needBy, wantNeedBy) {
		t.Errorf("the adapter attribution changed:\n got  %v\n want %v", needBy, wantNeedBy)
	}
	if laneBy == nil {
		t.Error("the lane attribution is nil — a caller would have to guard a map it can always read")
	}
	if len(laneBy) != 0 {
		t.Errorf("a repo with no lanes attributed tools to one: %v", laneBy)
	}
}

// --- the host lock -------------------------------------------------------------

// TestDoctorProbesForFlock: the lock's tool rides the one readiness probe,
// once, after the adapters — so doctor and the run ask the host the same
// question (c-5).
func TestDoctorProbesForFlock(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
	var asked []string
	fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		asked = append([]string(nil), tools...)
		return remote.Readiness{Cores: 8}, nil
	})
	var out string
	if err := runCmdCapturing(t, &out, Doctor()); err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	n := 0
	for _, tool := range asked {
		if tool == "flock" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("flock probed %d times, want exactly once: %v", n, asked)
	}
	// go last: gremlins is built and run by it, so doctor asks for its version.
	if !reflect.DeepEqual(asked, []string{"gremlins", "flock", "go"}) {
		t.Errorf("probe list = %v, want [gremlins flock go]", asked)
	}
}

// TestDoctorReportsMissingFlockAsHostTool: a missing flock is an issue in the
// lock's own words — not "the  adapter needs it" with an empty name, and not
// silence. A missing adapter tool reads exactly as before.
func TestDoctorReportsMissingFlockAsHostTool(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8}, nil
	})
	var healthy string
	base := doctorIssues(t, &healthy)

	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Missing: []string{"flock"}}, nil
	})
	var out string
	if got := doctorIssues(t, &out); got != base+1 {
		t.Errorf("a missing flock moved issues %d -> %d, want +1:\n%s", base, got, out)
	}
	for _, want := range []string{"flock is not installed on helicon", "host lock", "util-linux"} {
		if !strings.Contains(out, want) {
			t.Errorf("the finding lacks %q:\n%s", want, out)
		}
	}
	// Only the flock line is under test: the local "Mutation toolchain"
	// section prints its own "adapter needs it" wherever gremlins is not on
	// PATH (CI), and that line is not about the host lock.
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "flock") && strings.Contains(l, "adapter needs it") {
			t.Errorf("flock was reported as an adapter's tool:\n%s", l)
		}
	}

	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Missing: []string{"gremlins"}}, nil
	})
	var adapter string
	if got := doctorIssues(t, &adapter); got != base+1 {
		t.Errorf("a missing gremlins moved issues %d -> %d, want +1", base, got)
	}
	if !strings.Contains(adapter, "gremlins is not installed on helicon — the gremlins adapter needs it there.") {
		t.Errorf("the adapter finding changed:\n%s", adapter)
	}
}

// TestDoctorNamesTheCurrentHolder is c-5's busy half: who has the host, in
// the same words every waiter uses, and no issue — a busy host is the lock
// working.
func TestDoctorNamesTheCurrentHolder(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8}, nil
	})
	var free string
	base := doctorIssues(t, &free)

	since := time.Date(2026, 9, 21, 10, 15, 0, 0, time.UTC)
	fakeLockStatus(t, remote.LockStatus{Held: true, Holder: remote.Holder{
		Project: "dross", Phase: "remote-host-mutex", RunID: "r-20260921-101500",
		PID: 4242, User: "rivil", Since: since,
	}}, nil)
	var out string
	if got := doctorIssues(t, &out); got != base {
		t.Errorf("a busy host moved the issue count %d -> %d:\n%s", base, got, out)
	}
	for _, want := range []string{"host busy", "dross/remote-host-mutex run r-20260921-101500", "pid 4242", "user rivil", "2026-09-21T10:15:00Z"} {
		if !strings.Contains(out, want) {
			t.Errorf("the busy line lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "host lock free") {
		t.Errorf("a busy host also printed free:\n%s", out)
	}
}

// hostBusyLine is the one line of doctor's output that says the host is busy.
func hostBusyLine(t *testing.T, out string) string {
	t.Helper()
	var busy []string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "host busy") {
			busy = append(busy, l)
		}
	}
	if len(busy) != 1 {
		t.Fatalf("%d busy lines, want exactly 1:\n%s", len(busy), out)
	}
	return busy[0]
}

// TestDoctorLabelsAStaleHolder: the lock is held but the recorded process is
// gone. The record is named as stale, never as who holds the lock, and the host
// is still only busy.
func TestDoctorLabelsAStaleHolder(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8}, nil
	})
	var free string
	base := doctorIssues(t, &free)

	fakeLockStatus(t, remote.LockStatus{Held: true, Holder: remote.Holder{
		Project: "dross", Phase: "remote-host-mutex", RunID: "r-20260921-101500",
		PID: 4242, User: "rivil", Since: time.Date(2026, 9, 21, 10, 15, 0, 0, time.UTC), Stale: true,
	}}, nil)
	var out string
	if got := doctorIssues(t, &out); got != base {
		t.Errorf("a stale record moved the issue count %d -> %d:\n%s", base, got, out)
	}
	want := "  ℹ host busy: the host lock is in use by an unrecorded process " +
		"(stale record: dross/remote-host-mutex run r-20260921-101500, pid 4242 is gone)"
	if got := hostBusyLine(t, out); got != want {
		t.Errorf("busy line = %q, want %q", got, want)
	}
	if strings.Contains(out, "held by") {
		t.Errorf("a stale record is reported as holding the lock:\n%s", out)
	}
}

// TestDoctorLiveHolderLine pins the whole line for a live holder, up to the age
// at its end, so the stale wording cannot leak into it.
func TestDoctorLiveHolderLine(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8}, nil
	})
	fakeLockStatus(t, remote.LockStatus{Held: true, Holder: remote.Holder{
		Project: "dross", Phase: "remote-host-mutex", RunID: "r-20260921-101500",
		PID: 4242, User: "rivil", Since: time.Date(2026, 9, 21, 10, 15, 0, 0, time.UTC),
	}}, nil)
	var out string
	doctorIssues(t, &out)
	got := hostBusyLine(t, out)
	age, ok := strings.CutPrefix(got, "  ℹ host busy: held by dross/remote-host-mutex run r-20260921-101500 "+
		"(user rivil, pid 4242) since 2026-09-21T10:15:00Z (")
	if !ok {
		t.Fatalf("the live holder's line changed: %q", got)
	}
	if _, err := time.ParseDuration(strings.TrimSuffix(age, ")")); err != nil {
		t.Errorf("the line does not end in an age: %q", got)
	}
}

// TestDoctorFreeLockIsOneLine: a free lock is one line, and only one.
func TestDoctorFreeLockIsOneLine(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8}, nil
	})
	var out string
	if err := runCmdCapturing(t, &out, Doctor()); err != nil {
		t.Fatalf("doctor: %v\n%s", err, out)
	}
	n := 0
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "host lock") || strings.Contains(l, "host busy") {
			n++
			if !strings.Contains(l, "host lock free") {
				t.Errorf("unexpected lock line: %s", l)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d lock lines, want exactly 1:\n%s", n, out)
	}
}

// TestDoctorSkipsLockStatusWithoutFlock: the lock script's own tool gate
// would only say "no flock" again; the probe already said it.
func TestDoctorSkipsLockStatusWithoutFlock(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Missing: []string{"flock"}}, nil
	})
	f := fakeLockStatus(t, remote.LockStatus{}, nil)
	var out string
	doctorIssues(t, &out)
	if f.calls != 0 {
		t.Errorf("the lock probe ran %d times on a flock-less host", f.calls)
	}
}

// TestDoctorNeverReadsTheRecordUnprobed: what reaches the host is the probing
// script. A record is stale the moment its writer dies, so a doctor that read
// it would report a crashed run as holding the host.
func TestDoctorNeverReadsTheRecordUnprobed(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8}, nil
	})
	f := fakeLockStatus(t, remote.LockStatus{}, nil)
	var out string
	doctorIssues(t, &out)
	if f.calls != 1 {
		t.Fatalf("lock probe ran %d times, want 1", f.calls)
	}
	if f.scripts[0] != remote.LockStatusScript() {
		t.Errorf("the seam received something other than LockStatusScript:\n%s", f.scripts[0])
	}
	if !strings.Contains(f.scripts[0], "flock -n") || strings.Contains(f.scripts[0], "cat '"+remote.HostLockPath+"'") {
		t.Errorf("the script does not probe, or reads the record bare:\n%s", f.scripts[0])
	}
}

// --- runtimes against the repo's pins -------------------------------------------

// runtimeAdapters is the mutation adapter whose tool needs each runtime.
var runtimeAdapters = map[toolchain.Runtime]string{
	toolchain.Go: "gremlins", toolchain.Node: "stryker", toolchain.Dotnet: "stryker-net",
}

// doctorOnRuntime runs doctor in a repo with the pin p, on a host with these
// copies of its runtime, and returns the output and the issue count. The probe
// answers for a runtime only when it was asked for it by name, as the real one
// does. body is the pin file's content, or "" for none.
func doctorOnRuntime(t *testing.T, p pinned, body string, host, dross remote.RuntimeCopy, missing ...string) (string, int) {
	t.Helper()
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{runtimeAdapters[p.rt]})
	if body != "" {
		mustWrite(t, p.file, body)
	}
	fakeProbe(t, func(_ remote.Target, tools []string) (remote.Readiness, error) {
		ready := remote.Readiness{Cores: 8, Missing: missing}
		if contains(tools, string(p.rt)) {
			ready.Runtimes = []remote.RuntimeStatus{{Name: string(p.rt), Host: host, Dross: dross}}
		}
		return ready, nil
	})
	releases := &stubReleases{}
	withReleases(t, releases)
	var out string
	issues := doctorIssues(t, &out)
	if releases.asked != nil {
		t.Errorf("doctor looked up a release: %q", releases.asked)
	}
	return out, issues
}

// TestDoctorShowsAVersionMismatch: both versions, the pin's file and the verb that
// fixes it, for each runtime. It is a warning, so the exit code does not move.
func TestDoctorShowsAVersionMismatch(t *testing.T) {
	for _, p := range pinnedRuntimes {
		t.Run(string(p.rt), func(t *testing.T) {
			old := p.other
			if p.rt == toolchain.Go {
				old = "1.20"
			}
			out, issues := doctorOnRuntime(t, p, p.body, has(old), remote.RuntimeCopy{})
			row := lineContaining(t, out, "version mismatch")
			for _, want := range []string{"⚠", string(p.rt) + ": found " + old, p.file + " pins " + p.text} {
				if !strings.Contains(row, want) {
					t.Errorf("the row lacks %q: %q", want, row)
				}
			}
			if !strings.Contains(out, row+"\n    Fix: `dross remote bootstrap`") {
				t.Errorf("the row is not followed by its fix:\n%s", out)
			}
			if issues != 0 {
				t.Errorf("a mismatch counted as %d issue(s):\n%s", issues, out)
			}
		})
	}
}

// TestDoctorNamesTheFileThatNarrowedThePin: .nvmrc alone allows the version found.
func TestDoctorNamesTheFileThatNarrowedThePin(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"stryker"})
	mustWrite(t, ".nvmrc", "22\n")
	mustWrite(t, "package.json", `{"engines": {"node": ">=22.5"}}`)
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Runtimes: []remote.RuntimeStatus{{Name: "node", Host: has("22.1.0")}}}, nil
	})
	var out string
	doctorIssues(t, &out)
	row := lineContaining(t, out, "version mismatch")
	if want := "node: found 22.1.0 (the host's own), .nvmrc pins 22, narrowed by package.json"; !strings.Contains(row, want) {
		t.Errorf("the row lacks %q: %q", want, row)
	}
}

// TestDoctorMismatchIsExactlyTheVerdicts: over every combination of copies, doctor
// prints a mismatch when the shared verdict calls it one, and only then.
func TestDoctorMismatchIsExactlyTheVerdicts(t *testing.T) {
	for _, p := range pinnedRuntimes {
		copies := []struct {
			name string
			copy remote.RuntimeCopy
		}{
			{"none", remote.RuntimeCopy{}}, {"matching", has(p.match)}, {"other", has(p.other)}, {"unreadable", has()},
		}
		for _, host := range copies {
			for _, dross := range copies {
				t.Run(string(p.rt)+"/host "+host.name+", dross's "+dross.name, func(t *testing.T) {
					v := verdictOn(t, p.repo(t), p.rt, host.copy, dross.copy)
					out, issues := doctorOnRuntime(t, p, p.body, host.copy, dross.copy)
					if got := strings.Contains(out, "version mismatch"); got != v.Mismatch() {
						t.Errorf("doctor prints a mismatch: %t, the verdict (%s) says %t:\n%s", got, v, v.Mismatch(), out)
					}
					row := lineContaining(t, out, v.String())
					fixed := strings.Contains(out, "dross remote bootstrap")
					if matches := v.Action == runtimeMatch; strings.Contains(row, "✓") != matches || fixed == matches {
						t.Errorf("action %s, fix printed: %t, row %q", v.Action, fixed, row)
					}
					if issues != 0 {
						t.Errorf("%d issue(s) over a runtime's version:\n%s", issues, out)
					}
				})
			}
		}
	}
}

// TestDoctorSaysAnInstallDidNotFinish, of a runtime and of a tool. That is a
// warning with its fix, no mismatch and no issue.
func TestDoctorSaysAnInstallDidNotFinish(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
	mustWrite(t, "go.mod", pinnedRuntimes[0].body)
	ready := remote.Readiness{Cores: 8,
		Runtimes: []remote.RuntimeStatus{{Name: "go", Host: has("1.20"), Dross: has("1.27.5"), Unfinished: true}},
		Installed: []remote.Installed{
			{Kind: remote.InstalledRuntime, Name: "go", Version: "1.27.5"},
			{Kind: remote.InstalledTool, Name: "gremlins", Version: "v0.6.0", With: "1.27.5"},
			// Nothing in this repo needs it, so no bootstrap from here would install it.
			{Kind: remote.InstalledTool, Name: "gotestsum", Version: "v1.13.0", With: "1.27.5"},
		}}
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) { return ready, nil })
	var out string
	if issues := doctorIssues(t, &out); issues != 0 {
		t.Errorf("%d issue(s):\n%s", issues, out)
	}
	for _, row := range []string{
		"  ⚠ go: dross's last install of it did not finish, go.mod pins 1.27.5\n    Fix: `dross remote bootstrap`",
		"  ⚠ gremlins: dross's last install of it did not finish\n    Fix: `dross remote bootstrap`",
	} {
		if !strings.Contains(out, row) {
			t.Errorf("missing %q from:\n%s", row, out)
		}
	}
	for _, not := range []string{"mismatch", ": found ", "✓ go:", "gotestsum"} {
		if strings.Contains(out, not) {
			t.Errorf("doctor says %q:\n%s", not, out)
		}
	}

	ready.Runtimes[0].Unfinished = false
	ready.Installed[1].Spec = gremlinsPin
	doctorIssues(t, &out)
	if strings.Contains(out, "did not finish") {
		t.Errorf("a finished install is reported as unfinished:\n%s", out)
	}
}

// TestDoctorPrefersDrosssCopy: runs get the pinned copy in the toolchain directory,
// so an old one on the host's own PATH is no mismatch.
func TestDoctorPrefersDrosssCopy(t *testing.T) {
	out, _ := doctorOnRuntime(t, pinnedRuntimes[0], pinnedRuntimes[0].body, has("1.20"), has("1.27.5"))
	if strings.Contains(out, "mismatch") || strings.Contains(out, "1.20") {
		t.Errorf("the host's shadowed go was reported:\n%s", out)
	}
	if row := lineContaining(t, out, "go: 1.27.5"); !strings.Contains(row, "✓") {
		t.Errorf("the pinned go is not reported as right: %q", row)
	}
}

// TestDoctorMismatchBesideAMissingTool: the missing adapter tool is the one issue.
func TestDoctorMismatchBesideAMissingTool(t *testing.T) {
	out, issues := doctorOnRuntime(t, pinnedRuntimes[0], pinnedRuntimes[0].body, has("1.20"), remote.RuntimeCopy{}, "gremlins")
	if issues != 1 {
		t.Errorf("issues = %d, want 1 for gremlins alone:\n%s", issues, out)
	}
	lineContaining(t, out, "version mismatch: go")
	lineContaining(t, out, "gremlins is not installed on helicon")
}

// TestDoctorNamesTheFileAnUnpinnedRuntimeNeeds. Bootstrap would refuse it as well,
// so it is not offered as the fix.
func TestDoctorNamesTheFileAnUnpinnedRuntimeNeeds(t *testing.T) {
	for _, p := range pinnedRuntimes {
		t.Run(string(p.rt), func(t *testing.T) {
			out, issues := doctorOnRuntime(t, p, "", has(p.other), remote.RuntimeCopy{})
			row := lineContaining(t, out, string(p.rt)+": the repo needs it but pins no version")
			if !strings.Contains(row, "⚠") || !strings.Contains(row, p.file) {
				t.Errorf("the row does not warn and name %s: %q", p.file, row)
			}
			if strings.Contains(out, "mismatch") || strings.Contains(out, "dross remote bootstrap") {
				t.Errorf("an unpinned runtime got a mismatch or a fix that cannot work:\n%s", out)
			}
			if issues != 0 {
				t.Errorf("an unpinned runtime counted as %d issue(s):\n%s", issues, out)
			}
		})
	}
}

// TestDoctorGivesNoVersionVerdictOnAnUnreachableHost: nothing was asked, so there
// is nothing to say about any version.
func TestDoctorGivesNoVersionVerdictOnAnUnreachableHost(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
	mustWrite(t, "go.mod", pinnedRuntimes[0].body)
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{}, remote.Classify("ssh", "helicon", 255)
	})
	var out string
	if got := doctorIssues(t, &out); got != 1 {
		t.Errorf("issues = %d, want 1 for the host:\n%s", got, out)
	}
	if row := lineContaining(t, out, "not usable"); !strings.Contains(row, "helicon") {
		t.Errorf("the host is not named: %q", row)
	}
	for _, verdict := range []string{"mismatch", "1.27.5", "go.mod", "was not asked"} {
		if strings.Contains(out, verdict) {
			t.Errorf("an unreachable host got a version verdict (%q):\n%s", verdict, out)
		}
	}
}

// TestDoctorStaysOnAHostThatOnlyLacksARuntime: over a pool, a missing go is reported
// on the first host and does not send doctor to the second, whose failure would then
// be doctor's. A missing adapter tool still sends it there.
func TestDoctorStaysOnAHostThatOnlyLacksARuntime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		missing []string
		probed  []string
		issues  int
	}{
		{"only go missing", []string{"go"}, []string{"helicon"}, 0},
		{"gremlins missing too", []string{"gremlins", "go"}, []string{"helicon", "broken"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"gremlins"})
			mustWrite(t, "go.mod", pinnedRuntimes[0].body)
			local := filepath.Join(".dross", LocalFile)
			mustWrite(t, local, mustRead(t, local)+"[[remote_pool]]\nhost = \"broken\"\nworkdir = \"/srv/dross\"\n")
			var probed []string
			fakeProbe(t, func(tgt remote.Target, tools []string) (remote.Readiness, error) {
				probed = append(probed, tgt.Host)
				if tgt.Host == "broken" {
					return remote.Readiness{}, remote.Classify("ssh", "broken", 1)
				}
				if !contains(tools, "go") {
					t.Errorf("the probe did not ask for go: %v", tools)
				}
				return remote.Readiness{Cores: 8, Missing: tc.missing, Runtimes: []remote.RuntimeStatus{{Name: "go"}}}, nil
			})

			var out string
			if got := doctorIssues(t, &out); got != tc.issues {
				t.Errorf("issues = %d, want %d:\n%s", got, tc.issues, out)
			}
			if !reflect.DeepEqual(probed, tc.probed) {
				t.Errorf("probed %v, want %v", probed, tc.probed)
			}
			if tc.issues == 0 {
				lineContaining(t, out, "helicon reachable")
				lineContaining(t, out, "go: not on the host, go.mod pins 1.27.5")
			} else {
				lineContaining(t, out, "remote host broken is not usable")
			}
		})
	}
}

// TestDoctorReadsTheNodePinInTheStrykerWorkdir: the pin of a repo whose Node
// project is not at its root.
func TestDoctorReadsTheNodePinInTheStrykerWorkdir(t *testing.T) {
	doctorRemoteFixture(t, "helicon", "/srv/dross", []string{"stryker"})
	path := filepath.Join(".dross", project.File)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, path, string(b)+"\n[mutation.stryker]\n  workdir = \"web\"\n")
	mustWrite(t, filepath.Join("web", ".nvmrc"), "24\n")
	fakeProbe(t, func(remote.Target, []string) (remote.Readiness, error) {
		return remote.Readiness{Cores: 8, Runtimes: []remote.RuntimeStatus{{Name: "node", Host: has("20.1.0")}}}, nil
	})
	var out string
	doctorIssues(t, &out)
	if row := lineContaining(t, out, "version mismatch"); !strings.Contains(row, "web/.nvmrc pins 24") {
		t.Errorf("the workdir's pin was not read: %q", row)
	}
}
