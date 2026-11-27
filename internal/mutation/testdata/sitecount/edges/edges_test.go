package edges

import "testing"

// Operators here must never count: _test.go files are not mutated.
func TestSiteFixtureEdgesCovered(t *testing.T) {
	if Concat("a") != "name: a" {
		t.Error("Concat")
	}
	if a, b, c := Signs(3, 2); a != 3+2 || b != 3 || c != 0-1 {
		t.Error("Signs")
	}
	if Bump(1) != 2 {
		t.Error("Bump")
	}
	if Classify(-1) != "neg" || Classify(0) != "zero" || Classify(1) != "pos" {
		t.Error("Classify")
	}
	if x, both, not, and, inv := Negatives(1, true, false); x != 2 || both || not || and != 2 || inv != ^2 {
		t.Error("Negatives")
	}
}
