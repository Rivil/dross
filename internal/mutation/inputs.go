package mutation

import (
	"path"
	"slices"
	"strings"
)

// This file says what a changed path means to a mutation tool: whether results
// the tool already produced can still stand after it (locked full_triggers,
// go_test_change and stryker_test_change). It judges by the path alone and
// reads nothing.

// InputKind is what one path is to one tool.
type InputKind int

const (
	// InputOther: nothing dross knows how to judge. A change to it is carried
	// past, and the caller has to say so.
	InputOther InputKind = iota
	// InputSource: code the tool can mutate.
	InputSource
	// InputTest: test code. What a change to it does depends on the change.
	InputTest
	// InputTestdata: a fixture of the Go package in Input.Dir, which counts as
	// an edited test of that package.
	InputTestdata
	// InputFullTrigger: the tool's config, or what decides its dependencies. It
	// can change the result of every file.
	InputFullTrigger
)

// Input is ClassifyInput's answer.
type Input struct {
	Kind InputKind
	// Dir is the directory of the Go package the path belongs to, "." at the
	// root. For testdata that is the directory holding testdata/. Set for
	// gremlins' source, test and testdata paths only: no other tool's results
	// can be told apart by package.
	Dir string
}

// goModuleFiles decide which code a Go build and its tests are made of.
var goModuleFiles = []string{"go.mod", "go.sum", "go.work", "go.work.sum"}

// bunLockfiles are missing from nodeLockfiles, which lists only the package
// managers whose installs dross keeps. A change to one moves the dependencies
// all the same.
var bunLockfiles = []string{"bun.lock", "bun.lockb"}

// dotnetProjectFiles and dotnetProjectExts are what a .NET build reads besides
// its sources: projects, solutions, shared properties and package versions.
var (
	dotnetProjectFiles = []string{"packages.lock.json", "packages.config", "nuget.config", "global.json"}
	dotnetProjectExts  = []string{".csproj", ".sln", ".slnx", ".props", ".targets"}
)

// ClassifyInput says what file is to the named tool. file is slash-separated and
// relative to the project root; one above the root starts with "../". An unknown
// tool has no inputs: every path is InputOther.
func ClassifyInput(tool, file string) Input {
	file = cleanRel(file)
	switch tool {
	case "gremlins":
		return gremlinsInput(file)
	case "stryker":
		return Input{Kind: strykerInput(file)}
	case "stryker-net":
		return Input{Kind: strykerNetInput(file)}
	}
	return Input{}
}

// gremlinsInput asks about testdata first: a go.mod or a _test.go in there is a
// fixture, not part of the build.
func gremlinsInput(file string) Input {
	dir, base := path.Dir(file), path.Base(file)
	if owner, ok := testdataOwner(dir); ok {
		if goIgnoredDir(owner) {
			return Input{}
		}
		return Input{Kind: InputTestdata, Dir: owner}
	}
	if slices.Contains(goModuleFiles, base) || slices.Contains(GremlinsConfigNames, base) {
		return Input{Kind: InputFullTrigger}
	}
	if path.Ext(base) != ".go" || goIgnoredDir(dir) {
		return Input{}
	}
	if isGoSource(base) {
		return Input{Kind: InputSource, Dir: dir}
	}
	return Input{Kind: InputTest, Dir: dir}
}

// testdataOwner is the directory holding the outermost testdata/ of dir, and
// false when dir is in none.
func testdataOwner(dir string) (string, bool) {
	segs := strings.Split(dir, "/")
	at := slices.Index(segs, "testdata")
	if at < 0 {
		return "", false
	}
	return path.Join(".", path.Join(segs[:at]...)), true
}

// strykerInput leaves a testdata/ directory out altogether. It is a Go
// convention, and a package.json below one is a fixture of that Go package:
// taking it for the project's own would measure the whole leg again for it.
func strykerInput(file string) InputKind {
	dir, base := path.Dir(file), path.Base(file)
	if _, ok := testdataOwner(dir); ok {
		return InputOther
	}
	if base == "package.json" || slices.Contains(bunLockfiles, base) || isStrykerConfig(base) {
		return InputFullTrigger
	}
	for _, names := range nodeLockfiles {
		if slices.Contains(names, base) {
			return InputFullTrigger
		}
	}
	// Any extension but the other legs' languages: a snapshot, or a fixture in
	// __tests__, decides what the tests beside it find.
	if ext := strings.ToLower(path.Ext(base)); ext != ".go" && ext != ".cs" && isStrykerTestFile(file) {
		return InputTest
	}
	if (&Stryker{}).Supports(file) {
		return InputSource
	}
	return InputOther
}

// isStrykerConfig matches every spelling Stryker looks its config up under:
// stryker.config.* and stryker.conf.*, either of them hidden.
func isStrykerConfig(base string) bool {
	base = strings.TrimPrefix(base, ".")
	return strings.HasPrefix(base, "stryker.config.") || strings.HasPrefix(base, "stryker.conf.")
}

// strykerNetInput has no source or test kind. Stryker.NET mutates a whole
// project whatever files it is given, so there is no smaller run for a change to
// ask for.
func strykerNetInput(file string) InputKind {
	base := strings.ToLower(path.Base(file))
	ext := path.Ext(base)
	if ext == ".cs" || strings.HasPrefix(base, "stryker-config.") ||
		slices.Contains(dotnetProjectExts, ext) || slices.Contains(dotnetProjectFiles, base) {
		return InputFullTrigger
	}
	return InputOther
}
