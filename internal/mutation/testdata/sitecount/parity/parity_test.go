package parity

import (
	"reflect"
	"testing"
)

func TestSiteFixtureParityArith(t *testing.T) {
	sum, diff, prod, quot, rem := Arith(7, 3)
	if sum != 10 || diff != 4 || prod != 21 || quot != 2 || rem != 1 {
		t.Fatalf("Arith(7, 3) = %d %d %d %d %d", sum, diff, prod, quot, rem)
	}
}

func TestSiteFixtureParityCompare(t *testing.T) {
	cases := []struct {
		a, b int
		want []bool
	}{
		{1, 2, []bool{true, true, false, false, false, true}},
		{2, 2, []bool{false, true, false, true, true, false}},
		{3, 2, []bool{false, false, true, true, false, true}},
	}
	for _, c := range cases {
		if got := Compare(c.a, c.b); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Compare(%d, %d) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestSiteFixtureParityStep(t *testing.T) {
	if up, down := Step(5); up != 6 || down != 4 {
		t.Fatalf("Step(5) = %d %d, want 6 4", up, down)
	}
}

func TestSiteFixtureParityNegate(t *testing.T) {
	if got := Negate(4); got != 4-8 {
		t.Fatalf("Negate(4) = %d", got)
	}
}
