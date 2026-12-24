package remote

// Removing leg trees nobody needs any more.
//
// A leg that ends in the ordinary way drops its own tree. This is for the rest:
// a leg that was killed, a run that died, and a run dross gave up on while the
// host could not be reached. It runs at the start of every prepare, and on its
// own (SweepScript). KeepScript is for one run the caller names.
//
// A tree is removed only on evidence that its run is over. There is no age rule,
// because a run may be scheduled for any time and measure for hours, and no
// process is ever signalled: that is CancelScript's, with somebody asking for it.

import (
	"fmt"
	"path"
	"strconv"
	"strings"
)

// sweepPrefix starts every line a sweep prints. sweepDone then names a
// written-off run it has finished with; anything else is for a person.
const (
	sweepPrefix = "sweep: "
	sweepDone   = "finished with "
)

// SweepScript builds the script that removes the trees of this workdir whose run
// is over. writtenOff are the ids of runs that no record on the caller's machine
// needs (localstore.SweepableLeftovers, for this host and workdir only).
//
// It exits 0 when it could look, whatever it could remove: see ParseSweep.
func SweepScript(t Target, writtenOff []string) (string, error) {
	root, err := RunsRoot(t)
	if err != nil {
		return "", err
	}
	sweep, err := sweepText(t, root, "", writtenOff)
	if err != nil {
		return "", err
	}
	refuse := func(why string) string {
		return "{ printf '" + sweepPrefix + "%s\\n' " + shellQuote(why) + "; exit 1; }\n"
	}
	return openRunsRoot(t, root, refuse) + sweep + "exit 0\n", nil
}

// ParseSweep reads what a sweep said, on its own or ahead of a prepare. finished
// are the written-off runs with nothing left on the host, whose leftovers the
// caller can forget. notes say what it could not do.
func ParseSweep(out string) (finished, notes []string) {
	for _, line := range strings.Split(out, "\n") {
		said, ok := strings.CutPrefix(strings.TrimSpace(line), sweepPrefix)
		if !ok {
			continue
		}
		if id, ok := strings.CutPrefix(said, sweepDone); ok && legIDRe.MatchString(id) {
			finished = append(finished, id)
			continue
		}
		notes = append(notes, said)
	}
	return finished, notes
}

// sweepText renders the sweep itself. It belongs after openRunsRoot: with the
// runs root locked no tree can appear while it looks. preparing is the run
// directory id a prepare is about to claim, or empty; a prepare refuses an id
// that is taken, so it must not be cleared out of the way here.
//
// It never ends the script. A sweep that fails costs disk space, which is no
// reason to refuse the leg that follows it.
func sweepText(t Target, root, preparing string, writtenOff []string) (string, error) {
	var ids []string
	for _, id := range writtenOff {
		if !legIDRe.MatchString(id) {
			return "", fmt.Errorf("remote: %q is not a run id: %w", id, ErrUnsafeTarget)
		}
		if id != preparing {
			ids = append(ids, id)
		}
	}
	q := shellQuote
	return "__root=" + q(root) + "\n__runs=" + q(path.Join(t.Workdir, RunsDirName)) + "\n" +
		"__self=" + q(t.Lock.Holder.RunID) + "\n__skip=" + q(preparing) + "\n" +
		// The ids are checked above to hold nothing a shell would split or expand.
		"__off=" + q(" "+strings.Join(ids, " ")+" ") + "\n" +
		livenessFunc() + groupLeftFunc + removeFunc +
		"__dross_host_lock() {\n" + LockStatusScript() + "}\n" +
		keepFunc + pushForgetFunc + sweepFuncs +
		// The probe is handed the run directory as the job's own script spells it.
		"if cd " + q(t.Workdir) + "; then __dross_sweep; else __dross_say 'could not enter the workdir, so nothing was swept'; fi\n", nil
}

// KeepScript builds the script that keeps an ended run's finished package reports
// and lets its tree go. The reports move into the run directory, where the log is
// already. The run directory stays until DropScript.
//
// It is for a run that ended without a result to collect. A sweep does the same
// for a dead run, but leaves one with an exit code alone, because its tree may
// still be wanted.
//
// It exits non-zero, with the reason on stdout and the tree in place, unless the
// run is over, nothing it started is left and every report was moved. The process
// is asked about before the exit code is read, as a sweep does. A run that cannot
// be judged by its process is over if it has an exit code. Keeping a run that has
// no tree succeeds, so a script that was cut off can be run again.
//
// The run is retired, so its push is stopped first, tree or no tree, and the
// private copy of the channel does not stay with the log. A job that was sending
// has recorded its exit code and only has to end; it is given a moment for that
// before it counts as still running. SaidPushStopped reads whether the push is stopped.
func KeepScript(t Target, id string) (string, error) {
	p, err := legPathsOf(t, id)
	if err != nil {
		return "", err
	}
	run, err := RunDir(id)
	if err != nil {
		return "", err
	}
	q := shellQuote
	refuse := func(why string) string { return "{ printf 'keep: %s\n' " + q(why) + "; exit 1; }\n" }
	return "if [ -L " + q(p.leg) + " ] || [ -L " + q(p.run) + " ]; then " + refuse("run "+id+" is a link, which dross never makes") + "fi\n" +
		pushOffFunc + "__dross_push_off " + q(p.run) + " || " + refuse("could not stop the notification of run "+id) +
		sayPushStopped + "\n" +
		"[ -d " + q(p.leg) + " ] || exit 0\n" +
		treeLock(p.root, refuse) +
		livenessFunc() + groupLeftFunc + removeFunc + keepFunc +
		// The probe is handed the run directory as the job's own script spells it.
		"cd " + q(t.Workdir) + " || " + refuse("could not enter the workdir") +
		"__dross_live " + q(run) + "\n__i=0\n" +
		"while [ \"$__live\" = alive ] && [ -s " + q(path.Join(p.run, "exit")) + " ] && [ \"$__i\" -lt " + strconv.Itoa(keepEndTries) + " ]; do\n" +
		"sleep 0.2; __i=$((__i + 1)); __dross_live " + q(run) + "\ndone\n" +
		"[ \"$__live\" != alive ] || " + refuse("run "+id+" is still running") +
		"[ \"$__live\" != unknown ] || [ -s " + q(path.Join(p.run, "exit")) + " ] || " + refuse("could not tell whether run "+id+" is over") +
		// A reboot ends everything, and the group with that number is then
		// somebody else's.
		"[ \"$__live\" = rebooted ] || [ -z \"$__pid\" ] || ! __dross_group_left || " + refuse("something run "+id+" started may still be running") +
		"__dross_keep " + q(p.leg) + " " + q(p.run) + " || " + refuse("could not keep the reports of run "+id+", so its tree stays") +
		"__dross_remove " + q(p.leg) + " || " + refuse("could not remove the tree of run "+id), nil
}

// keepEndTries is how many times, a fifth of a second apart, a keep looks for a
// job that has recorded its exit code to end.
const keepEndTries = 25

// keepFunc defines `__dross_keep <leg dir> <run dir>`, which moves an ended run's
// finished package reports into its run directory. The tool's exit code is
// written after its report, so a report with none beside it may be cut short and
// is left to go with the tree. The report is moved first: cut off between the
// two, the next try still finds the code, and moves it after the report.
const keepFunc = `__dross_keep() {
local code report to="$2/reports/gremlins"
for code in "$1"/tree/reports/gremlins/*.exit; do
[ -s "$code" ] || continue
report=${code%.exit}.json
mkdir -p "$to" || return 1
if [ -f "$report" ]; then mv -f -- "$report" "$to/" || return 1; fi
mv -f -- "$code" "$to/" || return 1
done
}
`

// sweepFuncs are the shell functions behind sweepText.
//
// `__dross_owner_over <run id>` succeeds when an attached leg's owner no longer
// holds the host lock. A leg takes that lock before it makes a tree, and no tree
// is made while this runs, so a free lock, or one that a different run holds, is
// proof. The holder has to be named by a record whose process is there. An empty
// record is a run that has not written it yet, and a stale one hides who has the
// lock: either could be the owner. Where /proc/1 is hidden no record can be
// judged stale (see holderFunc), so none is taken for live either. The lock is
// probed once, and only if there is an attached tree to judge. The probe runs in
// a subshell, which lets go of the lock as it ends. A probe that got no answer
// keeps every such tree, and is reported: they pile up for as long as it fails.
//
// `__dross_sweep_one <id> <yes|no, written off>` decides about one run:
//
//   - An attached leg is judged by the host lock alone.
//   - A detached run that is alive is left alone, written off or not.
//   - A job that died alone can leave its tool running. Its tree goes once that
//     has ended too; until then rm would race with what it writes. A reboot ends
//     everything, and the group with that number is then somebody else's.
//   - Its exit code is read AFTER the probe. A run that finished in between is
//     then seen to have finished, not to have died: it has a result to collect.
//   - Written off, it goes when it has an exit code, its process is gone, or it
//     never recorded one. A recorded process that cannot be judged may be the
//     run still starting, so that one waits for a later sweep. So does a job
//     that wrote self and is still there although no pid was recorded: its
//     dispatch was cut off between starting it and writing that down.
//   - Otherwise only a dead run's tree goes, by the rule ParseStatus has for
//     dead. Its run directory stays: it says how the run ended, and keeps the
//     reports. The private copy of the channel does not: the job that would have
//     used it is gone. The push itself is left open for the laptop to send, so
//     neither `off` nor a claim is written.
//   - A link is nothing dross made.
//
// Trees come before run directories, as in DropScript. An attached leg's run
// directory with no tree is what a drop that was cut off leaves. Any other run
// directory with no tree is an earlier dross's, or a dead run's that has been
// swept, and goes only when written off.
//
// What was read with its complaint dropped reads as empty here, and empty never
// removes a run that was not written off: no owner is not an attached leg, no
// state is not a dead run.
const sweepFuncs = `__dross_say() { printf '` + sweepPrefix + `%s\n' "$1"; }
__dross_owner_over() {
local run pid
[ -n "$1" ] && [ "$1" != "$__self" ] || return 1
if [ -z "$__host" ]; then 
__host=$(__dross_host_lock)
case "$(printf '%s\n' "$__host" | sed -n 's/^lock=//p')" in
free|busy) ;;
*) __host=unanswered; __dross_say 'could not tell who holds the host lock, so the trees of attached legs stay' ;;
esac
fi
case "$(printf '%s\n' "$__host" | sed -n 's/^lock=//p')" in
free) return 0 ;;
busy) ;;
*) return 1 ;;
esac
if printf '%s\n' "$__host" | grep -qx ` + staleLine + `; then return 1; fi
run=$(printf '%s\n' "$__host" | sed -n 's/^holder\.run=//p')
pid=$(printf '%s\n' "$__host" | sed -n 's/^holder\.pid=//p')
case "$run" in ''|*[!A-Za-z0-9._-]*) return 1 ;; esac
case "$pid" in ''|0*|*[!0-9]*) return 1 ;; esac
[ -d "$__proc/1" ] && [ "$run" != "$1" ]
}
__dross_discard() {
if __dross_remove "$__root/$1" && __dross_remove "$__runs/$1"; then return 0; fi
__dross_say "could not remove everything run $1 left"
return 1
}
__dross_sweep_one() {
local leg="$__root/$1" run="$__runs/$1" rel="` + RunsDirName + `/$1" kind= owner= self
if [ -L "$leg" ] || [ -L "$run" ]; then return 1; fi
{ read -r kind owner < "$run/` + ownerFile + `"; } 2>/dev/null
if [ "$kind" = ` + string(AttachedLeg) + ` ]; then
__dross_owner_over "$owner" && __dross_discard "$1"
return
fi
if [ "$2" = no ] && [ ! -d "$leg" ]; then return 1; fi
__dross_live "$rel"
if [ "$__live" = alive ]; then return 1; fi
if [ "$__live" = dead ] && __dross_group_left; then return 1; fi
if [ "$2" = yes ]; then
if [ "$__live" = unknown ] && [ ! -s "$run/exit" ]; then
if [ -n "$__pid" ]; then return 1; fi
self=$(cat "$run/` + selfFile + `" 2>/dev/null)
case "$self" in
''|0*|*[!0-9]*) ;;
*) if [ -d "$__proc/$self" ] || [ ! -d "$__proc/1" ]; then return 1; fi ;;
esac
fi
__dross_discard "$1"
return
fi
case "$__live" in dead|rebooted) ;; *) return 1 ;; esac
if [ -s "$run/exit" ]; then return 1; fi
case "$(cat "$run/state" 2>/dev/null)" in scheduled|running) ;; *) return 1 ;; esac
if ! __dross_push_forget "$run"; then
__dross_say "could not remove what run $1, which died, had for its notification, so its tree stays"
return 1
fi
if ! __dross_keep "$leg" "$run"; then
__dross_say "could not keep the reports of run $1, which died, so its tree stays"
return 1
fi
__dross_remove "$leg" || { __dross_say "could not remove the tree of run $1, which died"; return 1; }
}
__dross_sweep() {
local LC_ALL=C d id __host=
for d in "$__root"/* "$__runs"/*; do
id=${d##*/}
case "$id" in "$__skip"|*[!A-Za-z0-9._-]*) continue ;; r-[0-9]*) ;; *) continue ;; esac
case "$__off" in *" $id "*) continue ;; esac
# A run with a tree was judged by it.
if [ "$d" = "$__runs/$id" ] && [ -d "$__root/$id" ]; then continue; fi
if [ -d "$d" ]; then __dross_sweep_one "$id" no; fi
done
for id in $__off; do
if __dross_sweep_one "$id" yes; then __dross_say "` + sweepDone + `$id"; fi
done
}
`
