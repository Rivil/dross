package mutation

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"
)

// TestStringMinusIsNonViable is the proof behind the nonviable-string-concat
// survivor category. gremlins' ARITHMETIC_BASE swaps a binary `+` for `-`; on
// a string concatenation the swapped expression is not Go, so the mutant never
// compiles and no test can kill it. The original is checked too, so a fixture
// that fails to type-check for some other reason can't pass as the proof.
func TestStringMinusIsNonViable(t *testing.T) {
	const src = `package p

func f(s string) string { return s + "x" }
`
	if err := typeCheck(t, src); err != nil {
		t.Fatalf("the unmutated concatenation must type-check: %v", err)
	}

	mutated := strings.Replace(src, `s + "x"`, `s - "x"`, 1)
	if mutated == src {
		t.Fatal("fixture: the + to - swap did not apply")
	}
	err := typeCheck(t, mutated)
	if err == nil {
		t.Fatal("`string - string` type-checked: ARITHMETIC_BASE mutants on string concatenations would be viable, and the nonviable-string-concat acceptances no longer hold")
	}
	if !strings.Contains(err.Error(), "operator - not defined") {
		t.Errorf("the mutant was refused for some other reason than the operator: %v", err)
	}
}

// typeCheck parses and type-checks one file, returning the first type error.
func typeCheck(t *testing.T, src string) error {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	conf := types.Config{Importer: importer.Default()}
	_, err = conf.Check("p", fset, []*ast.File{file}, nil)
	return err
}
