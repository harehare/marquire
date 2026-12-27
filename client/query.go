package client

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// SQL runs a query and returns the response body as is. A cold start (503) and a rate limit (429)
// are retried.
func (c *Client) SQL(ctx context.Context, dbID, query string) (json.RawMessage, error) {
	return c.data(ctx, dbID, "sql", map[string]string{"query": query}, nil)
}

// SQLReadOnly is SQL that the database refuses if it would change anything, whatever the token may do.
func (c *Client) SQLReadOnly(ctx context.Context, dbID, query string, params ...any) (json.RawMessage, error) {
	body := map[string]any{"query": query}
	if len(params) > 0 {
		body["params"] = params
	}

	return c.data(ctx, dbID, "sql", body, map[string]string{"X-Marquire-Read-Only": "true"})
}

// Statement is SQL with the values for its $1, $2, ...
type Statement struct {
	Query  string `json:"query"`
	Params []any  `json:"params,omitempty"`
}

// SQLParams runs a query whose $1, $2, ... stand for params, so values need no quoting. Needs a
// database on mq-db 0.5 or later.
func (c *Client) SQLParams(ctx context.Context, dbID, query string, params ...any) (json.RawMessage, error) {
	return c.data(ctx, dbID, "sql", Statement{Query: query, Params: params}, nil)
}

// Transaction runs up to 50 statements that take effect together or not at all. Each counts as a
// query for the monthly allowance. Needs a database on mq-db 0.5 or later.
func (c *Client) Transaction(ctx context.Context, dbID string, statements ...Statement) (json.RawMessage, error) {
	return c.data(ctx, dbID, "sql/transaction", map[string]any{"statements": statements}, nil)
}

// BatchResult is the answer to one statement of SQLBatch.
type BatchResult struct {
	// Status is what the database answered (200 for a statement that worked).
	Status int `json:"status"`
	// Body is its answer: JSON as it came, or a JSON string for text.
	Body json.RawMessage `json:"body"`
}

// BatchAnswer is what SQLBatch returns.
type BatchAnswer struct {
	// Results has an entry for each statement that was run, in order.
	Results []BatchResult `json:"results"`
	// Completed is how many succeeded.
	Completed int `json:"completed"`
	// Stopped says why fewer ran than were sent: "error" (a statement failed), "quota" (the monthly
	// allowance ran out). Empty if every statement ran.
	Stopped string `json:"stopped,omitempty"`
}

// SQLBatch runs up to 50 statements in one request, in order. It is not a transaction: the
// statements that worked before a failure stay done. A failed statement ends the batch unless
// continueOnError is set. Each statement counts as a query for the monthly allowance.
func (c *Client) SQLBatch(ctx context.Context, dbID string, queries []string, continueOnError bool) (BatchAnswer, error) {
	body := map[string]any{"queries": queries}
	if continueOnError {
		body["continue_on_error"] = true
	}

	raw, err := c.data(ctx, dbID, "sql/batch", body, nil)
	if err != nil {
		return BatchAnswer{}, err
	}

	var out BatchAnswer
	if err := json.Unmarshal(raw, &out); err != nil {
		return BatchAnswer{}, err
	}

	return out, nil
}

func (c *Client) data(ctx context.Context, dbID, kind string, body any, hdr map[string]string) (json.RawMessage, error) {
	var out json.RawMessage

	var err error
	for i := 0; i < 6; i++ {
		_, err = c.do(ctx, "POST", "/v1/databases/"+dbID+"/"+kind, body, hdr, &out)

		var e *Error
		if !errors.As(err, &e) || !retryable(e.Status) {
			return out, err
		}

		wait := time.Duration(max(e.RetryAfter, 1)) * time.Second
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}

	return out, err
}
