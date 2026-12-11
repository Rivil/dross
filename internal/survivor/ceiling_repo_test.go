package survivor

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/mutation"
)

// This file holds THIS repo's attribution-ceiling acceptances to the placement
// DeriveAt gives them. The ceiling says no block holds the mutant, so gremlins
// never builds it. That is true of a case condition and of the code after a
// closure on its line. It is not true of a closure's body, which has a block of
// its own: a mutant in there is built as soon as a test runs the body.
//
// An acceptance is keyed by line and operator, so one that is right about the
// condition also silences a same-operator mutant in a closure on that line.

// ceilingClaim matches a reason that rests on the ceiling, or on the mutant
// having no block, which is the same claim in other words.
var ceilingClaim = regexp.MustCompile(`(?i)ceiling|no (go-cover |coverage )?block`)

// claimsCeiling reports whether an acceptance rests on the ceiling, through its
// category or in its own reason. One whose reason cannot be resolved stops the
// audit: read as "claims nothing", it would skip the check.
func claimsCeiling(t *testing.T, s *Store, a Acceptance) bool {
	t.Helper()
	reason, err := s.ReasonFor(a)
	if err != nil {
		t.Fatalf("%s: %v", a.Key, err)
	}
	return strings.Contains(a.Category, "ceiling") || ceilingClaim.MatchString(reason)
}

// killedSite is an in-block mutant on an accepted line, with the test that
// kills it. Text holds the operator and is the only one of its kind on the line.
type killedSite struct {
	Key, File, Text, Op, Pkg, Test string
}

// killedSites are the mutants an acceptance hides that a test already kills.
// TestKilledSitesAreKilled proves each row.
var killedSites = []killedSite{
	{"bee82d47cb989a78", "internal/gate/writerfence.go", `a == "--files"`, "==", "./internal/gate", "TestWriterBashAllowlist"},
	{"ea713ee79ba49ad3", "internal/gate/writerfence.go", `a == "--files"`, "==", "./internal/gate", "TestMainLoopWaitsForWriter"},
}

// retiredCeiling was accepted as a ceiling, but its mutant sits in an ordinary
// block and a test kills it.
var retiredCeiling = Acceptance{
	Key: "c8caaa5f181b2a1d", File: "internal/cmd/hooks.go", Op: "CONDITIONALS_NEGATION",
	Text: "if err != nil {", Category: "gremlins-attribution-ceiling",
}

// closureLineKeys are the acceptances on a line that opens or closes a function
// literal. The audit has to reach every one, so a filter that drops some, or a
// walk that finds nothing, cannot pass. Drop a key here when its line is gone.
var closureLineKeys = []string{
	// internal/project/patch.go
	"07b5fd810ed23374", "885556a14f7c04b4",
	"5cb75ec48cb164c1", "e5c028c960a94569",
	"44b74058c6abb7fa", "2cf09974a5b5fee1",
	// internal/cmd/validate.go
	"c52f92cc35982cda", "fa5ac88f46292d4a",
	// internal/cmd/env.go; the first is accepted as needing a terminal
	"25a2bee296c5727a", "d20cbcdcf9d2e529",
	// internal/gate/writerfence.go; the last two claim the ceiling only in
	// their own reason
	"bee82d47cb989a78", "c4a03af6ccce8b26", "ea713ee79ba49ad3",
	"008c0fea3880b3e3", "22e08a96f7fed133",
}

// ceilingSource is one Go file as the audit sees it.
type ceilingSource struct {
	sites    map[string][]mutation.Site // survivor key → the mutants it covers
	closures []block                    // the function literals
	prof     *Profile                   // go-cover's blocks, none of them run
}

// ceilingAudit reads each source file once.
type ceilingAudit struct {
	root  string
	files map[string]*ceilingSource
	sites map[string][]mutation.Site // package directory → its mutants
}

func newCeilingAudit(root string) *ceilingAudit {
	return &ceilingAudit{root: root, files: map[string]*ceilingSource{}, sites: map[string][]mutation.Site{}}
}

// source loads a repo-relative Go file. One that is gone holds no mutants, so
// its acceptances are findings rather than the end of the audit.
func (c *ceilingAudit) source(t *testing.T, file string) *ceilingSource {
	t.Helper()
	if s, ok := c.files[file]; ok {
		return s
	}
	src, err := os.ReadFile(filepath.Join(c.root, file))
	if os.IsNotExist(err) {
		c.files[file] = &ceilingSource{}
		return c.files[file]
	}
	if err != nil {
		t.Fatal(err)
	}
	s := &ceilingSource{sites: map[string][]mutation.Site{}, prof: toolCoverBlocks(t, c.root, file)}
	for _, site := range c.dirSites(t, path.Dir(file)) {
		if site.File != path.Base(file) {
			continue
		}
		site.File = file
		r, err := ResolveSource(src, file, site.Line, site.Op)
		if err != nil {
			t.Fatal(err)
		}
		s.sites[r.Key] = append(s.sites[r.Key], site)
	}

	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			from, to := fset.Position(lit.Pos()), fset.Position(lit.End())
			s.closures = append(s.closures, block{startLine: from.Line, startCol: from.Column, endLine: to.Line, endCol: to.Column})
		}
		return true
	})
	c.files[file] = s
	return s
}

// dirSites lists the mutants under a directory, as gremlins would find them.
func (c *ceilingAudit) dirSites(t *testing.T, dir string) []mutation.Site {
	t.Helper()
	if _, ok := c.sites[dir]; !ok {
		n, err := mutation.CountSites(c.root, dir)
		if err != nil {
			t.Fatal(err)
		}
		c.sites[dir] = n.Positions
	}
	return c.sites[dir]
}

// onClosureLine reports whether a function literal opens or closes on the line.
func (s *ceilingSource) onClosureLine(line int) bool {
	return slices.ContainsFunc(s.closures, func(b block) bool { return b.startLine == line || b.endLine == line })
}

// inClosure reports whether the mutant is inside a function literal.
func (s *ceilingSource) inClosure(site mutation.Site) bool {
	return slices.ContainsFunc(s.closures, func(b block) bool { return b.holds(site.Line, site.Column) })
}

var coverPosRow = regexp.MustCompile(`(?m)^\t\t(\d+), (\d+), 0x([0-9a-f]+), // \[\d+\]$`)

// toolCoverBlocks asks `go tool cover` where it puts one file's blocks. It is
// the instrumenter `go test -cover` runs, without building the package: it
// prints the instrumented source with a table of block positions at the end.
func toolCoverBlocks(t *testing.T, root, file string) *Profile {
	t.Helper()
	cmd := exec.Command("go", "tool", "cover", "-mode=set", filepath.Join(root, file))
	cmd.Dir = root
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go tool cover %s: %v\n%s", file, err, stderr.String())
	}
	table := strings.LastIndex(string(out), "\tPos: [3 * ")
	if table < 0 {
		t.Fatalf("go tool cover %s printed no block table", file)
	}
	blocks := []block{}
	for _, m := range coverPosRow.FindAllStringSubmatch(string(out)[table:], -1) {
		from, err1 := strconv.Atoi(m[1])
		to, err2 := strconv.Atoi(m[2])
		cols, err3 := strconv.ParseUint(m[3], 16, 32)
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatalf("go tool cover %s: unreadable block %q", file, m[0])
		}
		// The end column is in the high half, the start column in the low one.
		blocks = append(blocks, block{startLine: from, startCol: int(cols & 0xffff), endLine: to, endCol: int(cols >> 16)})
	}
	return &Profile{blocks: map[string][]block{file: blocks}}
}

// run audits every acceptance that claims the ceiling or sits on a closure
// line. It returns what is wrong and the keys it checked on closure lines.
func (c *ceilingAudit) run(t *testing.T, s *Store, killed []killedSite) (problems []reasonProblem, onClosure []string) {
	t.Helper()
	for _, a := range s.Accepted {
		src := c.source(t, a.File)
		sites := src.sites[a.Key]
		claims := claimsCeiling(t, s, a)
		if len(sites) == 0 {
			if claims {
				problems = append(problems, reasonProblem{a.Key, "no " + a.Op + " mutant in " + a.File + " has this key any more; retire it"})
			}
			continue
		}
		closureLine := src.onClosureLine(sites[0].Line)
		if closureLine {
			onClosure = append(onClosure, a.Key)
		}
		if !claims && !closureLine {
			continue
		}

		var inBlock []mutation.Site
		for _, site := range sites {
			if DeriveAt(c.root, a.File, site.Line, site.Column, a.Op, src.prof, true).Coverage != CoverageNoBlock {
				inBlock = append(inBlock, site)
			}
		}
		if claims && len(inBlock) == len(sites) {
			problems = append(problems, reasonProblem{a.Key,
				"claims the attribution ceiling, but every mutant it covers is in a coverage block: " + siteLabels(inBlock) +
					"; a test can kill it, so write one and retire this"})
			continue
		}
		for _, site := range inBlock {
			// A reason other than the ceiling can be true of an in-block
			// mutant, and alone on its line that mutant is the accepted one.
			if len(sites) == 1 || (!claims && !src.inClosure(site)) || isKilled(t, c.root, killed, a.Key, site) {
				continue
			}
			problems = append(problems, reasonProblem{a.Key,
				"also hides " + siteLabels([]mutation.Site{site}) + ", which is in a coverage block, so it can be built; " +
					"name the test that kills it in killedSites"})
		}
	}
	return problems, onClosure
}

func siteLabels(sites []mutation.Site) string {
	labels := make([]string, len(sites))
	for i, s := range sites {
		labels[i] = mutation.PosLabel(s.File, s.Line, s.Column) + " (" + s.Op + ")"
	}
	return strings.Join(labels, ", ")
}

func isKilled(t *testing.T, root string, killed []killedSite, key string, site mutation.Site) bool {
	t.Helper()
	return slices.ContainsFunc(killed, func(k killedSite) bool {
		return k.Key == key && k.File == site.File && k.column(t, root, site.Line) == site.Column
	})
}

// column is where the row's operator sits on the given line.
func (k killedSite) column(t *testing.T, root string, line int) int {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(root, k.File))
	if err != nil {
		t.Fatal(err)
	}
	row := splitLines(src)[line-1]
	if strings.Count(row, k.Text) != 1 {
		t.Fatalf("%s:%d holds %q %d times, want once", k.File, line, k.Text, strings.Count(row, k.Text))
	}
	return strings.Index(row, k.Text) + strings.Index(k.Text, k.Op) + 1
}

func loadRepoStore(t *testing.T) (root string, s *Store) {
	t.Helper()
	root = repoRootFromHere(t)
	s, err := Load(Path(filepath.Join(root, RootDirName)))
	if err != nil {
		t.Fatalf("load repo store: %v", err)
	}
	return root, s
}

// TestRepoCeilingAcceptancesHoldByColumn is the ratchet over the real store.
func TestRepoCeilingAcceptancesHoldByColumn(t *testing.T) {
	root, store := loadRepoStore(t)
	problems, onClosure := newCeilingAudit(root).run(t, store, killedSites)
	for _, p := range problems {
		t.Errorf("%s", p)
	}
	for _, key := range closureLineKeys {
		if !slices.Contains(onClosure, key) {
			t.Errorf("%s: not checked as a closure-line acceptance", key)
		}
	}
}

// TestRetiredCeilingStaysRetired puts back the acceptance this audit retired.
func TestRetiredCeilingStaysRetired(t *testing.T) {
	store := &Store{
		Categories: []Category{{Name: retiredCeiling.Category, Reason: "the tests run these"}},
		Accepted:   []Acceptance{retiredCeiling},
	}
	problems, _ := newCeilingAudit(repoRootFromHere(t)).run(t, store, killedSites)
	if len(problems) != 1 || problems[0].Key != retiredCeiling.Key ||
		!regexp.MustCompile(`internal/cmd/hooks\.go:\d+:\d+ `).MatchString(problems[0].Detail) {
		t.Errorf("problems = %v, want one naming %s and its file:line:column", problems, retiredCeiling.Key)
	}
}

const ceilingFixture = `package p

import "slices"

func closureOnly(xs []int) bool {
	return slices.ContainsFunc(xs, func(x int) bool { return x == 1 })
}

func arms(xs []int, n int) int {
	switch {
	case n == 0 && slices.ContainsFunc(xs, func(x int) bool { return x == 2 }):
		return 1
	case n == 5:
		return 2
	}
	return 0
}
`

// TestCeilingAuditCanFail checks the checker on a module of its own, where the
// right answer for each acceptance is plain from the source.
func TestCeilingAuditCanFail(t *testing.T) {
	const (
		file        = "p.go"
		neg         = "CONDITIONALS_NEGATION"
		closureOnly = "return slices.ContainsFunc(xs, func(x int) bool { return x == 1 })"
		mixedArm    = "case n == 0 && slices.ContainsFunc(xs, func(x int) bool { return x == 2 }):"
		plainArm    = "case n == 5:"
	)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/p\n\ngo 1.21\n")
	writeFile(t, filepath.Join(root, file), ceilingFixture)

	// label is how a finding names the == inside text.
	label := func(text string) string {
		line := lineOfText(t, root, file, text)
		site := killedSite{File: file, Text: text, Op: "=="}
		return mutation.PosLabel(file, line, site.column(t, root, line)) + " (" + neg + ")"
	}

	cases := []struct {
		name, text       string
		category, reason string
		killed           []killedSite
		onClosure        bool
		want             string // the one finding must hold this; "" wants none
		wantNot          string
	}{
		{name: "only a closure body, by category", text: closureOnly, category: "some-ceiling", onClosure: true,
			want: "every mutant it covers is in a coverage block: " + label("x == 1")},
		{name: "only a closure body, by reason", text: closureOnly, reason: "the gremlins attribution ceiling", onClosure: true,
			want: "every mutant it covers is in a coverage block: " + label("x == 1")},
		{name: "a closure body accepted for another reason", text: closureOnly, reason: "equivalent mutant", onClosure: true},
		{name: "an arm that also hides a closure body", text: mixedArm, category: "some-ceiling", onClosure: true,
			want: "also hides " + label("x == 2"), wantNot: label("n == 0")},
		{name: "the same arm accepted for another reason", text: mixedArm, reason: "unreachable", onClosure: true,
			want: "also hides " + label("x == 2"), wantNot: label("n == 0")},
		{name: "the hidden mutant has a killing test", text: mixedArm, category: "some-ceiling", onClosure: true,
			killed: []killedSite{{Key: KeyFor(file, neg, mixedArm), File: file, Text: "x == 2", Op: "=="}}},
		{name: "the list names the other mutant", text: mixedArm, category: "some-ceiling", onClosure: true,
			killed: []killedSite{{Key: KeyFor(file, neg, mixedArm), File: file, Text: "n == 0", Op: "=="}},
			want:   "also hides " + label("x == 2")},
		{name: "a plain arm", text: plainArm, category: "some-ceiling"},
		{name: "a line that is gone", text: "case n == 6:", category: "some-ceiling", want: "retire it"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := KeyFor(file, neg, tc.text)
			problems, onClosure := newCeilingAudit(root).run(t, &Store{
				Categories: []Category{{Name: "some-ceiling", Reason: "the tests run these"}},
				Accepted:   []Acceptance{{Key: key, File: file, Op: neg, Text: tc.text, Category: tc.category, Reason: tc.reason}},
			}, tc.killed)
			if got := slices.Contains(onClosure, key); got != tc.onClosure {
				t.Errorf("checked as a closure line = %v, want %v", got, tc.onClosure)
			}
			if tc.want == "" {
				if len(problems) != 0 {
					t.Errorf("problems = %v, want none", problems)
				}
				return
			}
			if len(problems) != 1 || problems[0].Key != key || !strings.Contains(problems[0].Detail, tc.want) {
				t.Fatalf("problems = %v, want one for %s holding %q", problems, key, tc.want)
			}
			if tc.wantNot != "" && strings.Contains(problems[0].Detail, tc.wantNot) {
				t.Errorf("finding %q also names %s, which is in no block", problems[0].Detail, tc.wantNot)
			}
		})
	}

	t.Run("a file that is gone", func(t *testing.T) {
		problems, _ := newCeilingAudit(root).run(t, &Store{Accepted: []Acceptance{
			{Key: "k-ceiling", File: "gone/q.go", Op: neg, Text: plainArm, Reason: "attribution ceiling"},
			{Key: "k-other", File: "gone/q.go", Op: neg, Text: plainArm, Reason: "equivalent mutant"},
		}}, nil)
		if len(problems) != 1 || problems[0].Key != "k-ceiling" {
			t.Errorf("problems = %v, want only k-ceiling", problems)
		}
	})
}

// TestKilledSitesAreKilled negates each listed comparison, and the one the
// retired acceptance was about, and runs the test named for it. The edit goes
// in through -overlay, so the working tree is never touched.
func TestKilledSitesAreKilled(t *testing.T) {
	root := repoRootFromHere(t)
	audit := newCeilingAudit(root)
	negated := map[string]string{"==": "!=", "!=": "=="}

	for _, k := range append(slices.Clone(killedSites),
		killedSite{retiredCeiling.Key, retiredCeiling.File, "err != nil", "!=", "./internal/cmd", "TestUserSettingsPathFallsBackToHome"}) {
		t.Run(k.Test, func(t *testing.T) {
			sites := audit.source(t, k.File).sites[k.Key]
			if len(sites) == 0 {
				t.Fatalf("no mutant in %s has key %s any more; drop the row", k.File, k.Key)
			}
			line := sites[0].Line
			at := k.column(t, root, line) - 1
			abs := filepath.Join(root, k.File)
			src, err := os.ReadFile(abs)
			if err != nil {
				t.Fatal(err)
			}
			rows := strings.Split(string(src), "\n")
			rows[line-1] = rows[line-1][:at] + negated[k.Op] + rows[line-1][at+len(k.Op):]

			dir := t.TempDir()
			mutant, overlay := filepath.Join(dir, "mutant.go"), filepath.Join(dir, "overlay.json")
			writeFile(t, mutant, strings.Join(rows, "\n"))
			spec, err := json.Marshal(map[string]map[string]string{"Replace": {abs: mutant}})
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, overlay, string(spec))

			cmd := exec.Command("go", "test", "-count=1", "-overlay="+overlay, "-run=^"+k.Test+"$", k.Pkg)
			cmd.Dir = root
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "--- FAIL: "+k.Test) {
				t.Errorf("%s does not fail when %s:%d:%d is negated (%v):\n%s", k.Test, k.File, line, at+1, err, out)
			}
		})
	}
}

// lostKeys returns the recorded keys the store no longer holds although the
// source still produces them. A key whose line is gone was retired rightly.
func (c *ceilingAudit) lostKeys(t *testing.T, s *Store, recorded []string) []string {
	t.Helper()
	missing := slices.DeleteFunc(slices.Clone(recorded), func(r string) bool {
		return slices.ContainsFunc(s.Accepted, func(a Acceptance) bool { return strings.HasPrefix(a.Key, r) })
	})
	if len(missing) == 0 {
		return nil
	}

	live := map[string]bool{}
	sources := map[string][]byte{}
	for _, dir := range []string{"assets", "cmd", "internal"} {
		for _, site := range c.dirSites(t, dir) {
			file := path.Join(dir, site.File)
			if _, ok := sources[file]; !ok {
				src, err := os.ReadFile(filepath.Join(c.root, file))
				if err != nil {
					t.Fatal(err)
				}
				sources[file] = src
			}
			r, err := ResolveSource(sources[file], file, site.Line, site.Op)
			if err != nil {
				t.Fatal(err)
			}
			live[r.Key[:8]] = true
		}
	}
	return slices.DeleteFunc(missing, func(r string) bool { return !live[r] })
}

// TestNoAcceptanceLostInRetirement holds the store to the keys it had when the
// two bad entries were retired.
func TestNoAcceptanceLostInRetirement(t *testing.T) {
	root, store := loadRepoStore(t)
	audit := newCeilingAudit(root)
	for _, key := range audit.lostKeys(t, store, strings.Fields(recordedKeys)) {
		t.Errorf("acceptance %s… is gone from the store but its line is still there; "+
			"restore it, or drop it from recordedKeys if a test now kills the mutant", key)
	}

	// The check can fail, and only for a line that is still there: of the two
	// retired keys, doctor.go no longer produces the second.
	if got := audit.lostKeys(t, &Store{}, []string{"c8caaa5f", "a3a6f65c"}); !slices.Equal(got, []string{"c8caaa5f"}) {
		t.Errorf("lost keys of an empty store = %v, want only c8caaa5f", got)
	}
}

// recordedKeys are the first eight digits of every key in the store when the
// two bad entries were retired, those two left out.
const recordedKeys = `
00055a8a 003635f8 003c9279 008c0fea 00aad700 013e83ef 01c1a84f 020d3f58 029615f1 02ab67dd 02ee2af3 0423b7d3
04d83978 04e65b98 04fd2dd0 055a7237 05f03380 068c10c7 06d9e178 07008d41 07659e3e 077e4a55 07ab3eed 07b5fd81
07bfd62e 08615357 08b862c4 08b98041 08eaaa37 08ec1d76 08f88b0e 0b21f039 0bb8c093 0bcea204 0c1720f2 0c993406
0cc55dc9 0d32cf26 0d3515b2 0d7ccdf7 0d940d2a 0dc22af9 0e6b29bc 0e987536 0f1fcf50 0f7ff16d 0f847df0 10b0d763
1114ec60 111ed620 112fd1f0 115e7b4a 121e817d 12c02272 12d68c3c 12f3eeb8 131b4d35 1356a6e7 137f7dc0 141fe6d0
1427e5d3 147c6ebd 14e4a066 15278f89 16117ae4 166c1d68 16ecdd9d 170d9e4b 1716f4b2 1731d8bd 17411b76 1782c87e
17c2421c 18728c8d 19017565 19020954 19964e84 19e56475 1ab0a93a 1b1f7fae 1b3acf05 1b6dec7e 1c147129 1c51b95e
1d067114 1d48df63 1d7c013f 1d9b3f7d 1e92ac12 1ebea3e1 1f12c32c 20a667ca 213fe250 21ad5b02 21b41e8e 21b7a9dd
22450877 2246926e 22e08a96 230998f1 23cba9c8 24499cde 246403e1 24a1be4f 2528bd86 2598e13c 25a2bee2 25e85053
260fec37 26176a11 283c38e3 2984d281 2a08f7fc 2a21cffc 2a2a99d0 2a845b58 2a9d366c 2ac15548 2b0e99f7 2b224a79
2b7346dc 2b73b99d 2c0a7db8 2c4a9785 2c63e27b 2cce93a7 2cf09974 2cfb47ac 2d152ded 2d460282 2d9c9bcc 2dc15227
2e1c6b23 2e1ce5e1 2e34f2e6 2fd95c20 2fe69242 300747b8 306083a6 3073b0ef 30dcd7db 311227d1 3150db5a 3254c429
32cfc0f3 32d8d36f 33d150aa 34f06047 352c633e 352d1136 35569206 35ec167a 3681baa8 378c2b2b 37ae62c9 38470da2
387a2d65 38a4bc51 38b22fba 394b2fc3 3965813a 39ab8d38 3a5711d7 3a6b0247 3b71a93e 3b84c99f 3b9909c6 3c3f0391
3d024847 3dd65c2d 3e29033b 3e689b08 3e916f43 3ea4b92b 3f0ba97e 3f8ec786 4058fbc9 4083bbb1 40c4bf38 4105246f
414c7171 4177c08c 41a6586b 41ca5be6 41f5fbdb 42134cc8 421a4882 4296aba7 4300a33f 4316ecf9 433876fc 435c97f2
43e1ca52 43e9be20 43f3ee38 442e6239 442e63be 44b74058 4567adb9 468ac2c2 46d531f8 46ee8868 4706339f 478d02cc
481d1439 485ced49 48ab8c33 48cac81a 49f6ec80 4b044623 4b1bc2fa 4b4837f1 4b6cf353 4b70699c 4b978fca 4ba3365a
4bff3d76 4c59fcb0 4c794a29 4c8dc847 4e4bcc72 4e632633 4f05b6ad 4f711f97 4fbaaf26 4fe52af2 50919a01 50fce539
50fe59a8 513e0d0a 516fa53b 5228460e 52338813 52ad4479 54b0c6b0 54b4660a 54e08c89 5536a555 55be653a 56461f6f
564d3534 565c3b26 56849975 570d2fdc 57219279 57293670 5803748e 584bd495 58877a06 59b5ed47 5a1ac593 5adfd4d9
5b1df210 5bac0359 5bfb89da 5c88045d 5c8dad20 5cb75ec4 5cd804cb 5d536c93 5d8360b3 5e284d15 5fafdd3f 6166fe9c
61ea2f8e 6208dd45 6269f2f8 6285ba11 642c11f3 6467e5ac 64b506ef 656a800e 65e701d6 66efff73 6740c8c6 678d07ed
6793212a 6894f235 689cfa22 68aa4875 68d51f16 68d610eb 69089bea 692e2b2b 69b6a222 6a14746c 6a16ca21 6a17ee01
6a566397 6a6fc78f 6ae95da6 6b4bd369 6b891064 6bc719d4 6c342180 6c89416b 6c9d73e7 6dd427a4 6e0ce0e5 6e2b0539
6e7118ee 6e71b90a 6ea08a64 6eca6a28 6ed8fdb1 6efaac8b 6f61fe4e 701012b4 709e2313 712d8e48 716c05be 721ff600
725d1d01 73676f02 739859da 739beac0 73ab291d 74045b0f 741ffd20 742de358 755f12c5 75a19da2 75c7e03c 75d524a5
75f4f7e5 7635936d 772d3432 77798607 788ebabc 7a36fb89 7b79215d 7b89ed08 7bb67a6a 7bba3598 7be8190b 7c6fb95f
7caf3c80 7cb3ff59 7ce86477 7cfa8421 7d0099f5 7d6d1374 7d9b1ad2 7e82618f 7eb121bf 7ee2ad9e 7f3835aa 7f6b918c
80508847 80e59f94 812be7f9 813ad615 81a2e54e 81b4c6cf 8274dbb7 829b177d 833978b5 83673c6d 838b0a4c 8403ef85
841d519f 845005fd 84ad195a 851955b8 85500414 86267aed 86345120 8693453f 87043d80 8708e802 872137d9 87673b15
882f736e 885556a1 88674c5a 886878b4 88f32133 89b1d0eb 89f2fa68 8ae0cc18 8ae76e9d 8bec72b3 8bf6a220 8cf8ab55
8d2ab4c7 8d41f10f 8dc62862 8dea3499 8e6c2c29 8facc7fe 8fae2750 8fda4f4c 902081db 90579aa1 90a89fcc 90b74248
919acc41 91d4b9eb 91ecb736 92700e70 927231b7 9274ef85 928ca7aa 928e3536 92d70c62 930ffb1a 936c543a 93a04bc3
93b8a9f6 94b27562 95057f14 95a13781 95b08060 960198b1 9604e7cd 961ea2e0 96af9ac8 96ef6b73 9778f7e5 97828ea3
97dd2029 982d869c 9833fd87 98e44f47 9999edee 9a0fd4d6 9a54fa89 9a8fb23c 9aa4e889 9afaf9d0 9b0da82a 9b37ca75
9b88b7ab 9ba3ef13 9c3b1436 9d0c8343 9d1ffa3b 9d236f07 9d649401 9da768e6 9e916095 9eb28f66 9ef4c6c0 9efafc99
9f204406 9f6444c1 9f6b1fd3 9f6d0e6b 9fa7735c a02e881f a0873dff a14102f6 a1627e94 a2004fc4 a23c17a8 a2b80230
a3b61f6e a49c53b3 a4c0b9b0 a66f2de6 a67dfd3a a6807f2e a708f4b2 a779d67c a7a8854e a7ca3b45 a83b7bb9 a872e6b2
a8bb0f5d a8d3d987 a92ed87a a99c98e1 a9e78b47 aaa53585 aab06413 aae374b2 ac789011 aca6ec3e acd159f1 ad0516db
ae616c91 ae69c57b ae8e4e60 afbf090a afc3d9a3 afec035a b007fdeb b04a8d65 b1a5ea0c b1b3323d b1dc411a b1e7d16e
b2790b1b b2cdcebb b36292c9 b36db01d b391c1a5 b3bca090 b44ab8bb b470262c b50cf870 b55e2338 b562b71a b58cb617
b5928b47 b5d140f1 b5ddcc58 b67e7e81 b68709b5 b6de2bce b719039d b72f60a7 b7486b25 b7c74e48 b7cb5c40 b7f8c908
b83c488d b8ff967b b91bfa24 b93f5f5f ba29537a bad38ed3 bae80667 bb3a21ac bb3d96dd bbdcc5f7 bc4d3b09 bc81f3fa
bce699b1 bd73aa34 bdee64f3 bdf05091 be273fbe be39abc2 bee82d47 bf9380b0 c07503aa c0f1981f c11ab65d c1633fe7
c16d21d9 c18bed95 c1bdfd1d c2f897c8 c399cce3 c479dac8 c4a03af6 c51e66be c52f92cc c5533a99 c5bc97f4 c612cba7
c6c48a7c c78e5c7e c7f84a5c c7ffe1e6 c84ab53d c84bb90c c86ad981 c8b6907a c8f5c95a ca28c69b cac86369 cb294ade
cb3b8dac cbd135fb cbe0c58e cc23934a ccef9c5a cd19e310 cd47480c cd60afe1 cda59121 ce81e615 cee1ff0f cf27a1a7
cf7d3f98 cfe3741c d017c5c1 d0245213 d0444b88 d068356e d0c1c73c d0df948d d0e3f80d d10c623b d1ba4acf d1ee8214
d20cbcdc d31af888 d3380df5 d33fda28 d36354f6 d3e68111 d3e7c983 d437c8a2 d4467e1f d52a461e d53fd0f2 d556fa3f
d6c1eec2 d773fa25 d77b8c9b d7b75d45 d7da56e5 d86257d3 d8a183db d8a970ca d8daa332 d8fd3b13 d96394c1 d978f429
d9b92b1d da63dd07 db21b80b dc30db16 dc85fc9e dc9ddf34 dcc4b049 dcfe215e dd6d5563 de7101ca de94300e de9d15cf
df1f6177 df5f8952 df9e57ef e0072adb e0a52d6f e14c0aeb e1bd1e29 e1c87f2f e1cfea52 e1dbef12 e2411a84 e310e98a
e3e0d0ff e450c0e9 e4c241d6 e51d801a e524475e e54b4b44 e57256a0 e5c028c9 e644682d e6694aa4 e6c1660c e6e177e1
e6f6f641 e712d8e7 e7188f42 e7956d86 e7d9939f e820cf07 e9999f52 e9c13e41 ea07f06d ea713ee7 eafc28a0 ec603fea
edcc08d7 edf8b9d4 ee32013f ee552310 ee81a78d eed785a2 eef13356 ef37177e efe80a63 f051576b f051f49b f051f930
f0915b71 f0a1edbf f0f2e97a f15536b3 f1f5b5ca f29a27d4 f2b8e6bc f2ccf21f f2f8b0a4 f320f8b8 f3267416 f33f93d8
f3569eb6 f419b983 f57b2f9d f597bb37 f59adae9 f74a23af f7bd8810 f85e5d29 f877b40a f882740e f88d34e8 f8ad966d
f8d8ec9e f8efb49d f9231518 fa5ac88f fa6e99b0 faa9b759 fc66d1b6 fd1d4dd6 fd5c31b8 feeaf2c6 ffb32a4f ffd08944
ffdd807a ffeda0ac
`
