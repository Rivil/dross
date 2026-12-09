package ship

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// adoptRestStub is a REST forge answering by "METHOD path-suffix" route and
// logging every request with its decoded JSON body. An unrouted request is
// answered 404 and fails the test.
type adoptRestStub struct {
	mu     sync.Mutex
	routes map[string]adoptRestReply
	once   map[string]adoptRestReply // answered once, before routes
	reqs   []adoptRestReq
	bad    []string
}

type adoptRestReply struct {
	status int
	body   string
}

type adoptRestReq struct {
	method, path string
	body         map[string]any
}

func (s *adoptRestStub) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := r.URL.EscapedPath()
	req := adoptRestReq{method: r.Method, path: path}
	if raw, err := io.ReadAll(r.Body); err != nil {
		s.bad = append(s.bad, fmt.Sprintf("read %s %s: %v", r.Method, path, err))
	} else if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req.body); err != nil {
			s.bad = append(s.bad, fmt.Sprintf("%s %s: body is not a JSON object: %v", r.Method, path, err))
		}
	}
	s.reqs = append(s.reqs, req)
	for route, reply := range s.once {
		method, suffix, _ := strings.Cut(route, " ")
		if method == r.Method && strings.HasSuffix(path, suffix) {
			delete(s.once, route)
			w.WriteHeader(reply.status)
			if _, err := w.Write([]byte(reply.body)); err != nil {
				s.bad = append(s.bad, fmt.Sprintf("write reply: %v", err))
			}
			return
		}
	}
	for route, reply := range s.routes {
		method, suffix, _ := strings.Cut(route, " ")
		if method == r.Method && strings.HasSuffix(path, suffix) {
			w.WriteHeader(reply.status)
			if _, err := w.Write([]byte(reply.body)); err != nil {
				s.bad = append(s.bad, fmt.Sprintf("write reply: %v", err))
			}
			return
		}
	}
	s.bad = append(s.bad, "unrouted "+r.Method+" "+path)
	http.Error(w, "unrouted", http.StatusNotFound)
}

// sent is every request with method whose path ends in suffix.
func (s *adoptRestStub) sent(method, suffix string) []adoptRestReq {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []adoptRestReq
	for _, r := range s.reqs {
		if r.method == method && strings.HasSuffix(r.path, suffix) {
			out = append(out, r)
		}
	}
	return out
}

// update is the one update request the adoption sent.
func (s *adoptRestStub) update(t *testing.T, method, suffix string) map[string]any {
	t.Helper()
	got := s.sent(method, suffix)
	if len(got) != 1 {
		t.Fatalf("%d %s …%s request(s), want 1", len(got), method, suffix)
	}
	return got[0].body
}

func adoptRestServer(t *testing.T, routes map[string]adoptRestReply) (*adoptRestStub, *httptest.Server) {
	t.Helper()
	s := &adoptRestStub{routes: routes, once: map[string]adoptRestReply{}}
	srv := httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(func() {
		srv.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, b := range s.bad {
			t.Errorf("adopt stub: %s", b)
		}
	})
	return s, srv
}

const (
	adoptRestTitle = "phase x: generated"
	adoptRestBody  = "the generated body"
)

// adoptRestOpts sets ship's generated title and body, draft and reviewers on
// a provider's base opts.
func adoptRestOpts(base OpenOpts, draft bool, reviewers []string) OpenOpts {
	base.Title, base.Body, base.Draft, base.Reviewers = adoptRestTitle, adoptRestBody, draft, reviewers
	return base
}

// adoptAssertBody fails unless field carries ship's generated body — red if
// the placeholder survives.
func adoptAssertBody(t *testing.T, body map[string]any, field string) {
	t.Helper()
	if body[field] != adoptRestBody {
		t.Errorf("%s = %v, want the generated body", field, body[field])
	}
}

func adoptMustAdopt(t *testing.T, opts OpenOpts) AdoptResult {
	t.Helper()
	res, err := AdoptPR(opts, 7)
	if errors.Is(err, ErrAdoptUnsupported) {
		t.Fatalf("%s: AdoptPR answered ErrAdoptUnsupported", opts.Provider)
	}
	if err != nil {
		t.Fatalf("%s: AdoptPR: %v", opts.Provider, err)
	}
	return res
}

// --- GitLab ---

func adoptGitLabStub(t *testing.T, draft bool) (*adoptRestStub, OpenOpts) {
	s, srv := adoptRestServer(t, map[string]adoptRestReply{
		"GET /merge_requests/7": {200, fmt.Sprintf(`{"iid":7,"draft":%t,"title":"Draft: placeholder","description":"placeholder"}`, draft)},
		"PUT /merge_requests/7": {200, `{"iid":7}`},
		"GET /users":            {200, `[{"id":42}]`},
	})
	return s, gitlabOpts(t, srv.URL)
}

// TestAdoptGitLabTitles: a draft MR is marked ready by the bare generated
// title, kept a draft by "Draft: <generated>", and a ready MR is never
// re-drafted.
func TestAdoptGitLabTitles(t *testing.T) {
	for _, tc := range []struct {
		name             string
		mrDraft, shipDft bool
		want             string
		marked           bool
	}{
		{"draft MR, ship ready", true, false, adoptRestTitle, true},
		{"draft MR, ship --draft", true, true, "Draft: " + adoptRestTitle, false},
		{"ready MR, ship --draft", false, true, adoptRestTitle, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, base := adoptGitLabStub(t, tc.mrDraft)
			res := adoptMustAdopt(t, adoptRestOpts(base, tc.shipDft, nil))
			put := s.update(t, "PUT", "/merge_requests/7")
			if put["title"] != tc.want {
				t.Errorf("title = %v, want %q", put["title"], tc.want)
			}
			adoptAssertBody(t, put, "description")
			if res.MarkedReady != tc.marked {
				t.Errorf("MarkedReady = %v, want %v", res.MarkedReady, tc.marked)
			}
		})
	}
}

// TestAdoptGitLabReviewers: no reviewers (ship --auto) sends no reviewer_ids
// key, so a human's reviewers survive; configured reviewers are sent.
func TestAdoptGitLabReviewers(t *testing.T) {
	t.Run("nil", func(t *testing.T) {
		s, base := adoptGitLabStub(t, false)
		adoptMustAdopt(t, adoptRestOpts(base, false, nil))
		if _, ok := s.update(t, "PUT", "/merge_requests/7")["reviewer_ids"]; ok {
			t.Error("the PUT carries reviewer_ids with no reviewers configured")
		}
	})
	t.Run("configured", func(t *testing.T) {
		s, base := adoptGitLabStub(t, false)
		adoptMustAdopt(t, adoptRestOpts(base, false, []string{"alice"}))
		ids, ok := s.update(t, "PUT", "/merge_requests/7")["reviewer_ids"].([]any)
		if !ok || len(ids) != 1 || ids[0] != float64(42) {
			t.Errorf("reviewer_ids = %v, want [42]", ids)
		}
	})
}

// TestAdoptGitLabUnresolvedReviewerWarns: a username GitLab does not know is
// a warning, never a silent drop, and is not reported as requested.
func TestAdoptGitLabUnresolvedReviewerWarns(t *testing.T) {
	s, base := adoptGitLabStub(t, false)
	s.routes["GET /users"] = adoptRestReply{200, `[]`}
	res := adoptMustAdopt(t, adoptRestOpts(base, false, []string{"ghost"}))
	if res.Warning == "" || res.Reviewers != nil {
		t.Errorf("result = %+v, want a warning and no reviewers reported", res)
	}
	if _, ok := s.update(t, "PUT", "/merge_requests/7")["reviewer_ids"]; ok {
		t.Error("the PUT carries reviewer_ids though no reviewer resolved")
	}
}

// --- Forgejo / Gitea ---

func adoptForgejoStub(t *testing.T, provider, title string) (*adoptRestStub, OpenOpts) {
	s, srv := adoptRestServer(t, map[string]adoptRestReply{
		"GET /pulls/7":                      {200, fmt.Sprintf(`{"number":7,"title":%q,"body":"placeholder"}`, title)},
		"PATCH /pulls/7":                    {200, `{"number":7}`},
		"POST /pulls/7/requested_reviewers": {201, `[]`},
	})
	return s, forgejoOpts(t, provider, srv.URL)
}

// TestAdoptForgejoStripsTheWIPPrefix: a "WIP: x" PR is marked ready by a
// PATCH of the bare generated title, the body replaced.
func TestAdoptForgejoStripsTheWIPPrefix(t *testing.T) {
	for _, provider := range []string{"forgejo", "gitea"} {
		t.Run(provider, func(t *testing.T) {
			s, base := adoptForgejoStub(t, provider, "WIP: x")
			res := adoptMustAdopt(t, adoptRestOpts(base, false, nil))
			patch := s.update(t, "PATCH", "/pulls/7")
			if patch["title"] != adoptRestTitle {
				t.Errorf("title = %v, want %q with no prefix", patch["title"], adoptRestTitle)
			}
			adoptAssertBody(t, patch, "body")
			if !res.MarkedReady {
				t.Error("MarkedReady = false for a WIP PR the ship marks ready")
			}
		})
	}
}

// TestAdoptForgejoReviewers: reviewers go on requested_reviewers, which adds;
// none configured sends no request.
func TestAdoptForgejoReviewers(t *testing.T) {
	s, base := adoptForgejoStub(t, "forgejo", "x")
	adoptMustAdopt(t, adoptRestOpts(base, false, nil))
	if got := s.sent("POST", "/requested_reviewers"); len(got) != 0 {
		t.Errorf("requested_reviewers sent with no reviewers: %v", got)
	}
	s, base = adoptForgejoStub(t, "forgejo", "x")
	adoptMustAdopt(t, adoptRestOpts(base, false, []string{"alice"}))
	if got := s.sent("POST", "/requested_reviewers"); len(got) != 1 {
		t.Errorf("requested_reviewers requests = %v, want one", got)
	}
}

// --- Bitbucket ---

func adoptBitbucketStub(t *testing.T, draft bool) (*adoptRestStub, OpenOpts) {
	s, srv := adoptRestServer(t, map[string]adoptRestReply{
		"GET /pullrequests/7": {200, fmt.Sprintf(`{"id":7,"draft":%t}`, draft)},
		"PUT /pullrequests/7": {200, `{"id":7}`},
	})
	return s, bbOpts(t, srv.URL)
}

// TestAdoptBitbucketDraft: a draft PR the ship marks ready gets draft:false;
// a ready PR under --draft gets no draft key at all — never draft:true.
func TestAdoptBitbucketDraft(t *testing.T) {
	t.Run("draft PR, ship ready", func(t *testing.T) {
		s, base := adoptBitbucketStub(t, true)
		res := adoptMustAdopt(t, adoptRestOpts(base, false, nil))
		put := s.update(t, "PUT", "/pullrequests/7")
		if v, ok := put["draft"]; !ok || v != false {
			t.Errorf("draft = %v (present %v), want false", v, ok)
		}
		adoptAssertBody(t, put, "description")
		if put["title"] != adoptRestTitle || !res.MarkedReady {
			t.Errorf("title %v, MarkedReady %v; want the generated title, marked ready", put["title"], res.MarkedReady)
		}
	})
	t.Run("ready PR, ship --draft", func(t *testing.T) {
		s, base := adoptBitbucketStub(t, false)
		adoptMustAdopt(t, adoptRestOpts(base, true, nil))
		if v, ok := s.update(t, "PUT", "/pullrequests/7")["draft"]; ok {
			t.Errorf("draft = %v sent under --draft, want no key", v)
		}
	})
}

// TestAdoptBitbucketReviewers: no reviewers sends no reviewers key; a
// configured one is sent.
func TestAdoptBitbucketReviewers(t *testing.T) {
	s, base := adoptBitbucketStub(t, false)
	adoptMustAdopt(t, adoptRestOpts(base, false, nil))
	if _, ok := s.update(t, "PUT", "/pullrequests/7")["reviewers"]; ok {
		t.Error("the PUT carries reviewers with none configured")
	}
	s, base = adoptBitbucketStub(t, false)
	adoptMustAdopt(t, adoptRestOpts(base, false, []string{"{u-1}"}))
	if refs, ok := s.update(t, "PUT", "/pullrequests/7")["reviewers"].([]any); !ok || len(refs) != 1 {
		t.Errorf("reviewers = %v, want one ref", refs)
	}
}

// TestAdoptBitbucketRefusedReviewerWarns: a 400 with reviewers aboard puts
// the title and description on without them, with a warning.
func TestAdoptBitbucketRefusedReviewerWarns(t *testing.T) {
	s, base := adoptBitbucketStub(t, false)
	s.once["PUT /pullrequests/7"] = adoptRestReply{400, `{"error":{"message":"reviewer not found"}}`}
	res := adoptMustAdopt(t, adoptRestOpts(base, false, []string{"{ghost}"}))
	puts := s.sent("PUT", "/pullrequests/7")
	if len(puts) != 2 {
		t.Fatalf("%d PUT(s), want the refused one and a reviewer-less retry", len(puts))
	}
	if _, ok := puts[1].body["reviewers"]; ok {
		t.Error("the retry still carries reviewers")
	}
	adoptAssertBody(t, puts[1].body, "description")
	if !strings.Contains(res.Warning, "reviewer not found") || res.Reviewers != nil {
		t.Errorf("result = %+v, want a warning carrying Bitbucket's reason and no reviewers", res)
	}
}

// TestAdoptBitbucketUpdateFailure: a non-400 refusal is an error naming the
// update, with no retry.
func TestAdoptBitbucketUpdateFailure(t *testing.T) {
	s, base := adoptBitbucketStub(t, false)
	s.routes["PUT /pullrequests/7"] = adoptRestReply{403, `{"error":{"message":"forbidden"}}`}
	_, err := AdoptPR(adoptRestOpts(base, false, []string{"{u-1}"}), 7)
	if err == nil || !strings.Contains(err.Error(), "update PR #7") {
		t.Errorf("err = %v, want the failed update named", err)
	}
	if n := len(s.sent("PUT", "/pullrequests/7")); n != 1 {
		t.Errorf("%d PUT(s) after a 403, want 1", n)
	}
}

// --- Azure DevOps ---

const (
	adoptADOGood = "11111111-2222-3333-4444-555555555555"
	adoptADOBad  = "99999999-8888-7777-6666-555555555555"
)

func adoptADOStub(t *testing.T, draft bool) (*adoptRestStub, OpenOpts) {
	t.Setenv(adoTestEnv, adoTestTok)
	s, srv := adoptRestServer(t, map[string]adoptRestReply{
		"GET /pullrequests/7":                           {200, fmt.Sprintf(`{"pullRequestId":7,"isDraft":%t}`, draft)},
		"PATCH /pullrequests/7":                         {200, `{"pullRequestId":7}`},
		"PUT /pullRequests/7/reviewers/" + adoptADOGood: {200, `{}`},
		"PUT /pullRequests/7/reviewers/" + adoptADOBad:  {400, `{"message":"not a valid reviewer"}`},
	})
	opts := adoTestOpts(srv)
	opts.Provider = "azure-devops"
	return s, opts
}

// TestAdoptAzureDevOpsDraft: ship ready sends isDraft:false; --draft sends no
// isDraft field.
func TestAdoptAzureDevOpsDraft(t *testing.T) {
	s, base := adoptADOStub(t, true)
	res := adoptMustAdopt(t, adoptRestOpts(base, false, nil))
	patch := s.update(t, "PATCH", "/pullrequests/7")
	if v, ok := patch["isDraft"]; !ok || v != false {
		t.Errorf("isDraft = %v (present %v), want false", v, ok)
	}
	adoptAssertBody(t, patch, "description")
	if patch["title"] != adoptRestTitle || !res.MarkedReady {
		t.Errorf("title %v, MarkedReady %v; want the generated title, marked ready", patch["title"], res.MarkedReady)
	}

	s, base = adoptADOStub(t, true)
	adoptMustAdopt(t, adoptRestOpts(base, true, nil))
	if v, ok := s.update(t, "PATCH", "/pullrequests/7")["isDraft"]; ok {
		t.Errorf("isDraft = %v sent under --draft, want no field", v)
	}
}

// TestAdoptAzureDevOpsReviewerFailureContinues: the second reviewer's PUT is
// sent though the first is refused, and the warning names the refused one.
func TestAdoptAzureDevOpsReviewerFailureContinues(t *testing.T) {
	s, base := adoptADOStub(t, false)
	res := adoptMustAdopt(t, adoptRestOpts(base, false, []string{adoptADOBad, adoptADOGood}))
	if got := s.sent("PUT", "/reviewers/"+adoptADOGood); len(got) != 1 {
		t.Errorf("the second reviewer's PUT was not sent after the first failed: %v", s.reqs)
	}
	if !strings.Contains(res.Warning, adoptADOBad) || strings.Contains(res.Warning, adoptADOGood) {
		t.Errorf("warning = %q, want it to name only the refused reviewer", res.Warning)
	}
	if len(res.Reviewers) != 1 || res.Reviewers[0] != adoptADOGood {
		t.Errorf("Reviewers = %v, want only the added one", res.Reviewers)
	}
}

// TestAdoptGitLabReviewerLookupFailureWarns: a user lookup GitLab refuses is
// a warning saying the reviewers could not be looked up — not that they
// matched no user — while the title and description still go on, with no
// reviewer_ids and no reviewers reported.
func TestAdoptGitLabReviewerLookupFailureWarns(t *testing.T) {
	s, base := adoptGitLabStub(t, false)
	s.routes["GET /users"] = adoptRestReply{403, `{"message":"403 Forbidden"}`}
	res := adoptMustAdopt(t, adoptRestOpts(base, false, []string{"alice"}))
	if !strings.Contains(res.Warning, "reviewers could not be looked up") || !strings.Contains(res.Warning, "title and description") {
		t.Errorf("warning = %q, want it to say the reviewers could not be looked up while the title and description went on", res.Warning)
	}
	if res.Reviewers != nil || !res.BodyReplaced {
		t.Errorf("result = %+v, want the body replaced and no reviewers reported", res)
	}
	put := s.update(t, "PUT", "/merge_requests/7")
	if put["title"] != adoptRestTitle {
		t.Errorf("title = %v, want %q", put["title"], adoptRestTitle)
	}
	adoptAssertBody(t, put, "description")
	if _, ok := put["reviewer_ids"]; ok {
		t.Error("the PUT carries reviewer_ids though the lookup failed")
	}
}
