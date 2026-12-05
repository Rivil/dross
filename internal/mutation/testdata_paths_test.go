package mutation

import (
	"io/fs"
	"path/filepath"
	"testing"

	"golang.org/x/mod/module"
)

// TestTestdataPathsAreModuleZipSafe: everything committed under testdata ships
// in the module zip, and a path the module system refuses (a *, ?, or other
// character module.CheckFilePath rejects) breaks `go get` of dross for every
// user. Route shapes like star* or q? are therefore materialised at test time
// (stryker_shapes_e2e_test.go), never committed; this test is what keeps it so.
func TestTestdataPathsAreModuleZipSafe(t *testing.T) {
	const root = "testdata"
	skip := map[string]bool{"node_modules": true, "reports": true, ".stryker-tmp": true}
	checked := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skip[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		// The path as it sits in the module zip.
		zipPath := "internal/mutation/" + filepath.ToSlash(p)
		if err := module.CheckFilePath(zipPath); err != nil {
			t.Errorf("%s cannot ship in a module zip: %v", zipPath, err)
		}
		checked++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("no testdata files found — the guard would be vacuous")
	}
}
