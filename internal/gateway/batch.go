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

// Limits of one batch.
const (
	maxBatchStatements = 50
	maxBatchAnswer     = 8 << 20 // all the answers together; the rest are not run
)

// batchResult is the answer to one statement of a batch.
type batchResult struct {
	// Status is what the database answered.
	Status int `json:"status"`
	// Body is its answer: JSON as it came, or text.
	Body json.RawMessage `json:"body"`
}

// BatchResponse is the answer of POST /v1/databases/{id}/sql/batch.
type BatchResponse struct {
	// Results has one entry for each statement that was run, in order. A statement that failed ends
	// the batch unless continue_on_error was set.
	Results []batchResult `json:"results"`
	// Completed is how many statements succeeded.
	Completed int `json:"completed"`
	// Stopped says why fewer ran than were sent: "error", "quota" or "size". Absent if all ran.
	Stopped string `json:"stopped,omitempty"`
}

// sqlBatch runs several SQL statements in one request, in order, on one connection to the
// database. It saves the round trips through the gateway, which is what dominates a run of small
// statements. It is not a transaction (see sqlTransaction): statements that succeeded before a
// failure stay done. Each statement is a query for the monthly allowance and the usage report,
// and is run with the key the caller's scopes allow, so a reader's writes are refused by mq-db.
func (g *Gateway) sqlBatch(w http.ResponseWriter, r *http.Request, orgID ids.OrgID, t target) (failed bool) {
	var req struct {
		Queries         []string `json:"queries"`
		ContinueOnError bool     `json:"continue_on_error"`
	}

	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			g.problem(w, r, http.StatusRequestEntityTooLarge, problem.PayloadTooLarge, "Payload Too Large", "the request is over 1 MiB")
			return false
		}
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", `send {"queries": ["SELECT ...", ...]}`)

		return false
	}

	if n := len(req.Queries); n == 0 || n > maxBatchStatements {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", fmt.Sprintf("send from 1 to %d queries", maxBatchStatements))
		return false
	}

	for i, q := range req.Queries {
		if q == "" {
			g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", fmt.Sprintf("query %d is empty", i))
			return false
		}
	}

	var res BatchResponse

	res.Results = []batchResult{}
	size := 0

	for i, q := range req.Queries {
		if i > 0 {
			// The first was admitted and will be counted by the request itself; each later one
			// is a query of its own, or a batch would be a way round the allowance.
			if ok, _, _ := g.admit(r.Context(), orgID); !ok {
				res.Stopped = "quota"
				break
			}
		}
		body, _ := json.Marshal(map[string]string{"query": q})

		up, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upstreamURL(t.addr, "/sql").String(), bytes.NewReader(body))
		if err != nil {
			g.problem(w, r, http.StatusInternalServerError, problem.Internal, "Internal Server Error", "internal error")
			return false
		}
		up.Header.Set("Authorization", "Bearer "+t.key)
		up.Header.Set("Content-Type", "application/json")

		began := time.Now()
		resp, err := g.proxy.Transport.RoundTrip(up)
		if err != nil {
			g.Log.WarnContext(r.Context(), "gateway: batch: database stopped answering", "error", err)
			g.problem(w, r, http.StatusBadGateway, problem.UpstreamUnavailable, "Bad Gateway", fmt.Sprintf("the database stopped answering after %d of %d statements; retry", len(res.Results), len(req.Queries)))

			return true
		}

		answer, rerr := io.ReadAll(io.LimitReader(resp.Body, maxBatchAnswer+1))
		resp.Body.Close()

		if rerr != nil || len(answer) > maxBatchAnswer-size {
			g.problem(w, r, http.StatusRequestEntityTooLarge, problem.PayloadTooLarge, "Payload Too Large", fmt.Sprintf("the answers are over %d MiB together; run fewer statements, or ask for less", maxBatchAnswer>>20))
			return false
		}

		if resp.StatusCode >= 500 {
			g.problem(w, r, http.StatusBadGateway, problem.UpstreamUnavailable, "Bad Gateway", fmt.Sprintf("the database answered %d to statement %d; retry", resp.StatusCode, i))
			return true
		}
		size += len(answer)
		g.recordInsight(r.Context(), orgID, t.id, q, time.Since(began), resp.StatusCode >= 300, int64(len(answer)))

		if i > 0 {
			g.record(orgID, t.id, false, int64(len(answer)))
		}
		res.Results = append(res.Results, batchResult{Status: resp.StatusCode, Body: asJSON(answer)})

		if resp.StatusCode >= 300 {
			if !req.ContinueOnError {
				res.Stopped = "error"
				break
			}

			continue
		}
		res.Completed++
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)

	return false
}

// asJSON makes an answer fit in a JSON document: as it is if it is JSON, else as a string.
func asJSON(b []byte) json.RawMessage {
	if json.Valid(b) && len(bytes.TrimSpace(b)) > 0 {
		return json.RawMessage(bytes.TrimSpace(b))
	}
	s, _ := json.Marshal(string(b))

	return s
}
