package survivor

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeReport puts body in a report file of its own.
func writeReport(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestReadRawReportRefusesUnreadablePayloads: a report that cannot be decoded,
// or is not there, is an error naming the file — never "no survivors".
func TestReadRawReportRefusesUnreadablePayloads(t *testing.T) {
	for _, body := range []string{`{not json`, `{"files":[{"file_name":"y.go","mutations":[{"line":"four"}]}]}`} {
		path := writeReport(t, body)
		got, err := ReadRawReport(path, "./internal")
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("payload %q: got %v, %v; want an error naming %s", body, got, err, path)
		}
	}
	if _, err := ReadRawReport(filepath.Join(t.TempDir(), "absent.json"), ""); err == nil {
		t.Error("a missing report read as no survivors")
	}
}

// TestReadRawReportCarriesEachMutantsOwnStatus: every survivor comes back with
// its own column and status, including two that share a line and differ only in
// column or only in operator. A row with no column reads as column 0, the
// package prefix is applied exactly once, and a testdata survivor is returned
// too, since the scope rule is the caller's.
func TestReadRawReportCarriesEachMutantsOwnStatus(t *testing.T) {
	path := writeReport(t, `{"go_module":"example.com/m","files":[`+
		`{"file_name":"y.go","mutations":[`+
		`{"type":"OP","status":"LIVED","line":4,"column":9},`+
		`{"type":"OP","status":"NOT COVERED","line":4,"column":21},`+
		`{"type":"OP2","status":"NOT COVERED","line":4,"column":9},`+
		`{"type":"OP","status":"KILLED","line":5,"column":3},`+
		`{"type":"OP","status":"NOT COVERED","line":6}]},`+
		`{"file_name":"internal/z.go","mutations":[{"type":"OP","status":"NOT COVERED","line":9,"column":2}]},`+
		`{"file_name":"testdata/f.go","mutations":[{"type":"OP","status":"LIVED","line":2,"column":1}]}]}`)
	got, err := ReadRawReport(path, "./internal")
	if err != nil {
		t.Fatal(err)
	}
	want := []RawMutant{
		{File: "internal/y.go", Line: 4, Column: 9, Op: "OP"},
		{File: "internal/y.go", Line: 4, Column: 21, Op: "OP", NotCovered: true},
		{File: "internal/y.go", Line: 4, Column: 9, Op: "OP2", NotCovered: true},
		{File: "internal/y.go", Line: 6, Op: "OP", NotCovered: true},
		{File: "internal/z.go", Line: 9, Column: 2, Op: "OP", NotCovered: true},
		{File: "internal/testdata/f.go", Line: 2, Column: 1, Op: "OP"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("survivors:\n got %+v\nwant %+v", got, want)
	}
}

// TestCoverageWithoutGoIsUnknown: with no `go` on PATH the coverage pass
// produces no profile, and no profile is unknown — never "not covered". A
// profile a previous run left at the old fixed temp path must not be read as
// this run's.
func TestCoverageWithoutGoIsUnknown(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	stale := "mode: set\nexample.com/m/y.go:4.1,5.1 1 0\n"
	if err := os.WriteFile(filepath.Join(tmp, "dross-drain-cover.out"), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	prof := RunCoverageProfile(t.TempDir(), []string{"./..."})
	if prof != nil {
		t.Fatalf("a coverage run with no toolchain produced a profile: %+v", prof)
	}
	if e := DeriveAt(t.TempDir(), "y.go", 4, 0, "OP", prof, true); e.Coverage != CoverageUnknown {
		t.Errorf("coverage with no profile = %q, want %q", e.Coverage, CoverageUnknown)
	}
}

// TestRealGoListDirsSurfacesFailures covers the REAL package-discovery closure.
// Every cmd drain test substitutes goListDirs wholesale, so the function that
// actually shells out to the toolchain had no coverage: a broken `go list` would
// have surfaced as an empty package set — a drain that reports nothing
// outstanding because it looked at nothing. Moved here from internal/cmd with
// GoListDirs itself.
func TestRealGoListDirsSurfacesFailures(t *testing.T) {
	t.Run("a directory with no Go module is an error", func(t *testing.T) {
		// Not a module: `go list ./...` exits non-zero.
		_, err := GoListDirs(t.TempDir())
		if err == nil {
			t.Fatal("GoListDirs over a non-module directory returned no error")
		}
		if !strings.Contains(err.Error(), "go list") {
			t.Errorf("err = %q, want the go list context", err)
		}
	})

	t.Run("this repo lists its packages", func(t *testing.T) {
		dirs, err := GoListDirs(repoRootFromHere(t))
		if err != nil {
			t.Fatalf("GoListDirs over the real repo: %v", err)
		}
		if len(dirs) < 20 {
			t.Fatalf("listed %d package dirs, want the whole repo — the blank-line filter or the split is wrong", len(dirs))
		}
		for _, d := range dirs {
			if strings.TrimSpace(d) == "" {
				t.Error("a blank line survived into the package list")
			}
		}
	})
}
