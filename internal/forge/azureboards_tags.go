package forge

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// adoTagsAPIVersion is the api-version every wit Tags call carries, pinned
// here rather than read from [board].api_version: the Tags endpoints are
// versioned on their own, and a board configured for an older work-item API
// must not send that version to them. Confirmed 2026-12-08 against
// Microsoft Learn's "Tags - List" and "Tags - Delete" references
// (learn.microsoft.com/en-us/rest/api/azure/devops/wit/tags/list and
// .../delete, view=azure-devops-rest-7.1), whose sample requests both carry
// api-version=7.1 with no preview suffix.
const adoTagsAPIVersion = "7.1"

var _ LabelDeleter = (*AzureBoardsClient)(nil)

// tagsClient is c sending adoTagsAPIVersion instead of the configured
// api-version. A shallow copy: every field is a value, a string slice or a
// map the Tags calls never touch.
func (c *AzureBoardsClient) tagsClient() *AzureBoardsClient {
	tc := *c
	tc.version = adoTagsAPIVersion
	return &tc
}

// ListLabelNames implements LabelDeleter: the project's work-item tags whose
// name starts with prefix, from GET _apis/wit/tags (one answer, the whole
// list).
func (c *AzureBoardsClient) ListLabelNames(prefix string) ([]string, error) {
	var tags struct {
		Value []struct {
			Name string `json:"name"`
		} `json:"value"`
	}
	if err := c.tagsClient().do(http.MethodGet, c.projectAPI("/wit/tags"), nil, &tags); err != nil {
		return nil, adoTagsErr("list work-item tags", err)
	}
	index := make(map[string]bool, len(tags.Value))
	for _, t := range tags.Value {
		index[t.Name] = true
	}
	return namesWithPrefix(index, prefix), nil
}

// DeleteLabel implements LabelDeleter: DELETE _apis/wit/tags/{name}, which
// takes a tag name as well as an id; the name is path-escaped so the "/" of
// dross/phase:x rides as %2F. 404 is a tag that is not there.
func (c *AzureBoardsClient) DeleteLabel(name string) (bool, error) {
	err := c.tagsClient().do(http.MethodDelete, c.projectAPI("/wit/tags/"+url.PathEscape(name)), nil, nil)
	var status *adoStatusError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &status) && status.Status == http.StatusNotFound:
		return false, nil
	}
	return false, adoTagsErr(fmt.Sprintf("delete work-item tag %q", name), err)
}

// adoTagsErr names what failed and, for a 400, the api-version sent: a Tags
// endpoint that rejects adoTagsAPIVersion reads as a bad request, and the pin
// is the first thing to check.
func adoTagsErr(what string, err error) error {
	var status *adoStatusError
	if errors.As(err, &status) && status.Status == http.StatusBadRequest {
		return fmt.Errorf("%s (sent api-version %s, pinned in adoTagsAPIVersion): %w", what, adoTagsAPIVersion, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}
