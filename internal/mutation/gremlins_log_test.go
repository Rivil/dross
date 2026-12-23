//go:build unix

package mutation

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/testlane"
)

const logRun = "r-20261221-090000-0a1b2c3d"

var logMarks = LogMarks{RunID: logRun}

// realGremlinsLog is the start of the log of this repo's detached run of
// 2026-12-20, which an earlier dross dispatched.
const realGremlinsLog = `lock=waiting
holder.project=barktime
holder.phase=
holder.run=t-20261220-203807
holder.pid=1648840
holder.user=rivil
holder.since=1797799087
lock=acquired
Starting...
Gathering coverage... done in 5m58.369760774s
      KILLED CONDITIONALS_NEGATION at survivor.go:65:9
      KILLED CONDITIONALS_BOUNDARY at survivor.go:72:9
 NOT COVERED CONDITIONALS_NEGATION at survivor.go:285:9
      KILLED ARITHMETIC_BASE at survivor.go:303:89
`

// bashOutput runs script in bash and returns its stdout.
func bashOutput(t *testing.T, script string) string {
	t.Helper()
	out, err := exec.Command("bash", "-c", script).Output()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, script)
	}
	return string(out)
}

// logOf is a log with lines between a start and an end mark of ./a.
func logOf(lines ...string) string {
	return markLine(`start 100 "./a"`) + strings.Join(lines, "") + markLine(`end 200 0 yes "./a"`)
}

func markLine(s string) string { return logMarkVersion + " " + logRun + " " + s + "\n" }

// sectionLines is a section's entries as short strings, results and text alike.
func sectionLines(s LogSection) []string {
	var out []string
	for _, e := range s.Entries {
		if r := e.Result; r != nil {
			out = append(out, fmt.Sprintf("%s|%s|%s:%d:%d", r.Status, r.Type, r.File, r.Line, r.Column))
		} else {
			out = append(out, "text|"+e.Text)
		}
	}
	return out
}

// oneSection parses log and returns its only section's lines.
func oneSection(t *testing.T, log string) []string {
	t.Helper()
	got := ParseGremlinsLog([]byte(log), logRun)
	if len(got.Sections) != 1 {
		t.Fatalf("got %d sections, want 1: %+v", len(got.Sections), got.Sections)
	}
	return sectionLines(got.Sections[0])
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestLogMarksReadBackFromBash(t *testing.T) {
	tool := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(tool, []byte(`#!/bin/bash
printf 'Starting...\n'
printf '      KILLED CONDITIONALS_NEGATION at %s:3:4\n' "$1"
printf '       LIVED ARITHMETIC_BASE at %s:1:2\n' "$1"
exit "$2"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	odd := `./it's a "dir"/ü`
	step := func(pkg, file, code, reported string) string {
		return strings.Join([]string{
			logMarks.Start(pkg),
			testlane.ShellQuote(tool) + " " + file + " " + code,
			"__c=$?", "__r=" + reported,
			logMarks.End(pkg, "__c", "__r"),
		}, "; ")
	}
	before := time.Now().Truncate(time.Second)
	out := bashOutput(t, strings.Join([]string{
		logMarks.Begin(), step(odd, "x.go", "0", "yes"), step("./b", "y.go", "11", "no"), logMarks.Finish(),
	}, "; "))
	after := time.Now()

	got := ParseGremlinsLog([]byte(out), logRun)
	if len(got.Marks) < 4 {
		t.Fatalf("got %d marks, want the four around the packages at least\n%s", len(got.Marks), out)
	}
	for _, m := range got.Marks {
		if m.Before(before) || m.After(after) {
			t.Errorf("mark at %v, outside the run's %v to %v", m, before, after)
		}
	}
	if len(got.Sections) != 2 {
		t.Fatalf("got %d sections, want 2\n%s", len(got.Sections), out)
	}
	a, b := got.Sections[0], got.Sections[1]
	if a.Package != odd || !a.Closed || a.ExitCode != 0 || !a.Reported {
		t.Errorf("first section = %+v, want %q closed, exit 0, reported", a, odd)
	}
	if b.Package != "./b" || !b.Closed || b.ExitCode != 11 || b.Reported {
		t.Errorf("second section = %+v, want ./b closed, exit 11, not reported", b)
	}
	wantLines(t, sectionLines(a), "text|Starting...",
		"KILLED|CONDITIONALS_NEGATION|x.go:3:4", "LIVED|ARITHMETIC_BASE|x.go:1:2")
	wantLines(t, sectionLines(b), "text|Starting...",
		"KILLED|CONDITIONALS_NEGATION|y.go:3:4", "LIVED|ARITHMETIC_BASE|y.go:1:2")
}

func TestToolExitCodeSurvivesTheBeats(t *testing.T) {
	out := bashOutput(t, logMarks.Begin()+"; (exit 42); echo code=$?; (exit 7); "+logMarks.Finish()+"; echo after=$?")
	if !strings.Contains(out, "code=42\n") {
		t.Errorf("the tool's exit code did not reach $?:\n%s", out)
	}
	if !strings.Contains(out, "after=7\n") {
		t.Errorf("Finish changed $?:\n%s", out)
	}
}

func TestBeatsComeEveryInterval(t *testing.T) {
	if s := logMarks.Begin(); !strings.Contains(s, "sleep 10 &") {
		t.Errorf("Begin does not beat every 10s: %s", s)
	}
	out := bashOutput(t, logMarks.begin(200*time.Millisecond)+"; sleep 2; "+logMarks.Finish())
	if n := len(ParseGremlinsLog([]byte(out), logRun).Marks); n < 2 {
		t.Errorf("got %d beats in ten intervals, want at least 2\n%s", n, out)
	}
}

// startBeating starts script with its stdout on the returned pipe and a file
// lock held through its fd 9, and returns once the first beat is out. Every
// process the script leaves behind holds stdout open. The script must read stdin
// after it starts the beats, to be there still when the first one comes.
func startBeating(t *testing.T, script string) (cmd *exec.Cmd, stdin io.Closer, stdout *os.File, lockPath string) {
	t.Helper()
	lockPath = filepath.Join(t.TempDir(), "lock")
	lock, err := os.Create(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	t.Cleanup(func() { r.Close() })
	cmd = exec.Command("bash", "-c", script)
	cmd.Stdout = w
	cmd.ExtraFiles = []*os.File{6: lock} // entry 6 is fd 9
	stdin, err = cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Dropped on purpose: by now the script has usually ended or been killed,
	// and Kill then says so. It is only here for a test that failed early.
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	if err := r.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(make([]byte, 1)); err != nil {
		t.Fatalf("no beat came: %v", err)
	}
	return cmd, stdin, r, lockPath
}

// wantAllGone fails unless every process holding the pipe is gone within d.
func wantAllGone(t *testing.T, stdout *os.File, d time.Duration) string {
	t.Helper()
	if err := stdout.SetReadDeadline(time.Now().Add(d)); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(stdout)
	if err != nil {
		t.Fatalf("a beat process is still there after %v: %v", d, err)
	}
	return string(rest)
}

func TestKilledJobLeavesNoLockAndNoBeats(t *testing.T) {
	// read is a builtin, so the shell has no child but the beats.
	cmd, stdin, stdout, lockPath := startBeating(t, logMarks.begin(2*time.Second)+"; read -r _")
	defer stdin.Close()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	// Reaps the shell, so that kill -0 stops finding it. Anything it could
	// report shows up below, as a lock still held or a beat still going.
	_, _ = cmd.Process.Wait()

	f, err := os.Open(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("the lock outlived the job that held it: %v", err)
	}
	// One interval, and room for a loaded machine.
	wantAllGone(t, stdout, 12*time.Second)
}

func TestFinishLeavesNoBeats(t *testing.T) {
	// The interval is far longer than the wait below, so a sleep left behind
	// by the loop is seen as well as the loop itself.
	cmd, stdin, stdout, _ := startBeating(t, logMarks.begin(5*time.Minute)+"; read -r _; "+logMarks.Finish()+"; echo over")
	stdin.Close()
	rest := wantAllGone(t, stdout, 10*time.Second)
	if !strings.HasSuffix(rest, "over\n") {
		t.Errorf("something was written after Finish: %q", rest)
	}
	if err := cmd.Wait(); err != nil {
		t.Error(err)
	}
}

func TestLogMarkOfAnotherRunIsText(t *testing.T) {
	foreign := []string{
		`dross-log/1 r-other end 150 0 yes "./a"`,
		`dross-log/1 r-other start 150 "./b"`,
		`dross-log/1 end 150 0 yes "./a"`,
		`dross-log/1 start 150 "./b"`,
	}
	got := ParseGremlinsLog([]byte(logOf(strings.Join(foreign, "\n")+"\n")), logRun)
	if len(got.Marks) != 2 || len(got.Sections) != 1 || !got.Sections[0].Closed {
		t.Fatalf("a mark of another run was taken for this one's: %+v", got)
	}
	var want []string
	for _, l := range foreign {
		want = append(want, "text|"+l)
	}
	wantLines(t, sectionLines(got.Sections[0]), want...)

	if got := ParseGremlinsLog([]byte("dross-log/1  start 1 \"./a\"\n"), ""); len(got.Marks) != 0 {
		t.Errorf("no run id matched a mark with none: %+v", got)
	}
}

func TestMalformedLogMarkIsText(t *testing.T) {
	for _, s := range []string{
		`beat`, `beat x`, `beat 150 more`, `start 150`, `start 150 ./b`, `stop 150 "./a"`,
		`end 150 "./a"`, `end 150 x yes "./a"`, `end 150 0 maybe "./a"`, `end 150 0 yes`, `end  0 yes "./a"`,
	} {
		got := ParseGremlinsLog([]byte(logOf(markLine(s))), logRun)
		if len(got.Marks) != 2 || len(got.Sections) != 1 || !got.Sections[0].Closed {
			t.Errorf("%q was read as a mark: %+v", s, got)
		}
	}
}

func TestSameFileNameInTwoPackagesStaysApart(t *testing.T) {
	line := "      KILLED ARITHMETIC_BASE at same.go:1:2\n"
	got := ParseGremlinsLog([]byte(
		markLine(`start 1 "./a"`)+line+markLine(`end 2 0 yes "./a"`)+
			markLine(`start 3 "./b"`)+line+line+markLine(`end 4 0 yes "./b"`)), logRun)
	files := map[string]int{}
	for _, s := range got.Sections {
		for _, e := range s.Entries {
			files[inPackage(s.Package, e.Result.File)]++
		}
	}
	if want := map[string]int{inPackage("./a", "same.go"): 1, inPackage("./b", "same.go"): 2}; !reflect.DeepEqual(files, want) {
		t.Errorf("results per file = %v, want %v", files, want)
	}
}

func TestUnreadableLogLineCostsThatLineOnly(t *testing.T) {
	good := "      KILLED ARITHMETIC_BASE at a.go:1:2\n"
	const goodLine = "KILLED|ARITHMETIC_BASE|a.go:1:2"

	t.Run("torn last line", func(t *testing.T) {
		// Cut inside the column, which still looks like a result.
		wantLines(t, oneSection(t, markLine(`start 100 "./a"`)+good+"      KILLED ARITHMETIC_BASE at a.go:9:1"), goodLine)
	})
	t.Run("torn last mark", func(t *testing.T) {
		got := ParseGremlinsLog([]byte(markLine(`start 100 "./a"`)+good+strings.TrimSuffix(markLine("beat 17"), "\n")), logRun)
		if len(got.Marks) != 1 {
			t.Errorf("a cut mark was read: %v", got.Marks)
		}
	})
	t.Run("NULs", func(t *testing.T) {
		wantLines(t, oneSection(t, logOf(good, strings.Repeat("\x00", 64)+good, good)), goodLine, goodLine)
	})
	t.Run("colour", func(t *testing.T) {
		coloured := "      \x1b[92mKILLED\x1b[0m ARITHMETIC_BASE at a.go:5:6\n"
		wantLines(t, oneSection(t, logOf(good, coloured, good)), goodLine, "text|"+strings.TrimSuffix(coloured, "\n"), goodLine)
	})
	t.Run("number past int", func(t *testing.T) {
		big := "      KILLED ARITHMETIC_BASE at a.go:99999999999999999999:6"
		wantLines(t, oneSection(t, logOf(good, big+"\n")), goodLine, "text|"+big)
	})
}

func TestLogResultStatuses(t *testing.T) {
	for _, status := range []string{"KILLED", "LIVED", "NOT COVERED", "TIMED OUT", "NOT VIABLE", "SKIPPED", "RUNNABLE"} {
		wantLines(t, oneSection(t, logOf(fmt.Sprintf("%12s INVERT_NEGATIVES at sub/a at b.go:12:34\n", status))),
			status+"|INVERT_NEGATIVES|sub/a at b.go:12:34")
	}
	// Lock lines come before the first package, and are no result inside one.
	lock := "lock=acquired\nholder.project=dross\nholder.run=r-1\n"
	got := ParseGremlinsLog([]byte(lock+logOf(lock)), logRun)
	wantLines(t, sectionLines(got.Sections[0]), "text|lock=acquired", "text|holder.project=dross", "text|holder.run=r-1")
}

func TestLogWithoutMarks(t *testing.T) {
	got := ParseGremlinsLog([]byte(realGremlinsLog), logRun)
	if len(got.Marks) != 0 || len(got.Sections) != 0 {
		t.Errorf("a log from an earlier dross has marks: %+v", got)
	}
	// A run that measured nothing is told apart from it.
	if got := ParseGremlinsLog([]byte(markLine("beat 5")), logRun); len(got.Marks) != 1 {
		t.Errorf("got marks %v, want the one beat", got.Marks)
	}
	// The same lines are read once they stand under marks.
	lines := oneSection(t, logOf(realGremlinsLog))
	wantLines(t, lines[len(lines)-4:],
		"KILLED|CONDITIONALS_NEGATION|survivor.go:65:9", "KILLED|CONDITIONALS_BOUNDARY|survivor.go:72:9",
		"NOT COVERED|CONDITIONALS_NEGATION|survivor.go:285:9", "KILLED|ARITHMETIC_BASE|survivor.go:303:89")
}

func TestMarkBehindOpenLine(t *testing.T) {
	const coverage = "Gathering coverage... "
	log := logOf(coverage,
		markLine("beat 110"), markLine("beat 120"), markLine("beat 130"),
		"done in 31.5s\n",
		"      KILLED ARITHMETIC_BASE at a.go:1:2\n",
		"ERROR: failed to apply mutation", markLine("beat 140"),
		"ERROR: failed to restore", "      KILLED ARITHMETIC_BASE at glued.go:3:4\n",
		"      KILLED ARITHMETIC_BASE at b.go:5:6\n")
	got := ParseGremlinsLog([]byte(log), logRun)

	var at []int64
	for _, m := range got.Marks {
		at = append(at, m.Unix())
	}
	if want := []int64{100, 110, 120, 130, 140, 200}; !reflect.DeepEqual(at, want) {
		t.Errorf("marks at %v, want %v", at, want)
	}
	if len(got.Sections) != 1 || !got.Sections[0].Closed {
		t.Fatalf("sections = %+v, want one, closed", got.Sections)
	}
	wantLines(t, sectionLines(got.Sections[0]),
		"text|"+coverage, "text|done in 31.5s", "KILLED|ARITHMETIC_BASE|a.go:1:2",
		"text|ERROR: failed to apply mutation",
		"text|ERROR: failed to restore      KILLED ARITHMETIC_BASE at glued.go:3:4",
		"KILLED|ARITHMETIC_BASE|b.go:5:6")

	// Each line is placed after the last mark before it.
	var marks []int
	for _, e := range got.Sections[0].Entries {
		marks = append(marks, e.Mark)
	}
	if want := []int{0, 3, 3, 3, 4, 4}; !reflect.DeepEqual(marks, want) {
		t.Errorf("entries follow marks %v, want %v", marks, want)
	}
}

func TestLostMarksCannotMixPackages(t *testing.T) {
	line := func(f string) string { return "      KILLED ARITHMETIC_BASE at " + f + ":1:2\n" }

	t.Run("end lost", func(t *testing.T) {
		got := ParseGremlinsLog([]byte(markLine(`start 1 "./a"`)+line("a.go")+logOf(line("b.go"))), logRun)
		if len(got.Sections) != 2 || got.Sections[0].Closed || !got.Sections[1].Closed {
			t.Fatalf("sections = %+v, want an open one and a closed one", got.Sections)
		}
		wantLines(t, sectionLines(got.Sections[0]), "KILLED|ARITHMETIC_BASE|a.go:1:2")
		wantLines(t, sectionLines(got.Sections[1]), "KILLED|ARITHMETIC_BASE|b.go:1:2")
	})
	t.Run("start lost", func(t *testing.T) {
		got := ParseGremlinsLog([]byte(logOf(line("a.go"))+line("b.go")+markLine(`end 300 0 yes "./b"`)), logRun)
		if len(got.Sections) != 1 || len(got.Marks) != 3 {
			t.Fatalf("got %+v, want one section and three marks", got)
		}
		wantLines(t, sectionLines(got.Sections[0]), "KILLED|ARITHMETIC_BASE|a.go:1:2")
	})
	t.Run("both lost", func(t *testing.T) {
		got := ParseGremlinsLog([]byte(
			markLine(`start 1 "./a"`)+line("a.go")+line("b.go")+markLine(`end 3 0 yes "./b"`)+line("c.go")), logRun)
		if s := got.Sections[0]; s.Closed || len(s.Entries) != 0 {
			t.Errorf("section = %+v, want ./a open with nothing in it", s)
		}
	})
}

func TestWithoutLogBeats(t *testing.T) {
	keep := markLine(`start 100 "./a"`)
	log := "lock=acquired\n" + keep + "Gathering coverage... "
	for i := range 100 {
		log += markLine("beat " + strconv.Itoa(101+i))
	}
	log += "done in 16m40s\n      KILLED ARITHMETIC_BASE at a.go:1:2\nopen"
	want := "lock=acquired\n" + keep +
		"Gathering coverage... done in 16m40s\n      KILLED ARITHMETIC_BASE at a.go:1:2\nopen"
	if got := string(WithoutLogBeats([]byte(log), logRun)); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if got := string(WithoutLogBeats([]byte(log), "r-other")); got != log {
		t.Errorf("another run's beats were taken out: %q", got)
	}
}
