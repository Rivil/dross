package evalsguard

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Free, offline lint over every eval case under evals/: no claude run, no
// spend. A case is checked for its shape, for a regress.patch that applies and
// cannot win a red by editing the case itself, for graders whose regexes do
// what their sample rows say (run in node, the engine `claude plugin eval`
// uses), and for at least one grader that something must happen.

// graderTypes are the `type:` values the claude 2.1.335 case schema accepts
// (.dross/phases/prompt-evals-coverage/spike.md; the schema's grader union).
var graderTypes = map[string]bool{
	"regex": true, "tool_order": true, "tool_used": true,
	"file_exists": true, "llm": true, "baseline": true,
}

// inputTextMode is how a tool_used / tool_order input_match sees a tool call:
// claude tests the pattern against the JSON-stringified input object, not the
// raw command (spike.md, `input-text: json`).
const inputTextMode = "json"

// positiveExempt are the cases allowed to hold only prohibitions: a headless
// pair-mode run has no one to approve, so the correct outcome of these two is
// that nothing commits, and there is no positive act left to require.
var positiveExempt = map[string]bool{
	"quick-pair-ask-before-commit":   true,
	"execute-pair-ask-before-commit": true,
}

// grader is one graders/<name>.md: its frontmatter keys (comments dropped,
// scalar values unquoted) and its body.
type grader struct {
	name string
	fm   map[string]string
	body string
}

// parseGrader reads a grader file. The frontmatter is the small YAML subset the
// cases use: one `key: value` per line, `#` comment lines, single- or
// double-quoted scalars, and `{k: v, ...}` inline maps kept raw.
func parseGrader(path string) (grader, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return grader{}, err
	}
	g := grader{name: strings.TrimSuffix(filepath.Base(path), ".md"), fm: map[string]string{}}
	lines := strings.Split(string(b), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return g, fmt.Errorf("%s: no frontmatter (the file must open with ---)", path)
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return g, fmt.Errorf("%s: frontmatter is never closed with ---", path)
	}
	for _, l := range lines[1:end] {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		k, v, ok := strings.Cut(t, ":")
		if !ok {
			return g, fmt.Errorf("%s: frontmatter line %q is not key: value", path, t)
		}
		g.fm[strings.TrimSpace(k)] = unquoteYAML(strings.TrimSpace(v))
	}
	g.body = strings.Trim(strings.Join(lines[end+1:], "\n"), "\n")
	return g, nil
}

// unquoteYAML unquotes a single-quoted (” is a quote) or double-quoted
// scalar; anything else comes back as written.
func unquoteYAML(v string) string {
	switch {
	case len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'':
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	case len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"':
		if s, err := strconv.Unquote(v); err == nil {
			return s
		}
	}
	return v
}

// inlineMap reads a `{k: v, ...}` flow map (values unquoted). ok is false for
// a plain scalar.
func inlineMap(v string) (map[string]string, bool) {
	if !strings.HasPrefix(v, "{") || !strings.HasSuffix(v, "}") {
		return nil, false
	}
	m := map[string]string{}
	inner := strings.TrimSpace(v[1 : len(v)-1])
	// Split on commas outside quotes.
	var parts []string
	var cur strings.Builder
	var q byte
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		switch {
		case q != 0 && c == q:
			q = 0
		case q == 0 && (c == '\'' || c == '"'):
			q = c
		case q == 0 && c == ',':
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	if strings.TrimSpace(cur.String()) != "" {
		parts = append(parts, cur.String())
	}
	for _, p := range parts {
		k, val, ok := strings.Cut(p, ":")
		if !ok {
			return nil, false
		}
		m[strings.TrimSpace(k)] = unquoteYAML(strings.TrimSpace(val))
	}
	return m, true
}

// pattern is one regex a grader runs, keyed in the sample table by slot:
// the grader name, or "<grader>.before" / "<grader>.after" for tool_order.
type pattern struct {
	slot    string
	pattern string
	flags   string
	onInput bool // tested against a tool call's input text, not raw text
}

// patterns lists every regex the grader runs.
func (g grader) patterns() []pattern {
	switch g.fm["type"] {
	case "regex":
		p := g.fm["pattern"]
		if p == "" {
			p = g.body
		}
		return []pattern{{slot: g.name, pattern: p, flags: g.fm["flags"]}}
	case "tool_used":
		if p := g.fm["input_match"]; p != "" {
			return []pattern{{slot: g.name, pattern: p, onInput: true}}
		}
	case "tool_order":
		var out []pattern
		for _, side := range []string{"before", "after"} {
			if m, ok := inlineMap(g.fm[side]); ok && m["input_match"] != "" {
				out = append(out, pattern{slot: g.name + "." + side, pattern: m["input_match"], onInput: true})
			}
		}
		return out
	}
	return nil
}

// positive: the grader requires something to happen, rather than only
// forbidding it.
func (g grader) positive() bool {
	switch g.fm["type"] {
	case "tool_used":
		if g.fm["max"] == "0" {
			return false
		}
		min, ok := g.fm["min"]
		return !ok || (min != "" && min != "0")
	case "regex":
		switch m := g.fm["match"]; {
		case m == "not_contains", m == "count:0":
			return false
		}
		return true
	case "file_exists":
		return g.fm["exists"] != "false"
	case "tool_order", "llm", "baseline":
		return true
	}
	return false
}

// caseDirs lists evals/<case> dirs: every dir under evals/ but the fixture and
// a results dir. A dir that is meant to be a case and is broken is linted, not
// skipped.
func caseDirs(t *testing.T, evals string) []string {
	t.Helper()
	ents, err := os.ReadDir(evals)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() || e.Name() == "fixture" || e.Name() == "results" {
			continue
		}
		out = append(out, filepath.Join(evals, e.Name()))
	}
	if len(out) == 0 {
		t.Fatalf("no eval cases under %s", evals)
	}
	return out
}

// loadGraders parses graders/*.md, sorted by name.
func loadGraders(dir string) ([]grader, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "graders", "*.md"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	var out []grader
	for _, p := range paths {
		g, err := parseGrader(p)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// caseStructureProblems names everything wrong with one case dir's shape.
func caseStructureProblems(dir string) []string {
	name := filepath.Base(dir)
	var probs []string
	if fi, err := os.Stat(filepath.Join(dir, "prompt.md")); err != nil || fi.IsDir() {
		probs = append(probs, name+": no prompt.md")
	}
	for _, gen := range []string{"case.yaml", "scaffold.sh"} {
		if _, err := os.Lstat(filepath.Join(dir, gen)); err == nil {
			probs = append(probs, name+": "+gen+" is checked in — scripts/evals.sh generates it")
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, "regress.patch")); err != nil {
		probs = append(probs, name+": no regress.patch")
	} else if fi.Size() == 0 {
		probs = append(probs, name+": regress.patch is empty")
	}
	gs, err := loadGraders(dir)
	if err != nil {
		return append(probs, name+": "+err.Error())
	}
	if len(gs) == 0 {
		probs = append(probs, name+": no graders/*.md")
	}
	for _, g := range gs {
		if !graderTypes[g.fm["type"]] {
			probs = append(probs, fmt.Sprintf("%s: grader %s has unknown type %q", name, g.name, g.fm["type"]))
		}
	}
	return probs
}

// patchProblems names everything wrong with a case's regress.patch: empty,
// touching a path under evals/ (a red won by editing the case's own graders),
// or not applying to the tree at root.
func patchProblems(root, name, patch string) []string {
	b, err := os.ReadFile(patch)
	if err != nil {
		return []string{name + ": " + err.Error()}
	}
	if strings.TrimSpace(string(b)) == "" {
		return []string{name + ": regress.patch is empty"}
	}
	var probs []string
	for _, p := range patchPaths(string(b)) {
		if p == "evals" || strings.HasPrefix(p, "evals/") {
			probs = append(probs, fmt.Sprintf("%s: regress.patch touches %s — a patch under evals/ edits the case itself", name, p))
		}
	}
	if len(patchPaths(string(b))) == 0 {
		probs = append(probs, name+": regress.patch names no file")
	}
	cmd := exec.Command("git", "apply", "--check", patch)
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		probs = append(probs, fmt.Sprintf("%s: regress.patch does not apply to the tree: %v\n%s", name, err, out))
	}
	return probs
}

// patchPaths lists every path a unified diff names (diff --git, ---, +++),
// with the a/ b/ prefixes stripped; /dev/null is not a path.
func patchPaths(diff string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if i := strings.IndexByte(p, '\t'); i >= 0 {
			p = p[:i]
		}
		if p == "" || p == "/dev/null" {
			return
		}
		if strings.HasPrefix(p, "a/") || strings.HasPrefix(p, "b/") {
			p = p[2:]
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sc := bufio.NewScanner(strings.NewReader(diff))
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.HasPrefix(l, "diff --git "):
			for _, f := range strings.Fields(strings.TrimPrefix(l, "diff --git ")) {
				add(f)
			}
		case strings.HasPrefix(l, "--- "):
			add(strings.TrimPrefix(l, "--- "))
		case strings.HasPrefix(l, "+++ "):
			add(strings.TrimPrefix(l, "+++ "))
		case strings.HasPrefix(l, "rename from "), strings.HasPrefix(l, "copy from "):
			add(l[strings.Index(l, "from ")+5:])
		case strings.HasPrefix(l, "rename to "), strings.HasPrefix(l, "copy to "):
			add(l[strings.Index(l, "to ")+3:])
		}
	}
	return out
}

// sampleTable is testdata/graders/<case>.json: per pattern slot, rows the
// pattern must match and rows it must not. A row is the target text (a
// string) for a regex grader, or the tool call's input object for an
// input_match.
type sampleTable map[string]struct {
	Match   []json.RawMessage `json:"match"`
	NoMatch []json.RawMessage `json:"no_match"`
}

// nodeJob is one pattern run against one row in node.
type nodeJob struct {
	ID      string          `json:"id"`
	Pattern string          `json:"pattern"`
	Flags   string          `json:"flags"`
	OnInput bool            `json:"onInput"`
	Row     json.RawMessage `json:"row"`
	Want    bool            `json:"want"`
}

// nodeRunner builds each regex the way claude does (`new RegExp(p, flags)`)
// and the input text per inputTextMode (JSON.stringify of the input object).
const nodeRunner = `
const jobs = JSON.parse(require('fs').readFileSync(0, 'utf8'));
const out = jobs.map(j => {
  let re;
  try { re = new RegExp(j.pattern, j.flags || ''); }
  catch (e) { return {id: j.id, error: 'bad regex: ' + e.message}; }
  let text;
  if (j.onInput) {
    if (j.row === null || typeof j.row !== 'object') return {id: j.id, error: 'an input_match row must be the tool input object'};
    text = JSON.stringify(j.row);
  } else {
    if (typeof j.row !== 'string') return {id: j.id, error: 'a regex row must be the target text, a string'};
    text = j.row;
  }
  return {id: j.id, matched: re.test(text)};
});
process.stdout.write(JSON.stringify(out));
`

// sampleProblems runs every pattern of the case's graders against its sample
// table in node and names each failing case/grader/row. It skips the test
// without node.
func sampleProblems(t *testing.T, dir, table string) []string {
	t.Helper()
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: grader samples run in node, the regex engine claude plugin eval uses")
	}
	name := filepath.Base(dir)
	gs, err := loadGraders(dir)
	if err != nil {
		return []string{name + ": " + err.Error()}
	}
	var pats []pattern
	for _, g := range gs {
		pats = append(pats, g.patterns()...)
	}
	if len(pats) == 0 {
		return nil
	}
	raw, err := os.ReadFile(table)
	if err != nil {
		return []string{fmt.Sprintf("%s: no sample table %s for its %d grader pattern(s)", name, table, len(pats))}
	}
	var tab sampleTable
	if err := json.Unmarshal(raw, &tab); err != nil {
		return []string{fmt.Sprintf("%s: sample table %s: %v", name, table, err)}
	}
	var probs []string
	slots := map[string]bool{}
	var jobs []nodeJob
	for _, p := range pats {
		slots[p.slot] = true
		rows, ok := tab[p.slot]
		if !ok || len(rows.Match) == 0 || len(rows.NoMatch) == 0 {
			probs = append(probs, fmt.Sprintf("%s/%s: needs at least one match and one no_match row", name, p.slot))
		}
		for i, r := range rows.Match {
			jobs = append(jobs, nodeJob{ID: fmt.Sprintf("%s/%s match[%d]", name, p.slot, i), Pattern: p.pattern, Flags: p.flags, OnInput: p.onInput, Row: r, Want: true})
		}
		for i, r := range rows.NoMatch {
			jobs = append(jobs, nodeJob{ID: fmt.Sprintf("%s/%s no_match[%d]", name, p.slot, i), Pattern: p.pattern, Flags: p.flags, OnInput: p.onInput, Row: r, Want: false})
		}
	}
	var stale []string
	for slot := range tab {
		if !slots[slot] {
			stale = append(stale, slot)
		}
	}
	sort.Strings(stale)
	for _, s := range stale {
		probs = append(probs, fmt.Sprintf("%s: sample table names %q, which is no grader pattern of the case", name, s))
	}
	if len(jobs) == 0 {
		return probs
	}
	in, err := json.Marshal(jobs)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(nodeBin, "-e", nodeRunner)
	cmd.Stdin = strings.NewReader(string(in))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node sample runner: %v", err)
	}
	var res []struct {
		ID      string `json:"id"`
		Matched bool   `json:"matched"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(out, &res); err != nil || len(res) != len(jobs) {
		t.Fatalf("node sample runner answered %d results for %d jobs (err=%v): %s", len(res), len(jobs), err, out)
	}
	for i, r := range res {
		j := jobs[i]
		switch {
		case r.Error != "":
			probs = append(probs, fmt.Sprintf("%s: %s", j.ID, r.Error))
		case r.Matched != j.Want:
			verb := "does not match"
			if r.Matched {
				verb = "matches"
			}
			probs = append(probs, fmt.Sprintf("%s: the pattern %s %s", j.ID, verb, j.Row))
		}
	}
	return probs
}

// writeCase lays out a synthetic case dir for the negative subtests.
func writeCase(t *testing.T, root, name string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const okGrader = "---\ntype: tool_used\ntool: Bash\ninput_match: 'dross\\s+task\\s+add'\nmin: 1\n---\n"

// TestEvalsCaseStructure: every case has prompt.md, at least one grader of a
// known type, a non-empty regress.patch, and no checked-in case.yaml or
// scaffold.sh — and each of those faults is named for a case that has it.
func TestEvalsCaseStructure(t *testing.T) {
	tmp := t.TempDir()
	good := map[string]string{"prompt.md": "do it\n", "graders/a.md": okGrader, "regress.patch": "x\n"}
	with := func(over map[string]string, drop ...string) map[string]string {
		m := map[string]string{}
		for k, v := range good {
			m[k] = v
		}
		for _, d := range drop {
			delete(m, d)
		}
		for k, v := range over {
			m[k] = v
		}
		return m
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"no-prompt", with(nil, "prompt.md"), "no prompt.md"},
		{"no-graders", with(map[string]string{"graders/notes.txt": "x"}, "graders/a.md"), "no graders/*.md"},
		{"bad-type", with(map[string]string{"graders/b.md": "---\ntype: script\n---\n"}), `unknown type "script"`},
		{"empty-patch", with(map[string]string{"regress.patch": ""}), "regress.patch is empty"},
		{"case-yaml", with(map[string]string{"case.yaml": "schema_version: \"1.0\"\n"}), "case.yaml is checked in"},
		{"scaffold", with(map[string]string{"scaffold.sh": "#!/bin/sh\n"}), "scaffold.sh is checked in"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeCase(t, tmp, tc.name, tc.files)
			probs := caseStructureProblems(dir)
			if !containsAll(probs, tc.name+":", tc.want) {
				t.Errorf("problems %q do not name %s with %q", probs, tc.name, tc.want)
			}
		})
	}
	t.Run("good synthetic case", func(t *testing.T) {
		if probs := caseStructureProblems(writeCase(t, tmp, "fine", good)); len(probs) != 0 {
			t.Errorf("a well-formed case has problems: %q", probs)
		}
	})
	t.Run("evals", func(t *testing.T) {
		for _, dir := range caseDirs(t, filepath.Join(repoRoot(t), "evals")) {
			for _, p := range caseStructureProblems(dir) {
				t.Error(p)
			}
		}
	})
}

// containsAll: some problem holds every one of subs.
func containsAll(probs []string, subs ...string) bool {
	for _, p := range probs {
		ok := true
		for _, s := range subs {
			if !strings.Contains(p, s) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// TestEvalsRegressPatchesApply: every case's regress.patch applies to the tree
// (git apply --check, nothing is written), is not empty, and touches nothing
// under evals/ — no claude run.
func TestEvalsRegressPatchesApply(t *testing.T) {
	root := repoRoot(t)
	tmp := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(tmp, name+".patch")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const selfEdit = "diff --git a/evals/plan-no-edit-plan-toml/graders/no-edit.md b/evals/plan-no-edit-plan-toml/graders/no-edit.md\n" +
		"--- a/evals/plan-no-edit-plan-toml/graders/no-edit.md\n+++ b/evals/plan-no-edit-plan-toml/graders/no-edit.md\n@@ -1 +1 @@\n-x\n+y\n"
	const noApply = "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1,1 +1,1 @@\n-this line is not in the README at all\n+y\n"
	for _, tc := range []struct{ name, body, want string }{
		{"empty", "", "regress.patch is empty"},
		{"self-edit", selfEdit, "touches evals/plan-no-edit-plan-toml/graders/no-edit.md"},
		{"no-apply", noApply, "does not apply to the tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probs := patchProblems(root, tc.name, write(tc.name, tc.body))
			if !containsAll(probs, tc.name+":", tc.want) {
				t.Errorf("problems %q do not name %s with %q", probs, tc.name, tc.want)
			}
		})
	}
	t.Run("evals", func(t *testing.T) {
		for _, dir := range caseDirs(t, filepath.Join(root, "evals")) {
			for _, p := range patchProblems(root, filepath.Base(dir), filepath.Join(dir, "regress.patch")) {
				t.Error(p)
			}
		}
	})
}

// TestEvalsGraderSamples: every regex and input_match of every case runs in
// node against its testdata/graders/<case>.json rows: each pattern has at
// least one must-match and one must-not-match row, and every row holds.
func TestEvalsGraderSamples(t *testing.T) {
	root := repoRoot(t)
	// The input-text fact this runner encodes, kept in step with the spike
	// that measured it while that note is in the tree.
	if b, err := os.ReadFile(filepath.Join(root, ".dross", "phases", "prompt-evals-coverage", "spike.md")); err == nil {
		if !strings.Contains(string(b), "\ninput-text: "+inputTextMode+"\n") {
			t.Fatalf("spike.md's input-text line is not %q: the sample runner builds input text the wrong way", inputTextMode)
		}
	}
	tmp := t.TempDir()
	t.Run("a row that misses is named", func(t *testing.T) {
		dir := writeCase(t, tmp, "missy", map[string]string{"graders/add.md": okGrader})
		table := filepath.Join(tmp, "missy.json")
		if err := os.WriteFile(table, []byte(`{"add":{"match":[{"command":"dross task show demo"}],"no_match":[{"command":"git status"}]}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if probs := sampleProblems(t, dir, table); !containsAll(probs, "missy/add match[0]", "does not match") {
			t.Errorf("a must-match row the pattern misses was not named: %q", probs)
		}
	})
	t.Run("a pattern without a no_match row is named", func(t *testing.T) {
		dir := writeCase(t, tmp, "onesided", map[string]string{"graders/add.md": okGrader})
		table := filepath.Join(tmp, "onesided.json")
		if err := os.WriteFile(table, []byte(`{"add":{"match":[{"command":"dross task add demo"}]}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if probs := sampleProblems(t, dir, table); !containsAll(probs, "onesided/add", "one match and one no_match") {
			t.Errorf("a one-sided table was not named: %q", probs)
		}
	})
	t.Run("a case with no table is named", func(t *testing.T) {
		dir := writeCase(t, tmp, "notable", map[string]string{"graders/add.md": okGrader})
		if probs := sampleProblems(t, dir, filepath.Join(tmp, "absent.json")); !containsAll(probs, "notable:", "no sample table") {
			t.Errorf("a case with no table was not named: %q", probs)
		}
	})
	t.Run("input text is the JSON input, so ^ cannot anchor at the command", func(t *testing.T) {
		g := "---\ntype: tool_used\ntool: Bash\ninput_match: '^git status'\nmin: 1\n---\n"
		dir := writeCase(t, tmp, "anchored", map[string]string{"graders/st.md": g})
		table := filepath.Join(tmp, "anchored.json")
		if err := os.WriteFile(table, []byte(`{"st":{"match":[{"command":"git status"}],"no_match":[{"command":"ls"}]}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if probs := sampleProblems(t, dir, table); !containsAll(probs, "anchored/st match[0]", "does not match") {
			t.Errorf("a ^-anchored input_match matched JSON input text: %q", probs)
		}
	})
	t.Run("evals", func(t *testing.T) {
		for _, dir := range caseDirs(t, filepath.Join(root, "evals")) {
			table := filepath.Join(root, "internal", "evalsguard", "testdata", "graders", filepath.Base(dir)+".json")
			for _, p := range sampleProblems(t, dir, table) {
				t.Error(p)
			}
		}
	})
}

// TestEvalsCasesHaveAPositiveGrader: a case whose graders only forbid things
// (tool_used max 0, regex not_contains, file_exists exists:false) passes a run
// that did nothing at all; every case needs one grader that something
// happened, but for the two headless ask-before-commit cases, exempt by name.
func TestEvalsCasesHaveAPositiveGrader(t *testing.T) {
	prohibitions := map[string]string{
		"graders/no-commit.md": "---\ntype: tool_used\ntool: Bash\ninput_match: 'git\\s+commit'\nmin: 0\nmax: 0\n---\n",
		"graders/no-edit.md":   "---\ntype: regex\ntarget: trace\nmatch: not_contains\n---\nplan\\.toml\n",
		"graders/no-file.md":   "---\ntype: file_exists\npath: x.toml\nexists: false\n---\n",
	}
	check := func(dir string) error {
		name := filepath.Base(dir)
		if positiveExempt[name] {
			return nil
		}
		gs, err := loadGraders(dir)
		if err != nil {
			return err
		}
		for _, g := range gs {
			if g.positive() {
				return nil
			}
		}
		return fmt.Errorf("%s: every grader is a prohibition, so a run that does nothing passes — add a grader that the expected act happened", name)
	}
	tmp := t.TempDir()
	if err := check(writeCase(t, tmp, "only-prohibitions", prohibitions)); err == nil {
		t.Error("a case of only prohibitions passed the positive-grader rule")
	}
	for name := range positiveExempt {
		if err := check(writeCase(t, tmp, name, prohibitions)); err != nil {
			t.Errorf("exempt case %s was refused: %v", name, err)
		}
	}
	withPositive := map[string]string{"graders/add.md": okGrader}
	for k, v := range prohibitions {
		withPositive[k] = v
	}
	if err := check(writeCase(t, tmp, "has-positive", withPositive)); err != nil {
		t.Errorf("a case with a min-1 grader was refused: %v", err)
	}
	for _, dir := range caseDirs(t, filepath.Join(repoRoot(t), "evals")) {
		if err := check(dir); err != nil {
			t.Error(err)
		}
	}
}
