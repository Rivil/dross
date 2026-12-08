package forge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// ghLabelStub is a GitHub repo whose label index is served in pages of the
// size asked for, whose issues endpoint answers a label filter only for a
// label in that index, and which logs every request as "METHOD escaped-path".
type ghLabelStub struct {
	mu       sync.Mutex
	labels   []string
	issues   map[string]int // label → the issue number carrying it
	status   map[string]int // escaped DELETE path → status to answer
	requests []string
	bad      []string
}

func (s *ghLabelStub) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := r.URL.EscapedPath()
	s.requests = append(s.requests, r.Method+" "+path)
	switch {
	case r.Method == http.MethodGet && path == "/repos/octo/repo/labels":
		size, perr := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, gerr := strconv.Atoi(r.URL.Query().Get("page"))
		if perr != nil || gerr != nil || size <= 0 || page <= 0 {
			s.bad = append(s.bad, "label listing without per_page and page: "+r.URL.RawQuery)
			http.Error(w, "paging required", http.StatusBadRequest)
			return
		}
		lo, hi := min((page-1)*size, len(s.labels)), min(page*size, len(s.labels))
		out := make([]map[string]string, 0, hi-lo)
		for _, n := range s.labels[lo:hi] {
			out = append(out, map[string]string{"name": n})
		}
		s.reply(w, out)
	case r.Method == http.MethodGet && path == "/repos/octo/repo/issues":
		var out []map[string]any
		if n, ok := s.issues[r.URL.Query().Get("labels")]; ok {
			out = append(out, map[string]any{"number": n, "title": "t", "state": "open"})
		}
		s.reply(w, out)
	case r.Method == http.MethodDelete:
		if code := s.status[path]; code != 0 {
			http.Error(w, "scripted", code)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		s.bad = append(s.bad, "unrouted "+r.Method+" "+path)
		http.Error(w, "unrouted", http.StatusNotFound)
	}
}

// reply writes v as JSON; a failed write is recorded, not dropped.
func (s *ghLabelStub) reply(w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.bad = append(s.bad, fmt.Sprintf("write reply: %v", err))
	}
}

func ghLabelClient(t *testing.T, s *ghLabelStub) *GitHubClient {
	t.Helper()
	c, _ := newTestGitHubClient(t, "", s.handle)
	t.Cleanup(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, b := range s.bad {
			t.Errorf("github label stub: %s", b)
		}
	})
	return c
}

// TestGitHubListIssuesSeesAPage2Label: 150 labels on two pages — a filter on
// the page-2 identity label still finds its issue (one page of labels made
// FilterKnownLabels drop it).
func TestGitHubListIssuesSeesAPage2Label(t *testing.T) {
	s := &ghLabelStub{issues: map[string]int{"dross/phase:late": 7}}
	for i := 0; i < 149; i++ {
		s.labels = append(s.labels, fmt.Sprintf("area/%03d", i))
	}
	s.labels = append(s.labels, "dross/phase:late")
	got, err := ghLabelClient(t, s).ListIssues(IssueFilter{State: "all", Labels: []string{"dross/phase:late"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Number != 7 {
		t.Errorf("ListIssues = %+v, want issue #7 found by its page-2 label", got)
	}
}

// TestGitHubDeleteLabel: the name rides escaped; 404 is nothing to delete; a
// 500 is an error naming the tag.
func TestGitHubDeleteLabel(t *testing.T) {
	t.Run("escaped path", func(t *testing.T) {
		s := &ghLabelStub{}
		deleted, err := ghLabelClient(t, s).DeleteLabel("dross/phase:x")
		if err != nil || !deleted {
			t.Fatalf("DeleteLabel = %v, %v; want true", deleted, err)
		}
		if want := "DELETE /repos/octo/repo/labels/dross%2Fphase:x"; !reflect.DeepEqual(s.requests, []string{want}) {
			t.Errorf("requests = %v, want [%s]", s.requests, want)
		}
	})
	t.Run("404", func(t *testing.T) {
		s := &ghLabelStub{status: map[string]int{"/repos/octo/repo/labels/dross%2Fphase:x": http.StatusNotFound}}
		deleted, err := ghLabelClient(t, s).DeleteLabel("dross/phase:x")
		if err != nil || deleted {
			t.Errorf("DeleteLabel = %v, %v; want false, nil", deleted, err)
		}
	})
	t.Run("500", func(t *testing.T) {
		s := &ghLabelStub{status: map[string]int{"/repos/octo/repo/labels/dross%2Fphase:x": http.StatusInternalServerError}}
		deleted, err := ghLabelClient(t, s).DeleteLabel("dross/phase:x")
		if err == nil || deleted || !strings.Contains(err.Error(), `"dross/phase:x"`) {
			t.Errorf("DeleteLabel = %v, %v; want an error naming the tag", deleted, err)
		}
	})
}

// TestGitHubListLabelNamesPrefixIsExact: foo's task prefix never matches
// foo-bar's tags.
func TestGitHubListLabelNamesPrefixIsExact(t *testing.T) {
	s := &ghLabelStub{labels: []string{"dross/task:foo/t-1", "dross/task:foo-bar/t-1"}}
	got, err := ghLabelClient(t, s).ListLabelNames("dross/task:foo/")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"dross/task:foo/t-1"}) {
		t.Errorf("ListLabelNames = %v, want only foo's tag", got)
	}
}
