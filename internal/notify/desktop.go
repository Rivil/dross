package notify

import (
	"context"
	"errors"
	"fmt"
	"os/exec"

	"github.com/Rivil/dross/internal/argfence"
)

// displayLine is the one statement of the script that Desktop runs. The title
// and the body are the script's arguments and never part of its text, where a
// quote would end the string and what follows would be run.
const displayLine = "display notification (item 2 of argv) with title (item 1 of argv)"

// osascript is overridable from tests. Its output is dropped: what a caller
// needs is the exit code.
var osascript = func(ctx context.Context, args ...string) error {
	//dross:exec-exempt osascript shows dross's own notification; the script is a constant, and the title and body are its arguments behind an end-of-options token, never a line it runs
	return exec.CommandContext(ctx, "osascript", args...).Run()
}

// Desktop shows a notification on this Mac. Delivered means only that macOS
// accepted it: Focus, or notifications turned off for the app, can still hide it.
func Desktop(title, body string) Result {
	if goos != "darwin" {
		return failed("unsupported")
	}
	text, err := argfence.Fence("osascript", "notification text", title, body)
	if err != nil {
		return failed("the notification could not be passed to osascript")
	}
	ctx, cancel := context.WithTimeout(context.Background(), sendLimit)
	defer cancel()
	err = osascript(ctx, append(scriptArgs(displayLine), text...)...)
	var exit interface{ ExitCode() int }
	switch {
	case err == nil:
		return Result{Delivered: true}
	case ctx.Err() != nil:
		return failed(reasonTimedOut)
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		return failed(fmt.Sprintf("osascript exited %d", exit.ExitCode()))
	default:
		return failed("osascript could not be run, or was killed")
	}
}

// scriptArgs makes lines the script's run handler, which is what gets the
// arguments. osascript takes one -e per line.
func scriptArgs(lines ...string) []string {
	args := []string{"-e", "on run argv"}
	for _, line := range lines {
		args = append(args, "-e", line)
	}
	return append(args, "-e", "end run")
}
