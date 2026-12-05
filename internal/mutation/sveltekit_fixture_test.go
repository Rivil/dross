package mutation

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// svelteKitFixtureDir is the SvelteKit-shaped sub-project inside the ts-project
// fixture. It runs with Workdir "sveltekit" on the parent's pinned toolchain.
const svelteKitFixtureDir = tsFixtureDir + "/sveltekit"

var (
	svelteKitParamDir = regexp.MustCompile(`^\[[^\]]+\]$`)
	svelteKitGroupDir = regexp.MustCompile(`^\([^)]+\)$`)
)

// svelteKitSources lists every file under the sub-project's src/, slash-
// separated and relative to the sub-project root.
func svelteKitSources(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(filepath.Join(svelteKitFixtureDir, "src"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(svelteKitFixtureDir, p)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestSvelteKitFixtureHasEveryShape: the fixture is only proof of c-4 while it
// still carries every path shape SvelteKit produces, a colocated
// *.svelte.test.ts, a config negation and a source that negation excludes.
// Deleting any of them, or leaving a route source untested, fails here rather
// than quietly weakening the e2e leg that runs it.
func TestSvelteKitFixtureHasEveryShape(t *testing.T) {
	files := svelteKitSources(t)
	has := map[string]bool{}
	for _, f := range files {
		base := path.Base(f)
		has[base] = true
		for _, seg := range strings.Split(path.Dir(f), "/") {
			if svelteKitParamDir.MatchString(seg) {
				has["[param] dir"] = true
			}
			if svelteKitGroupDir.MatchString(seg) {
				has["(group) dir"] = true
			}
		}
		if strings.HasSuffix(base, ".svelte.test.ts") && containsStr(files, strings.TrimSuffix(f, ".test.ts")) {
			has["*.svelte.test.ts beside its component"] = true
		}
		if strings.HasPrefix(f, "src/lib/generated/") && !isStrykerTestFile(f) {
			has["config-excluded source"] = true
		}
	}
	for _, shape := range []string{"[param] dir", "(group) dir", "+page.svelte", "+page.ts", "+page.server.ts", "*.svelte.test.ts beside its component", "config-excluded source"} {
		if !has[shape] {
			t.Errorf("the SvelteKit fixture has no %s", shape)
		}
	}

	var conf struct {
		Mutate []string `json:"mutate"`
	}
	readJSON(t, filepath.Join(svelteKitFixtureDir, "stryker.conf.json"), &conf)
	positive, negated := 0, 0
	for _, g := range conf.Mutate {
		if strings.HasPrefix(g, "!") {
			negated++
		} else {
			positive++
		}
	}
	if positive == 0 || negated == 0 {
		t.Errorf("stryker.conf.json mutate %q needs at least one positive and one ! entry", conf.Mutate)
	}
	if !containsStr(conf.Mutate, "!src/lib/generated/**") {
		t.Errorf("stryker.conf.json mutate %q no longer negates src/lib/generated/** — the config-excluded source is mutated", conf.Mutate)
	}

	// Every route source must be imported by a test beside it, or its mutants
	// survive for want of a test and the e2e leg proves nothing about paths.
	for _, f := range files {
		if isStrykerTestFile(f) || strings.HasPrefix(f, "src/lib/generated/") {
			continue
		}
		dir, base := path.Split(f)
		specs := []string{`"./` + base + `"`}
		if strings.HasSuffix(base, ".ts") {
			specs = append(specs, `"./`+strings.TrimSuffix(base, ".ts")+`"`)
		}
		imported := false
		for _, other := range files {
			if !isStrykerTestFile(other) || path.Dir(other)+"/" != dir {
				continue
			}
			body := readFileString(t, filepath.Join(svelteKitFixtureDir, filepath.FromSlash(other)))
			for _, s := range specs {
				if strings.Contains(body, "from "+s) {
					imported = true
				}
			}
		}
		if !imported {
			t.Errorf("%s has no colocated test that imports it", f)
		}
	}
}

// TestSvelteKitFixtureInheritsParentToolchain: with a package.json or a
// node_modules of its own, npm would treat the sub-project as its own package
// and npx would fetch an unpinned stryker instead of the parent's pin.
func TestSvelteKitFixtureInheritsParentToolchain(t *testing.T) {
	for _, own := range []string{"package.json", "node_modules", "package-lock.json"} {
		_, err := os.Lstat(filepath.Join(svelteKitFixtureDir, own))
		if err == nil {
			t.Errorf("%s/%s exists — the sub-project must inherit the parent's pinned toolchain", svelteKitFixtureDir, own)
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}
