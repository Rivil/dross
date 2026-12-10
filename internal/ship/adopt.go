package ship

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/Rivil/dross/internal/configenum"
	"github.com/Rivil/dross/internal/secretscan"
)

// ErrAdoptUnsupported is the answer for a ship provider whose adoption is not
// wired. Every provider in configenum.ShipProviders is wired today; the
// sentinel stays as the contract a new provider lands under. Ship narrates
// the skip and keeps the PR as it found it: an unwired backend is a supported
// shape, not a failure.
var ErrAdoptUnsupported = errors.New("adopting an open PR is not supported for this provider")

// errAdoptNeedsNumber is AdoptPR's answer to a PR number it cannot address.
var errAdoptNeedsNumber = errors.New("adopt needs a PR number")

// AdoptResult is what adopting an open PR did to it.
type AdoptResult struct {
	// BodyReplaced: the PR's title and body are now ship's generated ones.
	BodyReplaced bool
	// MarkedReady: the PR was a draft and is now ready for review.
	MarkedReady bool
	// Reviewers are the reviewers requested on it.
	Reviewers []string
	// Warning, when set, is a non-fatal shortfall: the title and body went
	// on, but the reviewers could not be requested.
	Warning string
}

// AdoptPR brings an already-open PR n — one ship found by its head branch but
// has no record of — to the state a PR ship opened is in (c-4): opts.Title and
// opts.Body applied (locked adopt_body: overwritten, as if ship had opened
// it), a draft marked ready unless opts.Draft, and opts.Reviewers requested.
// It never re-drafts a PR that is ready.
func AdoptPR(opts OpenOpts, n int) (AdoptResult, error) {
	if n <= 0 {
		return AdoptResult{}, errAdoptNeedsNumber
	}
	switch configenum.Normalize(opts.Provider) {
	case "github":
		return adoptGitHubPR(opts, n)
	case "forgejo", "gitea":
		return adoptForgejoPR(opts, n)
	case "gitlab":
		return adoptGitLabMR(opts, n)
	case "bitbucket":
		return adoptBitbucketPR(opts, n)
	case "azure-devops":
		return adoptAzureDevOpsPR(opts, n)
	default:
		// Not ErrAdoptUnsupported: that names a provider ship knows but
		// cannot adopt on, which ship narrates as a skip. A provider ship
		// does not know at all is a config error, as it is to OpenPR.
		return AdoptResult{}, fmt.Errorf("unsupported provider %q (expected %s)", opts.Provider, configenum.ShipProviders.List())
	}
}

// AdoptPRFunc is the overridable seam cmd-package callers use, and
// cmd-package tests stub, to adopt a PR without gh or a network. Production
// code calls AdoptPRFunc, not AdoptPR.
var AdoptPRFunc = AdoptPR

// adoptGitHubPR adopts PR n through gh: read whether it is a draft, edit its
// title, body and reviewers, then mark it ready if it is a draft and the ship
// is not.
func adoptGitHubPR(opts OpenOpts, n int) (AdoptResult, error) {
	pr := strconv.Itoa(n)
	// The title, body and reviewers each sit in the value slot of their own
	// flag — a title of "--json" is a title — and the PR number behind `--`,
	// as gitHubPRStatus places it.
	edit := []string{"pr", "edit", "--title", opts.Title, "--body", opts.Body}
	for _, r := range opts.Reviewers {
		edit = append(edit, "--add-reviewer", r)
	}
	edit = append(edit, "--", pr)
	// Screened before ANY spawn, the view included: a body carrying a
	// credential refuses the whole adoption, not just the edit after a read.
	if err := secretscan.ScanArgv("gh", edit); err != nil {
		return AdoptResult{}, err
	}

	view := fmt.Sprintf("gh pr view #%d", n)
	out, err := ghOutput(view, "pr", "view", "--json", "isDraft", "--", pr)
	if err != nil {
		return AdoptResult{}, err
	}
	var state struct {
		IsDraft bool `json:"isDraft"`
	}
	if err := json.Unmarshal(out, &state); err != nil {
		return AdoptResult{}, ghUnparseable("parse "+view, out)
	}

	what := fmt.Sprintf("gh pr edit #%d", n)
	res := AdoptResult{BodyReplaced: true, Reviewers: opts.Reviewers}
	if _, err := ghOutput(what, edit...); err != nil {
		if len(opts.Reviewers) == 0 || !ghRefusedReviewer(err) {
			return AdoptResult{}, err
		}
		// gh refuses the whole edit when one reviewer is refused. The title
		// and body are what adoption is for, so they go on alone, and the
		// reviewers become a warning: gh's words about them are on stderr.
		// Only a refusal that names a reviewer is retried — any other
		// failure is the edit's own and is returned as it is.
		if _, err := ghOutput(what, "pr", "edit", "--title", opts.Title, "--body", opts.Body, "--", pr); err != nil {
			return AdoptResult{}, err
		}
		res.Reviewers = nil
		res.Warning = fmt.Sprintf("PR #%d took the title and body, but the reviewers could not be requested (gh's reason is above)", n)
	}

	if state.IsDraft && !opts.Draft {
		if _, err := ghOutput(fmt.Sprintf("gh pr ready #%d", n), "pr", "ready", "--", pr); err != nil {
			return res, err
		}
		res.MarkedReady = true
	}
	return res, nil
}

// ghRefusedReviewer reports whether a failed gh pr edit failed over a
// reviewer: gh's stderr names one ("could not request reviewer", "Reviews may
// only be requested from collaborators").
func ghRefusedReviewer(err error) bool {
	var ge *ghError
	return errors.As(err, &ge) && bytes.Contains(bytes.ToLower(ge.Stderr), []byte("review"))
}
