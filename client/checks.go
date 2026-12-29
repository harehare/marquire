package client

import (
	"context"
	"time"
)

// How often a check runs by itself.
const (
	EveryDay  = "day"
	EveryWeek = "week"
	Manual    = "manual"
)

// Check is a query of a database whose answer should be empty, and what it found last.
type Check struct {
	// ID is broken-links, unlinked, no-heading or no-tags, or the ID of a saved query.
	ID    string `json:"id"`
	Name  string `json:"name"`
	Every string `json:"every"`
	// State is never_run, passed, found, or failed when the database refused the query; Detail says why.
	State string `json:"state"`
	Found int    `json:"found"`
	// Rows are the first of what was found.
	Rows        []map[string]any `json:"rows"`
	Detail      string           `json:"detail,omitempty"`
	RunTime     *time.Time       `json:"run_time,omitempty"`
	NextRunTime *time.Time       `json:"next_run_time,omitempty"`
}

type checkList struct {
	Items []Check `json:"items"`
}

// ListChecks returns the checks of a database with what each found last. A branch has those of the
// database it was made from, without results.
func (c *Client) ListChecks(ctx context.Context, databaseID string) ([]Check, error) {
	var out checkList
	_, err := c.do(ctx, "GET", "/v1/databases/"+databaseID+"/checks", nil, nil, &out)

	return out.Items, err
}

// RunChecks runs them now. On a branch it answers for the branch, and keeps nothing.
func (c *Client) RunChecks(ctx context.Context, databaseID string) ([]Check, error) {
	var out checkList
	_, err := c.do(ctx, "POST", "/v1/databases/"+databaseID+"/checks/run", nil, nil, &out)

	return out.Items, err
}

// SetCheck adds a check, or changes how often it runs. A saved query has to be shared with the organization.
func (c *Client) SetCheck(ctx context.Context, databaseID, checkID, every string) (Check, error) {
	var out Check
	_, err := c.do(ctx, "PUT", "/v1/databases/"+databaseID+"/checks/"+checkID, map[string]string{"every": every}, nil, &out)

	return out, err
}

func (c *Client) DeleteCheck(ctx context.Context, databaseID, checkID string) error {
	_, err := c.do(ctx, "DELETE", "/v1/databases/"+databaseID+"/checks/"+checkID, nil, nil, nil)
	return err
}
