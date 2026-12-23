package notify

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var run = Run{Project: "shop", Phase: "cart-totals", Host: "helicon"}

var at = time.Unix(1_800_000_000, 0)

func TestTextSaysWhatHappenedAndWhatToDo(t *testing.T) {
	for _, tc := range []struct {
		name  string
		end   End
		word  string
		next  string
		lacks []string
	}{
		{"finished", End{Outcome: Finished, Started: at, Ended: at.Add(65 * time.Minute)},
			"finished", "dross verify results cart-totals", []string{"fail", "pass", "success", "Reason"}},
		{"failed", End{Outcome: Failed, Reason: "no report from ./a (exit 3)", Started: at, Ended: at.Add(65 * time.Minute)},
			"failed", "dross verify cart-totals --detach", []string{"finished"}},
		{"nobody set the outcome", End{Started: at, Ended: at.Add(65 * time.Minute)},
			"failed", "dross verify cart-totals --detach", []string{"finished", "Reason"}},
		{"gone", End{Outcome: Gone, Started: at, Ended: at},
			"gone", "dross verify status --cancel cart-totals", []string{"finished", "failed", "0m"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.end.Run = run
			title, body := tc.end.Text()
			for _, want := range []string{"shop", "cart-totals", "helicon", tc.word} {
				if !strings.Contains(title, want) {
					t.Errorf("title %q does not name %q", title, want)
				}
			}
			for _, want := range []string{"cart-totals", "helicon", tc.word, "Elapsed: ", tc.end.Reason} {
				if !strings.Contains(body, want) {
					t.Errorf("body does not name %q:\n%s", want, body)
				}
			}
			if !strings.HasSuffix(body, "\nNext: "+tc.next) || strings.Count(body, "Next: ") != 1 {
				t.Errorf("body does not end in the one command %q:\n%s", tc.next, body)
			}
			for _, not := range tc.lacks {
				if strings.Contains(title+"\n"+body, not) {
					t.Errorf("the text says %q:\n%s\n%s", not, title, body)
				}
			}
		})
	}
}

func TestTextElapsed(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  End
		want string
	}{
		{"seconds", End{Started: at, Ended: at.Add(59 * time.Second)}, "0m"},
		{"under an hour", End{Started: at, Ended: at.Add(59*time.Minute + 59*time.Second)}, "59m"},
		{"an hour", End{Started: at, Ended: at.Add(time.Hour)}, "1h"},
		{"hours and minutes", End{Started: at, Ended: at.Add(3*time.Hour + 5*time.Minute)}, "3h05m"},
		{"clock stepped back", End{Started: at, Ended: at.Add(-time.Hour)}, "0m"},
		{"never started", End{Ended: at}, "it never started"},
		{"no end on record", End{Started: at}, "unknown"},
	} {
		tc.end.Run = run
		if _, body := tc.end.Text(); !strings.Contains(body, "\nElapsed: "+tc.want+"\n") {
			t.Errorf("%s: want elapsed %q:\n%s", tc.name, tc.want, body)
		}
	}
}

func TestTextCutsALongReason(t *testing.T) {
	var failed []string
	for i := range 200 {
		failed = append(failed, fmt.Sprintf("./internal/żółw%03d (exit 3)", i))
	}
	end := End{Run: run, Reason: "no report from " + strings.Join(failed, ", "), Started: at, Ended: at}
	_, body := end.Text()
	if len(body) >= 4096 {
		t.Errorf("the body is %d bytes", len(body))
	}
	if !strings.Contains(body, ReasonCut+"\n") {
		t.Errorf("the body does not say that the reason was cut:\n%s", body)
	}
	if strings.ToValidUTF8(body, "") != body {
		t.Error("the cut went through a character")
	}
	for _, want := range []string{"cart-totals", "helicon", "żółw000", "\nNext: dross verify cart-totals --detach"} {
		if !strings.Contains(body, want) {
			t.Errorf("the body lost %q", want)
		}
	}

	end.Reason = strings.Repeat("a ", MaxReason/2)
	if _, body := end.Text(); strings.Contains(body, ReasonCut) {
		t.Error("a reason of exactly the limit was cut")
	}
	end.Reason = strings.Repeat("a", MaxReason+1)
	if _, body := end.Text(); !strings.Contains(body, ReasonLabel+strings.Repeat("a", MaxReason)+ReasonCut) {
		t.Error("a reason with no space was not cut at the limit")
	}
}

func TestTextKeepsNamesOnOneLine(t *testing.T) {
	end := End{Run: Run{Project: "shop\r\nX-Evil: 1\x00\u2028", Phase: "p\n1", Host: "h\t1"}, Outcome: Finished, Started: at, Ended: at}
	title, body := end.Text()
	if want := "shop  X-Evil: 1: p 1 finished on h 1"; title != want {
		t.Errorf("title %q, want %q", title, want)
	}
	if n := strings.Count(body, "\n"); n != 2 {
		t.Errorf("the body has %d line breaks, want 2:\n%s", n, body)
	}
	if got := (Run{Phase: "p", Host: "h"}).Title(Failed); got != "p failed on h" {
		t.Errorf("title without a project: %q", got)
	}
}
