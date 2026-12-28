package remote

// What a probe finds out about the language runtimes on a host: the host's own
// copy, the copy in the toolchain directory, and what the manifest records.

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// RuntimeCopy is one copy of a runtime. A copy that is Present with no Versions
// is there but did not say which version it is: it is not missing, and it meets
// no pin.
type RuntimeCopy struct {
	Present bool
	// Versions is what the copy says it is, without a leading "go" or "v". Only
	// dotnet has more than one: every SDK beside it.
	Versions []string
}

// RuntimeStatus is where a host has one runtime.
type RuntimeStatus struct {
	// Name is the runtime's command, as Probe was asked for it.
	Name string
	// Host is the copy on the host's own PATH, Dross the one in use in the
	// toolchain directory. A run gets Dross when it is there.
	Host, Dross RuntimeCopy
	// Unfinished is what the manifest says of dross's copy (see
	// Installed.Unfinished). Dross may then be there or not, at any version.
	Unfinished bool
}

// runtimeQuery is how a runtime is asked its version.
type runtimeQuery struct {
	arg string
	// program is below the runtime's current link.
	program string
	// answer finds the version in one line of what the runtime prints.
	answer *regexp.Regexp
}

// runtimeQueries is every tool name Probe takes for a runtime.
//
// dotnet is not asked --version: that answers for the SDK global.json selects,
// and fails when it is not installed.
//
// A go built with GOEXPERIMENT settings, as Fedora's is, lists them right after its
// version: go1.26.12-X:nodwarf5. They are no part of it.
var runtimeQueries = map[string]runtimeQuery{
	"go":     {"version", "bin/go", regexp.MustCompile(`^go version go(\S+?)(?:-X:\S+)?(?:\s|$)`)},
	"node":   {"--version", "bin/node", regexp.MustCompile(`^v(\S+)$`)},
	"dotnet": {"--list-sdks", "dotnet", regexp.MustCompile(`^(\S+) \[.*\]$`)},
}

// askedRuntimes is the runtimes among tools, each once.
func askedRuntimes(tools []string) []string {
	var out []string
	for _, tool := range tools {
		if _, ok := runtimeQueries[tool]; ok && !slices.Contains(out, tool) {
			out = append(out, tool)
		}
	}
	return out
}

// The report is lines of probeMark, a key, "=" and a value. Everything a program
// or a file says is put behind a key of dross's own, so it cannot pass for
// another line of the report; a line without the mark is a login shell's. The
// last line is reportEnd, and a report without it was cut off.
const (
	probeMark      = "dross-probe:"
	reportNoDir    = "noworkdir"
	reportOS       = "os"
	reportArch     = "arch"
	reportManifest = "manifest"
	reportEnd      = "end"
)

// toolchainReportScript prints the report on runtimes. It writes nothing on the
// host.
//
// The host's own copies are asked before the toolchain directory goes on PATH,
// and from the workdir, because a version manager may answer by directory. A
// workdir that is not there yet is reported, and they are asked from / instead.
//
// GOTOOLCHAIN is local throughout. Otherwise go reads the repo's go.mod, may
// download the version it names, and answers with that one.
func toolchainReportScript(t Target, runtimes []string) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	var b strings.Builder
	// A target at / has no toolchain directory, so this is the exports alone.
	writePreamble(&b, Target{Workdir: "/", Env: t.Env})
	dir := shellQuote(t.Workdir)
	b.WriteString(`
export GOTOOLCHAIN=local
say() { while IFS= read -r line || [ -n "$line" ]; do printf '` + probeMark + `%s=%s\n' "$1" "$line"; done; }
ask() {
key=$1; shift
echo | say "$key.present"
if out=$("$@" </dev/null 2>/dev/null); then printf '%s\n' "$out" | say "$key"; fi
}
echo
cd ` + dir + ` 2>/dev/null || [ -e ` + dir + ` ] || echo | say ` + reportNoDir + `
uname -s 2>/dev/null | say ` + reportOS + `
uname -m 2>/dev/null | say ` + reportArch + "\n")
	for _, name := range runtimes {
		// type -P, because a run exec's the file and never a shell function.
		b.WriteString("if p=$(type -P " + name + "); then ask host." + name + ` "$p" ` + runtimeQueries[name].arg + "; fi\n")
	}
	if tc := toolchainDir(t); tc != "" {
		b.WriteString(useToolchain(tc) + "\n")
		for _, name := range runtimes {
			q := runtimeQueries[name]
			current := path.Join(tc, name, currentLink)
			b.WriteString("if [ -d " + shellQuote(current) + " ]; then ask dross." + name + " " +
				shellQuote(path.Join(current, q.program)) + " " + q.arg + "; fi\n")
		}
		manifest := shellQuote(path.Join(tc, manifestFile))
		b.WriteString("if [ -e " + manifest + " ]; then rows=$(cat " + manifest + ") || exit 1; printf '%s\\n' \"$rows\" | say " + reportManifest + "; fi\n")
	}
	b.WriteString("echo | say " + reportEnd + "\n")
	return b.String(), nil
}

// probeToolchain fills in what r says about runtimes. noWorkdir is true when the
// host has no workdir yet.
func probeToolchain(t Target, runtimes []string, r *Readiness) (noWorkdir bool, err error) {
	script, err := toolchainReportScript(t, runtimes)
	if err != nil {
		return false, err
	}
	out, err := ExecScript(t, script)
	if err != nil {
		return false, err
	}
	said := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		if line, ok := strings.CutPrefix(line, probeMark); ok {
			if key, value, ok := strings.Cut(line, "="); ok {
				said[key] = append(said[key], value)
			}
		}
	}
	if said[reportEnd] == nil {
		return false, fmt.Errorf("remote %s: the report on its runtimes was cut off: %w", t.Host, ErrRemoteCommand)
	}
	copyOf := func(key, name string) RuntimeCopy {
		return RuntimeCopy{Present: said[key+".present"] != nil, Versions: readVersions(runtimeQueries[name].answer, said[key])}
	}
	rows := ParseManifest(manifestRows(said[reportManifest]))
	for _, name := range runtimes {
		r.Runtimes = append(r.Runtimes, RuntimeStatus{
			Name: name, Host: copyOf("host."+name, name), Dross: copyOf("dross."+name, name),
			Unfinished: slices.ContainsFunc(rows, func(i Installed) bool {
				return i.Kind == InstalledRuntime && i.Name == name && i.Unfinished()
			}),
		})
	}
	r.OS = plainWord(strings.Join(said[reportOS], " "))
	r.Arch = plainWord(strings.Join(said[reportArch], " "))
	for _, i := range rows {
		r.Installed = append(r.Installed, Installed{
			Kind: i.Kind, Name: readable(i.Name, ""), Version: plainWord(i.Version),
			// An install line may have several lines.
			Spec: readable(i.Spec, "\n\t"), With: plainWord(i.With),
		})
	}
	return said[reportNoDir] != nil, nil
}

// versionRE is a version as go, node and dotnet write one.
var versionRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)+[0-9A-Za-z.+-]*$`)

// readVersions finds the versions in what a runtime printed. A line that holds
// none is passed over.
func readVersions(answer *regexp.Regexp, lines []string) []string {
	var out []string
	for _, line := range lines {
		m := answer.FindStringSubmatch(line)
		if m == nil || !versionRE.MatchString(m[1]) {
			continue
		}
		if v := plainWord(m[1]); v != "" {
			out = append(out, v)
		}
	}
	return out
}

var plainWordRE = regexp.MustCompile(`^[!-~]+$`)

// plainWord is v when it is one short word of printable ASCII, as a version or a
// platform's name is, and otherwise empty.
func plainWord(v string) string {
	if len(v) > maxProtocolToken || !plainWordRE.MatchString(v) {
		return ""
	}
	//dross:taint-cleared one bounded word of printable ASCII: a version or a platform name, not the program's own output
	return strings.Clone(v)
}

// manifestRowRE is a whole row as Installed.row writes it, its fields escaped.
var manifestRowRE = regexp.MustCompile(`^[a-z]+(\t[A-Za-z0-9%+._~-]*){4}\t\.$`)

// manifestRows is the text of a manifest without the lines no version of dross
// wrote whole.
func manifestRows(lines []string) string {
	var b strings.Builder
	for _, line := range lines {
		if !manifestRowRE.MatchString(line) {
			continue
		}
		//dross:taint-cleared a whole row of dross's own manifest, in the escaped form only its writer makes; probeToolchain checks each field once it is unescaped
		row := strings.Clone(line)
		b.WriteString(row + "\n")
	}
	return b.String()
}

// readable is v, or v quoted when it holds a character that does not print and
// is not one of also. Quoting keeps the row listed where dropping it would hide
// an install.
func readable(v, also string) string {
	if !utf8.ValidString(v) || strings.IndexFunc(v, func(r rune) bool { return notPrintable(r) && !strings.ContainsRune(also, r) }) >= 0 {
		v = strconv.Quote(v)
	}
	return v
}
