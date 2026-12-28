package toolchain

import "testing"

func TestNodeRangeBounds(t *testing.T) {
	for _, tc := range []struct {
		text    string
		in, out []string
	}{
		{">=24 <25", []string{"24.0.0", "24.99.9"}, []string{"23.99.9", "25.0.0"}},
		{">= 24  < 25", []string{"24.0.0", "24.99.9"}, []string{"23.99.9", "25.0.0"}},
		{">=22.22.0", []string{"22.22.0", "22.22.1", "25.0.0"}, []string{"22.21.9"}},
		{"^22.3.0", []string{"22.3.0", "22.99.0"}, []string{"22.2.9", "23.0.0"}},
		{"~22.3", []string{"22.3.0", "22.3.99"}, []string{"22.2.99", "22.4.0"}},
		{"~22.3.4", []string{"22.3.4", "22.3.99"}, []string{"22.3.3", "22.4.0"}},
		{"~22", []string{"22.0.0", "22.99.0"}, []string{"21.99.0", "23.0.0"}},
		{"22.x", []string{"22.0.0", "22.99.9"}, []string{"21.99.9", "23.0.0"}},
		{"22.x.x", []string{"22.0.0", "22.99.9"}, []string{"21.99.9", "23.0.0"}},
		{"24", []string{"24.0.0", "24.99.9"}, []string{"23.99.9", "25.0.0"}},
		{"=v24.21.0", []string{"24.21.0", "v24.21.0"}, []string{"24.20.9", "24.21.1"}},
		{"20 || 22", []string{"20.0.0", "20.99.9", "22.0.0", "22.99.9"}, []string{"19.99.9", "21.0.0", "21.99.9", "23.0.0"}},
		{">=22 <23 || >=22.5 <25", []string{"22.0.0", "23.0.0", "24.9.0"}, []string{"21.99.9", "25.0.0"}},
		{"18 || >=22 <23 || >=22.5 <25", []string{"18.0.0", "22.0.0", "24.9.0"}, []string{"19.0.0", "21.99.9", "25.0.0"}},
		{"18 - 20", []string{"18.0.0", "19.5.0", "20.99.9"}, []string{"17.99.9", "21.0.0"}},
		{"18.2 - 20.1.3", []string{"18.2.0", "20.1.3"}, []string{"18.1.9", "20.1.4"}},
		{">22", []string{"23.0.0"}, []string{"22.99.9"}},
		{">22.3.4", []string{"22.3.5"}, []string{"22.3.4"}},
		{">=20 <=22", []string{"20.0.0", "22.99.9"}, []string{"19.99.9", "23.0.0"}},
		{">=20 <=22.3.4", []string{"22.3.4"}, []string{"22.3.5"}},
		{"^0.12.3", []string{"0.12.3", "0.12.9"}, []string{"0.12.2", "0.13.0"}},
		{"^0.0.3", []string{"0.0.3"}, []string{"0.0.2", "0.0.4"}},
		{"^0.0", []string{"0.0.0", "0.0.9"}, []string{"0.1.0"}},
	} {
		r, err := parseNodeRange(tc.text)
		if err != nil {
			t.Errorf("%q: %v", tc.text, err)
			continue
		}
		pin := Pin{Runtime: Node, nodes: r}
		for _, v := range tc.in {
			if !pin.Satisfies(v) {
				t.Errorf("%q refuses %s, want it allowed", tc.text, v)
			}
		}
		for _, v := range tc.out {
			if pin.Satisfies(v) {
				t.Errorf("%q allows %s, want it refused", tc.text, v)
			}
		}
	}
}

// TestNodeRangeRefusesWhatItCannotRead: a range dross misreads as "any" would
// install whatever is newest.
func TestNodeRangeRefusesWhatItCannotRead(t *testing.T) {
	for _, text := range []string{
		"", "latest", "node", "lts/*", ">=24, <25", ">=24.0.0-rc.1", "24.1.2.3", "=>24", "24 ||", "|| 24",
		">=24 foo", "24.", "024", "18 -20", "99999999999999999999", ">=25 <24", ">*",
	} {
		if r, err := parseNodeRange(text); err == nil {
			t.Errorf("%q parsed as %v, want an error", text, r)
		}
	}
}

func TestSatisfiesRefusesUnreadableNodeVersions(t *testing.T) {
	r, err := parseNodeRange("24")
	if err != nil {
		t.Fatal(err)
	}
	pin := Pin{Runtime: Node, nodes: r}
	for _, v := range []string{"", "24", "24.1", "24.1.0-nightly", "v24.1.0 x", "24.99999999999999999999.0"} {
		if pin.Satisfies(v) {
			t.Errorf("%q satisfies 24", v)
		}
	}
	if !pin.Satisfies("v24.1.0\n") {
		t.Error("node's own `v24.1.0` line does not satisfy 24")
	}
}

func TestNodeRangeSpansAreCanonical(t *testing.T) {
	r, err := parseNodeRange("24 || >=22 || 24.21.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(r) != 1 || r[0] != (span{triple{22, 0, 0}, noCeiling}) {
		t.Errorf("overlapping alternatives = %v, want one span from 22.0.0 up", r)
	}
	twice, err := parseNodeRange("24.21.0 || 24.21.0")
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := twice.single(); !ok || v.String() != "24.21.0" {
		t.Errorf("one release named twice: single = %v %v", v, ok)
	}
}
