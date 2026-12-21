package mutation

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Rivil/dross/internal/testlane"
)

// The log a detached gremlins leg leaves on its host: the shell text that marks
// it, and the reader of what was marked. gremlins writes its report only when a
// package ends, so for a run that died the log is all there is.
//
// A mark is one line, on the log's own stdout:
//
//	dross-log/1 <run id> beat  <epoch>
//	dross-log/1 <run id> start <epoch> "<package>"
//	dross-log/1 <run id> end   <epoch> <exit code> <yes|no> "<package>"
//
// The epoch is the host's clock in seconds. yes or no is whether the package
// left a report. The package is a Go string literal, so a mark stays one line
// whatever the path holds.
//
// gremlins gives its result lines no time. A result happened between the marks
// around it, which is why there is a beat every logBeat.
const logMarkVersion = "dross-log/1"

// logBeat is how far apart the beats are, and so how closely a result can be
// placed in time.
const logBeat = 10 * time.Second

// LogMarks renders the marks of one run. Each method returns one shell statement
// for bash, to be joined to its neighbours with `;`.
type LogMarks struct{ RunID string }

func (m LogMarks) prefix() string { return logMarkVersion + " " + m.RunID + " " }

// Begin starts the beats. End them with Finish.
func (m LogMarks) Begin() string { return m.begin(logBeat) }

// begin renders the loop behind Begin. What each part is for:
//
//   - 9>&- closes the host lock's descriptor (remote.LockPrelude). The lock lives
//     as long as anything holds it open, and the loop can outlive the job.
//   - kill -0 $$ ends the loop when the job's shell was killed and never got to
//     Finish. $$ is that shell's pid inside the subshell too. The loop looks once
//     an interval, so that is the longest it stays behind; until it goes, the run
//     reads as having left something running.
//   - sleep runs in the background with a wait on it, because bash runs a trap
//     only between commands. Finish would otherwise wait out the interval. The
//     trap takes the sleep from $! and not from a variable: it can run before the
//     loop has had the chance to set one. It sends KILL because a child that has
//     been forked and is not sleep yet still has this shell's trap, and TERM
//     would be lost in it.
//   - The braces are there because `& ;` is a syntax error.
func (m LogMarks) begin(every time.Duration) string {
	secs := strconv.FormatFloat(every.Seconds(), 'f', -1, 64)
	return `{ ( trap 'kill -9 "$!" 2>/dev/null; exit 0' TERM; ` +
		`while kill -0 $$ 2>/dev/null; do ` + m.mark("beat") + `; ` +
		`sleep ` + secs + ` & wait "$!"; done ) 9>&- & __b=$!; }`
}

// Finish stops the beats and returns once they have stopped. It leaves `$?` as
// it found it.
//
// stderr is dropped because it is the log too: bash announces a job it killed
// there, and a loop that is gone already needs no stopping. That the beats ended
// early can be seen from the beats.
func (m LogMarks) Finish() string {
	return `{ __e=$?; kill "$__b"; wait "$__b"; } 2>/dev/null; (exit "$__e")`
}

// Start marks that pkg is next.
func (m LogMarks) Start(pkg string) string {
	return m.mark("start", testlane.ShellQuote(strconv.Quote(pkg)))
}

// End marks that pkg is over. codeVar and reportedVar name the shell variables
// that hold its exit code and yes or no. Take the code from `$?` first: this
// statement overwrites it.
func (m LogMarks) End(pkg, codeVar, reportedVar string) string {
	return m.mark("end", `"$`+codeVar+`"`, `"$`+reportedVar+`"`, testlane.ShellQuote(strconv.Quote(pkg)))
}

// mark renders the statement that writes one mark. words are shell words.
func (m LogMarks) mark(kind string, words ...string) string {
	args := append([]string{testlane.ShellQuote(m.prefix() + kind), `"$(date +%s)"`}, words...)
	return `printf '%s` + strings.Repeat(" %s", len(args)-1) + `\n' ` + strings.Join(args, " ")
}

// GremlinsLog is a detached leg's log as its marks divide it.
type GremlinsLog struct {
	// Marks is when each of the run's marks was written, in log order. The times
	// can step back: they are the host's wall clock.
	//
	// It is empty when the log has no marks at all, as when an earlier dross
	// dispatched the run. Such a log says nothing about when its results were
	// written, which is not the same as a run that measured nothing.
	Marks []time.Time
	// Sections is one entry per package started, in log order.
	Sections []LogSection
}

// LogSection is what the log holds of one package.
type LogSection struct {
	// Package is the step's package, as LogMarks.Start was given it.
	Package string
	// Closed is whether the package's end was logged. ExitCode and Reported come
	// from that mark, and mean nothing without it.
	Closed   bool
	ExitCode int
	Reported bool
	// Entries is what gremlins printed, in log order.
	Entries []LogEntry
}

// LogEntry is one line gremlins printed: a mutant's result, or any other text.
type LogEntry struct {
	// Mark is the index in GremlinsLog.Marks of the last mark before the line.
	// The line was written between that mark and the next one, if there is one.
	Mark int
	// Result is nil for a line that is not a result; Text is then the line.
	Result *LogResult
	Text   string
}

// LogResult is one mutant's result.
type LogResult struct {
	// File is the name as gremlins printed it, relative to the section's package.
	File string
	gremlinsMutation
}

// logResultRe is a whole result line: the status padded to twelve columns, the
// operator and the position. Anything before the status makes it other text,
// because gremlins' error lines have no newline and take the next line with them.
var logResultRe = regexp.MustCompile(`^ *(KILLED|LIVED|NOT COVERED|TIMED OUT|NOT VIABLE|SKIPPED|RUNNABLE) ([A-Z_]+) at (.+):(\d+):(\d+)$`)

// ParseGremlinsLog reads the log of run runID.
//
// It never fails. A line it cannot read costs that line: one with no newline at
// the end of the log, which was cut off as it was written, and one with NUL bytes
// in it, which is what a crashed host can leave in place of text.
func ParseGremlinsLog(log []byte, runID string) GremlinsLog {
	var out GremlinsLog
	open := -1 // the section lines belong to, or none
	entry := func(e LogEntry) {
		if open >= 0 {
			e.Mark = len(out.Marks) - 1
			out.Sections[open].Entries = append(out.Sections[open].Entries, e)
		}
	}
	for {
		raw, rest, whole := bytes.Cut(log, []byte("\n"))
		if !whole {
			return out
		}
		log = rest
		if bytes.IndexByte(raw, 0) >= 0 {
			continue
		}
		text, mark := splitLogMark(string(raw), runID)
		if mark == nil {
			if r := parseLogResult(text); r != nil {
				entry(LogEntry{Result: r})
			} else if text != "" {
				entry(LogEntry{Text: text})
			}
			continue
		}
		if text != "" {
			entry(LogEntry{Text: text})
		}
		out.Marks = append(out.Marks, mark.at)
		switch mark.kind {
		case "beat": // only a time
		case "start":
			out.Sections = append(out.Sections, LogSection{Package: mark.pkg})
			open = len(out.Sections) - 1
		case "end":
			if open < 0 {
				break
			}
			if s := &out.Sections[open]; s.Package == mark.pkg {
				s.Closed, s.ExitCode, s.Reported = true, mark.code, mark.reported
			} else {
				// This package's start was lost, so some of what stands under
				// the open one is this one's, and nothing says which.
				s.Entries = nil
			}
			open = -1
		}
	}
}

// WithoutLogBeats is log without run runID's beats, for a person to read. Text a
// beat landed behind is joined to what came after it, as gremlins wrote it.
func WithoutLogBeats(log []byte, runID string) []byte {
	var out []byte
	for _, line := range bytes.SplitAfter(log, []byte("\n")) {
		if raw, whole := bytes.CutSuffix(line, []byte("\n")); whole {
			if text, mark := splitLogMark(string(raw), runID); mark != nil && mark.kind == "beat" {
				out = append(out, text...)
				continue
			}
		}
		out = append(out, line...)
	}
	return out
}

// logMark is one mark, read back.
type logMark struct {
	kind     string
	at       time.Time
	pkg      string
	code     int
	reported bool
}

// splitLogMark splits a line into the text before run runID's mark and the mark.
// With no mark in it the whole line is text. gremlins leaves some lines open, so
// a mark can stand behind text, but it always ends the line.
func splitLogMark(line, runID string) (string, *logMark) {
	prefix := LogMarks{RunID: runID}.prefix()
	at := strings.LastIndex(line, prefix)
	if runID == "" || at < 0 {
		return line, nil
	}
	m := parseLogMark(line[at+len(prefix):])
	if m == nil {
		return line, nil
	}
	return line[:at], m
}

// parseLogMark reads a mark from its kind onward, or returns nil.
func parseLogMark(s string) *logMark {
	kind, s, _ := strings.Cut(s, " ")
	epoch, s, more := strings.Cut(s, " ")
	secs, err := strconv.ParseInt(epoch, 10, 64)
	if err != nil {
		return nil
	}
	m := &logMark{kind: kind, at: time.Unix(secs, 0)}
	switch kind {
	case "beat":
		if more {
			return nil
		}
		return m
	case "start":
	case "end":
		var code, reported string
		code, s, _ = strings.Cut(s, " ")
		reported, s, _ = strings.Cut(s, " ")
		if m.code, err = strconv.Atoi(code); err != nil {
			return nil
		}
		if reported != "yes" && reported != "no" {
			return nil
		}
		m.reported = reported == "yes"
	default:
		return nil
	}
	if m.pkg, err = strconv.Unquote(s); err != nil {
		return nil
	}
	return m
}

// parseLogResult reads a result line, or returns nil when line is not one.
func parseLogResult(line string) *LogResult {
	f := logResultRe.FindStringSubmatch(line)
	if f == nil {
		return nil
	}
	ln, lineErr := strconv.Atoi(f[4])
	col, colErr := strconv.Atoi(f[5])
	if lineErr != nil || colErr != nil {
		return nil
	}
	return &LogResult{File: f[3], gremlinsMutation: gremlinsMutation{Type: f[2], Status: f[1], Line: ln, Column: col}}
}
