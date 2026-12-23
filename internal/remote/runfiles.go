package remote

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"strings"
)

// logFile is the detached job's output, in its run directory.
const logFile = "log"

// The lines RunLogScript frames a log with. A log that is there comes as base64
// between begin and end, so nothing in it can read as one of these, and the end
// line says that all of it came. The other two stand alone.
const (
	runLogBegin      = "runlog=begin"
	runLogEnd        = "runlog=end"
	runLogMissing    = "runlog=missing"
	runLogUnreadable = "runlog=unreadable"
)

// ErrRunLogCut is output of RunLogScript that stops before its closing line: the
// connection went while the log was being sent.
var ErrRunLogCut = errors.New("the run's log was cut off on the way")

// RunLogScript builds the script that prints a detached run's log for ParseRunLog
// to read. It goes over the same ssh connection as a status read, and writes
// nothing on either side.
//
// runDir must be the directory RunDir gives. The caller has it from a file, and
// anything else would be a path of that file's choosing.
//
// The script exits 0 when it could say how things stand, a missing log included.
// A log on a workdir that is gone is missing too.
func RunLogScript(t Target, runDir string) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	if want, err := RunDir(path.Base(runDir)); err != nil || want != runDir {
		return "", fmt.Errorf("remote: %q is not a run directory of %q: %w", runDir, t.Workdir, ErrUnsafeTarget)
	}
	log := shellQuote(path.Join(t.Workdir, runDir, logFile))
	// Each has a newline ahead of it too. What came before may have ended without
	// one: the shell's greeting, or base64's output.
	say := func(line string) string { return "printf '\\n" + line + "\\n'" }
	return "if [ ! -e " + log + " ]; then " + say(runLogMissing) + "; exit 0; fi\n" +
		say(runLogBegin) + "\n" +
		"if base64 < " + log + "; then " + say(runLogEnd) + "; else " + say(runLogUnreadable) + "; fi\n" +
		"exit 0\n", nil
}

// ParseRunLog reads what RunLogScript printed. found is false when the host has
// no log for the run, which is not the same as an empty one. Lines before the
// first frame line are ignored: the host's shell may greet whoever logs in.
//
// It returns the whole log or an error, never part of one. The error is
// ErrRunLogCut when the output stops before its closing line.
func ParseRunLog(out string) (log []byte, found bool, err error) {
	var body strings.Builder
	begun := false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case !begun && line == runLogMissing:
			return nil, false, nil
		case !begun:
			begun = line == runLogBegin
		case line == runLogUnreadable:
			return nil, false, fmt.Errorf("remote: the host could not read the run's log")
		case line == runLogEnd:
			//dross:taint-cleared the run's own log, taken out of the frames dross put around it; it is only parsed for mutant results, and none of its text is shown
			log, err := base64.StdEncoding.DecodeString(body.String())
			if err != nil {
				return nil, false, fmt.Errorf("remote: the run's log arrived damaged: %w", err)
			}
			return log, true, nil
		default:
			body.WriteString(line)
		}
	}
	return nil, false, fmt.Errorf("remote: %w", ErrRunLogCut)
}
