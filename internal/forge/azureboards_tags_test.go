package forge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// adoTagsStub is an Azure DevOps project answering the wit Tags endpoints:
// GET _apis/wit/tags lists tags, DELETE _apis/wit/tags/<name> deletes one.
// Every request is logged as "METHOD escaped-path?api-version=<v>".
type adoTagsStub struct {
	mu       sync.Mutex
	tags     []string
	status   map[string]int // escaped DELETE path → status to answer
	requests []string
	bad      []string
}

func (s *adoTagsStub) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := r.URL.EscapedPath()
	s.requests = append(s.requests, r.Method+" "+path+"?api-version="+r.URL.Query().Get("api-version"))
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/_apis/wit/tags"):
		value := make([]map[string]string, 0, len(s.tags))
		for i, n := range s.tags {
			value = append(value, map[string]string{"id": fmt.Sprintf("id-%d", i), "name": n})
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"count": len(value), "value": value}); err != nil {
			s.bad = append(s.bad, fmt.Sprintf("write reply: %v", err))
		}
	case r.Method == http.MethodDelete && strings.Contains(path, "/_apis/wit/tags/"):
		if code := s.status[path]; code != 0 {
			http.Error(w, `{"message":"scripted"}`, code)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		s.bad = append(s.bad, "unrouted "+r.Method+" "+path)
		http.Error(w, "unrouted", http.StatusNotFound)
	}
}

// adoTagsClient points an Azure Boards client at s, configured with
// apiVersion as its [board].api_version.
func adoTagsClient(t *testing.T, s *adoTagsStub, apiVersion string) *AzureBoardsClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(func() {
		srv.Close()
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, b := range s.bad {
			t.Errorf("ado tags stub: %s", b)
		}
	})
	return newTestAzureBoards(t, srv, func(c *Config) { c.APIVersion = apiVersion })
}

// TestADODeleteLabel: DELETE _apis/wit/tags/<escaped name> with the pinned
// api-version; 404 is nothing to delete.
func TestADODeleteLabel(t *testing.T) {
	s := &adoTagsStub{status: map[string]int{}}
	c := adoTagsClient(t, s, "")
	deleted, err := c.DeleteLabel("dross/phase:x")
	if err != nil || !deleted {
		t.Fatalf("DeleteLabel = %v, %v; want true", deleted, err)
	}
	want := "DELETE /acme/Fabrikam/_apis/wit/tags/dross%2Fphase:x?api-version=" + adoTagsAPIVersion
	if len(s.requests) != 1 || !strings.HasSuffix(s.requests[0], want) {
		t.Errorf("requests = %v, want one ending %q", s.requests, want)
	}

	s.status["/acme/Fabrikam/_apis/wit/tags/dross%2Fphase:y"] = http.StatusNotFound
	if deleted, err := c.DeleteLabel("dross/phase:y"); err != nil || deleted {
		t.Errorf("404: DeleteLabel = %v, %v; want false, nil", deleted, err)
	}
}

// TestADOTagsCarryThePinnedVersion: a board configured for another
// api-version still sends adoTagsAPIVersion to the Tags endpoints.
func TestADOTagsCarryThePinnedVersion(t *testing.T) {
	s := &adoTagsStub{tags: []string{"dross/phase:x"}}
	c := adoTagsClient(t, s, "6.0")
	if _, err := c.ListLabelNames("dross/"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeleteLabel("dross/phase:x"); err != nil {
		t.Fatal(err)
	}
	for _, r := range s.requests {
		if !strings.HasSuffix(r, "?api-version="+adoTagsAPIVersion) {
			t.Errorf("request %q does not carry the pinned api-version %s", r, adoTagsAPIVersion)
		}
	}
}

// TestADOTags400NamesTheVersion: a Tags endpoint that rejects the request
// is an error naming the api-version sent — never (false, nil).
func TestADOTags400NamesTheVersion(t *testing.T) {
	s := &adoTagsStub{status: map[string]int{"/acme/Fabrikam/_apis/wit/tags/dross%2Fphase:x": http.StatusBadRequest}}
	deleted, err := adoTagsClient(t, s, "").DeleteLabel("dross/phase:x")
	if err == nil || deleted || !strings.Contains(err.Error(), "api-version "+adoTagsAPIVersion) {
		t.Errorf("DeleteLabel = %v, %v; want an error naming the api-version", deleted, err)
	}
}

// TestADOListLabelNamesPrefixIsExact: foo's task prefix never matches
// foo-bar's tags.
func TestADOListLabelNamesPrefixIsExact(t *testing.T) {
	s := &adoTagsStub{tags: []string{"dross/task:foo/t-1", "dross/task:foo-bar/t-1", "other"}}
	got, err := adoTagsClient(t, s, "").ListLabelNames("dross/task:foo/")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"dross/task:foo/t-1"}) {
		t.Errorf("ListLabelNames = %v, want only foo's tag", got)
	}
}
