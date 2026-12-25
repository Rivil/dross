package remote

import (
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/Rivil/dross/internal/notify"
)

// A push is sent by the host itself, so that it goes out with the laptop asleep.
// The host has no dross, only bash and curl. Everything a push leaves is in the
// run directory:
//
//	push-claim/   whoever made this directory sends the push; nobody else does
//	push-conf     server, topic and token, as a curl config file, mode 0600
//	push-result   one line, written once the sender is done
//	off           the run was retired; no attempt starts once this is here
//
// push-result is one of
//
//	delivered            the server answered 2xx
//	stopped              the run was retired before the push was delivered
//	failed http <code>   the server answered something else
//	failed curl <exit>   there was no answer
//	failed no-curl       curl is not installed on the host
//	failed no-config     push-conf was not there
//	failed no-claim      push-claim could not be made; the laptop may still make it
//
// push-claim with no push-result is a sender still at work, or one that was cut
// off or could not write: its push may or may not have arrived.
const (
	pushClaimDir   = "push-claim"
	pushConfFile   = "push-conf"
	pushResultFile = "push-result"
	pushOffFile    = "off"
	// pushLaptopFile is in the claim directory when the laptop made it.
	pushLaptopFile = "laptop"
)

const (
	// pushAttemptLimit bounds one attempt, in seconds.
	pushAttemptLimit = 20
	// pushRetryWait is the pause between two attempts, in seconds.
	pushRetryWait = 15
	// pushBudget bounds a sender from its claim to its last attempt's end.
	pushBudget = 240
)

// PushSpec is where a run's push goes: one topic on an ntfy server.
type PushSpec struct {
	Server string
	Topic  string
	Token  notify.Token
}

// validate applies the channel config's own rules, which are what makes the
// values safe inside a quoted curl config line.
func (s PushSpec) validate() error {
	if s == (PushSpec{}) {
		return errors.New("remote: a push needs a server and a topic")
	}
	return notify.Config{Ntfy: notify.Ntfy(s)}.Validate()
}

// writePushConf returns the command that puts s in the run directory. It fails
// when the file could not be written whole, and then leaves none.
//
// The values are arguments of a shell builtin, so they are in no process's argv
// as long as the script itself arrives on stdin. The umask makes the file 0600
// from its creation; an old one is removed first because it would keep its mode.
func writePushConf(runDir string, s PushSpec) (string, error) {
	if err := s.validate(); err != nil {
		return "", err
	}
	lines := shellQuote(`url = "` + strings.TrimRight(s.Server, "/") + "/" + s.Topic + `"`)
	if s.Token != "" {
		lines += " " + shellQuote(`header = "Authorization: Bearer `+string(s.Token)+`"`)
	}
	conf := shellQuote(path.Join(runDir, pushConfFile))
	return "{ rm -f " + conf + " && ( umask 077; printf '%s\\n' " + lines + " > " + conf + " ) || " +
		"{ rm -f " + conf + "; false; }; } 2>/dev/null", nil
}

// pushFunc defines `__dross_push <run directory> <title> <body> [once]`, which sends
// the run's push unless somebody else has claimed it. It always succeeds and
// prints nothing: how it went is in push-result.
//
//   - mkdir is the claim, because it both asks and takes. The claim is never
//     given back: a sender that dies leaves a push that may have gone out. A
//     mkdir that failed with no claim there is a full or read-only disk, not
//     somebody else's claim, and is recorded as a failure.
//   - `off` is looked for only after the claim is made. Whoever retires a run
//     writes `off` first and looks for a claim second, so one of the two always
//     sees the other.
//   - Another attempt follows only an error that proves the server got nothing:
//     no address for it (5, 6), no connection (7), or a timeout (28) with the
//     connection never made, which curl reports as a connect time of zero. After
//     any other error the push may have arrived.
//   - The next attempt has to end inside pushBudget. A clock that went backwards
//     ends the retries too, since the time spent is no longer known.
//   - `once` ends it after the first attempt, for a caller somebody is waiting on.
//   - push-conf goes before the result is written, and one that cannot be removed
//     is emptied. If that fails too, nothing here can do more: the result is
//     still written, and the copy goes with the run directory.
//   - A result that cannot be written is not reported. There is nowhere to report
//     it, and the claim without a result already says that the outcome is unknown.
//   - curl's -q has to be its first argument to keep the host's .curlrc out. Its
//     complaints are dropped because they name the server.
//   - A run directory that is gone is not made again: nothing here uses mkdir -p.
var pushFunc = `__dross_push() {
local d="$1" conf="$1/` + pushConfFile + `" start spent out rc result i
if ! mkdir "$d/` + pushClaimDir + `"; then
[ -d "$d" ] && [ ! -d "$d/` + pushClaimDir + `" ] || return 0
__dross_push_end "$d" 'failed no-claim'
return 0
fi
start=$(date +%s)
while :; do
[ -d "$d" ] || return 0
if [ -e "$d/` + pushOffFile + `" ]; then result=stopped; break; fi
if ! command -v curl >/dev/null; then result='failed no-curl'; break; fi
if [ ! -s "$conf" ]; then result='failed no-config'; break; fi
out=$(printf '%s' "$3" | curl -q -sS -g --proto '=http,https' --max-time ` + strconv.Itoa(pushAttemptLimit) + ` -K "$conf" ` +
	`-H "Title: $2" --data-binary @- -o /dev/null -w '%{http_code} %{time_connect}')
rc=$?
case "$out" in
2[0-9][0-9]*) result=delivered; break ;;
[1-9][0-9][0-9]*) result="failed http ${out%% *}"; break ;;
esac
result="failed curl $rc"
case "$rc:$out" in
5:*|6:*|7:*) ;;
28:"000 "*[1-9]*) break ;;
28:"000 0"*) ;;
*) break ;;
esac
[ "$4" != once ] || break
spent=$(( $(date +%s) - start ))
[ "$spent" -ge 0 ] && [ "$spent" -le ` + strconv.Itoa(pushBudget-pushAttemptLimit-pushRetryWait) + ` ] || break
i=0
while [ "$i" -lt ` + strconv.Itoa(pushRetryWait) + ` ]; do
[ -d "$d" ] && [ ! -e "$d/` + pushOffFile + `" ] || continue 2
sleep 1
i=$((i + 1))
done
done
__dross_push_end "$d" "$result"
return 0
} 2>/dev/null
__dross_push_end() {
__dross_push_forget "$1"
printf '%s\n' "$2" > "$1/` + pushResultFile + `.tmp" && mv -f "$1/` + pushResultFile + `.tmp" "$1/` + pushResultFile + `"
}
` + pushForgetFunc

// pushAttemptEnd bounds, in seconds, an attempt together with its record: curl's
// own limit, and a moment to write the result down.
const pushAttemptEnd = pushAttemptLimit + 2

// pushOffFunc defines `__dross_push_off <run directory>`, the first step of every
// script that retires a run. Once it returns, no push of that run is under way
// and none will start.
//
//   - It writes `off`, and then looks for a claim: see pushFunc for why in that
//     order. With no claim there is nothing to wait for.
//   - It waits for the attempt that may be under way to end, which push-result
//     says. A sender between two attempts sees `off` within a second. One that died
//     never writes a result, so the wait is bounded by one attempt.
//   - A claim the laptop holds is no sender on this host.
//   - Then the private copy goes, or is emptied, because the run directory may stay.
//   - It fails when `off` could not be written or the copy is still there. The caller
//     then says nothing of the push (sayPushStopped).
//   - A link is nothing dross made, and is not written through.
var pushOffFunc = `__dross_push_off() {
local i=0 wrote=0
[ -d "$1" ] && [ ! -L "$1" ] || return 0
: > "$1/` + pushOffFile + `" || wrote=1
while [ -d "$1/` + pushClaimDir + `" ] && [ ! -e "$1/` + pushClaimDir + `/` + pushLaptopFile + `" ] && [ ! -e "$1/` + pushResultFile + `" ] && [ "$i" -lt ` + strconv.Itoa(pushAttemptEnd*5) + ` ]; do
sleep 0.2
i=$((i + 1))
done
__dross_push_forget "$1" || wrote=1
return "$wrote"
} 2>/dev/null
` + pushForgetFunc

// pushStopped is the line a script that retires a run prints on stdout once
// __dross_push_off has worked. It is the only proof that the run sends nothing any
// more: an exit code does not say how far the script got.
const pushStopped = "notification stopped"

// sayPushStopped prints it. In a subshell, because a write to a connection that is
// gone ends the shell that makes it, and the rest of the script still has to run.
const sayPushStopped = "( printf '" + pushStopped + "\\n' )"

// SaidPushStopped reports whether out, from a DropScript, KeepScript or CancelScript,
// says that the run's push is stopped. It holds however the script ended. Other lines
// are ignored: a login shell may greet first.
func SaidPushStopped(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == pushStopped {
			return true
		}
	}
	return false
}

// pushForgetFunc defines `__dross_push_forget <run directory>`, which removes the
// host's private copy of the channel, or empties one it cannot remove. It fails
// when it could do neither.
const pushForgetFunc = `__dross_push_forget() {
[ -e "$1/` + pushConfFile + `" ] || return 0
rm -f "$1/` + pushConfFile + `" || : > "$1/` + pushConfFile + `"
} 2>/dev/null
`

// pushSamplePrefix is how the sample script reports its result on stdout.
const pushSamplePrefix = "sample: "

// PushSampleScript builds the script that sends one push from the host the way a
// run does, to find out whether the host can. It uses the sender of a run, for a
// single attempt, on a temp directory in place of a run directory.
//
//   - The temp directory goes however the script ends. A signal is trapped so that
//     bash lets an attempt under way end first. A lost connection that sends none
//     is met when the result is printed, or not at all; the end is the same.
//   - The environment is a run's, because a proxy may be set in it. The workdir is
//     not entered: before the first push of the sources there is none.
//   - The script works from inside the temp directory, whose name only the host
//     knows.
func PushSampleScript(t Target, s PushSpec, title, body string) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	const dir = "."
	conf, err := writePushConf(dir, s)
	if err != nil {
		return "", err
	}
	t.Workdir = "/"
	var b strings.Builder
	writePreamble(&b, t)
	return b.String() + " || exit 1\n" +
		"__tmp=\n" +
		"trap 'cd / && [ -n \"$__tmp\" ] && rm -rf \"$__tmp\"' EXIT\n" +
		"trap 'exit 1' HUP INT TERM PIPE\n" +
		"__tmp=$(mktemp -d \"${TMPDIR:-/tmp}/dross-notify.XXXXXX\") || exit 1\n" +
		"cd \"$__tmp\" || exit 1\n" +
		conf + "\n" + pushFunc +
		"__dross_push " + dir + " " + shellQuote(title) + " " + shellQuote(body) + " once\n" +
		"printf '" + pushSamplePrefix + "%s\\n' \"$(cat " + pushResultFile + " 2>/dev/null)\"\n", nil
}

// ParsePushSample reads the result out of PushSampleScript's output, past whatever
// a login shell printed first.
func ParsePushSample(out string) (PushStatus, error) {
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), pushSamplePrefix); ok {
			result, code := parsePushResult(v)
			return PushStatus{Claimed: true, Result: result, Code: code}, nil
		}
	}
	return PushStatus{}, errors.New("remote: the host did not say how the push went")
}

// PushClaim is what became of the laptop's try to take over a run's push.
type PushClaim string

const (
	// PushWon means the laptop sends the push, and the host never will.
	PushWon PushClaim = "won"
	// PushTaken means the laptop must not send it: the host claimed it first, or
	// the run was retired.
	PushTaken PushClaim = "taken"
	// PushGone means the run directory is not on the host any more.
	PushGone PushClaim = "gone"
)

// pushClaimPrefix is how the claim script reports its outcome on stdout.
const pushClaimPrefix = "push: "

// PushClaimScript builds the script that claims a run's push for the laptop, for
// a run that ended without sending it, and removes the host's copy of the
// channel. runDir is the run record's own, relative to the workdir.
//
// A claim the laptop already holds is won again: the reply to the first one may
// never have arrived. The laptop's own record is what keeps it from sending
// twice. A claim that could not be made or marked, or a copy that could not be
// removed, fails the script, and asking again is safe.
func PushClaimScript(t Target, runDir string) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	if want, err := RunDir(path.Base(runDir)); err != nil || want != runDir {
		return "", fmt.Errorf("remote: %q is not a run directory of %s: %w", runDir, t.Workdir, ErrUnsafeTarget)
	}
	dir := path.Join(t.Workdir, runDir)
	claim := path.Join(dir, pushClaimDir)
	q := shellQuote
	say := func(c PushClaim) string { return "printf '" + pushClaimPrefix + "%s\\n' " + q(string(c)) }
	// Losing the connection must not end the script between the claim and the
	// mark that says whose it is.
	return "trap '' HUP PIPE\n" +
		"if [ ! -d " + q(dir) + " ]; then " + say(PushGone) + "; exit 0; fi\n" +
		"if [ -e " + q(path.Join(dir, pushOffFile)) + " ]; then " + say(PushTaken) + "; exit 0; fi\n" +
		"if mkdir " + q(claim) + " 2>/dev/null; then : > " + q(path.Join(claim, pushLaptopFile)) + " || { rmdir " + q(claim) + "; exit 1; }\n" +
		"elif [ ! -d " + q(claim) + " ]; then\n" +
		"[ -d " + q(dir) + " ] && exit 1\n" +
		say(PushGone) + "; exit 0\n" +
		"elif [ ! -e " + q(path.Join(claim, pushLaptopFile)) + " ]; then " + say(PushTaken) + "; exit 0; fi\n" +
		"rm -f " + q(path.Join(dir, pushConfFile)) + " || exit 1\n" +
		say(PushWon) + "\n", nil
}

// ParsePushClaim reads the outcome out of PushClaimScript's output. Other lines
// are ignored, as ParseStatus ignores them: a login shell may greet first.
func ParsePushClaim(out string) (PushClaim, error) {
	for _, line := range strings.Split(out, "\n") {
		word, ok := strings.CutPrefix(strings.TrimSpace(line), pushClaimPrefix)
		if !ok {
			continue
		}
		for _, c := range []PushClaim{PushWon, PushTaken, PushGone} {
			if word == string(c) {
				return c, nil
			}
		}
	}
	return "", errors.New("remote: the host did not say who sends the push")
}
