package forge

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"sync"
	"testing"
)

// jiraLabelCounter counts every request a Jira client makes and, on GET
// /rest/api/3/label, serves labels in pages of the size asked, marking the
// last one isLast the way Jira's label index does.
type jiraLabelCounter struct {
	mu     sync.Mutex
	labels []string
	n      int
	pages  int
}

func (s *jiraLabelCounter) jiraHandle(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.n++
		if r.Method != http.MethodGet || r.URL.Path != "/rest/api/3/label" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.Error(w, "unrouted", http.StatusNotFound)
			return
		}
		s.pages++
		start, _ := strconv.Atoi(r.URL.Query().Get("startAt"))
		size, err := strconv.Atoi(r.URL.Query().Get("maxResults"))
		if err != nil || size <= 0 {
			// Jira's own default page is 1000; serve a smaller one so a
			// client asking for nothing still has to walk.
			size = 50
		}
		lo, hi := min(start, len(s.labels)), min(start+size, len(s.labels))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"startAt": start, "maxResults": size, "total": len(s.labels),
			"isLast": hi == len(s.labels), "values": s.labels[lo:hi],
		})
	}
}

// TestJiraDeleteLabelIsARecordedNoOp: a Jira label is free text with no
// object behind it, so DeleteLabel answers the LabelsVanish marker and never
// touches the server.
func TestJiraDeleteLabelIsARecordedNoOp(t *testing.T) {
	s := &jiraLabelCounter{labels: []string{"dross/phase:x"}}
	c, _ := newTestJiraClient(t, s.jiraHandle(t))

	deleted, err := c.DeleteLabel("dross/phase:x")
	if deleted || !errors.Is(err, ErrLabelsVanish) {
		t.Errorf("DeleteLabel = (%v, %v), want (false, ErrLabelsVanish)", deleted, err)
	}
	if s.n != 0 {
		t.Errorf("DeleteLabel made %d request(s), want 0", s.n)
	}
}

// TestJiraListLabelNamesWalksToTheLastPage: Jira's labels are still listed,
// so a collector asking which tags are present reaches DeleteLabel and records
// the no-op. The prefix is exact and a match on a later page is included.
func TestJiraListLabelNamesWalksToTheLastPage(t *testing.T) {
	s := &jiraLabelCounter{}
	for i := range jiraLabelPageSize {
		s.labels = append(s.labels, fmt.Sprintf("aa-filler-%05d", i))
	}
	s.labels = append(s.labels, "dross/task:foo-bar/t-1", "dross/task:foo/t-1")
	c, _ := newTestJiraClient(t, s.jiraHandle(t))

	got, err := c.ListLabelNames("dross/task:foo/")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"dross/task:foo/t-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ListLabelNames = %v, want %v", got, want)
	}
	if s.pages != 2 {
		t.Errorf("read %d pages, want 2 — the match sits past the first", s.pages)
	}
}

// TestJiraListLabelNamesRefusesAnEndlessIndex: a server that never marks a
// page last would be walked forever; the walk stops at its cap with an error
// rather than a silently truncated answer.
func TestJiraListLabelNamesRefusesAnEndlessIndex(t *testing.T) {
	var n int
	c, _ := newTestJiraClient(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		_ = json.NewEncoder(w).Encode(map[string]any{"isLast": false, "values": []string{"dross/phase:x"}})
	})
	names, err := c.ListLabelNames("dross/")
	if err == nil {
		t.Fatalf("ListLabelNames = %v, want an error naming the cap", names)
	}
	if n != jiraMaxLabelPages {
		t.Errorf("made %d requests, want the cap of %d", n, jiraMaxLabelPages)
	}
}
