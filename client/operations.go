package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

type Operation struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Target   string `json:"target"`
	Resource string `json:"resource"`
	State    string `json:"state"`
	Error    *struct {
		Detail string `json:"detail"`
	} `json:"error"`
}

// Wait polls an operation until it succeeds, and returns an error if it fails or is cancelled.
func (c *Client) Wait(ctx context.Context, opID string) error {
	poll, timeout := c.PollInterval, c.Timeout
	if poll == 0 {
		poll = 500 * time.Millisecond
	}

	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	deadline := time.Now().Add(timeout)

	for {
		var op Operation
		if _, err := c.do(ctx, "GET", "/v1/operations/"+opID, nil, nil, &op); err != nil {
			return err
		}

		switch op.State {
		case "succeeded":
			return nil
		case "failed", "cancelled":
			if op.Error != nil {
				return fmt.Errorf("operation %s: %s", op.State, op.Error.Detail)
			}

			return fmt.Errorf("operation %s", op.State)
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("operation %s did not finish within %s", opID, timeout)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// retryable says whether a data request can be sent again after a wait: the database is starting
// (503), or the service had no room for it (429). Neither ran it, or it is one that may run twice. A
// statement that may have run when the database stopped answering is a 502, which is not retried.
func retryable(status int) bool {
	return status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests
}

// ListOperations lists the organization's latest operations, newest first. A database ID that
// is not "" narrows them to that database.
func (c *Client) ListOperations(ctx context.Context, dbID string, limit int) ([]Operation, error) {
	q := url.Values{"page_size": {strconv.Itoa(min(max(limit, 1), 200))}}
	if dbID != "" {
		q.Set("target", "databases/"+dbID)
	}

	var page struct {
		Items []Operation `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/operations?"+q.Encode(), nil, nil, &page)

	return page.Items, err
}

// CancelOperation cancels an operation that can still be.
func (c *Client) CancelOperation(ctx context.Context, opID string) error {
	_, err := c.do(ctx, "POST", "/v1/operations/"+url.PathEscape(opID)+"/cancel", nil, nil, nil)

	return err
}
