package notify

import (
	"strings"
	"time"
	"unicode"

	"github.com/Rivil/dross/internal/mutationtiming"
)

// Run names the detached run a notification is about.
type Run struct {
	Project string
	Phase   string
	Host    string
}

// Outcome is what a run came to, as a notification tells it. There is none for
// a run that passed: nothing is known about that until it is collected.
//
// The zero value is Failed, so an outcome nobody set cannot read as good news.
type Outcome int

const (
	// Failed is a run that ended without all its results, or that died.
	Failed Outcome = iota
	// Finished is a run that ended with everything there to be collected.
	Finished
	// Gone is a run whose directory is no longer on its host.
	Gone
)

// End is how a run ended.
type End struct {
	Run
	Outcome Outcome
	// Reason is why the run failed, as `dross verify status` gives it. Its
	// package names have been checked where they were read.
	Reason string
	// Started and Ended are readings of one clock, the host's. A zero Started is
	// a run that never started, and a zero Ended one whose end nobody recorded.
	Started time.Time
	Ended   time.Time
}

// The parts of a body that the host's shell puts together itself. It has no
// dross, so remote.PushText renders them into the script; see there.
const (
	ReasonLabel  = "Reason: "
	ElapsedLabel = "Elapsed: "
	NeverStarted = "it never started"
	// MaxReason is how many bytes of a reason are kept. ntfy turns a body of more
	// than 4096 bytes into an attachment.
	MaxReason = 3000
	// ReasonCut follows a reason that was longer.
	ReasonCut = " ... (cut short; `dross verify status` gives all of it)"
)

// Title is the notification's title for this outcome.
func (r Run) Title(o Outcome) string {
	title := printable(r.Phase) + " "
	if project := printable(r.Project); project != "" {
		title = project + ": " + title
	}
	switch o {
	case Finished:
		return title + "finished on " + printable(r.Host)
	case Gone:
		return title + "is gone from " + printable(r.Host)
	default:
		return title + "failed on " + printable(r.Host)
	}
}

// Head is the body's first line for this outcome.
func (r Run) Head(o Outcome) string {
	head := "The detached run of " + printable(r.Phase) + " on " + printable(r.Host)
	switch o {
	case Finished:
		return head + " finished. It has no verdict until it is collected."
	case Gone:
		return head + " is gone: its directory is no longer there."
	default:
		return head + " failed."
	}
}

// Next is the body's last line: the one command to run next.
func (r Run) Next(o Outcome) string {
	phase := printable(r.Phase)
	switch o {
	case Finished:
		return "Next: dross verify results " + phase
	case Gone:
		return "Next: dross verify status --cancel " + phase
	default:
		return "Next: dross verify " + phase + " --detach"
	}
}

// Text is the whole notification.
func (e End) Text() (title, body string) {
	lines := []string{e.Head(e.Outcome)}
	if e.Outcome == Failed && e.Reason != "" {
		lines = append(lines, ReasonLabel+cutReason(e.Reason))
	}
	lines = append(lines, ElapsedLabel+e.elapsed(), e.Next(e.Outcome))
	return e.Title(e.Outcome), strings.Join(lines, "\n")
}

func (e End) elapsed() string {
	switch {
	case e.Outcome == Gone || (!e.Started.IsZero() && e.Ended.IsZero()):
		return "unknown"
	case e.Started.IsZero():
		return NeverStarted
	}
	// A clock that stepped back gives a negative time, which says nothing.
	return mutationtiming.FormatMinutes(max(int(e.Ended.Sub(e.Started)/time.Minute), 0))
}

// cutReason shortens a reason that is over the limit. It cuts at a space, which
// is never inside a UTF-8 character, and which the host's shell can find too.
func cutReason(reason string) string {
	if len(reason) <= MaxReason {
		return reason
	}
	cut := reason[:MaxReason]
	if i := strings.LastIndexByte(cut, ' '); i >= 0 {
		cut = cut[:i]
	}
	return cut + ReasonCut
}

// printable puts a space for every character that has no place on one line of
// text. A title goes into an HTTP header, where a line break starts another one.
func printable(name string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, name))
}
