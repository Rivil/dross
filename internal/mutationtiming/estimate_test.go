package mutationtiming

import (
	"errors"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"
)

var epoch = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// at returns a sample timestamp n days after epoch.
func at(n int) time.Time { return epoch.Add(time.Duration(n) * 24 * time.Hour) }

// rated returns a sample whose rate is perMin mutants/min over a 10-minute run.
func rated(run string, day int, perMin float64, workers int) Sample {
	return Sample{Run: run, At: at(day), ElapsedSec: 600, Mutants: int(perMin * 10), Workers: workers}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestRateIsMedianOfLastFiveByTime(t *testing.T) {
	samples := []Sample{
		rated("r-0", 0, 1000, 0), // oldest: outside the window
		rated("r-1", 1, 10, 0),
		rated("r-2", 2, 10, 0),
		rated("r-3", 3, 12, 0),
		rated("r-4", 4, 8, 0),
		rated("r-5", 5, 10, 0),
	}
	if got := packageRate(lastValid(samples)); !near(got, 10) {
		t.Fatalf("rate = %v, want 10 (the 1000/min outlier is the oldest of six)", got)
	}
	shuffled := append([]Sample(nil), samples...)
	rand.New(rand.NewSource(7)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	if got := packageRate(lastValid(shuffled)); !near(got, 10) {
		t.Fatalf("shuffled rate = %v, want 10 — the window must follow At, not slice order", got)
	}

	cases := []struct {
		rates []float64
		want  float64
	}{
		{[]float64{10, 20}, 15},
		{[]float64{10, 10, 100}, 10},
	}
	for _, c := range cases {
		var ss []Sample
		for i, r := range c.rates {
			ss = append(ss, rated("r", i, r, 0))
		}
		if got := packageRate(lastValid(ss)); !near(got, c.want) {
			t.Errorf("rates %v → %v, want %v (median, not mean)", c.rates, got, c.want)
		}
	}
}

func TestInvalidSamplesAreNeverARate(t *testing.T) {
	h := History{"helicon": {Packages: map[string][]Sample{
		"./a": {
			{Run: "r-1", At: at(1), ElapsedSec: 0, Mutants: 50},
			{Run: "r-2", At: at(2), ElapsedSec: 120, Mutants: 0},
			{Run: "r-3", At: at(3), ElapsedSec: -5, Mutants: 50},
		},
		"./b": {rated("r-1", 1, 20, 0)},
	}}}
	b := EstimateGremlins("helicon", 0, []PackageSites{{Package: "./a", Sites: 40}}, h)
	if !b.HasETA {
		t.Fatal("no ETA, want the host-wide fallback")
	}
	if !strings.Contains(b.Basis, "host-wide rate, no history for ./a") {
		t.Errorf("basis %q, want the host-wide fallback for ./a", b.Basis)
	}
	if math.IsInf(b.Minutes, 0) || math.IsNaN(b.Minutes) || !near(b.Minutes, 2) {
		t.Errorf("minutes = %v, want 2 (40 sites at the pooled 20/min)", b.Minutes)
	}

	// A host whose only samples are invalid has no history at all.
	only := History{"helicon": {Packages: map[string][]Sample{"./a": h["helicon"].Packages["./a"]}}}
	if b := EstimateGremlins("helicon", 0, []PackageSites{{Package: "./a", Sites: 40}}, only); b.HasETA {
		t.Errorf("ETA from invalid samples only: %+v", b)
	}
}

func TestPooledFallbackIsTotalMutantsOverTotalMinutes(t *testing.T) {
	h := History{"helicon": {Packages: map[string][]Sample{
		"./a": {{Run: "r-1", At: at(1), ElapsedSec: 600, Mutants: 100}}, // 10/min
		"./b": {{Run: "r-1", At: at(1), ElapsedSec: 600, Mutants: 300}}, // 30/min
	}}}
	// Pooled = 400 mutants / 20 min = 20/min — not the mean of rates (also 20
	// here), so a second shape separates the two.
	b := EstimateGremlins("helicon", 0, []PackageSites{{Package: "./c", Sites: 200}}, h)
	if !near(b.Minutes, 10) {
		t.Fatalf("minutes = %v, want 10 (200 sites at 20/min)", b.Minutes)
	}
	h2 := History{"helicon": {Packages: map[string][]Sample{
		"./a": {{Run: "r-1", At: at(1), ElapsedSec: 600, Mutants: 100}},  // 10 min, 10/min
		"./b": {{Run: "r-1", At: at(1), ElapsedSec: 1200, Mutants: 500}}, // 20 min, 25/min
	}}}
	// Σ600/Σ30 = 20/min; the mean of rates would be 17.5.
	if b := EstimateGremlins("helicon", 0, []PackageSites{{Package: "./c", Sites: 200}}, h2); !near(b.Minutes, 10) {
		t.Fatalf("minutes = %v, want 10 (pooled Σmutants/Σminutes = 20/min)", b.Minutes)
	}
}

func TestFirstRunOnHostHasNoETA(t *testing.T) {
	h := History{"helicon": {Packages: map[string][]Sample{"./a": {rated("r-1", 1, 20, 0)}}}}
	b := EstimateGremlins("local", 0, []PackageSites{{Package: "./a", Sites: 40}}, h)
	if b.HasETA || b.ETAMinutes != 0 || b.Minutes != 0 {
		t.Fatalf("local borrowed helicon's history: %+v", b)
	}
	out := b.Render()
	if !strings.Contains(out, "no ETA - first run on local") {
		t.Errorf("render lacks the first-run line:\n%s", out)
	}
	if !strings.Contains(out, "./a  40 sites") || !strings.Contains(out, "total 40 sites") {
		t.Errorf("counts not rendered:\n%s", out)
	}
	if strings.Contains(out, "ETA ~") {
		t.Errorf("an ETA was rendered with no history:\n%s", out)
	}
}

func TestEveryRenderedETANamesItsBasis(t *testing.T) {
	h := History{"helicon": {Packages: map[string][]Sample{
		"./a": {rated("r-1", 1, 10, 6), rated("r-2", 2, 10, 6), rated("r-3", 3, 10, 6)},
		"./b": {rated("r-1", 1, 20, 6), rated("r-2", 2, 20, 6), rated("r-3", 3, 20, 6)},
	}}}
	scenarios := map[string][]PackageSites{
		"history":  {{Package: "./a", Sites: 100}, {Package: "./b", Sites: 100}},
		"fallback": {{Package: "./c", Sites: 100}},
		"mixed":    {{Package: "./a", Sites: 100}, {Package: "./c", Sites: 30}},
		"errored":  {{Package: "./a", Sites: 100}, {Package: "./d", Err: errors.New("d.go:3: syntax error")}},
	}
	for name, pkgs := range scenarios {
		out := EstimateGremlins("helicon", 8, pkgs, h).Render()
		saw := false
		for _, line := range strings.Split(out, "\n") {
			if !strings.Contains(line, "ETA ~") {
				continue
			}
			saw = true
			_, basis, ok := strings.Cut(line, "basis:")
			if !ok {
				t.Errorf("%s: ETA line has no basis: %q", name, line)
				continue
			}
			if !strings.Contains(basis, "helicon") {
				t.Errorf("%s: basis does not name the host: %q", name, line)
			}
			if !strings.Contains(basis, "per-package history") && !strings.Contains(basis, "host-wide rate") {
				t.Errorf("%s: basis does not name the rate source: %q", name, line)
			}
			if !strings.Contains(basis, "3 prior runs") {
				t.Errorf("%s: basis does not say 3 prior runs (r-1..r-3 over two packages, not 6 samples): %q", name, line)
			}
		}
		if !saw {
			t.Errorf("%s: no ETA line rendered:\n%s", name, out)
		}
	}
}

func TestRenderNeverPrintsETAWithoutBasis(t *testing.T) {
	b := Block{Host: "helicon", HasETA: true, Minutes: 12, ETAMinutes: 10, Basis: "",
		Lines: []PackageLine{{Package: "./a", Sites: 100}}, TotalSites: 100}
	if out := b.Render(); strings.Contains(out, "ETA ~") {
		t.Fatalf("ETA rendered with an empty basis:\n%s", out)
	}
	// A hand-built block with no ETA and no reason still says why.
	if out := (Block{Host: "helicon"}).Render(); !strings.Contains(out, "no ETA - first run on helicon") {
		t.Errorf("reasonless no-ETA block rendered:\n%s", out)
	}
}

func TestRenderGolden(t *testing.T) {
	h := History{"helicon": {Packages: map[string][]Sample{
		"./internal/cmd":     {rated("r-1", 1, 100, 8)},
		"./internal/changes": {rated("r-1", 1, 50, 8)},
	}}}
	b := EstimateGremlins("helicon", 8, []PackageSites{
		{Package: "./internal/cmd", Sites: 3000},
		{Package: "./internal/changes", Sites: 250},
		{Package: "./internal/empty", Sites: 0},
	}, h)
	want := "" +
		"  ./internal/cmd      3000 sites\n" +
		"  ./internal/changes  250 sites\n" +
		"  ./internal/empty    0 sites\n" +
		"total 3250 sites\n" +
		"ETA ~35m  basis: helicon, per-package history, 1 prior run\n"
	if got := b.Render(); got != want {
		t.Fatalf("render:\n%s\nwant:\n%s", got, want)
	}
}

func TestZeroSitePackageAddsNothing(t *testing.T) {
	h := History{"helicon": {Packages: map[string][]Sample{"./a": {rated("r-1", 1, 10, 0)}}}}
	with := EstimateGremlins("helicon", 0, []PackageSites{{Package: "./a", Sites: 100}, {Package: "./zero", Sites: 0}}, h)
	without := EstimateGremlins("helicon", 0, []PackageSites{{Package: "./a", Sites: 100}}, h)
	if !near(with.Minutes, without.Minutes) {
		t.Errorf("0-site package added time: %v vs %v", with.Minutes, without.Minutes)
	}
	if strings.Contains(with.Basis, "./zero") || strings.Contains(with.Basis, "host-wide") {
		t.Errorf("0-site package triggered a fallback note: %q", with.Basis)
	}
	if !strings.Contains(with.Render(), "./zero  0 sites") {
		t.Errorf("0-site package not rendered as 0 sites:\n%s", with.Render())
	}
}

func TestNothingToTimeHasNoETA(t *testing.T) {
	h := History{"helicon": {Packages: map[string][]Sample{"./a": {rated("r-1", 1, 10, 0)}}}}
	b := EstimateGremlins("helicon", 0, []PackageSites{
		{Package: "./zero", Sites: 0},
		{Package: "./broken", Err: errors.New("broken/x.go:1: expected 'package'")},
	}, h)
	if b.HasETA {
		t.Fatalf("ETA from no drawn samples: %+v", b)
	}
	out := b.Render()
	if strings.Contains(out, "ETA ~") || strings.Contains(out, "0 prior runs") {
		t.Errorf("rendered an ETA that rests on nothing:\n%s", out)
	}
	if !strings.Contains(out, "no ETA - no counted sites to time") {
		t.Errorf("render lacks the reason:\n%s", out)
	}
}

func TestTotalIsRoundedOnce(t *testing.T) {
	h := History{"helicon": {Packages: map[string][]Sample{
		"./a": {rated("r-1", 1, 10, 0)}, "./b": {rated("r-1", 1, 10, 0)}, "./c": {rated("r-1", 1, 10, 0)},
	}}}
	// 14 sites at 10/min = 1.4 min each; 4.2 total → ~5, not 3 × ~5.
	b := EstimateGremlins("helicon", 0, []PackageSites{
		{Package: "./a", Sites: 14}, {Package: "./b", Sites: 14}, {Package: "./c", Sites: 14},
	}, h)
	if b.ETAMinutes != 5 {
		t.Fatalf("ETA = %d, want 5 (Σ 4.2 rounded once)", b.ETAMinutes)
	}
	for in, want := range map[float64]int{7: 5, 8: 10, 12.4: 10, 12.6: 15, 1: 5, 2.4: 5, 0: 0, 100: 100} {
		if got := RoundETA(in); got != want {
			t.Errorf("RoundETA(%v) = %d, want %d", in, got, want)
		}
	}
}

func TestFormatMinutes(t *testing.T) {
	for in, want := range map[int]string{45: "45m", 100: "1h40m", 120: "2h", 65: "1h05m", 0: "0m"} {
		if got := FormatMinutes(in); got != want {
			t.Errorf("FormatMinutes(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestWorkerMismatchIsNamedNotScaled(t *testing.T) {
	mk := func(w int) History {
		return History{"helicon": {Packages: map[string][]Sample{"./a": {rated("r-1", 1, 10, w)}}}}
	}
	pkgs := []PackageSites{{Package: "./a", Sites: 100}}

	b := EstimateGremlins("helicon", 8, pkgs, mk(6))
	if !strings.Contains(b.Basis, "6 workers") || !strings.Contains(b.Basis, "this run 8") {
		t.Errorf("basis %q does not name both worker counts", b.Basis)
	}
	if !near(b.Minutes, 10) {
		t.Errorf("minutes = %v, want the unscaled 10", b.Minutes)
	}
	if b := EstimateGremlins("helicon", 8, pkgs, mk(8)); strings.Contains(b.Basis, "workers") {
		t.Errorf("equal workers mentioned: %q", b.Basis)
	}
	if b := EstimateGremlins("helicon", 8, pkgs, mk(0)); strings.Contains(b.Basis, "workers") {
		t.Errorf("unrecorded (0) workers compared: %q", b.Basis)
	}
}

func TestUncountedPackageIsExcluded(t *testing.T) {
	h := History{"helicon": {Packages: map[string][]Sample{"./a": {rated("r-1", 1, 10, 0)}}}}
	b := EstimateGremlins("helicon", 0, []PackageSites{
		{Package: "./a", Sites: 100},
		{Package: "./broken", Sites: 999, Err: errors.New("broken/x.go:4: expected ';'")},
	}, h)
	if b.TotalSites != 100 || !near(b.Minutes, 10) {
		t.Errorf("total %d / minutes %v include the uncounted package", b.TotalSites, b.Minutes)
	}
	if !strings.Contains(b.Basis, "excludes 1 uncounted package") {
		t.Errorf("basis %q does not say a package was excluded", b.Basis)
	}
	if !strings.Contains(b.Render(), "./broken  uncounted (broken/x.go:4") {
		t.Errorf("uncounted package not rendered with its error:\n%s", b.Render())
	}
}

func TestEstimateLeg(t *testing.T) {
	leg := func(day int, mins float64) LegSample {
		return LegSample{Run: "r", At: at(day), WallSec: mins * 60}
	}
	h := History{
		"helicon": {Legs: map[string][]LegSample{
			"stryker:web": {leg(1, 40), leg(2, 44), leg(3, 90), {Run: "r", At: at(4), WallSec: 0}},
			"stryker:api": {leg(1, 500)},
		}},
		"local": {Legs: map[string][]LegSample{"stryker:web": {leg(1, 500)}}},
	}
	e := EstimateLeg("helicon", "stryker:web", h)
	if !e.HasETA || e.ETAMinutes != 45 {
		t.Fatalf("leg = %+v, want ~45 (median 44 of 40/44/90)", e)
	}
	if e.Basis != "helicon, 3 prior legs, no site count" {
		t.Errorf("basis = %q", e.Basis)
	}
	if got := e.Render("stryker (web) on helicon"); got != "stryker (web) on helicon: ETA ~45m  basis: helicon, 3 prior legs, no site count\n" {
		t.Errorf("render = %q", got)
	}

	// Last five by time: an old outlier drops out of the window.
	many := History{"helicon": {Legs: map[string][]LegSample{"stryker:web": {
		leg(6, 10), leg(0, 900), leg(2, 10), leg(3, 10), leg(4, 10), leg(5, 10),
	}}}}
	if e := EstimateLeg("helicon", "stryker:web", many); e.ETAMinutes != 10 || e.Legs != 5 {
		t.Errorf("windowed leg = %+v, want ~10 over 5 legs", e)
	}

	none := EstimateLeg("helicon", "stryker-net:web", h)
	if none.HasETA {
		t.Fatalf("ETA from another key's history: %+v", none)
	}
	if got := none.Render("stryker-net (web) on helicon"); !strings.Contains(got, "no ETA") || strings.Contains(got, "ETA ~") {
		t.Errorf("render = %q", got)
	}
}
