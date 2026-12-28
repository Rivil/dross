package remote

// The directory on a granted host that holds everything dross installs there.
//
//	<parent of the granted workdir>/.dross-cache/<workdir's name>.toolchain/
//	  go/<v>, node/<v>, dotnet/<v>   a runtime at the version the repo pins
//	  go/current, ...                a link to the one in use
//	  bin/                           GOBIN
//	  npm/                           npm's global prefix
//	  staging/                       an install that is not finished
//	  manifest                       what was installed; see Installed
//
// It is beside the workdir, never in it, for the reason the leg trees are: what
// walks the workdir would walk Go's own sources too. Only the scripts dross runs
// have it on PATH (see useToolchain); the host's login PATH never does.

import (
	"fmt"
	"net/url"
	"path"
	"strings"
)

const (
	// toolchainBin and toolchainNpm are in the toolchain directory, as is one
	// directory per runtime with its currentLink.
	toolchainBin = "bin"
	toolchainNpm = "npm"
	currentLink  = "current"
	manifestFile = "manifest"
)

// ToolchainDir is this grant's toolchain directory. It is the same for the
// granted workdir, any subdirectory of it and any leg's tree, and ScratchBase
// does not move it.
//
// Another workdir beside this one that is itself called <name>.toolchain has its
// build cache at this path. Two such grants on one host must not share a parent,
// as with RunsRoot.
func ToolchainDir(t Target) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	dir := toolchainDir(t)
	if dir == "" {
		return "", fmt.Errorf("remote workdir %q has nothing beside it to keep a toolchain in: %w", t.grantedWorkdir(), ErrUnsafeTarget)
	}
	return dir, nil
}

// toolchainDir is ToolchainDir for a target that is already validated, and empty
// where there can be none: beside / there is nothing, and what would be beside a
// workdir called .dross-cache is inside it.
func toolchainDir(t Target) string {
	granted := t.grantedWorkdir()
	if granted == "/" || path.Base(granted) == cacheDirName {
		return ""
	}
	return path.Join(path.Dir(granted), cacheDirName, path.Base(granted)+".toolchain")
}

// useToolchain is one shell command that puts dir on PATH, if dir is there when
// the script runs. It always succeeds.
//
// A runtime comes before the installed tools, so nothing in bin or npm can stand
// in front of the pinned version. What would lead away from that version goes
// with it: GOROOT names another Go's files, and GOTOOLCHAIN may fetch another Go.
// Both are left as the host has them while dir holds no Go.
func useToolchain(dir string) string {
	q := func(elem ...string) string { return shellQuote(path.Join(append([]string{dir}, elem...)...)) }
	runtime := func(name, bin, env string) string {
		return "if [ -d " + q(name, currentLink) + " ]; then PATH=" + q(name, currentLink, bin) + `:"$PATH"; ` + env + "fi; "
	}
	return "if [ -d " + q() + " ]; then " +
		// An empty entry on PATH is the current directory, so none is made.
		"export PATH=" + q(toolchainBin) + ":" + q(toolchainNpm, "bin") + `"${PATH:+:$PATH}"; ` +
		runtime("go", "bin", "unset GOROOT; export GOTOOLCHAIN=local; ") +
		runtime("node", "bin", "") +
		runtime("dotnet", "", "export DOTNET_ROOT="+q("dotnet", currentLink)+"; ") +
		"fi"
}

// InstalledKind is what a manifest row is about.
type InstalledKind string

const (
	InstalledRuntime InstalledKind = "runtime"
	InstalledTool    InstalledKind = "tool"
	// InstalledLine is a lane's own install line. What it put outside the
	// toolchain directory is not known.
	InstalledLine InstalledKind = "line"
)

// Installed is one row of the manifest.
//
// A row is one line: the five fields, each escaped so that it holds no tab or
// newline, and a closing ".", all separated by tabs. A row without the closing
// field was cut off and does not count.
type Installed struct {
	Kind InstalledKind
	// Name is the runtime, the tool, or the lane a line belongs to.
	Name string
	// Version is empty for a line.
	Version string
	// Spec is what was installed, in the installer's own words. For a line it is
	// the line. It is empty while a runtime or a tool is unfinished.
	Spec string
	// With is the version of the runtime a tool was installed with.
	With string
}

const manifestRowEnd = "."

// Unfinished reports whether i is a runtime or a tool whose change may have been
// cut off with only a part of it done. Such a row is written just before the
// change touches what runs find, and the full row, or none, takes its place at
// the end. Until then what is there counts for no version, so that the next
// bootstrap does the change again.
func (i Installed) Unfinished() bool {
	return i.Kind != InstalledLine && i.Spec == ""
}

// started is the row of i while it is unfinished.
func (i Installed) started() Installed {
	i.Spec = ""
	return i
}

func (i Installed) validate() error {
	switch i.Kind {
	case InstalledRuntime, InstalledTool, InstalledLine:
	default:
		return fmt.Errorf("remote: %q is not a kind of install", i.Kind)
	}
	if i.Name == "" {
		return fmt.Errorf("remote: an installed %s has no name", i.Kind)
	}
	return nil
}

func (i Installed) row() string {
	return strings.Join([]string{
		string(i.Kind), url.QueryEscape(i.Name), url.QueryEscape(i.Version),
		url.QueryEscape(i.Spec), url.QueryEscape(i.With), manifestRowEnd,
	}, "\t")
}

// sameRow is the awk condition that holds for the row i replaces. A runtime or a
// tool has one row, whatever its version. A lane has one for each of its lines.
//
// The values are compared as the row spells them, where no character means
// anything to awk or to the shell.
func (i Installed) sameRow() string {
	same := `$1 == "` + string(i.Kind) + `" && $2 == "` + url.QueryEscape(i.Name) + `"`
	if i.Kind == InstalledLine {
		same += ` && $4 == "` + url.QueryEscape(i.Spec) + `"`
	}
	return same
}

// otherRows is the command that prints the manifest without the row i replaces.
func (i Installed) otherRows(manifest string) string {
	return `awk -F '\t' ` + shellQuote(`$NF == "`+manifestRowEnd+`" && !(`+i.sameRow()+`)`) + " " + shellQuote(manifest)
}

// rowsUnfinished is the command that prints the manifest with i's row, if there is
// one, unfinished: as it is, but for an empty Spec.
func (i Installed) rowsUnfinished(manifest string) string {
	return `awk -F '\t' -v 'OFS=\t' ` + shellQuote(i.sameRow()+` { $4 = "" } $NF == "`+manifestRowEnd+`"`) + " " + shellQuote(manifest)
}

// ManifestPut is one shell command that records i in the manifest, in place of
// the row it had. The manifest is replaced whole: when the command fails, it is
// as it was.
func ManifestPut(t Target, i Installed) (string, error) {
	dir, err := ToolchainDir(t)
	if err != nil {
		return "", err
	}
	if err := i.validate(); err != nil {
		return "", err
	}
	manifest := path.Join(dir, manifestFile)
	return "{ mkdir -p " + shellQuote(dir) + " && " +
		writeWhole("{ { [ ! -e "+shellQuote(manifest)+" ] || "+i.otherRows(manifest)+"; } && "+
			`printf '%s\n' `+shellQuote(i.row())+"; }", manifest) + "; }", nil
}

// ManifestDrop is one shell command that takes i's row out of the manifest. Only
// what tells i's row from the others has to be set. Dropping what is not there
// succeeds.
func ManifestDrop(t Target, i Installed) (string, error) {
	return manifestRewrite(t, i, Installed.otherRows)
}

// manifestUnfinish is one shell command that makes i's row an unfinished one and
// keeps the version in it. i is as for ManifestDrop, and without a row there is
// nothing to do.
func manifestUnfinish(t Target, i Installed) (string, error) {
	return manifestRewrite(t, i, Installed.rowsUnfinished)
}

// manifestRewrite puts what rows prints in place of the manifest, if there is one.
func manifestRewrite(t Target, i Installed, rows func(i Installed, manifest string) string) (string, error) {
	dir, err := ToolchainDir(t)
	if err != nil {
		return "", err
	}
	if err := i.validate(); err != nil {
		return "", err
	}
	manifest := path.Join(dir, manifestFile)
	return "{ [ ! -e " + shellQuote(manifest) + " ] || { " + writeWhole(rows(i, manifest), manifest) + "; }; }", nil
}

// ParseManifest reads the rows of a manifest in their order. A line that is not a
// whole row is left out: one that was cut off, or what a login shell printed.
//
// The values are the host's, so any byte can be in them.
func ParseManifest(text string) []Installed {
	var out []Installed
	for _, line := range strings.Split(text, "\n") {
		if i, ok := parseInstalled(line); ok {
			out = append(out, i)
		}
	}
	return out
}

func parseInstalled(line string) (Installed, bool) {
	f := strings.Split(line, "\t")
	if len(f) != 6 || f[5] != manifestRowEnd {
		return Installed{}, false
	}
	for n := 1; n < 5; n++ {
		v, err := url.QueryUnescape(f[n])
		if err != nil {
			return Installed{}, false
		}
		f[n] = v
	}
	i := Installed{Kind: InstalledKind(f[0]), Name: f[1], Version: f[2], Spec: f[3], With: f[4]}
	return i, i.validate() == nil
}
