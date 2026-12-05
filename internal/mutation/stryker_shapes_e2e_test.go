package mutation

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// The route-shape proof, end to end: every routeShapes row — including the
// shapes no module zip may carry (*, ?, {}, !, @, |, spaces) — materialised as a
// real file in a throwaway project, handed to the REAL Stryker adapter with its
// colocated test in one run, through the real scope helper. A row that the
// escape mangles, or that the scope wrongly excludes, has no mutants and is
// named here; a glob that over-matches puts mutants on the decoy.
//
// The colocated tests are named *.spec.ts. dross classifies them as test files
// exactly as it would *.test.ts, and the copied vitest config, which runs only
// src/**/*.test.ts, never loads them: vite reads "?" in a module id as a query
// string, so a test file named after the q? row would break the initial test
// run. One sentinel *.test.ts gives Stryker the passing suite it requires. The
// shape sources are mutated whether or not a test covers them — a NoCoverage
// mutant is still a mutant reported against the file, which is what proves the
// escaped --mutate entry selected it.

// shapeDecoy sits beside the a*b/tally.ts row; a wildcard that over-matches
// would mutate it.
const shapeDecoy = "src/routes/aXb/tally.ts"

const shapeTSSource = `export function bump(n: number): number {
  return n > 0 ? n + 1 : 0;
}
`

const shapeSvelteSource = `<script lang="ts">
  let { n = 0 }: { n?: number } = $props();
  const label = n > 1 ? "many" : "one";
</script>

<p>{label}</p>
`

// shapeTestFor names the colocated test for a shape source.
func shapeTestFor(src string) string {
	if strings.HasSuffix(src, ".svelte") {
		return src + ".spec.ts"
	}
	return strings.TrimSuffix(src, path.Ext(src)) + ".spec.ts"
}

func TestSvelteKitPathsEveryShapeIsMutated(t *testing.T) {
	// requireSvelte, not requireE2E: the +page@(group).svelte row needs the
	// compiler, and a stale install should be named, not fail inside stryker.
	fixture := requireSvelte(t)
	useRealScope(t)

	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(fixture, "node_modules"), filepath.Join(dir, "node_modules")); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"package.json", "vitest.config.ts"} {
		b, err := os.ReadFile(filepath.Join(fixture, f))
		if err != nil {
			t.Fatal(err)
		}
		writeShapeFile(t, dir, f, string(b))
	}

	// The root-level leading-! row lives outside src/, so the config selects it
	// with the same escaped entry dross emits for it on the CLI.
	conf, err := json.Marshal(map[string]any{
		"packageManager":   "npm",
		"testRunner":       "vitest",
		"reporters":        []string{"json"},
		"coverageAnalysis": "perTest",
		"mutate":           []string{"src/**/*.{ts,svelte}", "!src/**/*.test.ts", escapeGlobMeta("!x.ts")},
		"jsonReporter":     map[string]string{"fileName": "reports/mutation/mutation.json"},
		// No test imports a shape source (see above), so vitest's related-file
		// lookup would find no tests and stryker would stop before reporting.
		"vitest": map[string]bool{"related": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeShapeFile(t, dir, "stryker.conf.json", string(conf))
	writeShapeFile(t, dir, "src/sentinel.test.ts", `import { expect, it } from "vitest";

it("gives stryker a passing suite", () => {
  expect(1 + 1).toBe(2);
});
`)
	writeShapeFile(t, dir, shapeDecoy, shapeTSSource)

	var files []string
	tests := map[string]bool{}
	for _, rs := range routeShapes {
		body := shapeTSSource
		if strings.HasSuffix(rs.path, ".svelte") {
			body = shapeSvelteSource
		}
		writeShapeFile(t, dir, rs.path, body)
		test := shapeTestFor(rs.path)
		writeShapeFile(t, dir, test, `import { it } from "vitest";

it("sits beside its source", () => {});
`)
		if !isStrykerTestFile(test) {
			t.Fatalf("%s is not classified as a test file — the shape proof would mutate it", test)
		}
		files = append(files, rs.path, test)
		tests[test] = true
	}

	s := &Stryker{ProjectRoot: dir}
	stderr, report, err := captureStderr(t, func() (*Report, error) { return s.Run(files) })
	if err != nil {
		t.Fatalf("the shape run failed: %v\nstderr:\n%s", err, stderr)
	}

	for _, rs := range routeShapes {
		st := report.Files[rs.path]
		if st.Killed+st.Survived+st.Timeout+st.Errors == 0 {
			t.Errorf("row %s: no mutants reported against %q — the shape was dropped between the escape and the tool (rows: %v)", rs.name, rs.path, keysOf(report.Files))
		}
	}
	if strings.Contains(stderr, "did not result in any files") {
		t.Errorf("stryker reports a --mutate entry that matched nothing:\n%s", stderr)
	}

	excludedAsTest := map[string]bool{}
	for _, e := range report.Excluded {
		if e.Reason == ExcludedTestFile {
			excludedAsTest[e.File] = true
		}
	}
	for test := range tests {
		if !excludedAsTest[test] {
			t.Errorf("%s is not in Report.Excluded as a test file (excluded: %v)", test, report.Excluded)
		}
		if _, mutated := report.Files[test]; mutated {
			t.Errorf("%s has a report row — a test file reached the tool", test)
		}
	}

	if st, ok := report.Files[shapeDecoy]; ok && st.Killed+st.Survived+st.Timeout+st.Errors > 0 {
		t.Errorf("the decoy %s has mutants %+v — an escaped wildcard over-matched", shapeDecoy, st)
	}
}

func writeShapeFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
