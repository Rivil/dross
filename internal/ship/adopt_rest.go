package ship

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Rivil/dross/internal/redact"
	"github.com/Rivil/dross/internal/secretscan"
)

// Adoption on the REST ship providers. Every backend reads the PR's draft
// state first, then writes ship's title and body over it in one update
// (locked adopt_body), under one rule shared with GitHub: never re-draft.
// opts.Draft false marks a draft ready; opts.Draft true leaves the PR's draft
// state as it is — a draft stays a draft, a ready PR stays ready.

// adoptTitle is the title an adoption writes on a forge that marks drafts by
// a title prefix: the generated title, with "Draft: " in front only when the
// PR is a draft and the ship keeps it one.
func adoptTitle(title string, wasDraft, keepDraft bool) string {
	if wasDraft && keepDraft {
		return "Draft: " + title
	}
	return title
}

// forgejoDraftPrefixes are the title prefixes Forgejo and Gitea read as a
// work-in-progress PR (their default [repository.pull-request]
// WORK_IN_PROGRESS_PREFIXES, plus the "Draft:" ship itself writes).
var forgejoDraftPrefixes = []string{"wip:", "[wip]", "draft:", "[draft]"}

func forgejoDraftTitle(title string) bool {
	t := strings.ToLower(strings.TrimSpace(title))
	for _, p := range forgejoDraftPrefixes {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

// forgejoReq is a Forgejo/Gitea REST request of any method with a JSON body:
// screened before encoding, the answer scrubbed where it enters the package,
// as jsonPost and jsonGet do for the two methods they cover. It is a declared
// transport (secretscan.Transports) and a scrubbing helper of the redaction
// gate, beside them.
func forgejoReq(method, endpoint, authEnv, token string, body any) ([]byte, int, error) {
	if err := secretscan.ScanPayload(method+" "+endpoint, body); err != nil {
		return nil, 0, err
	}
	buf := new(bytes.Buffer)
	if err := json.NewEncoder(buf).Encode(body); err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequest(method, endpoint, buf)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "token "+token)
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		// A cut-off answer is not the forge's answer: a truncated body would
		// read as the PR's state, or as the reason it refused.
		return nil, resp.StatusCode, fmt.Errorf("read %s %s answer: %w", method, endpoint, err)
	}
	return []byte(redact.Scrub(string(respBody), authEnv, token)), resp.StatusCode, nil
}

// adoptHTTPErr is a non-2xx answer to an adoption request. snippet is the
// answer's body, already scrubbed by the helper that read it — the caller
// converts it at the call site, where the redaction gate can see its source.
func adoptHTTPErr(what string, status int, snippet string) error {
	return fmt.Errorf("%s: HTTP %d: %s", what, status, snippet)
}

// adoptForgejoPR: GET pulls/{n} for the title's draft prefix, PATCH title and
// body, then POST requested_reviewers — which adds, never replaces, so a
// reviewer a human added stays.
func adoptForgejoPR(opts OpenOpts, n int) (AdoptResult, error) {
	owner, repo, token, err := forgejoTarget(opts)
	if err != nil {
		return AdoptResult{}, err
	}
	endpoint := strings.TrimRight(opts.APIBase, "/") + fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, n)
	rb, status, err := jsonGet(endpoint, opts.AuthEnv, token)
	if err != nil {
		return AdoptResult{}, fmt.Errorf("get PR #%d: %w", n, err)
	}
	if status >= 300 {
		return AdoptResult{}, adoptHTTPErr(fmt.Sprintf("get PR #%d", n), status, string(rb))
	}
	var pr struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(rb, &pr); err != nil {
		return AdoptResult{}, fmt.Errorf("parse PR #%d: %w", n, err)
	}
	wasDraft := forgejoDraftTitle(pr.Title)

	rb, status, err = forgejoReq(http.MethodPatch, endpoint, opts.AuthEnv, token, map[string]any{
		"title": adoptTitle(opts.Title, wasDraft, opts.Draft),
		"body":  opts.Body,
	})
	if err != nil {
		return AdoptResult{}, fmt.Errorf("update PR #%d: %w", n, err)
	}
	if status >= 300 {
		return AdoptResult{}, adoptHTTPErr(fmt.Sprintf("update PR #%d", n), status, string(rb))
	}
	res := AdoptResult{BodyReplaced: true, MarkedReady: wasDraft && !opts.Draft}
	if len(opts.Reviewers) > 0 {
		if _, err := jsonPost(endpoint+"/requested_reviewers", opts.AuthEnv, token, map[string]any{"reviewers": opts.Reviewers}); err != nil {
			res.Warning = fmt.Sprintf("PR #%d took the title and body, but the reviewers could not be requested: %v", n, err)
		} else {
			res.Reviewers = opts.Reviewers
		}
	}
	return res, nil
}

// adoptGitLabMR: GET the MR for its draft flag, then one PUT of title,
// description and — only when reviewers are configured — reviewer_ids. GitLab
// replaces the reviewer list with reviewer_ids, so a ship with no reviewers
// (--auto) sends no key at all and never wipes the ones a human added.
func adoptGitLabMR(opts OpenOpts, n int) (AdoptResult, error) {
	ref, token, err := gitlabTarget(opts)
	if err != nil {
		return AdoptResult{}, err
	}
	endpoint := strings.TrimRight(opts.APIBase, "/") + fmt.Sprintf("/projects/%s/merge_requests/%d", ref, n)
	rb, status, err := gitlabReq(http.MethodGet, endpoint, opts.AuthEnv, opts.AuthScheme, token, nil)
	if err != nil {
		return AdoptResult{}, fmt.Errorf("get MR !%d: %w", n, err)
	}
	if status >= 300 {
		return AdoptResult{}, adoptHTTPErr(fmt.Sprintf("get MR !%d", n), status, string(rb))
	}
	var mr struct {
		Draft          bool `json:"draft"`
		WorkInProgress bool `json:"work_in_progress"`
	}
	if err := json.Unmarshal(rb, &mr); err != nil {
		return AdoptResult{}, fmt.Errorf("parse MR !%d: %w", n, err)
	}
	wasDraft := mr.Draft || mr.WorkInProgress

	res := AdoptResult{BodyReplaced: true, MarkedReady: wasDraft && !opts.Draft}
	body := map[string]any{
		"title":       adoptTitle(opts.Title, wasDraft, opts.Draft),
		"description": opts.Body,
	}
	if len(opts.Reviewers) > 0 {
		ids, err := gitlabReviewerIDs(opts.APIBase, opts.AuthEnv, opts.AuthScheme, token, opts.Reviewers)
		// gitlabReviewerIDs skips a username GitLab does not know, so a
		// short id list is a reviewer that will not be requested — said, not
		// dropped, and never reported as requested.
		switch {
		case err != nil:
			res.Warning = fmt.Sprintf("MR !%d took the title and description, but the reviewers could not be looked up: %v", n, err)
		case len(ids) < len(opts.Reviewers):
			res.Warning = fmt.Sprintf("MR !%d took the title and description, but %d of %d reviewer(s) %v matched no GitLab user", n, len(opts.Reviewers)-len(ids), len(opts.Reviewers), opts.Reviewers)
		default:
			res.Reviewers = opts.Reviewers
		}
		if err == nil && len(ids) > 0 {
			body["reviewer_ids"] = ids
		}
	}
	rb, status, err = gitlabReq(http.MethodPut, endpoint, opts.AuthEnv, opts.AuthScheme, token, body)
	if err != nil {
		return AdoptResult{}, fmt.Errorf("update MR !%d: %w", n, err)
	}
	if status >= 300 {
		return AdoptResult{}, adoptHTTPErr(fmt.Sprintf("update MR !%d", n), status, string(rb))
	}
	return res, nil
}

// adoptBitbucketPR: GET the PR for its draft flag, then one PUT of title,
// description, draft:false when the ship marks it ready (never draft:true),
// and reviewers only when configured — Bitbucket replaces the list too. A 400
// with reviewers aboard is Bitbucket refusing one of them: the update goes
// again without them and the refusal becomes a warning.
func adoptBitbucketPR(opts OpenOpts, n int) (AdoptResult, error) {
	user, token, err := bbCredentials(opts.APIBase, opts.AuthEnv, opts.AuthUser, opts.Hosts)
	if err != nil {
		return AdoptResult{}, err
	}
	workspace, slug, err := bbRepoRef(opts.URL)
	if err != nil {
		return AdoptResult{}, err
	}
	endpoint := strings.TrimRight(opts.APIBase, "/") + fmt.Sprintf("/repositories/%s/%s/pullrequests/%d", workspace, slug, n)
	rb, status, err := bbRequest(http.MethodGet, endpoint, opts.AuthEnv, user, token, nil)
	if err != nil {
		return AdoptResult{}, fmt.Errorf("get PR #%d: %w", n, err)
	}
	if status >= 300 {
		return AdoptResult{}, adoptHTTPErr(fmt.Sprintf("get PR #%d", n), status, string(rb))
	}
	var pr struct {
		Draft bool `json:"draft"`
	}
	if err := json.Unmarshal(rb, &pr); err != nil {
		return AdoptResult{}, fmt.Errorf("parse PR #%d: %w", n, err)
	}

	body := map[string]any{"title": opts.Title, "description": opts.Body}
	if !opts.Draft {
		body["draft"] = false
	}
	res := AdoptResult{BodyReplaced: true, MarkedReady: pr.Draft && !opts.Draft}
	refs := bbReviewerRefs(opts.Reviewers)
	if len(refs) > 0 {
		body["reviewers"] = refs
		res.Reviewers = opts.Reviewers
	}
	rb, status, err = bbRequest(http.MethodPut, endpoint, opts.AuthEnv, user, token, body)
	if err == nil && status == http.StatusBadRequest && len(refs) > 0 {
		refused := string(rb)
		delete(body, "reviewers")
		res.Reviewers = nil
		res.Warning = fmt.Sprintf("PR #%d took the title and description, but Bitbucket refused the reviewers: %s", n, refused)
		rb, status, err = bbRequest(http.MethodPut, endpoint, opts.AuthEnv, user, token, body)
	}
	if err != nil {
		return AdoptResult{}, fmt.Errorf("update PR #%d: %w", n, err)
	}
	if status >= 300 {
		return AdoptResult{}, adoptHTTPErr(fmt.Sprintf("update PR #%d", n), status, string(rb))
	}
	return res, nil
}

// adoptAzureDevOpsPR: GET the PR for isDraft, PATCH title, description and
// isDraft:false when the ship marks it ready (never isDraft:true), then add
// each reviewer on its own PUT — one refused costs neither the update nor the
// reviewers after it, and the warning names every one refused.
func adoptAzureDevOpsPR(opts OpenOpts, n int) (AdoptResult, error) {
	c, err := adoOpenConn(opts)
	if err != nil {
		return AdoptResult{}, err
	}
	endpoint := fmt.Sprintf("%s/pullrequests/%d", c.repoAPI(), n)
	rb, _, err := adoRequest(c, http.MethodGet, endpoint, nil)
	if err != nil {
		return AdoptResult{}, fmt.Errorf("get PR #%d: %w", n, err)
	}
	var pr struct {
		IsDraft bool `json:"isDraft"`
	}
	if err := json.Unmarshal(rb, &pr); err != nil {
		return AdoptResult{}, fmt.Errorf("parse PR #%d: %w", n, err)
	}

	body := map[string]any{"title": opts.Title, "description": adoDescription(opts.Body)}
	if !opts.Draft {
		body["isDraft"] = false
	}
	if _, _, err := adoRequest(c, http.MethodPatch, endpoint, body); err != nil {
		return AdoptResult{}, fmt.Errorf("update PR #%d: %w", n, err)
	}
	res := AdoptResult{BodyReplaced: true, MarkedReady: pr.IsDraft && !opts.Draft}
	var refused []string
	for _, reviewer := range opts.Reviewers {
		reviewer = strings.TrimSpace(reviewer)
		if reviewer == "" {
			continue
		}
		if err := adoAddReviewer(c, opts.Hosts, n, reviewer); err != nil {
			refused = append(refused, fmt.Sprintf("%q (%v)", reviewer, err))
			continue
		}
		res.Reviewers = append(res.Reviewers, reviewer)
	}
	if len(refused) > 0 {
		res.Warning = fmt.Sprintf("PR #%d took the title and description, but %d reviewer(s) could not be added: %s", n, len(refused), strings.Join(refused, "; "))
	}
	return res, nil
}
