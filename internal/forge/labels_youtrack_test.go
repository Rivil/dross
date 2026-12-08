package forge

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

// ytLabelFake is a YouTrack tag index for the LabelDeleter tests: tags are
// entities with ids, served paged the way /api/issueTags pages them, deletable
// by id, and attachable to issues by id. Tagging an issue with an id the index
// no longer holds answers 404, which is what a stale cached id runs into. Every
// request is logged as "METHOD path".
type ytLabelFake struct {
	mu       sync.Mutex
	index    map[string]string   // tag name -> id
	onIssue  map[string][]string // issue key -> tag names
	created  []string            // names created via POST /api/issueTags
	status   map[string]int      // "METHOD path" -> status to answer instead
	requests []string
	nextID   int
}

func ytNewLabelFake(names ...string) *ytLabelFake {
	f := &ytLabelFake{index: map[string]string{}, onIssue: map[string][]string{}, status: map[string]int{}}
	for _, n := range names {
		f.ytAdd(n)
	}
	return f
}

// ytAdd puts a tag in the index under a fresh id and returns that id.
func (f *ytLabelFake) ytAdd(name string) string {
	f.nextID++
	id := fmt.Sprintf("6-%d", f.nextID)
	f.index[name] = id
	return id
}

// ytFillTo pads the index with filler tags that sort before every "dross/"
// name, until it holds one full page: a "dross/" tag added after it lands on
// page 2.
func (f *ytLabelFake) ytFillTo(n int) {
	for i := 0; len(f.index) < n; i++ {
		f.ytAdd(fmt.Sprintf("aa-filler-%05d", i))
	}
}

func (f *ytLabelFake) ytNameFor(id string) (string, bool) {
	for n, i := range f.index {
		if i == id {
			return n, true
		}
	}
	return "", false
}

// ytCount is the number of logged requests starting with prefix.
func (f *ytLabelFake) ytCount(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func (f *ytLabelFake) ytTotal() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *ytLabelFake) handler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		path := r.URL.Path
		f.requests = append(f.requests, r.Method+" "+path)
		if code := f.status[r.Method+" "+path]; code != 0 {
			http.Error(w, `{"error":"scripted"}`, code)
			return
		}
		switch {
		case path == "/api/issueTags" && r.Method == http.MethodGet:
			names := make([]string, 0, len(f.index))
			for n := range f.index {
				names = append(names, n)
			}
			sort.Strings(names)
			out := []map[string]string{}
			for _, n := range ytPageWindow(names, r.URL.Query()) {
				out = append(out, map[string]string{"id": f.index[n], "name": n})
			}
			_ = json.NewEncoder(w).Encode(out)

		case path == "/api/issueTags" && r.Method == http.MethodPost:
			var body struct {
				Name string `json:"name"`
			}
			raw, _ := io.ReadAll(r.Body)
			if json.Unmarshal(raw, &body) != nil || body.Name == "" {
				t.Errorf("POST /api/issueTags: unreadable body %q", raw)
				http.Error(w, "bad body", http.StatusBadRequest)
				return
			}
			if _, dup := f.index[body.Name]; dup {
				http.Error(w, `{"error":"tag already exists"}`, http.StatusBadRequest)
				return
			}
			id := f.ytAdd(body.Name)
			f.created = append(f.created, body.Name)
			_ = json.NewEncoder(w).Encode(map[string]string{"id": id, "name": body.Name})

		case strings.HasPrefix(path, "/api/issueTags/"):
			id := strings.TrimPrefix(path, "/api/issueTags/")
			name, ok := f.ytNameFor(id)
			if !ok {
				http.Error(w, `{"error":"Entity not found"}`, http.StatusNotFound)
				return
			}
			switch r.Method {
			case http.MethodDelete:
				delete(f.index, name)
				w.WriteHeader(http.StatusOK)
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
			default:
				t.Errorf("unexpected %s %s", r.Method, path)
			}

		case path == "/api/issues" && r.Method == http.MethodPost:
			_, _ = io.WriteString(w, `{"idReadable":"PROJ-7","summary":"Hi"}`)

		case strings.HasSuffix(path, "/tags") && r.Method == http.MethodPost:
			key := strings.TrimSuffix(strings.TrimPrefix(path, "/api/issues/"), "/tags")
			var body struct {
				ID string `json:"id"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			name, ok := f.ytNameFor(body.ID)
			if !ok {
				http.Error(w, `{"error":"Entity with id `+body.ID+` not found"}`, http.StatusNotFound)
				return
			}
			f.onIssue[key] = append(f.onIssue[key], name)
			_, _ = io.WriteString(w, `{}`)

		case strings.HasPrefix(path, "/api/issues/") && r.Method == http.MethodGet:
			key := strings.TrimPrefix(path, "/api/issues/")
			tags := []map[string]string{}
			for _, n := range f.onIssue[key] {
				tags = append(tags, map[string]string{"id": f.index[n], "name": n})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"idReadable": key, "tags": tags})

		default:
			t.Errorf("unexpected %s %s", r.Method, path)
			http.Error(w, "unrouted", http.StatusNotFound)
		}
	}
}

// TestYouTrackDeleteLabelPastThePageReachesItsID: a tag on the second page of
// the index is deleted by its own id, at DELETE /api/issueTags/<id>. A client
// that read one page would not know the id and would delete nothing.
func TestYouTrackDeleteLabelPastThePageReachesItsID(t *testing.T) {
	f := ytNewLabelFake()
	f.ytFillTo(ytPageSize)
	const name = "dross/task:foo/t-1"
	id := f.ytAdd(name)
	c, _ := newTestYTClient(t, f.handler(t))

	deleted, err := c.DeleteLabel(name)
	if err != nil || !deleted {
		t.Fatalf("DeleteLabel(%q) = (%v, %v), want (true, nil)", name, deleted, err)
	}
	if got := f.ytCount("DELETE /api/issueTags/" + id); got != 1 {
		t.Errorf("DELETE /api/issueTags/%s sent %d times, want 1; requests: %v", id, got, f.requests)
	}
	if got := f.ytCount("DELETE "); got != 1 {
		t.Errorf("sent %d DELETEs, want exactly the one for %s", got, id)
	}
}

// TestYouTrackDeleteLabelTwiceCostsNothing: the first delete evicts the cached
// id, so a second delete of the same name on the same client knows there is
// nothing left and asks the server nothing.
func TestYouTrackDeleteLabelTwiceCostsNothing(t *testing.T) {
	f := ytNewLabelFake("dross/phase:x")
	c, _ := newTestYTClient(t, f.handler(t))

	if deleted, err := c.DeleteLabel("dross/phase:x"); err != nil || !deleted {
		t.Fatalf("first DeleteLabel = (%v, %v), want (true, nil)", deleted, err)
	}
	before := f.ytTotal()
	deleted, err := c.DeleteLabel("dross/phase:x")
	if err != nil || deleted {
		t.Errorf("second DeleteLabel = (%v, %v), want (false, nil)", deleted, err)
	}
	if n := f.ytTotal() - before; n != 0 {
		t.Errorf("second DeleteLabel made %d request(s), want 0; requests: %v", n, f.requests[before:])
	}
}

// TestYouTrackDeleteLabelOutcomes: a 404 means the tag is already gone, which
// is not a failure; a 403 is, and the error names the tag.
func TestYouTrackDeleteLabelOutcomes(t *testing.T) {
	t.Run("404 is nothing to delete", func(t *testing.T) {
		f := ytNewLabelFake("dross/phase:x")
		f.status["DELETE /api/issueTags/"+f.index["dross/phase:x"]] = http.StatusNotFound
		c, _ := newTestYTClient(t, f.handler(t))
		deleted, err := c.DeleteLabel("dross/phase:x")
		if err != nil || deleted {
			t.Errorf("DeleteLabel on a 404 = (%v, %v), want (false, nil)", deleted, err)
		}
	})
	t.Run("403 is an error naming the tag", func(t *testing.T) {
		f := ytNewLabelFake("dross/phase:x")
		f.status["DELETE /api/issueTags/"+f.index["dross/phase:x"]] = http.StatusForbidden
		c, _ := newTestYTClient(t, f.handler(t))
		deleted, err := c.DeleteLabel("dross/phase:x")
		if err == nil || deleted {
			t.Fatalf("DeleteLabel on a 403 = (%v, %v), want (false, error)", deleted, err)
		}
		if !strings.Contains(err.Error(), "dross/phase:x") {
			t.Errorf("error %q does not name the tag", err)
		}
		// The tag still exists, so its id must still be cached: a retry asks
		// the server again instead of reporting nothing to delete.
		before := f.ytCount("DELETE ")
		_, _ = c.DeleteLabel("dross/phase:x")
		if f.ytCount("DELETE ") != before+1 {
			t.Error("a refused delete evicted the cached id; a retry sent no DELETE")
		}
	})
}

// TestYouTrackCreateIssueRecreatesATagDeletedAfterLoad: the index is read, the
// tag is then deleted on the server behind the client's back, and an issue is
// created with it. The cached id is dead; the client must re-create the tag
// through POST /api/issueTags and tag the issue with the new id, not fail on
// the old one.
func TestYouTrackCreateIssueRecreatesATagDeletedAfterLoad(t *testing.T) {
	const name = "dross/phase:x"
	f := ytNewLabelFake("dross", name)
	c, _ := newTestYTClient(t, f.handler(t))
	if _, err := c.loadTags(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	delete(f.index, name) // server-side, unseen by the client's cache
	f.mu.Unlock()

	var iss *Issue
	var err error
	warn := captureForgeStderr(t, func() {
		iss, err = c.CreateIssue(IssueInput{Title: "Hi", Labels: []string{"dross", name}})
	})
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	if warn != "" {
		t.Errorf("CreateIssue warned %q, want the dead tag re-created silently", warn)
	}
	if !reflect.DeepEqual(f.created, []string{name}) {
		t.Errorf("tags created = %v, want exactly [%s] re-created via POST /api/issueTags", f.created, name)
	}
	if !slicesContain(f.onIssue["PROJ-7"], name) {
		t.Errorf("issue tags = %v, missing %q", f.onIssue["PROJ-7"], name)
	}
	if !reflect.DeepEqual(iss.Labels, []string{"dross", name}) {
		t.Errorf("Issue.Labels = %v, want both labels reported as applied", iss.Labels)
	}
}

// TestYouTrackTagWriteRefusalOfALiveTagIsNotRecreated: a 404 on the tag write
// whose tag still reads back by id is not staleness. Re-creating it would POST
// a name that exists (an HTTP 400 naming it), so the write's own failure is
// what surfaces.
func TestYouTrackTagWriteRefusalOfALiveTagIsNotRecreated(t *testing.T) {
	f := ytNewLabelFake("dross/phase:x")
	f.status["POST /api/issues/PROJ-7/tags"] = http.StatusNotFound
	c, _ := newTestYTClient(t, f.handler(t))

	err := c.applyTags("PROJ-7", []string{"dross/phase:x"})
	if err == nil {
		t.Fatal("applyTags succeeded on a refused write")
	}
	if len(f.created) != 0 {
		t.Errorf("tags created = %v, want none: the tag still exists", f.created)
	}
	if !strings.Contains(err.Error(), "PROJ-7") {
		t.Errorf("error %q does not name the issue", err)
	}
}

// TestYouTrackListLabelNamesPrefixAndPaging: the prefix is matched exactly,
// so dross/task:foo/ never picks up dross/task:foo-bar/, and the whole index
// is read, so a match on page 2 is listed. The filler sorts before "dross/",
// which puts every dross tag past the first page.
func TestYouTrackListLabelNamesPrefixAndPaging(t *testing.T) {
	f := ytNewLabelFake("dross/task:foo/t-1", "dross/task:foo-bar/t-1", "dross/task:foo/t-9")
	f.ytFillTo(ytPageSize + 3)
	c, _ := newTestYTClient(t, f.handler(t))

	got, err := c.ListLabelNames("dross/task:foo/")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"dross/task:foo/t-1", "dross/task:foo/t-9"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ListLabelNames = %v, want %v", got, want)
	}
	if n := f.ytCount("GET /api/issueTags"); n != 2 {
		t.Errorf("read %d pages, want 2 — the matches above sit past the first page", n)
	}
}
