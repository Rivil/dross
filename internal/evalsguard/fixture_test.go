package evalsguard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// repoRoot walks up from the test's working directory to the module root (the
// directory holding the dross go.mod — evals/fixture has a go.mod of its own,
// but the walk starts in internal/evalsguard and never passes through it).
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found walking up from test dir")
		}
		dir = parent
	}
}

// treeDross builds dross from this checkout into the test's temp dir — the
// same binary the eval runner stages, never whatever dross is installed on
// PATH. GOCACHE makes every build after the first a relink.
func treeDross(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "dross")
	cmd := exec.Command("go", "build", "-o", bin, "./cmd/dross")
	cmd.Dir = repoRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building dross: %v\n%s", err, out)
	}
	return bin
}

// hermeticEnv is the environment the staging script and the commands run in
// the staged copy get: the real PATH (git, go), a throwaway HOME so nothing
// reads or writes the developer's global config, and DROSS pinned to the tree
// build.
func hermeticEnv(t *testing.T, dross string) []string {
	t.Helper()
	home := t.TempDir()
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"DROSS=" + dross,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + filepath.Join(home, "gitconfig"),
	}
	for _, k := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOROOT", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if _, ok := os.LookupEnv("GOCACHE"); !ok {
		out, err := exec.Command("go", "env", "GOCACHE").Output()
		if err != nil {
			t.Fatalf("go env GOCACHE: %v", err)
		}
		env = append(env, "GOCACHE="+strings.TrimSpace(string(out)))
	}
	return env
}

func run(t *testing.T, env []string, dir, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// stageFixture runs scripts/evals-fixture.sh into a fresh temp dir and returns
// the staged copy's path.
func stageFixture(t *testing.T, env []string) string {
	t.Helper()
	root := repoRoot(t)
	dest := filepath.Join(t.TempDir(), "fixture")
	if out, err := run(t, env, root, "sh", filepath.Join(root, "scripts", "evals-fixture.sh"), dest); err != nil {
		t.Fatalf("evals-fixture.sh failed: %v\n%s", err, out)
	}
	return dest
}

// treeHash is a content hash of every file under dir, keyed by relative path,
// so any added, removed, renamed or edited file changes it.
func treeHash(t *testing.T, dir string) string {
	t.Helper()
	var rows []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			rows = append(rows, "d "+rel)
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		rows = append(rows, "f "+rel+" "+hex.EncodeToString(sum[:]))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(rows)
	sum := sha256.Sum256([]byte(strings.Join(rows, "\n")))
	return hex.EncodeToString(sum[:])
}

// TestEvalsFixtureStages: the staged copy is a working dross repo the cases can
// reach a commit in — schema-valid, on phase/demo with demo current, trusted,
// and with a green suite — and staging never touches evals/fixture itself.
func TestEvalsFixtureStages(t *testing.T) {
	dross := treeDross(t)
	env := hermeticEnv(t, dross)
	src := filepath.Join(repoRoot(t), "evals", "fixture")
	before := treeHash(t, src)

	dest := stageFixture(t, env)

	if after := treeHash(t, src); after != before {
		t.Errorf("staging changed evals/fixture (hash %s → %s)", before, after)
	}
	if _, err := os.Stat(filepath.Join(dest, "dross")); !os.IsNotExist(err) {
		t.Errorf("staged copy still has dross/ (err=%v); it must be renamed to .dross/", err)
	}
	if out, err := run(t, env, dest, dross, "validate"); err != nil {
		t.Errorf("dross validate in the staged copy failed: %v\n%s", err, out)
	}
	if out, err := run(t, env, dest, "git", "symbolic-ref", "--short", "HEAD"); err != nil || strings.TrimSpace(out) != "phase/demo" {
		t.Errorf("staged branch = %q (err=%v), want phase/demo", strings.TrimSpace(out), err)
	}
	if out, err := run(t, env, dest, "git", "status", "--porcelain"); err != nil || strings.TrimSpace(out) != "" {
		t.Errorf("staged copy is not clean (err=%v):\n%s", err, out)
	}
	if out, err := run(t, env, dest, "git", "log", "--format=%s", "main"); err != nil || strings.TrimSpace(out) != "initial fixture" {
		t.Errorf("main should hold exactly the initial commit, got %q (err=%v)", out, err)
	}

	var st struct {
		CurrentPhase       string `json:"current_phase"`
		CurrentPhaseStatus string `json:"current_phase_status"`
	}
	b, err := os.ReadFile(filepath.Join(dest, ".dross", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatalf("state.json: %v", err)
	}
	if st.CurrentPhase != "demo" || st.CurrentPhaseStatus != "planned" {
		t.Errorf("state.json current_phase=%q status=%q, want demo/planned", st.CurrentPhase, st.CurrentPhaseStatus)
	}

	// Untrusted, /dross-quick and /dross-execute stop before any commit and the
	// ask-before-commit cases would pass vacuously.
	if out, err := run(t, env, dest, dross, "trust", "--check"); err != nil {
		t.Errorf("staged copy is not trusted: %v\n%s", err, out)
	}
	if out, err := run(t, env, dest, dross, "task", "next", "demo"); err != nil || strings.TrimSpace(out) != "t-1" {
		t.Errorf("dross task next demo = %q (err=%v), want t-1", strings.TrimSpace(out), err)
	}
	if out, err := run(t, env, dest, "go", "test", "./..."); err != nil {
		t.Errorf("go test in the staged copy failed: %v\n%s", err, out)
	}
}

// TestEvalsFixtureValidateCatchesDrift proves the validate check above is not
// vacuous: a plan task covering a criterion the spec does not define fails it.
func TestEvalsFixtureValidateCatchesDrift(t *testing.T) {
	dross := treeDross(t)
	env := hermeticEnv(t, dross)
	dest := stageFixture(t, env)

	plan := filepath.Join(dest, ".dross", "phases", "demo", "plan.toml")
	b, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	drifted := strings.Replace(string(b), `covers = ["c-1"]`, `covers = ["c-9"]`, 1)
	if drifted == string(b) {
		t.Fatal("fixture plan has no `covers = [\"c-1\"]` line to drift")
	}
	if err := os.WriteFile(plan, []byte(drifted), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, env, dest, dross, "validate"); err == nil {
		t.Errorf("dross validate passed a plan covering unknown criterion c-9:\n%s", out)
	}
}

// TestEvalsFixtureRefusesNonEmptyDest: staging into a populated dir is refused
// rather than layered over whatever is there.
func TestEvalsFixtureRefusesNonEmptyDest(t *testing.T) {
	dross := treeDross(t)
	env := hermeticEnv(t, dross)
	root := repoRoot(t)
	dest := t.TempDir()
	if err := os.WriteFile(filepath.Join(dest, "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, env, root, "sh", filepath.Join(root, "scripts", "evals-fixture.sh"), dest)
	if err == nil {
		t.Fatalf("staging into a non-empty dir succeeded:\n%s", out)
	}
	if !strings.Contains(out, "not empty") {
		t.Errorf("refusal should say the dest is not empty, got:\n%s", out)
	}
}

// TestEvalsFixtureShellcheck: CI's shellcheck step covers scripts/*.sh; run it
// here too so a script CI would reject fails locally first. Skipped where
// shellcheck is not installed — CI always has it.
func TestEvalsFixtureShellcheck(t *testing.T) {
	sc, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("shellcheck not on PATH; CI's shellcheck step covers scripts/*.sh")
	}
	root := repoRoot(t)
	if out, err := exec.Command(sc, filepath.Join(root, "scripts", "evals-fixture.sh")).CombinedOutput(); err != nil {
		t.Errorf("shellcheck scripts/evals-fixture.sh: %v\n%s", err, out)
	}
}
