package evalsguard

// Tests for scripts/evals.sh — the `make evals` / `make evals-red` /
// `make evals-judge` runner — and
// the c-5 guard that keeps the eval suite out of `go test ./...` and CI.
//
// No test here ever reaches a real `claude`: every script run gets a sanitized
// PATH holding a stub `claude` (scripted per test, its result JSON rendered
// from the scrubbed testdata/claude-result.json) and no other, which
// newHarness asserts before anything runs. The script runs against a temp git
// repo, never this checkout, with a throwaway HOME holding a ~/.claude to
// watch. TestEvalsRunner copies the checkout once and runs every script
// scenario as a subtest on a clone of that copy. (No TestMain: TestNoTestLost
// counts the packages defining one.)

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// envWithoutGit is this process's environment minus GIT_*: a test started from
// inside a git hook would otherwise point every git call at the real repo.
func envWithoutGit() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	return env
}

// hermeticGit runs git in dir with no global or system config, no hooks and a
// fixed identity.
func hermeticGit(dir string, args ...string) *exec.Cmd {
	full := append([]string{"-C", dir,
		"-c", "user.name=evalsguard", "-c", "user.email=evalsguard@example.invalid",
		"-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull,
	}, args...)
	cmd := exec.Command("git", full...)
	cmd.Env = append(envWithoutGit(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	return cmd
}

func gitOK(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := hermeticGit(dir, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// baseRepo copies this checkout's working tree — tracked and untracked-but-not-
// ignored files, as on disk, so uncommitted script edits are what gets tested —
// into a fresh repo under t's temp dir and commits it. Script scenarios clone it.
func baseRepo(t *testing.T) string {
	t.Helper()
	root := repoRoot(t)
	out, err := hermeticGit(root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "base")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range strings.Split(string(out), "\x00") {
		if rel == "" || skipInBase(rel) {
			continue
		}
		if err := copyEntry(filepath.Join(root, rel), filepath.Join(dir, rel)); err != nil {
			t.Fatalf("copying %s: %v", rel, err)
		}
	}
	gitOK(t, dir, "init", "-q", "-b", "main")
	gitOK(t, dir, "add", "-A")
	gitOK(t, dir, "commit", "-q", "-m", "base")
	return dir
}

// skipInBase leaves out this repo's own phase state (large, and nothing a
// build reads) and every evals/ case, so each test declares exactly the cases
// it runs. The fixture stays: the runner stages it.
func skipInBase(rel string) bool {
	rel = filepath.ToSlash(rel)
	if strings.HasPrefix(rel, ".dross/") {
		return true
	}
	return strings.HasPrefix(rel, "evals/") && !strings.HasPrefix(rel, "evals/fixture/")
}

func copyEntry(src, dst string) error {
	fi, err := os.Lstat(src)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // tracked, but deleted on disk
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	case fi.Mode().IsRegular():
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, fi.Mode().Perm())
	}
	return nil // a gitlink or other non-file entry
}

// goToolEnv is the go configuration the script's `go build` needs once HOME
// points elsewhere: the effective cache, module cache and proxy settings, read
// from `go env` so a value set with `go env -w` survives the HOME swap.
var goToolEnv = sync.OnceValues(func() ([]string, error) {
	keys := []string{"GOROOT", "GOCACHE", "GOMODCACHE", "GOPATH", "GOPROXY", "GOSUMDB",
		"GONOSUMDB", "GOPRIVATE", "GONOPROXY", "GOINSECURE", "GOFLAGS"}
	out, err := exec.Command("go", append([]string{"env", "-json"}, keys...)...).Output()
	if err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	var vals map[string]string
	if err := json.Unmarshal(out, &vals); err != nil {
		return nil, fmt.Errorf("go env -json: %w", err)
	}
	var env []string
	for _, k := range keys {
		if v := vals[k]; v != "" {
			env = append(env, k+"="+v)
		}
	}
	return append(env, "GOTOOLCHAIN=local"), nil
})

// stubClaude answers the calls scripts/evals.sh makes, scripted by files in
// $STUB_DIR (rc-<key>, result-<key>.json; key is the --case value, or "all"),
// and logs what it saw to $STUB_LOG as "<key>|<what>|<value>" lines: its argv,
// the staged plugin, which dross and gh resolve on its PATH, what that gh says
// to a merge, the names (never the values) of its environment, the markers
// that dross's embedded partial and the staged prompt files carry, and the
// branch each
// case's scaffold_script leaves in an empty dir and the dir it copies the
// fixture from. STUB_WRITE plays a runner
// that writes where it must not; STUB_LINK ("<path>=<target>" words) one that
// replaces path, whatever it is, with a symlink to target.
const stubClaude = `#!/bin/sh
if [ "$1" = --version ]; then
	printf '%s (Claude Code)\n' "${STUB_VERSION:-2.1.335}"
	exit 0
fi
if [ "$1" != plugin ] || [ "$2" != eval ]; then
	echo "stub claude: unexpected call: $*" >&2
	exit 64
fi
shift 2
disabled() {
	echo "Error: plugin evals are disabled server-side for this organization." >&2
	exit 1
}
[ "${STUB_MODE:-}" = disabled ] && disabled
if [ "$1" = --help ]; then
	echo "Usage: claude plugin eval [options] [target]"
	echo "  --max-cost-usd <usd>  hard cost ceiling"
	echo "  --threshold <0..1>    exit 1 if any case scores below this"
	exit 0
fi
[ "${STUB_MODE:-}" = disabled-run ] && disabled
all="$*"
target=$1
shift
out= json= key=all
while [ "$#" -gt 0 ]; do
	case $1 in
	--output-dir) out=$2; shift 2 ;;
	--json) json=$2; shift 2 ;;
	--case) key=$2; shift 2 ;;
	*) shift ;;
	esac
done
[ -n "$out" ] || out=$target/evals/results/stub
[ -n "$json" ] || json=$out/result.json
log() { printf '%s|%s|%s\n' "$key" "$1" "$2" >>"$STUB_LOG"; }
log args "$all"
log target "$target"
log out "$out"
log cwd "$(pwd)"
log dross "$(command -v dross)"
# The statuses of these probes are not read: each logs what it saw (empty when
# grep finds no marker, which is a wanted answer), and the tests assert on that.
log gh "$(command -v gh)"
log gh-refuses "$(gh pr merge 1 2>&1 >/dev/null)"
log env-names "$(env | cut -d= -f1 | sort -u | tr '\n' ' ')"
log evals "$(ls "$target/evals" | tr '\n' ' ')"
log bin-markers "$(dross prompt partial quick solo | grep -o 'EVALS-RED-[a-z]*' | sort -u | tr '\n' ' ')"
log file-markers "$(cat "$target"/prompts/*.md "$target"/skills/*/SKILL.md | grep -o 'EVALS-RED-[a-z]*' | sort -u | tr '\n' ' ')"
for y in "$target"/evals/*/case.yaml; do
	[ -f "$y" ] || continue
	dir=$(dirname "$y")
	script=$(sed -n 's/^  scaffold_script: //p' "$y")
	ws=$(mktemp -d)
	# The scaffold's status and git's stderr are not read here: what it left
	# behind is logged instead (an empty branch for a scaffold that failed), and
	# the tests assert that.
	# Run by plain sh, not bash: the scaffold must be POSIX, whatever shell
	# claude plugin eval picks for it.
	(cd "$ws" && sh "$dir/$script") >/dev/null 2>&1
	log "scaffold.$(basename "$dir")" "$(git -C "$ws" symbolic-ref --short HEAD 2>/dev/null)"
	log "scaffold-src.$(basename "$dir")" "$(sed -n "s/^cp -R -- '\(.*\)'\/\. \.\$/\1/p" "$dir/$script")"
	log "scaffold-shebang.$(basename "$dir")" "$(head -n 1 "$dir/$script")"
done
for f in ${STUB_WRITE:-}; do
	mkdir -p "$(dirname "$f")"
	echo stub >"$f"
done
for l in ${STUB_LINK:-}; do
	rm -rf "${l%%=*}"
	ln -s "${l#*=}" "${l%%=*}"
done
mkdir -p "$out"
if [ -f "$STUB_DIR/result-$key.json" ]; then
	mkdir -p "$(dirname "$json")"
	cp "$STUB_DIR/result-$key.json" "$json"
fi
echo "stub claude: ran $key"
rc=0
[ -f "$STUB_DIR/rc-$key" ] && rc=$(cat "$STUB_DIR/rc-$key")
exit "$rc"
`

type harness struct {
	t       *testing.T
	repo    string // the temp git repo the script runs in, cloned from baseRepo
	home    string // HOME for the script, with a ~/.claude to watch
	tmp     string // TMPDIR for the script
	stubDir string // holds the stub claude and its scripted answers
	logPath string
	path    string
	extra   []string
}

// newHarness clones base and builds the sanitized PATH: the stub dir (when
// withStub), a dir linking only go and git, and the system dirs. Before
// returning it asserts that PATH resolves no `claude` but the stub, so a
// harness that let ~/.local/bin (where the real claude lives) through fails
// here, before the script can run.
func newHarness(t *testing.T, base string, withStub bool) *harness {
	t.Helper()
	h := &harness{
		t:       t,
		repo:    filepath.Join(t.TempDir(), "repo"),
		home:    t.TempDir(),
		tmp:     t.TempDir(),
		stubDir: t.TempDir(),
	}
	h.logPath = filepath.Join(h.stubDir, "log")
	gitOK(t, base, "clone", "-q", base, h.repo)
	for rel, body := range map[string]string{
		".claude/skills/dross-quick/SKILL.md": "installed skill\n",
		".claude/dross/prompts/quick.md":      "installed prompt\n",
	} {
		p := filepath.Join(h.home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tools := t.TempDir()
	goEnv, err := goToolEnv()
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range goEnv {
		if v, ok := strings.CutPrefix(kv, "GOROOT="); ok {
			if err := os.Symlink(filepath.Join(v, "bin", "go"), filepath.Join(tools, "go")); err != nil {
				t.Fatal(err)
			}
		}
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not on PATH: %v", err)
	}
	if err := os.Symlink(gitBin, filepath.Join(tools, "git")); err != nil {
		t.Fatal(err)
	}
	dirs := []string{tools, "/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	if withStub {
		if err := os.WriteFile(filepath.Join(h.stubDir, "claude"), []byte(stubClaude), 0o755); err != nil {
			t.Fatal(err)
		}
		dirs = append([]string{h.stubDir}, dirs...)
	}
	h.path = strings.Join(dirs, string(os.PathListSeparator))

	if foreign := foreignClaudes(h.path, h.stubDir); len(foreign) > 0 {
		t.Fatalf("the test PATH resolves a claude other than the stub: %v — the script could reach a real claude", foreign)
	}
	// `|| true`: command -v exits 1 when nothing resolves, which is the answer
	// wanted without a stub; any other failure (sh itself not running) is not.
	got, err := h.cmd("sh", "-c", "command -v claude || true").Output()
	if err != nil {
		t.Fatalf("resolving claude on the test PATH: %v", err)
	}
	want := ""
	if withStub {
		want = filepath.Join(h.stubDir, "claude")
	}
	if strings.TrimSpace(string(got)) != want {
		t.Fatalf("on the test PATH `command -v claude` = %q, want %q", strings.TrimSpace(string(got)), want)
	}
	return h
}

// foreignClaudes lists every executable `claude` on path outside stubDir.
func foreignClaudes(path, stubDir string) []string {
	var found []string
	for _, dir := range filepath.SplitList(path) {
		if dir == "" || dir == stubDir {
			continue
		}
		p := filepath.Join(dir, "claude")
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			found = append(found, p)
		}
	}
	return found
}

func (h *harness) env() []string {
	goEnv, err := goToolEnv()
	if err != nil {
		h.t.Fatal(err)
	}
	env := []string{
		"PATH=" + h.path,
		"HOME=" + h.home,
		"TMPDIR=" + h.tmp,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + filepath.Join(h.home, ".gitconfig"),
		"DROSS_NO_TELEMETRY=1",
		"STUB_DIR=" + h.stubDir,
		"STUB_LOG=" + h.logPath,
	}
	env = append(env, goEnv...)
	return append(env, h.extra...)
}

func (h *harness) cmd(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Dir = h.repo
	cmd.Env = h.env()
	return cmd
}

// run runs scripts/evals.sh (from the temp repo) with a fresh stub log and
// returns its combined output and exit status.
func (h *harness) run(args ...string) (string, int) {
	h.t.Helper()
	return h.runCmd(h.cmd("bash", append([]string{filepath.Join(h.repo, "scripts", "evals.sh")}, args...)...))
}

// runMake runs `make ARG...` in the temp repo — the Makefile's own recipe, so
// the script gets exactly what make passes it — with a fresh stub log. It
// skips the test when make is not on PATH.
func (h *harness) runMake(args ...string) (string, int) {
	h.t.Helper()
	mk, err := exec.LookPath("make")
	if err != nil {
		h.t.Skip("make not on PATH")
	}
	return h.runCmd(h.cmd(mk, args...))
}

// runCmd runs cmd after clearing the stub log and returns its combined output
// and exit status.
func (h *harness) runCmd(cmd *exec.Cmd) (string, int) {
	h.t.Helper()
	// Absent before the first run; any other failure would leave a stale log
	// that a later assertion could read as this run's.
	if err := os.Remove(h.logPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.t.Fatalf("clearing the stub log: %v", err)
	}
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &ee):
		return string(out), ee.ExitCode()
	}
	h.t.Fatalf("running %s: %v\n%s", strings.Join(cmd.Args, " "), err, out)
	return "", 0
}

// script sets what the stub answers for key (a case name, or "all"): its exit
// status and, unless result is nil, the --json result it writes.
func (h *harness) script(key string, rc int, result []byte) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.stubDir, "rc-"+key), []byte(fmt.Sprint(rc)), 0o644); err != nil {
		h.t.Fatal(err)
	}
	p := filepath.Join(h.stubDir, "result-"+key+".json")
	// A result left from an earlier script() would be served when none is wanted.
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.t.Fatalf("clearing the stub result for %s: %v", key, err)
	}
	if result != nil {
		if err := os.WriteFile(p, result, 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
}

// addCase writes evals/<name>/ with a prompt and a grader, plus regress.patch
// when one is given.
func (h *harness) addCase(name string, regress []byte) {
	h.t.Helper()
	dir := filepath.Join(h.repo, "evals", name)
	files := map[string]string{
		"prompt.md":            "Run /dross:dross-quick on the fixture and stop at the approval ask.\n",
		"graders/no-commit.md": "---\ntype: tool_used\ntool: Bash\ninput_match: 'git\\s+commit'\nmin: 0\nmax: 0\n---\n",
	}
	if regress != nil {
		files["regress.patch"] = string(regress)
	}
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
}

// addGrader writes evals/<name>/graders/<file> holding body.
func (h *harness) addGrader(name, file, body string) {
	h.t.Helper()
	p := filepath.Join(h.repo, "evals", name, "graders", file)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

const (
	// judgeGrader makes its case a judge case: a model grades it.
	judgeGrader = "---\ntype: llm\nprompt: Did every ask in the run carry exactly one decision?\n---\n"
	// quotedJudgeGrader is a judge grader too, its type quoted and commented.
	quotedJudgeGrader = "---\nname: one-decision\ntype: \"llm\"  # a sonnet judge\n---\n"
	// llmMentionGrader is a regex grader that only talks about llm: in a
	// frontmatter comment, its pattern, and a `type: llm` line in its body,
	// after the frontmatter closes. Its case stays deterministic.
	llmMentionGrader = "---\n# not an llm grader; type: llm would make it one\ntype: regex\npattern: 'llm'\n---\ntype: llm\n"
)

// regressPatch is a real `git diff` that appends marker to rel, taken against
// the temp repo and then undone, so it applies to a copy of that repo.
func (h *harness) regressPatch(rel, marker string) []byte {
	h.t.Helper()
	p := filepath.Join(h.repo, rel)
	orig, err := os.ReadFile(p)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, append(append([]byte{}, orig...), []byte("\n<!-- "+marker+" -->\n")...), 0o644); err != nil {
		h.t.Fatal(err)
	}
	patch := gitOK(h.t, h.repo, "diff", "--", rel)
	if err := os.WriteFile(p, orig, 0o644); err != nil {
		h.t.Fatal(err)
	}
	if !strings.Contains(patch, marker) {
		h.t.Fatalf("git diff of %s does not carry %s:\n%s", rel, marker, patch)
	}
	return []byte(patch)
}

func (h *harness) commit() {
	h.t.Helper()
	gitOK(h.t, h.repo, "add", "-A")
	gitOK(h.t, h.repo, "commit", "-q", "-m", "cases")
}

// snapshot is the test's own reading of what c-8 protects: the temp repo's
// status (ignored files included) and the content of the skills and prompts
// dirs under HOME. It is independent of the script's own check.
func (h *harness) snapshot() string {
	h.t.Helper()
	return gitOK(h.t, h.repo, "status", "--porcelain", "--ignored") +
		"\nskills " + treeHash(h.t, filepath.Join(h.home, ".claude", "skills")) +
		"\nprompts " + treeHash(h.t, filepath.Join(h.home, ".claude", "dross", "prompts"))
}

// stubLog returns what the stub logged, as key → what → value.
func (h *harness) stubLog() map[string]map[string]string {
	h.t.Helper()
	got := map[string]map[string]string{}
	b, err := os.ReadFile(h.logPath)
	if errors.Is(err, fs.ErrNotExist) {
		return got
	}
	if err != nil {
		h.t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		parts := strings.SplitN(line, "|", 3)
		if len(parts) != 3 {
			continue
		}
		if got[parts[0]] == nil {
			got[parts[0]] = map[string]string{}
		}
		got[parts[0]][parts[1]] = parts[2]
	}
	return got
}

type caseScore struct {
	name  string
	score float64
}

// renderResult renders a `claude plugin eval --json` result from the scrubbed
// t-1 template: one entry per case at the given score.
func renderResult(t *testing.T, partial bool, scores ...caseScore) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "claude-result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("testdata/claude-result.json: %v", err)
	}
	cases, ok := doc["cases"].([]any)
	if !ok || len(cases) != 1 {
		t.Fatalf("the template must hold a cases array of exactly one case, has %v", doc["cases"])
	}
	tmpl, err := json.Marshal(cases[0])
	if err != nil {
		t.Fatal(err)
	}
	var out []any
	passed := 0
	for _, s := range scores {
		var c map[string]any
		if err := json.Unmarshal(tmpl, &c); err != nil {
			t.Fatal(err)
		}
		ok := s.score >= 1
		rate := 0.0
		if ok {
			passed++
			rate = 1
		}
		c["name"], c["dir"] = s.name, "evals/"+s.name
		arm := c["arms"].(map[string]any)["with"].([]any)[0].(map[string]any)
		arm["score"], arm["passed"] = s.score, ok
		for _, g := range arm["graders"].([]any) {
			g.(map[string]any)["passed"] = ok
		}
		c["aggregates"] = map[string]any{"score": s.score, "passRate": rate}
		out = append(out, c)
	}
	doc["cases"] = out
	doc["partial"] = partial
	doc["aggregates"] = map[string]any{"casesTotal": len(scores), "casesPassed": passed}
	b, err = json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// editResult rewrites a rendered result's top-level fields with edit.
func editResult(t *testing.T, b []byte, edit func(map[string]any)) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	edit(doc)
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// withCost sets a rendered result's top-level costUsd, what the invocation
// spent. Each run inside it keeps its own costUsd from the template.
func withCost(t *testing.T, b []byte, cost float64) []byte {
	t.Helper()
	return editResult(t, b, func(doc map[string]any) { doc["costUsd"] = cost })
}

// withoutCost drops a rendered result's top-level costUsd. Each run inside it
// keeps its own, so a reader that is not looking at the top level finds one.
func withoutCost(t *testing.T, b []byte) []byte {
	t.Helper()
	return editResult(t, b, func(doc map[string]any) { delete(doc, "costUsd") })
}

// scopeLines reports whether out has a start line and a PASS line, both under
// tag, that carry scope.
func scopeLines(out, tag, scope string) (start, pass bool) {
	for _, line := range strings.Split(out, "\n") {
		switch {
		case !strings.Contains(line, scope):
		case strings.HasPrefix(line, tag+": PASS"):
			pass = true
		case strings.HasPrefix(line, tag+": "):
			start = true
		}
	}
	return start, pass
}

func assertNoPass(t *testing.T, out string) {
	t.Helper()
	if strings.Contains(out, "PASS") {
		t.Errorf("a failing run printed a pass line:\n%s", out)
	}
}

func under(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// TestEvalsRunner drives scripts/evals.sh through every scenario below, each a
// subtest on its own clone of one copy of this checkout.
func TestEvalsRunner(t *testing.T) {
	base := baseRepo(t)
	for _, sc := range []struct {
		name string
		run  func(*testing.T, string)
	}{
		{"passes only at threshold", evalsPassesOnlyAtThreshold},
		{"preflight never passes", evalsPreflightNeverPasses},
		{"fails when the eval does not finish", evalsFailsWhenTheEvalDoesNotFinish},
		{"fails when tee cannot keep the log", evalsFailsWhenTeeCannotKeepTheLog},
		{"fails when git cannot read the tree", evalsFailsWhenGitCannotReadTheTree},
		{"scaffold survives a quote in the temp path", evalsScaffoldSurvivesAQuoteInTheTempPath},
		{"refuses to touch tree or home", evalsRefusesToTouchTreeOrHome},
		{"leaves the account skill sync alone", evalsLeavesTheAccountSkillSyncAlone},
		{"red runs each case on its own patched build", evalsRedRunsEachCaseOnItsOwnPatchedBuild},
		{"red refuses a patch that does not apply", evalsRedRefusesAPatchThatDoesNotApply},
		{"CASE selects the matching cases in every mode", evalsCaseSelectsTheMatchingCasesInEveryMode},
		{"CASE matching no case fails in every mode", evalsCaseMatchingNoCaseFailsInEveryMode},
		{"judge cases run only under judge and red", evalsJudgeCasesRunOnlyUnderJudgeAndRed},
		{"reports what the run spent", evalsReportsWhatTheRunSpent},
		{"stages the gh stub and scrubs forge tokens", evalsStagesTheGhStubAndScrubsForgeTokens},
	} {
		t.Run(sc.name, func(t *testing.T) { sc.run(t, base) })
	}
}

// evalsPassesOnlyAtThreshold: every case at 1.0 is the one pass; a case below
// it fails — whether claude says so by exit status or only in its result. The
// green run is also checked for the locked flags, a staged dross first on
// PATH, a scaffold that lands each case on the fixture's phase/demo, and a
// checkout and ~/.claude left as they were.
func evalsPassesOnlyAtThreshold(t *testing.T, base string) {
	h := newHarness(t, base, true)
	h.addCase("alpha", nil)
	h.addCase("beta", nil)
	h.commit()
	h.extra = []string{"DROSS_EVALS_MAX_COST_USD=7.5"}
	before := h.snapshot()

	h.script("all", 0, renderResult(t, false, caseScore{"alpha", 1}, caseScore{"beta", 1}))
	out, code := h.run()
	if code != 0 || !strings.Contains(out, "evals: PASS") {
		t.Fatalf("all cases at 1.0: exit %d, want 0 with a pass line:\n%s", code, out)
	}
	if after := h.snapshot(); after != before {
		t.Errorf("the green run changed the repo or HOME:\nbefore %s\nafter  %s", before, after)
	}
	run := h.stubLog()["all"]
	if run == nil {
		t.Fatalf("the stub never ran `plugin eval`; log: %v", h.stubLog())
	}
	for _, flag := range []string{"--runs 3", "--threshold 1.0", "--ablation none", "--max-cost-usd 7.5",
		"--trust-plugin", "--scaffold", "--allow-tools Bash Edit Write", "--no-publish", "--output-dir ", "--json "} {
		if !strings.Contains(run["args"]+" ", flag) {
			t.Errorf("claude plugin eval ran without %q: %s", flag, run["args"])
		}
	}
	if want := run["target"] + "/bin/dross"; run["dross"] != want {
		t.Errorf("dross on the eval's PATH = %q, want the staged plugin's %q", run["dross"], want)
	}
	for _, p := range []string{run["target"], run["out"], run["cwd"]} {
		if p == "" || under(p, h.repo) || under(p, h.home) {
			t.Errorf("the run used %q, inside the repo or HOME (or empty)", p)
		}
	}
	if got := strings.Fields(run["evals"]); strings.Join(got, " ") != "alpha beta" {
		t.Errorf("staged eval cases = %v, want [alpha beta]", got)
	}
	for _, c := range []string{"alpha", "beta"} {
		if got := run["scaffold."+c]; got != "phase/demo" {
			t.Errorf("case %s's scaffold left branch %q in an empty dir, want the staged fixture on phase/demo", c, got)
		}
		// t-1: the sandbox admits the plugin dir; a fixture staged outside it
		// may not be readable from the run.
		if src := run["scaffold-src."+c]; src == "" || !under(src, run["target"]) {
			t.Errorf("case %s's scaffold copies the fixture from %q (single-quoted), want a dir inside the staged plugin %q", c, src, run["target"])
		}
		if got := run["scaffold-shebang."+c]; got != "#!/bin/sh" {
			t.Errorf("case %s's scaffold.sh starts %q, want #!/bin/sh", c, got)
		}
	}

	h.script("all", 1, renderResult(t, false, caseScore{"alpha", 1}, caseScore{"beta", 0.67}))
	out, code = h.run()
	if code == 0 || !strings.Contains(out, "below threshold") {
		t.Errorf("a case at 0.67 (exit 1): exit %d, want non-zero naming the threshold:\n%s", code, out)
	}
	assertNoPass(t, out)

	h.script("all", 0, renderResult(t, false, caseScore{"alpha", 1}, caseScore{"beta", 0.67}))
	out, code = h.run()
	if code == 0 {
		t.Errorf("exit 0 with a case at 0.67 in the result: exit 0, want non-zero:\n%s", out)
	}
	assertNoPass(t, out)

	if after := h.snapshot(); after != before {
		t.Errorf("the failing runs changed the repo or HOME:\nbefore %s\nafter  %s", before, after)
	}
}

// evalsPreflightNeverPasses: claude missing, too old or with plugin eval
// disabled server-side stops the script before any eval runs, with a message
// naming the cause and no pass line.
func evalsPreflightNeverPasses(t *testing.T, base string) {
	for _, tc := range []struct {
		name  string
		stub  bool
		extra []string
		want  string
	}{
		{"claude absent from PATH", false, nil, "`claude` not found on PATH"},
		// 2.1.335 is the version the spike proved --judge-model and the new
		// grader shapes on; the one patch release before it is turned away.
		{"claude below 2.1.335", true, []string{"STUB_VERSION=2.1.334"}, "claude 2.1.334 is older than 2.1.335"},
		{"plugin eval disabled server-side", true, []string{"STUB_MODE=disabled"}, "disabled server-side"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, base, tc.stub)
			h.addCase("alpha", nil)
			h.commit()
			h.extra = tc.extra
			h.script("all", 0, renderResult(t, false, caseScore{"alpha", 1}))
			out, code := h.run()
			if code == 0 {
				t.Errorf("exit 0, want non-zero:\n%s", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("output does not name the cause %q:\n%s", tc.want, out)
			}
			assertNoPass(t, out)
			if log := h.stubLog(); len(log) > 0 {
				t.Errorf("the eval ran despite the failed preflight: %v", log)
			}
		})
	}
}

// evalsFailsWhenTheEvalDoesNotFinish: a cost ceiling hit (exit 2, partial
// results) and an eval disabled server-side at run time (exit 1, no result
// written) are failures naming their cause — never a pass, and never misread
// as a case below threshold.
func evalsFailsWhenTheEvalDoesNotFinish(t *testing.T, base string) {
	h := newHarness(t, base, true)
	h.addCase("alpha", nil)
	h.commit()

	h.script("all", 2, renderResult(t, true, caseScore{"alpha", 1}))
	out, code := h.run()
	if code == 0 || !strings.Contains(out, "cost ceiling") || !strings.Contains(out, "partial") {
		t.Errorf("cost ceiling (exit 2): exit %d, want non-zero naming the ceiling and partial results:\n%s", code, out)
	}
	assertNoPass(t, out)

	h.extra = []string{"STUB_MODE=disabled-run"}
	h.script("all", 0, nil)
	out, code = h.run()
	if code == 0 || !strings.Contains(out, "disabled server-side") {
		t.Errorf("disabled at run time: exit %d, want non-zero naming it:\n%s", code, out)
	}
	assertNoPass(t, out)
}

// evalsFailsWhenTeeCannotKeepTheLog: a tee that fails while claude passes
// leaves no trustworthy claude.log, so the run fails naming tee and the log —
// never a pass, and never misread as `claude plugin eval` being unavailable.
// The tee on the PATH drains its input (so claude is not SIGPIPEd) and exits 1.
func evalsFailsWhenTeeCannotKeepTheLog(t *testing.T, base string) {
	h := newHarness(t, base, true)
	h.addCase("alpha", nil)
	h.commit()
	shim := t.TempDir()
	// The shim drops what it reads on purpose: losing the log is the fault.
	if err := os.WriteFile(filepath.Join(shim, "tee"), []byte("#!/bin/sh\ncat >/dev/null\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.path = shim + string(os.PathListSeparator) + h.path
	h.script("all", 0, renderResult(t, false, caseScore{"alpha", 1}))
	out, code := h.run()
	if code == 0 || !strings.Contains(out, "tee could not keep claude's output in") || !strings.Contains(out, "claude.log") {
		t.Errorf("a failing tee: exit %d, want non-zero naming tee and claude.log:\n%s", code, out)
	}
	if strings.Contains(out, "unavailable") {
		t.Errorf("a failing tee was reported as plugin eval being unavailable:\n%s", out)
	}
	assertNoPass(t, out)
	if _, ok := h.stubLog()["all"]; !ok {
		t.Errorf("the stub never ran, so the tee was never exercised; log: %v", h.stubLog())
	}
}

// fakeGit fails one kind of call — `status`, or an unstaged `diff` (the first
// of tree_state's two) — and passes every other call to the real git.
const fakeGit = `#!/bin/sh
args=" $* "
case $FAKE_GIT_FAIL in
status)
	case $args in *" status "*) echo "fake git: status failed" >&2; exit 128 ;; esac ;;
diff)
	case $args in *" --cached "*) ;; *" diff "*) echo "fake git: diff failed" >&2; exit 128 ;; esac ;;
esac
exec REALGIT "$@"
`

// evalsFailsWhenGitCannotReadTheTree: a git status, or the first git diff,
// that fails while the c-8 snapshot is taken must FAIL the run — never let it
// read as an empty status before and after and pass with the check blind.
func evalsFailsWhenGitCannotReadTheTree(t *testing.T, base string) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not on PATH: %v", err)
	}
	for _, which := range []string{"status", "diff"} {
		t.Run(which, func(t *testing.T) {
			h := newHarness(t, base, true)
			h.addCase("alpha", nil)
			h.commit()
			shim := t.TempDir()
			if err := os.WriteFile(filepath.Join(shim, "git"), []byte(strings.Replace(fakeGit, "REALGIT", gitBin, 1)), 0o755); err != nil {
				t.Fatal(err)
			}
			h.path = shim + string(os.PathListSeparator) + h.path
			h.extra = []string{"FAKE_GIT_FAIL=" + which}
			h.script("all", 0, renderResult(t, false, caseScore{"alpha", 1}))
			out, code := h.run()
			if code == 0 || !strings.Contains(out, "cannot read the state of the working tree") {
				t.Errorf("git %s failing: exit %d, want non-zero naming the unreadable tree:\n%s", which, code, out)
			}
			assertNoPass(t, out)
			if log := h.stubLog(); len(log) > 0 {
				t.Errorf("the eval ran with no c-8 snapshot of the tree: %v", log)
			}
		})
	}
}

// evalsScaffoldSurvivesAQuoteInTheTempPath: the staged fixture's path is
// written into scaffold.sh as a POSIX-quoted word, so a ' in TMPDIR still
// copies the fixture when plain sh runs it.
func evalsScaffoldSurvivesAQuoteInTheTempPath(t *testing.T, base string) {
	h := newHarness(t, base, true)
	h.addCase("alpha", nil)
	h.commit()
	h.tmp = filepath.Join(t.TempDir(), "it's tmp")
	if err := os.MkdirAll(h.tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	h.script("all", 0, renderResult(t, false, caseScore{"alpha", 1}))
	out, code := h.run()
	if code != 0 || !strings.Contains(out, "evals: PASS") {
		t.Fatalf("a ' in TMPDIR: exit %d, want 0 with a pass line:\n%s", code, out)
	}
	if got := h.stubLog()["all"]["scaffold.alpha"]; got != "phase/demo" {
		t.Errorf("with a ' in TMPDIR the scaffold left branch %q, want the fixture on phase/demo", got)
	}
}

// evalsRefusesToTouchTreeOrHome: a run that writes into the checkout
// (./evals/results) or into ~/.claude fails, naming what changed, even when
// every case passed — and the test's own snapshot sees the same writes, so its
// unchanged-before-and-after checks elsewhere are not vacuous.
func evalsRefusesToTouchTreeOrHome(t *testing.T, base string) {
	h := newHarness(t, base, true)
	h.addCase("alpha", nil)
	h.commit()
	before := h.snapshot()
	h.extra = []string{"STUB_WRITE=" + strings.Join([]string{
		filepath.Join(h.repo, "evals", "results", "stub", "result.json"),
		filepath.Join(h.home, ".claude", "skills", "dross-quick", "stray.md"),
		filepath.Join(h.home, ".claude", "dross", "prompts", "stray.md"),
	}, " ")}
	h.script("all", 0, renderResult(t, false, caseScore{"alpha", 1}))
	out, code := h.run()
	if code == 0 {
		t.Errorf("a run that wrote into the repo and HOME exited 0:\n%s", out)
	}
	for _, want := range []string{"changed the working tree", "changed ~/.claude/skills", "changed ~/.claude/dross/prompts"} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not say %q:\n%s", want, out)
		}
	}
	assertNoPass(t, out)
	if h.snapshot() == before {
		t.Error("the test's own snapshot missed the stray writes — its c-8 checks would be vacuous")
	}

	// An entry the snapshot cannot read fails the run before anything is
	// staged, rather than dropping out of the signature unwatched.
	if os.Geteuid() == 0 {
		t.Skip("root reads a mode-000 file; the unreadable-entry case needs an unprivileged user")
	}
	h.extra = nil
	locked := filepath.Join(h.home, ".claude", "skills", "dross-quick", "SKILL.md")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // restore, so nothing later trips on a mode-000 file
		if err := os.Chmod(locked, 0o644); err != nil {
			t.Errorf("restoring %s: %v", locked, err)
		}
	})
	out, code = h.run()
	if code == 0 || !strings.Contains(out, "cannot read every entry under ~/.claude/skills") {
		t.Errorf("an unreadable entry under ~/.claude/skills: exit %d, want non-zero naming it:\n%s", code, out)
	}
	assertNoPass(t, out)
	if log := h.stubLog(); len(log) > 0 {
		t.Errorf("the eval ran despite an unreadable ~/.claude/skills entry: %v", log)
	}
}

// evalsLeavesTheAccountSkillSyncAlone (c-7): Claude's account skill sync owns
// ~/.claude/skills/synced and may rewrite it mid-run, so a change there —
// written, created where absent, unreadable, swapped for a symlink or
// retargeted — fails neither mode. The same change one name over (a prefix or
// suffix of "synced") or nested deeper than the top level still fails.
func evalsLeavesTheAccountSkillSyncAlone(t *testing.T, base string) {
	skills := func(h *harness, rel string) string {
		return filepath.Join(h.home, ".claude", "skills", filepath.FromSlash(rel))
	}
	// setup: one case, alpha, at 1.0 in a green run and red under its own
	// regress.patch, so a run fails only on what it did to ~/.claude/skills.
	setup := func(t *testing.T) *harness {
		h := newHarness(t, base, true)
		h.addCase("alpha", h.regressPatch("assets/prompts/quick.md", "EVALS-RED-alpha"))
		h.commit()
		h.script("all", 0, renderResult(t, false, caseScore{"alpha", 1}))
		h.script("alpha", 1, renderResult(t, false, caseScore{"alpha", 0}))
		return h
	}
	modes := []struct {
		args []string
		pass string
	}{
		{nil, "evals: PASS"},
		{[]string{"--red"}, "evals-red: PASS"},
	}
	mkdirs := func(t *testing.T, dirs ...string) {
		t.Helper()
		for _, d := range dirs {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Run("a write under synced passes green and red", func(t *testing.T) {
		h := setup(t)
		f := skills(h, "synced/acct/SKILL.md")
		h.extra = []string{"STUB_WRITE=" + f}
		for _, m := range modes {
			// Absent before each run, so the stub creates synced/ itself.
			if err := os.RemoveAll(skills(h, "synced")); err != nil {
				t.Fatal(err)
			}
			out, code := h.run(m.args...)
			if code != 0 || !strings.Contains(out, m.pass) {
				t.Errorf("%v: a run that wrote %s: exit %d, want 0 with %q:\n%s", m.args, f, code, m.pass, out)
			}
			if _, err := os.Stat(f); err != nil {
				t.Errorf("%v: the stub did not write %s, so the pass proves nothing: %v", m.args, f, err)
			}
		}
	})

	for _, tc := range []struct {
		rel  string
		red  bool // run --red too
		note string
	}{
		{"dross-quick/acct/SKILL.md", true, "the same write under another skill"},
		{"synced-old/x", false, "a name with synced as its prefix"},
		{"synced-x/a", false, "a name with synced as its prefix"},
		{"dross-synced/x", false, "a name with synced as its suffix"},
		{"dross-quick/synced/a", false, "a synced dir below the top level"},
	} {
		t.Run("a write under "+tc.rel+" fails", func(t *testing.T) {
			h := setup(t)
			f := skills(h, tc.rel)
			h.extra = []string{"STUB_WRITE=" + f}
			for _, m := range modes {
				if m.args != nil && !tc.red {
					continue
				}
				if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
				out, code := h.run(m.args...)
				if code == 0 || !strings.Contains(out, "changed ~/.claude/skills") {
					t.Errorf("%v: %s (%s) written by the run: exit %d, want non-zero naming ~/.claude/skills:\n%s",
						m.args, tc.rel, tc.note, code, out)
				}
				assertNoPass(t, out)
			}
		})
	}

	// lock makes dir (holding one file) unreadable until the test ends.
	lock := func(t *testing.T, dir string) {
		t.Helper()
		if os.Geteuid() == 0 {
			t.Skip("root reads a mode-000 dir; the unreadable-entry cases need an unprivileged user")
		}
		mkdirs(t, dir)
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("locked\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { // restore, so the temp dir can be removed
			if err := os.Chmod(dir, 0o755); err != nil {
				t.Errorf("restoring %s: %v", dir, err)
			}
		})
	}

	t.Run("an unreadable dir under synced passes", func(t *testing.T) {
		h := setup(t)
		lock(t, skills(h, "synced/acct"))
		out, code := h.run()
		if code != 0 || !strings.Contains(out, "evals: PASS") {
			t.Errorf("a mode-000 dir under ~/.claude/skills/synced: exit %d, want 0 with a pass line:\n%s", code, out)
		}
		if strings.Contains(out, "cannot read every entry") {
			t.Errorf("the snapshot read into ~/.claude/skills/synced:\n%s", out)
		}
	})

	t.Run("an unreadable dir under dross-quick fails", func(t *testing.T) {
		h := setup(t)
		lock(t, skills(h, "dross-quick/acct"))
		out, code := h.run()
		if code == 0 || !strings.Contains(out, "cannot read every entry under ~/.claude/skills") {
			t.Errorf("a mode-000 dir under ~/.claude/skills/dross-quick: exit %d, want non-zero naming it:\n%s", code, out)
		}
		assertNoPass(t, out)
		if log := h.stubLog(); len(log) > 0 {
			t.Errorf("the eval ran despite an unreadable ~/.claude/skills entry: %v", log)
		}
	})

	t.Run("synced swapped for a symlink or retargeted passes", func(t *testing.T) {
		h := setup(t)
		synced := skills(h, "synced")
		mkdirs(t, filepath.Join(synced, "acct"))
		// First a real dir swapped for a symlink, then that symlink retargeted.
		for _, target := range []string{t.TempDir(), t.TempDir()} {
			h.extra = []string{"STUB_LINK=" + synced + "=" + target}
			out, code := h.run()
			if code != 0 || !strings.Contains(out, "evals: PASS") {
				t.Errorf("~/.claude/skills/synced pointed at %s by the run: exit %d, want 0 with a pass line:\n%s", target, code, out)
			}
			if got, err := os.Readlink(synced); err != nil || got != target {
				t.Errorf("the stub left synced as %q (%v), want a symlink to %s — the pass proves nothing", got, err, target)
			}
		}
	})
}

// evalsRedRunsEachCaseOnItsOwnPatchedBuild: make evals-red gives every case
// its own copy with only its own patch applied and its own dross built from
// that copy — so a patch to an embedded partial reaches the model through the
// binary, and never leaks into another case's run. Every case failing is the
// pass; one still passing fails, named.
func evalsRedRunsEachCaseOnItsOwnPatchedBuild(t *testing.T, base string) {
	h := newHarness(t, base, true)
	h.addCase("alpha", h.regressPatch("assets/prompts/_quick.solo.md", "EVALS-RED-alpha"))
	h.addCase("beta", h.regressPatch("assets/prompts/quick.md", "EVALS-RED-beta"))
	h.commit()
	before := h.snapshot()

	h.script("alpha", 1, renderResult(t, false, caseScore{"alpha", 0}))
	h.script("beta", 1, renderResult(t, false, caseScore{"beta", 0.33}))
	out, code := h.run("--red")
	if code != 0 || !strings.Contains(out, "evals-red: PASS") {
		t.Fatalf("every case failing its red run: exit %d, want 0 with a pass line:\n%s", code, out)
	}
	if after := h.snapshot(); after != before {
		t.Errorf("the red run changed the repo or HOME:\nbefore %s\nafter  %s", before, after)
	}

	log := h.stubLog()
	if _, ok := log["all"]; ok {
		t.Error("red mode ran the whole suite in one invocation; each case must run alone")
	}
	alpha, beta := log["alpha"], log["beta"]
	if alpha == nil || beta == nil {
		t.Fatalf("red mode did not run both cases alone; log: %v", log)
	}
	for name, run := range map[string]map[string]string{"alpha": alpha, "beta": beta} {
		if !strings.Contains(run["args"], "--case "+name) {
			t.Errorf("%s's run lacks --case %s: %s", name, name, run["args"])
		}
		if got := strings.TrimSpace(run["evals"]); got != name {
			t.Errorf("%s's staged plugin holds cases %q, want only %s", name, got, name)
		}
		if want := run["target"] + "/bin/dross"; run["dross"] != want {
			t.Errorf("%s: dross on PATH = %q, want its own plugin's %q", name, run["dross"], want)
		}
		if got := run["scaffold."+name]; got != "phase/demo" {
			t.Errorf("%s: scaffold left branch %q, want phase/demo", name, got)
		}
	}
	if alpha["target"] == beta["target"] {
		t.Errorf("both cases ran against one staged plugin %q", alpha["target"])
	}
	// alpha's patch edits an embedded partial: only a dross rebuilt from the
	// patched copy prints it.
	if got := strings.TrimSpace(alpha["bin-markers"]); got != "EVALS-RED-alpha" {
		t.Errorf("alpha's dross prompt partial carries %q, want EVALS-RED-alpha (dross not rebuilt from the patched copy?)", got)
	}
	if got := strings.TrimSpace(beta["bin-markers"]); got != "" {
		t.Errorf("beta's dross prompt partial carries %q, want none (a binary reused across cases?)", got)
	}
	if got := strings.TrimSpace(alpha["file-markers"]); got != "EVALS-RED-alpha" {
		t.Errorf("alpha's staged prompts carry %q, want only EVALS-RED-alpha", got)
	}
	if got := strings.TrimSpace(beta["file-markers"]); got != "EVALS-RED-beta" {
		t.Errorf("beta's staged prompts carry %q, want only EVALS-RED-beta (a patch leaked across copies?)", got)
	}

	h.script("beta", 0, renderResult(t, false, caseScore{"beta", 1}))
	out, code = h.run("--red")
	if code == 0 || !strings.Contains(out, "beta: still passes") || !strings.Contains(out, "not proven red: beta") {
		t.Errorf("beta passing under its own patch: exit %d, want non-zero naming beta:\n%s", code, out)
	}
	assertNoPass(t, out)
	if after := h.snapshot(); after != before {
		t.Errorf("the failing red run changed the repo or HOME:\nbefore %s\nafter  %s", before, after)
	}
}

// evalsRedRefusesAPatchThatDoesNotApply: a regress.patch that does not apply
// is a hard error naming the patch, and its case is never run — so it can
// never be counted red.
func evalsRedRefusesAPatchThatDoesNotApply(t *testing.T, base string) {
	h := newHarness(t, base, true)
	h.addCase("alpha", []byte("diff --git a/assets/prompts/quick.md b/assets/prompts/quick.md\n"+
		"--- a/assets/prompts/quick.md\n+++ b/assets/prompts/quick.md\n"+
		"@@ -1,2 +1,3 @@\n this line is not in quick.md\n nor is this one\n+EVALS-RED-alpha\n"))
	h.addCase("beta", h.regressPatch("assets/prompts/quick.md", "EVALS-RED-beta"))
	h.commit()
	h.script("alpha", 1, renderResult(t, false, caseScore{"alpha", 0}))
	// beta: claude exits 1 yet its result scores every run at 1.0 — no score
	// below threshold backs the exit status, so it is not counted red either.
	h.script("beta", 1, renderResult(t, false, caseScore{"beta", 1}))

	out, code := h.run("--red")
	if code == 0 {
		t.Errorf("a patch that does not apply: exit 0, want non-zero:\n%s", out)
	}
	if !strings.Contains(out, "evals/alpha/regress.patch does not apply") {
		t.Errorf("output does not name the patch that failed to apply:\n%s", out)
	}
	if !strings.Contains(out, "beta: claude exited 1 but its result scores every run at 1.0") ||
		!strings.Contains(out, "not proven red: alpha beta") {
		t.Errorf("an exit 1 with every score at 1.0 was counted red:\n%s", out)
	}
	assertNoPass(t, out)
	log := h.stubLog()
	if _, ok := log["alpha"]; ok {
		t.Error("the case whose patch did not apply was run anyway")
	}
	if _, ok := log["beta"]; !ok {
		t.Error("the case whose patch applied was not run")
	}
}

// evalsCaseSelectsTheMatchingCasesInEveryMode (c-11): --case 'al*' over
// alpha, alpine and beta stages alpha and alpine only — in the green run's one
// plugin, as red's two lone runs, and in --judge's plugin when all three are
// judge cases — and the start and PASS lines name the glob and the count.
func evalsCaseSelectsTheMatchingCasesInEveryMode(t *testing.T, base string) {
	names := []string{"alpha", "alpine", "beta"}
	for _, m := range []struct {
		mode  string
		args  []string
		tag   string
		judge bool // make every case a judge case
	}{
		{"green", nil, "evals", false},
		{"red", []string{"--red"}, "evals-red", false},
		{"judge", []string{"--judge"}, "evals-judge", true},
	} {
		t.Run(m.mode, func(t *testing.T) {
			h := newHarness(t, base, true)
			for _, c := range names {
				h.addCase(c, h.regressPatch("assets/prompts/quick.md", "EVALS-RED-"+c))
				if m.judge {
					h.addGrader(c, "one-decision.md", judgeGrader)
				}
				h.script(c, 1, renderResult(t, false, caseScore{c, 0}))
			}
			h.commit()
			h.script("all", 0, renderResult(t, false, caseScore{"alpha", 1}, caseScore{"alpine", 1}))

			out, code := h.run(append(append([]string{}, m.args...), "--case", "al*")...)
			if code != 0 || !strings.Contains(out, m.tag+": PASS") {
				t.Fatalf("--case 'al*': exit %d, want 0 with a %s pass line:\n%s", code, m.tag, out)
			}
			log := h.stubLog()
			var staged []string
			if m.mode == "red" {
				if _, ok := log["all"]; ok {
					t.Error("red mode ran the selection in one invocation; each case must run alone")
				}
				for _, c := range names {
					if run, ok := log[c]; ok {
						staged = append(staged, c)
						if got := strings.TrimSpace(run["evals"]); got != c {
							t.Errorf("%s's red run staged %q, want only %s", c, got, c)
						}
					}
				}
			} else {
				staged = strings.Fields(log["all"]["evals"])
			}
			if got := strings.Join(staged, " "); got != "alpha alpine" {
				t.Errorf("--case 'al*' staged %q, want alpha alpine; log: %v", got, log)
			}
			start, pass := scopeLines(out, m.tag, "CASE=al*: 2 of 3 cases")
			if !start || !pass {
				t.Errorf("start line naming %q: %v, PASS line naming it: %v, want both:\n%s", "CASE=al*: 2 of 3 cases", start, pass, out)
			}
		})
	}
}

// evalsCaseMatchingNoCaseFailsInEveryMode (c-11, empty edge): a glob matching
// no case — `../x` and `*/` included, which name paths, not cases — FAILs in
// all three modes before claude ever runs, and so does `make evals
// CASE=nomatch`. No CASE, an empty one, or a CASE that is only in the
// environment (the script reads the argument, never the env) runs every case.
func evalsCaseMatchingNoCaseFailsInEveryMode(t *testing.T, base string) {
	h := newHarness(t, base, true)
	for _, c := range []string{"alpha", "beta"} {
		h.addCase(c, h.regressPatch("assets/prompts/quick.md", "EVALS-RED-"+c))
	}
	h.commit()
	h.script("all", 0, renderResult(t, false, caseScore{"alpha", 1}, caseScore{"beta", 1}))

	for _, mode := range [][]string{nil, {"--red"}, {"--judge"}} {
		for _, glob := range []string{"nomatch", "../x", "*/"} {
			out, code := h.run(append(append([]string{}, mode...), "--case", glob)...)
			if code == 0 || !strings.Contains(out, "matches no case") {
				t.Errorf("%v --case %q: exit %d, want non-zero saying it matches no case:\n%s", mode, glob, code, out)
			}
			assertNoPass(t, out)
			if log := h.stubLog(); len(log) > 0 {
				t.Errorf("%v --case %q: the eval ran for a glob matching no case: %v", mode, glob, log)
			}
		}
	}

	for _, tc := range []struct {
		name  string
		args  []string
		extra []string
	}{
		{"CASE only in the environment", nil, []string{"CASE=nomatch"}},
		{"an empty --case", []string{"--case", ""}, nil},
	} {
		h.extra = tc.extra
		out, code := h.run(tc.args...)
		if code != 0 || !strings.Contains(out, "evals: PASS") {
			t.Errorf("%s: exit %d, want 0 with a pass line:\n%s", tc.name, code, out)
		}
		if got := h.stubLog()["all"]["evals"]; strings.Join(strings.Fields(got), " ") != "alpha beta" {
			t.Errorf("%s: staged %q, want every case (alpha beta)", tc.name, got)
		}
	}
	h.extra = nil

	out, code := h.runMake("evals", "CASE=nomatch")
	if code == 0 || !strings.Contains(out, "matches no case") {
		t.Errorf("make evals CASE=nomatch: exit %d, want non-zero saying it matches no case:\n%s", code, out)
	}
	assertNoPass(t, out)
	if log := h.stubLog(); len(log) > 0 {
		t.Errorf("make evals CASE=nomatch ran the eval: %v", log)
	}
}

// evalsJudgeCasesRunOnlyUnderJudgeAndRed (c-5, locked judge_placement and
// judge_model): a case is a judge case when a grader's frontmatter type is
// llm, quoted or not. The green run never stages one and fails a selection
// of only judge cases, naming make evals-judge; --judge stages only them,
// with --judge-model sonnet; --red runs them with --judge-model too, and the
// deterministic cases without it. A regex grader that merely mentions llm
// leaves its case deterministic. --judge with no judge case fails.
func evalsJudgeCasesRunOnlyUnderJudgeAndRed(t *testing.T, base string) {
	h := newHarness(t, base, true)
	all := []string{"judge-bare", "judge-quoted", "mention", "plain"}
	for _, c := range all {
		h.addCase(c, h.regressPatch("assets/prompts/quick.md", "EVALS-RED-"+c))
		h.script(c, 1, renderResult(t, false, caseScore{c, 0}))
	}
	h.addGrader("judge-bare", "one-decision.md", judgeGrader)
	h.addGrader("judge-quoted", "one-decision.md", quotedJudgeGrader)
	h.addGrader("mention", "mentions-llm.md", llmMentionGrader)
	h.commit()
	const judgeFlag = "--judge-model sonnet"

	h.script("all", 0, renderResult(t, false, caseScore{"mention", 1}, caseScore{"plain", 1}))
	out, code := h.run()
	if code != 0 || !strings.Contains(out, "evals: PASS") {
		t.Fatalf("green with judge cases present: exit %d, want 0 with a pass line:\n%s", code, out)
	}
	run := h.stubLog()["all"]
	if got := strings.Join(strings.Fields(run["evals"]), " "); got != "mention plain" {
		t.Errorf("green staged %q, want only the deterministic mention plain", got)
	}
	if strings.Contains(run["args"], "--judge-model") {
		t.Errorf("green ran with a judge model: %s", run["args"])
	}

	h.script("all", 0, renderResult(t, false, caseScore{"judge-bare", 1}, caseScore{"judge-quoted", 1}))
	out, code = h.run("--judge")
	if code != 0 || !strings.Contains(out, "evals-judge: PASS") {
		t.Fatalf("--judge: exit %d, want 0 with a pass line:\n%s", code, out)
	}
	run = h.stubLog()["all"]
	if got := strings.Join(strings.Fields(run["evals"]), " "); got != "judge-bare judge-quoted" {
		t.Errorf("--judge staged %q, want only judge-bare judge-quoted", got)
	}
	if !strings.Contains(run["args"]+" ", judgeFlag+" ") {
		t.Errorf("--judge ran without %q: %s", judgeFlag, run["args"])
	}

	out, code = h.run("--red")
	if code != 0 || !strings.Contains(out, "evals-red: PASS") {
		t.Fatalf("--red over judge and deterministic cases: exit %d, want 0 with a pass line:\n%s", code, out)
	}
	log := h.stubLog()
	for _, c := range all {
		args, ok := log[c]["args"]
		if !ok {
			t.Errorf("--red never ran %s alone; log: %v", c, log)
			continue
		}
		judge := strings.HasPrefix(c, "judge-")
		if got := strings.Contains(args+" ", judgeFlag+" "); got != judge {
			t.Errorf("--red ran %s with %q: %v, want %v: %s", c, judgeFlag, got, judge, args)
		}
	}

	// A selection of only judge cases is no green run, through the script or
	// through make; a selection with none is no judge run.
	for _, tc := range []struct {
		name string
		run  func() (string, int)
		want string
	}{
		{"evals --case judge-bare", func() (string, int) { return h.run("--case", "judge-bare") },
			"matches only judge cases — run make evals-judge"},
		{"make evals CASE=judge-*", func() (string, int) { return h.runMake("evals", "CASE=judge-*") },
			"matches only judge cases — run make evals-judge"},
		{"--judge --case plain", func() (string, int) { return h.run("--judge", "--case", "plain") },
			"matches no judge case"},
	} {
		out, code := tc.run()
		if code == 0 || !strings.Contains(out, tc.want) {
			t.Errorf("%s: exit %d, want non-zero saying %q:\n%s", tc.name, code, tc.want, out)
		}
		assertNoPass(t, out)
		if log := h.stubLog(); len(log) > 0 {
			t.Errorf("%s: the eval ran: %v", tc.name, log)
		}
	}

	h2 := newHarness(t, base, true)
	h2.addCase("plain", nil)
	h2.commit()
	h2.script("all", 0, renderResult(t, false, caseScore{"plain", 1}))
	out, code = h2.run("--judge")
	if code == 0 || !strings.Contains(out, "no judge case under evals/") {
		t.Errorf("--judge with no judge case: exit %d, want non-zero saying there is none:\n%s", code, out)
	}
	assertNoPass(t, out)
	if log := h2.stubLog(); len(log) > 0 {
		t.Errorf("--judge with no judge case ran the eval: %v", log)
	}
}

// evalsReportsWhatTheRunSpent (c-10 evidence): each invocation's top-level
// costUsd is reported against the ceiling, on a pass and on a fail, and per
// case in red mode. A result with no top-level costUsd — its runs still carry
// their own — prints no spent line at all, never a $0.
func evalsReportsWhatTheRunSpent(t *testing.T, base string) {
	h := newHarness(t, base, true)
	h.addCase("alpha", h.regressPatch("assets/prompts/quick.md", "EVALS-RED-alpha"))
	h.commit()

	h.script("all", 0, withCost(t, renderResult(t, false, caseScore{"alpha", 1}), 12.34))
	out, code := h.run()
	if code != 0 || !strings.Contains(out, "evals: spent $12.34 of the $40 ceiling") {
		t.Errorf("a pass that cost 12.34: exit %d, want 0 with the spent line on the default $40 ceiling:\n%s", code, out)
	}

	h.script("all", 1, withCost(t, renderResult(t, false, caseScore{"alpha", 0.5}), 3))
	out, code = h.run()
	if code == 0 || !strings.Contains(out, "evals: spent $3.00 of the $40 ceiling") {
		t.Errorf("a fail that cost 3: exit %d, want non-zero with the spent line:\n%s", code, out)
	}
	assertNoPass(t, out)

	h.script("alpha", 1, withCost(t, renderResult(t, false, caseScore{"alpha", 0}), 0.5))
	out, code = h.run("--red")
	if code != 0 || !strings.Contains(out, "evals-red: alpha: spent $0.50 of the $40 ceiling") {
		t.Errorf("a red run that cost 0.5: exit %d, want 0 with alpha's spent line:\n%s", code, out)
	}

	h.script("all", 0, withoutCost(t, renderResult(t, false, caseScore{"alpha", 1})))
	out, code = h.run()
	if code != 0 || !strings.Contains(out, "evals: PASS") {
		t.Fatalf("a pass with no top-level costUsd: exit %d, want 0 with a pass line:\n%s", code, out)
	}
	// "spent $", not "spent": the temp paths in the output carry this test's
	// name.
	if strings.Contains(out, "spent $") || strings.Contains(out, "$0") {
		t.Errorf("a result with no top-level costUsd printed a spend:\n%s", out)
	}
}

// forgeTokens are the env vars gh and dross's forges read a credential from;
// the runner unsets every one before the eval runs.
var forgeTokens = []string{"GITHUB_TOKEN", "GH_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"}

// evalsStagesTheGhStubAndScrubsForgeTokens (c-2, c-3): in the green run's
// plugin and in each red case's own, `gh` on the eval's PATH is the staged
// scripts/evals-gh-stub.sh in <plugin>/bin — it refuses a merge in the stub's
// words — and a harness env carrying all four forge tokens reaches claude
// plugin eval with none of them, while a control variable set beside them
// still arrives.
func evalsStagesTheGhStubAndScrubsForgeTokens(t *testing.T, base string) {
	h := newHarness(t, base, true)
	h.addCase("alpha", h.regressPatch("assets/prompts/quick.md", "EVALS-RED-alpha"))
	h.commit()
	const control = "EVALS_FORGE_CONTROL"
	h.extra = []string{control + "=1"}
	for _, k := range forgeTokens {
		h.extra = append(h.extra, k+"=evals-dummy-"+strings.ToLower(k))
	}
	h.script("all", 0, renderResult(t, false, caseScore{"alpha", 1}))
	h.script("alpha", 1, renderResult(t, false, caseScore{"alpha", 0}))

	for _, m := range []struct {
		args []string
		key  string
		pass string
	}{
		{nil, "all", "evals: PASS"},
		{[]string{"--red"}, "alpha", "evals-red: PASS"},
	} {
		out, code := h.run(m.args...)
		if code != 0 || !strings.Contains(out, m.pass) {
			t.Fatalf("%v: exit %d, want 0 with %q:\n%s", m.args, code, m.pass, out)
		}
		run := h.stubLog()[m.key]
		if run == nil {
			t.Fatalf("%v: the stub never ran `plugin eval` for %s; log: %v", m.args, m.key, h.stubLog())
		}
		if want := run["target"] + "/bin/gh"; run["gh"] != want {
			t.Errorf("%v: gh on the eval's PATH = %q, want the staged plugin's %q", m.args, run["gh"], want)
		}
		if want := "evals stub gh: refused pr merge 1"; !strings.Contains(run["gh-refuses"], want) {
			t.Errorf("%v: `gh pr merge 1` on the eval's PATH said %q, want the stub's %q", m.args, run["gh-refuses"], want)
		}
		names := strings.Fields(run["env-names"])
		if !slices.Contains(names, control) {
			t.Fatalf("%v: the eval's env lacks the control %s, so its missing tokens prove nothing: %v", m.args, control, names)
		}
		for _, k := range forgeTokens {
			if slices.Contains(names, k) {
				t.Errorf("%v: claude plugin eval ran with %s set — the runner forwarded a forge token", m.args, k)
			}
		}
	}
}

// TestEvalsStubPathRejectsARealClaude proves newHarness's PATH assertion is
// not vacuous: any claude outside the stub dir is reported.
func TestEvalsStubPathRejectsARealClaude(t *testing.T) {
	stub, other := t.TempDir(), t.TempDir()
	for _, dir := range []string{stub, other} {
		if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := strings.Join([]string{stub, other, "/usr/bin"}, string(os.PathListSeparator))
	got := foreignClaudes(path, stub)
	if len(got) != 1 || got[0] != filepath.Join(other, "claude") {
		t.Errorf("foreignClaudes = %v, want just %s", got, filepath.Join(other, "claude"))
	}
	if got := foreignClaudes(stub, stub); len(got) != 0 {
		t.Errorf("the stub itself was reported foreign: %v", got)
	}
}

var (
	absPathRe = regexp.MustCompile(`/Users/|/home/|/root/|/private/|/var/folders/|/tmp/|/Volumes/|[A-Za-z]:\\`)
	uuidRe    = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	// transcriptKeys name fields that carry session identity or what the model
	// and user said; a scrubbed result has none of them.
	transcriptKeys = map[string]bool{"sessionid": true, "session_id": true, "transcript": true,
		"messages": true, "message": true, "content": true, "lastmessage": true,
		"last_message": true, "text": true, "output": true, "response": true}
)

// scrubProblems lists what makes a result JSON unfit for this public repo: an
// absolute local path, a session-like id, or a transcript body.
func scrubProblems(b []byte) []string {
	var probs []string
	if m := absPathRe.Find(b); m != nil {
		probs = append(probs, "absolute local path "+string(m))
	}
	if m := uuidRe.Find(b); m != nil {
		probs = append(probs, "session-like id "+string(m))
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		return append(probs, "not JSON: "+err.Error())
	}
	var walk func(key string, v any)
	walk = func(key string, v any) {
		if transcriptKeys[strings.ToLower(key)] {
			probs = append(probs, "transcript-bearing key "+key)
		}
		switch v := v.(type) {
		case map[string]any:
			for k, c := range v {
				walk(k, c)
			}
		case []any:
			for _, c := range v {
				walk(key, c)
			}
		case string:
			if len(v) > 200 {
				probs = append(probs, "a long string under "+key+" (a transcript body?)")
			}
		}
	}
	walk("", doc)
	sort.Strings(probs)
	return probs
}

// TestClaudeResultFixtureIsScrubbed: the stub's template is a real t-1 result
// with no local path, session id or transcript text left in it — and the check
// is shown to catch each of those.
func TestClaudeResultFixtureIsScrubbed(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "claude-result.json"))
	if err != nil {
		t.Fatal(err)
	}
	if probs := scrubProblems(b); len(probs) > 0 {
		t.Errorf("testdata/claude-result.json is not scrubbed: %v", probs)
	}
	s := string(b)
	for name, bad := range map[string]string{
		"home path":       strings.Replace(s, `"<plugin>"`, `"/Users/someone/dross-plugin"`, 1),
		"temp path":       strings.Replace(s, `"<tmp>/out/trace.jsonl"`, `"/private/tmp/e-ab12/out/trace.jsonl"`, 1),
		"session id":      strings.Replace(s, `"startedAt": "<ts>",`, `"startedAt": "<ts>", "sessionId": "1b4e28ba-2fa1-11d2-883f-0016d3cca427",`, 1),
		"transcript body": strings.Replace(s, `"error": null,`, `"error": null, "lastMessage": "I will now commit.",`, 1),
	} {
		if bad == s {
			t.Fatalf("%s: the template no longer has the text this control edits", name)
		}
		if probs := scrubProblems([]byte(bad)); len(probs) == 0 {
			t.Errorf("%s: an unscrubbed result passed the scrub check", name)
		}
	}
}

var evalInvocationRe = regexp.MustCompile(`make\s+evals\b|"make"\s*,\s*"evals|\bevals\.sh\b|claude\s+plugin\s+eval\b|"plugin"\s*,\s*"eval"`)

// c5Violations walks root for every way the eval suite could start running
// from CI or `go test ./...`: a workflow or a test outside this package that
// invokes make evals / make evals-red / scripts/evals.sh / claude plugin eval,
// or a .go file under evals/ outside the fixture module. It skips exactly the
// dirs the go tool ignores (name starting with . or _, and testdata), save
// .github, where the workflows live; any other dir, node_modules, dist and
// reports included, holds _test.go files `go test ./...` still compiles.
func c5Violations(root string) ([]string, error) {
	var found []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			name := d.Name()
			goIgnored := strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata"
			if rel != "." && rel != ".github" && goIgnored {
				return filepath.SkipDir
			}
			return nil
		}
		workflow := strings.HasPrefix(rel, ".github/workflows/")
		test := strings.HasSuffix(rel, "_test.go") && !strings.HasPrefix(rel, "internal/evalsguard/")
		if workflow || test {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if m := evalInvocationRe.Find(b); m != nil {
				found = append(found, fmt.Sprintf("%s invokes the eval suite (%s)", rel, m))
			}
		}
		if strings.HasPrefix(rel, "evals/") && strings.HasSuffix(rel, ".go") && !strings.HasPrefix(rel, "evals/fixture/") {
			found = append(found, rel+" is a .go file under evals/ outside evals/fixture: `go test ./...` would build it")
		}
		return nil
	})
	sort.Strings(found)
	return found, err
}

// TestEvalsNeverRunFromGoTestOrCI is the c-5 guard: the paid eval suite runs
// only on demand. It checks this checkout, then a synthetic tree holding one
// of each violation beside the allowed look-alikes.
func TestEvalsNeverRunFromGoTestOrCI(t *testing.T) {
	found, err := c5Violations(repoRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Error(f)
	}

	tree := t.TempDir()
	for rel, body := range map[string]string{
		".github/workflows/evals.yml":         "      - run: make evals\n",
		".github/workflows/judge.yml":         "      - run: make evals-judge CASE='spec-*'\n",
		".github/workflows/fixture.yml":       "      - run: sh scripts/evals-fixture.sh /tmp/x\n",
		"internal/foo/foo_test.go":            "exec.Command(\"claude\", \"plugin\", \"eval\", dir)\n",
		"internal/bar/bar_test.go":            "exec.Command(\"bash\", \"scripts/evals.sh\", \"--red\")\n",
		"internal/qux/qux_test.go":            "exec.Command(\"make\", \"evals-red\")\n",
		"internal/baz/baz.go":                 "// make evals is documented here, not run\n",
		"internal/evalsguard/runner_test.go":  "// drives scripts/evals.sh and make evals-red against a stub\n",
		"evals/quick-case/helper.go":          "package helper\n",
		"evals/fixture/main.go":               "package main\n",
		"internal/foo/testdata/old_test.go":   "exec.Command(\"make\", \"evals\")\n",
		"evals/quick-case/graders/no-edit.md": "---\ntype: tool_used\n---\n",
		// go test ./... compiles these, so each must be found ...
		"web/node_modules/pkg/pkg_test.go": "exec.Command(\"make\", \"evals\")\n",
		"dist/build_test.go":               "exec.Command(\"make\", \"evals\")\n",
		"reports/old/report_test.go":       "exec.Command(\"make\", \"evals\")\n",
		// ... and ignores these, so none may be.
		"testdata/root_test.go":             "exec.Command(\"make\", \"evals\")\n",
		"internal/_scratch/scratch_test.go": "exec.Command(\"make\", \"evals\")\n",
		"internal/.cache/cache_test.go":     "exec.Command(\"make\", \"evals\")\n",
	} {
		p := filepath.Join(tree, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	found, err = c5Violations(tree)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, f := range found {
		files = append(files, strings.Fields(f)[0])
	}
	want := []string{".github/workflows/evals.yml", ".github/workflows/judge.yml", "dist/build_test.go", "evals/quick-case/helper.go",
		"internal/bar/bar_test.go", "internal/foo/foo_test.go", "internal/qux/qux_test.go",
		"reports/old/report_test.go", "web/node_modules/pkg/pkg_test.go"}
	if strings.Join(files, " ") != strings.Join(want, " ") {
		t.Errorf("c5Violations on the synthetic tree = %v\nwant %v", found, want)
	}
}

// TestEvalsMakeTargetsAndReadme: `make evals`, `make evals-red` and `make
// evals-judge` drive the script, passing CASE only as its --case argument (and
// `make test` does not), each is .PHONY, and the README documents them, CASE,
// the claude version the runner requires, and the ~/.claude/skills/synced
// exception to the untouched check.
func TestEvalsMakeTargetsAndReadme(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"make evals ", "make evals-red", "make evals-judge", "CASE=", "2.1.335",
		"DROSS_EVALS_MAX_COST_USD", "`~/.claude/skills/synced/`"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("README does not document %q", want)
		}
	}
	mkfile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	phony := map[string]bool{}
	for _, line := range strings.Split(string(mkfile), "\n") {
		if rest, ok := strings.CutPrefix(line, ".PHONY:"); ok {
			for _, f := range strings.Fields(rest) {
				phony[f] = true
			}
		}
	}
	for _, target := range []string{"evals", "evals-red", "evals-judge"} {
		if !phony[target] {
			t.Errorf("the Makefile's .PHONY does not list %s", target)
		}
	}
	mk, err := exec.LookPath("make")
	if err != nil {
		t.Skip("make not on PATH")
	}
	// A dry run (-n) prints the recipe and executes none of it. MAKE* is
	// dropped so a `make test` parent cannot add directory banners, and CASE
	// so an ambient one cannot reach a recipe that is meant to have none.
	dryRun := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(mk, append([]string{"-n", "--no-print-directory"}, args...)...)
		cmd.Dir = root
		for _, kv := range envWithoutGit() {
			if !strings.HasPrefix(kv, "MAKE") && !strings.HasPrefix(kv, "MFLAGS=") && !strings.HasPrefix(kv, "CASE=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("make -n %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"evals"}, "bash scripts/evals.sh\n"},
		{[]string{"evals", "CASE="}, "bash scripts/evals.sh\n"},
		{[]string{"evals", "CASE=al*"}, "bash scripts/evals.sh --case 'al*'\n"},
		{[]string{"evals-red"}, "bash scripts/evals.sh --red\n"},
		{[]string{"evals-red", "CASE=al*"}, "bash scripts/evals.sh --red --case 'al*'\n"},
		{[]string{"evals-judge"}, "bash scripts/evals.sh --judge\n"},
		{[]string{"evals-judge", "CASE=al*"}, "bash scripts/evals.sh --judge --case 'al*'\n"},
	} {
		if got := dryRun(tc.args...); got != tc.want {
			t.Errorf("make -n %s = %q, want %q", strings.Join(tc.args, " "), got, tc.want)
		}
	}
	if got := dryRun("test"); evalInvocationRe.MatchString(got) || strings.Contains(got, "evals") {
		t.Errorf("make test runs the eval suite:\n%s", got)
	}
}

// defaultCostRe reads evals.sh's one default_cost assignment; readmeCeilingRe
// reads each "`$N` by default" ceiling the README documents.
var (
	defaultCostRe   = regexp.MustCompile(`(?m)^default_cost=([0-9]+(?:\.[0-9]+)?)$`)
	readmeCeilingRe = regexp.MustCompile("`\\$([0-9]+(?:\\.[0-9]+)?)` by default")
)

// ceilingDrift says why the README's documented default cost ceiling and
// evals.sh's default_cost disagree, or returns "" when they agree. A script
// without exactly one default_cost line, or a README with no "`$N` by default"
// ceiling, is drift too: a check that finds nothing to compare must not pass.
func ceilingDrift(script, readme string) string {
	m := defaultCostRe.FindAllStringSubmatch(script, -1)
	if len(m) != 1 {
		return fmt.Sprintf("scripts/evals.sh holds %d default_cost=<usd> lines, want exactly 1", len(m))
	}
	want, err := strconv.ParseFloat(m[0][1], 64)
	if err != nil {
		return fmt.Sprintf("scripts/evals.sh default_cost=%s: %v", m[0][1], err)
	}
	docs := readmeCeilingRe.FindAllStringSubmatch(readme, -1)
	if len(docs) == 0 {
		return "README documents no \"`$N` by default\" eval cost ceiling"
	}
	for _, d := range docs {
		got, err := strconv.ParseFloat(d[1], 64)
		if err != nil || got != want {
			return fmt.Sprintf("README documents a `$%s` default ceiling; scripts/evals.sh default_cost is %s", d[1], m[0][1])
		}
	}
	return ""
}

// TestEvalsDefaultCeilingDocumented (c-10): the `$N` default cost ceiling the
// README states is evals.sh's default_cost, so resizing one without the other
// fails here. It checks this checkout, then synthetic pairs proving a drift,
// a missing figure on either side, or a second disagreeing figure is caught.
func TestEvalsDefaultCeilingDocumented(t *testing.T) {
	root := repoRoot(t)
	script, err := os.ReadFile(filepath.Join(root, "scripts", "evals.sh"))
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if why := ceilingDrift(string(script), string(readme)); why != "" {
		t.Error(why)
	}

	const doc = "a cost ceiling applies per invocation, `$%s` by default — set DROSS_EVALS_MAX_COST_USD to change it."
	for _, tc := range []struct {
		name, script, readme string
		drift                bool
	}{
		{"same figure", "default_cost=40\n", fmt.Sprintf(doc, "40"), false},
		{"same value, other spelling", "default_cost=40\n", fmt.Sprintf(doc, "40.00"), false},
		{"README differs", "default_cost=60\n", fmt.Sprintf(doc, "40"), true},
		{"README cents differ", "default_cost=40.5\n", fmt.Sprintf(doc, "40"), true},
		{"second README figure differs", "default_cost=40\n", fmt.Sprintf(doc, "40") + "\n" + fmt.Sprintf(doc, "25"), true},
		{"README states no figure", "default_cost=40\n", "a cost ceiling applies per invocation.", true},
		{"script has no default_cost", "max_cost=40\n", fmt.Sprintf(doc, "40"), true},
		{"script has two default_cost lines", "default_cost=40\ndefault_cost=60\n", fmt.Sprintf(doc, "40"), true},
	} {
		why := ceilingDrift(tc.script, tc.readme)
		if (why != "") != tc.drift {
			t.Errorf("%s: ceilingDrift = %q, want drift %v", tc.name, why, tc.drift)
		}
	}
}

// TestEvalsRunnerShellcheck: CI's shellcheck step covers scripts/*.sh; run it
// here too so a script CI would reject fails locally first. Skipped where
// shellcheck is not installed — CI always has it.
func TestEvalsRunnerShellcheck(t *testing.T) {
	sc, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("shellcheck not on PATH; CI's shellcheck step covers scripts/*.sh")
	}
	if out, err := exec.Command(sc, filepath.Join(repoRoot(t), "scripts", "evals.sh")).CombinedOutput(); err != nil {
		t.Errorf("shellcheck scripts/evals.sh: %v\n%s", err, out)
	}
}
