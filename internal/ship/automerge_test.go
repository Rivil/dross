package ship

import (
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ghReply is one scripted gh invocation's stdout, stderr and exit status;
// sleep, when set, makes the fake gh hang that many seconds first.
type ghReply struct {
	out   string
	exit  int
	err   string
	sleep int
}

// scriptGh swaps ghCommand for a fake that answers each call with the next
// reply, and returns a pointer to every argv it was called with. A call past
// the last reply fails the test.
func scriptGh(t *testing.T, replies ...ghReply) *[][]string {
	calls, _ := scriptGhStderr(t, replies...)
	return calls
}

// scriptGhStderr is scriptGh that also captures what gh's failures print to
// ghStderr.
func scriptGhStderr(t *testing.T, replies ...ghReply) (*[][]string, *strings.Builder) {
	t.Helper()
	var calls [][]string
	var stderr strings.Builder
	prevErr := ghStderr
	ghStderr = &stderr
	t.Cleanup(func() { ghStderr = prevErr })
	prev := ghCommand
	ghCommand = func(args ...string) *exec.Cmd {
		calls = append(calls, append([]string(nil), args...))
		if len(calls) > len(replies) {
			t.Fatalf("unexpected gh call #%d: %v", len(calls), args)
		}
		r := replies[len(calls)-1]
		cmd := exec.Command("sh", "-c", `[ "$SLEEP" -gt 0 ] && exec sleep "$SLEEP"; printf '%s' "$OUT"; printf '%s' "$ERR" >&2; exit "$CODE"`)
		cmd.Env = append(os.Environ(), "OUT="+r.out, "ERR="+r.err, "CODE="+strconv.Itoa(r.exit), "SLEEP="+strconv.Itoa(r.sleep))
		return cmd
	}
	t.Cleanup(func() { ghCommand = prev })
	return &calls, &stderr
}

var autoMergeOpts = OpenOpts{Provider: "github"}

const (
	armedOut    = "✓ Pull request #12 will be automatically merged via merge when all requirements are met\n"
	mergedOut   = "✓ Merged pull request #12 (chore(dross): bookkeeping)\n"
	cleanOut    = "GraphQL: Pull request Pull request is in clean status (enablePullRequestAutoMerge)\n"
	disabledOut = "GraphQL: Auto merge is not allowed for this repository (enablePullRequestAutoMerge)\n"

	// What `gh pr view --json state,autoMergeRequest` answers after a
	// successful `gh pr merge --auto`.
	viewArmed   = `{"autoMergeRequest":{"enabledAt":"2026-10-02T13:10:38Z","mergeMethod":"MERGE"},"state":"OPEN"}`
	viewMerged  = `{"autoMergeRequest":null,"state":"MERGED"}`
	viewNeither = `{"autoMergeRequest":null,"state":"OPEN"}`
)

// Flags ahead of `--`, the PR number behind it (argfence's gh Separator
// policy), and never --admin — for the merge and for the view that confirms
// what it did.
func TestAutoMergeArgv(t *testing.T) {
	for _, method := range []string{"merge", "squash"} {
		calls := scriptGh(t, ghReply{}, ghReply{out: viewArmed})
		if _, err := AutoMergePR(autoMergeOpts, 12, method); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		want := [][]string{
			{"pr", "merge", "--auto", "--" + method, "--", "12"},
			{"pr", "view", "--json", "state,autoMergeRequest", "--", "12"},
		}
		if !reflect.DeepEqual(*calls, want) {
			t.Errorf("argv = %v, want %v", *calls, want)
		}
		for _, argv := range *calls {
			assertFenced(t, argv)
		}
	}
}

// assertFenced checks one gh argv: every flag sits ahead of the `--`
// separator, and --admin appears nowhere.
func assertFenced(t *testing.T, argv []string) {
	t.Helper()
	sep := -1
	for i, a := range argv {
		if a == "--" {
			sep = i
			break
		}
	}
	if sep < 0 {
		t.Errorf("argv %v has no `--` before the PR number", argv)
		return
	}
	for _, a := range argv[sep+1:] {
		if strings.HasPrefix(a, "-") {
			t.Errorf("argv %v has %q behind `--`, where cobra reads it as a positional", argv, a)
		}
	}
	for _, a := range argv {
		if a == "--admin" {
			t.Errorf("argv %v carries --admin, which skips the ruleset", argv)
		}
	}
}

// gh prints its success line only on a terminal. Under dross its stdout is a
// pipe, so a successful arm exits 0 having printed nothing (seen live on
// chore PR #140): what the merge did is read back from the PR, never from
// gh's prose.
func TestAutoMergeOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name        string
		replies     []ghReply
		want        AutoMergeResult
		unavailable bool
		err         bool
	}{
		{"armed, silent", []ghReply{{}, {out: viewArmed}}, AutoMergeResult{AutoEnabled: true}, false, false},
		{"merged outright, silent", []ghReply{{}, {out: viewMerged}}, AutoMergeResult{Merged: true}, false, false},
		{"armed, terminal text", []ghReply{{out: armedOut}, {out: viewArmed}}, AutoMergeResult{AutoEnabled: true}, false, false},
		{"merged, terminal text", []ghReply{{out: mergedOut}, {out: viewMerged}}, AutoMergeResult{Merged: true}, false, false},
		{"already merged", []ghReply{{out: "! Pull request #12 was already merged\n"}, {out: viewMerged}}, AutoMergeResult{Merged: true}, false, false},
		{"exit 0, neither merged nor armed", []ghReply{{}, {out: viewNeither}}, AutoMergeResult{}, false, true},
		{"exit 0, text says armed but the PR is not", []ghReply{{out: armedOut}, {out: viewNeither}}, AutoMergeResult{}, false, true},
		{"view is not JSON", []ghReply{{}, {out: "something new\n"}}, AutoMergeResult{}, false, true},
		{"view fails", []ghReply{{}, {out: "HTTP 502\n", exit: 1}}, AutoMergeResult{}, false, true},
		{"auto-merge disabled for the repo", []ghReply{{out: disabledOut, exit: 1}}, AutoMergeResult{}, true, true},
		{"other refusal", []ghReply{{out: "GraphQL: Could not resolve to a PullRequest with the number of 12.\n", exit: 1}}, AutoMergeResult{}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, stderr := scriptGhStderr(t, tc.replies...)
			got, err := AutoMergePR(autoMergeOpts, 12, "merge")
			if (err != nil) != tc.err {
				t.Fatalf("err = %v, want error %v", err, tc.err)
			}
			if errors.Is(err, ErrAutoMergeUnavailable) != tc.unavailable {
				t.Errorf("err = %v; ErrAutoMergeUnavailable = %v, want %v", err, errors.Is(err, ErrAutoMergeUnavailable), tc.unavailable)
			}
			if tc.unavailable {
				if !strings.Contains(err.Error(), "auto-merge is not allowed for this repository") {
					t.Errorf("err = %v; must name gh's reason", err)
				}
				if !strings.Contains(stderr.String(), "Auto merge is not allowed") {
					t.Errorf("gh's own words must reach stderr; got %q", stderr.String())
				}
			}
			if got != tc.want {
				t.Errorf("result = %+v, want %+v", got, tc.want)
			}
			if len(*calls) != len(tc.replies) {
				t.Errorf("gh called %d times, want %d (no direct-merge attempt): %v", len(*calls), len(tc.replies), *calls)
			}
		})
	}
}

// GitHub won't arm auto-merge on a PR that is already mergeable; that one
// refusal, and only that one, is followed by exactly one direct merge.
func TestCleanStatusMergesDirectly(t *testing.T) {
	calls := scriptGh(t, ghReply{out: cleanOut, exit: 1}, ghReply{out: mergedOut})
	got, err := AutoMergePR(autoMergeOpts, 12, "merge")
	if err != nil {
		t.Fatal(err)
	}
	if got != (AutoMergeResult{Merged: true}) {
		t.Errorf("result = %+v, want Merged", got)
	}
	if len(*calls) != 2 {
		t.Fatalf("gh called %d times, want 2: %v", len(*calls), *calls)
	}
	if want := []string{"pr", "merge", "--merge", "--", "12"}; !reflect.DeepEqual((*calls)[1], want) {
		t.Errorf("direct merge argv = %v, want %v (no --auto, no --admin)", (*calls)[1], want)
	}
	assertFenced(t, (*calls)[1])

	t.Run("refused direct merge is unavailable", func(t *testing.T) {
		calls, stderr := scriptGhStderr(t, ghReply{out: cleanOut, exit: 1}, ghReply{out: "GraphQL: Repository rule violations found\n", exit: 1})
		got, err := AutoMergePR(autoMergeOpts, 12, "squash")
		if !errors.Is(err, ErrAutoMergeUnavailable) || !strings.Contains(err.Error(), "refused the direct merge") {
			t.Errorf("err = %v, want ErrAutoMergeUnavailable naming the refused direct merge", err)
		}
		if strings.Contains(err.Error(), "Repository rule violations") || !strings.Contains(stderr.String(), "Repository rule violations found") {
			t.Errorf("gh's output belongs on stderr, not in the error: err %v, stderr %q", err, stderr.String())
		}
		if got != (AutoMergeResult{}) || len(*calls) != 2 {
			t.Errorf("result %+v after %d calls, want zero after 2", got, len(*calls))
		}
	})
}

// Bad input is refused before gh runs.
func TestAutoMergeRefusesBadInput(t *testing.T) {
	refuseGh(t)
	for _, tc := range []struct {
		name   string
		opts   OpenOpts
		n      int
		method string
	}{
		{"zero PR", autoMergeOpts, 0, "merge"},
		{"negative PR", autoMergeOpts, -1, "merge"},
		{"admin as a method", autoMergeOpts, 12, "admin"},
		{"empty method", autoMergeOpts, 12, ""},
		{"forgejo", OpenOpts{Provider: "forgejo"}, 12, "merge"},
		{"no provider", OpenOpts{}, 12, "merge"},
	} {
		if _, err := AutoMergePR(tc.opts, tc.n, tc.method); err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
	}
}

func TestDefaultSeams(t *testing.T) {
	if reflect.ValueOf(OpenPRFunc).Pointer() != reflect.ValueOf(OpenPR).Pointer() {
		t.Error("OpenPRFunc must default to OpenPR")
	}
	if reflect.ValueOf(AutoMergePRFunc).Pointer() != reflect.ValueOf(AutoMergePR).Pointer() {
		t.Error("AutoMergePRFunc must default to AutoMergePR")
	}
}

// armNotMergeable is GitHub's answer while it is still computing a fresh PR's
// mergeability.
const armNotMergeable = "GraphQL: Pull Request is not mergeable (enablePullRequestAutoMerge)\n"

// armFastClock shortens the arm bound for a test and records every sleep the
// retry asks for instead of sleeping.
func armFastClock(t *testing.T, attempts int, maxWait time.Duration) *[]time.Duration {
	t.Helper()
	prevA, prevW, prevS, prevT := armAttempts, armMaxWait, armSleep, armTimeout
	t.Cleanup(func() { armAttempts, armMaxWait, armSleep, armTimeout = prevA, prevW, prevS, prevT })
	var slept []time.Duration
	armAttempts, armMaxWait = attempts, maxWait
	armSleep = func(d time.Duration) { slept = append(slept, d) }
	return &slept
}

// armCount counts the arm calls (`pr merge --auto`) among calls.
func armCount(calls [][]string) int {
	n := 0
	for _, c := range calls {
		if len(c) > 2 && c[1] == "merge" && c[2] == "--auto" {
			n++
		}
	}
	return n
}

// TestArmRetriesWhileNotMergeable (c-2): two not-mergeable refusals, then the
// arm succeeds — AutoEnabled after three arm calls and two sleeps.
func TestArmRetriesWhileNotMergeable(t *testing.T) {
	slept := armFastClock(t, 6, 90*time.Second)
	calls := scriptGh(t,
		ghReply{out: armNotMergeable, exit: 1}, ghReply{out: viewNeither},
		ghReply{out: armNotMergeable, exit: 1}, ghReply{out: viewNeither},
		ghReply{}, ghReply{out: viewArmed},
	)
	got, err := AutoMergePR(autoMergeOpts, 12, "merge")
	if err != nil {
		t.Fatal(err)
	}
	if got != (AutoMergeResult{AutoEnabled: true}) {
		t.Errorf("result = %+v, want AutoEnabled", got)
	}
	if n := armCount(*calls); n != 3 {
		t.Errorf("%d arm call(s), want 3: %v", n, *calls)
	}
	if len(*slept) != 2 {
		t.Errorf("slept %v, want two waits", *slept)
	}
}

// TestArmStopsWhenThePRMergedUnderTheRefusal: not mergeable, but the PR reads
// MERGED — Merged, with no further arm call.
func TestArmStopsWhenThePRMergedUnderTheRefusal(t *testing.T) {
	armFastClock(t, 6, 90*time.Second)
	calls := scriptGh(t, ghReply{out: armNotMergeable, exit: 1}, ghReply{out: viewMerged})
	got, err := AutoMergePR(autoMergeOpts, 12, "merge")
	if err != nil || got != (AutoMergeResult{Merged: true}) {
		t.Fatalf("result = %+v, %v; want Merged", got, err)
	}
	if n := armCount(*calls); n != 1 {
		t.Errorf("%d arm call(s), want 1", n)
	}
}

// TestArmRetryIsBounded (c-9): GitHub never relents — exactly armAttempts arm
// calls, then ErrArmNotMergeable (never ErrAutoMergeUnavailable), a zero
// result, sleeps inside armMaxWait, and no real waiting.
func TestArmRetryIsBounded(t *testing.T) {
	start := time.Now()
	slept := armFastClock(t, 4, 12*time.Second)
	var replies []ghReply
	for i := 0; i < 4; i++ {
		replies = append(replies, ghReply{out: armNotMergeable, exit: 1}, ghReply{out: viewNeither})
	}
	calls, stderr := scriptGhStderr(t, replies...)
	got, err := AutoMergePR(autoMergeOpts, 41, "merge")
	if !errors.Is(err, ErrArmNotMergeable) || errors.Is(err, ErrAutoMergeUnavailable) {
		t.Fatalf("err = %v, want ErrArmNotMergeable and not ErrAutoMergeUnavailable", err)
	}
	if got != (AutoMergeResult{}) {
		t.Errorf("result = %+v, want zero", got)
	}
	if n := armCount(*calls); n != 4 {
		t.Errorf("%d arm call(s), want exactly armAttempts = 4", n)
	}
	var total time.Duration
	for _, d := range *slept {
		total += d
	}
	if total > 12*time.Second {
		t.Errorf("slept %v in all, past armMaxWait 12s", total)
	}
	var arm *ArmNotMergeableError
	if !errors.As(err, &arm) || arm.PR != 41 || arm.Attempts != 4 {
		t.Errorf("err = %#v, want *ArmNotMergeableError{PR: 41, Attempts: 4}", err)
	}
	if strings.Contains(err.Error(), "GraphQL") || strings.Contains(err.Error(), "enablePullRequestAutoMerge") {
		t.Errorf("gh's text reached the error: %q", err)
	}
	if !strings.Contains(stderr.String(), "not mergeable") {
		t.Errorf("stderr = %q, want gh's last refusal there", stderr.String())
	}
	if el := time.Since(start); el > time.Second {
		t.Errorf("the bounded retry took %v of wall clock", el)
	}
}

// TestArmOtherRefusalsAreNotRetried: only "not mergeable" retries.
func TestArmOtherRefusalsAreNotRetried(t *testing.T) {
	armFastClock(t, 6, 90*time.Second)
	t.Run("not allowed", func(t *testing.T) {
		calls := scriptGh(t, ghReply{out: disabledOut, exit: 1})
		_, err := AutoMergePR(autoMergeOpts, 12, "merge")
		if !errors.Is(err, ErrAutoMergeUnavailable) || len(*calls) != 1 {
			t.Errorf("err = %v after %d call(s), want ErrAutoMergeUnavailable after 1", err, len(*calls))
		}
	})
	t.Run("clean status", func(t *testing.T) {
		calls := scriptGh(t, ghReply{out: cleanOut, exit: 1}, ghReply{out: mergedOut})
		got, err := AutoMergePR(autoMergeOpts, 12, "merge")
		if err != nil || got != (AutoMergeResult{Merged: true}) || len(*calls) != 2 {
			t.Errorf("result %+v, %v after %d call(s), want the direct merge", got, err, len(*calls))
		}
	})
	t.Run("unresolvable PR", func(t *testing.T) {
		calls := scriptGh(t, ghReply{err: "GraphQL: Could not resolve to a PullRequest with the number of 12.\n", exit: 1})
		_, err := AutoMergePR(autoMergeOpts, 12, "merge")
		if err == nil || errors.Is(err, ErrArmNotMergeable) || errors.Is(err, ErrAutoMergeUnavailable) || len(*calls) != 1 {
			t.Errorf("err = %v after %d call(s), want a plain error after 1", err, len(*calls))
		}
	})
}

// TestArmReadsNotMergeableFromStderr: gh's refusal on stderr alone, stdout
// empty, is still retried.
func TestArmReadsNotMergeableFromStderr(t *testing.T) {
	armFastClock(t, 6, 90*time.Second)
	calls := scriptGh(t, ghReply{err: armNotMergeable, exit: 1}, ghReply{out: viewNeither}, ghReply{}, ghReply{out: viewArmed})
	got, err := AutoMergePR(autoMergeOpts, 12, "merge")
	if err != nil || got != (AutoMergeResult{AutoEnabled: true}) {
		t.Fatalf("result = %+v, %v; want AutoEnabled after a retry", got, err)
	}
	if n := armCount(*calls); n != 2 {
		t.Errorf("%d arm call(s), want 2", n)
	}
}

// TestArmCallTimesOut: a gh that never answers fails the arm instead of
// hanging it.
func TestArmCallTimesOut(t *testing.T) {
	armFastClock(t, 6, 90*time.Second)
	armTimeout = 200 * time.Millisecond
	scriptGh(t, ghReply{sleep: 5})
	start := time.Now()
	_, err := AutoMergePR(autoMergeOpts, 12, "merge")
	if err == nil || !strings.Contains(err.Error(), "no answer within") {
		t.Errorf("err = %v, want a timeout", err)
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Errorf("a hung gh held the arm for %v", el)
	}
}

// TestArmViewIgnoresStderrBanner (c-1): the view's answer decodes with gh
// 2.105's preview banner on stderr beside it.
func TestArmViewIgnoresStderrBanner(t *testing.T) {
	scriptGh(t, ghReply{}, ghReply{out: viewArmed, err: ghrunBanner})
	got, err := AutoMergePR(autoMergeOpts, 12, "merge")
	if err != nil || got != (AutoMergeResult{AutoEnabled: true}) {
		t.Errorf("result = %+v, %v; want AutoEnabled", got, err)
	}
}

// TestArmStopsOnAClosedPR: a PR that reads CLOSED can never become
// mergeable — the retry ends at once, with no sleep.
func TestArmStopsOnAClosedPR(t *testing.T) {
	slept := armFastClock(t, 6, 90*time.Second)
	calls := scriptGh(t, ghReply{out: armNotMergeable, exit: 1}, ghReply{out: `{"autoMergeRequest":null,"state":"CLOSED"}`})
	_, err := AutoMergePR(autoMergeOpts, 12, "merge")
	if err == nil || !strings.Contains(err.Error(), "closed") || errors.Is(err, ErrArmNotMergeable) {
		t.Errorf("err = %v, want the closed PR named", err)
	}
	if armCount(*calls) != 1 || len(*slept) != 0 {
		t.Errorf("%d arm call(s), %d sleep(s); want 1 and 0", armCount(*calls), len(*slept))
	}
}

// TestArmSaysWhenTheViewFails: a view that fails between tries is said on
// stderr, not swallowed, and the arm is still retried.
func TestArmSaysWhenTheViewFails(t *testing.T) {
	armFastClock(t, 6, 90*time.Second)
	calls, stderr := scriptGhStderr(t, ghReply{out: armNotMergeable, exit: 1}, ghReply{out: "not json"}, ghReply{}, ghReply{out: viewArmed})
	got, err := AutoMergePR(autoMergeOpts, 12, "merge")
	if err != nil || got != (AutoMergeResult{AutoEnabled: true}) {
		t.Fatalf("result = %+v, %v; want AutoEnabled after the retry", got, err)
	}
	if !strings.Contains(stderr.String(), "could not read PR #12 between tries") {
		t.Errorf("stderr = %q, want the failed view said", stderr.String())
	}
	if armCount(*calls) != 2 {
		t.Errorf("%d arm call(s), want 2", armCount(*calls))
	}
}

// TestArmBackoff: the wait doubles from 5s and is capped at 30s — the step
// that would be 40s, and an attempt whose shift overflows, both wait 30s.
func TestArmBackoff(t *testing.T) {
	for _, tc := range []struct {
		attempt int
		want    time.Duration
	}{
		{1, 5 * time.Second},
		{2, 10 * time.Second},
		{3, 20 * time.Second},
		{4, 30 * time.Second},
		{100, 30 * time.Second},
	} {
		if got := armBackoff(tc.attempt); got != tc.want {
			t.Errorf("armBackoff(%d) = %v, want %v", tc.attempt, got, tc.want)
		}
	}
}
