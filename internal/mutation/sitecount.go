package mutation

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Rivil/dross/internal/pathfence"
)

// The site counter predicts, before a gremlins leg dispatches, how many
// mutants gremlins will report for a package — from the source alone, without
// building or running anything.
//
// It mirrors gremlins v0.6.0's engine, as the oracle in testdata/sitecount
// proves (sitecount_oracle_test.go holds the oracle itself to the pinned
// release):
//
//   - The walk: every .go file under the package directory that is not a
//     _test.go — subpackages, testdata/, vendor/, nested modules, build-tagged
//     and generated files included. gremlins walks the directory tree, not the
//     Go package, and reports what it finds there.
//   - The nodes: assignment, binary, branch, inc/dec and unary operator tokens.
//   - The operators enabled by default, per token: + * / % → ARITHMETIC_BASE;
//     - → INVERT_NEGATIVES and ARITHMETIC_BASE (binary or unary alike);
//     < <= > >= → CONDITIONALS_BOUNDARY and CONDITIONALS_NEGATION;
//     == != → CONDITIONALS_NEGATION; ++ -- → INCREMENT_DECREMENT.
//
// A count is all or nothing: one file that fails to parse is an error naming
// it, never a partial count that would read as a smaller package.

// siteOps maps each token to the default-enabled operators gremlins applies
// to it, in gremlins' own order.
var siteOps = map[token.Token][]string{
	token.ADD: {"ARITHMETIC_BASE"},
	token.MUL: {"ARITHMETIC_BASE"},
	token.QUO: {"ARITHMETIC_BASE"},
	token.REM: {"ARITHMETIC_BASE"},
	token.SUB: {"INVERT_NEGATIVES", "ARITHMETIC_BASE"},
	token.LSS: {"CONDITIONALS_BOUNDARY", "CONDITIONALS_NEGATION"},
	token.LEQ: {"CONDITIONALS_BOUNDARY", "CONDITIONALS_NEGATION"},
	token.GTR: {"CONDITIONALS_BOUNDARY", "CONDITIONALS_NEGATION"},
	token.GEQ: {"CONDITIONALS_BOUNDARY", "CONDITIONALS_NEGATION"},
	token.EQL: {"CONDITIONALS_NEGATION"},
	token.NEQ: {"CONDITIONALS_NEGATION"},
	token.INC: {"INCREMENT_DECREMENT"},
	token.DEC: {"INCREMENT_DECREMENT"},
}

// Site is one predicted mutant. From CountSites, File is slash-relative to the
// package directory, as gremlins reports it; from SitesOnLine it is relative to
// the root that was passed in.
type Site struct {
	File   string
	Line   int
	Column int
	Op     string
}

// SiteCount is a package's predicted mutants.
type SiteCount struct {
	Sites     int
	PerOp     map[string]int
	Positions []Site
}

// CountSites counts the mutant sites gremlins' default operators find under
// pkg ("./internal/cmd", "."), relative to projectRoot.
func CountSites(projectRoot, pkg string) (SiteCount, error) {
	rel := filepath.Clean(filepath.FromSlash(pkg))
	if !filepath.IsLocal(rel) && rel != "." {
		return SiteCount{}, fmt.Errorf("count sites: package %q is not inside the project", pkg)
	}
	dir := filepath.Join(projectRoot, rel)
	out := SiteCount{PerOp: map[string]int{}}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(p) != ".go" || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fileRel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		sites, err := fileSites(filepath.ToSlash(filepath.Join(rel, fileRel)), src)
		if err != nil {
			return err
		}
		for _, s := range sites {
			s.File = filepath.ToSlash(fileRel)
			out.Positions = append(out.Positions, s)
			out.PerOp[s.Op]++
			out.Sites++
		}
		return nil
	})
	if err != nil {
		return SiteCount{}, fmt.Errorf("count sites in %s: %w", pkg, err)
	}
	sortSites(out.Positions)
	return out, nil
}

// SitesOnLine lists the mutant sites gremlins' default operators find on one
// line of file, relative to projectRoot, ordered by column and then operator.
//
// A file that escapes the root, cannot be read or does not parse is an error:
// an empty list means the line was looked at and holds no operator, never that
// nobody could look.
func SitesOnLine(projectRoot, file string, line int) ([]Site, error) {
	p, err := pathfence.Contain(projectRoot, "mutant file", file)
	if err != nil {
		return nil, fmt.Errorf("sites on %s: %w", PosLabel(file, line, 0), err)
	}
	src, err := pathfence.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("sites on %s: %w", PosLabel(file, line, 0), err)
	}
	all, err := fileSites(p.Rel(), src)
	if err != nil {
		return nil, fmt.Errorf("sites on %s: %w", PosLabel(file, line, 0), err)
	}
	var out []Site
	for _, s := range all {
		if s.Line == line {
			out = append(out, s)
		}
	}
	sortSites(out)
	return out, nil
}

// SourceSites lists the mutant sites gremlins' default operators find in src, the
// text of one Go file, in the order SitesOnLine has. It is for a file that is not
// on disk as it was measured. file is the name each Site gets.
func SourceSites(file string, src []byte) ([]Site, error) {
	sites, err := fileSites(file, src)
	if err != nil {
		return nil, fmt.Errorf("count sites: %w", err)
	}
	sortSites(sites)
	return sites, nil
}

// fileSites is the token rule every count here shares: every site in
// one file's source, in no promised order. name is the file's name in each Site
// and in a parse error.
func fileSites(name string, src []byte) ([]Site, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, parseErr(err)
	}
	var out []Site
	ast.Inspect(f, func(n ast.Node) bool {
		tok, pos, ok := operatorToken(n)
		if !ok {
			return true
		}
		at := fset.Position(pos)
		for _, op := range siteOps[tok] {
			out = append(out, Site{File: name, Line: at.Line, Column: at.Column, Op: op})
		}
		return true
	})
	return out, nil
}

// sortSites orders sites by file, line, column and operator.
func sortSites(sites []Site) {
	sort.Slice(sites, func(i, j int) bool {
		a, b := sites[i], sites[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Column != b.Column {
			return a.Column < b.Column
		}
		return a.Op < b.Op
	})
}

// operatorToken is the operator token of the node kinds gremlins inspects.
func operatorToken(n ast.Node) (token.Token, token.Pos, bool) {
	switch n := n.(type) {
	case *ast.AssignStmt:
		return n.Tok, n.TokPos, true
	case *ast.BinaryExpr:
		return n.Op, n.OpPos, true
	case *ast.BranchStmt:
		return n.Tok, n.TokPos, true
	case *ast.IncDecStmt:
		return n.Tok, n.TokPos, true
	case *ast.UnaryExpr:
		return n.Op, n.OpPos, true
	}
	return token.ILLEGAL, token.NoPos, false
}

// parseErr reduces a parse failure to its first error, as file:line: msg.
func parseErr(err error) error {
	var list scanner.ErrorList
	if errors.As(err, &list) && len(list) > 0 {
		e := list[0]
		return fmt.Errorf("%s:%d: %s", e.Pos.Filename, e.Pos.Line, e.Msg)
	}
	return err
}

// GremlinsPackages is the package list a gremlins leg over files mutates —
// the same derivation Run and DetachSteps use, so a pre-dispatch count names
// exactly the packages the leg will run.
func GremlinsPackages(files []string) []string {
	if len(files) == 0 {
		return nil
	}
	return packagesFromFilesFn(files)
}

// unwrapStatErr drops a PathError's absolute path, keeping what went wrong.
func unwrapStatErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// GremlinsConfigNames are the files gremlins v0.6.0 takes a project's config
// from, in the directory it is run in. Any of them can enable or disable
// operators, or leave files out of a run.
var GremlinsConfigNames = []string{".gremlins.yaml", ".gremlins.yml", ".gremlins.toml", ".gremlins.json", ".gremlins"}

// SiteCountConfigNote is the caveat to print when a project gremlins config
// exists: the counter assumes the default operator set, which that file may
// change. "" when there is none.
func SiteCountConfigNote(projectRoot string) string {
	for _, name := range GremlinsConfigNames {
		_, err := os.Stat(filepath.Join(projectRoot, name))
		switch {
		case err == nil:
			return "site count assumes gremlins default operators (" + name + " may change them)"
		case errors.Is(err, fs.ErrNotExist):
			continue
		default:
			// Unable to tell whether a config is there: keep the caveat
			// rather than read the failure as "no config".
			return "site count assumes gremlins default operators (cannot check " + name + ": " + unwrapStatErr(err).Error() + ")"
		}
	}
	return ""
}
