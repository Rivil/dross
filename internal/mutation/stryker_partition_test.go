package mutation

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The Stryker leg's partition: what never reaches --mutate, and what happens
// to it instead. Test files and comma paths are excluded by path before any
// launcher exists; the rest are put to the installed Stryker's config through
// the scope helper, on the leg's own launcher, before the tool runs.
//
// TestMain parks the scope seam on keep-everything; a test that needs the
// helper's real route opts in with useRealScope, and one that needs a verdict
// installs a stub with partScope.

// partScope installs a scope stub that records every request and answers with
// answer. A nil answer keeps everything.
func partScope(t *testing.T, answer func(files []string) ([]string, []Exclusion, error)) *[][]string {
	t.Helper()
	var asked [][]string
	orig := strykerScope
	strykerScope = func(_ *Stryker, _ *Launcher, files []string) ([]string, []Exclusion, error) {
		asked = append(asked, append([]string(nil), files...))
		if answer == nil {
			return keepEveryScope(nil, nil, files)
		}
		return answer(files)
	}
	t.Cleanup(func() { strykerScope = orig })
	return &asked
}

// excludeScope answers with every file in drop excluded for reason, the rest
// kept.
func excludeScope(reason ExclusionReason, drop ...string) func([]string) ([]string, []Exclusion, error) {
	return func(files []string) ([]string, []Exclusion, error) {
		var kept []string
		var out []Exclusion
		for _, f := range files {
			if containsStr(drop, f) {
				out = append(out, Exclusion{File: f, Reason: reason})
				continue
			}
			kept = append(kept, f)
		}
		return kept, out, nil
	}
}

// partReport is a Stryker report with one Killed mutant in each named file —
// enough for checkInstrumented to see every requested file instrumented.
func partReport(t *testing.T, files ...string) []byte {
	t.Helper()
	type mutant struct {
		ID          string          `json:"id"`
		MutatorName string          `json:"mutatorName"`
		Replacement string          `json:"replacement"`
		Status      string          `json:"status"`
		Location    strykerLocation `json:"location"`
	}
	type file struct {
		Language string   `json:"language"`
		Source   string   `json:"source"`
		Mutants  []mutant `json:"mutants"`
	}
	out := map[string]file{}
	for i, f := range files {
		out[f] = file{Language: "typescript", Source: "x", Mutants: []mutant{{
			ID: fmt.Sprint(i + 1), MutatorName: "BooleanLiteral", Replacement: "false", Status: "Killed",
			Location: strykerLocation{Start: strykerPos{Line: 1, Column: 1}, End: strykerPos{Line: 1, Column: 2}},
		}}}
	}
	b, err := json.Marshal(map[string]any{"schemaVersion": "1.0", "files": out})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// partTool fakes the tool: it records the argv of every stryker run and leaves
// report at the report path. A `node` spawn — the helper — fails the test:
// with the scope parked or stubbed, nothing may run node.
func partTool(t *testing.T, s *Stryker, report []byte) *[][]string {
	t.Helper()
	var runs [][]string
	orig := strykerBuildCmd
	strykerBuildCmd = func(_ *Stryker, args []string) *exec.Cmd {
		if len(args) > 0 && args[0] == "node" {
			t.Fatalf("node was spawned with the scope seam stubbed: %v", args)
		}
		runs = append(runs, append([]string(nil), args...))
		path := s.reportPath()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, report, 0o644); err != nil {
			t.Fatal(err)
		}
		return exec.Command("true")
	}
	t.Cleanup(func() { strykerBuildCmd = orig })
	return &runs
}

// onlyRun returns the one recorded tool argv.
func onlyRun(t *testing.T, runs [][]string) []string {
	t.Helper()
	if len(runs) != 1 {
		t.Fatalf("stryker ran %d times, want 1: %v", len(runs), runs)
	}
	return runs[0]
}

// TestStrykerNeverPassesTestFilesToMutate is c-2 with no config at all: every
// shape of test file the locked pattern names is excluded by path, the scope
// is never asked about one, and each is reported as a test file.
func TestStrykerNeverPassesTestFilesToMutate(t *testing.T) {
	s := &Stryker{ProjectRoot: t.TempDir()}
	asked := partScope(t, nil)
	runs := partTool(t, s, partReport(t, "src/a.ts"))
	tests := []string{"src/a.test.ts", "src/W.svelte.test.ts", "src/b.spec.js", "src/__tests__/h.ts"}

	rep, err := s.Run(append([]string{"src/a.ts"}, tests...))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := mutateArg(t, onlyRun(t, *runs)); got != "src/a.ts" {
		t.Errorf("--mutate = %q, want only src/a.ts", got)
	}
	if want := [][]string{{"src/a.ts"}}; !reflect.DeepEqual(*asked, want) {
		t.Errorf("the scope was asked %v, want %v — a test file must never reach it", *asked, want)
	}
	var want []Exclusion
	for _, f := range tests {
		want = append(want, Exclusion{File: f, Reason: ExcludedTestFile})
	}
	if !reflect.DeepEqual(rep.Excluded, want) {
		t.Errorf("Excluded = %v, want %v", rep.Excluded, want)
	}
}

// TestDirectRunNeverMutatesTests: a caller that skips verify's own filter
// still cannot put a test file into --mutate.
func TestDirectRunNeverMutatesTests(t *testing.T) {
	s := &Stryker{ProjectRoot: t.TempDir()}
	runs := partTool(t, s, partReport(t, "b.ts"))
	if _, err := s.Run([]string{"a.test.ts", "b.ts"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := mutateArg(t, onlyRun(t, *runs))
	if strings.Contains(got, "a.test.ts") || got != "b.ts" {
		t.Errorf("--mutate = %q, want b.ts alone", got)
	}
}

// TestStrykerCommaPathSkippedNotFatal: a path --mutate cannot express is
// skipped with its own label, and the rest of the leg runs — runArgs' comma
// refusal is a backstop, not the route.
func TestStrykerCommaPathSkippedNotFatal(t *testing.T) {
	s := &Stryker{ProjectRoot: t.TempDir()}
	asked := partScope(t, nil)
	runs := partTool(t, s, partReport(t, "src/c.ts"))
	rep, err := s.Run([]string{"src/a,b.ts", "src/c.ts"})
	if err != nil {
		t.Fatalf("a comma path failed the leg: %v", err)
	}
	if got := mutateArg(t, onlyRun(t, *runs)); got != "src/c.ts" {
		t.Errorf("--mutate = %q, want src/c.ts", got)
	}
	if want := []Exclusion{{File: "src/a,b.ts", Reason: ExcludedCommaPath}}; !reflect.DeepEqual(rep.Excluded, want) {
		t.Errorf("Excluded = %v, want %v", rep.Excluded, want)
	}
	if want := [][]string{{"src/c.ts"}}; !reflect.DeepEqual(*asked, want) {
		t.Errorf("the scope was asked %v, want %v", *asked, want)
	}
}

// TestStrykerConfigExclusionNeverReachesMutate is c-3 at the adapter: what
// the scope says the config excludes stays out of --mutate and is reported
// under the config's label.
func TestStrykerConfigExclusionNeverReachesMutate(t *testing.T) {
	s := &Stryker{ProjectRoot: t.TempDir()}
	partScope(t, excludeScope(ExcludedByStrykerConfig, "src/gen/x.ts"))
	runs := partTool(t, s, partReport(t, "src/a.ts"))
	rep, err := s.Run([]string{"src/a.ts", "src/gen/x.ts"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := mutateArg(t, onlyRun(t, *runs))
	if strings.Contains(got, "src/gen/x.ts") || got != "src/a.ts" {
		t.Errorf("--mutate = %q, want src/a.ts alone", got)
	}
	want := []Exclusion{{File: "src/gen/x.ts", Reason: ExcludedByStrykerConfig}}
	if !reflect.DeepEqual(rep.Excluded, want) {
		t.Errorf("Excluded = %v, want %v", rep.Excluded, want)
	}
	if string(want[0].Reason) != "excluded by stryker config" {
		t.Errorf("reason = %q", want[0].Reason)
	}
}

// assertNothingMeasured is c-5's report shape: no counts, no score, no leg
// time, and the exclusions named.
func assertNothingMeasured(t *testing.T, s *Stryker, rep *Report, want []Exclusion) {
	t.Helper()
	if rep == nil {
		t.Fatal("no report")
	}
	if rep.Killed+rep.Survived+rep.Timeout+rep.Errors+rep.NotCovered != 0 || rep.Score != 0 || len(rep.Files) != 0 {
		t.Errorf("an all-excluded leg reported measurements: %+v", rep)
	}
	if !reflect.DeepEqual(rep.Excluded, want) {
		t.Errorf("Excluded = %v, want %v", rep.Excluded, want)
	}
	if d, ok := s.LegWall(); ok {
		t.Errorf("LegWall = %v, ok — a leg that launched nothing has no leg time", d)
	}
}

// TestStrykerAllExcludedLaunchesNothing is c-5 at the adapter: a leg left
// with nothing to mutate launches no tool and reports nothing measured.
func TestStrykerAllExcludedLaunchesNothing(t *testing.T) {
	t.Run("only test files, remote: no hold, no spawn", func(t *testing.T) {
		failLocalSpawns(t)
		rec := recordRemote(t, nil)
		var holds [][]string
		recordHold(t, &holds, nil)
		s := &Stryker{ProjectRoot: t.TempDir(), PackageManager: "pnpm", Remote: helicon("/srv/dross")}
		rep, err := s.Run([]string{"src/a.test.ts", "src/b.spec.ts"})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(*rec) != 0 {
			t.Errorf("an all-test leg spawned remotely: %v", kinds(*rec))
		}
		if len(holds) != 0 {
			t.Errorf("an all-test leg took the host lock: %v", holds)
		}
		assertNothingMeasured(t, s, rep, []Exclusion{
			{File: "src/a.test.ts", Reason: ExcludedTestFile},
			{File: "src/b.spec.ts", Reason: ExcludedTestFile},
		})
	})

	t.Run("helper excludes all, local: the tool is never built", func(t *testing.T) {
		refuseStrykerExec(t)
		partScope(t, excludeScope(ExcludedByStrykerConfig, "src/gen/x.ts", "src/gen/y.ts"))
		root := t.TempDir()
		s := &Stryker{ProjectRoot: root}
		// A stale report the clear would remove: it must survive, because a
		// leg that measures nothing must not even clear one.
		stale := s.reportPath()
		if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stale, []byte(strykerPayload), 0o644); err != nil {
			t.Fatal(err)
		}
		rep, err := s.Run([]string{"src/gen/x.ts", "src/gen/y.ts"})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if _, err := os.Stat(stale); err != nil {
			t.Errorf("the report was cleared for a leg that launched nothing: %v", err)
		}
		assertNothingMeasured(t, s, rep, []Exclusion{
			{File: "src/gen/x.ts", Reason: ExcludedByStrykerConfig},
			{File: "src/gen/y.ts", Reason: ExcludedByStrykerConfig},
		})
	})

	t.Run("helper excludes all, remote: no rm, no tool, no fetch", func(t *testing.T) {
		failLocalSpawns(t)
		useRealScope(t)
		frame := `{"dross_scope":{"files":["src/gen/x.ts"],"verdicts":["config"]}}`
		var rec [][]string
		fh := recordHold(t, &rec, nil)
		scopeRemote(t, &rec, func(argv []string, stdin string) *exec.Cmd {
			if strings.Contains(stdin, "const __dross") {
				return exec.Command("printf", "%s\n", frame)
			}
			return exec.Command("true")
		})
		s := &Stryker{ProjectRoot: t.TempDir(), PackageManager: "pnpm", Remote: helicon("/srv/dross")}
		rep, err := s.Run([]string{"src/gen/x.ts"})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if got, want := scopeKinds(rec), []string{"hold", "prepare", "push", "seed", "restore", "scope", "drop", "release"}; !reflect.DeepEqual(got, want) {
			t.Errorf("sequence = %v, want %v", got, want)
		}
		if fh.releases != 1 {
			t.Errorf("released %d times, want 1", fh.releases)
		}
		assertNothingMeasured(t, s, rep, []Exclusion{{File: "src/gen/x.ts", Reason: ExcludedByStrykerConfig}})
	})
}

// TestStrykerExclusionsAreRepoRelative: under a Workdir the helper is asked
// in the workdir's terms, and every exclusion comes back in the caller's —
// repo-relative, as verify matches them against the files it dispatched.
func TestStrykerExclusionsAreRepoRelative(t *testing.T) {
	s := &Stryker{ProjectRoot: t.TempDir(), Workdir: "web"}
	asked := partScope(t, excludeScope(ExcludedByStrykerConfig, "src/gen/x.ts"))
	partTool(t, s, partReport(t, "src/a.ts"))
	rep, err := s.Run([]string{"web/src/a.ts", "web/src/a.test.ts", "web/src/gen/x.ts"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := [][]string{{"src/a.ts", "src/gen/x.ts"}}; !reflect.DeepEqual(*asked, want) {
		t.Errorf("the scope was asked %v, want workdir-relative %v", *asked, want)
	}
	want := []Exclusion{
		{File: "web/src/a.test.ts", Reason: ExcludedTestFile},
		{File: "web/src/gen/x.ts", Reason: ExcludedByStrykerConfig},
	}
	if !reflect.DeepEqual(rep.Excluded, want) {
		t.Errorf("Excluded = %v, want %v", rep.Excluded, want)
	}
}

// TestOutsideWorkdirPassesThrough: a file outside the Workdir is neither put
// to the helper, whose globs cannot speak for it, nor dropped from the argv.
func TestOutsideWorkdirPassesThrough(t *testing.T) {
	s := &Stryker{ProjectRoot: t.TempDir(), Workdir: "web"}
	asked := partScope(t, nil)
	runs := partTool(t, s, partReport(t, "src/a.ts", "lib/x.ts"))
	rep, err := s.Run([]string{"web/src/a.ts", "lib/x.ts"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := [][]string{{"src/a.ts"}}; !reflect.DeepEqual(*asked, want) {
		t.Errorf("the scope was asked %v, want %v — a file outside the workdir is not its to judge", *asked, want)
	}
	if got := mutateArg(t, onlyRun(t, *runs)); got != "src/a.ts,lib/x.ts" {
		t.Errorf("--mutate = %q, want the outside file kept", got)
	}
	if len(rep.Excluded) != 0 {
		t.Errorf("Excluded = %v, want none", rep.Excluded)
	}
}

// answerScope puts the real scope on the leg and fakes both of its spawns:
// `node` prints frame and exits exit, its stdin kept in the returned file, and
// the tool is partTool's.
func answerScope(t *testing.T, s *Stryker, report []byte, frame string, exit int) (runs *[][]string, stdin string) {
	t.Helper()
	useRealScope(t)
	stdin = filepath.Join(t.TempDir(), "stdin")
	if err := os.MkdirAll(s.workDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	runs = partTool(t, s, report)
	tool := strykerBuildCmd
	strykerBuildCmd = func(s *Stryker, args []string) *exec.Cmd {
		if args[0] == "node" {
			return exec.Command("sh", "-c", fmt.Sprintf("cat > %q; printf '%%s\\n' '%s'; exit %d", stdin, frame, exit))
		}
		return tool(s, args)
	}
	return runs, stdin
}

// TestStrykerNoConfigFailsBeforeTheTool is c-13 at the adapter: a helper that
// finds no config fails the leg, says how to add one, and no stryker run is
// ever built.
func TestStrykerNoConfigFailsBeforeTheTool(t *testing.T) {
	for code, packageKey := range map[string]bool{"no-config": false, "no-config-package-key": true} {
		t.Run(code, func(t *testing.T) {
			s := &Stryker{ProjectRoot: t.TempDir()}
			runs, _ := answerScope(t, s, partReport(t, "src/a.ts"), `{"dross_scope":{"error":"`+code+`"}}`, 2)
			rep, err := s.RunRanges([]string{"src/a.ts"}, map[string][]Range{"src/a.ts": {{Start: 1, End: 2}}})
			wantNoConfigMessage(t, err, packageKey)
			if rep != nil {
				t.Errorf("a leg with no config returned a report: %+v", rep)
			}
			if len(*runs) != 0 {
				t.Errorf("stryker was launched without a config: %v", *runs)
			}
		})
	}
}

// TestEveryFileOutsideWorkdirStillAsks: a leg whose files all lie outside the
// Workdir puts none of them to the helper, but still asks it — over an empty
// list, not null — because the leg needs a config either way.
func TestEveryFileOutsideWorkdirStillAsks(t *testing.T) {
	files := []string{"lib/x.ts", "lib/y.ts"}
	wantAsked := func(t *testing.T, stdin string) {
		t.Helper()
		b, err := os.ReadFile(stdin)
		if err != nil {
			t.Fatalf("the helper was never run: %v", err)
		}
		if want := `const __dross = {"files":[]};` + "\n"; !strings.HasPrefix(string(b), want) {
			t.Errorf("the helper's request is %.60q, want %q", b, want)
		}
	}

	t.Run("no config: refused", func(t *testing.T) {
		s := &Stryker{ProjectRoot: t.TempDir(), Workdir: "web"}
		runs, stdin := answerScope(t, s, partReport(t, files...), `{"dross_scope":{"error":"no-config"}}`, 2)
		rep, err := s.Run(files)
		wantNoConfigMessage(t, err, false)
		wantAsked(t, stdin)
		if rep != nil || len(*runs) != 0 {
			t.Errorf("reported %+v and launched stryker %d times without a config", rep, len(*runs))
		}
	})

	t.Run("config present: every file kept", func(t *testing.T) {
		s := &Stryker{ProjectRoot: t.TempDir(), Workdir: "web"}
		runs, stdin := answerScope(t, s, partReport(t, files...), `{"dross_scope":{"files":[],"verdicts":[]}}`, 0)
		rep, err := s.Run(files)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		wantAsked(t, stdin)
		if got := mutateArg(t, onlyRun(t, *runs)); got != "lib/x.ts,lib/y.ts" {
			t.Errorf("--mutate = %q, want both outside files", got)
		}
		if len(rep.Excluded) != 0 {
			t.Errorf("Excluded = %v, want none", rep.Excluded)
		}
	})
}

// TestPartitionKeepsFilesAndRequestedAligned: once a file is excluded, the
// kept list and the request runArgs derives from it must still pair index
// for index — emptyDryRun asks Constructs about files[i] for the ranges of
// requested[i], and a list shifted by the excluded file would ask about the
// wrong one.
func TestPartitionKeepsFilesAndRequestedAligned(t *testing.T) {
	root := t.TempDir()
	files := []string{"web/src/Widget.svelte", "web/src/Widget.svelte.test.ts", "web/src/Other.svelte"}
	for _, f := range files {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("<p>x</p>\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := &Stryker{ProjectRoot: root, Workdir: "web"}

	// The resolver records each request it is sent; the tool collects no test
	// and writes no report, which is emptyDryRun's case.
	reqLog := filepath.Join(t.TempDir(), "requests")
	resp, err := json.Marshal(astResponse{Constructs: []Construct{{Start: 3, End: 5, Kind: "FunctionDeclaration", Name: "bump"}}})
	if err != nil {
		t.Fatal(err)
	}
	orig := strykerBuildCmd
	strykerBuildCmd = func(_ *Stryker, args []string) *exec.Cmd {
		if args[0] == "node" {
			return exec.Command("sh", "-c", fmt.Sprintf("cat >> %[1]q; echo >> %[1]q; cat <<'DROSSEOF'\n%[2]s\nDROSSEOF", reqLog, resp))
		}
		return exec.Command("sh", "-c", "echo 'INFO DryRunExecutor No tests were found'")
	}
	t.Cleanup(func() { strykerBuildCmd = orig })

	ranges := map[string][]Range{}
	for _, f := range files {
		ranges[f] = []Range{{Start: 10, End: 10}}
	}
	_, rep, err := captureStderr(t, func() (*Report, error) { return s.RunRanges(files, ranges) })
	if err != nil {
		t.Fatalf("RunRanges: %v", err)
	}
	if want := []Exclusion{{File: "web/src/Widget.svelte.test.ts", Reason: ExcludedTestFile}}; !reflect.DeepEqual(rep.Excluded, want) {
		t.Errorf("Excluded = %v, want %v", rep.Excluded, want)
	}

	b, err := os.ReadFile(reqLog)
	if err != nil {
		t.Fatalf("the resolver was never asked: %v", err)
	}
	var askedFor []string
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "const __dross = ")
		if !ok {
			continue
		}
		var req astRequest
		if err := json.Unmarshal([]byte(strings.TrimSuffix(line, ";")), &req); err != nil {
			t.Fatalf("decode request %q: %v", line, err)
		}
		askedFor = append(askedFor, req.File)
	}
	if want := []string{"web/src/Widget.svelte", "web/src/Other.svelte"}; !reflect.DeepEqual(askedFor, want) {
		t.Errorf("Constructs was asked about %v, want %v — files and requested fell out of step", askedFor, want)
	}
}

// scopeRemote swaps the launcher's process seam for one that records every
// argv (stdin trailing, as recordRemote does) and lets run choose the process.
func scopeRemote(t *testing.T, rec *[][]string, run func(argv []string, stdin string) *exec.Cmd) {
	t.Helper()
	orig := launcherCommand
	launcherCommand = func(argv []string, stdin string) *exec.Cmd {
		*rec = append(*rec, append(append([]string(nil), argv...), stdin))
		return run(argv, stdin)
	}
	t.Cleanup(func() { launcherCommand = orig })
}

// scopeKinds is kinds with the two ssh calls a Stryker leg makes before its
// tool told apart: the restore and the scope helper.
func scopeKinds(rec [][]string) []string {
	out := kinds(rec)
	for i, argv := range rec {
		if out[i] != "run" {
			continue
		}
		switch script := remoteScript(argv); {
		case strings.Contains(script, "const __dross"):
			out[i] = "scope"
		case strings.Contains(script, "'pnpm' 'install'"):
			out[i] = "restore"
		case strings.Contains(script, "'npx'"):
			out[i] = "tool"
		}
	}
	return out
}

// TestStrykerScopeFailureIsALegError: a helper that fails or hangs fails the
// leg — named, before the tool, with the host lock released. Carrying on
// with every file would mutate exactly what the config excludes.
func TestStrykerScopeFailureIsALegError(t *testing.T) {
	lowerScopeTimeout := func(t *testing.T) {
		orig := strykerScopeTimeout
		strykerScopeTimeout = 200 * time.Millisecond
		t.Cleanup(func() { strykerScopeTimeout = orig })
	}
	assertScopeError := func(t *testing.T, rep *Report, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("a failed scope returned a report: %+v", rep)
		}
		if !errors.Is(err, ErrStrykerScope) || !strings.Contains(err.Error(), "stryker scope") {
			t.Errorf("error does not name the stryker scope: %v", err)
		}
		if rep != nil {
			t.Errorf("a failed scope still produced a Report: %+v", rep)
		}
	}
	localNode := func(t *testing.T, node *exec.Cmd) {
		orig := strykerBuildCmd
		strykerBuildCmd = func(_ *Stryker, args []string) *exec.Cmd {
			if args[0] != "node" {
				t.Fatalf("the tool was spawned after a failed scope: %v", args)
			}
			return node
		}
		t.Cleanup(func() { strykerBuildCmd = orig })
	}

	t.Run("local non-zero exit", func(t *testing.T) {
		useRealScope(t)
		localNode(t, exec.Command("sh", "-c", "exit 3"))
		s := &Stryker{ProjectRoot: t.TempDir()}
		rep, err := s.Run([]string{"src/a.ts"})
		assertScopeError(t, rep, err)
	})

	// The helper ran to exit 0 but its framed line does not parse: the parse
	// error alone fails the leg — no exit code to blame, none named.
	t.Run("local malformed answer, exit 0", func(t *testing.T) {
		useRealScope(t)
		localNode(t, exec.Command("sh", "-c", `printf '%s\n' '{"dross_scope":nope}'`))
		s := &Stryker{ProjectRoot: t.TempDir()}
		rep, err := s.Run([]string{"src/a.ts"})
		assertScopeError(t, rep, err)
		if err != nil && (!strings.Contains(err.Error(), "malformed") || strings.Contains(err.Error(), "exited")) {
			t.Errorf("error is not the bare parse failure: %v", err)
		}
	})

	// A well-framed answer from a helper that then exited non-zero is not an
	// answer to trust: the exit fails the leg.
	t.Run("local valid answer, non-zero exit", func(t *testing.T) {
		useRealScope(t)
		localNode(t, exec.Command("sh", "-c", `printf '%s\n' '{"dross_scope":{"files":["src/a.ts"],"verdicts":["mutate"]}}'; exit 3`))
		s := &Stryker{ProjectRoot: t.TempDir()}
		rep, err := s.Run([]string{"src/a.ts"})
		assertScopeError(t, rep, err)
		if err != nil && !strings.Contains(err.Error(), "answered but exited 3") {
			t.Errorf("error does not name the non-zero exit after an answer: %v", err)
		}
	})

	t.Run("local hang is killed", func(t *testing.T) {
		useRealScope(t)
		lowerScopeTimeout(t)
		localNode(t, exec.Command("sleep", "30"))
		s := &Stryker{ProjectRoot: t.TempDir()}
		start := time.Now()
		rep, err := s.Run([]string{"src/a.ts"})
		assertScopeError(t, rep, err)
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("the hung helper was not killed at the bound: took %v", took)
		}
	})

	for _, tc := range []struct {
		name string
		node func() *exec.Cmd
		hang bool
	}{
		{name: "remote non-zero exit", node: func() *exec.Cmd { return exec.Command("sh", "-c", "exit 3") }},
		{name: "remote hang is killed", node: func() *exec.Cmd { return exec.Command("sleep", "30") }, hang: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failLocalSpawns(t)
			useRealScope(t)
			if tc.hang {
				lowerScopeTimeout(t)
			}
			var rec [][]string
			fh := recordHold(t, &rec, nil)
			scopeRemote(t, &rec, func(argv []string, stdin string) *exec.Cmd {
				if strings.Contains(stdin, "const __dross") {
					return tc.node()
				}
				return exec.Command("true")
			})
			s := &Stryker{ProjectRoot: t.TempDir(), PackageManager: "pnpm", Remote: helicon("/srv/dross")}
			start := time.Now()
			rep, err := s.Run([]string{"src/a.ts"})
			assertScopeError(t, rep, err)
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("the hung ssh was not killed at the bound: took %v", took)
			}
			if got, want := scopeKinds(rec), []string{"hold", "prepare", "push", "seed", "restore", "scope", "drop", "release"}; !reflect.DeepEqual(got, want) {
				t.Errorf("sequence = %v, want %v — nothing may follow a failed scope but the drop and the release", got, want)
			}
			if fh.releases != 1 {
				t.Errorf("the host lock was released %d times, want 1", fh.releases)
			}
		})
	}
}

// TestStrykerScopeTimeoutProductionValue pins the bound as production sets
// it: zero would kill every helper at once, and none would let a hung one
// hold the host forever.
func TestStrykerScopeTimeoutProductionValue(t *testing.T) {
	if prodStrykerScopeTimeout != 2*time.Minute {
		t.Errorf("strykerScopeTimeout = %v, want 2m", prodStrykerScopeTimeout)
	}
}

// TestStrykerScopeEmptyStdinNamesTheCause: a runtime prefix that does not
// forward stdin leaves `node -` running an empty program — exit 0, nothing
// printed. The error says what to fix, not that the answer was missing.
func TestStrykerScopeEmptyStdinNamesTheCause(t *testing.T) {
	useRealScope(t)
	s := &Stryker{ProjectRoot: t.TempDir(), Prefix: "docker exec app"}
	orig := strykerBuildCmd
	strykerBuildCmd = func(_ *Stryker, args []string) *exec.Cmd {
		if args[0] != "node" {
			t.Fatalf("the tool was spawned after a failed scope: %v", args)
		}
		// docker exec without -i: the container's node sees no stdin.
		return exec.Command("true")
	}
	t.Cleanup(func() { strykerBuildCmd = orig })

	rep, err := s.Run([]string{"src/a.ts"})
	if err == nil {
		t.Fatalf("a prefix that dropped stdin returned a report: %+v", rep)
	}
	if !errors.Is(err, ErrStrykerScope) || !strings.Contains(err.Error(), "must forward stdin") {
		t.Errorf("error does not name the stdin cause: %v", err)
	}
	if strings.Contains(err.Error(), "gave no answer") {
		t.Errorf("error is a bare parse failure: %v", err)
	}
}

// TestStrykerRemoteScopeRunsAfterRestoreBeforeTool: the helper runs on the
// leg's own launcher — after the one push and the one restore it needs to
// resolve Stryker, before the report is cleared and the tool runs — and its
// program travels on the ssh's stdin, after the script that cds and execs it.
func TestStrykerRemoteScopeRunsAfterRestoreBeforeTool(t *testing.T) {
	failLocalSpawns(t)
	useRealScope(t)
	frame := `{"dross_scope":{"files":["src/a.ts"],"verdicts":["mutate"]}}`
	var rec [][]string
	fh := recordHold(t, &rec, nil)
	scopeRemote(t, &rec, func(argv []string, stdin string) *exec.Cmd {
		switch {
		case strings.Contains(stdin, "const __dross"):
			return exec.Command("printf", "%s\n", frame)
		case isFetch(argv):
			if err := os.WriteFile(argv[3], []byte(strykerPayload), 0o644); err != nil {
				t.Fatalf("fake fetch write: %v", err)
			}
		}
		return exec.Command("true")
	})
	s := &Stryker{ProjectRoot: t.TempDir(), Workdir: "web", PackageManager: "pnpm", Remote: helicon("/srv/dross")}
	rep, err := s.Run([]string{"web/src/a.ts"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []string{"hold", "prepare", "push", "seed", "restore", "scope", "rm", "tool", "fetch", "drop", "release"}
	if got := scopeKinds(rec); !reflect.DeepEqual(got, want) {
		t.Fatalf("sequence = %v, want %v", got, want)
	}
	if fh.releases != 1 {
		t.Errorf("released %d times, want 1", fh.releases)
	}
	script := withoutRegistration(t, *s.Remote, remoteScript(rec[5]))
	cmdLine, payload, ok := strings.Cut(script, " || exit\n")
	if !ok {
		t.Fatalf("the scope script does not end its command line before the payload: %q", script)
	}
	if !strings.HasPrefix(cmdLine, "cd '"+legDir("/srv/dross", "stryker")+"/web' && ") || !strings.HasSuffix(cmdLine, "'node' '-'") {
		t.Errorf("the scope does not exec `node -` in the joined workdir: %q", cmdLine)
	}
	if !strings.HasPrefix(payload, `const __dross = {"files":["src/a.ts"]};`+"\n") || !strings.HasSuffix(payload, strykerScopeScript) {
		t.Errorf("the payload is not the prelude plus the helper: %.120q", payload)
	}
	if rep.Killed != 1 || len(rep.Excluded) != 0 {
		t.Errorf("report = %+v", rep)
	}
}

// TestStrykerScopeHonoursDockerPrefix: locally the helper takes the tool's own
// route — the runtime prefix wraps `node -`, it runs in the leg's workdir, and
// its program arrives on stdin.
func TestStrykerScopeHonoursDockerPrefix(t *testing.T) {
	useRealScope(t)
	root := t.TempDir()
	s := &Stryker{ProjectRoot: root, Workdir: "web", Prefix: "docker compose exec app"}
	if err := os.MkdirAll(filepath.Join(root, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	frame := `{"dross_scope":{"files":["src/a.ts"],"verdicts":["mutate"]}}`
	capture := t.TempDir()
	var helperArgv []string
	orig := strykerBuildCmd
	strykerBuildCmd = func(s *Stryker, args []string) *exec.Cmd {
		if args[0] == "node" {
			helperArgv = s.buildCmd(args).Args
			return exec.Command("sh", "-c", fmt.Sprintf("pwd > %q; cat > %q; printf '%%s\\n' '%s'",
				filepath.Join(capture, "pwd"), filepath.Join(capture, "stdin"), frame))
		}
		path := s.reportPath()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strykerPayload), 0o644); err != nil {
			t.Fatal(err)
		}
		return exec.Command("true")
	}
	t.Cleanup(func() { strykerBuildCmd = orig })

	if _, err := s.Run([]string{"web/src/a.ts"}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []string{"docker", "compose", "exec", "app", "node", "-"}; !reflect.DeepEqual(helperArgv, want) {
		t.Errorf("helper argv = %v, want %v", helperArgv, want)
	}
	pwd, err := os.ReadFile(filepath.Join(capture, "pwd"))
	if err != nil {
		t.Fatal(err)
	}
	gotDir, err := filepath.EvalSymlinks(strings.TrimSpace(string(pwd)))
	if err != nil {
		t.Fatalf("resolve the helper's directory: %v", err)
	}
	wantDir, err := filepath.EvalSymlinks(filepath.Join(root, "web"))
	if err != nil {
		t.Fatalf("resolve the workdir: %v", err)
	}
	if gotDir != wantDir {
		t.Errorf("the helper ran in %q, want the workdir %q", gotDir, wantDir)
	}
	stdin, err := os.ReadFile(filepath.Join(capture, "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `const __dross = {"files":["src/a.ts"]};` + "\n" + strykerScopeScript; string(stdin) != want {
		t.Errorf("the helper's stdin is not the prelude plus the script (%d bytes, want %d)", len(stdin), len(want))
	}
}

// reuseFixture writes report at s's report path and makes every spawn — the
// tool and the scope helper alike — fail the test.
func reuseFixture(t *testing.T, s *Stryker, report string) {
	t.Helper()
	path := s.reportPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(report), 0o644); err != nil {
		t.Fatal(err)
	}
	refuseStrykerExec(t)
	useRealScope(t)
}

// TestStrykerReuseReportSkipsTestFilesWithoutSpawning: the reuse arm applies
// the static filter and nothing else. A test file's rows in the reused report
// are dropped with it — survivors, per-file row and score alike — and it is
// not requested, so checkInstrumented has nothing to refuse.
func TestStrykerReuseReportSkipsTestFilesWithoutSpawning(t *testing.T) {
	s := &Stryker{ProjectRoot: t.TempDir(), ReuseReport: true}
	reuseFixture(t, s, `{"schemaVersion":"1.0","files":{
"src/a.ts":{"language":"typescript","source":"x","mutants":[{"id":"1","mutatorName":"BooleanLiteral","replacement":"false","status":"Killed",
"location":{"start":{"line":1,"column":1},"end":{"line":1,"column":2}}}]},
"src/a.test.ts":{"language":"typescript","source":"x","mutants":[{"id":"2","mutatorName":"StringLiteral","replacement":"\"\"","status":"Survived",
"location":{"start":{"line":3,"column":1},"end":{"line":3,"column":2}}}]}}}`)

	_, rep, err := captureStderr(t, func() (*Report, error) { return s.Run([]string{"src/a.ts", "src/a.test.ts"}) })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if want := []Exclusion{{File: "src/a.test.ts", Reason: ExcludedTestFile}}; !reflect.DeepEqual(rep.Excluded, want) {
		t.Errorf("Excluded = %v, want %v", rep.Excluded, want)
	}
	if _, ok := rep.Files["src/a.test.ts"]; ok {
		t.Errorf("the test file kept a Files row: %v", rep.Files)
	}
	for _, m := range rep.Surviving {
		if m.File == "src/a.test.ts" {
			t.Errorf("the test file's survivor was reported: %+v", m)
		}
	}
	if rep.Killed != 1 || rep.Survived != 0 || rep.Score != 1 {
		t.Errorf("aggregates still count the test file: killed=%d survived=%d score=%v", rep.Killed, rep.Survived, rep.Score)
	}
}

// TestStrykerReuseReportConfigExclusionIsDegraded pins D-10, the accepted
// trade-off: the reuse arm spawns nothing, so it cannot run the helper and a
// config-excluded file is reported as measured — no exclusion — with a line
// on stderr saying the reuse could not apply the config.
func TestStrykerReuseReportConfigExclusionIsDegraded(t *testing.T) {
	s := &Stryker{ProjectRoot: t.TempDir(), ReuseReport: true}
	reuseFixture(t, s, strykerPayload)

	stderr, rep, err := captureStderr(t, func() (*Report, error) { return s.Run([]string{"src/a.ts", "src/gen/x.ts"}) })
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(rep.Excluded) != 0 {
		t.Errorf("the reuse arm attributed an exclusion it cannot know: %v", rep.Excluded)
	}
	if !strings.Contains(stderr, "reuse cannot apply stryker config exclusions") {
		t.Errorf("stderr does not say the config was not applied:\n%s", stderr)
	}
	// Still requested: the file with no mutants is named as measured-empty,
	// not silently dropped.
	if !strings.Contains(stderr, "contributed no mutants") || !strings.Contains(stderr, "src/gen/x.ts") {
		t.Errorf("the config-excluded file was not treated as requested:\n%s", stderr)
	}
}

// TestStrykerOrdinaryPathArgvUnchangedThroughScope is c-6: through a scope
// that keeps everything, an ordinary path's argv is exactly what it was.
func TestStrykerOrdinaryPathArgvUnchangedThroughScope(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ranges map[string][]Range
		mutate string
	}{
		{name: "whole", mutate: "src/lib/util.ts"},
		{name: "ranged", ranges: map[string][]Range{"src/lib/util.ts": {{Start: 3, End: 9}}}, mutate: "src/lib/util.ts:3-9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Stryker{ProjectRoot: t.TempDir()}
			asked := partScope(t, nil)
			runs := partTool(t, s, partReport(t, "src/lib/util.ts"))
			if _, err := s.RunRanges([]string{"src/lib/util.ts"}, tc.ranges); err != nil {
				t.Fatalf("RunRanges: %v", err)
			}
			want := []string{"npx", "--yes", strykerPin, "run", "--mutate", tc.mutate, "--reporters", "json", "--allowEmpty"}
			if got := onlyRun(t, *runs); !reflect.DeepEqual(got, want) {
				t.Errorf("argv = %q, want %q", got, want)
			}
			if len(*asked) != 1 {
				t.Errorf("the scope was asked %d times, want once", len(*asked))
			}
		})
	}
}

// TestStrykerScopeSeamDefaultIsReal: what TestMain parked was the real scope,
// so production runs the helper rather than a keep-everything stand-in.
func TestStrykerScopeSeamDefaultIsReal(t *testing.T) {
	if prodStrykerScope == nil {
		t.Fatal("TestMain saved no production scope seam")
	}
	if got, want := reflect.ValueOf(prodStrykerScope).Pointer(), reflect.ValueOf((*Stryker).scope).Pointer(); got != want {
		t.Error("the production scope seam is not (*Stryker).scope")
	}
}
