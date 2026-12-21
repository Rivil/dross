package mutation

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Rivil/dross/internal/pathfence"
)

// File scoping: how a gremlins leg is held to the files it was handed, and how
// it says which of those files its result covers.
//
// gremlins v0.6.0 takes a package and no file list. What it does take is
// --exclude-files, a regexp matched, unanchored, against each path relative to
// the package directory. RE2 has no lookahead, so "everything but a.go" cannot
// be written; the pattern names what to leave out instead.

// GremlinsScopedSuffix ends the report stem of a file-scoped step
// ("internal_cmd.scoped.json"). Such a report holds part of a package, and must
// never be read as a whole one. No whole-package stem can end this way:
// sanitizePkg leaves no dot in one.
const GremlinsScopedSuffix = ".scoped"

// scopePattern is one step's --exclude-files value, and how many files it
// names. The zero value is a whole-package step: no flag at all.
type scopePattern struct {
	regex string
	names int
}

// scopeExclusion builds the pattern that leaves files the only ones gremlins
// mutates in pkg.
//
// It names every .go file directly in the package that is not in files, and
// covers every subdirectory with one term: gremlins walks the directory tree
// rather than the Go package, and a subdirectory may exist only on the host,
// where an ignored one is never deleted. _test.go files are left unnamed,
// because gremlins skips them itself.
//
// A package directory that is gone names nothing. Collecting a detached run
// derives its steps again, possibly after the package was deleted here.
func scopeExclusion(projectRoot, pkg string, files []string) (scopePattern, error) {
	rel := filepath.Clean(filepath.FromSlash(pkg))
	if !filepath.IsLocal(rel) {
		return scopePattern{}, fmt.Errorf("scope gremlins to files: package %q is not inside the project", pkg)
	}
	entries, err := os.ReadDir(filepath.Join(projectRoot, rel))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return scopePattern{}, fmt.Errorf("scope gremlins to files: list %s: %w", pkg, unwrapStatErr(err))
	}
	keep := map[string]bool{}
	for _, f := range files {
		keep[path.Base(cleanRel(f))] = true
	}
	// Whatever kind of entry it is: gremlins judges by the name alone too.
	var terms []string
	for _, e := range entries {
		name := e.Name()
		if keep[name] || !isGoSource(name) {
			continue
		}
		if !utf8.ValidString(name) {
			return scopePattern{}, fmt.Errorf("scope gremlins to files: %s holds %q, which is not valid UTF-8, so no --exclude-files pattern can name it", pkg, name)
		}
		terms = append(terms, regexp.QuoteMeta(name))
	}
	names := len(terms)
	terms = append(terms, ".+/.+")
	return scopePattern{regex: "(?s)^(?:" + strings.Join(terms, "|") + ")$", names: names}, nil
}

// flags is the pattern as gremlins' argv carries it.
func (s scopePattern) flags() []string {
	if s.regex == "" {
		return nil
	}
	return []string{"--exclude-files", s.regex}
}

// redacted is argv with the pattern replaced by a count of the names in it. An
// invocation goes into errors that are persisted and printed, and a package of
// several hundred files would bury the cause under their names.
func (s scopePattern) redacted(argv []string) []string {
	if s.regex == "" {
		return argv
	}
	out := make([]string, len(argv))
	for i, a := range argv {
		if a == s.regex {
			a = fmt.Sprintf("<%d names>", s.names)
		}
		out[i] = a
	}
	return out
}

// cleanRel is a project-relative path in the one form files are compared in.
func cleanRel(file string) string { return filepath.ToSlash(filepath.Clean(file)) }

// isGoSource is gremlins' own test of a path: Go code that is not a test.
func isGoSource(name string) bool {
	return filepath.Ext(name) == ".go" && !strings.HasSuffix(name, "_test.go")
}

// mutableGoFiles keeps, in order and once each, the files gremlins can mutate:
// Go sources that are not tests and not in a directory the go tool ignores.
func mutableGoFiles(files []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range files {
		rel := cleanRel(f)
		if seen[rel] || !isGoSource(rel) || goIgnoredDir(path.Dir(rel)) {
			continue
		}
		seen[rel] = true
		out = append(out, f)
	}
	return out
}

// CountFileSites counts the mutant sites gremlins' default operators find in
// files, relative to projectRoot, and in nothing else: no sibling and no
// subpackage. Files gremlins never mutates are passed over, so a leg's whole
// file list can be handed in. File in each Site is relative to projectRoot.
//
// Like CountSites it is all or nothing: one file that cannot be read or parsed
// is an error naming it.
func CountFileSites(projectRoot string, files []string) (SiteCount, error) {
	out := SiteCount{PerOp: map[string]int{}}
	for _, f := range mutableGoFiles(files) {
		p, err := pathfence.Contain(projectRoot, "mutated file", f)
		if err != nil {
			return SiteCount{}, fmt.Errorf("count sites: %w", err)
		}
		src, err := pathfence.ReadFile(p)
		if err != nil {
			return SiteCount{}, fmt.Errorf("count sites in %s: %w", f, unwrapStatErr(err))
		}
		sites, err := fileSites(p.Rel(), src)
		if err != nil {
			return SiteCount{}, fmt.Errorf("count sites: %w", err)
		}
		for _, s := range sites {
			out.Positions = append(out.Positions, s)
			out.PerOp[s.Op]++
			out.Sites++
		}
	}
	sortSites(out.Positions)
	return out, nil
}

// voucher collects the files one Run or Collect cannot vouch for: handed to
// the leg, but with nothing in the result to say they were measured. An absent
// row alone does not say it, because a file with no mutants has none either.
type voucher struct {
	// predicted is the mutant sites each file holds, by cleanRel path. A file
	// missing from it could not be counted, and is never taken for an empty one.
	predicted   map[string]int
	notMeasured []string
}

// newVoucher takes the counts a result is judged by: PredictedSites when the
// caller set it, otherwise the sources as they are now. Run therefore calls it
// before it spawns anything.
func (g *Gremlins) newVoucher(steps []PackageStep) *voucher {
	v := &voucher{predicted: map[string]int{}}
	if g.PredictedSites != nil {
		for f, n := range g.PredictedSites {
			v.predicted[cleanRel(f)] = n
		}
		return v
	}
	for _, s := range steps {
		for _, f := range s.Files {
			c, err := CountFileSites(g.ProjectRoot, []string{f})
			if err != nil {
				// Dropped on purpose, and not printed: the count is only needed
				// if the run gives this file no result, and check then lists it
				// as not measured because it is missing here. Most uncounted
				// files never get that far, and the drain hands in one made-up
				// path per package, so a line for each would be noise.
				continue
			}
			v.predicted[cleanRel(f)] = c.Sites
		}
	}
	return v
}

// refuse records files as not measured, whatever they hold.
func (v *voucher) refuse(files []string) {
	v.notMeasured = append(v.notMeasured, files...)
}

// check records the files that hold mutants and have no result. measured names
// the ones that have one; nil when the package left no report at all.
func (v *voucher) check(files []string, measured map[string]bool) {
	for _, f := range files {
		n, counted := v.predicted[cleanRel(f)]
		if !measured[cleanRel(f)] && (!counted || n > 0) {
			v.notMeasured = append(v.notMeasured, f)
		}
	}
}

// merge adds one package's parsed report to dst, or leaves it out, reporting
// whether it was added. rep's paths must already be project-relative, and
// measured is that package's entry from parsePackageReport.
//
// A package whose mutants are all NOT COVERED is left out unless keepUncovered
// is set. Its survivors are then missing from dst, so the files they are in
// cannot be vouched for.
func (v *voucher) merge(dst, rep *Report, files []string, measured map[string]bool, keepUncovered bool) bool {
	if keepUncovered || hasCoverage(rep) {
		v.check(files, measured)
		mergeInto(dst, rep)
		return true
	}
	for _, f := range files {
		if _, lost := rep.Files[cleanRel(f)]; lost {
			v.refuse([]string{f})
		} else {
			v.check([]string{f}, measured)
		}
	}
	return false
}
