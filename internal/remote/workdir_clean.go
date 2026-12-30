package remote

// Taking everything dross put on a host for one grant off it again: what is in
// the granted workdir, the toolchain directory, the leg trees and the build
// cache. The workdir itself stays, empty, because the grant still names it.
//
// What may go is judged by what is on the host alone. The caller adds only the
// ids of runs it has written off, so a run somebody dispatched from another
// machine counts like any other.

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// WorkdirContents is what a host has in and beside a granted workdir, without the
// toolchain directory (see ListToolchain). The names are the host's: one that
// holds what does not print is quoted.
type WorkdirContents struct {
	// Workdir is the granted workdir, whether it is there or not.
	Workdir string
	// Entries is every entry directly in it, whoever put it there.
	Entries []string
	// Runs is the run directories in it, by run id.
	Runs []string
	// Beside is the directories dross keeps for this workdir outside it, as
	// absolute paths: the leg trees, what they share, and the build cache.
	Beside []string
}

// movedRuns holds the run directories that are being removed. No run id starts
// with a dot.
const movedRuns = ".removing"

// grantRoot is t at the workdir the grant names.
func grantRoot(t Target) Target {
	t.Workdir, t.granted = t.grantedWorkdir(), ""
	return t
}

// scratchDirs is where a leg on this workdir may have left its build cache: where
// the target's ScratchBase puts it, and where it goes without one, in case that
// setting has changed since.
func scratchDirs(t Target) []string {
	name := path.Base(t.Workdir)
	dirs := []string{path.Join(path.Dir(t.Workdir), cacheDirName, name)}
	if t.ScratchBase != "" {
		dirs = append(dirs, path.Join(t.ScratchBase, cacheDirName, name))
	}
	return slices.Compact(dirs)
}

// The keys of the listing, beside listEntry.
const (
	listRun    = "run"
	listBeside = "beside"
)

func workdirListScript(t Target) (string, error) {
	if _, err := ToolchainDir(t); err != nil {
		return "", err
	}
	root, err := RunsRoot(t)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(`say() {
local v=$2
case "$v" in *[[:cntrl:]]*) v=$(printf %q "$v") ;; esac
printf '` + probeMark + `%s=%s\n' "$1" "$v"
}
entries() {
local p
for p in ` + everyEntry + `; do
if [ -e "$p" ] || [ -L "$p" ]; then say "$2" "$3${p##*/}"; fi
done
}
echo
`)
	work := shellQuote(t.Workdir)
	// Not being able to look is not the same as there being nothing.
	for _, dir := range []string{t.Workdir, path.Join(t.Workdir, RunsDirName), root} {
		d := shellQuote(dir)
		b.WriteString("if [ -d " + d + " ] && ! { [ -r " + d + " ] && [ -x " + d + " ]; }; then exit 1; fi\n")
	}
	b.WriteString("entries " + work + " " + listEntry + " ''\n")
	b.WriteString("for d in " + shellQuote(path.Join(t.Workdir, RunsDirName)) + "/*; do if [ -d \"$d\" ]; then say " + listRun + " \"${d##*/}\"; fi; done\n")
	b.WriteString("entries " + shellQuote(root) + " " + listBeside + " " + shellQuote(root+"/") + "\n")
	for _, dir := range scratchDirs(t) {
		d := shellQuote(dir)
		b.WriteString("if [ -e " + d + " ] || [ -L " + d + " ]; then say " + listBeside + " " + d + "; fi\n")
	}
	b.WriteString("say " + reportEnd + " ''\n")
	return b.String(), nil
}

// ListWorkdir reads what EmptyWorkdirScript would remove, the toolchain directory
// apart. It changes nothing on the host.
func ListWorkdir(t Target) (WorkdirContents, error) {
	t = grantRoot(t)
	script, err := workdirListScript(t)
	if err != nil {
		return WorkdirContents{}, err
	}
	out, err := ExecScript(t, script)
	if err != nil {
		return WorkdirContents{}, err
	}
	c, whole := WorkdirContents{Workdir: t.Workdir}, false
	for _, line := range strings.Split(out, "\n") {
		line, ok := strings.CutPrefix(line, probeMark)
		if !ok {
			continue
		}
		key, value, _ := strings.Cut(line, "=")
		//dross:taint-cleared the name of an entry in or beside the granted workdir, never a file's content; readable quotes it when it holds what does not print
		name := readable(strings.Clone(value), "")
		switch key {
		case listEntry:
			c.Entries = append(c.Entries, name)
		case listRun:
			c.Runs = append(c.Runs, name)
		case listBeside:
			c.Beside = append(c.Beside, name)
		case reportEnd:
			whole = true
		}
	}
	if !whole {
		return WorkdirContents{}, fmt.Errorf("remote %s: the listing of %s was cut off: %w", t.Host, t.Workdir, ErrRemoteCommand)
	}
	return c, nil
}

// EmptyWorkdirScript builds the change that empties the granted workdir and
// removes what dross keeps beside it, the toolchain directory included.
// writtenOff are the ids of runs no record on the caller's machine needs, as
// SweepScript takes them.
//
// It exits 1 when it cannot, with the reason on stdout. It has removed nothing
// when a run is in progress, when a run's results have not been collected, or
// when the workdir is not one dross fills.
//
// Cut off anywhere, it can be run again. The runs directory goes last, because
// it is what still marks the workdir as dross's once the sources are gone.
func EmptyWorkdirScript(t Target, writtenOff []string) (string, error) {
	t = grantRoot(t)
	toolchain, err := ToolchainDir(t)
	if err != nil {
		return "", err
	}
	root, err := RunsRoot(t)
	if err != nil {
		return "", err
	}
	for _, id := range writtenOff {
		if !legIDRe.MatchString(id) {
			return "", fmt.Errorf("remote: %q is not a run id: %w", id, ErrUnsafeTarget)
		}
	}
	work, runs := shellQuote(t.Workdir), shellQuote(path.Join(t.Workdir, RunsDirName))
	moved := shellQuote(path.Join(t.Workdir, RunsDirName, movedRuns))
	refuse := func(why string) string {
		return "{ printf '" + exclusivePrefix + "%s\\n' " + shellQuote(why) + "; exit 1; }\n"
	}

	var b strings.Builder
	b.WriteString(livenessFunc() + groupLeftFunc + removeFunc)
	b.WriteString("__dross_host_lock() {\n" + LockStatusScript() + "}\n__self=" + shellQuote(t.Lock.Holder.RunID) + "\n")
	b.WriteString(sweepFuncs + emptyFuncs)
	b.WriteString("__dross_not_home " + work + " || " + refuse(t.Workdir+" is the home directory of the user dross logs in as, or has it inside, so it is not emptied"))
	b.WriteString("if [ -L " + runs + " ]; then " + refuse(path.Join(t.Workdir, RunsDirName)+" is a symbolic link, which dross never makes") + "fi\n")
	b.WriteString("if __dross_any " + work + " && [ ! -e " + shellQuote(path.Join(t.Workdir, ".dross/project.toml")) + " ] && [ ! -d " + runs + " ]; then " +
		refuse(t.Workdir+" holds neither a synced dross project nor a run, so what is in it is not dross's to remove") + "fi\n")
	b.WriteString("if [ -d " + runs + " ] && ! { [ -r " + runs + " ] && [ -x " + runs + " ]; }; then " +
		refuse("could not look at the runs in "+t.Workdir) + "fi\n")
	// Held to the end. A leg that is about to be prepared then finds no place for
	// its tree and stops; one that was prepared has a run directory by now, which
	// the check below sees. Neither has to be registered yet.
	b.WriteString(openRunsRoot(t, root, refuse))
	b.WriteString("cd " + work + " || " + refuse("could not enter "+t.Workdir))
	// The ids are checked above to hold nothing a shell would split or expand.
	b.WriteString("__off=" + shellQuote(" "+strings.Join(writtenOff, " ")+" ") + "\n")
	b.WriteString("if __dross_needed; then exit 1; fi\n")

	b.WriteString(removeToolchain(toolchain))
	for _, dir := range append([]string{root}, scratchDirs(t)...) {
		b.WriteString("__dross_gone " + shellQuote(dir) + "\n")
	}
	b.WriteString("set -- " + work + "\nfor __p in " + everyEntry + "; do\n" +
		"case \"${__p##*/}\" in " + RunsDirName + ") continue ;; esac\n__dross_gone \"$__p\"\ndone\n")
	// By a rename each, so that a run directory is never there in part. One that
	// had lost only its owner file would read as somebody's results.
	b.WriteString("__dross_gone " + moved + "\nmkdir " + moved + " || " + refuse("could not remove the run directories in "+t.Workdir))
	b.WriteString("for __p in " + runs + "/*; do\n[ -e \"$__p\" ] || [ -L \"$__p\" ] || continue\n" +
		"mv -- \"$__p\" " + moved + "/ || " + refuse("could not remove the run directories in "+t.Workdir) + "done\n")
	b.WriteString("cd / && __dross_gone " + runs + "\n")
	return ExclusiveScript(t, b.String())
}

// emptyFuncs are the shell functions behind EmptyWorkdirScript.
//
// `__dross_not_home <dir>` fails when dir is the login user's home directory or a
// parent of it, by whatever path. Without a HOME to go by it fails too.
//
// `__dross_any <dir>` succeeds when there is anything in dir.
//
// `__dross_gone <path>` removes path, or ends the script with what rm said, which
// names the file it could not remove.
//
// `__dross_needed` names every run directory that has to stay, and succeeds if
// there is one:
//
//   - A run that is alive, or that left something running. A registered run has
//     been named before this is asked; this finds one no registration speaks for.
//   - Any detached run that is not written off, however it ended: its results, or
//     what it can still say about how it died, have not been collected. A collect
//     removes the directory.
//   - One that is written off, as long as nothing says that it is over. This is
//     __dross_sweep_one's rule.
//   - An attached leg whose owner may still hold the host lock, which is
//     __dross_sweep_one's rule too. It has nothing to collect. When the caller
//     itself holds the lock, no leg does, and that needs no /proc to tell.
//   - One that cannot be looked at.
//
// An empty directory is a claim that was cut off: the runs root is locked, so
// nobody is making it now. A tree with no run directory does not count either.
// Without one nothing can be collected.
const emptyFuncs = `__dross_not_home() {
local d
[ -n "$HOME" ] || return 1
d=$(cd "$HOME" 2>/dev/null && pwd -P) || d=$HOME
while :; do
if [ "$d" -ef "$1" ]; then return 1; fi
case "$d" in /|'') return 0 ;; */*) ;; *) return 1 ;; esac
d=${d%/*}; d=${d:-/}
done
}
__dross_any() {
local p
for p in ` + everyEntry + `; do
if [ -e "$p" ] || [ -L "$p" ]; then return 0; fi
done
return 1
}
__dross_gone() {
local why
why=$(__dross_remove "$1" 2>&1) && return
printf '` + exclusivePrefix + `could not remove everything: %s\n' "${why%%$'\n'*}"
exit 1
}
__dross_keeps() { printf '` + exclusivePrefix + `run %s %s\n' "$1" "$2"; found=0; }
__dross_leg_over() {
if __dross_owner_over "$1"; then return 0; fi
[ -n "$__self" ] && [ -n "$1" ] && [ "$1" != "$__self" ] && printf '%s\n' "$__host" | grep -qxF "holder.run=$__self"
}
__dross_needed() {
local LC_ALL=C d id name kind owner self off found=1 __host=
for d in ` + RunsDirName + `/*; do
if [ ! -d "$d" ] || [ -L "$d" ]; then continue; fi
id=${d##*/}; name=$id
case "$id" in *[!A-Za-z0-9._-]*) name=$(printf %q "$id") ;; esac
if [ ! -r "$d" ] || [ ! -x "$d" ]; then __dross_keeps "$name" 'cannot be looked at, so it may still be needed'; continue; fi
__dross_any "$d" || continue
kind= owner=
{ read -r kind owner < "$d/` + ownerFile + `"; } 2>/dev/null
off=no
case "$__off" in *" $name "*) off=yes ;; esac
__dross_live "$d"
if [ "$__live" = alive ]; then __dross_keeps "$name" 'is in progress on this host'; continue; fi
if [ "$__live" = dead ] && __dross_group_left; then
__dross_keeps "$name" 'is over, but something it started may still be running'; continue
fi
if [ "$kind" = ` + string(AttachedLeg) + ` ]; then
__dross_leg_over "$owner" || __dross_keeps "$name" 'may still be in progress: run '"$(printf %q "$owner")"', which it belongs to, may hold this host'
continue
fi
if [ "$__live" = unknown ] && [ ! -s "$d/exit" ]; then
self=$(cat "$d/` + selfFile + `" 2>/dev/null)
case "$self" in ''|0*|*[!0-9]*) self= ;; esac
if [ "$off" = no ] || [ -n "$__pid" ] || { [ -n "$self" ] && { [ -d "$__proc/$self" ] || [ ! -d "$__proc/1" ]; }; }; then
__dross_keeps "$name" 'may not be over: nothing on this host says that it has ended'
fi
continue
fi
if [ "$off" = no ]; then __dross_keeps "$name" 'is over, but its results have not been collected'; fi
done
return $found
}
`
