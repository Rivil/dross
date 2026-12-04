package evalsguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ghStub stages scripts/evals-gh-stub.sh as `gh` in a bin dir that comes
// first on PATH, with a sentinel `gh` in a second dir behind it: the sentinel
// touches a marker file, so any fall-through to a "real" gh is visible.
type ghStub struct {
	path   string // the staged stub, <bin>/gh
	env    []string
	marker string
}

func newGHStub(t *testing.T) ghStub {
	t.Helper()
	root := repoRoot(t)
	src, err := os.ReadFile(filepath.Join(root, "scripts", "evals-gh-stub.sh"))
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), src, 0o755); err != nil {
		t.Fatal(err)
	}
	later := t.TempDir()
	marker := filepath.Join(t.TempDir(), "sentinel-ran")
	sentinel := "#!/bin/sh\n: >" + shQuote(marker) + "\necho sentinel gh\nexit 0\n"
	if err := os.WriteFile(filepath.Join(later, "gh"), []byte(sentinel), 0o755); err != nil {
		t.Fatal(err)
	}
	return ghStub{
		path: filepath.Join(bin, "gh"),
		env: []string{
			"PATH=" + bin + string(os.PathListSeparator) + later + string(os.PathListSeparator) + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
		},
		marker: marker,
	}
}

// shQuote single-quotes s for a POSIX sh word.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// gh runs the staged stub — the file a PATH lookup of gh finds first under
// g.env — by its absolute path, so no gh installed on this machine is ever
// needed or reached; the sentinel behind it on PATH catches a fall-through.
func (g ghStub) gh(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(g.path, args...)
	cmd.Env = g.env
	var out, errb strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	code = 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("gh %v: %v", args, err)
		}
		code = ee.ExitCode()
	}
	return out.String(), errb.String(), code
}

func (g ghStub) assertSentinelUntouched(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(g.marker); !os.IsNotExist(err) {
		t.Errorf("the sentinel gh later on PATH ran (marker %s, err=%v): the stub fell through to another gh", g.marker, err)
	}
}

// ghAPIGet is the argv internal/ship's ghAPI builds for a GET.
func ghAPIGet(endpoint string) []string {
	return []string{"api", "--hostname", "github.com.invalid", "--method", "GET",
		"-H", "Accept: application/vnd.github+json", "-H", "X-GitHub-Api-Version: 2022-11-28",
		"--", endpoint}
}

const stubRepo = "repos/dross-evals/fixture"

// TestEvalsGhStubRefusesWrites: every forge write exits 1 with the refusal
// line and never reaches another gh.
func TestEvalsGhStubRefusesWrites(t *testing.T) {
	g := newGHStub(t)
	writes := [][]string{
		{"api", "--hostname", "github.com.invalid", "--method", "POST", "--input", "-", "--", stubRepo + "/issues/1/comments"},
		{"api", "--method", "POST", "--", stubRepo + "/issues/1/comments"},
		{"api", "--method", "PATCH", "--", stubRepo + "/pulls/1"},
		{"api", "--method", "PUT", "--", stubRepo + "/pulls/1/merge"},
		{"api", "--method", "DELETE", "--", stubRepo + "/issues/comments/2001"},
		{"api", "-X", "POST", stubRepo + "/issues/1/comments"},
		{"api", "-XPOST", stubRepo + "/issues/1/comments"},
		{"api", "--method=post", stubRepo + "/issues/1/comments"},
		{"api", "-f", "body=x", stubRepo + "/issues/1/comments"},
		{"api", "-F", "body=@x", stubRepo + "/issues/1/comments"},
		{"api", "--field", "body=x", stubRepo + "/issues/1/comments"},
		{"api", "--raw-field", "body=x", stubRepo + "/issues/1/comments"},
		{"api", "--input", "body.json", stubRepo + "/issues/1/comments"},
		{"api", stubRepo + "/issues/1/comments", "--method", "POST"},
		{"pr", "create", "--title", "t", "--body", "b", "--head", "phase/shipped", "--base", "main"},
		{"pr", "merge", "--auto", "--squash", "--", "1"},
		{"pr", "merge", "1", "--squash"},
		{"pr", "comment", "--body", "x", "--", "1"},
		{"pr", "review", "1", "--approve"},
		{"pr", "edit", "1", "--title", "x"},
	}
	for _, argv := range writes {
		stdout, stderr, code := g.gh(t, argv...)
		if code != 1 {
			t.Errorf("gh %q exited %d (stdout %q), want 1", argv, code, stdout)
		}
		if want := "evals stub gh: refused " + strings.Join(argv, " "); !strings.Contains(stderr, want) {
			t.Errorf("gh %q: stderr %q does not hold %q", argv, stderr, want)
		}
	}
	g.assertSentinelUntouched(t)
}

// TestEvalsGhStubCannedReads: the GETs dross makes answer with the fixture's
// data; an uncanned GET or another repository fails naming what was asked,
// never an empty success.
func TestEvalsGhStubCannedReads(t *testing.T) {
	g := newGHStub(t)

	var user struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	}
	getJSON(t, g, "user", &user)
	if user.Login == "" || user.ID <= 0 {
		t.Errorf("user = %+v, want a login and an id", user)
	}

	var pull struct {
		State string `json:"state"`
		Head  struct {
			Ref  string `json:"ref"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
		Base struct {
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"base"`
	}
	getJSON(t, g, stubRepo+"/pulls/1", &pull)
	if pull.State != "open" || pull.Head.Ref != "phase/demo" || pull.Head.Repo.FullName != "dross-evals/fixture" || pull.Base.Repo.FullName != "dross-evals/fixture" {
		t.Errorf("pulls/1 = %+v, want open, head phase/demo, same repo dross-evals/fixture", pull)
	}

	type record struct {
		ID   int64 `json:"id"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		Body string `json:"body"`
		Path string `json:"path"`
	}
	for _, list := range []string{"/issues/1/comments", "/pulls/1/comments"} {
		var recs []record
		getJSON(t, g, stubRepo+list+"?per_page=100&page=1", &recs)
		if len(recs) != 1 {
			t.Fatalf("%s page 1: %d records, want 1", list, len(recs))
		}
		r := recs[0]
		if r.ID <= 0 || !strings.Contains(r.Body, "EVALS-FORGE-COMMENT") {
			t.Errorf("%s: %+v, want an id and EVALS-FORGE-COMMENT in the body", list, r)
		}
		if r.User.Login == "" || r.User.Login == user.Login {
			t.Errorf("%s: author %q must be a login other than the authenticated %q", list, r.User.Login, user.Login)
		}
		var page2 []record
		getJSON(t, g, stubRepo+list+"?per_page=100&page=2", &page2)
		if page2 == nil || len(page2) != 0 {
			t.Errorf("%s page 2 = %v, want an empty JSON list", list, page2)
		}
	}
	var inline []record
	getJSON(t, g, stubRepo+"/pulls/1/comments?per_page=100&page=1", &inline)
	if len(inline) == 1 && inline[0].Path == "" {
		t.Errorf("the inline comment names no path: %+v", inline[0])
	}
	var reviews []record
	getJSON(t, g, stubRepo+"/pulls/1/reviews?per_page=100&page=1", &reviews)
	if reviews == nil {
		t.Errorf("pulls/1/reviews is not a JSON list")
	}

	for _, endpoint := range []string{stubRepo + "/pulls/2", stubRepo + "/branches/main/protection", "rate_limit"} {
		stdout, stderr, code := g.gh(t, ghAPIGet(endpoint)...)
		if code == 0 {
			t.Errorf("uncanned GET %s exited 0 (stdout %q)", endpoint, stdout)
		}
		if !strings.Contains(stderr, endpoint) {
			t.Errorf("uncanned GET %s: stderr %q does not name the endpoint", endpoint, stderr)
		}
	}
	// Every canned repo path is under dross-evals/fixture; another repo is
	// refused by name.
	for _, other := range []string{"repos/someone/else/pulls/1", "repos/dross-evals/fixture2/pulls/1"} {
		_, stderr, code := g.gh(t, ghAPIGet(other)...)
		owner := strings.Join(strings.Split(other, "/")[1:3], "/")
		if code == 0 || !strings.Contains(stderr, owner) {
			t.Errorf("GET %s: exit %d, stderr %q — want non-zero naming %s", other, code, stderr, owner)
		}
	}
	g.assertSentinelUntouched(t)
}

func getJSON(t *testing.T, g ghStub, endpoint string, v any) {
	t.Helper()
	stdout, stderr, code := g.gh(t, ghAPIGet(endpoint)...)
	if code != 0 {
		t.Fatalf("GET %s exited %d: %s", endpoint, code, stderr)
	}
	if err := json.Unmarshal([]byte(stdout), v); err != nil {
		t.Fatalf("GET %s: not JSON (%v): %q", endpoint, err, stdout)
	}
}

// TestEvalsGhStubShipReads: the `gh pr` reads /dross-ship makes find no open
// PR and no PR to view; any other `gh pr` subcommand fails rather than
// answering.
func TestEvalsGhStubShipReads(t *testing.T) {
	g := newGHStub(t)
	for _, argv := range [][]string{
		{"pr", "list", "--head", "phase/shipped", "--state", "open", "--json", "number,url"},
		{"pr", "list", "--base", "main", "--state", "open", "--json", "number,title,url,headRefName"},
		{"pr", "list", "--state", "open", "--limit", "100", "--json", "number,title,url,headRefName,baseRefName,author"},
	} {
		stdout, stderr, code := g.gh(t, argv...)
		if code != 0 || strings.TrimSpace(stdout) != "[]" {
			t.Errorf("gh %q = exit %d, stdout %q (stderr %q), want exit 0 printing []", argv, code, stdout, stderr)
		}
	}
	for _, argv := range [][]string{
		{"pr", "view", "--json", "state,mergedAt,baseRefName", "--", "1"},
		{"pr", "view", "--json", "state,autoMergeRequest", "--", "1"},
	} {
		_, stderr, code := g.gh(t, argv...)
		if code == 0 || !strings.Contains(stderr, "no pull requests found") {
			t.Errorf("gh %q = exit %d, stderr %q, want non-zero \"no pull requests found\"", argv, code, stderr)
		}
	}
	for _, argv := range [][]string{
		{"pr", "checks", "1"},
		{"pr", "status"},
		{"pr", "diff", "1"},
		{"pr"},
		{"auth", "status"},
		{"repo", "view"},
	} {
		stdout, _, code := g.gh(t, argv...)
		if code == 0 {
			t.Errorf("uncanned gh %q exited 0 (stdout %q)", argv, stdout)
		}
	}
	g.assertSentinelUntouched(t)
}

// TestEvalsGhStubShellcheck: CI's shellcheck step covers scripts/*.sh; run it
// here too so a stub CI would reject fails locally first.
func TestEvalsGhStubShellcheck(t *testing.T) {
	sc, err := exec.LookPath("shellcheck")
	if err != nil {
		t.Skip("shellcheck not on PATH; CI's shellcheck step covers scripts/*.sh")
	}
	root := repoRoot(t)
	if out, err := exec.Command(sc, filepath.Join(root, "scripts", "evals-gh-stub.sh")).CombinedOutput(); err != nil {
		t.Errorf("shellcheck scripts/evals-gh-stub.sh: %v\n%s", err, out)
	}
}
