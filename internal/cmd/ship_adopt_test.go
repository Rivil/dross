package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Rivil/dross/internal/changes"
	"github.com/Rivil/dross/internal/phase"
	"github.com/Rivil/dross/internal/ship"
	"github.com/Rivil/dross/internal/verify"
)

// ---- c-4: ship adopts an open PR its record does not name. ----

// shipAdoptStub records what the AdoptPR seam was asked and answers res/err.
type shipAdoptStub struct {
	calls int
	opts  []ship.OpenOpts
	nums  []int
	res   ship.AdoptResult
	err   error
}

// shipAdoptInstall replaces ship.AdoptPRFunc for the test (restored on
// cleanup) with one that records each call and answers res/err.
func shipAdoptInstall(t *testing.T, res ship.AdoptResult, err error) *shipAdoptStub {
	t.Helper()
	st := &shipAdoptStub{res: res, err: err}
	prev := ship.AdoptPRFunc
	ship.AdoptPRFunc = func(o ship.OpenOpts, n int) (ship.AdoptResult, error) {
		st.calls++
		st.opts = append(st.opts, o)
		st.nums = append(st.nums, n)
		return st.res, st.err
	}
	t.Cleanup(func() { ship.AdoptPRFunc = prev })
	return st
}

// shipAdoptReplaced is what a successful AdoptPR answers for configured
// reviewers rs.
func shipAdoptReplaced(rs ...string) ship.AdoptResult {
	return ship.AdoptResult{BodyReplaced: true, Reviewers: rs}
}

// shipAdoptFixture is a ready-to-ship repo whose lookup finds open PR #9 for
// phase/x: the shape where someone opened the phase PR before ship did.
func shipAdoptFixture(t *testing.T) (dir string, cap *shipCapture) {
	t.Helper()
	dir = shipFixture(t, "https://forge.example/me/p.git")
	cap = shipMockFlow(t, dir)
	stubOpenPRByHead(t, &ship.OpenResult{Number: 9, URL: "https://forge.example/me/p/pulls/9"}, nil)
	return dir, cap
}

// shipAdoptGeneratedBody is the body ship generates for the fixture's phase x,
// built from the same three records ship reads.
func shipAdoptGeneratedBody(t *testing.T, dir string) string {
	t.Helper()
	root := filepath.Join(dir, ".dross")
	spec, err := phase.LoadSpec(filepath.Join(phase.Dir(root, "x"), "spec.toml"))
	if err != nil {
		t.Fatalf("load spec: %v", err)
	}
	_, vToml := verify.FilePaths(root, "x")
	vrf, err := verify.LoadVerify(vToml)
	if err != nil || vrf == nil {
		t.Fatalf("load verify: %v (nil=%v)", err, vrf == nil)
	}
	rec, err := changes.Load(changes.FilePath(root, "x"), "x")
	if err != nil {
		t.Fatalf("load changes: %v", err)
	}
	return ship.BuildPRBody(spec, vrf, rec.Reviews)
}

// shipAdoptRun ships with args and returns the narration, failing on error.
func shipAdoptRun(t *testing.T, args ...string) string {
	t.Helper()
	return captureStdout(t, func() {
		if err := runCmd(t, Ship(), args...); err != nil {
			t.Fatalf("ship %v: %v", args, err)
		}
	})
}

// TestShipAdoptNormalizesFoundPR: the lookup finds #9, so ship adopts it with
// exactly what it would have opened — the generated title, the generated
// (.dross-filtered) body, ready, and the configured reviewers — opens nothing,
// records #9 and says it replaced the text.
func TestShipAdoptNormalizesFoundPR(t *testing.T) {
	dir, cap := shipAdoptFixture(t)
	want := shipAdoptGeneratedBody(t, dir)
	st := shipAdoptInstall(t, shipAdoptReplaced("alice"), nil)

	out := shipAdoptRun(t)

	if st.calls != 1 || st.nums[0] != 9 {
		t.Fatalf("AdoptPR calls = %d nums = %v, want one call for #9", st.calls, st.nums)
	}
	o := st.opts[0]
	if o.Title != "phase x: Tagging" {
		t.Errorf("Title = %q, want the generated %q", o.Title, "phase x: Tagging")
	}
	if o.Body != want {
		t.Errorf("Body is not the generated body:\ngot:\n%s\nwant:\n%s", o.Body, want)
	}
	if strings.Contains(o.Body, ".dross/") {
		t.Errorf("Body carries a .dross/ path:\n%s", o.Body)
	}
	if o.Draft {
		t.Error("Draft = true without --draft — an adopted draft would stay a draft")
	}
	if !slices.Equal(o.Reviewers, []string{"alice"}) {
		t.Errorf("Reviewers = %v, want the configured [alice]", o.Reviewers)
	}
	if o.HeadBranch != "phase/x" {
		t.Errorf("HeadBranch = %q, want phase/x", o.HeadBranch)
	}
	if cap.posts != 0 {
		t.Errorf("POST /pulls = %d, want 0 — adoption opened a second PR", cap.posts)
	}
	if ch := loadChangesX(t, dir); ch.PR != 9 {
		t.Errorf("changes.json pr = %d, want 9", ch.PR)
	}
	if !strings.Contains(out, "replaced") {
		t.Errorf("adoption must narrate that it replaced the title and body:\n%s", out)
	}
	if !strings.Contains(out, "Reviewers requested: alice") {
		t.Errorf("adoption must narrate the reviewers it requested:\n%s", out)
	}
}

// TestShipAdoptExplicitFlagsWin: --body / --body-file still win over the
// generated body, --draft keeps the PR a draft, --auto requests no reviewers.
func TestShipAdoptExplicitFlagsWin(t *testing.T) {
	const fileBody = "hand-written body\nfrom a file\n"
	for _, tc := range []struct {
		name  string
		args  func(t *testing.T) []string
		check func(t *testing.T, o ship.OpenOpts)
	}{
		{"body-file", func(t *testing.T) []string {
			// Outside the repo: a file in the tree would be dirt the
			// clean-tree gate refuses.
			f := filepath.Join(t.TempDir(), "body.md")
			if err := os.WriteFile(f, []byte(fileBody), 0o600); err != nil {
				t.Fatal(err)
			}
			return []string{"--body-file", f}
		}, func(t *testing.T, o ship.OpenOpts) {
			if o.Body != fileBody {
				t.Errorf("Body = %q, want --body-file's bytes %q", o.Body, fileBody)
			}
		}},
		{"body", func(*testing.T) []string { return []string{"--body", "explicit"} },
			func(t *testing.T, o ship.OpenOpts) {
				if o.Body != "explicit" {
					t.Errorf("Body = %q, want --body's %q", o.Body, "explicit")
				}
			}},
		{"draft", func(*testing.T) []string { return []string{"--draft"} },
			func(t *testing.T, o ship.OpenOpts) {
				if !o.Draft {
					t.Error("Draft = false under --draft — adoption would mark the PR ready")
				}
			}},
		{"auto", func(*testing.T) []string { return []string{"--auto"} },
			func(t *testing.T, o ship.OpenOpts) {
				if len(o.Reviewers) != 0 {
					t.Errorf("Reviewers = %v under --auto, want none", o.Reviewers)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _ = shipAdoptFixture(t)
			st := shipAdoptInstall(t, shipAdoptReplaced(), nil)
			shipAdoptRun(t, tc.args(t)...)
			if st.calls != 1 {
				t.Fatalf("AdoptPR calls = %d, want 1", st.calls)
			}
			tc.check(t, st.opts[0])
		})
	}
}

// TestShipAdoptFailureLeavesRecordEmpty: an adoption that fails refuses
// before the record names the PR, so the re-run finds #9 again and adopts it.
func TestShipAdoptFailureLeavesRecordEmpty(t *testing.T) {
	dir, cap := shipAdoptFixture(t)
	shipAdoptInstall(t, ship.AdoptResult{}, errors.New("edit refused"))

	err := runCmd(t, Ship())
	if err == nil {
		t.Fatal("a failed adoption must fail the ship")
	}
	if !strings.Contains(err.Error(), "edit refused") || !strings.Contains(err.Error(), "dross ship x") {
		t.Errorf("error should carry the cause and name the re-run: %v", err)
	}
	if ch := loadChangesX(t, dir); ch.PR != 0 {
		t.Errorf("changes.json pr = %d after a failed adoption, want 0", ch.PR)
	}
	if log := mustGit(t, dir, "log", "--pretty=%s"); strings.Contains(log, "record PR") {
		t.Errorf("no record commit may exist after a failed adoption:\n%s", log)
	}

	again := shipAdoptInstall(t, shipAdoptReplaced("alice"), nil)
	shipAdoptRun(t)
	if again.calls != 1 || again.nums[0] != 9 {
		t.Errorf("re-run AdoptPR calls = %d nums = %v, want one call for #9", again.calls, again.nums)
	}
	if ch := loadChangesX(t, dir); ch.PR != 9 {
		t.Errorf("changes.json pr = %d after the re-run, want 9", ch.PR)
	}
	if cap.posts != 0 {
		t.Errorf("POST /pulls = %d, want 0", cap.posts)
	}
}

// TestShipAdoptOnlyWhenRecordIsEmpty: a fresh open adopts nothing and says
// nothing about replacing; the re-run reads the PR from the record, so even a
// lookup that would answer is never asked and nothing is adopted.
func TestShipAdoptOnlyWhenRecordIsEmpty(t *testing.T) {
	dir := shipFixture(t, "https://forge.example/me/p.git")
	shipMockFlow(t, dir)
	st := shipAdoptInstall(t, shipAdoptReplaced(), nil)

	out := shipAdoptRun(t)
	if st.calls != 0 {
		t.Errorf("AdoptPR calls = %d on a fresh open, want 0", st.calls)
	}
	if strings.Contains(out, "replaced") {
		t.Errorf("a fresh open must not narrate a replacement:\n%s", out)
	}
	if ch := loadChangesX(t, dir); ch.PR != 99 {
		t.Fatalf("changes.json pr = %d after the open, want 99", ch.PR)
	}

	stubOpenPRByHead(t, &ship.OpenResult{Number: 9}, nil)
	shipAdoptRun(t)
	if st.calls != 0 {
		t.Errorf("AdoptPR calls = %d on a re-run with PR 99 recorded, want 0", st.calls)
	}
}

// TestShipAdoptUnsupportedNarratesSkip: a provider adoption is not wired for
// is a skip, not a failure — the PR is recorded as found and nothing claims
// its text was replaced.
func TestShipAdoptUnsupportedNarratesSkip(t *testing.T) {
	dir, _ := shipAdoptFixture(t)
	shipAdoptInstall(t, ship.AdoptResult{}, ship.ErrAdoptUnsupported)

	out := shipAdoptRun(t)
	if !strings.Contains(out, "skipped") {
		t.Errorf("the adoption skip must be announced:\n%s", out)
	}
	if strings.Contains(out, "replaced") {
		t.Errorf("a skipped adoption must not claim a replacement:\n%s", out)
	}
	if ch := loadChangesX(t, dir); ch.PR != 9 {
		t.Errorf("changes.json pr = %d, want 9", ch.PR)
	}
}

// TestShipAdoptReviewerWarningIsNonFatal: the title and body went on but the
// reviewers could not be requested — ship warns and still records the PR.
func TestShipAdoptReviewerWarningIsNonFatal(t *testing.T) {
	dir, _ := shipAdoptFixture(t)
	shipAdoptInstall(t, ship.AdoptResult{BodyReplaced: true, Warning: "reviewers could not be requested"}, nil)

	out := shipAdoptRun(t)
	if !strings.Contains(out, "Warning: reviewers could not be requested") {
		t.Errorf("the reviewer shortfall must be narrated as a warning:\n%s", out)
	}
	if strings.Contains(out, "Reviewers requested") {
		t.Errorf("no reviewers were requested, so none may be narrated:\n%s", out)
	}
	if ch := loadChangesX(t, dir); ch.PR != 9 {
		t.Errorf("changes.json pr = %d, want 9", ch.PR)
	}
}
