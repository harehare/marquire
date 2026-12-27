package client

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// DocumentVersion is one state a document was in. Kind is what made it: "write", "restore",
// "delete", or "found" for what it was when its first change was recorded.
type DocumentVersion struct {
	Version string    `json:"version"`
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`
	Size    int64     `json:"size"`
}

// DeletedDocument is one that can be restored.
type DeletedDocument struct {
	Path string    `json:"path"`
	Time time.Time `json:"delete_time"`
}

// DocumentVersions lists the versions of a document, newest first. They are kept while the
// database's DocumentHistory is on.
func (c *Client) DocumentVersions(ctx context.Context, dbID, path string) ([]DocumentVersion, error) {
	var out struct {
		Items []DocumentVersion `json:"items"`
	}
	err := c.retriedInto(ctx, http.MethodGet, "/v1/databases/"+dbID+"/documents/history?path="+url.QueryEscape(path), nil, &out)

	return out.Items, err
}

// ReadDocumentVersion returns the Markdown a document had.
func (c *Client) ReadDocumentVersion(ctx context.Context, dbID, path, version string) (string, error) {
	var out struct {
		Content string `json:"content"`
	}
	q := url.Values{"path": {path}, "version": {version}}
	err := c.retriedInto(ctx, http.MethodGet, "/v1/databases/"+dbID+"/documents/content?"+q.Encode(), nil, &out)

	return out.Content, err
}

// DeletedDocuments lists the deleted documents that can be restored, the last one first.
func (c *Client) DeletedDocuments(ctx context.Context, dbID string) ([]DeletedDocument, error) {
	var out struct {
		Items []DeletedDocument `json:"items"`
	}
	err := c.retriedInto(ctx, http.MethodGet, "/v1/databases/"+dbID+"/documents/deleted", nil, &out)

	return out.Items, err
}

// RestoreDocument puts a version back. A deleted document needs none: it comes back as it last was.
func (c *Client) RestoreDocument(ctx context.Context, dbID, path, version string) error {
	body := map[string]string{"path": path}
	if version != "" {
		body["version"] = version
	}

	return c.retried(ctx, http.MethodPost, "/v1/databases/"+dbID+"/documents/restore", body)
}

// ClearDocumentHistory forgets the versions of a document, or of all of them if path is empty.
func (c *Client) ClearDocumentHistory(ctx context.Context, dbID, path string) error {
	q := url.Values{"path": {path}}
	if path == "" {
		q = url.Values{"all": {"true"}}
	}

	return c.retried(ctx, http.MethodDelete, "/v1/databases/"+dbID+"/documents/history?"+q.Encode(), nil)
}
