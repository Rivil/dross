package mutation

import (
	"path"
	"strings"
)

// Static exclusions for the Stryker leg: what a path alone says must never
// reach --mutate.

var _ StaticExcluder = (*Stryker)(nil)

// StaticExclusion classifies file before any process runs. A test file is
// reported as one even when its path also holds a comma: the first reason is
// the one a reader acts on.
func (s *Stryker) StaticExclusion(file string) (ExclusionReason, bool) {
	if isStrykerTestFile(file) {
		return ExcludedTestFile, true
	}
	if strings.Contains(file, ",") {
		return ExcludedCommaPath, true
	}
	return "", false
}

// isStrykerTestFile reports whether file is test code by the locked
// test_file_patterns union: a basename shaped *.spec.* or *.test.*, or any
// directory segment named __tests__.
//
// The union is deliberately a SUPERSET of Stryker's own default negations,
//
//	{src,lib}/**/!(*.+(s|S)pec|*.+(t|T)est).<ext>
//	!{src,lib}/**/__tests__/**/*.<ext>
//
// which miss *.test.svelte.ts (Stryker only looks at the segment right before
// the final extension) while the basename patterns alone miss __tests__/.
// TestStrykerTestFilesCoverStrykerDefaultNegations holds the superset claim
// against the installed Stryker, so a Stryker bump that widens its default
// reds a test rather than mutating test code.
//
// Paths are repo-relative and slash-separated, as verify hands them over.
func isStrykerTestFile(file string) bool {
	dir, base := path.Split(file)
	for _, seg := range strings.Split(dir, "/") {
		if seg == "__tests__" {
			return true
		}
	}
	// *.spec.* / *.test.*: a dot-separated segment that is neither the first
	// (test.ts is not a test file) nor the last (the extension).
	segs := strings.Split(base, ".")
	for i := 1; i < len(segs)-1; i++ {
		if isTestMarker(segs[i]) {
			return true
		}
	}
	return false
}

// isTestMarker matches one basename segment against Stryker's casing:
// +(s|S)pec and +(t|T)est — one or more of the case-varied initial, then the
// rest in lower case. spec-helper, contest and latest are not markers.
func isTestMarker(seg string) bool {
	for _, m := range [...]struct{ initial, rest string }{{"sS", "pec"}, {"tT", "est"}} {
		head := strings.TrimLeft(seg, m.initial)
		if head != seg && head == m.rest {
			return true
		}
	}
	return false
}
