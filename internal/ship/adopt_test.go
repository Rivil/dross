package ship

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

const (
	adoptViewDraft = `{"isDraft":true}`
	adoptViewReady = `{"isDraft":false}`
)

// adoptOpts is a GitHub adoption of a placeholder PR with ship's title and
// body.
func adoptOpts(reviewers []string, draft bool) OpenOpts {
	return OpenOpts{Provider: "github", Title: "phase x: the title", Body: "generated body", Reviewers: reviewers, Draft: draft}
}

// adoptCount counts the gh calls whose subcommand is verb ("edit", "ready").
func adoptCount(calls [][]string, verb string) int {
	n := 0
	for _, c := range calls {
		if len(c) > 1 && c[0] == "pr" && c[1] == verb {
			n++
		}
	}
	return n
}

// TestAdoptGitHubEditArgv: the edit carries every value in its own flag's
// slot and the PR number behind `--` — a title "--json" and a body "--draft"
// stay values.
func TestAdoptGitHubEditArgv(t *testing.T) {
	calls := scriptGh(t, ghReply{out: adoptViewReady}, ghReply{})
	opts := OpenOpts{Provider: "github", Title: "--json", Body: "--draft", Reviewers: []string{"alice"}}
	if _, err := AdoptPR(opts, 17); err != nil {
		t.Fatal(err)
	}
	want := []string{"pr", "edit", "--title", "--json", "--body", "--draft", "--add-reviewer", "alice", "--", "17"}
	if len(*calls) < 2 || !reflect.DeepEqual((*calls)[1], want) {
		t.Fatalf("edit argv = %v, want %v", *calls, want)
	}
	if want := []string{"pr", "view", "--json", "isDraft", "--", "17"}; !reflect.DeepEqual((*calls)[0], want) {
		t.Errorf("view argv = %v, want %v", (*calls)[0], want)
	}
	for _, argv := range *calls {
		assertFenced(t, argv)
	}
}

// TestAdoptGitHubMarksADraftReady: a draft is marked ready once unless the
// ship is a draft; a ready PR is never touched, so a re-adopt makes no
// failing call.
func TestAdoptGitHubMarksADraftReady(t *testing.T) {
	t.Run("draft, ship not draft", func(t *testing.T) {
		calls := scriptGh(t, ghReply{out: adoptViewDraft}, ghReply{}, ghReply{})
		res, err := AdoptPR(adoptOpts(nil, false), 17)
		if err != nil {
			t.Fatal(err)
		}
		if !res.MarkedReady || adoptCount(*calls, "ready") != 1 {
			t.Errorf("result %+v after %v, want one `pr ready`", res, *calls)
		}
		if want := []string{"pr", "ready", "--", "17"}; !reflect.DeepEqual((*calls)[2], want) {
			t.Errorf("ready argv = %v, want %v", (*calls)[2], want)
		}
	})
	t.Run("draft, ship --draft", func(t *testing.T) {
		calls := scriptGh(t, ghReply{out: adoptViewDraft}, ghReply{})
		res, err := AdoptPR(adoptOpts(nil, true), 17)
		if err != nil || res.MarkedReady || adoptCount(*calls, "ready") != 0 {
			t.Errorf("result %+v, %v after %v; want no `pr ready`", res, err, *calls)
		}
	})
	t.Run("already ready", func(t *testing.T) {
		calls := scriptGh(t, ghReply{out: adoptViewReady}, ghReply{})
		res, err := AdoptPR(adoptOpts(nil, false), 17)
		if err != nil || res.MarkedReady || adoptCount(*calls, "ready") != 0 {
			t.Errorf("result %+v, %v after %v; want no `pr ready`", res, err, *calls)
		}
	})
}

// TestAdoptGitHubReviewers: nil reviewers add no flag; a refused reviewer
// still lets the title and body on, with a warning.
func TestAdoptGitHubReviewers(t *testing.T) {
	t.Run("nil", func(t *testing.T) {
		calls := scriptGh(t, ghReply{out: adoptViewReady}, ghReply{})
		res, err := AdoptPR(adoptOpts(nil, false), 17)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range (*calls)[1] {
			if a == "--add-reviewer" {
				t.Errorf("edit argv %v carries --add-reviewer with no reviewers", (*calls)[1])
			}
		}
		if res.Warning != "" || !res.BodyReplaced {
			t.Errorf("result = %+v, want the body replaced and no warning", res)
		}
	})
	t.Run("refused reviewer", func(t *testing.T) {
		calls, stderr := scriptGhStderr(t,
			ghReply{out: adoptViewReady},
			ghReply{err: "could not request reviewer: 'ghost' not found", exit: 1},
			ghReply{},
		)
		res, err := AdoptPR(adoptOpts([]string{"ghost"}, false), 17)
		if err != nil {
			t.Fatalf("a refused reviewer failed the adoption: %v", err)
		}
		if res.Warning == "" || !res.BodyReplaced || res.Reviewers != nil {
			t.Errorf("result = %+v, want the body replaced, no reviewers and a warning", res)
		}
		want := []string{"pr", "edit", "--title", "phase x: the title", "--body", "generated body", "--", "17"}
		if len(*calls) != 3 || !reflect.DeepEqual((*calls)[2], want) {
			t.Errorf("calls = %v, want a reviewer-less edit %v last", *calls, want)
		}
		if !strings.Contains(stderr.String(), "'ghost' not found") {
			t.Errorf("stderr = %q, want gh's reason there", stderr.String())
		}
	})
}

// TestAdoptGitHubEditFailure: a refused edit is an error naming the edit, gh's
// words go to stderr, and no `pr ready` follows.
func TestAdoptGitHubEditFailure(t *testing.T) {
	calls, stderr := scriptGhStderr(t, ghReply{out: adoptViewDraft}, ghReply{err: "GraphQL: Resource not accessible by integration", exit: 1})
	_, err := AdoptPR(adoptOpts(nil, false), 17)
	if err == nil || !strings.Contains(err.Error(), "gh pr edit #17") {
		t.Fatalf("err = %v, want it to name gh pr edit #17", err)
	}
	if strings.Contains(err.Error(), "Resource not accessible") || !strings.Contains(stderr.String(), "Resource not accessible") {
		t.Errorf("gh's words belong on stderr, not in the error: err %v, stderr %q", err, stderr.String())
	}
	if adoptCount(*calls, "ready") != 0 {
		t.Errorf("`pr ready` spawned after a failed edit: %v", *calls)
	}
}

// TestAdoptGitHubRefusesASecretBeforeAnySpawn: a body carrying a token is
// refused before gh runs at all — the view included.
func TestAdoptGitHubRefusesASecretBeforeAnySpawn(t *testing.T) {
	refuseGh(t)
	opts := adoptOpts(nil, false)
	opts.Body = "token: " + synthGitHubToken()
	if _, err := AdoptPR(opts, 17); err == nil {
		t.Fatal("a body carrying a token was adopted")
	}
}

// TestAdoptUnknownProvider: a provider ship does not know is a config error,
// never the ErrAdoptUnsupported skip, and nothing is spawned.
func TestAdoptUnknownProvider(t *testing.T) {
	refuseGh(t)
	_, err := AdoptPR(OpenOpts{Provider: "sourcehut"}, 17)
	if err == nil || errors.Is(err, ErrAdoptUnsupported) || !strings.Contains(err.Error(), `"sourcehut"`) {
		t.Errorf("err = %v, want an unsupported-provider error naming it", err)
	}
	if reflect.ValueOf(AdoptPRFunc).Pointer() != reflect.ValueOf(AdoptPR).Pointer() {
		t.Error("AdoptPRFunc must default to AdoptPR")
	}
}

// TestAdoptGitHubEditFailureWithReviewersIsNotRetried: an edit that fails for
// a reason that names no reviewer is the edit's failure — no reviewer-less
// retry, no warning blaming the reviewers.
func TestAdoptGitHubEditFailureWithReviewersIsNotRetried(t *testing.T) {
	calls, _ := scriptGhStderr(t, ghReply{out: adoptViewReady}, ghReply{err: "HTTP 502: Bad Gateway", exit: 1})
	_, err := AdoptPR(adoptOpts([]string{"alice"}, false), 17)
	if err == nil {
		t.Fatal("a failed edit was reported as an adoption")
	}
	if n := adoptCount(*calls, "edit"); n != 1 {
		t.Errorf("%d edit(s) after a non-reviewer failure, want 1: %v", n, *calls)
	}
}

// TestAdoptGitHubUnparseableView: a view whose stdout is not JSON fails the
// adoption naming the parse — it never reads as "not a draft" — gh's words
// go to stderr, and no `pr edit` is spawned.
func TestAdoptGitHubUnparseableView(t *testing.T) {
	calls, stderr := scriptGhStderr(t, ghReply{out: "A new release of gh is available"}, ghReply{}, ghReply{})
	res, err := AdoptPR(adoptOpts(nil, false), 17)
	if err == nil || !strings.Contains(err.Error(), "parse gh pr view #17") {
		t.Fatalf("err = %v, want it to name the parse of gh pr view #17", err)
	}
	if res.BodyReplaced {
		t.Errorf("result = %+v, want nothing reported done", res)
	}
	if n := adoptCount(*calls, "edit"); n != 0 {
		t.Errorf("%d `pr edit` spawned after an unparseable view: %v", n, *calls)
	}
	if !strings.Contains(stderr.String(), "A new release of gh") {
		t.Errorf("stderr = %q, want gh's output there", stderr.String())
	}
}
