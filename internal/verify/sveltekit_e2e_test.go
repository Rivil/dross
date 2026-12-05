package verify

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
)

// The SvelteKit verify leg, end to end (c-4): verify's own RunScoped and
// Skeleton, driving the REAL Stryker adapter and the real scope helper over the
// SvelteKit-shaped sub-project in the ts-project fixture, run with Workdir
// "sveltekit" on the parent's pinned toolchain. Every other layer of this
// phase is proven in isolation; this is the one test that fails if they stop
// agreeing on the path a real SvelteKit repo takes through verify.

// svelteKitFixture is the ts-project fixture, from this package's directory.
const svelteKitFixture = "../mutation/testdata/ts-project"

// svelteKitE2ESkipReason mirrors internal/mutation's e2eSkipReason (D-9): this
// package cannot import a _test.go helper, and a skip must still name the tool
// and how to get it. "" means the run can happen.
func svelteKitE2ESkipReason() string {
	if os.Getenv("DROSS_SKIP_E2E") != "" {
		return "DROSS_SKIP_E2E is set — skipping the end-to-end mutation run by request"
	}
	if _, err := exec.LookPath("npx"); err != nil {
		return "npx is not on PATH — the end-to-end Stryker run needs Node. Install Node 20+ (https://nodejs.org), then re-run this test"
	}
	if _, err := os.Stat(filepath.Join(svelteKitFixture, "node_modules", "svelte", "package.json")); err != nil {
		return "the fixture's dependencies are not installed — run `npm ci --ignore-scripts` in internal/mutation/testdata/ts-project (its devDependencies are pinned exactly, and are deliberately not vendored into the repo)"
	}
	return ""
}

// requireSvelteKitE2E skips with a named reason, or fails under
// DROSS_REQUIRE_E2E, and returns the fixture root.
func requireSvelteKitE2E(t *testing.T) string {
	t.Helper()
	if reason := svelteKitE2ESkipReason(); reason != "" {
		if os.Getenv("DROSS_REQUIRE_E2E") != "" {
			t.Fatalf("DROSS_REQUIRE_E2E is set but the end-to-end run cannot proceed: %s", reason)
		}
		t.Skip(reason)
	}
	root, err := filepath.Abs(svelteKitFixture)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

var (
	svelteKitRouteSources = []string{
		"sveltekit/src/routes/+page.svelte",
		"sveltekit/src/routes/[slug]/+page.ts",
		"sveltekit/src/routes/(marketing)/about/+page.server.ts",
	}
	svelteKitTests = []string{
		"sveltekit/src/routes/+page.svelte.test.ts",
		"sveltekit/src/routes/[slug]/page.test.ts",
		"sveltekit/src/routes/(marketing)/about/page.server.test.ts",
	}
	svelteKitGenerated = "sveltekit/src/lib/generated/schema.ts"
)

// runSvelteKitVerify runs verify over files as `dross verify` would: one
// Stryker adapter rooted at the fixture with the sub-project as its workdir.
func runSvelteKitVerify(t *testing.T, root string, files []string) (*Tests, *Verify) {
	t.Helper()
	s := &mutation.Stryker{ProjectRoot: root, Workdir: "sveltekit"}
	scope := NewScope(ScopeInput{Root: root, Recorded: files})
	tests, err := RunScoped("stryker-sveltekit-paths", files, []mutation.Adapter{s}, scope)
	if err != nil {
		t.Fatalf("RunScoped: %v", err)
	}
	return tests, Skeleton(tests, nil)
}

func skippedBy(tests *Tests) map[string]string {
	out := map[string]string{}
	for _, s := range tests.Skipped {
		out[s.File] = s.Reason
	}
	return out
}

// TestSvelteKitPathsVerifyLegEndToEnd: every route source is measured, no
// test file reaches the tool, and the config's negation holds.
func TestSvelteKitPathsVerifyLegEndToEnd(t *testing.T) {
	root := requireSvelteKitE2E(t)
	var files []string
	files = append(files, svelteKitRouteSources...)
	files = append(files, svelteKitTests...)
	files = append(files, svelteKitGenerated)

	tests, v := runSvelteKitVerify(t, root, files)

	if len(tests.Languages) != 1 {
		t.Fatalf("got %d legs %+v, want one typescript leg", len(tests.Languages), tests.Languages)
	}
	leg := tests.Languages[0]
	if leg.Error != "" || leg.Mutation == nil {
		t.Fatalf("the stryker leg failed: %q", leg.Error)
	}
	if leg.Name != "typescript" {
		t.Errorf("leg name %q, want typescript", leg.Name)
	}
	for _, src := range svelteKitRouteSources {
		st := leg.Mutation.Files[src]
		if st.Killed+st.Survived+st.Timeout+st.Errors == 0 {
			t.Errorf("%s has no mutants — the route source was dropped (report rows: %v)", src, reportRows(leg.Mutation))
		}
	}
	for _, f := range leg.Files {
		if strings.HasSuffix(f, ".test.ts") {
			t.Errorf("test file %s is on the leg", f)
		}
	}
	for f := range leg.Mutation.Files {
		if strings.HasSuffix(f, ".test.ts") {
			t.Errorf("test file %s has mutants", f)
		}
	}

	skipped := skippedBy(tests)
	for _, test := range svelteKitTests {
		if skipped[test] != string(mutation.ExcludedTestFile) {
			t.Errorf("%s skipped as %q, want %q", test, skipped[test], mutation.ExcludedTestFile)
		}
	}
	if skipped[svelteKitGenerated] != string(mutation.ExcludedByStrykerConfig) {
		t.Errorf("%s skipped as %q, want %q", svelteKitGenerated, skipped[svelteKitGenerated], mutation.ExcludedByStrykerConfig)
	}
	if v.Summary.MutationStatus != MutationMeasured {
		t.Errorf("status %q, want %q", v.Summary.MutationStatus, MutationMeasured)
	}
}

// TestSvelteKitPathsVerifyLegAllExcluded (c-5, against the real helper): a
// change set of only tests and the config-excluded file records no leg and
// never reads as a score.
func TestSvelteKitPathsVerifyLegAllExcluded(t *testing.T) {
	root := requireSvelteKitE2E(t)
	files := append(append([]string{}, svelteKitTests...), svelteKitGenerated)

	tests, v := runSvelteKitVerify(t, root, files)

	for _, l := range tests.Languages {
		if l.Tool == "stryker" {
			t.Errorf("a stryker leg was recorded for an all-excluded change set: %+v", l)
		}
	}
	if v.Summary.MutationStatus != MutationSkipped {
		t.Errorf("status %q, want %q", v.Summary.MutationStatus, MutationSkipped)
	}
	if v.Summary.MutationScore != 0 {
		t.Errorf("score %v, want 0", v.Summary.MutationScore)
	}
	skipped := skippedBy(tests)
	for _, f := range files {
		if skipped[f] == "" {
			t.Errorf("%s is not named in Skipped (skipped: %v)", f, skipped)
		}
	}
}

func reportRows(r *mutation.Report) []string {
	var out []string
	for f := range r.Files {
		out = append(out, f)
	}
	return out
}
