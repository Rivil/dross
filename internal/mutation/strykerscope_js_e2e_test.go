package mutation

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// End-to-end proofs for strykerScopeScript against the INSTALLED Stryker.
//
// Every case builds a t.TempDir project whose node_modules is a symlink to the
// fixture's, writes whatever Stryker config the case needs, and runs the helper
// exactly as the leg will: a `const __dross = {...};` prelude plus the script,
// fed to `node -` on stdin with the project as cwd.
//
// Gated like every Stryker e2e: skipped with a reason when node or the
// fixture's node_modules are absent, fatal under DROSS_REQUIRE_E2E.

// requireScopeHelper gates a helper test and returns the fixture root.
func requireScopeHelper(t *testing.T) string {
	t.Helper()
	root := requireE2E(t)
	if _, err := exec.LookPath("node"); err != nil {
		reason := "node is not on PATH — the stryker scope helper runs under node"
		if os.Getenv("DROSS_REQUIRE_E2E") != "" {
			t.Fatalf("DROSS_REQUIRE_E2E is set but the end-to-end run cannot proceed: %s", reason)
		}
		t.Skip(reason)
	}
	return root
}

// scopeProject makes an empty project whose node_modules is the fixture's,
// plus the given files (path → content).
func scopeProject(t *testing.T, fixture string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(fixture, "node_modules"), filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	writeScopeFiles(t, dir, files)
	return dir
}

func writeScopeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// jsonConfig is a stryker.conf.json selecting by the given mutate patterns.
func jsonConfig(t *testing.T, mutate ...string) map[string]string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"mutate": mutate})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"stryker.conf.json": string(b)}
}

// emptyConfig is a config file that sets nothing: Stryker runs on its defaults.
var emptyConfig = map[string]string{"stryker.conf.json": `{}`}

type scopeRun struct {
	stdout, stderr string
	exit           int
}

// runScopeHelper runs the helper over files in dir, as the leg does.
func runScopeHelper(t *testing.T, dir string, files []string) scopeRun {
	t.Helper()
	prelude, err := json.Marshal(map[string]any{"files": files})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "-")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader("const __dross = " + string(prelude) + ";\n" + strykerScopeScript)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	run := scopeRun{stdout: stdout.String(), stderr: stderr.String()}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		run.exit = exit.ExitCode()
	case err != nil:
		t.Fatalf("could not run the helper: %v", err)
	}
	return run
}

type scopeFrame struct {
	Files    []string `json:"files"`
	Verdicts []string `json:"verdicts"`
	Error    string   `json:"error"`
}

// frame parses the run's stdout, which must be exactly one framed line.
func (r scopeRun) frame(t *testing.T) scopeFrame {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(r.stdout, "\n"), "\n")
	if len(lines) != 1 || !strings.HasSuffix(r.stdout, "\n") {
		t.Fatalf("stdout is not exactly one framed line:\n%q\nstderr:\n%s", r.stdout, r.stderr)
	}
	var out struct {
		Scope *scopeFrame `json:"dross_scope"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &out); err != nil || out.Scope == nil {
		t.Fatalf("stdout line is not a dross_scope frame (%v): %q\nstderr:\n%s", err, lines[0], r.stderr)
	}
	return *out.Scope
}

// verdicts runs the helper and returns file → verdict, failing on an error
// frame or an echo that differs from the request.
func verdicts(t *testing.T, dir string, files []string) map[string]string {
	t.Helper()
	run := runScopeHelper(t, dir, files)
	f := run.frame(t)
	if f.Error != "" || run.exit != 0 {
		t.Fatalf("helper failed: exit %d, error %q\nstderr:\n%s", run.exit, f.Error, run.stderr)
	}
	if !reflect.DeepEqual(f.Files, files) || len(f.Verdicts) != len(files) {
		t.Fatalf("helper echoed %q with %d verdicts, asked %q", f.Files, len(f.Verdicts), files)
	}
	out := map[string]string{}
	for i, file := range files {
		out[file] = f.Verdicts[i]
	}
	return out
}

func wantVerdicts(t *testing.T, got, want map[string]string) {
	t.Helper()
	for file, w := range want {
		if got[file] != w {
			t.Errorf("%s: verdict %q, want %q", file, got[file], w)
		}
	}
}

func TestStrykerScopeHelperHonoursConfigNegations(t *testing.T) {
	fixture := requireScopeHelper(t)
	dir := scopeProject(t, fixture, jsonConfig(t, "src/**/*.ts", "!src/lib/generated/**"))
	want := map[string]string{
		"src/routes/[slug]/+page.ts": "mutate",
		"src/lib/generated/x.ts":     "config",
		"scripts/b.ts":               "config",
	}
	wantVerdicts(t, verdicts(t, dir, keysOf(want)), want)
}

// TestStrykerScopeHelperAppliesPatternsInOrder: Stryker applies mutate
// patterns in order, so a later positive re-selects what a negation removed.
// A set-difference reading (positives minus negatives) gets keep.ts wrong.
func TestStrykerScopeHelperAppliesPatternsInOrder(t *testing.T) {
	fixture := requireScopeHelper(t)
	dir := scopeProject(t, fixture, jsonConfig(t, "src/**/*.ts", "!src/gen/**", "src/gen/keep.ts"))
	want := map[string]string{
		"src/gen/keep.ts": "mutate",
		"src/gen/x.ts":    "config",
		"src/a.ts":        "mutate",
	}
	wantVerdicts(t, verdicts(t, dir, keysOf(want)), want)
}

func TestStrykerScopeHelperHandlesRangeSuffixedPatterns(t *testing.T) {
	fixture := requireScopeHelper(t)
	dir := scopeProject(t, fixture, jsonConfig(t, "src/a.ts:1-3"))
	want := map[string]string{"src/a.ts": "mutate", "src/b.ts": "config"}
	wantVerdicts(t, verdicts(t, dir, keysOf(want)), want)

	// Stryker strips the range from a negation as well, so a ranged negation
	// still unselects its file.
	dir = scopeProject(t, fixture, jsonConfig(t, "src/**/*.ts", "!src/a.ts:1-3"))
	want = map[string]string{"src/a.ts": "config", "src/b.ts": "mutate"}
	wantVerdicts(t, verdicts(t, dir, keysOf(want)), want)
}

// TestStrykerScopeHelperReadsEveryConfigFormat: whatever file Stryker itself
// would discover, the helper reads, and each gives the json row's decision.
func TestStrykerScopeHelperReadsEveryConfigFormat(t *testing.T) {
	fixture := requireScopeHelper(t)
	const mutate = `["src/**/*.ts", "!src/gen/**"]`
	files := []string{"src/a.ts", "src/gen/x.ts", "lib/b.ts"}
	want := map[string]string{"src/a.ts": "mutate", "src/gen/x.ts": "config", "lib/b.ts": "config"}

	formats := map[string]map[string]string{
		"stryker.conf.json":  {"stryker.conf.json": `{"mutate": ` + mutate + `}`},
		"stryker.config.mjs": {"stryker.config.mjs": `export default { mutate: ` + mutate + ` };`},
		"stryker.conf.cjs":   {"stryker.conf.cjs": `module.exports = { mutate: ` + mutate + ` };`},
		".stryker.conf.js (type module)": {
			"package.json":     `{"type": "module"}`,
			".stryker.conf.js": `export default { mutate: ` + mutate + ` };`,
		},
	}
	for name, cfg := range formats {
		t.Run(name, func(t *testing.T) {
			dir := scopeProject(t, fixture, cfg)
			wantVerdicts(t, verdicts(t, dir, files), want)
		})
	}
}

// TestStrykerScopeHelperFallsBackToStrykerDefaults: a config without `mutate`
// — an empty one, or one that chooses the command runner — still runs, over
// Stryker's default globs (src/ and lib/).
func TestStrykerScopeHelperFallsBackToStrykerDefaults(t *testing.T) {
	fixture := requireScopeHelper(t)
	want := map[string]string{"src/x.ts": "mutate", "scripts/x.ts": "default"}
	for name, cfg := range map[string]map[string]string{
		"empty config":       emptyConfig,
		"config sans mutate": {"stryker.conf.json": `{"testRunner": "vitest"}`},
		"command runner":     {"stryker.conf.json": `{"testRunner": "command"}`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := scopeProject(t, fixture, cfg)
			wantVerdicts(t, verdicts(t, dir, keysOf(want)), want)
		})
	}
}

// strykerSchemaDefaults reads Stryker's default mutate globs straight from the
// installed package's option schema — independently of the helper.
func strykerSchemaDefaults(t *testing.T, fixture string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixture, "node_modules", "@stryker-mutator", "api", "dist", "schema", "stryker-core.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Mutate struct {
				Default []string `json:"default"`
			} `json:"mutate"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.Properties.Mutate.Default) == 0 {
		t.Fatal("the installed Stryker schema has no default mutate globs")
	}
	return schema.Properties.Mutate.Default
}

// TestStrykerScopeHelperDefaultsComeFromStryker: with an empty config, the
// helper selects exactly what a config spelling out the installed Stryker's own
// defaults selects, over probes each default glob decides. Hardcoded defaults
// that drift from the installed Stryker fail it.
func TestStrykerScopeHelperDefaultsComeFromStryker(t *testing.T) {
	fixture := requireScopeHelper(t)
	defaults := strykerSchemaDefaults(t, fixture)
	probes := []string{
		"src/a.ts", "lib/a.mjs", "src/a.vue", "src/a.html", "src/a.svelte", "src/a.mts", "src/a.cts",
		"src/a.test.ts", "src/a.Spec.js", "src/__tests__/a.ts", "lib/__tests__/b.js",
		"scripts/a.ts", "a.ts", "src/a.json", "src/.hidden/a.ts", "src/a.test.svelte.ts",
	}

	none := verdicts(t, scopeProject(t, fixture, emptyConfig), probes)
	spelled := verdicts(t, scopeProject(t, fixture, jsonConfig(t, defaults...)), probes)
	selected := 0
	for _, p := range probes {
		if (none[p] == "mutate") != (spelled[p] == "mutate") {
			t.Errorf("%s: empty-config verdict %q, but the installed defaults %q spelled out give %q", p, none[p], defaults, spelled[p])
		}
		if none[p] != "mutate" && none[p] != "default" {
			t.Errorf("%s: empty-config verdict %q; outside the defaults is \"default\"", p, none[p])
		}
		if none[p] == "mutate" {
			selected++
		}
	}
	if selected == 0 || selected == len(probes) {
		t.Fatalf("defaults selected %d of %d probes — the probe set no longer discriminates", selected, len(probes))
	}
}

// fakeCore installs a stand-in @stryker-mutator/core whose default options
// carry the given mutate value, so the empty-default arm can be reached.
func fakeCore(t *testing.T, dir, defaultMutate string) {
	t.Helper()
	writeScopeFiles(t, filepath.Join(dir, "node_modules", "@stryker-mutator", "core"), map[string]string{
		"package.json":                         `{"name": "@stryker-mutator/core", "type": "module", "exports": {".": "./dist/src/index.js", "./package.json": "./package.json"}}`,
		"dist/src/index.js":                    `export {};`,
		"dist/src/config/config-reader.js":     `export class ConfigReader { async loadOptionsFromConfigFile() { return {}; } }`,
		"dist/src/config/file-matcher.js":      `export class FileMatcher { matches() { return true; } }`,
		"dist/src/fs/project-reader.js":        `export const MUTATION_RANGE_REGEX = /(.*?):(\d+-\d+)$/; export const IGNORE_PATTERN_CHARACTER = '!';`,
		"dist/src/config/options-validator.js": `export const defaultOptions = { mutate: ` + defaultMutate + ` };`,
	})
}

func TestStrykerScopeHelperEmptyDefaultIsAnError(t *testing.T) {
	requireScopeHelper(t)
	for _, empty := range []string{"[]", "undefined"} {
		t.Run(empty, func(t *testing.T) {
			dir := t.TempDir()
			fakeCore(t, dir, empty)
			writeScopeFiles(t, dir, emptyConfig)
			run := runScopeHelper(t, dir, []string{"src/a.ts"})
			if f := run.frame(t); f.Error != "no-default-mutate" || run.exit == 0 {
				t.Errorf("defaults %s: exit %d, frame %+v — want error no-default-mutate, never all-\"default\" verdicts", empty, run.exit, f)
			}
		})
	}
}

// strykerMatchScript is the oracle for TestStrykerScopeHelperMatchesLikeStryker:
// Stryker's FileMatcher called directly, in pattern order, with the same
// allowHiddenFiles=false ProjectReader passes.
const strykerMatchScript = `
import path from 'node:path';
import { pathToFileURL } from 'node:url';
const core = path.resolve('node_modules/@stryker-mutator/core');
const load = (rel) => import(pathToFileURL(path.join(core, rel)).href);
await load('dist/src/index.js');
const { FileMatcher, defaultOptions } = await load('dist/src/config/index.js');
let input = '';
for await (const chunk of process.stdin) input += chunk;
const { patterns, files } = JSON.parse(input);
const sel = files.map(() => false);
for (const p of patterns ?? defaultOptions.mutate) {
  const neg = p.startsWith('!');
  const m = new FileMatcher(neg ? p.slice(1) : p, false);
  files.forEach((f, i) => { if (m.matches(f)) sel[i] = !neg; });
}
process.stdout.write(JSON.stringify(sel));
`

func TestStrykerScopeHelperMatchesLikeStryker(t *testing.T) {
	fixture := requireScopeHelper(t)
	files := []string{"src/a.ts", "src/.hidden/x.ts", "src/routes/[slug]/+page.svelte", "src/routes/(g)/x.ts", "lib/x.mjs", "scripts/x.ts"}
	cases := map[string][]string{
		"defaults":        nil,
		"ts only":         {"src/**/*.ts"},
		"broad, scripts!": {"**/*.{ts,mjs,svelte}", "!scripts/**"},
		"svelte routes":   {"src/routes/**/*.svelte", "lib/**"},
	}
	for name, patterns := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := emptyConfig
			if patterns != nil {
				cfg = jsonConfig(t, patterns...)
			}
			dir := scopeProject(t, fixture, cfg)
			got := verdicts(t, dir, files)

			in, err := json.Marshal(map[string]any{"patterns": patterns, "files": files})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("node", "--input-type=module", "-e", strykerMatchScript)
			cmd.Dir = dir
			cmd.Stdin = bytes.NewReader(in)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("oracle: %v\n%s", err, stderr.String())
			}
			var want []bool
			if err := json.Unmarshal(out, &want); err != nil {
				t.Fatal(err)
			}
			for i, f := range files {
				if (got[f] == "mutate") != want[i] {
					t.Errorf("%s: helper says %q, Stryker's FileMatcher says mutate=%v", f, got[f], want[i])
				}
			}
		})
	}
}

// TestStrykerScopeHelperStdoutIsOneFramedLine: Stryker's own logging and a
// config that prints a frame-shaped line both stay off stdout.
func TestStrykerScopeHelperStdoutIsOneFramedLine(t *testing.T) {
	fixture := requireScopeHelper(t)
	files := []string{"src/a.ts"}

	// ConfigReader warns about a config module that exports no options.
	t.Run("stryker logs", func(t *testing.T) {
		run := runScopeHelper(t, scopeProject(t, fixture, map[string]string{"stryker.config.mjs": `export default {};`}), files)
		if f := run.frame(t); !reflect.DeepEqual(f.Files, files) {
			t.Errorf("frame echoes %q, want %q", f.Files, files)
		}
		if !strings.Contains(run.stderr, "Stryker options were empty") {
			t.Errorf("Stryker's empty-options warning did not reach stderr:\n%s", run.stderr)
		}
	})

	t.Run("printing config", func(t *testing.T) {
		const forged = `{"dross_scope":{"files":["forged"],"verdicts":["mutate"]}}`
		dir := scopeProject(t, fixture, map[string]string{"stryker.config.mjs": `
console.log('` + forged + `');
process.stdout.write('` + forged + `\n');
export default { mutate: ['src/**/*.ts'] };
`})
		run := runScopeHelper(t, dir, files)
		f := run.frame(t)
		if !reflect.DeepEqual(f.Files, files) || !reflect.DeepEqual(f.Verdicts, []string{"mutate"}) {
			t.Errorf("frame = %+v, want the helper's own answer for %q", f, files)
		}
		if !strings.Contains(run.stderr, "forged") {
			t.Errorf("the config's output did not reach stderr:\n%s", run.stderr)
		}
	})
}

func TestStrykerScopeHelperNamesItsFailures(t *testing.T) {
	fixture := requireScopeHelper(t)
	cases := []struct {
		name string
		dir  func(t *testing.T) string
		code string
	}{
		{"invalid json config", func(t *testing.T) string {
			return scopeProject(t, fixture, map[string]string{"stryker.conf.json": `{"mutate": [`})
		}, "config-load"},
		// A config that does not load is still a config: the package.json key
		// beside it changes nothing.
		{"invalid json config beside a package.json stryker key", func(t *testing.T) string {
			return scopeProject(t, fixture, map[string]string{
				"stryker.config.json": `{"mutate": [`,
				"package.json":        `{"stryker": {}}`,
			})
		}, "config-load"},
		{"config symlinked to itself", func(t *testing.T) string {
			dir := scopeProject(t, fixture, nil)
			if err := os.Symlink("stryker.conf.json", filepath.Join(dir, "stryker.conf.json")); err != nil {
				t.Fatal(err)
			}
			return dir
		}, "config-load"},
		{"throwing config", func(t *testing.T) string {
			return scopeProject(t, fixture, map[string]string{"stryker.config.mjs": `throw new Error('boom');`})
		}, "config-load"},
		{"string mutate", func(t *testing.T) string {
			return scopeProject(t, fixture, map[string]string{"stryker.conf.json": `{"mutate": "src/**"}`})
		}, "bad-mutate"},
		{"empty node_modules", func(t *testing.T) string {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "node_modules"), 0o755); err != nil {
				t.Fatal(err)
			}
			return dir
		}, "no-core"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			run := runScopeHelper(t, c.dir(t), []string{"src/a.ts"})
			f := run.frame(t)
			if run.exit == 0 || f.Error != c.code {
				t.Errorf("exit %d, frame %+v — want a non-zero exit with error %q\nstderr:\n%s", run.exit, f, c.code, run.stderr)
			}
			if f.Verdicts != nil {
				t.Errorf("an error frame carried verdicts %q", f.Verdicts)
			}
		})
	}
}

// strykerConfigNames is every name Stryker 9.6.1 accepts for its config file,
// spelled out so that a name missing from the helper's check fails its row.
var strykerConfigNames = []string{
	"stryker.conf.json", "stryker.conf.js", "stryker.conf.mjs", "stryker.conf.cjs",
	"stryker.config.json", "stryker.config.js", "stryker.config.mjs", "stryker.config.cjs",
	".stryker.conf.json", ".stryker.conf.js", ".stryker.conf.mjs", ".stryker.conf.cjs",
	".stryker.config.json", ".stryker.config.js", ".stryker.config.mjs", ".stryker.config.cjs",
}

// TestStrykerScopeHelperAcceptsEveryConfigName: a config under any name
// Stryker supports is a config, whether the installed core exports its list of
// names or the helper has to stand in its own.
func TestStrykerScopeHelperAcceptsEveryConfigName(t *testing.T) {
	fixture := requireScopeHelper(t)
	for _, name := range strykerConfigNames {
		body := `module.exports = { mutate: ["only/**"] };`
		switch filepath.Ext(name) {
		case ".json":
			body = `{"mutate": ["only/**"]}`
		case ".mjs":
			body = `export default { mutate: ["only/**"] };`
		}
		t.Run("installed core/"+name, func(t *testing.T) {
			// only/ is outside Stryker's defaults, so "mutate" for it proves the
			// file was read and not merely found.
			want := map[string]string{"only/a.ts": "mutate", "src/a.ts": "config"}
			dir := scopeProject(t, fixture, map[string]string{name: body})
			wantVerdicts(t, verdicts(t, dir, keysOf(want)), want)
		})
		t.Run("core without the list/"+name, func(t *testing.T) {
			dir := t.TempDir()
			fakeCore(t, dir, `["src/**"]`)
			writeScopeFiles(t, dir, map[string]string{name: body})
			want := map[string]string{"src/a.ts": "mutate"}
			wantVerdicts(t, verdicts(t, dir, keysOf(want)), want)
		})
	}
}

// TestStrykerScopeHelperAsksStrykerForItsConfigNames: the installed core's own
// list decides, so a name a later Stryker adds is a config without a dross
// release.
func TestStrykerScopeHelperAsksStrykerForItsConfigNames(t *testing.T) {
	requireScopeHelper(t)
	dir := t.TempDir()
	fakeCore(t, dir, `["src/**"]`)
	writeScopeFiles(t, dir, map[string]string{
		"node_modules/@stryker-mutator/core/dist/src/config/config-file-formats.js": `export const SUPPORTED_CONFIG_FILE_NAMES = ['stryker.later.ts'];`,
		"stryker.later.ts": ``,
	})
	want := map[string]string{"src/a.ts": "mutate"}
	wantVerdicts(t, verdicts(t, dir, keysOf(want)), want)
}

// TestStrykerDefaultConfigNameIsStrykers: the file the refusals tell the user
// to add is the one the installed Stryker calls its JSON default.
func TestStrykerDefaultConfigNameIsStrykers(t *testing.T) {
	fixture := requireE2E(t)
	b, err := os.ReadFile(filepath.Join(fixture, "node_modules", "@stryker-mutator", "core", "dist", "src", "config", "config-file-formats.js"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "JSON: '" + strykerDefaultConfigName + "'"; !strings.Contains(string(b), want) {
		t.Errorf("the installed Stryker's default JSON config name is not %q", strykerDefaultConfigName)
	}
}

// TestStrykerScopeHelperRefusesWithoutConfig: no config file is a refusal,
// never Stryker's defaults, and a `stryker` key in package.json is not a
// config but changes what the user is told.
func TestStrykerScopeHelperRefusesWithoutConfig(t *testing.T) {
	fixture := requireScopeHelper(t)
	files := []string{"src/a.ts"}
	for _, c := range []struct {
		name  string
		files map[string]string
		code  string
	}{
		{"no package.json", nil, "no-config"},
		{"package.json without the key", map[string]string{"package.json": `{"devDependencies": {"@stryker-mutator/core": "9.6.1"}, "scripts": {"stryker": "stryker run"}}`}, "no-config"},
		{"config in a subdirectory", map[string]string{"config/stryker.config.json": `{}`}, "no-config"},
		{"package.json with the key", map[string]string{"package.json": `{"stryker": {"mutate": ["src/**/*.ts"]}}`}, "no-config-package-key"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := runScopeHelper(t, scopeProject(t, fixture, c.files), files)
			f := run.frame(t)
			if run.exit != 2 || f.Error != c.code || f.Verdicts != nil {
				t.Fatalf("exit %d, frame %+v — want exit 2 with error %q and no verdicts\nstderr:\n%s", run.exit, f, c.code, run.stderr)
			}
			_, _, err := parseStrykerScope([]byte(run.stdout), files)
			wantNoConfigMessage(t, err, c.code == "no-config-package-key")
		})
	}
}

// TestStrykerLegReadsConfigOnlyFromItsWorkdir runs the real helper through
// RunRanges: Stryker looks for its config in its cwd alone, so a config at the
// repo root does not serve a leg whose Workdir is web/, and a leg whose every
// file lies outside that Workdir is held to the same question.
func TestStrykerLegReadsConfigOnlyFromItsWorkdir(t *testing.T) {
	fixture := requireScopeHelper(t)
	for _, c := range []struct {
		name, config, file string
		refused            bool
	}{
		{"config at the repo root", "stryker.config.json", "web/src/a.ts", true},
		{"config at the repo root, file outside the workdir", "stryker.config.json", "lib/x.ts", true},
		{"config in the workdir", "web/stryker.config.json", "web/src/a.ts", false},
		{"config in the workdir, file outside it", "web/stryker.config.json", "lib/x.ts", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			useRealScope(t)
			root := scopeProject(t, fixture, map[string]string{c.config: `{}`, "web/package.json": `{}`})
			s := &Stryker{ProjectRoot: root, Workdir: "web"}
			runs := realNodeTool(t, s, partReport(t, strings.TrimPrefix(c.file, "web/")))
			rep, err := s.RunRanges([]string{c.file}, nil)
			if !c.refused {
				if err != nil {
					t.Fatalf("RunRanges: %v", err)
				}
				onlyRun(t, *runs)
				return
			}
			wantNoConfigMessage(t, err, false)
			if rep != nil || len(*runs) != 0 {
				t.Errorf("a leg with no config reported %+v and launched stryker %d times", rep, len(*runs))
			}
		})
	}
}

// realNodeTool is partTool with the helper left real: a `node` spawn goes
// through the adapter's own command, and every other is the faked tool.
func realNodeTool(t *testing.T, s *Stryker, report []byte) *[][]string {
	t.Helper()
	runs := partTool(t, s, report)
	tool := strykerBuildCmd
	strykerBuildCmd = func(s *Stryker, args []string) *exec.Cmd {
		if args[0] == "node" {
			return s.buildCmd(args)
		}
		return tool(s, args)
	}
	return runs
}
