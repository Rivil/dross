// Package parity exercises every gremlins operator enabled by default, each on
// a line the package's own tests cover. It is the oracle fixture behind the
// go/ast site counter: with nothing NOT COVERED, gremlins' mutants_total is
// the full site count, so the counter must equal it exactly.
//
// Kept free of switch-case conditions and const arithmetic on purpose: go-cover
// opens no block on either, so gremlins would report them NOT COVERED and
// mutants_total would stop counting every site.
package parity

// Arith carries one ARITHMETIC_BASE site per binary arithmetic token.
func Arith(a, b int) (int, int, int, int, int) {
	sum := a + b
	diff := a - b
	prod := a * b
	quot := a / b
	rem := a % b
	return sum, diff, prod, quot, rem
}

// Compare carries the four ordering comparisons (BOUNDARY and NEGATION each)
// and the two equality comparisons (NEGATION only).
func Compare(a, b int) []bool {
	return []bool{a < b, a <= b, a > b, a >= b, a == b, a != b}
}

// Step carries the INCREMENT_DECREMENT sites as plain statements, never a loop
// post statement: an inverted loop counter would run until the timeout.
func Step(x int) (int, int) {
	up := x
	up++
	down := x
	down--
	return up, down
}

// Negate carries the INVERT_NEGATIVES site.
func Negate(x int) int {
	return -x
}
