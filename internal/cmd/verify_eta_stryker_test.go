package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/mutationtiming"
	"github.com/Rivil/dross/internal/remote"
	"github.com/Rivil/dross/internal/verify"
)

// strykerHelicon is the host every helicon-bound Stryker adapter here points at.
var strykerHelicon = &remote.Target{Host: "helicon", Workdir: "/var/lib/buildcache/src/x", Cores: 12}

// strykerLegHistory is host → key → wall times in minutes, oldest first, a
// minute apart.
func strykerLegHistory(legs map[string]map[string][]float64) mutationtiming.History {
	h := mutationtiming.History{}
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for host, keys := range legs {
		hh := mutationtiming.HostHistory{Legs: map[string][]mutationtiming.LegSample{}}
		for key, mins := range keys {
			for i, m := range mins {
				hh.Legs[key] = append(hh.Legs[key], mutationtiming.LegSample{
					Run: "r-" + key + "-" + string(rune('a'+i)), At: base.Add(time.Duration(i) * time.Minute), WallSec: m * 60,
				})
			}
		}
		h[host] = hh
	}
	return h
}

// strykerTimingRepo is a bare git repo the timing store can be written into.
func strykerTimingRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitInit(t, dir, "git@github.com:example/x.git")
	return dir
}

// strykerLegsRecorded is every leg sample in the store at dir, by host and key.
func strykerLegsRecorded(t *testing.T, dir string) map[string]map[string][]mutationtiming.LegSample {
	t.Helper()
	h, cond := mutationtiming.Load(dir)
	if n := cond.Note(); n != "" {
		t.Fatalf("store at %s: %s", dir, n)
	}
	out := map[string]map[string][]mutationtiming.LegSample{}
	for host, hh := range h {
		for key, ss := range hh.Legs {
			if len(ss) == 0 {
				continue
			}
			if out[host] == nil {
				out[host] = map[string][]mutationtiming.LegSample{}
			}
			out[host][key] = ss
		}
	}
	return out
}

// TestStrykerETAFromThreePriorLegs is c-11's estimate: three recorded legs for
// helicon / stryker:web read back as a duration-only line with its basis, and
// a leg with nothing recorded says "no ETA" rather than inventing a figure.
func TestStrykerETAFromThreePriorLegs(t *testing.T) {
	web := &mutation.Stryker{Remote: strykerHelicon, Workdir: "web"}
	h := strykerLegHistory(map[string]map[string][]float64{
		"helicon": {"stryker:web": {40, 50, 45}},
	})
	want := "stryker (web) on helicon: ETA ~45m  basis: helicon, 3 prior legs, no site count\n"
	if got := strykerETALine(web, h); got != want {
		t.Errorf("line with 3 prior legs = %q, want %q", got, want)
	}
	got := strykerETALine(web, mutationtiming.History{})
	if !strings.HasPrefix(got, "stryker (web) on helicon: no ETA") || strings.Contains(got, "ETA ~") {
		t.Errorf("line with no recorded legs = %q, want a \"no ETA\" line", got)
	}
}

// TestStrykerETAReadsOnlyItsOwnKeyAndHost: another project dir's legs on the
// same host, and the same dir's legs on another host, are both a different
// leg's time — neither is borrowed for stryker:web on helicon.
func TestStrykerETAReadsOnlyItsOwnKeyAndHost(t *testing.T) {
	web := &mutation.Stryker{Remote: strykerHelicon, Workdir: "web"}
	h := strykerLegHistory(map[string]map[string][]float64{
		"helicon": {"stryker:api": {30, 30, 30}},
		"barrow":  {"stryker:web": {90, 90, 90}},
	})
	got := strykerETALine(web, h)
	if !strings.Contains(got, "no ETA") || strings.Contains(got, "ETA ~") {
		t.Errorf("stryker:web on helicon borrowed another leg's history: %q", got)
	}
}

// TestStrykerLegDirKey pins the key's dir half: the repo root and an adapter
// with no Workdir are ".", and a Workdir is normalised so "./web/" and "web"
// are the same leg.
func TestStrykerLegDirKey(t *testing.T) {
	for _, tc := range []struct {
		a    mutation.Adapter
		want string
	}{
		{&mutation.Stryker{}, "stryker:."},
		{&mutation.Stryker{Workdir: "./web/"}, "stryker:web"},
		{&mutation.StrykerNet{Workdir: "src"}, "stryker-net:src"},
		{&etaStrykerLeg{}, "stryker:."},
	} {
		if got := strykerLegKey(tc.a); got != tc.want {
			t.Errorf("strykerLegKey(%T %+v) = %q, want %q", tc.a, tc.a, got, tc.want)
		}
	}
}

// TestStrykerNetKeyedApartFromStryker: a Stryker.NET leg and a Stryker leg in
// the same dir are two legs — each is recorded under its own key, and one's
// history never estimates the other.
func TestStrykerNetKeyedApartFromStryker(t *testing.T) {
	js := &mutation.Stryker{Remote: strykerHelicon, Workdir: "web"}
	net := &mutation.StrykerNet{Remote: strykerHelicon, Workdir: "web"}
	if strykerLegKey(js) == strykerLegKey(net) {
		t.Fatalf("stryker and stryker-net share the key %q", strykerLegKey(js))
	}

	h := strykerLegHistory(map[string]map[string][]float64{
		"helicon": {"stryker:web": {45, 45, 45}},
	})
	if got := strykerETALine(net, h); !strings.Contains(got, "no ETA") {
		t.Errorf("stryker-net read stryker's history: %q", got)
	}

	dir := strykerTimingRepo(t)
	recordStrykerLegs(dir, []mutation.Adapter{js, net}, &verify.Tests{Languages: []verify.LanguageRun{
		{Tool: "stryker", Wall: 45 * time.Minute},
		{Tool: "stryker-net", Wall: 10 * time.Minute},
	}})
	got := strykerLegsRecorded(t, dir)["helicon"]
	if n := len(got["stryker:web"]); n != 1 || got["stryker:web"][0].WallSec != 2700 {
		t.Errorf("stryker:web = %+v, want one 2700 s sample", got["stryker:web"])
	}
	if n := len(got["stryker-net:web"]); n != 1 || got["stryker-net:web"][0].WallSec != 600 {
		t.Errorf("stryker-net:web = %+v, want one 600 s sample", got["stryker-net:web"])
	}
}

// TestStrykerLegWall45mRecordsOneSample: a finished 45-minute leg on helicon in
// web is one LegSample of 2700 s under helicon / stryker:web, and nothing else.
func TestStrykerLegWall45mRecordsOneSample(t *testing.T) {
	dir := strykerTimingRepo(t)
	web := &mutation.Stryker{Remote: strykerHelicon, Workdir: "web"}
	recordStrykerLegs(dir, []mutation.Adapter{web}, &verify.Tests{Languages: []verify.LanguageRun{
		{Tool: "stryker", Wall: 45 * time.Minute},
	}})
	got := strykerLegsRecorded(t, dir)
	if len(got) != 1 || len(got["helicon"]) != 1 {
		t.Fatalf("recorded %+v, want exactly helicon / stryker:web", got)
	}
	ss := got["helicon"]["stryker:web"]
	if len(ss) != 1 {
		t.Fatalf("helicon / stryker:web = %+v, want one sample", ss)
	}
	if ss[0].WallSec != 2700 || ss[0].Run == "" || ss[0].At.IsZero() {
		t.Errorf("sample = %+v, want 2700 s with a run id and a time", ss[0])
	}
}

// TestStrykerLegNotRecordedWhenFailedOrReused: a leg that failed, a leg that
// reused a report, and a leg with no wall time are none of them a leg time —
// even when a Wall is somehow carried, nothing reaches the store.
func TestStrykerLegNotRecordedWhenFailedOrReused(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    *mutation.Stryker
		leg  verify.LanguageRun
	}{
		{"error set", &mutation.Stryker{Remote: strykerHelicon, Workdir: "web"},
			verify.LanguageRun{Tool: "stryker", Wall: 45 * time.Minute, Error: "stryker exited 1"}},
		{"reused report", &mutation.Stryker{Remote: strykerHelicon, Workdir: "web", ReuseReport: true},
			verify.LanguageRun{Tool: "stryker", Wall: 45 * time.Minute}},
		{"no wall", &mutation.Stryker{Remote: strykerHelicon, Workdir: "web"},
			verify.LanguageRun{Tool: "stryker"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := strykerTimingRepo(t)
			recordStrykerLegs(dir, []mutation.Adapter{tc.a}, &verify.Tests{Languages: []verify.LanguageRun{tc.leg}})
			if got := strykerLegsRecorded(t, dir); len(got) != 0 {
				t.Errorf("recorded %+v for a leg that measured nothing", got)
			}
		})
	}
}

// TestStrykerETALineSaysReusedReport: under --reuse-report the leg launches
// nothing, so its line says it reuses a report and states no ETA, whatever
// the history holds.
func TestStrykerETALineSaysReusedReport(t *testing.T) {
	web := &mutation.Stryker{Remote: strykerHelicon, Workdir: "web", ReuseReport: true}
	h := strykerLegHistory(map[string]map[string][]float64{
		"helicon": {"stryker:web": {45, 45, 45}},
	})
	got := strykerETALine(web, h)
	if !strings.HasPrefix(got, "stryker (web) on helicon: ") || !strings.Contains(got, "reuses the report") {
		t.Errorf("reused-report line = %q, want it to say it reuses a report", got)
	}
	if strings.Contains(got, "ETA ~") {
		t.Errorf("reused-report line states an ETA: %q", got)
	}
}

// etaStrykerLeg is a stryker-named leg that runs nothing: it snapshots the
// output printed before it was entered, kills one mutant per file, and reports
// a 45-minute wall time.
type etaStrykerLeg struct {
	output func() string
	ran    bool
	before string
}

func (l *etaStrykerLeg) Name() string              { return "stryker" }
func (l *etaStrykerLeg) Supports(file string) bool { return strings.HasSuffix(file, ".ts") }
func (l *etaStrykerLeg) LegWall() (time.Duration, bool) {
	return 45 * time.Minute, l.ran
}
func (l *etaStrykerLeg) Run(files []string) (*mutation.Report, error) {
	l.ran = true
	l.before = l.output()
	rep := &mutation.Report{Tool: "stryker", Files: map[string]mutation.FileStat{}}
	for _, f := range files {
		rep.Files[f] = mutation.FileStat{Killed: 1}
		rep.Killed++
	}
	rep.Score = 1
	return rep, nil
}

// TestStrykerETAPrintedBeforeLegRunAndRecordedAfter drives an attached
// `dross verify` over a phase that edits a .ts file: the leg's ETA line is
// already out when the leg is entered, and once the run returns its wall time
// is the leg's next sample.
func TestStrykerETAPrintedBeforeLegRunAndRecordedAfter(t *testing.T) {
	const id = "strykereta"
	dir := scopedVerifyRepo(t, id)
	phaseSpec(t, id)
	writeScopeFile(t, dir, "a.ts", "export const a = 1 > 0;\n")
	mustGit(t, dir, "add", "a.ts")
	mustGit(t, dir, "commit", "-qm", "phase adds a.ts")
	if err := runCmd(t, Changes(), "record", id, "t-1", "--files", "a.ts"); err != nil {
		t.Fatal(err)
	}
	mustSetBase(t, id, "base")
	for i, m := range []float64{40, 50, 45} {
		if n := mutationtiming.RecordLeg(dir, "local", "stryker:.", mutationtiming.LegSample{
			Run: "r-" + string(rune('a'+i)), At: time.Now().UTC().Add(time.Duration(i-3) * time.Hour), WallSec: m * 60,
		}); n != "" {
			t.Fatalf("seed: %s", n)
		}
	}

	output := etaStdout(t)
	leg := &etaStrykerLeg{output: output}
	etaUseAdapters(t, mutationTuning{}, leg)
	if err := runCmd(t, Verify(), id); err != nil {
		t.Fatalf("verify: %v\n%s", err, output())
	}
	if !leg.ran {
		t.Fatal("the stryker leg never ran")
	}
	want := "stryker (.) on local: ETA ~45m  basis: local, 3 prior legs, no site count\n"
	if !strings.Contains(leg.before, want) {
		t.Errorf("%q was not printed before the leg ran; output then:\n%s", want, leg.before)
	}

	ss := strykerLegsRecorded(t, dir)["local"]["stryker:."]
	if len(ss) != 4 {
		t.Fatalf("local / stryker:. holds %d samples after the run, want the 3 seeded + 1", len(ss))
	}
	if last := ss[len(ss)-1]; last.WallSec != 2700 {
		t.Errorf("newest sample = %+v, want the run's 2700 s", last)
	}
}

// TestStrykerETASkipsAllTestLeg: a change set the Stryker leg excludes from
// its path alone — test files, a comma path — launches no leg, so it announces
// no ETA. One ordinary source file beside them brings the leg (and its line)
// back.
func TestStrykerETASkipsAllTestLeg(t *testing.T) {
	adapters := []mutation.Adapter{&mutation.Stryker{}}
	excluded := []string{
		"src/a.test.ts",
		"src/b.spec.js",
		"src/routes/+page.svelte.test.ts",
		"src/__tests__/helper.ts",
		"src/routes/a,b/+page.ts",
	}
	if legs := strykerLegs(excluded, adapters); len(legs) != 0 {
		t.Errorf("strykerLegs over an all-excluded change set = %v, want no leg", legs)
	}
	out := captureStdout(t, func() { announceStrykerETAs(t.TempDir(), excluded, adapters, nil, false) })
	if out != "" {
		t.Errorf("an all-excluded change set announced %q, want nothing", out)
	}

	withSource := append(append([]string{}, excluded...), "src/routes/[slug]/+page.ts")
	legs := strykerLegs(withSource, adapters)
	if len(legs) != 1 || legs[0].Name() != "stryker" {
		t.Errorf("strykerLegs with one source file = %v, want the stryker leg", legs)
	}
}
