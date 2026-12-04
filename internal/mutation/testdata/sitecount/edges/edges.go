// Package edges holds the shapes where a syntactic site count could part ways
// with gremlins: string concatenation, unary minus beside binary minus, unary
// plus, negative literals, const arithmetic, switch-case conditions and
// increment/decrement — plus, in sibling files and directories, a subpackage, a
// testdata dir, a build-tagged file, a generated file and a nested module.
//
// Lines marked `// negative:` use only operators gremlins disables by default.
// The recorded report must hold no row on them.
package edges

// Prefix is const arithmetic: compiled away, still a gremlins site.
const Prefix = 1 + 2

// Concat is string `+`: syntactically the arithmetic token.
func Concat(name string) string {
	return "name: " + name
}

// Signs puts unary minus, binary minus, unary plus and a negative literal side
// by side.
func Signs(x, y int) (int, int, int) {
	a := x - -y
	b := +x
	c := -1
	return a, b, c
}

// Bump carries increment and decrement as statements.
func Bump(x int) int {
	x++
	x++
	x--
	return x
}

// Classify puts an ordering comparison in a switch-case condition.
func Classify(x int) string {
	switch {
	case x < 0:
		return "neg"
	case x == 0:
		return "zero"
	}
	return "pos"
}

// Negatives uses only operators gremlins disables by default.
func Negatives(x int, a, b bool) (int, bool, bool, int, int) {
	x += 1         // negative: INVERT_ASSIGNMENTS
	both := a && b // negative: INVERT_LOGICAL
	not := !a      // negative: no operator
	and := x & 3   // negative: INVERT_BITWISE
	inv := ^x      // negative: INVERT_BITWISE unary
	return x, both, not, and, inv
}
