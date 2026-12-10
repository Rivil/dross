package ship

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Rivil/dross/internal/configenum"
)

// ErrAutoMergeUnavailable is AutoMergePR's answer when GitHub won't merge the
// PR on dross's behalf: auto-merge is switched off for the repo, or the PR was
// mergeable at once and the direct merge was refused. The PR is still open;
// the caller reports its URL and leaves the merge to a human. The wrapped text
// carries gh's reason.
var ErrAutoMergeUnavailable = errors.New("auto-merge unavailable")

// AutoMergeResult is what arming auto-merge achieved.
type AutoMergeResult struct {
	// AutoEnabled: auto-merge is armed; GitHub merges the PR when the base
	// branch's required checks pass.
	AutoEnabled bool
	// Merged: the PR is merged already. Either gh merged it outright, or it
	// was mergeable at once and AutoMergePR merged it directly.
	Merged bool
}

// mergeMethods are the gh pr merge method flags AutoMergePR accepts.
var mergeMethods = map[string]bool{"merge": true, "squash": true, "rebase": true}

// AutoMergePR arms GitHub auto-merge on PR n with method ("merge" or
// "squash"): `gh pr merge --auto --<method> -- <n>`. It never passes --admin,
// so the base branch's ruleset still decides when, and whether, the PR lands.
// When gh succeeds, what it achieved is read back from the PR (see
// autoMergeOutcome), never from gh's prose.
//
// GitHub refuses to arm auto-merge on a PR that is already mergeable ("clean
// status") — on a branch with no required checks, every PR is. Then it merges
// directly with `gh pr merge --<method> -- <n>`, which the server still holds
// to the ruleset. Auto-merge switched off for the repo, or a refused direct
// merge, is ErrAutoMergeUnavailable; any other refusal is a plain error and
// makes no direct-merge attempt.
//
// On azure-devops it arms the chore PR's auto-complete instead
// (adoArmAutoComplete), and only with method "merge": a chore PR lands as a
// merge commit so every local base fast-forwards to it.
func AutoMergePR(opts OpenOpts, n int, method string) (AutoMergeResult, error) {
	switch p := configenum.Normalize(opts.Provider); p {
	case "github":
	case "azure-devops":
		if method != "merge" {
			return AutoMergeResult{}, fmt.Errorf("auto-complete on azure-devops arms a merge commit only; method %q is not offered", method)
		}
		if n <= 0 {
			return AutoMergeResult{}, errors.New("auto-complete needs a PR number")
		}
		return adoArmAutoComplete(opts, n)
	default:
		return AutoMergeResult{}, fmt.Errorf("auto-merge is GitHub and Azure DevOps only; provider is %q", opts.Provider)
	}
	if n <= 0 {
		return AutoMergeResult{}, errors.New("auto-merge needs a PR number")
	}
	if !mergeMethods[method] {
		return AutoMergeResult{}, fmt.Errorf("auto-merge: unknown merge method %q (want merge, squash or rebase)", method)
	}
	pr := strconv.Itoa(n)
	what := fmt.Sprintf("gh pr merge --auto #%d", n)

	// GitHub answers "Pull Request is not mergeable" while it is still
	// computing a fresh PR's mergeability — right after the push that opened
	// it — so that one refusal is retried, bounded by armAttempts and
	// armMaxWait (c-2, c-9). Between tries the PR itself is asked: it may have
	// merged, or been armed, under the refusal.
	waited := time.Duration(0)
	for attempt := 1; ; attempt++ {
		// Flags ahead of the separator, the PR number behind it: cobra's `--`
		// ends flag parsing, so a flag after it would become a positional.
		_, said, err := armGH(what, "pr", "merge", "--auto", "--"+method, "--", pr)
		if err == nil {
			return autoMergeOutcome(n, what)
		}
		if said == nil {
			return AutoMergeResult{}, err // screened out, or gh never answered
		}
		text := string(said)
		switch {
		case mentions(text, "clean status"):
			return mergeDirectly(n, method)
		case mentions(text, "auto merge is not allowed", "auto-merge is not allowed"):
			return AutoMergeResult{}, ghUnavailable(what, said, "auto-merge is not allowed for this repository — turn on its allow_auto_merge setting (`dross protect --apply` does)")
		case !mentions(text, "not mergeable"):
			return AutoMergeResult{}, ghFailed(what, errors.Unwrap(err), said)
		}
		// Ask the PR. Merged or armed under the refusal ends the retry; a
		// closed PR can never become mergeable, so it ends it too. "Neither
		// yet" is the expected answer and retries quietly. Any other failure
		// to read the PR (a view that timed out, or that gh refused) is said
		// on stderr — ghFailed has already printed gh's own words when there
		// were any — and the arm is retried: the view is the side question,
		// the arm is what this loop is for.
		res, verr := autoMergeOutcome(n, what)
		switch {
		case verr == nil:
			return res, nil
		case errors.Is(verr, errPRClosed):
			return AutoMergeResult{}, verr
		case !errors.Is(verr, errPRNeither):
			fmt.Fprintf(ghStderr, "%s: could not read PR #%d between tries (%v); trying the arm again\n", what, n, verr)
		}
		if attempt >= armAttempts {
			_ = ghFailed(what, err, said) // gh's last refusal, on stderr where the user looks; the error below is the verdict
			return AutoMergeResult{}, &ArmNotMergeableError{PR: n, Attempts: attempt}
		}
		d := armBackoff(attempt)
		if waited+d > armMaxWait {
			d = armMaxWait - waited
		}
		if d > 0 {
			armSleep(d)
			waited += d
		}
	}
}

// The bound on the not-mergeable retry: at most armAttempts arm calls, and
// never more than armMaxWait spent sleeping between them. Variables so a test
// can shorten them; armSleep is the clock seam.
var (
	armAttempts = 6
	armMaxWait  = 90 * time.Second
	armSleep    = time.Sleep
	// armTimeout bounds each gh call the arm makes — the arm, the view and the
	// direct merge — so a gh that never answers fails the arm instead of
	// hanging `phase complete`.
	armTimeout = 60 * time.Second
)

// armBackoff is the wait before arm attempt+1: 5s, doubling, capped at 30s.
func armBackoff(attempt int) time.Duration {
	d := 5 * time.Second << (attempt - 1)
	if d > 30*time.Second || d <= 0 {
		d = 30 * time.Second
	}
	return d
}

// ErrArmNotMergeable is what an *ArmNotMergeableError unwraps to: GitHub still
// answered "not mergeable" once the arm retry was spent. It is not
// ErrAutoMergeUnavailable — the PR may well become mergeable, and nothing says
// auto-merge is off — so a caller must never fold it into "merge it by hand".
var ErrArmNotMergeable = errors.New("PR still not mergeable")

// ArmNotMergeableError is the exhausted arm retry: which PR, after how many
// tries. It carries numbers only, never gh's text — gh's words went to
// stderr, and an error can reach telemetry or a persisted record.
type ArmNotMergeableError struct {
	PR       int
	Attempts int
}

func (e *ArmNotMergeableError) Error() string {
	return fmt.Sprintf("PR #%d is still not mergeable after %d tries", e.PR, e.Attempts)
}

func (e *ArmNotMergeableError) Unwrap() error { return ErrArmNotMergeable }

// armGH runs one gh call of the arm path: stdout and stderr apart, like
// ghOutput, but quiet and bounded by armTimeout. Quiet, because the arm path
// decides what reaches the user: GitHub's "clean status" refusal precedes a
// direct merge that succeeds, and printing it would read as a failure. said is
// gh's words — stderr, then stdout — when gh ran and failed, nil when it never
// ran or never answered; the error never carries them.
func armGH(what string, args ...string) (stdout, said []byte, err error) {
	cmd, err := screenedGH(args...)
	if err != nil {
		return nil, nil, err
	}
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	// A killed gh can leave a child holding its pipes; WaitDelay bounds how
	// long Wait then blocks on them.
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", what, err)
	}
	var timedOut atomic.Bool
	timer := time.AfterFunc(armTimeout, func() {
		timedOut.Store(true)
		_ = cmd.Process.Kill() // the Wait below reports the outcome
	})
	runErr := cmd.Wait()
	timer.Stop()
	// runErr nil means gh answered in full, even if the timer fired in the
	// instant after it returned.
	if runErr != nil && timedOut.Load() {
		return nil, nil, fmt.Errorf("%s: gh gave no answer within %s", what, armTimeout)
	}
	if runErr != nil {
		said = append([]byte(nil), bytes.TrimRight(errOut.Bytes(), "\n")...)
		if len(said) > 0 && out.Len() > 0 {
			said = append(said, '\n')
		}
		said = append(said, out.Bytes()...)
		return nil, said, fmt.Errorf("%s: %w", what, runErr)
	}
	return out.Bytes(), nil, nil
}

// autoMergeOutcome reads what a successful `gh pr merge --auto` did from the
// PR itself. gh prints its "will be automatically merged" line only on a
// terminal; under dross its stdout is a pipe, so a successful arm exits 0
// having printed nothing (seen live on chore PR #140). The exit status says gh
// succeeded; the PR says at what. It is also how the not-mergeable retry
// learns the PR merged or was armed under the refusal.
func autoMergeOutcome(n int, what string) (AutoMergeResult, error) {
	view := fmt.Sprintf("gh pr view #%d", n)
	// Flags ahead of the separator, the PR number behind it, as in
	// gitHubPRStatus. stdout alone is decoded: gh 2.105 prints a preview
	// banner on stderr beside a perfectly good answer (c-1).
	out, said, err := armGH(view, "pr", "view", "--json", "state,autoMergeRequest", "--", strconv.Itoa(n))
	if err != nil {
		if said != nil {
			return AutoMergeResult{}, ghFailed(view, errors.Unwrap(err), said)
		}
		return AutoMergeResult{}, err
	}
	var pr struct {
		State            string    `json:"state"`
		AutoMergeRequest *struct{} `json:"autoMergeRequest"`
	}
	if err := json.Unmarshal(out, &pr); err != nil {
		return AutoMergeResult{}, ghUnparseable("parse "+view, out)
	}
	switch {
	case strings.EqualFold(pr.State, "MERGED"):
		return AutoMergeResult{Merged: true}, nil
	case pr.AutoMergeRequest != nil:
		return AutoMergeResult{AutoEnabled: true}, nil
	case strings.EqualFold(pr.State, "CLOSED"):
		return AutoMergeResult{}, fmt.Errorf("%w: PR #%d is closed, so it can be neither armed nor merged", errPRClosed, n)
	}
	return AutoMergeResult{}, fmt.Errorf("%w: %s exited 0, but PR #%d is neither merged nor armed for auto-merge", errPRNeither, what, n)
}

// What autoMergeOutcome read when the PR is open and unarmed, or closed: the
// not-mergeable retry tells "not yet" from "never" by them.
var (
	errPRNeither = errors.New("PR not armed")
	errPRClosed  = errors.New("PR closed")
)

// mergeDirectly merges PR n now. Only reached when GitHub said the PR is
// already mergeable, so the ruleset has nothing left to wait for; the server
// still checks it.
func mergeDirectly(n int, method string) (AutoMergeResult, error) {
	what := fmt.Sprintf("gh pr merge #%d", n)
	if _, said, err := armGH(what, "pr", "merge", "--"+method, "--", strconv.Itoa(n)); err != nil {
		if said == nil {
			return AutoMergeResult{}, err
		}
		return AutoMergeResult{}, ghUnavailable(what, said,
			fmt.Sprintf("PR #%d was mergeable at once, but GitHub refused the direct merge", n))
	}
	return AutoMergeResult{Merged: true}, nil
}

// ghUnavailable reports a refusal the way ghFailed reports a failure — gh's
// own words on stderr, where the user is already looking — and returns
// ErrAutoMergeUnavailable with fixed prose saying why. gh's output never
// rides the error: it can carry an API response body.
func ghUnavailable(what string, out []byte, why string) error {
	if len(out) > 0 {
		fmt.Fprintf(ghStderr, "%s: gh said:\n%s\n", what, bytes.TrimRight(out, "\n"))
	}
	return fmt.Errorf("%w: %s", ErrAutoMergeUnavailable, why)
}

// mentions reports whether text contains any of phrases (lower-case),
// ignoring case.
func mentions(text string, phrases ...string) bool {
	lower := strings.ToLower(text)
	for _, p := range phrases {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

// AutoMergePRFunc is the overridable seam cmd-package callers use, and
// cmd-package tests stub, to arm auto-merge without gh or a network — the
// unexported ghCommand seam is unreachable from package cmd.
var AutoMergePRFunc = AutoMergePR
