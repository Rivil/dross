package remote

import (
	"fmt"
	"path"
	"strconv"
	"strings"
)

// CancelOutcome is what a cancel did about the run's process. The run's
// directories are removed whichever it is.
type CancelOutcome string

const (
	// CancelKilled means the run was alive, was signalled, and has ended.
	CancelKilled CancelOutcome = "killed"
	// CancelNothing means the run's process was already gone, and so was every
	// other process of its group.
	CancelNothing CancelOutcome = "nothing to kill"
	// CancelNotOurs means the recorded pid now belongs to another process, which
	// was left alone. The run itself is over.
	CancelNotOurs CancelOutcome = "not ours"
	// CancelUnconfirmed means something of the run may still be running. Nothing
	// on the host says whether the recorded process is it, or that process is
	// gone and its group is not, and nothing was signalled; or it was signalled
	// and outlived that, or could not be watched ending.
	CancelUnconfirmed CancelOutcome = "could not confirm"
)

// cancelPrefix is how the script reports its outcome on stdout.
const cancelPrefix = "cancel: "

// cancelWaitTries is how many times, a fifth of a second apart, a cancel looks
// for a signalled run to end: once round after TERM, once more after KILL.
const cancelWaitTries = 15

// CancelScript builds the script that stops a detached run and removes its
// directories from the host. runDir and treeDir are the run record's own:
// runDir is relative to the workdir, and treeDir is empty for a run dispatched
// by an earlier dross, which had no tree.
//
// Both end up under rm -rf, so each has to be exactly what this workdir's grant
// makes it for one run id. Anything else is refused before there is a script.
//
// What each step rests on:
//
//   - Only a run the liveness probe calls alive is signalled. A pid file
//     outlives its process, and after a reboot or enough forks the number is
//     somebody else's. The signal goes to the process GROUP, because setsid made
//     the job a group leader and the tool and its tests are its children.
//   - The operand is checked to be above 1 on top of the probe's own checks:
//     `kill -- -1` is every process the user has.
//   - The directories go after the group has ended. A child that is still
//     writing would make them again behind the rm.
//   - The run's push is stopped before anything else. A run that is sending has
//     already ended, and killed half-way its push might or might not have arrived.
//     SaidPushStopped reads whether it is stopped. The rest is done either way.
//   - TERM is sent on every look, not once. A job caught between its fork and
//     its setsid is already alive and does not lead a group yet.
//   - The tree goes before the run directory, as in DropScript.
//   - An exit code settles a run whose process cannot be judged: it is over.
//   - A job that died alone, to the OOM killer say, can leave the tool running in
//     its group. Those processes are not signalled: with the job gone, nothing
//     ties the group to this run. The outcome says they may be there. A pid in
//     use by a live process needs no such look, because the kernel does not hand
//     out a pid while a group still has its number.
//   - A workdir that is gone has no pid to read. That proves nothing about the
//     process, and the tree beside it is still removed.
func CancelScript(t Target, runDir, treeDir string) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	id := path.Base(runDir)
	if want, err := RunDir(id); err != nil || want != runDir {
		return "", fmt.Errorf("remote: %q is not a run directory of %s: %w", runDir, t.Workdir, ErrUnsafeTarget)
	}
	remove := "__dross_remove " + shellQuote(path.Join(t.Workdir, runDir)) + "\n"
	if treeDir != "" {
		p, err := legPathsOf(t, id)
		if err != nil {
			return "", err
		}
		if treeDir != p.tree && treeDir != p.leg {
			return "", fmt.Errorf("remote: %q is not the tree of run %s on %s: %w", treeDir, id, t.Host, ErrUnsafeTarget)
		}
		remove = "__dross_remove " + shellQuote(p.leg) + " && " + remove
	}
	exit := shellQuote(path.Join(runDir, "exit"))
	say := func(o CancelOutcome) string { return "printf '" + cancelPrefix + "%s\\n' " + shellQuote(string(o)) }

	var b strings.Builder
	b.WriteString(livenessFunc())
	b.WriteString(removeFunc)
	b.WriteString(cancelFuncs)
	b.WriteString(pushOffFunc)
	b.WriteString("__dross_push_off " + shellQuote(path.Join(t.Workdir, runDir)) + " && " + sayPushStopped + "\n")
	b.WriteString("__live=unknown; __pid=\n")
	b.WriteString("if cd " + shellQuote(t.Workdir) + " 2>/dev/null; then\n")
	b.WriteString("__dross_live " + shellQuote(runDir) + "\n")
	b.WriteString("if [ \"$__live\" = unknown ] && [ -s " + exit + " ]; then __live=dead; fi\n")
	b.WriteString("fi\n")
	b.WriteString("case \"$__live\" in\n")
	b.WriteString("alive) if __dross_end TERM || __dross_end KILL; then " + say(CancelKilled) + "; else " + say(CancelUnconfirmed) + "; fi ;;\n")
	b.WriteString("dead|rebooted) if __dross_taken; then " + say(CancelNotOurs) +
		"; elif [ \"$__live\" = dead ] && [ -n \"$__pid\" ] && __dross_running; then " + say(CancelUnconfirmed) +
		"; else " + say(CancelNothing) + "; fi ;;\n")
	b.WriteString("*) " + say(CancelUnconfirmed) + " ;;\n")
	b.WriteString("esac\n")
	b.WriteString(remove)
	return b.String(), nil
}

// cancelFuncs defines three shell functions over the probe's __pid.
//
// `__dross_running` succeeds while the job or anything in its group can still
// run. The job is asked about by pid as well, for the moment before it leads its
// group. It reads /proc rather than sending signal 0, which a zombie nobody has
// waited for also answers. The fields after the pid are counted from the last
// ") ", because the command name ahead of it may hold anything: state, parent,
// group. cat's complaints are dropped because processes end while it reads, but
// a look that read no process at all is not an empty group: this shell is always
// there to be seen. Only having looked and found none says the group has ended.
//
// `__dross_taken` succeeds when the pid is in use by a process that can run. A
// zombie is not one: it may be the run's own, which nobody has waited for.
// One whose status cannot be read counts as in use. Nothing is signalled either
// way; it only decides which of the two outcomes is reported.
//
// `__dross_end <signal>` signals the group until it has ended, and fails if it
// has not after cancelWaitTries looks. A signal that finds no group is not an
// error here: the next look says whether that is because it has ended.
var cancelFuncs = `__dross_running() {
[ "$(cat "$__proc"/[0-9]*/stat 2>/dev/null | awk -v g="$__pid" '
{ pid = $1; sub(/^.*\) /, "") }
(pid == g || $3 == g) && $1 != "Z" && $1 != "X" { found = 1; exit }
END { if (NR && !found) print "ended" }')" != ended ]
}
__dross_taken() {
[ -n "$__pid" ] && [ -d "$__proc/$__pid" ] || return 1
case "$(awk '/^State:/ { print $2; exit }' "$__proc/$__pid/status" 2>/dev/null)" in Z|X) return 1 ;; esac
}
__dross_end() {
local i=0
[ -n "$__pid" ] && [ "$__pid" -gt 1 ] || return 1
while [ "$i" -lt ` + strconv.Itoa(cancelWaitTries) + ` ]; do
kill -"$1" -- "-$__pid" 2>/dev/null
sleep 0.2
__dross_running || return 0
i=$((i + 1))
done
return 1
}
`

// ParseCancel reads the outcome out of CancelScript's output. Other lines are
// ignored, as ParseStatus ignores them: a login shell may greet first.
func ParseCancel(out string) (CancelOutcome, error) {
	for _, line := range strings.Split(out, "\n") {
		word, ok := strings.CutPrefix(strings.TrimSpace(line), cancelPrefix)
		if !ok {
			continue
		}
		for _, o := range []CancelOutcome{CancelKilled, CancelNothing, CancelNotOurs, CancelUnconfirmed} {
			if word == string(o) {
				return o, nil
			}
		}
	}
	return "", fmt.Errorf("remote: the cancel did not say what it did")
}
