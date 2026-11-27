// Package mutationtiming estimates how long a mutation leg will take, from
// per-host throughput recorded by earlier runs, and states the basis of every
// estimate it prints.
//
// This file is the pure half: no I/O, no clock. Given the sites a run is about
// to mutate and the history recorded on the host it will run on, it returns a
// Block whose per-package lines, total, ETA and basis always travel together —
// an ETA is never produced without the basis that explains it.
package mutationtiming

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// rateWindow is how many of a key's newest valid samples feed its rate: enough
// that one contended run cannot swing the estimate, few enough to track a
// package that grows.
const rateWindow = 5

// Sample is one package's measured throughput in one gremlins run.
//
// These are in-memory types; the store owns their on-disk shape.
type Sample struct {
	Run        string
	At         time.Time
	ElapsedSec float64
	Mutants    int
	// Workers is the gremlins --workers value the run used; 0 when unknown.
	Workers int
}

// valid reports whether the sample can yield a rate. A zero or negative
// elapsed time or mutant count is a measurement that never happened, not a
// very fast or very slow package.
func (s Sample) valid() bool { return s.ElapsedSec > 0 && s.Mutants > 0 }

// LegSample is one whole Stryker leg's wall time.
type LegSample struct {
	Run     string
	At      time.Time
	WallSec float64
}

// HostHistory is everything recorded on one host: gremlins samples per
// package, and Stryker leg samples per "<tool>:<dir>" key.
type HostHistory struct {
	Packages map[string][]Sample
	Legs     map[string][]LegSample
}

// History is recorded throughput keyed by host. An estimate for one host
// reads only that host's entry: another machine's rate is wrong for this one.
type History map[string]HostHistory

// PackageSites is one package's go/ast mutant-site count, or the error that
// stopped it being counted.
type PackageSites struct {
	Package string
	Sites   int
	Err     error
}

// RateSource says where a package line's rate came from.
type RateSource int

const (
	// SourceNone: no rate was needed (0 sites, an uncounted package) or none
	// exists (a host with no history).
	SourceNone RateSource = iota
	// SourceHistory: the package's own samples on this host.
	SourceHistory
	// SourceHostWide: the host's pooled rate, for a package with no samples.
	SourceHostWide
)

// PackageLine is one package's share of the estimate.
type PackageLine struct {
	Package string
	Sites   int
	Err     error
	Minutes float64
	Source  RateSource
}

// Block is a gremlins leg's pre-dispatch estimate. Lines, total and ETA are
// built together so a caller can never print one without the others.
type Block struct {
	Host       string
	Workers    int
	Lines      []PackageLine
	TotalSites int
	// Minutes is the unrounded sum of every package line.
	Minutes float64
	// HasETA is false when the host has no usable history, or nothing in the
	// run needed timing: counts only, and NoETA says which.
	HasETA bool
	NoETA  string
	// ETAMinutes is Minutes rounded once to the nearest 5.
	ETAMinutes int
	Basis      string
}

// lastValid returns the newest rateWindow valid samples, oldest first.
func lastValid(samples []Sample) []Sample {
	var v []Sample
	for _, s := range samples {
		if s.valid() {
			v = append(v, s)
		}
	}
	sort.SliceStable(v, func(i, j int) bool { return v[i].At.Before(v[j].At) })
	if len(v) > rateWindow {
		v = v[len(v)-rateWindow:]
	}
	return v
}

func median(xs []float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// packageRate is the median mutants/min over samples (already windowed).
func packageRate(samples []Sample) float64 {
	rates := make([]float64, len(samples))
	for i, s := range samples {
		rates[i] = float64(s.Mutants) / (s.ElapsedSec / 60)
	}
	return median(rates)
}

// RoundETA rounds minutes once to the nearest 5. A non-zero estimate never
// rounds to nothing: under 2.5 minutes it reads ~5.
func RoundETA(minutes float64) int {
	if minutes <= 0 {
		return 0
	}
	r := int(math.Round(minutes/5) * 5)
	if r == 0 {
		return 5
	}
	return r
}

// FormatMinutes renders a rounded ETA: "45m", "1h40m", "2h".
func FormatMinutes(m int) string {
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	if m%60 == 0 {
		return fmt.Sprintf("%dh", m/60)
	}
	return fmt.Sprintf("%dh%02dm", m/60, m%60)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// EstimateGremlins estimates a gremlins leg on host, run with workers, over
// pkgs, from the history recorded on that host alone.
//
// A package's rate is the median mutants/min of its last 5 valid samples. A
// package with none uses the host's pooled rate (Σmutants / Σminutes over every
// recorded package's last 5 valid samples). A host with no valid samples at all
// gets counts and no ETA. Worker counts are named when they differ, never
// scaled.
func EstimateGremlins(host string, workers int, pkgs []PackageSites, h History) Block {
	b := Block{Host: host, Workers: workers}
	hh := h[host]

	// The pool: every recorded package's window on this host.
	var poolMutants, poolMinutes float64
	var poolSamples []Sample
	for _, samples := range hh.Packages {
		for _, s := range lastValid(samples) {
			poolMutants += float64(s.Mutants)
			poolMinutes += s.ElapsedSec / 60
			poolSamples = append(poolSamples, s)
		}
	}
	hasHistory := poolMinutes > 0

	used := map[string]bool{} // run ids drawn on
	var drawn []Sample
	draw := func(ss []Sample) {
		for _, s := range ss {
			drawn = append(drawn, s)
			used[s.Run] = true
		}
	}
	var fallbacks []string
	nHistory, uncounted := 0, 0
	pooledUsed := false

	for _, p := range pkgs {
		line := PackageLine{Package: p.Package, Sites: p.Sites, Err: p.Err}
		switch {
		case p.Err != nil:
			uncounted++
		case p.Sites == 0 || !hasHistory:
			// Nothing to time, or nothing to time it with.
		default:
			if own := lastValid(hh.Packages[p.Package]); len(own) > 0 {
				line.Minutes = float64(p.Sites) / packageRate(own)
				line.Source = SourceHistory
				nHistory++
				draw(own)
			} else {
				line.Minutes = float64(p.Sites) / (poolMutants / poolMinutes)
				line.Source = SourceHostWide
				fallbacks = append(fallbacks, p.Package)
				pooledUsed = true
			}
		}
		if p.Err == nil {
			b.TotalSites += p.Sites
		}
		b.Minutes += line.Minutes
		b.Lines = append(b.Lines, line)
	}
	if pooledUsed {
		draw(poolSamples)
	}

	if !hasHistory {
		b.Minutes = 0
		b.NoETA = "first run on " + host
		return b
	}
	if len(drawn) == 0 {
		// History exists, but every package was 0-site or uncounted: an
		// "ETA ~0m" here would rest on no sample at all.
		b.NoETA = "no counted sites to time"
		return b
	}
	b.HasETA = true
	b.ETAMinutes = RoundETA(b.Minutes)

	var source string
	fallbackNote := "host-wide rate, no history for " + strings.Join(fallbacks, ", ")
	switch {
	case len(fallbacks) == 0:
		source = "per-package history"
	case nHistory == 0:
		source = fallbackNote
	default:
		source = "per-package history + " + fallbackNote
	}
	basis := fmt.Sprintf("%s, %s, %s", host, source, plural(len(used), "prior run", "prior runs"))

	var extras []string
	if uncounted > 0 {
		extras = append(extras, "excludes "+plural(uncounted, "uncounted package", "uncounted packages"))
	}
	if m := workerMismatch(drawn, workers); m != "" {
		extras = append(extras, m)
	}
	if len(extras) > 0 {
		basis += "; " + strings.Join(extras, "; ")
	}
	b.Basis = basis
	return b
}

// workerMismatch names the history's worker counts when any differs from this
// run's. Samples that did not record a count are left out of the comparison.
func workerMismatch(samples []Sample, workers int) string {
	if workers <= 0 {
		return ""
	}
	seen := map[int]bool{}
	differs := false
	for _, s := range samples {
		if s.Workers <= 0 {
			continue
		}
		seen[s.Workers] = true
		if s.Workers != workers {
			differs = true
		}
	}
	if !differs {
		return ""
	}
	var counts []int
	for w := range seen {
		counts = append(counts, w)
	}
	sort.Ints(counts)
	ws := make([]string, len(counts))
	for i, w := range counts {
		ws[i] = fmt.Sprint(w)
	}
	return fmt.Sprintf("history at %s workers, this run %d (not scaled)", strings.Join(ws, "/"), workers)
}

// Render emits the block: one line per package, a total line, then either the
// ETA with its basis or the reason there is none. An ETA line is printed only
// when a basis exists to print beside it.
func (b Block) Render() string {
	var sb strings.Builder
	width := 0
	for _, l := range b.Lines {
		if len(l.Package) > width {
			width = len(l.Package)
		}
	}
	for _, l := range b.Lines {
		if l.Err != nil {
			fmt.Fprintf(&sb, "  %-*s  uncounted (%v)\n", width, l.Package, l.Err)
			continue
		}
		fmt.Fprintf(&sb, "  %-*s  %s\n", width, l.Package, plural(l.Sites, "site", "sites"))
	}
	fmt.Fprintf(&sb, "total %s\n", plural(b.TotalSites, "site", "sites"))
	switch {
	case !b.HasETA:
		reason := b.NoETA
		if reason == "" {
			reason = "first run on " + b.Host
		}
		fmt.Fprintf(&sb, "no ETA - %s\n", reason)
	case b.Basis == "":
		sb.WriteString("no ETA - no basis recorded\n")
	default:
		fmt.Fprintf(&sb, "ETA ~%s  basis: %s\n", FormatMinutes(b.ETAMinutes), b.Basis)
	}
	return sb.String()
}

// LegEstimate is a Stryker leg's duration-only estimate: Stryker mutants
// cannot be counted before a run, so it rests on recorded leg wall times.
type LegEstimate struct {
	Host       string
	Key        string
	HasETA     bool
	ETAMinutes int
	Legs       int
	Basis      string
}

// EstimateLeg estimates the leg keyed legKey ("<tool>:<dir>") on host as the
// median of its last 5 valid recorded wall times there.
func EstimateLeg(host, legKey string, h History) LegEstimate {
	e := LegEstimate{Host: host, Key: legKey}
	var v []LegSample
	for _, s := range h[host].Legs[legKey] {
		if s.WallSec > 0 {
			v = append(v, s)
		}
	}
	if len(v) == 0 {
		return e
	}
	sort.SliceStable(v, func(i, j int) bool { return v[i].At.Before(v[j].At) })
	if len(v) > rateWindow {
		v = v[len(v)-rateWindow:]
	}
	mins := make([]float64, len(v))
	for i, s := range v {
		mins[i] = s.WallSec / 60
	}
	e.HasETA = true
	e.Legs = len(v)
	e.ETAMinutes = RoundETA(median(mins))
	e.Basis = fmt.Sprintf("%s, %s, no site count", host, plural(len(v), "prior leg", "prior legs"))
	return e
}

// Render emits the leg's one line under label (e.g. "stryker (web) on helicon").
func (e LegEstimate) Render(label string) string {
	if !e.HasETA || e.Basis == "" {
		return fmt.Sprintf("%s: no ETA - no recorded legs on %s\n", label, e.Host)
	}
	return fmt.Sprintf("%s: ETA ~%s  basis: %s\n", label, FormatMinutes(e.ETAMinutes), e.Basis)
}
