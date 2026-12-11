package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/phase"
)

// pairCheck is how a plan says a task must be attended.
const pairCheck = `grep -c '"mode": "pair"' .dross/gate/execute.json`

func executeOut(t *testing.T, args ...string) string {
	t.Helper()
	var err error
	out := captureStdout(t, func() { err = runCmd(t, Execute(), args...) })
	if err != nil {
		t.Fatalf("dross execute %v: %v\n%s", args, err, out)
	}
	return out
}

// stopLines are the stops: lines of out, without the label.
func stopLines(out string) []string {
	var got []string
	for _, l := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(l, "stops: "); ok {
			got = append(got, s)
		}
	}
	return got
}

func trustPhase(t *testing.T, id string) {
	t.Helper()
	captureStdout(t, func() {
		if err := runCmd(t, Trust(), "--preconditions", id); err != nil {
			t.Fatal(err)
		}
	})
}

// TestExecuteBeginNamesWhatWouldStopTheRun is the run that died at t-2: begin
// names both causes, each with its task and fix, before any task starts.
func TestExecuteBeginNamesWhatWouldStopTheRun(t *testing.T) {
	precondTrustFixture(t, precondPlan(
		precondTask{id: "t-1"},
		precondTask{id: "t-2", pres: []string{precondRun("test -f go.mod"), precondRun(pairCheck, "min = 1")}},
		precondTask{id: "t-3", pres: []string{precondRun("true")}},
	))

	out := executeOut(t, "begin", "01-test", "--solo")
	got := stopLines(out)
	if len(got) != 2 {
		t.Fatalf("solo begin printed %d stops lines, want 2:\n%s", len(got), out)
	}
	if !strings.HasPrefix(got[0], "t-2: precondition 2 ") || !strings.Contains(got[0], "refuse --solo") || !strings.Contains(got[0], pairCheck) {
		t.Errorf("the pair-only line = %q, want t-2, precondition 2 and its command", got[0])
	}
	if !strings.HasPrefix(got[1], "t-2, t-3: ") || !strings.Contains(got[1], "has not trusted") {
		t.Errorf("the consent line = %q, want t-2 and t-3 untrusted", got[1])
	}
	for _, fix := range []string{"/dross-execute --from t-2", "dross task edit 01-test t-2 --precondition …`, one flag for each precondition to keep", "dross trust --preconditions 01-test"} {
		if !strings.Contains(out, fix) {
			t.Errorf("no fix names %q:\n%s", fix, out)
		}
	}

	// With nothing else on the task, the check comes out in one command.
	precondTrustFixture(t, precondPlan(precondTask{id: "t-2", pres: []string{precondRun(pairCheck)}}))
	if out := executeOut(t, "check", "01-test"); !strings.Contains(out, "`dross task edit 01-test t-2 --clear-preconditions`") {
		t.Errorf("a lone mode check is not cleared in one command:\n%s", out)
	}
}

// TestExecuteBeginStopsFollowModeAndTrust: each cause goes away once it is
// dealt with, and only then.
func TestExecuteBeginStopsFollowModeAndTrust(t *testing.T) {
	precondTrustFixture(t, precondPlan(
		precondTask{id: "t-1"},
		precondTask{id: "t-2", pres: []string{precondRun("test -f go.mod"), precondRun(pairCheck, "min = 1")}},
	))
	// Pair mode meets the mode check, so only consent is left to name.
	if got := stopLines(executeOut(t, "begin", "01-test")); len(got) != 1 || strings.Contains(got[0], "--solo") {
		t.Errorf("pair begin stops = %q, want only the consent line", got)
	}
	trustPhase(t, "01-test")
	if got := stopLines(executeOut(t, "begin", "01-test")); len(got) != 1 || got[0] != "none" {
		t.Errorf("trusted pair begin stops = %q, want none", got)
	}
	if got := stopLines(executeOut(t, "begin", "01-test", "--solo")); len(got) != 1 || !strings.HasPrefix(got[0], "t-2: ") {
		t.Errorf("trusted solo begin stops = %q, want only t-2's mode check", got)
	}
}

// TestExecutePitfallsStaleGrant: a set edited after the grant reads as changed,
// not as never trusted.
func TestExecutePitfallsStaleGrant(t *testing.T) {
	root, _ := precondTrustFixture(t, precondPlan(precondTask{id: "t-1", pres: []string{precondRun("true")}}))
	trustPhase(t, "01-test")
	mustWrite(t, filepath.Join(phase.Dir(root, "01-test"), "plan.toml"),
		precondPlan(precondTask{id: "t-1", pres: []string{precondRun("true && true")}}))
	if got := stopLines(executeOut(t, "check", "01-test")); len(got) != 1 || !strings.Contains(got[0], "changed since") {
		t.Errorf("stops = %q, want one line saying the set changed", got)
	}
}

// TestExecutePitfallsOnlyPendingTasks: a task that already started or finished
// does not start again, so nothing on it can stop the run.
func TestExecutePitfallsOnlyPendingTasks(t *testing.T) {
	for _, status := range []string{phase.StatusInProgress, phase.StatusDone, phase.StatusFailed} {
		precondTrustFixture(t, precondPlan(
			precondTask{id: "t-1", status: status, pres: []string{precondRun(pairCheck)}},
			precondTask{id: "t-2"},
		))
		if got := stopLines(executeOut(t, "check", "01-test")); len(got) != 1 || got[0] != "none" {
			t.Errorf("%s task: stops = %q, want none", status, got)
		}
	}
}

// TestExecuteCheckListsAndWritesNothing: check shows every command in full,
// names a malformed one, runs none of them and begins nothing.
func TestExecuteCheckListsAndWritesNothing(t *testing.T) {
	_, dir := precondTrustFixture(t, precondPlan(
		precondTask{id: "t-1", pres: []string{precondRun("touch ran", "max = 5", `why = "keep it small"`)}},
		precondTask{id: "t-2", pres: []string{precondRun("echo 1", `timeout = "soon"`)}},
	))
	out := executeOut(t, "check", "01-test")
	for _, want := range []string{"t-1 precondition 1", "run:     touch ran", "max:     5", "why:     keep it small", "timeout: soon (malformed)", "stops: t-2: malformed precondition"} {
		if !strings.Contains(out, want) {
			t.Errorf("check output lacks %q:\n%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); !os.IsNotExist(err) {
		t.Errorf("check ran a precondition (err=%v)", err)
	}
	if _, err := os.Stat(gatestate.Path(dir, gatestate.ExecuteFile)); !os.IsNotExist(err) {
		t.Errorf("check recorded a run mode (err=%v)", err)
	}

	precondTrustFixture(t, precondPlan(precondTask{id: "t-1"}))
	if out := executeOut(t, "check", "01-test"); out != "preconditions: none\nstops: none\n" {
		t.Errorf("a plan with no preconditions printed:\n%s", out)
	}
	for _, id := range []string{"nope", "../01-test"} {
		if err := runCmd(t, Execute(), "check", id); err == nil {
			t.Errorf("check %s succeeded", id)
		}
	}
}

// TestDispatchKeepsDrossFilesInline: a writer may not edit .dross/, so a task
// listing such a file stays in the main loop however big it is.
func TestDispatchKeepsDrossFilesInline(t *testing.T) {
	dir, _ := reviewFixture(t, "solo")
	planPath := filepath.Join(dir, ".dross", "phases", "p", "plan.toml")
	src, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `"a.go"`) {
		t.Fatalf("the fixture plan does not list a.go:\n%s", src)
	}
	mustWrite(t, planPath, strings.Replace(string(src), `"a.go"`, `"a.go", ".dross/survivors.toml"`, 1))
	commitSized(t, dir, writerSurfaceBytes)
	out, err := runDispatch(t, "p", "t-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "dispatch: inline (.dross/survivors.toml ") || strings.Contains(out, "prompt:") {
		t.Errorf("a task editing .dross/ was dispatched:\n%s", out)
	}
	if own, err := drossFile(dir, []string{"a.go", "x/.dross/y.toml", ".drossy"}); err != nil || own != "" {
		t.Errorf("drossFile = %q, %v; want none of these to be the repo's own .dross/", own, err)
	}
}

// TestPromptsWarnBeforeTheRun: execute asks about the stops: lines before its
// first task, and plan shows them at the lock question, where they are cheap.
func TestPromptsWarnBeforeTheRun(t *testing.T) {
	exec := rawExecuteBase(t)
	stops := mustIdx(t, exec, "- `stops:`")
	if stops > mustIdx(t, exec, "## 1. Per-task loop") {
		t.Error("execute.md handles stops: after the loop has started")
	}
	line, _, _ := strings.Cut(exec[stops:], "\n")
	for _, want := range []string{"`AskUserQuestion` before the loop", "never run `dross trust` on their behalf", "`switch to pair`"} {
		if !strings.Contains(line, want) {
			t.Errorf("execute.md's stops: step lacks %q: %s", want, line)
		}
	}

	plan := expandedPrompt(t, "plan.md")
	if check := mustIdx(t, plan, "dross execute check <id>"); check > mustIdx(t, plan, "Plan written: N tasks across W waves — lock it?") {
		t.Error("plan.md checks for stops after the lock question")
	}
	for name, s := range map[string]string{"plan.md": plan, "plan-review.md": expandedPrompt(t, "plan-review.md")} {
		if !regexp.MustCompile("refuses `--solo`[^|\n]*dev database").MatchString(s) {
			t.Errorf("%s does not say a dev database is no reason for a pair-only check", name)
		}
	}
}
