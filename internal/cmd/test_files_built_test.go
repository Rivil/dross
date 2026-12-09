package cmd

import (
	"go/build"
	"io"
	"path"
	"reflect"
	"strings"
	"testing"
)

// Go reads a file name's trailing _GOOS / _GOARCH as a build constraint, so a
// test file named for what it tests can drop out of every build without a
// word: phase_complete_arm_test.go was a GOARCH=arm file, and its tests never
// compiled. The guard fails on any tracked *_test.go whose name alone keeps it
// out of the build on both platforms dross is developed and gated on.

// builtOn are the platforms a test file has to build on at least one of.
var builtOn = []struct{ goos, goarch string }{{"linux", "amd64"}, {"darwin", "arm64"}}

// nameExcludedTests returns the *_test.go paths whose file name keeps them
// out of the build on every builtOn platform. Only the name is judged: each
// file reads as a bare package clause, so a //go:build line in it is not.
// Files under testdata are never built and are skipped.
func nameExcludedTests(paths []string) []string {
	var out []string
	for _, p := range paths {
		if !strings.HasSuffix(p, "_test.go") || strings.Contains("/"+p, "/testdata/") {
			continue
		}
		built := false
		for _, pl := range builtOn {
			ctx := build.Default
			ctx.GOOS, ctx.GOARCH = pl.goos, pl.goarch
			ctx.OpenFile = func(string) (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("package x\n")), nil
			}
			if ok, err := ctx.MatchFile(path.Dir(p), path.Base(p)); err == nil && ok {
				built = true
				break
			}
		}
		if !built {
			out = append(out, p)
		}
	}
	return out
}

// TestTrackedTestFilesAreBuilt: no tracked test file is silently out of the
// build by its name.
func TestTrackedTestFilesAreBuilt(t *testing.T) {
	if bad := nameExcludedTests(selfScanFiles(t)); len(bad) > 0 {
		t.Errorf("tracked test files excluded by a GOOS/GOARCH file-name suffix on both linux/amd64 and darwin/arm64 — their tests never run; rename them: %v", bad)
	}
}

// TestNameExcludedTestsFixture: the guard names an _arm, a _windows and a
// _windows_amd64 test file, and passes a file built on one platform only,
// an arm-looking word that is not a suffix, a testdata fixture and a non-test
// file.
func TestNameExcludedTestsFixture(t *testing.T) {
	got := nameExcludedTests([]string{
		"internal/x/x_arm_test.go",
		"internal/x/x_windows_test.go",
		"internal/x/x_windows_amd64_test.go",
		"internal/x/x_test.go",
		"internal/x/x_armretry_test.go",
		"internal/x/x_linux_test.go",
		"internal/x/x_darwin_arm64_test.go",
		"internal/x/testdata/y_arm_test.go",
		"internal/x/x_windows.go",
	})
	want := []string{
		"internal/x/x_arm_test.go",
		"internal/x/x_windows_test.go",
		"internal/x/x_windows_amd64_test.go",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("nameExcludedTests = %v, want %v", got, want)
	}
}
