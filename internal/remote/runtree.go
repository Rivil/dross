package remote

// A mutation leg's own copy of the sources.
//
// A leg runs for hours, and the granted workdir belongs to whoever syncs into it
// next. So each leg measures a tree of its own:
//
//	<workdir>/.dross-runs/<id>/   the run's state, and who the tree belongs to
//	<runs root>/<id>/tree/        its sources; the mutation tool's cwd
//	<runs root>/seed/             the sources the last leg pushed
//
// The runs root is beside the workdir and never in it: a suite run in the shared
// workdir walks everything below it, and would find every source file again in
// each tree.
//
// seed/ and the shared workdir only save transfer. Neither is trusted: the push
// that follows a prepare compares the tree by content and deletes what it did
// not send (see LegPushRules), so whatever a prepare put in the tree, the leg
// measures the sources that were pushed. The one thing not compared by content
// is the .git objects of a linked worktree, which SyncSteps sends in a step of
// its own, by size and time.
//
// A tree outlives its leg only when the leg was cut off or the run is waiting to
// be collected; treesweep.go removes the first kind.

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// LegKind is how a leg is run, which decides when its tree may be removed.
type LegKind string

const (
	// AttachedLeg runs under a hold session. Its tree is over when the run named
	// beside it in the owner file no longer holds the host lock.
	AttachedLeg LegKind = "attached"
	// DetachedLeg runs on its own, with its state files saying how it stands.
	DetachedLeg LegKind = "detached"
)

const (
	// ownerFile is in the run directory: "<kind> <the lock holder's run id>".
	ownerFile = "owner"
	// cacheDirName is beside the granted workdir and holds what dross keeps there.
	cacheDirName = ".dross-cache"
	// seedDir is in the runs root.
	seedDir = "seed"
	// treeLockWait bounds, in seconds, how long a prepare, a refresh or a sweep
	// waits for another one on the same workdir. Each holds the lock for one
	// local copy, the removal of old trees, or both.
	treeLockWait = 600
)

// legIDRe is the shape of every id a tree can have. Nothing else in the runs
// root has it, so seed and deps are never taken for a run.
var legIDRe = regexp.MustCompile(`^r-[0-9][A-Za-z0-9._-]*$`)

// LegPushRules are the rules a push into a leg's tree hands SyncSteps, and only
// SyncSteps: it spells --delete-excluded out, which openrsync cannot be given
// (see spellOutDeleteExcluded).
//
//   - --checksum, because a seeded file can match in size and time and still
//     hold other bytes.
//   - --delete-excluded, because an exclude otherwise protects the host's copy:
//     a git-ignored file that came with the seed would stay, and be measured.
func LegPushRules() []string { return []string{"--checksum", "--delete-excluded"} }

// RunsRoot is the host directory that holds this workdir's leg trees:
// <workdir's parent>/.dross-cache/<workdir's name>.runs.
//
// It is derived from the granted workdir alone. ScratchBase moves the build
// cache and not this, so a run's tree is found again after that setting changes.
// The .runs suffix keeps it out of .dross-cache/<name>, the build cache, which
// is removed whole when a leg ends. It does not keep it out of the build cache
// of another workdir beside this one that is itself called <name>.runs: two such
// grants on one host must not share a parent.
func RunsRoot(t Target) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	if t.Workdir == "/" {
		return "", fmt.Errorf("remote workdir %q has nothing beside it to keep run trees in: %w", t.Workdir, ErrUnsafeTarget)
	}
	return path.Join(path.Dir(t.Workdir), cacheDirName, path.Base(t.Workdir)+".runs"), nil
}

// RunTree is the same target rooted at a leg's own tree. It remembers the granted
// workdir, as In does.
func RunTree(t Target, id string) (Target, error) {
	p, err := legPathsOf(t, id)
	if err != nil {
		return Target{}, err
	}
	out := t
	out.granted = t.grantedWorkdir()
	out.Workdir = p.tree
	if err := out.Validate(); err != nil {
		return Target{}, err
	}
	return out, nil
}

// legPaths are one leg's directories on the host, all absolute.
type legPaths struct {
	root string // the runs root
	run  string // the run directory, inside the workdir
	leg  string // what is removed when the tree goes
	tree string // the sources
	seed string
}

func legPathsOf(t Target, id string) (legPaths, error) {
	root, err := RunsRoot(t)
	if err != nil {
		return legPaths{}, err
	}
	if !legIDRe.MatchString(id) {
		return legPaths{}, fmt.Errorf("remote: %q is not a run id: %w", id, ErrUnsafeTarget)
	}
	run, err := RunDir(id)
	if err != nil {
		return legPaths{}, err
	}
	leg := path.Join(root, id)
	return legPaths{
		root: root,
		run:  path.Join(t.Workdir, run),
		leg:  leg,
		tree: path.Join(leg, "tree"),
		seed: path.Join(root, seedDir),
	}, nil
}

// notSeeded are the rules for what a leg's tree does not take from the shared
// workdir: other runs' state, dependencies, reports and what the tools leave
// behind. None of it is source. A tracked file one of them happens to match is
// seeded from seed/ or pushed, and .gitignore's anchored rules matching too
// little (see ignoreRule) costs a copy the push then deletes.
var notSeeded = []string{
	"--exclude=/" + RunsDirName,
	"--exclude=node_modules",
	"--exclude=reports/",
	"--exclude=.stryker-tmp",
	"--exclude=StrykerOutput",
	gitignoreMergeRule,
}

// PrepareTreeScript builds the script that claims id and fills its tree with
// what the host already has. The push has to follow it.
//
// The run directory is claimed with a plain mkdir, so of two dispatches with one
// id the second fails and touches nothing. It is made before the tree, and
// DropScript removes it after the tree: a tree always has a run directory beside
// it that says whose it is.
//
// The two copies may fail. A seed cut short, or a file replaced in the shared
// workdir while it is read, leaves the push more to send and nothing wrong, so
// it is said on stdout and the script goes on. Everything else ends it non-zero,
// with the reason on stdout, which is the stream ExecScript returns.
//
// It first removes the trees of runs that are over, as SweepScript does and with
// the same writtenOff ids, so that the space is there for this one. ParseSweep
// reads what that said.
func PrepareTreeScript(t Target, id string, kind LegKind, writtenOff ...string) (string, error) {
	p, err := legPathsOf(t, id)
	if err != nil {
		return "", err
	}
	if kind != AttachedLeg && kind != DetachedLeg {
		return "", fmt.Errorf("remote: %q is not a kind of leg: %w", kind, ErrUnsafeTarget)
	}
	holder := t.Lock.Holder.RunID
	if !legIDRe.MatchString(holder) {
		return "", fmt.Errorf("remote: a tree on %q needs the run id that takes the host lock, not %q: %w", t.Host, holder, ErrUnsafeTarget)
	}
	sweep, err := sweepText(t, p.root, id, writtenOff)
	if err != nil {
		return "", err
	}
	q := shellQuote
	owner := path.Join(p.run, ownerFile)
	say := func(what string) string { return "printf 'prepare: %s\\n' " + q(what) }
	refuse := func(why string) string { return "{ " + say(why) + "; exit 1; }\n" }
	short := func(from string) string { return say(from + " was not copied whole; the push sends the rest") }
	// Only what this script made: the claim is ours, so its directory goes, but
	// rmdir leaves a leg directory that turns out to hold somebody's tree.
	undo := "rmdir " + q(p.leg) + " 2>/dev/null; rm -f " + q(owner) + " " + q(owner+".tmp") + "; rmdir " + q(p.run)

	var b strings.Builder
	b.WriteString(openRunsRoot(t, p.root, refuse))
	b.WriteString(sweep)
	b.WriteString("mkdir " + q(p.run) + " || " + refuse("run "+id+" already exists on this host, or could not be created"))
	b.WriteString(writeWhole("printf '%s\\n' "+q(string(kind)+" "+holder), owner) +
		" && mkdir " + q(p.leg) + " && mkdir " + q(p.tree) + " || { " + undo + "; " +
		say("could not create a tree for run "+id) + "; exit 1; }\n")
	// stdin is this script, so nothing it starts may read it.
	b.WriteString("if [ -d " + q(p.seed) + " ]; then rsync -a " + q(p.seed+"/") + " " + q(p.tree+"/") + " < /dev/null || " +
		short("the seed") + "; fi\n")
	// -u keeps the seed's copy of a file where that is the newer one.
	b.WriteString("rsync -a -u")
	for _, rule := range notSeeded {
		b.WriteString(" " + q(rule))
	}
	b.WriteString(" " + q(t.Workdir+"/") + " " + q(p.tree+"/") + " < /dev/null || " + short("the shared workdir") + "\n")
	b.WriteString("exit 0\n")
	return b.String(), nil
}

// RefreshSeedScript builds the script that makes seed/ what a leg just pushed.
// It belongs straight after the push: once the tool has started, the tree also
// holds what it wrote.
//
// --checksum so a damaged file in the seed is mended rather than sent again by
// every leg after this one.
func RefreshSeedScript(t Target, id string) (string, error) {
	p, err := legPathsOf(t, id)
	if err != nil {
		return "", err
	}
	q := shellQuote
	refuse := func(why string) string { return "{ printf 'seed: %s\\n' " + q(why) + "; exit 1; }\n" }
	return "[ -d " + q(p.tree) + " ] || " + refuse("run "+id+" has no tree on this host") +
		treeLock(p.root, refuse) +
		"mkdir -p " + q(p.seed) + " || " + refuse("could not create the seed directory") +
		"rsync -a --checksum --delete " + q(p.tree+"/") + " " + q(p.seed+"/") + " < /dev/null\n", nil
}

// DropScript builds the script that removes a leg's tree and then its run
// directory. In that order, and the second only when the first worked: a drop
// that is cut off leaves a run directory for a later sweep to go by, and never a
// tree with nothing to say whose it is. Dropping what is not there succeeds.
//
// The run is retired with it, so its push is stopped first, and SaidPushStopped reads
// whether it is. The removal goes ahead either way. An attached leg has no push, and
// what its drop prints goes to the terminal, so of that one nothing is said.
func DropScript(t Target, id string) (string, error) {
	p, err := legPathsOf(t, id)
	if err != nil {
		return "", err
	}
	return pushOffFunc + removeFunc + "__dross_push_off " + shellQuote(p.run) + " && " +
		"{ grep -qs '^" + string(AttachedLeg) + " ' " + shellQuote(path.Join(p.run, ownerFile)) + " || " + sayPushStopped + "; }\n" +
		"__dross_remove " + shellQuote(p.leg) + " && __dross_remove " + shellQuote(p.run) + "\n", nil
}

// removeFunc defines `__dross_remove <path>`. A read-only directory, such as a
// Go module cache is made of, keeps its files until it is made writable. That is
// the second try and not the first: by then rm has removed the path itself if it
// was a link, so chmod never follows one out of the tree.
const removeFunc = `__dross_remove() {
rm -rf -- "$1" 2>/dev/null && return
chmod -R u+rwx -- "$1" 2>/dev/null
rm -rf -- "$1"
}
`

// openRunsRoot makes the directories run trees are kept in and takes treeLock.
func openRunsRoot(t Target, root string, refuse func(string) string) string {
	return "mkdir -p " + shellQuote(path.Join(t.Workdir, RunsDirName)) + " " + shellQuote(root) + " || " +
		refuse("could not create the directories run trees are kept in") + treeLock(root, refuse)
}

// treeLock holds the runs root's own lock on fd 8 for the rest of the script, so
// a seed is never read while it is being rewritten. The directory itself is the
// lock file, which leaves nothing extra in it. This is not the host lock: it is
// held for a copy, not for a measurement, and only against legs of this workdir.
func treeLock(root string, refuse func(string) string) string {
	return "exec 8< " + shellQuote(root) + " || " + refuse("could not open "+root) +
		LockTool + " -w " + strconv.Itoa(treeLockWait) + " 8 || " +
		refuse("could not lock "+root+": another run is still copying there, or "+LockTool+" is not installed")
}
