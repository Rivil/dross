package survivor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const placementRel = "placement.go"

// placementModule copies the placement fixture into a module of its own, under
// its real .go names. The committed copies end in .txt because gofmt would
// split the one-line arm, and with it the shape under test.
func placementModule(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"placement.go", "placement_test.go"} {
		src, err := os.ReadFile(filepath.Join("testdata", "placement", name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), src, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mod := "module example.com/placement\n\ngo 1.21\n"
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte(mod), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// placementSite is one mutant in the fixture: the line holding text, at the
// column of token within text.
type placementSite struct {
	name, text, token, op string
	want                  Coverage
}

// placementSites is every shape, with the placement each must get whichever Go
// release built the profile and whether or not the tests ran.
var placementSites = []placementSite{
	{"one-line arm condition", `case n == 1: return "one"`, "==", "CONDITIONALS_NEGATION", CoverageNoBlock},
	{"empty arm condition", `case n < 0:`, "<", "CONDITIONALS_BOUNDARY", CoverageNoBlock},
	{"multi-line arm condition", `case n > 10:`, ">", "CONDITIONALS_BOUNDARY", CoverageNoBlock},
	{"closure body", `return a <= b }) + c`, "<=", "CONDITIONALS_BOUNDARY", CoverageNotCovered},
	{"after the closure", `return a <= b }) + c`, "+", "ARITHMETIC_BASE", CoverageNoBlock},
}

// at resolves the site to its line and column in the copied fixture.
func (s placementSite) at(t *testing.T, root string) (line, column int) {
	t.Helper()
	line = lineOfText(t, root, placementRel, s.text)
	src, err := os.ReadFile(filepath.Join(root, placementRel))
	if err != nil {
		t.Fatal(err)
	}
	row := strings.Split(string(src), "\n")[line-1]
	start := strings.Index(row, s.text)
	return line, start + strings.Index(s.text, s.token) + 1
}

// assertPlacements holds prof to placementSites, every mutant reported NOT
// COVERED, as gremlins reports each of them.
func assertPlacements(t *testing.T, root string, prof *Profile) {
	t.Helper()
	for _, s := range placementSites {
		t.Run(s.name, func(t *testing.T) {
			line, column := s.at(t, root)
			e := DeriveAt(root, placementRel, line, column, s.op, prof, true)
			if e.Coverage != s.want {
				t.Errorf("placed %q, want %q", e.Coverage, s.want)
			}
			if e.Killable || e.CeilingEligible {
				t.Errorf("killable=%v ceiling-eligible=%v, want neither", e.Killable, e.CeilingEligible)
			}
			advice := "no coverage block"
			if s.want == CoverageNotCovered {
				advice = "cover it"
			}
			if !strings.Contains(e.Why, advice) {
				t.Errorf("Why = %q, must say %q", e.Why, advice)
			}
		})
	}
}

// assertPlacementPremise fails when the fixture no longer holds the shapes. If
// the one-line arm were split, or go-cover stopped putting blocks on these
// lines, a line rule would give the right answers too and the test would prove
// nothing about columns.
func assertPlacementPremise(t *testing.T, root string, prof *Profile) {
	t.Helper()
	for _, s := range placementSites {
		if s.name == "multi-line arm condition" {
			continue // only Go 1.26 starts this arm's block on the case line
		}
		line, _ := s.at(t, root) // fails unless the whole shape is on one line
		if cov, _ := prof.CoverageAt(placementRel, line); cov == CoverageNoBlock || cov == CoverageUnknown {
			t.Fatalf("premise broken: no block touches the %s's line (%q)", s.name, cov)
		}
	}
}

// TestPlacementAgainstLiveGoCover asks the installed go-cover, not a recorded
// profile, where each shape lands.
func TestPlacementAgainstLiveGoCover(t *testing.T) {
	root := placementModule(t)

	t.Run("tests run", func(t *testing.T) {
		prof := RunCoverageProfile(root, []string{"."})
		assertPlacementPremise(t, root, prof)

		// The two lines whose best count is 1 although the mutant itself is in
		// no block, or in one that never ran.
		for _, s := range []placementSite{placementSites[0], placementSites[3]} {
			line, _ := s.at(t, root)
			if cov, _ := prof.CoverageAt(placementRel, line); cov != CoverageCovered {
				t.Fatalf("premise broken: the %s's line is %q, want it covered", s.name, cov)
			}
		}
		assertPlacements(t, root, prof)
	})

	// The profile verify builds: blocks only, every count 0.
	t.Run("no tests run", func(t *testing.T) {
		prof := RunCoverageProfile(root, []string{"-run=^$", "."})
		assertPlacementPremise(t, root, prof)
		assertPlacements(t, root, prof)
	})
}

// recordedPlacementProfiles are real profiles of the fixture. An arm's block
// starts at the colon in 1.26 and at the arm's first statement in 1.27.
var recordedPlacementProfiles = map[string]string{
	"go1.26.1": `mode: set
example.com/placement/placement.go:7.25,8.9 1 1
example.com/placement/placement.go:9.14,9.27 1 1
example.com/placement/placement.go:10.13,10.13 0 1
example.com/placement/placement.go:11.14,12.15 1 1
example.com/placement/placement.go:14.2,14.16 1 1
example.com/placement/placement.go:18.30,18.42 1 1
example.com/placement/placement.go:21.31,22.26 1 1
example.com/placement/placement.go:22.26,22.43 1 0
`,
	"go1.27.4": `mode: set
example.com/placement/placement.go:8.2,8.9 1 1
example.com/placement/placement.go:9.15,9.27 1 1
example.com/placement/placement.go:10.13,10.13 0 1
example.com/placement/placement.go:12.3,12.15 1 1
example.com/placement/placement.go:14.2,14.16 1 1
example.com/placement/placement.go:18.32,18.42 1 1
example.com/placement/placement.go:22.2,22.26 1 1
example.com/placement/placement.go:22.28,22.43 1 0
`,
}

// TestPlacementOverRecordedProfiles holds both releases' block layouts to the
// same answers, whichever one the live test happens to run on.
func TestPlacementOverRecordedProfiles(t *testing.T) {
	root := placementModule(t)
	for release, body := range recordedPlacementProfiles {
		t.Run(release, func(t *testing.T) {
			prof := profileOf(t, body)
			assertPlacementPremise(t, root, prof)
			assertPlacements(t, root, prof)
		})
	}

	// The layouts really differ where it matters: only 1.26 puts a block on
	// the multi-line arm's case line.
	line, _ := placementSites[2].at(t, root)
	old, _ := profileOf(t, recordedPlacementProfiles["go1.26.1"]).CoverageAt(placementRel, line)
	current, _ := profileOf(t, recordedPlacementProfiles["go1.27.4"]).CoverageAt(placementRel, line)
	if old != CoverageCovered || current != CoverageNoBlock {
		t.Errorf("case line by line rule: 1.26 %q, 1.27 %q; want covered and no block", old, current)
	}
}
