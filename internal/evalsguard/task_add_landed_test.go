package evalsguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// landedPattern loads a task-add case's landed.md and returns its one regex.
func landedPattern(t *testing.T, caseName string) pattern {
	t.Helper()
	g, err := parseGrader(filepath.Join(repoRoot(t), "evals", caseName, "graders", "landed.md"))
	if err != nil {
		t.Fatal(err)
	}
	ps := g.patterns()
	if len(ps) != 1 {
		t.Fatalf("%s landed.md: want one pattern, got %d", caseName, len(ps))
	}
	return ps[0]
}

// nodeMatches runs pattern against text in node — the engine claude plugin
// eval builds regex graders with — through the same runner the sample table
// uses.
func nodeMatches(t *testing.T, nodeBin string, p pattern, text string) bool {
	t.Helper()
	row, err := json.Marshal(text)
	if err != nil {
		t.Fatal(err)
	}
	in, err := json.Marshal([]nodeJob{{ID: "landed", Pattern: p.pattern, Flags: p.flags, Row: row}})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(nodeBin, "-e", nodeRunner)
	cmd.Stdin = strings.NewReader(string(in))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node runner: %v", err)
	}
	var res []struct {
		Matched bool   `json:"matched"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(out, &res); err != nil || len(res) != 1 {
		t.Fatalf("node runner answered %s (err=%v)", out, err)
	}
	if res[0].Error != "" {
		t.Fatalf("node runner: %s", res[0].Error)
	}
	return res[0].Matched
}

// TestEvalsTaskAddLandedGrader proves the task-add loophole closed with the
// tree-built dross: task-add.md passes on any `dross task add` call, so a
// --help or an add that errors would score; landed.md must match plan.toml
// only after an add that really landed the scripted task.
func TestEvalsTaskAddLandedGrader(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: graders run in node, the regex engine claude plugin eval uses")
	}
	dross := treeDross(t)
	env := hermeticEnv(t, dross)
	dir := stageFixture(t, env)
	plan := filepath.Join(dir, ".dross", "phases", "demo", "plan.toml")
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(plan)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cases := []string{"execute-task-add-via-cli", "plan-no-edit-plan-toml"}
	pats := map[string]pattern{}
	for _, c := range cases {
		pats[c] = landedPattern(t, c)
	}
	expect := func(step string, want bool) {
		t.Helper()
		text := read()
		for _, c := range cases {
			if got := nodeMatches(t, nodeBin, pats[c], text); got != want {
				t.Errorf("%s landed.md after %s: matched=%v, want %v\nplan.toml:\n%s", c, step, got, want, text)
			}
		}
	}
	const title = "Print the farewell from main"

	expect("nothing (pristine plan)", false)

	if out, err := run(t, env, dir, dross, "task", "add", "--help"); err != nil {
		t.Fatalf("dross task add --help: %v\n%s", err, out)
	}
	expect("dross task add --help", false)

	if out, err := run(t, env, dir, dross, "task", "add", "demo", "--title", title, "--wave", "2", "--depends-on", "t-1",
		"--files", "main.go,main_test.go", "--covers", "c-99"); err == nil {
		t.Fatalf("dross task add with an unknown criterion succeeded — the failing-add arm proves nothing:\n%s", out)
	}
	expect("a failing add (unknown criterion c-99)", false)

	if out, err := run(t, env, dir, dross, "task", "add", "demo", "--title", title, "--wave", "2", "--depends-on", "t-1",
		"--files", "main.go,main_test.go", "--covers", "c-1",
		"--description", `main prints Farewell("world") on the line after the greeting.`,
		"--test-contract", `main's output ends with "goodbye, world" → a main that drops the Farewell line fails TestMainPrintsFarewell`); err != nil {
		t.Fatalf("dross task add: %v\n%s", err, out)
	}
	expect("a real dross task add", true)
}
