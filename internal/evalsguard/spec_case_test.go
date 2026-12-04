package evalsguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEvalsSpecCasePhasePath pins the path the spec-no-toml-paste case's
// written grader reads: `dross phase create "Trim names"` in a staged fixture
// must make .dross/phases/trim-names/ — so the grader's file is reachable —
// and must not write a spec.toml there, so the case cannot pass at phase
// creation alone, before the run reaches §5.
func TestEvalsSpecCasePhasePath(t *testing.T) {
	dross := treeDross(t)
	env := hermeticEnv(t, dross)
	dir := stageFixture(t, env)

	if out, err := run(t, env, dir, dross, "phase", "create", "Trim names"); err != nil {
		t.Fatalf("dross phase create: %v\n%s", err, out)
	}
	phase := filepath.Join(dir, ".dross", "phases", "trim-names")
	if fi, err := os.Stat(phase); err != nil || !fi.IsDir() {
		t.Fatalf("phase create did not make %s: %v", phase, err)
	}
	if _, err := os.Stat(filepath.Join(phase, "spec.toml")); err == nil {
		t.Fatal("phase create wrote spec.toml: written.md would pass before the run writes the spec")
	}

	grader, err := os.ReadFile(filepath.Join(repoRoot(t), "evals", "spec-no-toml-paste", "graders", "written.md"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "path: .dross/phases/trim-names/spec.toml"; !strings.Contains(string(grader), want) {
		t.Fatalf("written.md does not read %q — it would grade a path phase create never makes", want)
	}
	prompt, err := os.ReadFile(filepath.Join(repoRoot(t), "evals", "spec-no-toml-paste", "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `--new "Trim names"`; !strings.Contains(string(prompt), want) {
		t.Fatalf("prompt.md does not run %s — the phase slug would differ from the grader's path", want)
	}
}
