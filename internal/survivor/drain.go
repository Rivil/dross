package survivor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Rivil/dross/internal/mutation"
)

// drain.go holds `dross survivor drain`'s toolchain spawns and its raw-report
// reading. Both spawns — package discovery and the coverage pass — run the
// repo's own toolchain over its own packages, so every caller checks consent
// first; the exec-consent audit proves each site here is reached only through
// the gated drain command.

// GoListDirs lists every package directory in the module at repoRoot.
func GoListDirs(repoRoot string) ([]string, error) {
	cmd := exec.Command("go", "list", "-f", "{{.Dir}}", "./...")
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list ./...: %w", err)
	}
	var dirs []string
	//dross:taint-cleared go list -f {{.Dir}} prints one package directory per line; each becomes a gremlins package path, and nothing else of go's output is kept
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			dirs = append(dirs, line)
		}
	}
	return dirs, nil
}

// RunCoverageProfile runs `go test -coverprofile` over pkgs and parses the
// result. A failure is not fatal: coverage is EVIDENCE, and a drain that
// refused to run without it would be less useful than one that reports
// unknown — as long as unknown never reads as "not covered", which is
// Profile's contract.
//
// The profile is written to a fresh temp dir per run. A fixed path would let a
// run that never produced a profile — no `go` on PATH — parse the one a
// previous run left behind, and report stale coverage as this run's.
func RunCoverageProfile(repoRoot string, pkgs []string) *Profile {
	dir, err := os.MkdirTemp("", "dross-drain-cover-")
	if err != nil {
		return nil
	}
	defer func() { _ = os.RemoveAll(dir) }()
	out := filepath.Join(dir, "cover.out")
	args := append([]string{"test", "-count=1", "-coverprofile=" + out}, pkgs...)
	cmd := exec.Command("go", args...)
	cmd.Dir = repoRoot
	// Output is discarded: a failing suite still produces a usable profile for
	// the packages that did run, and the drain is not a test runner.
	_ = cmd.Run()
	prof, err := ParseProfile(out)
	if err != nil {
		return nil
	}
	return prof
}

// RawMutant is one survivor read out of a raw gremlins report, with what the
// tool said about its coverage.
type RawMutant struct {
	File string
	Line int
	// Column is the mutant's column, 0 when the report has none.
	Column int
	Op     string
	// NotCovered is the tool's own NOT COVERED status. Kept because the
	// attribution ceiling is the DISAGREEMENT between this and go-cover, and a
	// deriver that only saw one of the two could not detect it.
	NotCovered bool
}

// ReadRawReport parses one gremlins report and returns its survivors with
// repo-relative paths. pkg may be empty, in which case paths are left as the
// tool wrote them. Which of them are anybody's debt — the testdata scope rule —
// is the caller's to apply.
func ReadRawReport(path, pkg string) ([]RawMutant, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	rep, err := mutation.ParseGremlinsJSON(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if pkg != "" {
		mutation.RePrefixGremlinsFiles(rep, pkg)
	}
	// Each row keeps its own column and NOT COVERED status: the attribution
	// ceiling turns on what the tool said about this exact mutant, and one line
	// can hold a LIVED and a NOT COVERED one.
	out := make([]RawMutant, 0, len(rep.Surviving))
	for _, m := range rep.Surviving {
		out = append(out, RawMutant{
			File: m.File, Line: m.Line, Column: m.Column, Op: m.Op, NotCovered: m.NotCovered,
		})
	}
	return out, nil
}
