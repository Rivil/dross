package forge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// restLabelServer is a forgejo/gitea/gitlab label index split into pages of
// the size the client asks for, answering GET /labels, DELETE /labels/<ref>
// and POST /labels / /issues, and logging every request as "METHOD
// escaped-path". A request it cannot read is answered 400 and recorded in
// bad, which restLabelClient fails the test on.
type restLabelServer struct {
	mu       sync.Mutex
	bad      []string
	labels   []restLabel
	status   map[string]int // escaped DELETE path → status to answer
	requests []string
	nextID   int
}

type restLabel struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

func newRestLabelServer(names ...string) *restLabelServer {
	s := &restLabelServer{status: map[string]int{}, nextID: 1}
	for _, n := range names {
		s.labels = append(s.labels, restLabel{ID: s.nextID, Name: n})
		s.nextID++
	}
	return s
}

func (s *restLabelServer) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := r.URL.EscapedPath()
	s.requests = append(s.requests, r.Method+" "+path)
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/labels"):
		size, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if size == 0 {
			size, _ = strconv.Atoi(r.URL.Query().Get("per_page"))
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if size <= 0 || page <= 0 {
			http.Error(w, "page and size required", http.StatusBadRequest)
			return
		}
		lo, hi := (page-1)*size, page*size
		if lo > len(s.labels) {
			lo = len(s.labels)
		}
		if hi > len(s.labels) {
			hi = len(s.labels)
		}
		s.reply(w, s.labels[lo:hi])
	case r.Method == http.MethodDelete:
		if code := s.status[path]; code != 0 {
			http.Error(w, "scripted", code)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/labels"):
		var in restLabel
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Name == "" {
			s.bad = append(s.bad, fmt.Sprintf("POST %s: unreadable label body (%v)", path, err))
			http.Error(w, "bad label body", http.StatusBadRequest)
			return
		}
		in.ID = s.nextID
		s.nextID++
		s.labels = append(s.labels, in)
		s.reply(w, in)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/issues"):
		s.reply(w, map[string]any{"number": 1, "title": "t", "state": "open"})
	default:
		http.Error(w, "unrouted", http.StatusNotFound)
	}
}

// reply writes v as the JSON answer. A write error can only mean the client
// hung up; the client then sees its own transport error, so there is nothing
// for the stub to add — but it is recorded rather than dropped.
func (s *restLabelServer) reply(w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.bad = append(s.bad, fmt.Sprintf("write reply: %v", err))
	}
}

func (s *restLabelServer) count(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

// restLabelClient points a client of provider at s.
func restLabelClient(t *testing.T, provider string, s *restLabelServer) *Client {
	t.Helper()
	t.Setenv(tokenEnv, "secret")
	srv := httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(func() {
		srv.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, b := range s.bad {
			t.Errorf("label stub: %s", b)
		}
	})
	c, err := New(Config{
		Provider: provider,
		URL:      "https://forge.example/o/r",
		APIBase:  srv.URL,
		AuthEnv:  tokenEnv,
		Hosts:    allowingSelf(srv.URL),
	})
	if err != nil {
		t.Fatalf("New %s: %v", provider, err)
	}
	return c
}

// TestRestListLabelNamesReadsEveryPage: 250 labels on three pages of 100 —
// a match on page 3 is listed.
func TestRestListLabelNamesReadsEveryPage(t *testing.T) {
	names := make([]string, 0, 250)
	for i := 0; i < 249; i++ {
		names = append(names, fmt.Sprintf("area/%03d", i))
	}
	names = append(names, "dross/phase:late")
	s := newRestLabelServer(names...)
	c := restLabelClient(t, "forgejo", s)
	got, err := c.ListLabelNames("dross/phase:")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"dross/phase:late"}) {
		t.Errorf("ListLabelNames = %v, want the page-3 label", got)
	}
	if n := s.count("GET "); n < 3 {
		t.Errorf("%d label page request(s), want every page read", n)
	}
}

// TestRestDeleteLabelPaths: gitea deletes by id; gitlab by name, its "/"
// escaped as %2F — exact paths.
func TestRestDeleteLabelPaths(t *testing.T) {
	t.Run("gitea", func(t *testing.T) {
		s := newRestLabelServer("keep", "dross/phase:x")
		c := restLabelClient(t, "gitea", s)
		deleted, err := c.DeleteLabel("dross/phase:x")
		if err != nil || !deleted {
			t.Fatalf("DeleteLabel = %v, %v; want true", deleted, err)
		}
		if n := s.count("DELETE /repos/o/r/labels/2"); n != 1 || s.requests[len(s.requests)-1] != "DELETE /repos/o/r/labels/2" {
			t.Errorf("requests = %v, want one DELETE /repos/o/r/labels/2", s.requests)
		}
	})
	t.Run("gitlab", func(t *testing.T) {
		s := newRestLabelServer("dross/task:foo/t-1")
		c := restLabelClient(t, "gitlab", s)
		deleted, err := c.DeleteLabel("dross/task:foo/t-1")
		if err != nil || !deleted {
			t.Fatalf("DeleteLabel = %v, %v; want true", deleted, err)
		}
		want := "DELETE /projects/o%2Fr/labels/dross%2Ftask:foo%2Ft-1"
		if n := s.count(want); n != 1 {
			t.Errorf("requests = %v, want exactly %q", s.requests, want)
		}
	})
}

// TestRestDeleteLabelOutcomes: 404 is nothing to delete; 403 is an error
// naming the label; a label not in the index sends no DELETE at all.
func TestRestDeleteLabelOutcomes(t *testing.T) {
	t.Run("404", func(t *testing.T) {
		s := newRestLabelServer("dross/phase:x")
		s.status["/repos/o/r/labels/1"] = http.StatusNotFound
		deleted, err := restLabelClient(t, "forgejo", s).DeleteLabel("dross/phase:x")
		if err != nil || deleted {
			t.Errorf("DeleteLabel = %v, %v; want false, nil", deleted, err)
		}
	})
	t.Run("403", func(t *testing.T) {
		s := newRestLabelServer("dross/phase:x")
		s.status["/repos/o/r/labels/1"] = http.StatusForbidden
		deleted, err := restLabelClient(t, "forgejo", s).DeleteLabel("dross/phase:x")
		if err == nil || deleted || !strings.Contains(err.Error(), `"dross/phase:x"`) {
			t.Errorf("DeleteLabel = %v, %v; want an error naming the label", deleted, err)
		}
	})
	t.Run("absent", func(t *testing.T) {
		s := newRestLabelServer("other")
		deleted, err := restLabelClient(t, "forgejo", s).DeleteLabel("dross/phase:x")
		if err != nil || deleted {
			t.Errorf("DeleteLabel = %v, %v; want false, nil", deleted, err)
		}
		if n := s.count("DELETE "); n != 0 {
			t.Errorf("%d DELETE request(s) for a label not in the index", n)
		}
	})
}

// TestRestDeleteLabelEvictsTheCachedID: a label deleted after the index
// loaded is re-created on the next use, not referenced by its dead id.
func TestRestDeleteLabelEvictsTheCachedID(t *testing.T) {
	s := newRestLabelServer("keep", "dross/phase:x")
	c := restLabelClient(t, "forgejo", s)
	if _, err := c.DeleteLabel("dross/phase:x"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateIssue(IssueInput{Title: "t", Labels: []string{"dross/phase:x"}}); err != nil {
		t.Fatal(err)
	}
	if n := s.count("POST /repos/o/r/labels"); n != 1 {
		t.Errorf("requests = %v, want the deleted label re-created by POST /labels", s.requests)
	}
}

// TestRestListLabelNamesPrefixIsExact: the task prefix of foo never matches
// foo-bar's tags.
func TestRestListLabelNamesPrefixIsExact(t *testing.T) {
	s := newRestLabelServer("dross/task:foo/t-1", "dross/task:foo-bar/t-1")
	got, err := restLabelClient(t, "forgejo", s).ListLabelNames("dross/task:foo/")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"dross/task:foo/t-1"}) {
		t.Errorf("ListLabelNames = %v, want only foo's tag", got)
	}
}

// TestRestLoadLabelsCachesOnlyACompleteIndex: a later page failing leaves no
// partial index behind — the next call reads the index again.
func TestRestLoadLabelsCachesOnlyACompleteIndex(t *testing.T) {
	names := make([]string, 0, 150)
	for i := 0; i < 150; i++ {
		names = append(names, fmt.Sprintf("l/%03d", i))
	}
	s := newRestLabelServer(names...)
	failPage2 := true
	c := restLabelClient(t, "forgejo", &restLabelServer{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failPage2 && r.URL.Query().Get("page") == "2" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		s.handle(w, r)
	}))
	t.Cleanup(srv.Close)
	c.apiBase = srv.URL
	c.http = srv.Client()
	if _, err := c.ListLabelNames("l/"); err == nil {
		t.Fatal("a failing page 2 returned no error")
	}
	failPage2 = false
	got, err := c.ListLabelNames("l/")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 150 {
		t.Errorf("ListLabelNames after the failure = %d label(s), want all 150 (a partial index was cached)", len(got))
	}
}
