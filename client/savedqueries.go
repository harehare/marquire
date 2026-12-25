package client

import (
	"context"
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
