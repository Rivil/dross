package remote

import (
	"path"
	"strconv"
	"strings"
)

// procRoot is the host's /proc as every liveness probe spells it. A var
// rather than a const, as HostLockPath is, so a test can point the real script
// at a tree it built — including on a machine that has no /proc at all.
var procRoot = "/proc"

// Files a detached run keeps in its run directory beside state, exit, pid,
// started and log. A run dispatched by an earlier dross has none of them.
const (
	// bootFile is the host's boot id at dispatch.
	bootFile = "boot"
	// selfFile is written by the job itself, as its first act. Its existence
	// says the recorded pid has finished becoming the job.
	selfFile = "self"
	// packagesFile holds one line per package the run has been through:
	//
	//	<exit code> <yes|no, whether it wrote its report> <package>
	//
	// It is created empty at dispatch, so its absence means an earlier dross.
	packagesFile = "packages"
)

// Liveness is whether the process a detached run recorded is still that run.
//
// The zero value is unknown, so a status that never carried a verdict — an
// earlier script, a literal in a test — can not read as a run that died.
type Liveness int

const (
	// LivenessUnknown means there is not enough on the host to tell.
	LivenessUnknown Liveness = iota
	// LivenessAlive means the recorded pid is running this run.
	LivenessAlive
	// LivenessDead means the recorded process is gone, or its pid now belongs
	// to something else.
	LivenessDead
	// LivenessRebooted means the host has restarted since the dispatch, which
	// no process survives.
	LivenessRebooted
)

func (l Liveness) String() string {
	switch l {
	case LivenessAlive:
		return "alive"
	case LivenessDead:
		return "dead"
	case LivenessRebooted:
		return "rebooted"
	}
	return "unknown"
}

// parseLiveness reads the script's word. Anything it does not recognise is
// unknown: a verdict nobody wrote must not become a failed run.
func parseLiveness(v string) Liveness {
	for _, l := range []Liveness{LivenessAlive, LivenessDead, LivenessRebooted} {
		if v == l.String() {
			return l
		}
	}
	return LivenessUnknown
}

// PackageResult is one line of a run's packages file.
type PackageResult struct {
	// Code is the mutation tool's own exit code for this package.
	Code int
	// Reported is whether the package left a report behind.
	Reported bool
	// Name is the package as the dispatch spelled it.
	Name string
}

// parsePackageResult reads one packages line. The name comes last and takes
// the rest of the line, so a path with a space in it stays whole.
func parsePackageResult(v string) (PackageResult, error) {
	f := strings.SplitN(v, " ", 3)
	if len(f) != 3 || f[2] == "" || (f[1] != "yes" && f[1] != "no") {
		return PackageResult{}, unreadableField("package result", v)
	}
	code, err := strconv.Atoi(f[0])
	if err != nil {
		return PackageResult{}, unreadableField("package result", v)
	}
	name, err := protocolToken("package name", f[2])
	if err != nil {
		return PackageResult{}, err
	}
	return PackageResult{Code: code, Reported: f[1] == "yes", Name: name}, nil
}

// livenessFunc renders the definition of the shell function every script asks
// about a detached run's process: `__dross_live <run dir>`. It leaves
// alive, dead, rebooted or unknown in __live, and in __pid the recorded pid,
// empty when the file holds nothing that can be one.
//
// It is a function taking the directory rather than text with the directory
// rendered in, so a script that walks many run directories asks the same
// question as one that reads a single run.
//
// What each step rests on:
//
//   - The pid is checked to be a plain positive number before anything uses
//     it: it becomes a /proc path here, and the operand of a signal in a
//     caller.
//   - The boot id is compared before the pid is looked at. After a reboot the
//     pid is either free or somebody else's, and neither says anything.
//   - self is read BEFORE the command line. The pid is recorded the instant
//     the shell forks, when its command line is still that shell's; the job
//     writes self once it is the job. Read in this order, a foreign command
//     line beside a self file is a reused pid. Read the other way round, a job
//     that started between the two reads would look like one.
//   - A process is this run when its command line contains the run directory,
//     which the job's own script spells out. The trailing slash keeps r-1 from
//     matching r-10. Quotes and backslashes are dropped from both sides,
//     because the script spells the directory shell-quoted.
//   - Existence is the /proc directory, never `kill -0`, which reports another
//     user's live process the way it reports a missing one. Where /proc/1 is
//     hidden, other users' processes are hidden too, and an absent pid only
//     proves something about a run that is ours.
func livenessFunc() string {
	return "__proc=" + shellQuote(procRoot) + "\n" + `__dross_live() {
local self was now cmd want
__live=unknown
__pid=$(cat "$1/pid" 2>/dev/null)
case "$__pid" in ''|0*|*[!0-9]*|???????????*) __pid= ;; esac
self=no; if [ -e "$1/` + selfFile + `" ]; then self=yes; fi
was=$(cat "$1/` + bootFile + `" 2>/dev/null)
now=$(cat "$__proc/sys/kernel/random/boot_id" 2>/dev/null)
if [ -n "$was" ] && [ -n "$now" ] && [ "$was" != "$now" ]; then __live=rebooted; return; fi
if [ -z "$__pid" ] || [ ! -d "$__proc/self" ]; then return; fi
if [ ! -d "$__proc/$__pid" ]; then
if [ -d "$__proc/1" ] || [ -n "$(find "$1" -prune -user "$(id -u)" 2>/dev/null)" ]; then __live=dead; fi
return
fi
case "$(awk '/^State:/ { print $2; exit }' "$__proc/$__pid/status" 2>/dev/null)" in Z|X) __live=dead; return ;; esac
if ! cmd=$( { tr '\0' '\n' < "$__proc/$__pid/cmdline"; } 2>/dev/null ); then
if [ ! -d "$__proc/$__pid" ]; then __live=dead; fi
return
fi
cmd=$(printf '%s' "$cmd" | tr -d "\\\\'")
want=$(printf '%s' "$1/" | tr -d "\\\\'")
case "$cmd" in
*"$want"*) __live=alive ;;
*) if [ "$self" = yes ]; then __live=dead; fi ;;
esac
}
`
}

// `__dross_group_left` succeeds while anything in the process group the probed
// run led can still run, or when no process could be looked at: it is
// __dross_running of cancelFuncs, for a job the probe has found dead. A pid in
// use again needs no look, because the kernel does not hand one out while a
// group still has its number. The job's own zombie is not such a use.
const groupLeftFunc = `__dross_group_left() {
if [ -d "$__proc/$__pid" ]; then
case "$(awk '/^State:/ { print $2; exit }' "$__proc/$__pid/status" 2>/dev/null)" in Z|X) ;; *) return 1 ;; esac
fi
[ "$(cat "$__proc"/[0-9]*/stat 2>/dev/null | awk -v g="$__pid" '
{ sub(/^.*\) /, "") }
$3 == g && $1 != "Z" && $1 != "X" { found = 1; exit }
END { if (NR && !found) print "ended" }')" != ended ]
}
`

// recordBoot renders the dispatch-side write of the boot id. A host that has
// none to offer records nothing, and is then never judged to have rebooted.
func recordBoot(runDir string) string {
	return writeWhole("cat "+shellQuote(path.Join(procRoot, "sys/kernel/random/boot_id"))+" 2>/dev/null",
		path.Join(runDir, bootFile))
}

// writeWhole renders cmd with its output landing in file all at once: written
// beside it, then renamed over it. A plain redirect empties the file before
// the first byte arrives, and a status read in that moment would see a run
// with no state, or an exit code that is there and blank.
func writeWhole(cmd, file string) string {
	tmp := shellQuote(file + ".tmp")
	return cmd + " > " + tmp + " && mv -f " + tmp + " " + shellQuote(file)
}
