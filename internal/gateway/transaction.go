package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/problem"
)

// sqlTransaction relays statements that take effect together or not at all. It is answered here
// rather than proxied as it is because each statement is a query for the monthly allowance, and
// all of them have to fit before any is run.
func (g *Gateway) sqlTransaction(w http.ResponseWriter, r *http.Request, orgID ids.OrgID, t target) (failed bool) {
	body, err := io.ReadAll(r.Body)

	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		g.problem(w, r, http.StatusRequestEntityTooLarge, problem.PayloadTooLarge, "Payload Too Large", "the request is over 1 MiB")
		return false
	}

	// Only what is counted and shown is read here; the database checks the rest.
	var req struct {
		Statements []json.RawMessage `json:"statements"`
	}
	if err != nil || json.Unmarshal(body, &req) != nil {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", `send {"statements": ["INSERT ...", {"query": "...", "params": []}]}`)
		return false
	}

	n := len(req.Statements)
	if n == 0 || n > maxBatchStatements {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", fmt.Sprintf("send from 1 to %d statements", maxBatchStatements))
		return false
	}

	// The request itself was admitted as one query.
	for i := 1; i < n; i++ {
		if ok, limit, _ := g.admit(r.Context(), orgID); !ok {
			g.problem(w, r, http.StatusForbidden, problem.QuotaExceeded, "Quota Exceeded",
				fmt.Sprintf("the plan allows at most %d queries per month, and this transaction does not fit", limit))

			return false
		}
	}

	up, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upstreamURL(t.addr, "/sql/transaction").String(), bytes.NewReader(body))
	if err != nil {
		g.problem(w, r, http.StatusInternalServerError, problem.Internal, "Internal Server Error", "internal error")
		return false
	}
	up.Header.Set("Authorization", "Bearer "+t.key)
	up.Header.Set("Content-Type", "application/json")

	began := time.Now()

	resp, err := g.proxy.Transport.RoundTrip(up)
	if err != nil {
		g.Log.WarnContext(r.Context(), "gateway: transaction: database stopped answering", "error", err)
		g.problem(w, r, http.StatusBadGateway, problem.UpstreamUnavailable, "Bad Gateway", "the database stopped answering; whether the transaction took effect is not known")

		return true
	}
	defer resp.Body.Close()

	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxBatchAnswer+1))
	if err != nil || len(answer) > maxBatchAnswer {
		g.problem(w, r, http.StatusBadGateway, problem.UpstreamUnavailable, "Bad Gateway",
			fmt.Sprintf("the answer could not be read or is over %d MiB; the transaction may have taken effect", maxBatchAnswer>>20))

		return false
	}

	// Each statement is noted with its share of the time.
	took := time.Since(began) / time.Duration(n)

	for i, s := range req.Statements {
		if i > 0 {
			g.record(orgID, t.id, false, 0)
		}

		if q := statementText(s); q != "" {
			g.recordInsight(r.Context(), orgID, t.id, q, took, resp.StatusCode >= 300, 0)
		}
	}

	contentType := resp.Header.Get("Content-Type")
	if resp.StatusCode >= 400 && resp.StatusCode < 500 && len(answer) <= maxRefusal {
		answer, contentType = refusalProblem(resp.StatusCode, answer), "application/problem+json"
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Server-Timing", serverTiming(took*time.Duration(n)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(answer)

	return resp.StatusCode >= 500
}

// statementText is the SQL of a statement given as text or as {query, params}.
func statementText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}

	var bound struct {
		Query string `json:"query"`
	}
	_ = json.Unmarshal(raw, &bound)

	return bound.Query
}
