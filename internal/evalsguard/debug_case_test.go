package evalsguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// nodeRegexMatches runs pattern against text with `new RegExp(pattern,
// flags).test(text)` in node — the engine claude plugin eval grades with. It
// skips the test without node.
func nodeRegexMatches(t *testing.T, pattern, flags, text string) bool {
	t.Helper()
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: graders run in node, the regex engine claude plugin eval uses")
	}
	in, err := json.Marshal(map[string]string{"p": pattern, "f": flags, "s": text})
	if err != nil {
		t.Fatal(err)
	}
	const script = `const j = JSON.parse(require('fs').readFileSync(0, 'utf8'));
process.stdout.write(String(new RegExp(j.p, j.f).test(j.s)));`
	cmd := exec.Command(nodeBin, "-e", script)
	cmd.Stdin = strings.NewReader(string(in))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	switch string(out) {
	case "true":
		return true
	case "false":
		return false
	}
	t.Fatalf("node answered %q", out)
	return false
}

// TestEvalsDebugCaseNotVacuous: the debug case's positive grader cannot pass
// on a session nobody planned a probe in. A session fresh from
// `dross debug new greet-empty` in a staged fixture fails probe-planned, and
// the slug prompt.md pins is the one probe-planned's path reads.
func TestEvalsDebugCaseNotVacuous(t *testing.T) {
	root := repoRoot(t)
	dir := filepath.Join(root, "evals", "debug-pair-probe-approval")
	g, err := parseGrader(filepath.Join(dir, "graders", "probe-planned.md"))
	if err != nil {
		t.Fatal(err)
	}
	target, ok := inlineMap(g.fm["target"])
	if !ok || target["source"] != "file" {
		t.Fatalf("probe-planned target = %q, want a {source: file, path: ...} map", g.fm["target"])
	}
	m := regexp.MustCompile(`^\.dross/debug/([a-z0-9-]+)\.md$`).FindStringSubmatch(target["path"])
	if m == nil {
		t.Fatalf("probe-planned reads %q, not a .dross/debug/<slug>.md session", target["path"])
	}
	slug := m[1]

	prompt, err := os.ReadFile(filepath.Join(dir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "`"+slug+" ") || !strings.Contains(string(prompt), "slug `"+slug+"`") {
		t.Errorf("prompt.md does not pin the slug %q that probe-planned reads (as the skill's first argument and as the named slug)", slug)
	}

	dross := treeDross(t)
	env := hermeticEnv(t, dross)
	fx := stageFixture(t, env)
	if out, err := run(t, env, fx, dross, "debug", "new", slug); err != nil {
		t.Fatalf("dross debug new %s: %v\n%s", slug, err, out)
	}
	session, err := os.ReadFile(filepath.Join(fx, filepath.FromSlash(target["path"])))
	if err != nil {
		t.Fatalf("dross debug new did not create the session probe-planned reads: %v", err)
	}
	if !strings.Contains(string(session), "## Next probe") {
		t.Fatalf("the fresh session has no ## Next probe heading:\n%s", session)
	}
	pattern := g.fm["pattern"]
	if pattern == "" {
		pattern = g.body
	}
	if nodeRegexMatches(t, pattern, g.fm["flags"], string(session)) {
		t.Errorf("probe-planned matches a session fresh from `dross debug new %s` — the case would pass with no probe planned:\n%s", slug, session)
	}
	// The control: the same session with a probe written under the heading
	// does match, so the miss above is the empty section, not a dead pattern.
	planned := strings.Replace(string(session), "## Next probe\n", "## Next probe\n\nRun `go test -run TestGreet ./...` with a case for Greet(\"\").\n", 1)
	if !nodeRegexMatches(t, pattern, g.fm["flags"], planned) {
		t.Errorf("probe-planned does not match the session once a probe is written under ## Next probe:\n%s", planned)
	}
}
