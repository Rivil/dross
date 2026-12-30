package remote

// How a runtime gets into the toolchain directory, and out of it.
//
// Everything is made in staging and enters the directory by a rename, so a
// change that is cut off anywhere leaves `current` at the old version, at the new
// one, or gone. What it left in staging is cleared by the next change, and no run
// looks there.
//
// The manifest is written twice. Just before `current` moves, the row is put down
// as unfinished (see Installed.Unfinished), and the full row comes only once the
// version that was replaced is gone. Cut off between the two, or with a step that
// failed there, the row says so: `current` may match the pin by then, and the next
// bootstrap installs again all the same. An install that fails before the first
// leaves the manifest as it was.

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

const stagingDir = "staging"

// RuntimeArchive is one release of a runtime as its publisher offers it.
type RuntimeArchive struct {
	// Name is the runtime's command: go, node or dotnet.
	Name    string
	Version string
	File    string // the archive's name, for messages
	URL     string // https only
	Algo    string // "sha256" or "sha512"
	Sum     string // lower-case hex
}

// runtimeLayout is what differs between the runtimes' archives.
type runtimeLayout struct {
	// strip is how many leading directories the archive wraps its files in.
	strip int
	// field is the word of the line answering runtimeQueries' question that
	// holds the version, and prefix what stands before it there.
	field, prefix string
}

var runtimeLayouts = map[string]runtimeLayout{
	"go":     {strip: 1, field: "$3", prefix: "go"},
	"node":   {strip: 1, field: "$1", prefix: "v"},
	"dotnet": {strip: 0, field: "$1"},
}

var (
	archiveFileRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	archiveURLRE  = regexp.MustCompile(`^https://[!-~]+$`)
	archiveSumREs = map[string]*regexp.Regexp{
		"sha256": regexp.MustCompile(`^[0-9a-f]{64}$`),
		"sha512": regexp.MustCompile(`^[0-9a-f]{128}$`),
	}
)

// validate refuses an archive that could not be checked, or whose version would
// not be one directory.
func (a RuntimeArchive) validate() error {
	if _, ok := runtimeLayouts[a.Name]; !ok {
		return fmt.Errorf("remote: %q is not a runtime dross installs", a.Name)
	}
	sum := archiveSumREs[a.Algo]
	switch {
	case !versionRE.MatchString(a.Version):
		return fmt.Errorf("remote: %q is not a version of %s", a.Version, a.Name)
	case !archiveFileRE.MatchString(a.File):
		return fmt.Errorf("remote: %q is not the name of an archive", a.File)
	case !archiveURLRE.MatchString(a.URL):
		return fmt.Errorf("remote: %s would not come over https: %q", a.File, a.URL)
	case sum == nil || !sum.MatchString(a.Sum):
		return fmt.Errorf("remote: %s has no %s checksum to check it against", a.File, a.Algo)
	}
	return nil
}

// changeFuncs is what every change to the toolchain directory starts with. It
// defines `fail <why>`, which clears staging and ends the change, and `need
// <tool>...`, for before anything is written.
func changeFuncs(dir string) string {
	return removeFunc + `staging=` + shellQuote(path.Join(dir, stagingDir)) + `
fail() { __dross_remove "$staging"; printf '` + exclusivePrefix + `%s\n' "$1"; exit 1; }
need() {
for tool in "$@"; do
command -v "$tool" >/dev/null 2>&1 && continue
printf '` + exclusivePrefix + `%s is not installed on this host, and installing there needs it\n' "$tool"; exit 1
done
}
`
}

// freshStaging empties staging, where a change that was cut off may have left
// something, and starts in it.
const freshStaging = `__dross_remove "$staging" && mkdir -p "$staging" && cd "$staging" || fail 'could not make a staging directory'
`

// InstallRuntimeScript builds the change that makes a the runtime in use, in
// place of the version that was. While a run is using the toolchain it changes
// nothing and names the run (see ExclusiveScript).
//
// It exits 1 when it cannot, with the reason on stdout. Until the new copy has
// been checked against its checksum, unpacked, and has answered with its own
// version, nothing outside staging is touched: a build for another C library
// unpacks well and does not start.
func InstallRuntimeScript(t Target, a RuntimeArchive) (string, error) {
	dir, err := ToolchainDir(t)
	if err != nil {
		return "", err
	}
	if err := a.validate(); err != nil {
		return "", err
	}
	row := Installed{Kind: InstalledRuntime, Name: a.Name, Version: a.Version, Spec: a.URL}
	put, err := ManifestPut(t, row)
	if err != nil {
		return "", err
	}
	started, err := ManifestPut(t, row.started())
	if err != nil {
		return "", err
	}
	layout, query := runtimeLayouts[a.Name], runtimeQueries[a.Name]
	what := a.Name + " " + a.Version
	bits := strings.TrimPrefix(a.Algo, "sha")
	fail := func(why string) string { return "fail " + shellQuote(why) }

	return ExclusiveScript(t, changeFuncs(dir)+
		`home=`+shellQuote(path.Join(dir, a.Name))+` version=`+shellQuote(a.Version)+`
need curl tar awk
if command -v `+a.Algo+`sum >/dev/null 2>&1; then sum() { `+a.Algo+`sum; }
elif command -v shasum >/dev/null 2>&1; then sum() { shasum -a `+bits+`; }
else need `+a.Algo+`sum; fi
`+freshStaging+
		// -q leaves the user's own curl settings out of it. A stalled download is
		// given up: runs are waiting for this change to end.
		`curl -q -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 30 --speed-limit 1000 --speed-time 60 --retry 3 -o archive `+shellQuote(a.URL)+
		` || `+fail("could not download "+a.File)+`
got=$(sum < archive) || `+fail("could not read the checksum of "+a.File)+`
if [ "${got%% *}" != `+a.Sum+` ]; then `+fail("the checksum of "+a.File+" is not the one its publisher lists, so it was not installed")+`; fi
unset TAR_OPTIONS
mkdir new && tar -xzf archive -C new --strip-components `+fmt.Sprint(layout.strip)+` --no-same-owner && rm -f archive || `+
		fail("could not unpack "+a.File)+`
`+askNew(query, what, fail)+
		`printf '%s\n' "$said" | awk `+shellQuote(layout.field+` == "`+layout.prefix+a.Version+`" { ok = 1 } END { exit !ok }`)+
		` || `+fail(a.File+" does not hold "+what)+`
mkdir -p "$home" || `+fail("could not make a directory for "+what)+`
# Only when this version is installed over itself. Its directory goes first, and
# the link must not be left pointing at nothing.
if [ "$(readlink "$home/`+currentLink+`")" = "$version" ]; then
`+started+` || `+fail("could not record "+what)+`
rm -f "$home/`+currentLink+`" || `+fail("could not replace "+what)+`
fi
__dross_remove "$home/$version" && mv new "$home/$version" || `+fail("could not put "+what+" in place")+`
ln -s "$version" link || `+fail("could not switch to "+what)+`
`+started+` || `+fail("could not record "+what)+`
# A rename onto a link to a directory would go into that directory. Not doing so
# is -T in GNU's mv and -h in BSD's, and each refuses the other's.
mv -fT link "$home/`+currentLink+`" 2>/dev/null || mv -fh link "$home/`+currentLink+`" 2>/dev/null || `+
		fail("could not switch to "+what)+`
for old in "$home"/*; do
case "${old##*/}" in "$version"|`+currentLink+`) continue ;; esac
__dross_remove "$old" || `+fail("installed "+what+", but could not remove what it replaced")+`
done
`+put+` || `+fail("installed "+what+", but could not record it")+`
cd / && __dross_remove "$staging" || `+fail("installed "+what+", but could not clear the staging directory")+`
`)
}

// askNew asks the copy in new which version it is, into $said.
//
// It gets a home of its own: go writes its telemetry settings there, and the
// host user's must stay as it is. Nothing of the host's points it at another
// copy, and it may not fetch one.
func askNew(q runtimeQuery, what string, fail func(string) string) string {
	return `mkdir home || ` + fail("could not make a staging directory") + `
said=$(unset GOROOT GOENV GOFLAGS NODE_OPTIONS XDG_CONFIG_HOME XDG_CACHE_HOME
export HOME="$staging/home" GOTOOLCHAIN=local DOTNET_ROOT="$staging/new" DOTNET_MULTILEVEL_LOOKUP=0 DOTNET_CLI_TELEMETRY_OPTOUT=1
new/` + q.program + ` ` + q.arg + `) || ` + fail(what+" does not run on this host, so it was not installed") + `
`
}

// RetireRuntimeScript builds the change that takes dross's copy of the runtime
// name away, for a pin the host now meets itself. Without a copy there is nothing
// to do, and it succeeds.
//
// The copy leaves by one rename, `current` with it. Its row is unfinished from
// before that until the files are gone, and only then dropped. Cut off or failed
// in between, the next bootstrap retires what is left, a row alone included.
func RetireRuntimeScript(t Target, name string) (string, error) {
	dir, err := ToolchainDir(t)
	if err != nil {
		return "", err
	}
	if _, ok := runtimeLayouts[name]; !ok {
		return "", fmt.Errorf("remote: %q is not a runtime dross installs", name)
	}
	row := Installed{Kind: InstalledRuntime, Name: name}
	started, err := manifestUnfinish(t, row)
	if err != nil {
		return "", err
	}
	drop, err := ManifestDrop(t, row)
	if err != nil {
		return "", err
	}
	home := shellQuote(path.Join(dir, name))
	return ExclusiveScript(t, changeFuncs(dir)+
		`if [ ! -e `+shellQuote(dir)+` ]; then exit 0; fi
need awk
`+freshStaging+
		started+` || fail `+shellQuote("could not record that "+name+" is being removed")+`
if [ -e `+home+` ]; then mv `+home+` old || fail `+shellQuote("could not remove "+name)+`; fi
cd / && __dross_remove "$staging" || fail `+shellQuote("retired "+name+", but could not remove its files")+`
`+drop+` || fail `+shellQuote("removed "+name+", but could not take it out of the manifest")+`
`)
}
