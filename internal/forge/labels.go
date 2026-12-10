package forge

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// LabelDeleter is the optional capability of deleting a label (a tag) object
// from the board, not just removing it from an issue. dross mints one
// dross/phase:<id> and one dross/task:<id>/<t> label per phase and task, and
// on every backend but Jira those are standalone objects that outlive the
// work: the collector deletes them once a phase completes (c-5, c-6).
//
// It sits beside StateWriter, off BoardClient, for the same reasons: a backend
// that cannot do it fails the assertion instead of carrying a stub, and every
// existing fake keeps satisfying BoardClient unchanged. A backend whose labels
// vanish on their own when unused implements it and answers ErrLabelsVanish.
type LabelDeleter interface {
	// ListLabelNames returns every label on the board whose name starts with
	// prefix, sorted. The whole index is read, every page of it.
	ListLabelNames(prefix string) ([]string, error)
	// DeleteLabel deletes the label object called name. deleted is false with
	// a nil error when there was nothing to delete: the label is not in the
	// index, or the tracker answered 404. Any other failure is an error that
	// names the label.
	DeleteLabel(name string) (deleted bool, err error)
}

// ErrLabelsVanish is DeleteLabel's answer on a backend whose labels are free
// text that disappears once no issue carries it (Jira): there is no label
// object to delete, so collecting one is a recorded no-op, not a failure.
var ErrLabelsVanish = errors.New("labels on this board vanish once no issue carries them; there is no label object to delete")

var _ LabelDeleter = (*Client)(nil)

// ListLabelNames implements LabelDeleter on forgejo, gitea and gitlab.
func (c *Client) ListLabelNames(prefix string) ([]string, error) {
	if err := c.loadLabels(); err != nil {
		return nil, err
	}
	return namesWithPrefix(c.labelIDs, prefix), nil
}

// DeleteLabel implements LabelDeleter on forgejo, gitea and gitlab: forgejo
// and gitea delete by label id, gitlab by its URL-escaped name (a "/" in
// dross/task:x/t-1 rides as %2F, never as a path separator). The cached id is
// evicted either way, so a label deleted after the index loaded is re-created
// by resolveLabelIDs rather than referenced by a dead id.
func (c *Client) DeleteLabel(name string) (bool, error) {
	if err := c.loadLabels(); err != nil {
		return false, err
	}
	id, ok := c.labelIDs[name]
	if !ok {
		return false, nil
	}
	endpoint := c.path("/labels/" + strconv.Itoa(id))
	if c.isGitLab() {
		endpoint = c.path("/labels/" + url.PathEscape(name))
	}
	err := c.do("DELETE", endpoint, nil, nil)
	var status *restStatusError
	switch {
	case err == nil:
		delete(c.labelIDs, name)
		return true, nil
	case errors.As(err, &status) && status.Status == http.StatusNotFound:
		delete(c.labelIDs, name)
		return false, nil
	}
	return false, fmt.Errorf("delete label %q: %w", name, err)
}

// namesWithPrefix returns the keys of index that start with prefix, sorted.
func namesWithPrefix[V any](index map[string]V, prefix string) []string {
	out := []string{}
	for name := range index {
		if strings.HasPrefix(name, prefix) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
