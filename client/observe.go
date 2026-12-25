package client

import (
	"context"
	"net/url"
	"strconv"
	"time"
)

// Insight is one shape of statement a database was asked: the text with its literals replaced by
// ?, how many times it ran, how many failed, and how long they took.
type Insight struct {
	ShapeID  string  `json:"shape_id"`
	Shape    string  `json:"shape"`
	Queries  int64   `json:"queries"`
	Errors   int64   `json:"errors"`
	TotalMS  int64   `json:"total_ms"`
	AvgMS    float64 `json:"avg_ms"`
	MaxMS    int64   `json:"max_ms"`
	BytesOut int64   `json:"bytes_out"`
}

// InsightOptions narrows Insights. Zero values use the service's defaults: the last 7 days, the
// 50 shapes that took the most time.
type InsightOptions struct {
	// From and To are UTC days, "YYYY-MM-DD".
	From, To string
	// Sort is total_time, count, max_time, errors or bytes_out.
	Sort  string
	Limit int
}

// Insights reports what a database was asked, grouped by the shape of the statement. It does not
// wake the database.
func (c *Client) Insights(ctx context.Context, dbID string, o InsightOptions) ([]Insight, error) {
	q := url.Values{}
	if o.From != "" {
		q.Set("from", o.From)
	}

	if o.To != "" {
		q.Set("to", o.To)
	}

	if o.Sort != "" {
		q.Set("sort", o.Sort)
	}

	if o.Limit > 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}

	path := "/v1/databases/" + dbID + "/insights"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}

	var out struct {
		Items []Insight `json:"items"`
	}
	if _, err := c.do(ctx, "GET", path, nil, nil, &out); err != nil {
		return nil, err
	}

	return out.Items, nil
}

// SearchTerm is something searched for: how many times, and how many of those found nothing.
type SearchTerm struct {
	Query    string `json:"query"`
	Searches int64  `json:"searches"`
	Empty    int64  `json:"empty"`
}

// SearchOptions narrows Searches. Zero values use the service's defaults: the last 7 days, the 50
// most frequent.
type SearchOptions struct {
	// From and To are UTC days, "YYYY-MM-DD".
	From, To string
	// Empty leaves only searches that found nothing.
	Empty bool
	Limit int
}

// Searches reports what was searched for in a database. enabled is false if the database does not
// keep it (DatabaseConfig.SearchLog). It does not wake the database.
func (c *Client) Searches(ctx context.Context, dbID string, o SearchOptions) (items []SearchTerm, enabled bool, err error) {
	q := url.Values{"empty": {strconv.FormatBool(o.Empty)}}
	if o.From != "" {
		q.Set("from", o.From)
	}

	if o.To != "" {
		q.Set("to", o.To)
	}

	if o.Limit > 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}

	var out struct {
		Enabled bool         `json:"enabled"`
		Items   []SearchTerm `json:"items"`
	}
	_, err = c.do(ctx, "GET", "/v1/databases/"+dbID+"/searches?"+q.Encode(), nil, nil, &out)

	return out.Items, out.Enabled, err
}

// MetricPoint is what a database used over one span. MemoryBytes and CPUCores are nil where the
// host cannot measure them.
type MetricPoint struct {
	Time        time.Time `json:"time"`
	MemoryBytes *int64    `json:"memory_bytes,omitempty"`
	CPUCores    *float64  `json:"cpu_cores,omitempty"`
	StoreBytes  int64     `json:"store_bytes"`
	Documents   int64     `json:"documents"`
}

// Metrics is a database's usage over a range, with what its plan lets it use (zero when it is left
// to the host).
type Metrics struct {
	Range            string        `json:"range"`
	StepSeconds      int           `json:"step_seconds"`
	MemoryLimitBytes int64         `json:"memory_limit_bytes"`
	CPULimit         float64       `json:"cpu_limit"`
	Points           []MetricPoint `json:"points"`
}

// Metrics reports how much memory and CPU a database used, and how big its store was, over the
// last "1h", "24h" (the default when empty) or "7d". Spans when it was stopped have no points. It
// does not wake the database.
func (c *Client) Metrics(ctx context.Context, dbID, rng string) (*Metrics, error) {
	path := "/v1/databases/" + dbID + "/metrics"
	if rng != "" {
		path += "?range=" + url.QueryEscape(rng)
	}

	var out Metrics
	if _, err := c.do(ctx, "GET", path, nil, nil, &out); err != nil {
		return nil, err
	}

	return &out, nil
}
