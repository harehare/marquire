package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/problem"
)

const (
	defaultHits    = 20
	maxHits        = 1000
	maxSearchRunes = 1000
)

// SearchHit is a block that matched a search.
type SearchHit struct {
	Path string `json:"path"`
	// Section is the slugs of the headings above the block, such as "deploy/rollback".
	Section   string  `json:"section"`
	BlockType string  `json:"block_type"`
	Content   string  `json:"content"`
	Depth     int     `json:"depth"`
	Lang      string  `json:"lang"`
	Pre       int     `json:"pre"`
	Score     float64 `json:"score"`
}

// search finds the blocks that hold some words. The statement is made here and only reads, so
// the route always runs with the reader's key (see route.reads).
func (g *Gateway) search(w http.ResponseWriter, r *http.Request, orgID ids.OrgID, t target) (failed bool) {
	var req struct {
		Query string `json:"query"`
		Limit *int   `json:"limit"`
	}

	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			g.problem(w, r, http.StatusRequestEntityTooLarge, problem.PayloadTooLarge, "Payload Too Large", "the request is over 1 MiB")
			return false
		}
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", `send {"query": "words", "limit": 20}`)

		return false
	}

	words := strings.TrimSpace(req.Query)
	if words == "" || utf8.RuneCountInString(words) > maxSearchRunes {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", fmt.Sprintf("query must have from 1 to %d characters", maxSearchRunes))
		return false
	}

	limit := defaultHits
	if req.Limit != nil {
		limit = *req.Limit
	}

	if limit < 1 || limit > maxHits {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", fmt.Sprintf("limit must be from 1 to %d", maxHits))
		return false
	}

	sql := searchSQL(words, limit)
	body, _ := json.Marshal(map[string]string{"query": sql})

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
		g.Log.WarnContext(r.Context(), "gateway: search: database stopped answering", "error", err)
		g.Auth.Problem(w, r, http.StatusServiceUnavailable, problem.UpstreamUnavailable, "Service Unavailable", "the database is not reachable right now; retry", time.Second)

		return true
	}
	defer resp.Body.Close()

	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxBatchAnswer+1))
	g.recordInsight(r.Context(), orgID, t.id, sql, time.Since(began), err != nil || resp.StatusCode >= 300, int64(len(answer)))

	if err != nil {
		g.problem(w, r, http.StatusBadGateway, problem.UpstreamUnavailable, "Bad Gateway", "the database stopped answering; retry")
		return true
	}

	if len(answer) > maxBatchAnswer {
		g.problem(w, r, http.StatusRequestEntityTooLarge, problem.PayloadTooLarge, "Payload Too Large", fmt.Sprintf("the matches are over %d MiB; ask for fewer with limit", maxBatchAnswer>>20))
		return false
	}

	// What the database says of a statement it would not run is its to say, as for /sql.
	if resp.StatusCode >= 300 {
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(answer)

		return resp.StatusCode >= 500
	}

	hits := []SearchHit{}
	if err := json.Unmarshal(answer, &hits); err != nil {
		g.Log.ErrorContext(r.Context(), "gateway: search: unexpected answer", "error", err)
		g.problem(w, r, http.StatusBadGateway, problem.UpstreamUnavailable, "Bad Gateway", "the database gave an answer that could not be read")

		return false
	}

	if t.logSearches {
		g.recordSearch(orgID, t.id, words, len(hits) > 0)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": hits})

	return false
}

// searchSQL is the query of `mq-db find`: blocks that match by word, ranked by BM25, and those
// that hold the words as they are written, which finds them inside a run of Japanese or Chinese.
func searchSQL(words string, limit int) string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	q := quote(words)
	like := quote("%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(words) + "%")

	return "SELECT d.path AS path, split_part(b.anchor, '::', 1) AS section, b.block_type AS block_type, b.content AS content, " +
		"b.depth AS depth, b.lang AS lang, b.pre AS pre, bm25(b.content, " + q + ") AS score " +
		"FROM blocks b JOIN documents d ON d.id = b.document_id " +
		"WHERE match(b.content, " + q + ") OR b.content LIKE " + like + ` ESCAPE '\' ` +
		"ORDER BY score DESC, d.path, b.pre LIMIT " + strconv.Itoa(limit)
}
