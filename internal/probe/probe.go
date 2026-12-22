// Package probe is a synthetic check: it does what a user does (create a database, query it,
// delete it) against a running service and reports whether it worked and how long each step took.
// Run it on a schedule; alert on failures and on slow steps.
package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/ids"
)

type Result struct {
	OK            bool    `json:"ok"`
	CreateSeconds float64 `json:"create_seconds,omitempty"`
	QuerySeconds  float64 `json:"query_seconds,omitempty"`
	DeleteSeconds float64 `json:"delete_seconds,omitempty"`
	Failed        string  `json:"failed_step,omitempty"`
	Error         string  `json:"error,omitempty"`
	Database      string  `json:"database,omitempty"`
}

type Prober struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
	// Timeout bounds each waiting step.
	Timeout time.Duration
	Poll    time.Duration
}

type apiError struct {
	step   string
	status int
	body   string
}

func (e apiError) Error() string { return fmt.Sprintf("%s: HTTP %d %s", e.step, e.status, e.body) }

func (p *Prober) do(ctx context.Context, step, method, path string, body any, hdr map[string]string) (int, http.Header, []byte, error) {
	var rd io.Reader

	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(p.BaseURL, "/")+path, rd)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.Token)

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	for k, v := range hdr {
		req.Header.Set(k, v)
	}

	res, err := p.HTTP.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s: %s", step, scrub(err.Error(), p.Token))
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))

	return res.StatusCode, res.Header, b, nil
}

func scrub(s, secret string) string {
	if secret == "" {
		return s
	}

	return strings.ReplaceAll(s, secret, "[redacted]")
}

// Run does one create, query, delete cycle. A database it created is deleted even if a later
// step fails, so a failing probe does not accumulate databases.
func (p *Prober) Run(ctx context.Context) Result {
	if p.HTTP == nil {
		p.HTTP = &http.Client{Timeout: 30 * time.Second}
	}

	if p.Timeout == 0 {
		p.Timeout = 2 * time.Minute
	}

	if p.Poll == 0 {
		p.Poll = 500 * time.Millisecond
	}
	var r Result
	name := "probe-" + ids.Random(5)
	var id string
	step := ""
	fail := func(err error) Result {
		r.OK, r.Failed, r.Error = false, step, scrub(err.Error(), p.Token)
		if id != "" {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.Timeout)
			defer cancel()
			_ = p.remove(cctx, id)
		}

		return r
	}

	step = "create"
	start := time.Now()

	code, _, b, err := p.do(ctx, step, "POST", "/v1/databases", map[string]string{"name": name}, map[string]string{"Idempotency-Key": "probe-" + ids.Random(12)})
	if err != nil {
		return fail(err)
	}

	if code != http.StatusAccepted {
		return fail(apiError{step, code, snippet(b)})
	}
	var op struct{ ID, Resource string }
	_ = json.Unmarshal(b, &op)
	id = strings.TrimPrefix(op.Resource, "databases/")
	r.Database = id

	if err := p.waitOperation(ctx, step, op.ID); err != nil {
		return fail(err)
	}
	r.CreateSeconds = time.Since(start).Seconds()

	step = "query"
	start = time.Now()

	code, _, b, err = p.do(ctx, step, "POST", "/v1/databases/"+id+"/sql", map[string]string{"query": "SELECT 1 AS probe"}, nil)
	for i := 0; err == nil && code == http.StatusServiceUnavailable && i < 5; i++ { // cold start: the API says retry
		time.Sleep(time.Second)
		code, _, b, err = p.do(ctx, step, "POST", "/v1/databases/"+id+"/sql", map[string]string{"query": "SELECT 1 AS probe"}, nil)
	}

	if err != nil {
		return fail(err)
	}

	if code != http.StatusOK {
		return fail(apiError{step, code, snippet(b)})
	}
	r.QuerySeconds = time.Since(start).Seconds()

	step = "delete"
	start = time.Now()

	if err := p.remove(ctx, id); err != nil {
		return fail(err)
	}
	id = ""
	r.DeleteSeconds = time.Since(start).Seconds()
	r.OK = true

	return r
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200]
	}

	return s
}

func (p *Prober) remove(ctx context.Context, id string) error {
	code, hdr, _, err := p.do(ctx, "delete", "GET", "/v1/databases/"+id, nil, nil)
	if err != nil {
		return err
	}

	if code == http.StatusNotFound {
		return nil
	}

	code, _, b, err := p.do(ctx, "delete", "DELETE", "/v1/databases/"+id+"?purge=true", nil, map[string]string{"If-Match": hdr.Get("ETag"), "Idempotency-Key": "probe-" + ids.Random(12)})
	if err != nil {
		return err
	}

	if code != http.StatusAccepted {
		return apiError{"delete", code, snippet(b)}
	}
	var op struct{ ID string }
	_ = json.Unmarshal(b, &op)

	return p.waitOperation(ctx, "delete", op.ID)
}

func (p *Prober) waitOperation(ctx context.Context, step, id string) error {
	deadline := time.Now().Add(p.Timeout)
	for time.Now().Before(deadline) {
		code, _, b, err := p.do(ctx, step, "GET", "/v1/operations/"+id, nil, nil)
		if err != nil {
			return err
		}

		if code != http.StatusOK {
			return apiError{step, code, snippet(b)}
		}
		var op struct {
			State string
			Error *struct{ Detail string }
		}

		_ = json.Unmarshal(b, &op)
		switch op.State {
		case "succeeded":
			return nil
		case "failed", "cancelled":
			msg := op.State
			if op.Error != nil {
				msg += ": " + op.Error.Detail
			}

			return fmt.Errorf("%s: operation %s", step, msg)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(p.Poll):
		}
	}

	return fmt.Errorf("%s: operation did not finish within %s", step, p.Timeout)
}
