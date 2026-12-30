package remote

// How a tool gets into the toolchain directory, and how a lane's own install line
// is pointed at it.
//
//	bin/<command>                     a Go tool, or a link to an npm tool's command
//	npm/dross/<tool>/<copy>/          an npm tool's own prefix
//	npm/                              where a lane's line puts a global npm package
//
// A tool is judged by its row in the manifest, so the full row is written last. An
// unfinished one (see Installed.Unfinished) goes before the first command that runs
// find. Cut off between the two, the tool is installed again; with no row at all it
// would be taken for the host's own, and no later pin would move it. A line has one
// row, and that is written first: what the line did cannot be known once it has
// started.

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// npmToolsDir is in the npm directory, away from what npm itself keeps there. An
// npm tool has a prefix of its own, and the links to it change over by a rename
// each. In one shared prefix npm would replace a package in place.
const npmToolsDir = "dross"

// ToolInstall is a built-in tool at one version.
type ToolInstall struct {
	Name    string
	Version string
	// Runtime is the one it is installed with, "go" or "node", and With that
	// runtime's version.
	Runtime, With string
	// Spec is what the installer is given: <package>@<version>.
	Spec string
}

var (
	toolNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	toolSpecRE = regexp.MustCompile(`^@?[A-Za-z0-9][A-Za-z0-9./_~-]*@v?[0-9][0-9A-Za-z.+-]*$`)
	toolVerRE  = regexp.MustCompile(`^v?[0-9][0-9A-Za-z.+-]*$`)
)

func (i ToolInstall) validate() error {
	switch {
	case !toolNameRE.MatchString(i.Name):
		return fmt.Errorf("remote: %q is not the name of a tool", i.Name)
	case i.Runtime != "go" && i.Runtime != "node":
		return fmt.Errorf("remote: %s: dross installs no tools with %q", i.Name, i.Runtime)
	case !toolVerRE.MatchString(i.Version):
		return fmt.Errorf("remote: %q is not an exact version of %s", i.Version, i.Name)
	case !toolSpecRE.MatchString(i.Spec) || !strings.HasSuffix(i.Spec, "@"+i.Version):
		return fmt.Errorf("remote: %q does not name %s at %s", i.Spec, i.Name, i.Version)
	case !versionRE.MatchString(i.With):
		return fmt.Errorf("remote: %q is not the version of %s that %s is installed with", i.With, i.Runtime, i.Name)
	}
	return nil
}

// loggedFunc defines `logged <why> <command>...`, which runs a command with its
// output in staging. When it fails the end of that is printed, without
// exclusivePrefix, and the change fails for the reason why.
const loggedFunc = `logged() {
local why=$1; shift
"$@" > "$staging/log" 2>&1 && return
tail -n 20 "$staging/log"
echo
fail "$why"
}
`

// enterFunc is what every remote script starts with (see writePreamble), for a
// change that has `fail`. The probe that planned this change looked the same way.
func enterFunc(t Target) string {
	var b strings.Builder
	b.WriteString("enter() {\n")
	writePreamble(&b, t)
	b.WriteString("\n}\nenter || fail " + shellQuote("could not enter "+t.Workdir) + "\n")
	return b.String()
}

// ownHome is what an install of a built-in tool runs in: a home and temporary
// files in staging, so that no setting and no cache of the host user's is read or
// written. A proxy or a registry is taken from the environment, the target's own
// included, and one set in the user's own files is not. It belongs in a subshell.
const ownHome = `export HOME="$staging/home" TMPDIR="$staging/tmp"
unset XDG_CONFIG_HOME XDG_CACHE_HOME XDG_DATA_HOME
mkdir "$HOME" "$TMPDIR" || exit 1
`

// goInstall is the function that builds a Go tool into staging.
//
// A tool may need a newer Go than the repo pins. For this build alone go may
// fetch one, into the module cache in staging, which goes with it. The checksum
// database is what vouches for that Go and for the tool's sources, so nothing the
// host user has set may turn it off. GOENV holds more of the same.
const goInstall = `install_tool() (
` + ownHome + `unset GOFLAGS GOPRIVATE GONOPROXY GONOSUMDB GONOSUMCHECK GOSUMDB GOINSECURE GOVCS GO111MODULE GOEXPERIMENT GOOS GOARCH
export GOENV=off GOWORK=off GOTOOLCHAIN=auto GOPATH="$staging/gopath" GOMODCACHE="$staging/gopath/mod" GOCACHE="$staging/gocache" GOBIN="$staging/new"
go install "$1"
)
`

// npmInstall is the function that installs an npm tool into the prefix it is
// given. That is where it stays: a package's install script may note the path.
const npmInstall = `install_tool() (
` + ownHome + `unset NODE_OPTIONS NPM_CONFIG_PREFIX npm_config_prefix
npm install --global --prefix "$2" --cache "$staging/cache" --no-audit --no-fund --no-update-notifier "$1"
)
`

// InstallToolScript builds the change that installs a tool, in place of the
// version that was, and records it. While a run is using the toolchain it changes
// nothing and names the run (see ExclusiveScript).
//
// It exits 1 when it cannot. The reason is on stdout, after the end of what the
// installer said. The version from before is then still there and still runs.
func InstallToolScript(t Target, i ToolInstall) (string, error) {
	dir, err := ToolchainDir(t)
	if err != nil {
		return "", err
	}
	if err := i.validate(); err != nil {
		return "", err
	}
	row := Installed{Kind: InstalledTool, Name: i.Name, Version: i.Version, Spec: i.Spec, With: i.With}
	put, err := ManifestPut(t, row)
	if err != nil {
		return "", err
	}
	started, err := ManifestPut(t, row.started())
	if err != nil {
		return "", err
	}
	what := i.Name + " " + i.Version
	q := shellQuote
	fail := func(why string) string { return "fail " + q(why) }
	start := changeFuncs(dir) + loggedFunc + enterFunc(t) +
		`bin=` + q(path.Join(dir, toolchainBin)) + ` home=` + q(path.Join(dir, toolchainNpm, npmToolsDir, i.Name)) + "\n"
	live := started + ` || ` + fail("could not record "+what) + "\n"
	end := put + ` || ` + fail("installed "+what+", but could not record it") + `
cd / && __dross_remove "$staging" || ` + fail("installed "+what+", but could not clear the staging directory") + "\n"

	if i.Runtime == "go" {
		return ExclusiveScript(t, start+goInstall+
			`need go awk tail
`+freshStaging+
			`logged `+q("could not install "+what)+` install_tool `+q(i.Spec)+`
[ -f new/`+i.Name+` ] || `+fail(i.Spec+" did not install a program called "+i.Name)+`
mkdir -p "$bin" || `+fail("could not make a directory for "+what)+`
`+live+`mv -f new/`+i.Name+` "$bin/`+i.Name+`" || `+fail("could not put "+what+" in place")+`
`+end)
	}
	return ExclusiveScript(t, start+npmInstall+
		`need npm awk tail readlink
`+freshStaging+
		// The same version is installed anew when Node changes, beside the copy that
		// is in use.
		`copy=`+q(i.Version)+`
in_use() {
for link in "$bin"/*; do
case "$(readlink "$link")" in "../npm/`+npmToolsDir+`/`+i.Name+`/$copy/"*) return 0 ;; esac
done
return 1
}
while in_use; do copy="$copy+"; done
__dross_remove "$home/$copy" && mkdir -p "$home" "$bin" || `+fail("could not make a directory for "+what)+`
`+
		`logged `+q("could not install "+what)+` install_tool `+q(i.Spec)+` "$home/$copy"
[ -e "$home/$copy/bin/`+i.Name+`" ] || `+fail(i.Spec+" did not install a program called "+i.Name)+`
`+live+`for command in "$home/$copy"/bin/*; do
command=${command##*/}
ln -s "../npm/`+npmToolsDir+`/`+i.Name+`/$copy/bin/$command" link && mv -f link "$bin/$command" || `+fail("could not switch to "+what)+`
done
for old in "$home"/*; do
[ "$old" = "$home/$copy" ] || __dross_remove "$old" || `+fail("could not remove what "+what+" replaces")+`
done
# A command that this version no longer has.
for old in "$bin"/*; do
if [ -L "$old" ] && [ ! -e "$old" ]; then
case "$(readlink "$old")" in "../npm/`+npmToolsDir+`/`+i.Name+`/"*) rm -f "$old" || `+fail("could not remove what "+what+" replaces")+` ;; esac
fi
done
`+end)
}

// InstallLineScript builds the change that runs a lane's own install line in t's
// workdir, with t's environment. Go's bin directory and npm's global prefix are
// the toolchain's, so what the usual lines install lands there.
//
// The caller has checked that the line may run here. It is recorded before it
// starts, and stays recorded however it ends: what it put elsewhere, only a
// person can remove. If that cannot be recorded, it does not run.
//
// It exits 1 when the line fails, with the end of its output on stdout.
func InstallLineScript(t Target, lane, line string) (string, error) {
	dir, err := ToolchainDir(t)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "-") || strings.ContainsRune(line, 0) {
		return "", fmt.Errorf("remote: lane %s: %q is not an install line sh could run", lane, line)
	}
	put, err := ManifestPut(t, Installed{Kind: InstalledLine, Name: lane, Spec: line})
	if err != nil {
		return "", err
	}
	q := shellQuote
	what := "the install line of lane " + lane
	var b strings.Builder
	b.WriteString(changeFuncs(dir) + loggedFunc + "need awk tail\n" + freshStaging)
	b.WriteString("mkdir -p " + q(path.Join(dir, toolchainBin)) + " " + q(path.Join(dir, toolchainNpm)) + " || fail " + q("could not make a directory for "+what) + "\n")
	b.WriteString(enterFunc(t))
	b.WriteString("unset NPM_CONFIG_PREFIX\nexport GOBIN=" + q(path.Join(dir, toolchainBin)) + " npm_config_prefix=" + q(path.Join(dir, toolchainNpm)) + "\n")
	b.WriteString(put + " || fail " + q("could not record "+what+", so it did not run") + "\n")
	b.WriteString("logged " + q(what+" failed") + " sh -c " + q(line) + "\n")
	b.WriteString(`cd / && __dross_remove "$staging" || fail ` + q("ran "+what+", but could not clear the staging directory") + "\n")
	return ExclusiveScript(t, b.String())
}
