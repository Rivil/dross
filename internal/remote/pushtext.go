package remote

import (
	"strconv"

	"github.com/Rivil/dross/internal/notify"
)

// PushText defines the shell function `__dross_push_text <run directory>`, which
// leaves the text of the run's notification in __title and __body. It is for a
// run that has just ended, so its last moment is the host's now.
//
// The text has to be the one the laptop would build for the same run, byte for
// byte: judgeRun's verdict in internal/cmd, worded by notify.End. What is fixed
// at dispatch comes from notify itself. The reason and the elapsed time are only
// known here, and the host has no dross, so those two are written again in shell.
// TestPushTextMatchesTheLaptop, in internal/cmd beside judgeRun, holds the two
// together.
//
//   - LC_ALL=C makes the shell count bytes, as Go does.
//   - A run with no exit code could not write one. The laptop will find its
//     process gone, so it is told in those words.
//   - A read that fails is a file that is not there, which each case handles.
func PushText(r notify.Run) string {
	q := shellQuote
	file := func(name string) string { return `"$1/` + name + `"` }
	return `__dross_push_text() {
local LC_ALL=C
local code name reported c failed= any=no n=0 reason= started m
code=$(cat ` + file("exit") + `)
if [ -e ` + file(packagesFile) + ` ]; then
while IFS=' ' read -r c reported name || [ -n "$c" ]; do
n=$((n + 1))
if [ "$reported" = yes ]; then any=yes
elif [ "$c" != 0 ]; then failed="${failed:+$failed, }$name (exit $c)"; fi
done < ` + file(packagesFile) + `
else any=unlisted; fi
if [ -z "$code" ]; then reason='process gone, and it recorded no exit code'
elif [ -n "$failed" ]; then reason="no report from $failed"
elif [ "$code" = 0 ] || [ "$any" = unlisted ]; then :
elif [ "$any" = no ]; then reason="exited $code and no package wrote a report"
else reason="exited $code before all its packages had run ($n had)"; fi
if [ "${#reason}" -gt ` + strconv.Itoa(notify.MaxReason) + ` ]; then
reason="${reason:0:` + strconv.Itoa(notify.MaxReason) + `}"
reason="${reason% *}"` + q(notify.ReasonCut) + `
fi
started=$(cat ` + file("started") + `)
case "$started" in
''|*[!0-9]*) m=` + q(notify.NeverStarted) + ` ;;
*) m=$(( ($(date +%s) - started) / 60 ))
if [ "$m" -lt 0 ]; then m=0; fi
if [ "$m" -lt 60 ]; then m="${m}m"
elif [ $((m % 60)) -eq 0 ]; then m="$((m / 60))h"
else m=$(printf '%dh%02dm' $((m / 60)) $((m % 60))); fi ;;
esac
if [ -n "$reason" ]; then
__title=` + q(r.Title(notify.Failed)) + `
__body=` + q(r.Head(notify.Failed)+"\n"+notify.ReasonLabel) + `"$reason"` + q("\n"+notify.ElapsedLabel) + `"$m"` + q("\n"+r.Next(notify.Failed)) + `
else
__title=` + q(r.Title(notify.Finished)) + `
__body=` + q(r.Head(notify.Finished)+"\n"+notify.ElapsedLabel) + `"$m"` + q("\n"+r.Next(notify.Finished)) + `
fi
} 2>/dev/null
`
}
