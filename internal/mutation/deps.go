package mutation

// Node dependencies, kept on the host from one leg to the next.
//
// Each leg has a tree of its own, so an install made for one is gone with it, and
// installing again for every leg costs minutes and downloads. So the host keeps a
// copy of what an install put in the tree, beside the trees:
//
//	<runs root>/deps/<adapter>-<tool workdir>-<key>/
//
// The key is what decides what the install would produce: the package manager and
// its version, the lockfile, its settings files and the host's node. The rest of
// that is in package.json, and is compared before a copy is used (readProject).
// Only what the install added is kept, and nothing the push carried.
//
// An install also runs scripts, and some of them read the sources, so what they
// made for one leg is wrong for the next:
//
//   - The project's own (`prepare` generating .svelte-kit, say). What they write
//     outside node_modules is not kept, and they run again on every leg that takes
//     the copy.
//   - A dependency's (@prisma/client generating its client from the project's
//     schema). That one is in node_modules and is kept. A script like that runs in
//     its own package and has to be told where the project is, so the ones that
//     name a variable saying so are run again too.
//
// What that does not see is a dependency's script that finds the project some other
// way, by walking up from its own package or through another package's code. What
// it made is taken as it was kept, until the lockfile changes.
//
// Whatever is in doubt is installed: a kept copy only ever saves time. Nothing
// here locks, because only an attached leg uses deps/, and it holds the host.

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Rivil/dross/internal/pathfence"
	"github.com/Rivil/dross/internal/remote"
)

// nodeLockfiles are the lockfiles of every package manager in nodeRestores, in the
// order it prefers them.
//
// bun has none here, so its projects install for every leg. It can be set to run no
// scripts in several files, some of them the user's, and has no command that says
// what it is set to; taking a copy would mean guessing. It installs from a cache of
// its own on the host, so it is also the one with the least to save.
var nodeLockfiles = map[string][]string{
	"pnpm": {"pnpm-lock.yaml"},
	"npm":  {"npm-shrinkwrap.json", "package-lock.json"},
	"yarn": {"yarn.lock"},
	"bun":  nil,
}

// nodeHookOrder is the order a package manager's install runs the project's own
// scripts in. The scripts of a workspace's members come before the root's, which
// is what npm does; the others run what does not depend on one another at once.
type nodeHookOrder struct {
	first  []string // the root's, before any member's
	member []string
	root   []string
	// byHook is every member's first script, then every member's second, and so
	// on, instead of one member after another.
	byHook bool
}

// nodeHookOrders has every package manager whose dependencies are kept.
var nodeHookOrders = map[string]nodeHookOrder{
	"pnpm": {
		first:  []string{"pnpm:devPreinstall"},
		member: []string{"preinstall", "install", "postinstall", "preprepare", "prepare", "postprepare"},
		root:   []string{"preinstall", "install", "postinstall", "preprepare", "prepare", "postprepare"},
	},
	"npm": {
		member: []string{"preinstall", "install", "postinstall", "prepare"},
		root:   []string{"preinstall", "install", "postinstall", "prepublish", "preprepare", "prepare", "postprepare"},
		byHook: true,
	},
	// No prepare: yarn runs that for a package it packs, not on an install. Yarn
	// classic does run it, and takeScript refuses classic's lockfile.
	"yarn": {
		member: []string{"preinstall", "install", "postinstall"},
		root:   []string{"preinstall", "install", "postinstall"},
	},
}

// keptItems is what the scripts here share. Each is given the leg's tree first.
//
// items lists, NUL-separated, what an install puts below the current directory:
// every node_modules, and yarn's own files. take_back removes those again, all but
// what <leg>/pushed lists.
const keptItems = `set -o pipefail
tree=$1 leg=${1%/*}
items() {
find . -path ./.git -prune -o \( -name node_modules -o -path './.pnp.*' \
-o -path ./.yarn/cache -o -path ./.yarn/unplugged \
-o -path ./.yarn/install-state.gz -o -path ./.yarn/build-state.yml \) -prune -print0
}
# copy <to>: copies the listed items. Never as links, so what a leg does to its
# own copy stays there.
copy() {
local item
while IFS= read -r -d '' item; do
mkdir -p "$1/${item%/*}" && cp -a "$item" "$1/${item%/*}/" || return 1
done
}
was_pushed() {
local item
while IFS= read -r -d '' item; do
if [ "$item" = "$1" ]; then return 0; fi
done < "$leg/pushed"
return 1
}
take_back() {
local item
[ -r "$leg/pushed" ] && items > "$leg/now" || return 1
while IFS= read -r -d '' item; do
was_pushed "$item" || rm -rf "$item" || return 1
done < "$leg/now"
}
`

// takeScript puts the kept dependencies into this leg's tree, if there are any for
// what was pushed. It runs in the tool's directory and answers on stdout, one
// `restore: ` line each:
//
//	none <why>              nothing can be kept for this project
//	miss <key> <directory>  install, then keep the result under this key
//	hit <key> <directory>   the dependencies are there
//	unhooked                the package manager is set to run no scripts
//	manifests <digest>      what readProject made of the kept copy's package.json
//	rebuild <package>       this dependency's scripts look at the project
//	lock <size>             the lockfile's bytes follow this line
//	file <size> <path>      so do this package.json's
//
// What the push put where an install also writes is listed in <leg>/pushed before
// anything else is in the tree: keepScript leaves that out. <leg>/at is written
// after it and before the first copy, so without it there is nothing to take back.
//
// A package copied from a local directory, and an addon the project compiles
// itself, are made of sources the lockfile says nothing about, so neither is
// kept. Nor is anything of yarn classic's: it runs other scripts than the yarn
// after it, and its lockfile does not name a workspace's members.
//
// Whether the install would have run scripts at all is asked of the package
// manager, because it has settings beyond this project's files. One that cannot be
// asked, or says something dross does not know, is not taken to have said yes: the
// leg installs. pnpm is asked for all its settings, because what it answers about
// one that nobody made differs between versions. Where yarn's is off it installs
// too: that one is about dependencies' scripts, and which of the project's own
// still run then is yarn's to decide.
//
// pnpm writes the tree's absolute path into the launchers in .bin, as the place
// to look for packages nobody declared. They are pointed at this leg's tree.
const takeScript = keptItems + `deps=$2 pm=$3 slot=$4 tool=$PWD; shift 4
none() { printf 'restore: none %s\n' "$1"; exit 0; }
sum() { if command -v sha256sum > /dev/null; then sha256sum; else shasum -a 256; fi | cut -d' ' -f1; }
projects() { find . \( -name node_modules -o -name .git \) -prune -o -type f -name "$1" "$2"; }
lock=
for f in "$@"; do if [ -f "$f" ]; then lock=$f; break; fi; done
[ -n "$lock" ] || none 'the lockfile was not pushed'
at=${lock%/*}
cd "$at" || none 'the lockfile directory cannot be entered'
grep -Eq '"resolved": "file:|@file:|type: directory' "$lock"
case $? in
0) none 'the lockfile names a package copied from a local directory' ;;
1) ;;
*) none 'the lockfile cannot be read' ;;
esac
if [ "$pm" = yarn ]; then grep -q '^__metadata:' "$lock" || none 'the lockfile is not one of yarn 2 or later'; fi
addons=$(projects binding.gyp -print) || none 'the sources cannot be searched'
[ -z "$addons" ] || none 'the project compiles an addon of its own'
node=$(cd "$tool" && node --version < /dev/null) && [ -n "$node" ] || none 'node does not tell its version'
version=$(cd "$tool" && "$pm" --version < /dev/null) && [ -n "$version" ] || none "$pm does not tell its version"
hash=$(sum < "$lock") || none 'the lockfile cannot be hashed'
settings=$(
for dir in "$at" "$tool"; do
for f in .npmrc pnpm-workspace.yaml .yarnrc.yml; do
if [ -f "$dir/$f" ]; then s=$(sum < "$dir/$f") || exit 1; printf '%s %s\n' "$f" "$s"; fi
done
done
) || none 'a settings file cannot be hashed'
key=$(printf '%s\n' "$pm" "$version" "$node" "${lock#"$tree"/}" "$hash" "$settings" | sum) && [ ${#key} -eq 64 ] || none 'the lockfile cannot be hashed'
items > "$leg/pushed" && printf '%s' "$at" > "$leg/at" || none 'the tree cannot be listed'
kept=$deps/$slot-$key
# Nothing is copied over what was pushed.
vacant() {
(cd "$kept" && items) | while IFS= read -r -d '' item; do
if [ -e "$item" ] || [ -L "$item" ]; then exit 1; fi
done
}
retarget() {
find . -path '*/node_modules/.bin/*' -type f -print0 | while IFS= read -r -d '' f; do
grep -qIF -e "$old" "$f"
case $? in 0) ;; 1) continue ;; *) exit 1 ;; esac
body=$(cat "$f" && printf x) || exit 1
body=${body//$old/$tree}
printf '%s' "${body%x}" > "$f" || exit 1
done
}
files() {
size=$(wc -c < "$lock") && printf 'restore: lock %d\n' "$size" && cat "$lock" || return 1
projects package.json -print0 | while IFS= read -r -d '' f; do
# A path with a line break has no place in an answer made of lines, and no lockfile
# names a workspace there.
case "$f" in *$'\n'*) continue ;; esac
size=$(wc -c < "$f") && printf 'restore: file %d %s\n' "$size" "$f" && cat "$f" || exit 1
done
}
if [ -d "$kept" ] && vacant; then
hooks=
case "$pm" in
npm)
# From here: in the directory of a workspace's member npm refuses to answer.
answer=$(npm config get ignore-scripts < /dev/null) || none 'npm does not tell whether it runs scripts'
case "$answer" in false) hooks=on ;; true) hooks=off ;; esac ;;
pnpm)
answer=$(cd "$tool" && pnpm config list --json < /dev/null) || none 'pnpm does not tell whether it runs scripts'
workspace=
if [ -f pnpm-workspace.yaml ]; then workspace=$(cat pnpm-workspace.yaml) || none 'pnpm-workspace.yaml cannot be read'; fi
# grep's own status, because printf can fail by grep having seen enough.
printf '%s\n' "$answer" "$workspace" | grep -Eq '"ignore-?[Ss]cripts"[[:space:]]*:[[:space:]]*"?true|^ignoreScripts:[[:space:]]*true'
case "${PIPESTATUS[1]}:$answer" in 0:*) hooks=off ;; 1:*'{'*'}'*) hooks=on ;; esac ;;
yarn)
answer=$(cd "$tool" && yarn config get enableScripts < /dev/null) || none 'yarn does not tell whether it runs scripts'
case "$answer" in true) hooks=on ;; false) none 'yarn is set not to run the scripts of dependencies' ;; esac ;;
*) none "dross does not know how to ask $pm whether it runs scripts" ;;
esac
[ -n "$hooks" ] || none "$pm does not say clearly whether it runs scripts"
if old=$(cat "$kept/.dross-tree") && [ -n "$old" ] &&
manifests=$(cat "$kept/.dross-manifests") && rebuild=$(cat "$kept/.dross-rebuild") &&
(cd "$kept" && items | copy "$at") && retarget; then
printf 'restore: hit %s %s\n' "$key" "$at"
printf 'restore: manifests %s\n' "$manifests"
if [ "$hooks" = off ]; then printf 'restore: unhooked\n'; fi
if [ -n "$rebuild" ]; then printf '%s\n' "$rebuild" | sed 's/^/restore: rebuild /' || exit 1; fi
files || exit 1
exit 0
fi
echo 'the kept dependencies could not be copied whole' >&2
take_back || exit 1
fi
printf 'restore: miss %s %s\n' "$key" "$at"
files || exit 1
`

// takeBackScript removes what a takeScript put in the tree.
const takeBackScript = keptItems + `[ -e "$leg/at" ] || exit 0
at=$(cat "$leg/at") && [ -n "$at" ] && cd "$at" && take_back
`

// keepScript keeps what the install that follows a miss put in the tree. The copy
// is made under a name nothing looks for and renamed once it is whole.
//
// Where the install wrote into something that was pushed, the two cannot be told
// apart, and nothing is kept.
//
// Beside the dependencies go the tree they were installed in, readProject's digest,
// and the packages whose install scripts name a variable that says where the
// project is. A package whose files cannot be searched is taken to be one of them.
const keepScript = keptItems + `deps=$2 slot=$3 key=$4 at=$5 manifests=$6 new=$2/new
# What a failed rm leaves behind is never taken for a copy, and the next keep stops
# if it cannot remove it.
fail() { printf '%s\n' "$1" >&2; rm -rf "$new"; exit 1; }
cd "$at" || fail 'the lockfile directory cannot be entered'
[ -r "$leg/pushed" ] || fail 'the list of what was pushed is gone'
while IFS= read -r -d '' item; do
# 2>&1 because an item find complains about has changed too: it is gone.
changed=$(find "$item" -newer "$leg/pushed" 2>&1)
[ -z "$changed" ] || fail "the install changed $item, which was pushed"
done < "$leg/pushed"
mkdir -p "$deps" && rm -rf "$new" "$deps/$slot"-* && mkdir "$new" || fail 'the last copy could not be removed'
items | while IFS= read -r -d '' item; do
was_pushed "$item" || printf '%s\0' "$item" || exit 1
done | copy "$new" || fail 'the dependencies could not be copied'
[ -n "$(ls -A "$new")" ] || fail 'the install put no dependencies in the tree'
cd "$new" || fail 'the copy cannot be entered'
# grep's 1 is only that nothing matched.
find . -path '*/node_modules/*' -name package.json -type f -exec sh -c \
'grep -lE --null "\"(pre|post)?install\"[[:space:]]*:" "$@"; [ $? -le 1 ]' sh {} + |
while IFS= read -r -d '' f; do
dir=${f%/package.json}
name=${dir##*node_modules/}
# Deeper than a package's own directory it is a package.json nobody installs.
case "$name" in @*/*/*) continue ;; @*/*) ;; */*) continue ;; esac
grep -rqE --exclude-dir=node_modules 'INIT_CWD|PROJECT_CWD|npm_config_local_prefix|PNPM_SCRIPT_SRC_DIR' "$dir"
if [ $? -ne 1 ]; then printf '%s\n' "$name" || exit 1; fi
done | sort -u > .dross-rebuild || fail 'the scripts of the dependencies could not be searched'
printf '%s' "$tree" > .dross-tree && printf '%s' "$manifests" > .dross-manifests || fail 'the copy could not be labelled'
mv "$new" "$deps/$slot-$key" || fail 'the copy could not be put in place'
`

// hookScript runs one of the project's scripts with what a package manager gives
// it. The body is run directly and not through `<pm> run`, which would add the pre
// and post scripts again, and in pnpm may install first; the last is also why a
// `pnpm run` inside the script is told not to. No other package manager has that
// setting.
//
// takeScript has had both versions from this host already, so failing to get one
// here is a broken host and fails the leg.
const hookScript = `pm=$3
version=$("$pm" --version < /dev/null) && node=$(node --version < /dev/null) && program=$(command -v "$pm") ||
{ echo "$pm or node does not tell its version any more" >&2; exit 1; }
export INIT_CWD="$PWD" npm_execpath="$program" npm_config_user_agent="$pm/$version node/$node"
if [ "$pm" = pnpm ]; then export npm_config_verify_deps_before_run=false pnpm_config_verify_deps_before_run=false; fi
cd "$1" || exit 1
export PATH="$2:$PATH" npm_package_json="$PWD/package.json"
export npm_lifecycle_event="$4" npm_lifecycle_script="$5" npm_package_name="$6" npm_package_version="$7"
exec sh -c "$5" < /dev/null
`

var (
	// depsKeyRe is a key as takeScript makes it. It ends up in a path that is
	// removed.
	depsKeyRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// depsNameRe is a package's name. It is handed to the package manager, which
	// must not take one for an option.
	depsNameRe = regexp.MustCompile(`^(@[A-Za-z0-9~_][A-Za-z0-9._~-]*/)?[A-Za-z0-9_][A-Za-z0-9._~-]*$`)
)

// takenDeps is takeScript's answer. A zero one is an install that is not kept.
type takenDeps struct {
	hit       bool
	key       string // empty when nothing can be kept
	at        string // the lockfile's directory in this leg's tree
	unhooked  bool
	manifests string   // readProject's digest when the copy was made
	rebuild   []string // the dependencies whose scripts look at the project
	lock      []byte
	files     map[string][]byte // package.json bodies, by path below at
}

// note says something on the terminal that does not decide how the leg ends.
func (l *Launcher) note(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "mutation: "+format+"\n", args...)
}

// depsPlace is where one leg's dependencies are kept: the directory, and what the
// names of every copy made for this adapter and tool workdir start with.
func (l *Launcher) depsPlace() (dir, slot string, err error) {
	root, err := remote.RunsRoot(*l.Target)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(path.Clean(filepath.ToSlash(l.Workdir))))
	return path.Join(root, "deps"), fmt.Sprintf("%s-%x", l.Adapter, sum[:4]), nil
}

// lockfilesOf are a package manager's lockfiles. It is compared and not looked up,
// so that the names opened here are the table's and never come out of project.toml.
func lockfilesOf(pm string) []string {
	for name, files := range nodeLockfiles {
		if name == pm {
			return files
		}
	}
	// Not reached by a leg: restoreArgv has refused a package manager that is not
	// in nodeRestores, and the two tables have the same ones.
	return nil
}

// lockfilePaths are the places in the tree to look for a lockfile, nearest first:
// the tool's directory and each one above it. None when this checkout has no
// lockfile in any, and then the host is not asked. What it finds is what counts,
// because a lockfile can be here and not be pushed. One that cannot be looked at is
// an error and not a project without any.
func (l *Launcher) lockfilePaths(tree string) ([]string, error) {
	var out []string
	found := false
	for dir := path.Clean(filepath.ToSlash(l.Workdir)); ; dir = path.Dir(dir) {
		for _, name := range lockfilesOf(l.PackageManager) {
			c, err := pathfence.Contain(l.ProjectRoot, "project.toml mutation.stryker.workdir", path.Join(dir, name))
			if err != nil {
				return nil, err
			}
			switch _, err := pathfence.Stat(c); {
			case err == nil:
				found = true
			case !errors.Is(err, fs.ErrNotExist):
				return nil, err
			}
			out = append(out, path.Join(tree, dir, name))
		}
		if dir == "." {
			break
		}
	}
	if !found {
		return nil, nil
	}
	return out, nil
}

// restoreNode gives the tool, which runs at t, its dependencies: the kept ones and
// what the scripts make of this leg's sources, or else the install.
func (l *Launcher) restoreNode(t remote.Target, install []string) error {
	taken, err := l.takeDeps(t)
	if err != nil {
		return err
	}
	var project nodeProject
	known := taken.key != ""
	if known {
		if project, err = readProject(l.PackageManager, taken); err != nil {
			l.note("could not tell what an install makes of this project: %v — installing the dependencies on %s", err, l.Target.Host)
			known = false
		}
	}
	if taken.hit {
		// A package.json that now asks for something else is for the install to
		// judge, against the lockfile and by its own settings.
		usable := known && project.manifests == taken.manifests
		if usable {
			if usable, err = l.rebuildDeps(t, taken); err != nil {
				return err
			}
		}
		if usable {
			return l.runHooks(t, taken, project.hooks)
		}
		if err := l.takeDepsBack(); err != nil {
			return err
		}
	}
	if err := l.install(t, install); err != nil {
		return err
	}
	if !known {
		return nil
	}
	if err := l.keepDeps(taken, project.manifests); err != nil {
		l.note("could not keep this leg's dependencies on %s: %v — the next leg there installs them again", l.Target.Host, err)
	}
	return nil
}

// takeDeps asks the host for the kept dependencies. Not getting them is no error:
// the leg installs, in a tree with nothing of them in it. A connection that was
// cut is, as it is for every other step of a leg. The host may still be copying
// then, so there is no telling what is in the tree.
func (l *Launcher) takeDeps(t remote.Target) (takenDeps, error) {
	tree, err := l.legTree()
	if err != nil {
		return takenDeps{}, err
	}
	if len(lockfilesOf(l.PackageManager)) == 0 {
		l.note("installing the dependencies on %s: dross keeps none of %s's", l.Target.Host, l.PackageManager)
		return takenDeps{}, nil
	}
	lockfiles, err := l.lockfilePaths(tree.Workdir)
	if err != nil {
		l.note("could not look for this project's lockfile: %v — installing the dependencies on %s", err, l.Target.Host)
		return takenDeps{}, nil
	}
	if len(lockfiles) == 0 {
		return takenDeps{}, nil // the install says what it thinks of that
	}
	deps, slot, err := l.depsPlace()
	if err != nil {
		return takenDeps{}, err
	}
	script, err := remote.Script(t, append([]string{"bash", "-c", takeScript, "dross-take",
		tree.Workdir, deps, l.PackageManager, slot}, lockfiles...))
	if err != nil {
		return takenDeps{}, err
	}
	argv, err := remote.SSHArgs(t)
	if err != nil {
		return takenDeps{}, err
	}
	var out bytes.Buffer
	cmd := launcherCommand(argv, script)
	cmd.Stdout, cmd.Stderr = &out, os.Stderr
	err = l.classified(argv[0], cmd.Run())
	if errors.Is(err, remote.ErrTransport) {
		return takenDeps{}, fmt.Errorf("look for kept dependencies: %w", err)
	}
	var taken takenDeps
	var why string
	if err == nil {
		taken, why, err = parseTaken(out.Bytes(), lockfiles)
	}
	if err != nil {
		l.note("could not take the kept dependencies on %s: %v — installing them", l.Target.Host, err)
		return takenDeps{}, l.takeDepsBack()
	}
	if why != "" {
		l.note("installing the dependencies on %s: %s", l.Target.Host, why)
	}
	return taken, nil
}

// takeDepsBack removes the kept dependencies from this leg's tree. An install on
// top of them could leave a mixture, so failing to ends the leg.
func (l *Launcher) takeDepsBack() error {
	tree, err := l.legTree()
	if err != nil {
		return err
	}
	script, err := remote.Script(tree, []string{"bash", "-c", takeBackScript, "dross-take-back", tree.Workdir})
	if err != nil {
		return err
	}
	if err := l.runTreeScript(script); err != nil {
		return fmt.Errorf("remove the kept dependencies from this leg's tree: %w", err)
	}
	return nil
}

// parseTaken reads takeScript's answer, or why nothing is kept. Lines that are not
// part of it are what a login shell says. lockfiles are the places the script was
// told to look in.
func parseTaken(out []byte, lockfiles []string) (taken takenDeps, why string, err error) {
	taken.files = map[string][]byte{}
	body := func(size string) ([]byte, error) {
		n, err := strconv.Atoi(size)
		if err != nil || n < 0 || n > len(out) {
			return nil, errors.New("the host's answer was cut short")
		}
		//dross:taint-cleared the bytes of one of the project's own pushed files, a lockfile or a package.json, cut out by their size; they are parsed and never shown
		b := bytes.Clone(out[:n])
		out = out[n:]
		return b, nil
	}
	answered := false
	for len(out) > 0 {
		line, rest, _ := bytes.Cut(out, []byte("\n"))
		out = rest
		said, ok := strings.CutPrefix(string(line), "restore: ")
		if !ok {
			continue
		}
		word, arg, _ := strings.Cut(said, " ")
		first, second, _ := strings.Cut(arg, " ")
		switch word {
		case "none":
			return takenDeps{}, arg, nil
		case "hit", "miss":
			if !depsKeyRe.MatchString(first) {
				return takenDeps{}, "", errors.New("the host answered with no key")
			}
			//dross:taint-cleared a key that passed the shape check is 64 hex digits that dross's own script computed
			taken.key = strings.Clone(first)
			// The directory is one the script was told, or there is no answer.
			for _, f := range lockfiles {
				if path.Dir(f) == second {
					answered = true
					taken.hit, taken.at = word == "hit", path.Dir(f)
				}
			}
		case "unhooked":
			taken.unhooked = true
		case "manifests":
			taken.manifests = first
		case "rebuild":
			if !depsNameRe.MatchString(arg) {
				return takenDeps{}, "", errors.New("the host answered with something that is no package name")
			}
			//dross:taint-cleared a name that passed the shape check is the directory name of a package the project's own install put in node_modules
			name := strings.Clone(arg)
			taken.rebuild = append(taken.rebuild, name)
		case "lock":
			if taken.lock, err = body(first); err != nil {
				return takenDeps{}, "", err
			}
		case "file":
			//dross:taint-cleared the path of a package.json in the pushed sources, as find prints it; nothing else of the output is kept
			name := strings.Clone(second)
			if taken.files[path.Clean(name)], err = body(first); err != nil {
				return takenDeps{}, "", err
			}
		default:
			return takenDeps{}, "", errors.New("the host's answer has a line dross does not know")
		}
	}
	if !answered {
		return takenDeps{}, "", errors.New("the host gave no answer")
	}
	return taken, "", nil
}

// keepDeps keeps what the install just put in the tree, in place of what was kept
// before for this adapter and tool workdir.
func (l *Launcher) keepDeps(taken takenDeps, manifests string) error {
	tree, err := l.legTree()
	if err != nil {
		return err
	}
	deps, slot, err := l.depsPlace()
	if err != nil {
		return err
	}
	script, err := remote.Script(tree, []string{"bash", "-c", keepScript, "dross-keep",
		tree.Workdir, deps, slot, taken.key, taken.at, manifests})
	if err != nil {
		return err
	}
	return l.runTreeScript(script)
}

// runQuietly runs a command in the directory t is rooted at. What it printed is
// shown only when it fails, as an install's output is not shown.
func (l *Launcher) runQuietly(t remote.Target, argv []string) error {
	script, err := remote.Script(t, argv)
	if err != nil {
		return err
	}
	full, err := remote.SSHArgs(t)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	cmd := launcherCommand(full, script)
	cmd.Stdout, cmd.Stderr = &out, &out
	err = l.classified(full[0], cmd.Run())
	if err != nil {
		// A terminal that cannot be written to leaves nowhere to say so, and err is
		// returned either way.
		_, _ = os.Stderr.Write(out.Bytes())
	}
	return err
}

// rebuildDeps runs the install scripts of the dependencies that look at the project
// again. It goes through the package manager, which knows whether it may run them
// at all. False is that they failed, and the leg has to install.
func (l *Launcher) rebuildDeps(t remote.Target, taken takenDeps) (bool, error) {
	if taken.unhooked || len(taken.rebuild) == 0 {
		return true, nil
	}
	err := l.runQuietly(t, append([]string{l.PackageManager, "rebuild"}, taken.rebuild...))
	if errors.Is(err, remote.ErrTransport) {
		return false, fmt.Errorf("run the scripts of %s again: %w", strings.Join(taken.rebuild, ", "), err)
	}
	if err != nil {
		l.note("could not run the scripts of %s again on %s: %v — installing the dependencies", strings.Join(taken.rebuild, ", "), l.Target.Host, err)
		return false, nil
	}
	return true, nil
}

// projectHook is one of the project's own scripts.
type projectHook struct {
	pkg  nodePackage
	name string
}

// runHooks runs the project's scripts one at a time, so that a failure has a name.
//
// A failure also gives up the kept dependencies: a script that patches them may
// fail only because an earlier version of it already did.
func (l *Launcher) runHooks(t remote.Target, taken takenDeps, hooks []projectHook) error {
	for _, h := range hooks {
		dir := path.Join(taken.at, h.pkg.dir)
		var bins []string
		for d := dir; ; d = path.Dir(d) {
			bins = append(bins, path.Join(d, "node_modules", ".bin"))
			if d == taken.at {
				break
			}
		}
		err := l.runQuietly(t, []string{"bash", "-c", hookScript, "dross-hook",
			dir, strings.Join(bins, ":"), l.PackageManager, h.name, h.pkg.Scripts[h.name], h.pkg.Name, h.pkg.Version})
		if err != nil {
			if !errors.Is(err, remote.ErrTransport) {
				l.forgetDeps(taken)
			}
			return fmt.Errorf("the project's `%s` script, which every install runs, failed in %s on %s: %w",
				h.name, path.Join(".", h.pkg.dir, "package.json"), l.Target.Host, err)
		}
	}
	return nil
}

// forgetDeps removes the kept dependencies this leg took. It is called as the leg
// fails for another reason, so failing to is only said.
func (l *Launcher) forgetDeps(taken takenDeps) {
	deps, slot, err := l.depsPlace()
	if err == nil {
		var script string
		if script, err = remote.Script(*l.Target, []string{"rm", "-rf", path.Join(deps, slot+"-"+taken.key)}); err == nil {
			err = l.runTreeScript(script)
		}
	}
	if err != nil {
		l.note("could not remove the kept dependencies from %s: %v", l.Target.Host, err)
	}
}

// nodePackage is the part of a package.json an install's scripts depend on.
type nodePackage struct {
	dir     string // below the lockfile's directory; empty for the root
	Name    string
	Version string
	Scripts map[string]string

	Dependencies         map[string]string
	DevDependencies      map[string]string
	OptionalDependencies map[string]string
}

// nodeProject is what the pushed package.json files say about an install: the
// project's scripts that one would run, in its order, and a digest of all the rest.
//
// The digest is of everything in them but the scripts and the root's version, and
// not of the fields known to matter: package managers keep adding settings there,
// and one that was missed would go unnoticed. The root's version is changed by
// every release and nothing depends on the root.
type nodeProject struct {
	hooks     []projectHook
	manifests string
}

func readProject(pm string, taken takenDeps) (nodeProject, error) {
	order, ok := nodeHookOrders[pm]
	if !ok {
		return nodeProject{}, fmt.Errorf("no script order is known for %q", pm)
	}
	dirs, err := workspaceDirs(pm, taken.lock)
	if err != nil {
		return nodeProject{}, err
	}
	var digest bytes.Buffer
	root, members := nodePackage{}, []nodePackage(nil)
	for _, dir := range append([]string{""}, dirs...) {
		name := path.Join(dir, "package.json")
		body, ok := taken.files[name]
		if !ok {
			continue // a workspace need not have one at its root
		}
		p := nodePackage{dir: dir}
		if err := json.Unmarshal(body, &p); err != nil {
			return nodeProject{}, fmt.Errorf("%s: %w", name, err)
		}
		var rest map[string]any
		if err := json.Unmarshal(body, &rest); err != nil {
			return nodeProject{}, fmt.Errorf("%s: %w", name, err)
		}
		delete(rest, "scripts")
		if dir == "" {
			delete(rest, "version")
			root = p
		} else {
			members = append(members, p)
		}
		settings, err := json.Marshal(rest)
		if err != nil {
			return nodeProject{}, fmt.Errorf("%s: %w", name, err)
		}
		digest.WriteString(fmt.Sprintf("%q %s\n", dir, settings)) // a bytes.Buffer takes every write
	}
	out := nodeProject{manifests: fmt.Sprintf("%x", sha256.Sum256(digest.Bytes()))}
	if taken.unhooked {
		return out, nil
	}
	members = dependenciesFirst(members)

	add := func(p nodePackage, names ...string) {
		for _, name := range names {
			if p.Scripts[name] != "" {
				out.hooks = append(out.hooks, projectHook{pkg: p, name: name})
			}
		}
	}
	add(root, order.first...)
	if order.byHook {
		for _, name := range order.member {
			for _, m := range members {
				add(m, name)
			}
		}
	} else {
		for _, m := range members {
			add(m, order.member...)
		}
	}
	add(root, order.root...)
	return out, nil
}

// yarnWorkspaceRe finds a member's directory in yarn's lockfile.
var yarnWorkspaceRe = regexp.MustCompile(`(?m)^  resolution: ".+@workspace:([^"]+)"`)

// workspaceDirs are the directories of the workspace's members, the root not
// among them, sorted. They are read from the lockfile, which names each one the
// install covers: a package.json elsewhere in the sources is somebody's fixture.
func workspaceDirs(pm string, lock []byte) ([]string, error) {
	var found []string
	switch pm {
	case "npm":
		var l struct {
			Packages map[string]json.RawMessage `json:"packages"`
		}
		if err := json.Unmarshal(lock, &l); err != nil {
			return nil, fmt.Errorf("npm's lockfile: %w", err)
		}
		for dir := range l.Packages {
			if !strings.Contains("/"+dir+"/", "/node_modules/") {
				found = append(found, dir)
			}
		}
	case "pnpm":
		importers := false
		for _, line := range strings.Split(string(lock), "\n") {
			line = strings.TrimRight(line, "\r")
			switch {
			case line == "importers:":
				importers = true
			case line != "" && line[0] != ' ':
				importers = false
			case importers && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   "):
				dir := strings.TrimSuffix(strings.TrimSuffix(line[2:], " {}"), ":")
				found = append(found, strings.Trim(dir, `'"`))
			default:
				// Blank, or what an importer or another section holds.
			}
		}
	case "yarn":
		for _, m := range yarnWorkspaceRe.FindAllSubmatch(lock, -1) {
			found = append(found, string(m[1]))
		}
	default:
		return nil, fmt.Errorf("dross does not read the lockfile of %q", pm)
	}
	var dirs []string
	for _, dir := range found {
		if dir = path.Clean(dir); dir != "." {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs), nil
}

// dependenciesFirst orders members so that each comes after the members it depends
// on, and otherwise leaves them as they are.
func dependenciesFirst(members []nodePackage) []nodePackage {
	byName := map[string]nodePackage{}
	for _, m := range members {
		if m.Name != "" {
			byName[m.Name] = m
		}
	}
	var out []nodePackage
	seen := map[string]bool{}
	var visit func(m nodePackage)
	visit = func(m nodePackage) {
		if seen[m.dir] {
			return
		}
		seen[m.dir] = true
		var needs []string
		for _, deps := range []map[string]string{m.Dependencies, m.DevDependencies, m.OptionalDependencies} {
			for name := range deps {
				needs = append(needs, name)
			}
		}
		slices.Sort(needs)
		for _, name := range needs {
			if d, ok := byName[name]; ok {
				visit(d)
			}
		}
		out = append(out, m)
	}
	for _, m := range members {
		visit(m)
	}
	return out
}
