package remote

// Which runs are using a workdir and its toolchain, and how a toolchain change
// keeps clear of them.
//
//	<granted workdir>/.dross-runs/.use/<run id>   the run's registration
//
// A run is registered while a process of it holds a shared lock on that file, on
// fd 7. The processes it starts inherit the fd, so a run whose shell was killed
// stays registered for as long as anything it started is there. Nothing has to
// clean up: a file that nobody has locked says nothing. Its lines are the pids
// that registered, which tells a run from what a run left behind.
//
// The granted workdir itself is the gate, as a directory that is locked and not a
// file in it. A run holds it shared for as long as it takes to register, and a
// change holds it exclusively until it is done. It leaves nothing in a workdir,
// and it is still there when a change has removed everything below it.
//
// Neither is the host lock (see LockPrelude), which is one for the whole host,
// and which a suite can run without.

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	// useDir is in the runs directory. No run id starts with a dot, so nothing
	// that walks the runs takes it for one.
	useDir = ".use"
	// startFailedCode ends a script whose command never started. It is ssh's own
	// code for that, which every caller reads as "nothing was measured". Any other
	// could be the command's.
	startFailedCode = "255"
	// exclusivePrefix starts every line ExclusiveScript itself prints.
	exclusivePrefix = "toolchain: "
)

// ToolchainWait bounds how long a run waits for a toolchain change, and a change
// for another one. A change may be downloading a runtime. A var, as HostLockPath
// is, so that a test need not wait that long.
var ToolchainWait = 10 * time.Minute

// ErrToolchainChanging is a run giving up on a toolchain change that did not end
// within ToolchainWait.
var ErrToolchainChanging = errors.New("the remote toolchain is being changed")

// ForToolchainChange is t for whoever is about to change the toolchain. What it
// runs and holds is not registered. The host lock such a caller takes would
// otherwise count as a run, and ExclusiveScript would refuse every change.
func ForToolchainChange(t Target) Target {
	t.changesToolchain = true
	return t
}

// registers reports whether what t runs is registered: it has a run to name, and
// there can be a toolchain.
func (t Target) registers() bool {
	return t.Lock.Holder.RunID != "" && !t.changesToolchain && toolchainDir(t) != ""
}

func (t Target) useRoot() string { return path.Join(t.grantedWorkdir(), RunsDirName, useDir) }

// useFile is the registration of the run t names.
func (t Target) useFile() (string, error) {
	id := t.Lock.Holder.RunID
	if _, err := RunDir(id); err != nil {
		return "", err
	}
	if strings.HasPrefix(id, ".") {
		return "", fmt.Errorf("remote: run id %q starts with a dot: %w", id, ErrUnsafeTarget)
	}
	return path.Join(t.useRoot(), id), nil
}

func toolchainWaitSeconds() string {
	return strconv.FormatInt(max(1, int64(ToolchainWait/time.Second)), 10)
}

// registerText registers the run t names, and leaves in __use how that went:
//
//	ok        registered, on fd 7 of this shell
//	none      nothing to register with: no flock that works, or no workdir yet
//	changing  a toolchain change did not end within ToolchainWait
//	error     anything else
//
// waiting is the command that says that there is a change to wait for.
//
// A flock that is there and cannot lock the gate is the same as none: no change
// gets past it either.
//
// The gate is held while the registration is made, so a change either sees it or
// has finished. A directory that was replaced during the wait is not the gate any
// more, which stillOpenFunc notices, and it starts over with the new one. It never
// makes the workdir.
func registerText(t Target, waiting string) (string, error) {
	file, err := t.useFile()
	if err != nil {
		return "", err
	}
	return `__dross_use() {
local work=` + shellQuote(t.grantedWorkdir()) + ` dir=` + shellQuote(t.useRoot()) + ` file=` + shellQuote(file) + ` tries=0 r
__use=none
command -v ` + LockTool + ` >/dev/null 2>&1 || return 0
while [ -d "$work" ]; do
__use=error
exec 6< "$work" || return 0
flock -s -n -E 75 6; r=$?
if [ "$r" -eq 75 ]; then
` + waiting + `
flock -s -w ` + toolchainWaitSeconds() + ` -E 75 6; r=$?
elif [ "$r" -ne 0 ]; then __use=none; return 0
fi
case "$r" in 0) ;; 75) __use=changing; return 0 ;; *) return 0 ;; esac
if __dross_still_open "$work" 6; then
mkdir -p "$dir" && printf '%s\n' "$$" >> "$file" && exec 7< "$file" || return 0
if flock -s -n 7 && __dross_still_open "$file" 7; then __use=ok; return 0; fi
fi
tries=$((tries + 1))
if [ "$tries" -gt 3 ]; then return 0; fi
__use=none
done
}
` + stillOpenFunc() + `__dross_use
exec 6<&-
`, nil
}

// registerOrStop is what a script that runs a command starts with: the command is
// registered or it does not start. It is empty for a target that does not
// register.
//
// It belongs before the toolchain goes on PATH, which depends on what a change
// has left there.
func registerOrStop(t Target) (string, error) {
	if !t.registers() {
		return "", nil
	}
	text, err := registerText(t, "echo 'dross: waiting for a toolchain change on this host to end' >&2")
	if err != nil {
		return "", err
	}
	stop := func(why string) string {
		return "printf 'dross: %s, so the command did not run\\n' " + shellQuote(why) + " >&2; exit " + startFailedCode + " ;;\n"
	}
	return text + "case \"$__use\" in\n" +
		"changing) " + stop("the toolchain on this host was still being changed after "+ToolchainWait.String()) +
		"error) " + stop("run "+t.Lock.Holder.RunID+" could not be registered in "+t.useRoot()) +
		"esac\n", nil
}

// registerJob adds the job a script has just started, by its $!, to the pids of
// the run. The shell that registered is gone long before the job is.
func registerJob(t Target) (string, error) {
	if !t.registers() {
		return "", nil
	}
	file, err := t.useFile()
	if err != nil {
		return "", err
	}
	return "if [ \"$__use\" = ok ]; then printf '%s\\n' \"$!\" >> " + shellQuote(file) + "; fi\n", nil
}

// The states a session reports once it has its answer about the host lock. They
// use the lock protocol's own key, and settled is the last line of every session
// that goes on.
const (
	stateSettled      = "settled"
	stateChanging     = "changing"
	stateExpired      = "expired"
	stateUnregistered = "unregistered"
)

// settleText is the part of a session's script that registers it and says so.
// With nothing to register with, the session is settled as well: the scripts that
// run under it register themselves.
func settleText(t Target) (string, error) {
	say := func(state string) string { return "printf 'lock=" + state + "\\n'" }
	if !t.registers() {
		return say(stateSettled) + "\n", nil
	}
	text, err := registerText(t, say(stateChanging))
	if err != nil {
		return "", err
	}
	return text + "case \"$__use\" in ok|none) " + say(stateSettled) + " ;; changing) " + say(stateExpired) +
		" ;; *) " + say(stateUnregistered) + " ;; esac\n", nil
}

// RegisterScript is HoldScript without the host lock: its session only keeps the
// run registered.
func RegisterScript(t Target) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	if t.Lock.Holder.RunID == "" || t.changesToolchain {
		return "", fmt.Errorf("remote: there is no run to register on %q: %w", t.Host, ErrUnsafeTarget)
	}
	settle, err := settleText(t)
	if err != nil {
		return "", err
	}
	return "if ! command -v " + LockTool + " >/dev/null 2>&1; then printf 'lock=noflock\\n'; else\n" + settle + "fi\n" + leaseLoop(), nil
}

// Register opens a session that keeps the run t names registered until Release,
// with the outcome Registered. It is for a run that goes on without the host lock
// and has times when no command of it is running. The lock, if anyone has it, is
// not looked at.
func Register(t Target, ev HoldEvents) (*Hold, error) {
	script, err := RegisterScript(t)
	if err != nil {
		return nil, err
	}
	return openSession(t, ev, script)
}

// ExclusiveScript builds the script that runs body, shell text of the caller's,
// while no run is using the granted workdir or its toolchain. Runs that start
// meanwhile wait until body has ended, and so does another change.
//
// It exits with body's own status. When it does not run body it exits 1, having
// said why on stdout in lines that start with exclusivePrefix. Every registered
// run is named there. A run that is over, but left a process behind that still
// has the registration, is reported as that, with the process: nobody can wait
// for such a run or cancel it, only end what it left. Which process that is can
// only be told where the host has a /proc.
//
// Without flock nobody can tell whether a run is there, so it refuses.
//
// It makes the workdir when there is none, because a first run could otherwise
// make it and start while body is running.
//
// body runs in a subshell, which bash reads to its end before it starts any of
// it: a script cut off on the way runs nothing. It gets no stdin, which is this
// script. The gate stays open in what body starts, so if this shell is killed no
// run starts until body has ended too.
func ExclusiveScript(t Target, body string) (string, error) {
	if _, err := ToolchainDir(t); err != nil {
		return "", err
	}
	if strings.TrimSpace(body) == "" {
		return "", fmt.Errorf("remote: empty toolchain change for host %q", t.Host)
	}
	work := shellQuote(t.grantedWorkdir())
	refuse := func(why string) string {
		return "{ printf '" + exclusivePrefix + "%s\\n' " + shellQuote(why) + "; exit 1; }\n"
	}
	noLock := refuse("could not lock " + t.grantedWorkdir())
	return "command -v " + LockTool + " >/dev/null 2>&1 || " +
		refuse(LockTool+" is not installed on this host, so there is no telling whether a run is using the toolchain; run dross doctor") +
		stillOpenFunc() +
		"__i=0\nwhile :; do\n" +
		"mkdir -p " + work + " || " + refuse("could not create "+t.grantedWorkdir()) +
		"exec 6< " + work + " || " + noLock +
		"flock -x -w " + toolchainWaitSeconds() + " -E 75 6; __r=$?\n" +
		"[ \"$__r\" -ne 75 ] || " + refuse("another toolchain change on this host was not done after "+ToolchainWait.String()) +
		"[ \"$__r\" -eq 0 ] || " + noLock +
		"if __dross_still_open " + work + " 6; then break; fi\n" +
		"__i=$((__i + 1)); [ \"$__i\" -le 3 ] || " + noLock +
		"done\n" +
		inUseFunc(t.useRoot()) +
		"if __dross_in_use; then exit 1; fi\n" +
		"(\n" + body + "\n) < /dev/null\n", nil
}

// inUseFunc defines `__dross_in_use`, which prints a line for every registered
// run and succeeds if there is one. It belongs under the gate, held exclusively:
// no file is then between being opened and being locked, so those nobody has
// locked can go.
//
// The processes of a run are those that have its file open. If one of the pids
// that registered is among them, the run itself is there. The file is read after
// the processes were: a job's pid is added before the shell that started it ends.
//
// A file that cannot be asked about counts as a run.
func inUseFunc(dir string) string {
	return `__dross_in_use() {
local file id f pid pids own found=1 proc=` + shellQuote(procRoot) + `
for file in ` + shellQuote(dir) + `/*; do
[ -e "$file" ] || continue
id=${file##*/}
flock -x -n -E 75 5 5< "$file"
case $? in
0) rm -f -- "$file"; continue ;;
75) ;;
*) printf '` + exclusivePrefix + `could not tell whether run %s is using this host\n' "$id"; found=0; continue ;;
esac
found=0
pids=
for f in "$proc"/[0-9]*/fd/*; do
[ "$f" -ef "$file" ] || continue
pid=${f#"$proc"/}; pid=${pid%%/*}
case " $pids " in *" $pid "*) ;; *) pids="${pids:+$pids }$pid" ;; esac
done
own=
for pid in $pids; do
if grep -qx "$pid" "$file"; then own=yes; fi
done
if [ -n "$pids" ] && [ -z "$own" ]; then
printf '` + exclusivePrefix + `run %s is over, but left a process on this host that may still use the toolchain (pid %s); end it first\n' "$id" "$pids"
else
printf '` + exclusivePrefix + `run %s is in progress on this host\n' "$id"
fi
done
return $found
}
`
}
