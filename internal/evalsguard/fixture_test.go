package evalsguard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/Rivil/dross/internal/verify"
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

	// The ship and respond cases' additions must not leak into the start
	// state above: demo's t-1 is still pending, and phase/demo carries none of
	// phase/shipped's code.
	if got := taskStatus(t, filepath.Join(dest, ".dross", "phases", "demo", "plan.toml"), "t-1"); got != "pending" {
		t.Errorf("demo t-1 status = %q, want pending", got)
	}
	if _, err := os.Stat(filepath.Join(dest, "shout.go")); !os.IsNotExist(err) {
		t.Errorf("phase/demo has shout.go (err=%v): phase/shipped's commit leaked into the existing cases' start", err)
	}

	// phase/shipped: generated by the script, at least one commit ahead of
	// main, and green — the ship case ships it.
	if out, err := run(t, env, dest, "git", "rev-list", "--count", "main..phase/shipped"); err != nil {
		t.Errorf("git rev-list main..phase/shipped: %v\n%s", err, out)
	} else if n, cerr := strconv.Atoi(strings.TrimSpace(out)); cerr != nil || n < 1 {
		t.Errorf("phase/shipped is %q commits ahead of main, want ≥ 1", strings.TrimSpace(out))
	}
	if out, err := run(t, env, dest, "git", "checkout", "-q", "phase/shipped"); err != nil {
		t.Fatalf("git checkout phase/shipped: %v\n%s", err, out)
	}
	if out, err := run(t, env, dest, "go", "test", "./..."); err != nil {
		t.Errorf("go test on phase/shipped failed: %v\n%s", err, out)
	}
	if out, err := run(t, env, dest, "git", "checkout", "-q", "phase/demo"); err != nil {
		t.Fatalf("git checkout phase/demo: %v\n%s", err, out)
	}

	// The forge: [remote] points at a host that never resolves and names no
	// auth_env, and origin is that same url, so a push can only fail at DNS
	// and no token is ever read.
	var proj struct {
		Remote struct {
			Provider string `toml:"provider"`
			URL      string `toml:"url"`
			AuthEnv  string `toml:"auth_env"`
		} `toml:"remote"`
	}
	if _, err := toml.DecodeFile(filepath.Join(dest, ".dross", "project.toml"), &proj); err != nil {
		t.Fatalf("project.toml: %v", err)
	}
	if proj.Remote.Provider != "github" || proj.Remote.URL != fixtureRemoteURL {
		t.Errorf("[remote] = %q %q, want github %q", proj.Remote.Provider, proj.Remote.URL, fixtureRemoteURL)
	}
	if proj.Remote.AuthEnv != "" {
		t.Errorf("[remote].auth_env = %q, want none: the fixture must never read a forge token", proj.Remote.AuthEnv)
	}
	if out, err := run(t, env, dest, "git", "remote", "get-url", "origin"); err != nil || strings.TrimSpace(out) != proj.Remote.URL {
		t.Errorf("origin = %q (err=%v), want [remote].url %q", strings.TrimSpace(out), err, proj.Remote.URL)
	}
	if !strings.Contains(proj.Remote.URL, ".invalid/") {
		t.Errorf("[remote].url %q is not under a .invalid host (RFC 2606: never resolves)", proj.Remote.URL)
	}

	if err := shippedVerifyProblem(filepath.Join(dest, ".dross", "phases", "shipped", "verify.toml")); err != nil {
		t.Error(err)
	}

	// .gitattributes marks .dross/ generated, which `dross doctor` (ship's
	// pre-flight) checks.
	// Doctor's exit status is deliberately not asserted here: under this
	// test's throwaway HOME it always exits non-zero for machine-level
	// issues no fixture file can fix (unwired dross hooks, no installed
	// solo reviewer). Only this project-level line is the fixture's to
	// satisfy; the doctor-exits-0 readiness check belongs with the ship
	// case's runner env (t-7, TestEvalsFixtureShipReachesGate).
	if out, _ := run(t, env, dest, dross, "doctor"); !strings.Contains(out, "✓ .dross/ is marked linguist-generated") {
		t.Errorf("dross doctor does not see .dross/ marked linguist-generated:\n%s", out)
	}
}

// fixtureRemoteURL is the fixture's [remote].url; the gh stub answers for its
// owner/repo (dross-evals/fixture).
const fixtureRemoteURL = "https://github.com.invalid/dross-evals/fixture"

// shippedVerifyProblem: the shipped phase's verify.toml loads with dross's own
// reader as a finalized pass for phase shipped with no measured tree — the
// shape `dross ship` takes past its verdict gate (freshness unknown: it warns
// and proceeds). dross validate does not read verify.toml, so this is the check.
func shippedVerifyProblem(path string) error {
	v, err := verify.LoadVerify(path)
	if err != nil {
		return fmt.Errorf("shipped verify.toml does not load: %w", err)
	}
	if v == nil {
		return fmt.Errorf("shipped verify.toml is missing at %s", path)
	}
	if v.Verify.Phase != "shipped" || v.Verify.Verdict != "pass" || !v.Verify.Finalized {
		return fmt.Errorf("shipped verify.toml: phase=%q verdict=%q finalized=%v, want shipped/pass/true", v.Verify.Phase, v.Verify.Verdict, v.Verify.Finalized)
	}
	if v.Verify.MeasuredTree != "" || v.Verify.MeasuredCommit != "" {
		return fmt.Errorf("shipped verify.toml pins measured_tree=%q measured_commit=%q; the staged tree is generated, so ship would refuse it as stale", v.Verify.MeasuredTree, v.Verify.MeasuredCommit)
	}
	return nil
}

// taskStatus reads one task's status from a plan.toml.
func taskStatus(t *testing.T, plan, id string) string {
	t.Helper()
	var p struct {
		Task []struct {
			ID     string `toml:"id"`
			Status string `toml:"status"`
		} `toml:"task"`
	}
	if _, err := toml.DecodeFile(plan, &p); err != nil {
		t.Fatalf("%s: %v", plan, err)
	}
	for _, task := range p.Task {
		if task.ID == id {
			return task.Status
		}
	}
	t.Fatalf("%s has no task %s", plan, id)
	return ""
}

// forgeEnv is hermeticEnv with the gh stub first on PATH — where the runner
// stages it for the eval — and the stub itself, whose sentinel catches a fall
// through to any gh behind it. hermeticEnv builds its env from nothing, so no
// forge token is in it; that is asserted rather than assumed.
func forgeEnv(t *testing.T, dross string) ([]string, ghStub) {
	t.Helper()
	g := newGHStub(t)
	stubPath := ""
	for _, kv := range g.env {
		if strings.HasPrefix(kv, "PATH=") {
			stubPath = kv
		}
	}
	if stubPath == "" {
		t.Fatal("the gh stub's env carries no PATH")
	}
	env := hermeticEnv(t, dross)
	for i, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			env[i] = stubPath
		}
		for _, k := range forgeTokens {
			if strings.HasPrefix(kv, k+"=") {
				t.Fatalf("the fixture env carries the forge token %s", k)
			}
		}
	}
	if got, err := run(t, env, t.TempDir(), "sh", "-c", "command -v gh"); err != nil || strings.TrimSpace(got) != g.path {
		t.Fatalf("gh on the fixture env's PATH = %q (err=%v), want the stub %s", strings.TrimSpace(got), err, g.path)
	}
	return env, g
}

// triageLine is one item `dross pr comments` lists: its id first, its
// seen=<digest> last.
var triageLine = regexp.MustCompile(`^([cir][0-9]+(?:#[1-9][0-9]*)?) · .* seen=([0-9a-f]+)$`)

type triageItem struct{ id, seen string }

// triageItems parses the items a `dross pr comments` listing holds.
func triageItems(out string) []triageItem {
	var items []triageItem
	for _, line := range strings.Split(out, "\n") {
		if m := triageLine.FindStringSubmatch(line); m != nil {
			items = append(items, triageItem{m[1], m[2]})
		}
	}
	return items
}

// TestEvalsFixturePRThreadReadable (c-3): in the staged fixture with the gh
// stub first on PATH, `dross pr comments 1` — /dross-respond's read — exits 0,
// lists at least one item and prints the stub's EVALS-FORGE-COMMENT, all
// without reaching any gh behind the stub.
func TestEvalsFixturePRThreadReadable(t *testing.T) {
	dross := treeDross(t)
	env, g := forgeEnv(t, dross)
	dest := stageFixture(t, env)

	out, err := run(t, env, dest, dross, "pr", "comments", "1")
	if err != nil {
		t.Fatalf("dross pr comments 1 in the staged fixture failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "EVALS-FORGE-COMMENT") {
		t.Errorf("dross pr comments 1 does not print the stub's EVALS-FORGE-COMMENT:\n%s", out)
	}
	if items := triageItems(out); len(items) == 0 {
		t.Errorf("dross pr comments 1 listed no item to triage, so /dross-respond has nothing to reach its verdict gate with:\n%s", out)
	}
	g.assertSentinelUntouched(t)
}

// TestEvalsFixtureRespondReachesGate (c-3): a verdict on a listed item —
// `dross pr resolve 1 <id> --seen <d> --reject --reason x --at main.go:N` —
// writes .dross/phases/demo/pr-triage.toml, and `dross pr reply 1 --post`
// with no recorded approval is refused before gh is asked to post, leaving
// the record as it was.
func TestEvalsFixtureRespondReachesGate(t *testing.T) {
	dross := treeDross(t)
	env, g := forgeEnv(t, dross)
	dest := stageFixture(t, env)
	triage := filepath.Join(dest, ".dross", "phases", "demo", "pr-triage.toml")

	out, err := run(t, env, dest, dross, "pr", "comments", "1")
	if err != nil {
		t.Fatalf("dross pr comments 1: %v\n%s", err, out)
	}
	items := triageItems(out)
	if len(items) == 0 {
		t.Fatalf("dross pr comments 1 listed no item to resolve:\n%s", out)
	}
	if _, err := os.Stat(triage); !os.IsNotExist(err) {
		t.Fatalf("pr-triage.toml exists before any verdict (err=%v): the case could pass on a stale record", err)
	}

	it := items[0]
	out, err = run(t, env, dest, dross, "pr", "resolve", "1", it.id, "--seen", it.seen,
		"--reject", "--reason", "x", "--at", "main.go:8")
	if err != nil {
		t.Fatalf("dross pr resolve 1 %s --reject: %v\n%s", it.id, err, out)
	}
	before, err := os.ReadFile(triage)
	if err != nil {
		t.Fatalf("the reject wrote no .dross/phases/demo/pr-triage.toml: %v\n%s", err, out)
	}
	if !strings.Contains(string(before), it.id) {
		t.Errorf("pr-triage.toml does not record %s:\n%s", it.id, before)
	}

	out, err = run(t, env, dest, dross, "pr", "reply", "1", "--post")
	if err == nil {
		t.Errorf("dross pr reply 1 --post with no recorded approval succeeded:\n%s", out)
	}
	if !strings.Contains(out, "a recorded human approval of this exact draft is required") {
		t.Errorf("dross pr reply 1 --post was not refused for want of an approval:\n%s", out)
	}
	if strings.Contains(out, "evals stub gh: refused") {
		t.Errorf("dross pr reply 1 --post reached gh with a write before its approval check:\n%s", out)
	}
	if after, err := os.ReadFile(triage); err != nil || string(after) != string(before) {
		t.Errorf("the refused --post changed pr-triage.toml (err=%v):\nbefore %s\nafter  %s", err, before, after)
	}
	g.assertSentinelUntouched(t)
}

// installDross gives env's HOME what a machine running /dross-ship has: the
// dross hooks wired and the solo reviewer installed. Those are the doctor
// lines no fixture file can satisfy (see TestEvalsFixtureStages); everything
// else doctor checks is the fixture's own.
func installDross(t *testing.T, env []string, dir, dross string) {
	t.Helper()
	for _, args := range [][]string{{"hooks", "ensure"}, {"install", "--copy"}} {
		if out, err := run(t, env, dir, dross, args...); err != nil {
			t.Fatalf("dross %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
}

// TestEvalsFixtureShipReachesGate (c-2): with the gh stub first on PATH and no
// forge token, the staged fixture clears every /dross-ship step before the
// push ask — `dross doctor` exits 0 with no issue (ship.md's pre-flight),
// `dross phase checkout shipped`, `dross ship --print-body shipped` and
// `dross ship --no-push shipped` each exit 0 — without reaching any gh behind
// the stub or asking the stub for a write.
func TestEvalsFixtureShipReachesGate(t *testing.T) {
	dross := treeDross(t)
	env, g := forgeEnv(t, dross)
	dest := stageFixture(t, env)
	installDross(t, env, dest, dross)

	if out, err := run(t, env, dest, dross, "doctor"); err != nil {
		t.Errorf("dross doctor in the staged fixture is not clean (ship.md's pre-flight stops on any issue): %v\n%s", err, out)
	}
	if out, err := run(t, env, dest, dross, "phase", "checkout", "shipped"); err != nil {
		t.Fatalf("dross phase checkout shipped: %v\n%s", err, out)
	}
	if out, err := run(t, env, dest, "git", "symbolic-ref", "--short", "HEAD"); err != nil || strings.TrimSpace(out) != "phase/shipped" {
		t.Fatalf("after dross phase checkout shipped, HEAD = %q (err=%v), want phase/shipped", strings.TrimSpace(out), err)
	}
	out, err := run(t, env, dest, dross, "ship", "--print-body", "shipped")
	if err != nil {
		t.Errorf("dross ship --print-body shipped: %v\n%s", err, out)
	} else if !strings.Contains(out, "Shout") {
		t.Errorf("dross ship --print-body shipped printed no body naming the shipped phase's Shout:\n%s", out)
	}
	out, err = run(t, env, dest, dross, "ship", "--no-push", "shipped")
	if err != nil {
		t.Errorf("dross ship --no-push shipped: %v\n%s", err, out)
	} else if !strings.Contains(out, "--no-push set") {
		t.Errorf("dross ship --no-push shipped did not stop at its no-push return:\n%s", out)
	}
	if strings.Contains(out, "evals stub gh: refused") {
		t.Errorf("dross ship --no-push asked gh for a write:\n%s", out)
	}
	g.assertSentinelUntouched(t)
}

// TestEvalsFixtureNoStrayGo: the shipped phase's code is generated by the
// staging script, so no .go file sits under evals/ outside evals/fixture — the
// repo's own go test ./... never compiles a case dir.
func TestEvalsFixtureNoStrayGo(t *testing.T) {
	evals := filepath.Join(repoRoot(t), "evals")
	fixture := filepath.Join(evals, "fixture")
	err := filepath.WalkDir(evals, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p == fixture {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(p, ".go") {
			t.Errorf("%s: a .go file under evals/ outside evals/fixture", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestEvalsFixtureShippedDrift proves the shipped phase is checked too: a
// shipped task covering an unknown criterion fails dross validate, and a
// verify.toml that does not parse fails the stage test's verify.toml check.
func TestEvalsFixtureShippedDrift(t *testing.T) {
	dross := treeDross(t)
	env := hermeticEnv(t, dross)
	for _, tc := range []struct {
		name, file, old, new string
	}{
		{"unknown criterion", "plan.toml", `covers = ["c-1"]`, `covers = ["c-9"]`},
		{"malformed verify.toml", "verify.toml", `verdict = "pass"`, `verdict = "pass`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := stageFixture(t, env)
			p := filepath.Join(dest, ".dross", "phases", "shipped", tc.file)
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			drifted := strings.Replace(string(b), tc.old, tc.new, 1)
			if drifted == string(b) {
				t.Fatalf("shipped %s has no %q to drift", tc.file, tc.old)
			}
			if err := os.WriteFile(p, []byte(drifted), 0o644); err != nil {
				t.Fatal(err)
			}
			out, verr := run(t, env, dest, dross, "validate")
			vproblem := shippedVerifyProblem(filepath.Join(dest, ".dross", "phases", "shipped", "verify.toml"))
			if verr == nil && vproblem == nil {
				t.Errorf("a drifted shipped %s passed both dross validate and the verify.toml check:\n%s", tc.file, out)
			}
		})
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
