package mutation

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"testing"
)

// TestStrykerTestFilePredicate pins the locked test_file_patterns union row by
// row: the basename shapes, Stryker's casing, the __tests__ directory, and the
// near-misses that are production code.
func TestStrykerTestFilePredicate(t *testing.T) {
	cases := []struct {
		file string
		want bool
	}{
		{"a.test.ts", true},
		{"a.spec.js", true},
		{"Widget.svelte.test.ts", true},
		{"x.test.svelte.ts", true},
		{"a.Test.tsx", true},
		{"a.Spec.mjs", true},
		{"x.test.cjs", true},
		{"src/__tests__/helper.ts", true},
		{"src/a/__tests__/b/c.ts", true},
		{"src/routes/[slug]/page.test.ts", true},

		{"test.ts", false},
		{"spec.ts", false},
		{"contest.ts", false},
		{"latest.svelte", false},
		{"testing.ts", false},
		{"a.spec-helper.ts", false},
		{"spec/helper.ts", false},
		{"src/tests/x.ts", false},
		{"src/__tests__x/a.ts", false},
		{"src/routes/[slug]/+page.ts", false},
		{"src/lib/__tests__.ts", false},
	}
	for _, c := range cases {
		if got := isStrykerTestFile(c.file); got != c.want {
			t.Errorf("isStrykerTestFile(%q) = %v, want %v", c.file, got, c.want)
		}
		reason, excluded := (&Stryker{}).StaticExclusion(c.file)
		if excluded != c.want || (excluded && reason != ExcludedTestFile) {
			t.Errorf("StaticExclusion(%q) = (%q, %v), want test-file exclusion %v", c.file, reason, excluded, c.want)
		}
	}
}

// TestStrykerStaticExcludesCommaPath: Stryker splits --mutate on ',' before
// matching, so a comma path is excluded with its own label — and only a
// comma path.
func TestStrykerStaticExcludesCommaPath(t *testing.T) {
	s := &Stryker{}
	if reason, ok := s.StaticExclusion("src/routes/a,b/+page.ts"); !ok || reason != ExcludedCommaPath {
		t.Errorf("StaticExclusion(comma path) = (%q, %v), want (%q, true)", reason, ok, ExcludedCommaPath)
	}
	if reason, ok := s.StaticExclusion("src/routes/ab/+page.ts"); ok {
		t.Errorf("StaticExclusion(src/routes/ab/+page.ts) excluded it as %q; it is ordinary source", reason)
	}
	// A comma test file is reported as the test file it is.
	if reason, ok := s.StaticExclusion("src/a,b.test.ts"); !ok || reason != ExcludedTestFile {
		t.Errorf("StaticExclusion(comma test file) = (%q, %v), want (%q, true)", reason, ok, ExcludedTestFile)
	}
}

// TestExclusionReasonLabelsAreFixed: the labels land in tests.json, so they
// are a closed set of dross-authored strings.
func TestExclusionReasonLabelsAreFixed(t *testing.T) {
	want := []ExclusionReason{
		"test file",
		"excluded by stryker config",
		"outside stryker default globs",
		"path contains a comma (stryker --mutate cannot express it)",
	}
	if got := ExclusionReasons(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ExclusionReasons() = %q, want exactly %q", got, want)
	}
	for _, r := range want {
		if !r.Valid() {
			t.Errorf("%q is a fixed label but Valid() says no", r)
		}
	}
	for _, r := range []ExclusionReason{"", "Test file", "skipped", "test file "} {
		if r.Valid() {
			t.Errorf("Valid(%q) = true; only the four fixed labels are valid", r)
		}
	}
}

// TestOnlyStrykerIsAStaticExcluder: exclusion is a Stryker-leg concern. A
// gremlins or Stryker.NET StaticExcluder would change those legs' candidate
// lists (c-6).
func TestOnlyStrykerIsAStaticExcluder(t *testing.T) {
	if _, ok := Adapter(&Stryker{}).(StaticExcluder); !ok {
		t.Error("*Stryker is not a StaticExcluder")
	}
	if _, ok := Adapter(&Gremlins{}).(StaticExcluder); ok {
		t.Error("*Gremlins satisfies StaticExcluder; its candidate list must not change")
	}
	if _, ok := Adapter(&StrykerNet{}).(StaticExcluder); ok {
		t.Error("*StrykerNet satisfies StaticExcluder; its candidate list must not change")
	}
}

// TestTestNamedFilesStillDispatchToTheirAdapters (c-6): exclusion lives in the
// leg and in verify, never in Supports — a test file is still its language's,
// so it is reported as excluded by the right leg rather than as unsupported.
func TestTestNamedFilesStillDispatchToTheirAdapters(t *testing.T) {
	if got := Supported(&Gremlins{}, []string{"foo_test.go"}); !reflect.DeepEqual(got, []string{"foo_test.go"}) {
		t.Errorf("Supported(gremlins, foo_test.go) = %q", got)
	}
	if got := Supported(&StrykerNet{}, []string{"Foo.Tests.cs"}); !reflect.DeepEqual(got, []string{"Foo.Tests.cs"}) {
		t.Errorf("Supported(stryker-net, Foo.Tests.cs) = %q", got)
	}
	adapters := []Adapter{&Gremlins{}, &Stryker{}, &StrykerNet{}}
	if got := Dispatch("src/a.test.ts", adapters); got == nil || got.Name() != "stryker" {
		t.Errorf("Dispatch(src/a.test.ts) = %v, want the stryker adapter", got)
	}
}

// strykerDefaultsScript replays Stryker's own default `mutate` globs over a
// probe list, exactly as ProjectReader.resolveFileDescriptions does: every
// file starts unmutated, patterns apply in order, a leading `!` unsets, and
// each glob is matched by FileMatcher with hidden files off.
const strykerDefaultsScript = `
import path from 'node:path';
import { pathToFileURL } from 'node:url';

const core = path.resolve('node_modules/@stryker-mutator/core');
const load = (rel) => import(pathToFileURL(path.join(core, rel)).href);
// The package entry first: entering the config/fs import cycle mid-way throws
// a TDZ ReferenceError in core 9.6.1 (see escape_oracle_e2e_test.go).
await load('dist/src/index.js');
const { defaultOptions, FileMatcher } = await load('dist/src/config/index.js');
const { IGNORE_PATTERN_CHARACTER } = await load('dist/src/fs/project-reader.js');

let input = '';
for await (const chunk of process.stdin) input += chunk;
const files = JSON.parse(input);

const mutate = new Map(files.map((f) => [f, false]));
for (const pattern of defaultOptions.mutate) {
  const negated = pattern.startsWith(IGNORE_PATTERN_CHARACTER);
  const matcher = new FileMatcher(negated ? pattern.substring(1) : pattern, false);
  for (const f of files) if (matcher.matches(f)) mutate.set(f, !negated);
}
process.stdout.write(JSON.stringify({ defaults: defaultOptions.mutate, mutate: files.map((f) => mutate.get(f)) }));
`

// TestStrykerTestFilesCoverStrykerDefaultNegations: everything Stryker's own
// defaults decline to mutate as test code, isStrykerTestFile classifies as a
// test file. Every probe sits under src/ or lib/ with an extension the
// defaults accept, so a default exclusion there is a test-code exclusion. A
// Stryker bump that widens its default negations reds this test instead of
// letting dross mutate what Stryker calls test code.
func TestStrykerTestFilesCoverStrykerDefaultNegations(t *testing.T) {
	root := requireE2E(t)
	if _, err := exec.LookPath("node"); err != nil {
		reason := "node is not on PATH — this test runs Stryker's own default globs under node"
		if os.Getenv("DROSS_REQUIRE_E2E") != "" {
			t.Fatalf("DROSS_REQUIRE_E2E is set but the end-to-end run cannot proceed: %s", reason)
		}
		t.Skip(reason)
	}

	dirs := []string{"src", "lib", "src/a", "src/__tests__", "src/a/__tests__/b", "lib/__tests__", "src/routes/[slug]"}
	bases := []string{
		"a.test.ts", "a.spec.ts", "a.Test.tsx", "a.Spec.mjs", "a.test.cjs", "a.spec.js",
		"a.SSpec.ts", "a.tTest.ts", "a.b.spec.ts", "W.svelte.test.ts", "x.test.svelte.ts",
		"a.spec.vue", "a.test.html", "a.test.svelte", "a.spec.mts", "a.spec.cts", "a.test.jsx",
		"x.ts", "test.ts", "spec.js", "contest.ts", "latest.svelte", "testing.ts",
		"a.spec-helper.ts", "+page.ts", "+page.svelte",
	}
	var probes []string
	for _, d := range dirs {
		for _, b := range bases {
			probes = append(probes, d+"/"+b)
		}
	}
	in, err := json.Marshal(probes)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("node", "--input-type=module", "-e", strykerDefaultsScript)
	cmd.Dir = root
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if err != nil {
		t.Fatalf("could not replay Stryker's default globs: %v\n%s", err, stderr.String())
	}
	var out struct {
		Defaults []string `json:"defaults"`
		Mutate   []bool   `json:"mutate"`
	}
	if err := json.Unmarshal(stdout, &out); err != nil {
		t.Fatalf("unparseable output: %v\n%s", err, stdout)
	}
	if len(out.Mutate) != len(probes) {
		t.Fatalf("got %d verdicts for %d probes", len(out.Mutate), len(probes))
	}

	excluded, mutated := 0, 0
	for i, f := range probes {
		if out.Mutate[i] {
			mutated++
			continue
		}
		excluded++
		if !isStrykerTestFile(f) {
			t.Errorf("Stryker's defaults %q exclude %s as test code, but isStrykerTestFile says it is production code — dross would mutate it", out.Defaults, f)
		}
	}
	// Both halves must be exercised, or the claim is vacuous: a defaults
	// read that excluded nothing (or everything) would pass every row.
	if excluded == 0 || mutated == 0 {
		t.Fatalf("Stryker's defaults %q excluded %d and mutated %d of %d probes — the probe set no longer separates test from production code", out.Defaults, excluded, mutated, len(probes))
	}
}
