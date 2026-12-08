package ship

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// ghrunBanner is the notice gh 2.105 prints on stderr after a good answer.
const ghrunBanner = "Event subscriptions are in preview. Run `gh event listen` to try them."

// ghrunStub points ghCommand at a shell that writes stdout and stderr as
// given and exits with code, and captures ghStderr; both are restored when
// the test ends.
func ghrunStub(t *testing.T, stdout, stderr string, code int) *bytes.Buffer {
	t.Helper()
	prev, prevErr := ghCommand, ghStderr
	t.Cleanup(func() { ghCommand, ghStderr = prev, prevErr })
	var captured bytes.Buffer
	ghStderr = &captured
	ghCommand = func(...string) *exec.Cmd {
		c := exec.Command("sh", "-c", `printf '%s' "$GHRUN_OUT"; printf '%s\n' "$GHRUN_ERR" >&2; exit "$GHRUN_CODE"`)
		c.Env = append(os.Environ(), "GHRUN_OUT="+stdout, "GHRUN_ERR="+stderr, "GHRUN_CODE="+strconv.Itoa(code))
		return c
	}
	return &captured
}

// TestGhJSONReadersIgnoreStderrBanner (c-1): gh exits 0 with valid JSON on
// stdout and its preview banner on stderr. Each reader decodes its value; one
// still parsing the merged streams fails its subtest.
func TestGhJSONReadersIgnoreStderrBanner(t *testing.T) {
	t.Run("pr list --head", func(t *testing.T) {
		ghrunStub(t, `[{"number":9,"url":"https://github.com/o/r/pull/9"}]`, ghrunBanner, 0)
		got, err := gitHubOpenPRByHead("pr/x")
		if err != nil {
			t.Fatalf("gitHubOpenPRByHead: %v", err)
		}
		if got == nil || got.Number != 9 || got.URL != "https://github.com/o/r/pull/9" {
			t.Errorf("got %+v, want #9", got)
		}
	})
	t.Run("pr list --base", func(t *testing.T) {
		ghrunStub(t, `[{"number":4,"title":"t","url":"u","headRefName":"phase/y"}]`, ghrunBanner, 0)
		got, err := gitHubOpenPRsTargeting("main")
		if err != nil {
			t.Fatalf("gitHubOpenPRsTargeting: %v", err)
		}
		if len(got) != 1 || got[0].Number != 4 || got[0].HeadRefName != "phase/y" {
			t.Errorf("got %+v, want one PR #4 from phase/y", got)
		}
	})
	t.Run("pr view", func(t *testing.T) {
		ghrunStub(t, `{"state":"MERGED","mergedAt":"2026-12-01T00:00:00Z","baseRefName":"main"}`, ghrunBanner, 0)
		got, err := gitHubPRStatus(OpenOpts{Provider: "github", PRNumber: 7})
		if err != nil {
			t.Fatalf("gitHubPRStatus: %v", err)
		}
		if !got.Merged || got.BaseRef != "main" {
			t.Errorf("got %+v, want merged into main", got)
		}
	})
}

// TestGhJSONReadersSurfaceStderrOnFailure (c-1): a gh that fails with its
// words on stderr only still shows them to the user — on ghStderr, never in
// the error, which names the subcommand and exit status.
func TestGhJSONReadersSurfaceStderrOnFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		verb string
		call func() error
	}{
		{"pr list --head", "gh pr list --head pr/x", func() error { _, err := gitHubOpenPRByHead("pr/x"); return err }},
		{"pr list --base", "gh pr list --base main", func() error { _, err := gitHubOpenPRsTargeting("main"); return err }},
		{"pr view", "gh pr view #7", func() error {
			_, err := gitHubPRStatus(OpenOpts{Provider: "github", PRNumber: 7})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			captured := ghrunStub(t, "", "CANARY-STDERR", 1)
			err := tc.call()
			if err == nil {
				t.Fatal("a failing gh returned no error")
			}
			if !strings.Contains(err.Error(), tc.verb) || !strings.Contains(err.Error(), "exit status 1") {
				t.Errorf("err = %q, want %q and exit status 1", err, tc.verb)
			}
			if strings.Contains(err.Error(), "CANARY-STDERR") {
				t.Errorf("gh's stderr reached the error: %q", err)
			}
			if !strings.Contains(captured.String(), "CANARY-STDERR") {
				t.Errorf("ghStderr = %q, want gh's stderr surfaced there", captured.String())
			}
		})
	}
}

// TestGhOutputKeepsStreamsApartOnFailure: the *ghError a failed ghOutput
// returns holds stdout and stderr separately, still unwraps to the exec error,
// and its message carries neither stream.
func TestGhOutputKeepsStreamsApartOnFailure(t *testing.T) {
	captured := ghrunStub(t, "OUT-SIDE", "ERR-SIDE", 1)
	_, err := ghOutput("gh pr merge #3", "pr", "merge", "--", "3")
	var ge *ghError
	if !errors.As(err, &ge) {
		t.Fatalf("err = %v (%T), want a *ghError", err, err)
	}
	if string(ge.Stdout) != "OUT-SIDE" || strings.TrimSpace(string(ge.Stderr)) != "ERR-SIDE" {
		t.Errorf("streams = %q / %q, want OUT-SIDE / ERR-SIDE", ge.Stdout, ge.Stderr)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Errorf("err = %v, want it to unwrap to *exec.ExitError", err)
	}
	if strings.Contains(err.Error(), "OUT-SIDE") || strings.Contains(err.Error(), "ERR-SIDE") {
		t.Errorf("a stream reached the error: %q", err)
	}
	s := captured.String()
	if i, j := strings.Index(s, "ERR-SIDE"), strings.Index(s, "OUT-SIDE"); i < 0 || j < 0 || i > j {
		t.Errorf("ghStderr = %q, want stderr then stdout", s)
	}
}

// TestGhPRStatusUnparseableOutputGoesToStderr: garbage on stdout from
// `gh pr view` is printed, and the error is the fixed prose.
func TestGhPRStatusUnparseableOutputGoesToStderr(t *testing.T) {
	captured := ghrunStub(t, "CANARY-JSON{", "", 0)
	_, err := gitHubPRStatus(OpenOpts{Provider: "github", PRNumber: 7})
	if err == nil || !strings.Contains(err.Error(), "not the JSON it promises") || strings.Contains(err.Error(), "CANARY-JSON") {
		t.Errorf("err = %v, want the fixed prose without gh's output", err)
	}
	if err != nil && !strings.Contains(err.Error(), "gh pr view #7") {
		t.Errorf("err = %q, want the subcommand", err)
	}
	if !strings.Contains(captured.String(), "CANARY-JSON") {
		t.Errorf("ghStderr = %q, want the unparseable output there", captured.String())
	}
}

// ghrunMergedStreamAllowed lists the files still allowed a func that both
// merges gh's streams and decodes JSON. It is empty: automerge.go, the last,
// left it when its arm and view moved onto stdout-only reads (t-6).
var ghrunMergedStreamAllowed = map[string]bool{}

// ghrunMergedStreamReaders names every func in the parsed files that calls
// .CombinedOutput() and json.Unmarshal in the same body, as "file:func".
func ghrunMergedStreamReaders(fset *token.FileSet, files map[string]*ast.File) []string {
	var out []string
	for name, f := range files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var combined, unmarshal bool
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "CombinedOutput":
					combined = true
				case "Unmarshal":
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "json" {
						unmarshal = true
					}
				}
				return true
			})
			if combined && unmarshal {
				out = append(out, name+":"+fn.Name.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// TestGhJSONReadersNeverMergeStreams (c-1): no non-test func in this package
// both merges gh's streams and parses JSON — a JSON reader reads stdout alone,
// through ghOutput.
func TestGhJSONReadersNeverMergeStreams(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || ghrunMergedStreamAllowed[name] {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = f
	}
	if len(files) == 0 {
		t.Fatal("parsed no source files — the guard is looking in the wrong place")
	}
	for _, r := range ghrunMergedStreamReaders(fset, files) {
		t.Errorf("%s merges gh's stdout and stderr and decodes JSON — read through ghOutput", r)
	}
}

// TestGhJSONReadersGuardCatchesAMergedReader: the guard is not vacuous — the
// shape gitHubPRStatus had before ghOutput is named.
func TestGhJSONReadersGuardCatchesAMergedReader(t *testing.T) {
	const src = `package ship
import "encoding/json"
func gitHubPRStatus() error {
	cmd, _ := screenedGH("pr", "view")
	out, _ := cmd.CombinedOutput()
	var v struct{}
	return json.Unmarshal(out, &v)
}
func fine() error { out, _ := ghOutput("x"); var v struct{}; return json.Unmarshal(out, &v) }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "merged.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := ghrunMergedStreamReaders(fset, map[string]*ast.File{"merged.go": f})
	if len(got) != 1 || got[0] != "merged.go:gitHubPRStatus" {
		t.Errorf("guard found %v, want exactly [merged.go:gitHubPRStatus]", got)
	}
}
