package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/gatestate"
	"github.com/Rivil/dross/internal/review"
)

func TestRewriteLocalPaths(t *testing.T) {
	repos, homes := []string{"/home/ann/src/app"}, []string{"/home/ann"}
	for _, c := range []struct{ name, in, want string }{
		{"file in the repo", "see /home/ann/src/app/a/b.go:12 here", "see a/b.go:12 here"},
		{"every occurrence", "(/home/ann/src/app/a.go, /home/ann/src/app/b.go)", "(a.go, b.go)"},
		{"back to back", "/home/ann/src/app/home/ann/src/app/x", "home/ann/src/app/x"},
		{"repo root alone", "in `/home/ann/src/app`", "in `.`"},
		{"repo root ending a sentence", "in /home/ann/src/app.", "in .."},
		{"repo root with a slash", "/home/ann/src/app/", ""},
		{"file under home", "/home/ann/.claude/x.md", "~/.claude/x.md"},
		{"home alone", "HOME=/home/ann", "HOME=~"},
		{"sibling by dash", "/home/ann/src/app-old/x", "~/src/app-old/x"},
		{"sibling by dot", "/home/ann/src/app.old/x", "~/src/app.old/x"},
		{"sibling by letter", "/home/ann/src/apple", "~/src/apple"},
		{"another user", "/home/anna/x", "/home/anna/x"},
		{"inside a longer path", "/mnt/home/ann/x", "/mnt/home/ann/x"},
		{"relative path", "a/b.go:12", "a/b.go:12"},
		{"empty", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := rewriteLocalPaths(c.in, repos, homes); got != c.want {
				t.Errorf("rewriteLocalPaths(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestSpellings(t *testing.T) {
	if got := spellings("/private/no-such-dir/x"); !slices.Equal(got, []string{"/private/no-such-dir/x", "/no-such-dir/x"}) {
		t.Errorf("spellings of a /private path = %q, want both forms, longest first", got)
	}
	for _, dir := range []string{"", "/", "rel/dir"} {
		if got := spellings(dir); len(got) != 0 {
			t.Errorf("spellings(%q) = %q, want none", dir, got)
		}
	}

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real, link := filepath.Join(base, "real"), filepath.Join(base, "link")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got := spellings(link)
	if !slices.Contains(got, link) || !slices.Contains(got, real) {
		t.Errorf("spellings(%q) = %q, want the link and its target", link, got)
	}
}

// TestRecordedReviewHasNoLocalPaths: a finding that quotes the paths the
// reviewer read is stored without them, in the tracked changes.json.
func TestRecordedReviewHasNoLocalPaths(t *testing.T) {
	dir := attachFixture(t, "solo")
	home := t.TempDir()
	t.Setenv("HOME", home)
	saveLedger(t, dir, gatestate.Review{Kind: review.KindTask, Phase: "p", Task: "t-3", Rounds: []review.Round{
		{Outcome: review.OutcomePass, Tree: "x", Quality: []review.Finding{
			{Severity: review.Note, Text: "long func (" + dir + "/a.go:1); see " + home + "/notes.md"},
		}},
	}})
	if err := runCmd(t, Changes(), "record", "p", "t-3", "--files", "a.go", "--commit", "abc"); err != nil {
		t.Fatal(err)
	}
	got := loadReviews(t, dir)["t-3"]
	if len(got.Findings) != 1 {
		t.Fatalf("findings = %+v, want one", got.Findings)
	}
	if want := "long func (a.go:1); see ~/notes.md"; got.Findings[0].Text != want {
		t.Errorf("recorded finding = %q, want %q", got.Findings[0].Text, want)
	}
}

// TestShipBodyHasNoLocalPaths: a finding recorded with absolute paths, as they
// were before the recorder stripped them, still ships without them.
func TestShipBodyHasNoLocalPaths(t *testing.T) {
	dir := shipFixture(t, "https://forge.example/me/p.git")
	if err := changes.SetReview(filepath.Join(dir, ".dross"), "x", "t-1", changes.TaskReview{
		Outcome: "pass", Rounds: 1, Findings: []changes.ReviewFinding{
			{Round: 1, Kind: "quality", Severity: "NOTE", Text: "OLD-FINDING in " + dir + "/a.go:1", Resolution: "non-blocking, left"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := runCmd(t, Ship(), "--print-body"); err != nil {
			t.Errorf("ship --print-body: %v", err)
		}
	})
	if !strings.Contains(out, "OLD-FINDING in a.go:1") {
		t.Errorf("the finding's path is not repo-relative:\n%s", out)
	}
	if strings.Contains(out, dir) {
		t.Errorf("the body carries this machine's path %s:\n%s", dir, out)
	}

	// The user's own body is theirs, paths included.
	file := filepath.Join(t.TempDir(), "body.md")
	mustWrite(t, file, "mine: "+dir+"/a.go\n")
	out = captureStdout(t, func() {
		if err := runCmd(t, Ship(), "--print-body", "--body-file", file); err != nil {
			t.Errorf("ship --print-body --body-file: %v", err)
		}
	})
	if !strings.Contains(out, "mine: "+dir+"/a.go") {
		t.Errorf("--body-file was rewritten:\n%s", out)
	}
}
