package verify

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Rivil/dross/internal/mutation"
)

// --- leg wall time carried onto LanguageRun (c-11) ---------------------------

// timedAdapter is a fakeAdapter that also reports a leg wall time, the way the
// Stryker adapters do through mutation.LegTimer. wall and ok are returned as
// scripted, whatever Run did — so a test can prove RunScoped, not the adapter,
// is what keeps a failed leg's time off the record.
type timedAdapter struct {
	fakeAdapter
	wall time.Duration
	ok   bool
}

var _ mutation.LegTimer = (*timedAdapter)(nil)

func (a *timedAdapter) LegWall() (time.Duration, bool) { return a.wall, a.ok }

// legByTool finds the leg a tool produced, failing the test when it is absent.
func legByTool(t *testing.T, tests *Tests, tool string) LanguageRun {
	t.Helper()
	for _, lr := range tests.Languages {
		if lr.Tool == tool {
			return lr
		}
	}
	t.Fatalf("no %s leg in %+v", tool, tests.Languages)
	return LanguageRun{}
}

// TestLegWallCarriedOnSuccess. A successful leg carries exactly what its
// adapter's LegTimer reported, and each leg its own: a second timed leg must
// not inherit the first one's figure, and an adapter that cannot time itself
// leaves its leg at zero.
func TestLegWallCarriedOnSuccess(t *testing.T) {
	stry := &timedAdapter{
		fakeAdapter: fakeAdapter{name: "stryker", supportsExt: []string{".ts"},
			report: &mutation.Report{Tool: "stryker", Killed: 1, Score: 1}},
		wall: 754 * time.Second, ok: true,
	}
	net := &timedAdapter{
		fakeAdapter: fakeAdapter{name: "stryker-net", supportsExt: []string{".cs"},
			report: &mutation.Report{Tool: "stryker-net", Killed: 1, Score: 1}},
		wall: 91 * time.Second, ok: true,
	}
	grem := &fakeAdapter{name: "gremlins", supportsExt: []string{".go"},
		report: &mutation.Report{Tool: "gremlins", Killed: 1, Score: 1}}

	got, err := RunScoped("p", []string{"a.ts", "b.cs", "c.go"},
		[]mutation.Adapter{stry, net, grem}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w := legByTool(t, got, "stryker").Wall; w != 754*time.Second {
		t.Errorf("stryker leg Wall = %v, want 754s", w)
	}
	if w := legByTool(t, got, "stryker-net").Wall; w != 91*time.Second {
		t.Errorf("stryker-net leg Wall = %v, want its own 91s", w)
	}
	if w := legByTool(t, got, "gremlins").Wall; w != 0 {
		t.Errorf("gremlins leg Wall = %v, want 0 — its adapter is no LegTimer", w)
	}
}

// TestLegWallZeroWhenNothingHonest. ok=false means the adapter measured no leg
// (a reused report, an empty file list), and a leg that failed produced no
// result to time — either way a figure on the leg would be recorded as a
// sample of nothing. The failing stub still claims a time, so only RunScoped's
// success-only read keeps it off.
func TestLegWallZeroWhenNothingHonest(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    *timedAdapter
	}{
		{"ok=false", &timedAdapter{
			fakeAdapter: fakeAdapter{name: "stryker", supportsExt: []string{".ts"},
				report: &mutation.Report{Tool: "stryker", Killed: 1, Score: 1}},
			wall: 754 * time.Second, ok: false,
		}},
		{"Error set", &timedAdapter{
			fakeAdapter: fakeAdapter{name: "stryker", supportsExt: []string{".ts"},
				err: errors.New("stryker failed with exit status 3")},
			wall: 754 * time.Second, ok: true,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RunScoped("p", []string{"a.ts"}, []mutation.Adapter{tc.a}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if w := legByTool(t, got, "stryker").Wall; w != 0 {
				t.Errorf("Wall = %v, want 0", w)
			}
		})
	}
}

// legWallGolden is a tests.json as written before LanguageRun carried a wall
// time. A leg time must not change one byte of it.
const legWallGolden = `{
  "phase": "p",
  "generated_at": "2026-11-27T00:00:00Z",
  "languages": [
    {
      "name": "typescript",
      "tool": "stryker",
      "files": [
        "a.ts"
      ],
      "measured_on": "local"
    }
  ]
}`

// TestLegWallNotSerialized. tests.json's schema is unchanged: the wall time is
// a fact about the machine, carried for the timing store, never written into
// the phase's record — and so never read back out of it either.
func TestLegWallNotSerialized(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)

	t.Run("golden byte-identical", func(t *testing.T) {
		tests := &Tests{Phase: "p", GeneratedAt: at, Languages: []LanguageRun{{
			Name: "typescript", Tool: "stryker", Files: []string{"a.ts"},
			MeasuredOn: MeasuredLocally(), Wall: 754 * time.Second,
		}}}
		path := filepath.Join(dir, "golden", TestsFile)
		if err := tests.Save(path); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != legWallGolden {
			t.Errorf("tests.json changed:\n%s\nwant:\n%s", b, legWallGolden)
		}
	})

	t.Run("full record identical with and without a wall", func(t *testing.T) {
		mk := func(wall time.Duration) *Tests {
			return &Tests{Phase: "p", GeneratedAt: at, Languages: []LanguageRun{
				{Name: "typescript", Tool: "stryker", Files: []string{"a.ts"},
					MeasuredOn: MeasuredOnHost("helicon"),
					Mutation:   &mutation.Report{Tool: "stryker", Killed: 3, Survived: 1, Score: 0.75},
					Ranges:     map[string][]EffectiveRange{"a.ts": {{Start: 1, End: 4}}},
					Wall:       wall},
				{Name: "go", Tool: "gremlins", Files: []string{"c.go"}, Error: "boom", Wall: wall},
			}}
		}
		with := filepath.Join(dir, "with", TestsFile)
		without := filepath.Join(dir, "without", TestsFile)
		if err := mk(754 * time.Second).Save(with); err != nil {
			t.Fatal(err)
		}
		if err := mk(0).Save(without); err != nil {
			t.Fatal(err)
		}
		bw, err := os.ReadFile(with)
		if err != nil {
			t.Fatal(err)
		}
		bo, err := os.ReadFile(without)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(bw, bo) {
			t.Errorf("a leg wall time changed tests.json:\n%s\nvs\n%s", bw, bo)
		}
		if bytes.Contains(bytes.ToLower(bw), []byte(`"wall`)) {
			t.Errorf("tests.json carries a wall key:\n%s", bw)
		}

		loaded, err := LoadTests(with)
		if err != nil {
			t.Fatal(err)
		}
		for _, lr := range loaded.Languages {
			if lr.Wall != 0 {
				t.Errorf("%s leg loaded with Wall = %v, want 0", lr.Tool, lr.Wall)
			}
		}
	})
}
