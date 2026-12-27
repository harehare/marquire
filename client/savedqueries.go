package client

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// SavedQuery is a statement kept by name for a database.
type SavedQuery struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Query string `json:"query"`
	// Visibility is "private" or "organization".
	Visibility string `json:"visibility"`
	// Mine is set if the caller is the author; Author is empty once they have left.
	Mine       bool      `json:"mine"`
	Author     string    `json:"author,omitempty"`
	CreateTime time.Time `json:"create_time"`
	UpdateTime time.Time `json:"update_time"`
}

// ListSavedQueries lists the caller's saved queries for a database, and those shared with them.
func (c *Client) ListSavedQueries(ctx context.Context, dbID string) ([]SavedQuery, error) {
	var out struct {
		Items []SavedQuery `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/databases/"+dbID+"/queries", nil, nil, &out)

	return out.Items, err
}

// SavedQuerySpec makes a saved query, or changes one: what is empty is then left as it is.
type SavedQuerySpec struct {
	Name  string `json:"name,omitempty"`
	Query string `json:"query,omitempty"`
	// Visibility is "private" (the default) or "organization".
	Visibility string `json:"visibility,omitempty"`
}

// CreateSavedQuery saves a query under a name the caller has not used in this database.
func (c *Client) CreateSavedQuery(ctx context.Context, dbID string, s SavedQuerySpec) (SavedQuery, error) {
	var out SavedQuery
	_, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/queries", s, nil, &out)

	return out, err
}

// UpdateSavedQuery changes a saved query of the caller's own.
func (c *Client) UpdateSavedQuery(ctx context.Context, dbID, id string, s SavedQuerySpec) (SavedQuery, error) {
	var out SavedQuery
	_, err := c.do(ctx, "PATCH", "/v1/databases/"+dbID+"/queries/"+id, s, nil, &out)

	return out, err
}

// DeleteSavedQuery deletes a saved query: the caller's own, or, for an administrator, a shared one.
func (c *Client) DeleteSavedQuery(ctx context.Context, dbID, id string) error {
	_, err := c.do(ctx, "DELETE", "/v1/databases/"+dbID+"/queries/"+id, nil, nil, nil)

	return err
}

// FindSavedQuery returns the saved query with that ID or name. The caller's own goes before one
// that is shared; it is an error if several members share the name.
func (c *Client) FindSavedQuery(ctx context.Context, dbID, idOrName string) (SavedQuery, error) {
	all, err := c.ListSavedQueries(ctx, dbID)
	if err != nil {
		return SavedQuery{}, err
	}
	var shared []SavedQuery

	for _, q := range all {
		if q.ID == idOrName || (q.Name == idOrName && q.Mine) {
			return q, nil
		}

		if q.Name == idOrName {
			shared = append(shared, q)
		}
	}

	switch len(shared) {
	case 0:
		return SavedQuery{}, &Error{Status: 404, Title: "Not Found", Detail: "no saved query " + idOrName}
	case 1:
		return shared[0], nil
	}

	return SavedQuery{}, &Error{Status: 409, Title: "Conflict", Detail: fmt.Sprintf("%d members share a query named %q: use its ID", len(shared), idOrName)}
}

// RunSavedQuery runs the saved query with that ID or name, as it is now. A shared one is its
// author's to change: read it with FindSavedQuery first, or run its text with SQLReadOnly, if that matters.
func (c *Client) RunSavedQuery(ctx context.Context, dbID, idOrName string, params ...any) (json.RawMessage, error) {
	q, err := c.FindSavedQuery(ctx, dbID, idOrName)
	if err != nil {
		return nil, err
	}

	if len(params) == 0 {
		return c.SQL(ctx, dbID, q.Query)
	}

	return c.SQLParams(ctx, dbID, q.Query, params...)
}
