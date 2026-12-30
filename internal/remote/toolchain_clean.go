package remote

// How the toolchain directory is listed, and how it is taken off a host.
//
// The manifest goes last. A removal that is cut off therefore leaves a list of
// everything that was installed, and the next one finishes.

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// ToolchainContents is what a host has in the toolchain directory.
type ToolchainContents struct {
	// Dir is the directory, whether it is there or not.
	Dir string
	// Present is false when it is not, and then there is nothing else to say.
	Present bool
	// Installed is the manifest's rows. After a removal that was cut off, some of
	// it may be gone already.
	Installed []Installed
	// Leftover is what no row accounts for, as paths below Dir: an install that
	// did not finish, or a version that was replaced and is still there. What is
	// in bin and npm is only told apart when no tool and no line was recorded,
	// because nobody knows which files a line put there.
	Leftover []string
}

// The keys of the listing, whose lines are otherwise those of the probe's report.
const (
	listDir   = "toolchain" // "dir", or why it cannot be listed
	listEntry = "entry"

	entryIsDir   = "dir"
	entryIsLink  = "link"
	entryIsOther = "other"
)

// kindOfDir is shell text that sets __kind to what is at dir, or to nothing when
// nothing is. A link counts as a link whatever it names: what is behind it was
// not made by dross, and removing through it would empty somebody else's
// directory.
func kindOfDir(dir string) string {
	d := shellQuote(dir)
	return "__kind=\nif [ -L " + d + " ]; then __kind=" + entryIsLink +
		"; elif [ -d " + d + " ]; then __kind=" + entryIsDir +
		"; elif [ -e " + d + " ]; then __kind=" + entryIsOther + "; fi\n"
}

func notADirectory(dir string) string { return dir + " is not a directory" }
func isALink(dir string) string {
	return dir + " is a symbolic link, and dross only removes a directory it made itself"
}

// everyEntry are the globs that match all there is in "$1", hidden files too.
const everyEntry = `"$1"/* "$1"/.[!.]* "$1"/..?*`

// toolchainListScript prints what is in the toolchain directory. It writes
// nothing on the host.
//
// A name with a control character in it is printed as the shell would quote it,
// so an entry is always one line.
func toolchainListScript(t Target) (string, error) {
	dir, err := ToolchainDir(t)
	if err != nil {
		return "", err
	}
	manifest := shellQuote(path.Join(dir, manifestFile))
	homes := make([]string, 0, len(runtimeLayouts))
	for name := range runtimeLayouts {
		homes = append(homes, name)
	}
	slices.Sort(homes)
	return `say() { printf '` + probeMark + `%s=%s\n' "$1" "$2"; }
entries() {
local p name
for p in ` + everyEntry + `; do
[ -e "$p" ] || [ -L "$p" ] || continue
name=${p##*/}
case "$name" in *[[:cntrl:]]*) name=$(printf %q "$name") ;; esac
"$2" "$p" "$name"
done
}
below() { say ` + listEntry + ` "$home/$2"; }
top() {
case "$2" in
` + manifestFile + `) return ;;
` + strings.Join(homes, "|") + `) if [ -d "$1" ] && [ ! -L "$1" ]; then home=$2; entries "$1" below; return; fi ;;
esac
say ` + listEntry + ` "$2"
}
echo
` + kindOfDir(dir) + `say ` + listDir + ` "$__kind"
if [ "$__kind" = ` + entryIsDir + ` ]; then
if [ -e ` + manifest + ` ]; then
rows=$(cat ` + manifest + `) || exit 1
while IFS= read -r row; do say ` + reportManifest + ` "$row"; done <<< "$rows"
fi
entries ` + shellQuote(dir) + ` top
fi
say ` + reportEnd + ` ''
`, nil
}

// ListToolchain reads what a host has in its toolchain directory. It changes
// nothing there, and does not wait for a run or for a change.
func ListToolchain(t Target) (ToolchainContents, error) {
	script, err := toolchainListScript(t)
	if err != nil {
		return ToolchainContents{}, err
	}
	out, err := ExecScript(t, script)
	if err != nil {
		return ToolchainContents{}, err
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
		return ToolchainContents{}, fmt.Errorf("remote %s: the listing of its toolchain was cut off: %w", t.Host, ErrRemoteCommand)
	}
	c := ToolchainContents{Dir: toolchainDir(t)}
	switch strings.Join(said[listDir], " ") {
	case "":
		return c, nil
	case entryIsDir:
		c.Present = true
	case entryIsLink:
		return ToolchainContents{}, fmt.Errorf("remote %s: %s: %w", t.Host, isALink(c.Dir), ErrUnsafeTarget)
	default:
		return ToolchainContents{}, fmt.Errorf("remote %s: %s: %w", t.Host, notADirectory(c.Dir), ErrUnsafeTarget)
	}
	rows := ParseManifest(manifestRows(said[reportManifest]))
	for _, line := range said[listEntry] {
		//dross:taint-cleared the name of an entry in dross's own directory, never a file's content; readable quotes it when it holds what does not print
		name := strings.Clone(line)
		if !accountedFor(rows, name) {
			c.Leftover = append(c.Leftover, readable(name, ""))
		}
	}
	for _, i := range rows {
		c.Installed = append(c.Installed, Installed{
			Kind: i.Kind, Name: readable(i.Name, ""), Version: plainWord(i.Version),
			// An install line may have several lines.
			Spec: readable(i.Spec, "\n\t"), With: plainWord(i.With),
		})
	}
	return c, nil
}

// accountedFor reports whether one of rows is the reason that name, a path in the
// toolchain directory, is there.
func accountedFor(rows []Installed, name string) bool {
	home, version, _ := strings.Cut(name, "/")
	return slices.ContainsFunc(rows, func(i Installed) bool {
		if i.Kind == InstalledRuntime {
			return home == i.Name && (version == i.Version || version == currentLink)
		}
		return name == toolchainBin || name == toolchainNpm
	})
}

// RemoveToolchainScript builds the change that removes the toolchain directory
// and all that is in it, recorded or not. While a run is using it, it removes
// nothing and names the run (see ExclusiveScript). With no directory there is
// nothing to do, and it succeeds.
//
// It exits 1 when it cannot, with the reason on stdout.
func RemoveToolchainScript(t Target) (string, error) {
	dir, err := ToolchainDir(t)
	if err != nil {
		return "", err
	}
	return ExclusiveScript(t, removeFunc+removeToolchain(dir))
}

// removeToolchain is the shell text that does it, for a script that has
// removeFunc and holds the gate. It ends that script when it fails, and goes on
// when there is no directory.
//
// Every entry leaves by a rename into staging before anything is deleted. A
// removal that is cut off, or that fails, then never leaves half a runtime where
// runs find it: they get the whole of it, or the host's own.
func removeToolchain(dir string) string {
	d, staging := shellQuote(dir), shellQuote(path.Join(dir, stagingDir))
	stop := func(why string) string {
		return "{ printf '" + exclusivePrefix + "%s\\n' " + shellQuote(why) + "; exit 1; }"
	}
	// rm names the path it could not remove, which is what has to be put right.
	remove := func(what string) string {
		return `__why=$(__dross_remove ` + what + ` 2>&1) || { printf '` + exclusivePrefix + `could not remove the toolchain: %s\n' "${__why%%$'\n'*}"; exit 1; }` + "\n"
	}
	return kindOfDir(dir) +
		"case \"$__kind\" in\n" +
		entryIsLink + ") " + stop(isALink(dir)) + " ;;\n" +
		entryIsOther + ") " + stop(notADirectory(dir)) + " ;;\n" +
		"esac\n" +
		`if [ -n "$__kind" ]; then
` + remove(staging) +
		`mkdir ` + staging + ` || ` + stop("could not make a staging directory in "+dir) + `
set -- ` + d + `
for __p in ` + everyEntry + `; do
[ -e "$__p" ] || [ -L "$__p" ] || continue
case "${__p##*/}" in ` + manifestFile + `|` + stagingDir + `) continue ;; esac
mv -- "$__p" ` + staging + `/ || { printf '` + exclusivePrefix + `could not remove %s\n' "$__p"; exit 1; }
done
` + remove(staging) + remove(d) + `fi
`
}
