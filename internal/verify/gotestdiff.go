package verify

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

// TestChange is what an edit to a Go test file can do to mutants an earlier run
// already measured (locked go_test_change).
type TestChange int

const (
	// Edited: existing test code moved, changed or went away, or the change
	// could not be read. A mutant killed before may survive now.
	Edited TestChange = iota
	// AddedOnly: every existing declaration is untouched and the only new
	// code is plain functions and the imports they need. A new test can only
	// kill more.
	AddedOnly
)

func (c TestChange) String() string {
	if c == AddedOnly {
		return "added only"
	}
	return "edited"
}

// GoTestChange classifies the change from old to new of one Go test file. A nil
// side is an absent file: nil old is a new file, nil new a deleted one.
//
// The reading is strict, and anything in doubt is Edited. Existing
// declarations must appear in new byte for byte and in order, doc comments
// included, as must everything up to the package name (a build constraint lives
// there) and every comment that stands alone. New code may only be plain
// functions. An init, a TestMain, a package-level var, a method on an existing
// type or a blank import runs or applies without any new test calling it, so it
// can change what the existing tests do.
func GoTestChange(old, new []byte) TestChange {
	if new == nil {
		return Edited
	}
	after, ok := parseGoTest(new)
	if !ok {
		return Edited
	}
	if old == nil {
		if len(after.global) > 0 {
			return Edited
		}
		for _, d := range after.decls {
			if !d.plain {
				return Edited
			}
		}
		return addedImports(nil, after.imports)
	}
	before, ok := parseGoTest(old)
	if !ok || before.header != after.header || !slices.Equal(before.comments, after.comments) || !slices.Equal(before.global, after.global) {
		return Edited
	}
	known := map[string]bool{}
	for _, d := range before.decls {
		known[d.name] = true
	}
	next, added := 0, 0
	for _, d := range after.decls {
		switch {
		case next < len(before.decls) && d.text == before.decls[next].text:
			next++
		case d.plain && !known[d.name]:
			added++
		default:
			return Edited
		}
	}
	if next != len(before.decls) {
		return Edited
	}
	if added == 0 && len(after.imports) != len(before.imports) {
		return Edited // an import no new function can be the reason for
	}
	return addedImports(before.imports, after.imports)
}

// globalDirectives start the comments that act on more than the code below
// them: linkname and export change what the linker sees, and go:debug sets a
// runtime knob for the whole test binary.
var globalDirectives = []string{"//go:linkname", "//go:debug", "//export "}

// goTestFile is a test file cut into the parts GoTestChange compares.
type goTestFile struct {
	header   string // everything up to and including the package name
	imports  []goImport
	decls    []goDecl // every declaration but imports, in order
	comments []string // comments after the header and outside decls
	global   []string // directives that reach past this file, wherever they stand
}

type goImport struct{ name, path string }

type goDecl struct {
	text  string // doc comment to end, byte for byte
	name  string // a function's name, "" for anything else
	plain bool   // a function a new test file may add
}

func parseGoTest(src []byte) (goTestFile, bool) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return goTestFile{}, false
	}
	// Offsets come from the token.File: a //line comment moves the positions
	// a FileSet reports, never these.
	file := fset.File(f.Package)
	cut := func(from, to token.Pos) string {
		return string(src[file.Offset(from):file.Offset(to)])
	}
	out := goTestFile{header: string(src[:file.Offset(f.Name.End())])}
	type span struct{ from, to token.Pos }
	var spans []span
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			continue
		}
		from := d.Pos()
		var decl goDecl
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Doc != nil {
				from = d.Doc.Pos()
			}
			decl.name = d.Name.Name
			decl.plain = plainFunc(d)
		case *ast.GenDecl:
			if d.Doc != nil {
				from = d.Doc.Pos()
			}
		}
		decl.text = cut(from, d.End())
		out.decls = append(out.decls, decl)
		spans = append(spans, span{from, d.End()})
	}
	for _, s := range f.Imports {
		imp := goImport{path: s.Path.Value}
		if s.Name != nil {
			imp.name = s.Name.Name
		}
		out.imports = append(out.imports, imp)
	}
	for _, group := range f.Comments {
		for _, c := range group.List {
			for _, d := range globalDirectives {
				if strings.HasPrefix(c.Text, d) {
					out.global = append(out.global, c.Text)
				}
			}
			inside := c.Pos() < f.Name.End()
			for _, s := range spans {
				inside = inside || (c.Pos() >= s.from && c.End() <= s.to)
			}
			if !inside {
				out.comments = append(out.comments, c.Text)
			}
		}
	}
	return out, true
}

// plainFunc reports whether adding d leaves the code beside it alone: no
// receiver, nothing the test binary runs by itself, a body, and no predeclared
// name — a package-level `min` would replace the builtin in every file of the
// package.
func plainFunc(d *ast.FuncDecl) bool {
	if d.Recv != nil || d.Body == nil {
		return false
	}
	n := d.Name.Name
	return n != "init" && n != "TestMain" && types.Universe.Lookup(n) == nil
}

// addedImports is AddedOnly when after holds every import of before and the
// rest are ones a function calls by name. A blank import is there for its init,
// a dot import puts names into the file's scope, and "C" is cgo.
func addedImports(before, after []goImport) TestChange {
	left := map[goImport]int{}
	for _, i := range before {
		left[i]++
	}
	for _, i := range after {
		if left[i] > 0 {
			left[i]--
			continue
		}
		if i.name == "_" || i.name == "." || i.path == `"C"` {
			return Edited
		}
	}
	for _, n := range left {
		if n > 0 {
			return Edited
		}
	}
	return AddedOnly
}
