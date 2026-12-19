package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/Rivil/dross/internal/mutation"
	"github.com/Rivil/dross/internal/pathfence"
	"github.com/Rivil/dross/internal/survivor"
	"github.com/Rivil/dross/internal/treefp"
	"github.com/Rivil/dross/internal/verify"
)

// measuredSource reads source files as a run measured them.
//
// A mutation report gives a survivor as a file and a line of the tree that was
// mutated. The work tree can move on before the report is read, by hours for a
// detached run, and the same line number then holds other code: the survivor
// would take that code's key, and any acceptance recorded for it.
//
// It falls back to the work tree when the measured tree cannot be read, and for
// a file that tree does not hold, which is one git ignores. printWorkTreeReads
// says when it did. Not for concurrent use.
type measuredSource struct {
	repoRoot string
	// tree is the measured tree. Empty when it cannot be read, and why says so.
	tree string
	why  string
	// files holds each file read so far, by repo-relative path: a package's
	// survivors share a few files, and one read of a tree is two git commands.
	files map[string]sourceFile
}

type sourceFile struct {
	src []byte
	err error
	// workTree says the text came from the work tree, not the measured one.
	workTree bool
}

// openMeasuredSource reads from m, or from the work tree when m names no tree
// this clone can still read.
func openMeasuredSource(repoRoot string, m treefp.Measured) *measuredSource {
	s := &measuredSource{repoRoot: repoRoot, files: map[string]sourceFile{}}
	if m.Tree == "" {
		s.why = "this run recorded no measured tree"
		return s
	}
	// The whole tree is checked here, once. A file missing from a half-pruned
	// tree would otherwise leave some survivors read from one tree and some from
	// the other.
	switch ok, err := treefp.Ensure(repoRoot, m.Tree, m.Commit); {
	case err != nil:
		s.why = fmt.Sprintf("the tree this run measured could not be read (%v)", err)
	case !ok:
		s.why = "the tree this run measured is gone from this clone"
	default:
		s.tree = m.Tree
	}
	return s
}

// useMeasuredSource points the gremlins leg's inapplicable filter at the tree
// the run measured, so it judges a line by the text that was mutated.
func useMeasuredSource(adapters []mutation.Adapter, repoRoot string, m treefp.Measured) {
	for _, a := range adapters {
		if g, ok := a.(*mutation.Gremlins); ok {
			g.Source = openMeasuredSource(repoRoot, m).Read
		}
	}
}

// Read returns what file, a repo-relative path a mutation tool reported, held
// when it was measured. A file that is nowhere is survivor.ErrSubjectGone.
func (s *measuredSource) Read(file string) ([]byte, error) {
	p, err := survivor.ContainReported(s.repoRoot, file)
	if err != nil {
		return nil, err
	}
	f, ok := s.files[p.Rel()]
	if !ok {
		f = s.load(p)
		s.files[p.Rel()] = f
	}
	return f.src, f.err
}

func (s *measuredSource) load(p pathfence.Contained) sourceFile {
	if s.tree != "" {
		// An error is not taken to the work tree: the tree was readable a moment
		// ago, so git failed, and the text there may not be what was measured.
		if src, ok, err := treefp.Blob(s.repoRoot, s.tree, p.Rel()); ok || err != nil {
			return sourceFile{src: src, err: err}
		}
	}
	src, err := pathfence.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return sourceFile{err: survivor.ErrSubjectGone}
	}
	return sourceFile{src: src, err: err, workTree: err == nil}
}

// Identify implements verify.Identifier over the measured text.
func (s *measuredSource) Identify(file string, line int, op string) (string, bool, error) {
	rel := reportedRel(s.repoRoot, file)
	src, err := s.Read(rel)
	if err != nil {
		return "", false, err
	}
	res, err := survivor.ResolveSource(src, rel, line, op)
	if err != nil {
		return "", false, err
	}
	return res.Key, res.Ambiguous, nil
}

// printWorkTreeReads says when t's survivors were looked up in the work tree
// rather than in what the run measured: there, an edit made since the run can
// give a survivor the identity of another line.
func (s *measuredSource) printWorkTreeReads(t *verify.Tests) {
	if s.tree == "" {
		measured := func(lr verify.LanguageRun) bool { return lr.Mutation != nil }
		if slices.ContainsFunc(t.Languages, measured) {
			Printf("verify: %s — survivors were identified from the work tree, where an edit since the run can change which code a line number means\n", s.why)
		}
		return
	}
	var names []string
	for _, name := range sortedMapKeys(s.files) {
		if s.files[name].workTree {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return
	}
	n, more := len(names), ""
	if n > scopeFileListCap {
		names, more = names[:scopeFileListCap], fmt.Sprintf(" (+%d more)", n-scopeFileListCap)
	}
	Printf("verify: the measured tree does not hold %d file(s) with survivors (ignored by git?) — they were read from the work tree: %s%s\n",
		n, strings.Join(names, ", "), more)
}
