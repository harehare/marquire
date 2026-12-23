package client

import (
	"context"
	"strings"
	"time"
)

// Branch copies a database into a new one that is deleted after ttl (zero: the service's default,
// 7 days) and waits for it. The source is not changed.
func (c *Client) Branch(ctx context.Context, dbID, newName string, ttl time.Duration) (Database, error) {
	var op Operation

	body := map[string]any{"name": newName}
	if ttl > 0 {
		body["ttl_seconds"] = int(ttl / time.Second)
	}

	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/branches", body, idem(), &op); err != nil {
		return Database{}, err
	}

	if err := c.Wait(ctx, op.ID); err != nil {
		return Database{}, err
	}

	return c.GetDatabase(ctx, strings.TrimPrefix(op.Resource, "databases/"))
}

// Compact reclaims the dead space in a database's store and waits for it to finish. The database
// is stopped while it runs (queries get 503 with Retry-After) and starts again with the next
// query. It takes a new backup, which counts against the backups of the database.
func (c *Client) Compact(ctx context.Context, dbID string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/compact", nil, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// Detach makes a branch that shares its source's pages a database of its own, and waits. The
// branch is stopped meanwhile, like a compaction (queries get 503 with a retry hint), and from
// then on it does not expire.
func (c *Client) Detach(ctx context.Context, dbID string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/detach", nil, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// Merge publishes a branch made at once (one that shares its source's pages) on the database it
// was made from, by document path, and waits for it. Both are stopped while it runs. If the same
// document was changed differently on both sides the error lists the paths and nothing is merged.
// The branch keeps its changes; Reset takes it back to its source.
func (c *Client) Merge(ctx context.Context, branchID string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+branchID+"/merge", nil, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// RevertMerge undoes a branch's newest merge on the database it was made from, keeping what that
// database changed since, and waits. Both are stopped while it runs. If a document the merge
// changed was changed again, the error lists it and nothing is undone.
func (c *Client) RevertMerge(ctx context.Context, branchID string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+branchID+"/revert-merge", nil, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// Reset throws away a branch's changes and waits: it goes back to its source as it is now, or with
// toFork to the commit it was cut from. The branch is stopped while it runs; its source is not.
func (c *Client) Reset(ctx context.Context, branchID string, toFork bool) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+branchID+"/reset", map[string]any{"to_fork": toFork}, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}
