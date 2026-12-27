package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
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

	semantic := t.semantic && g.Embed != nil
	pool := limit

	if semantic {
		pool = max(limit, minPool)
	}

	var (
		near    []SearchHit
		nearErr error
		wg      sync.WaitGroup
	)

	if semantic {
		wg.Go(func() { near, nearErr = g.similar(r.Context(), t, words, pool) })
	}

	sql := searchSQL(words, pool)
	began := time.Now()
	status, contentType, answer, err := g.ask(r.Context(), t, sql)
	g.recordInsight(r.Context(), orgID, t.id, sql, time.Since(began), err != nil || status >= 300, int64(len(answer)))
	wg.Wait()

	switch {
	case errors.Is(err, errLargeAnswer):
		g.problem(w, r, http.StatusRequestEntityTooLarge, problem.PayloadTooLarge, "Payload Too Large", fmt.Sprintf("the matches are over %d MiB; ask for fewer with limit", maxBatchAnswer>>20))
		return false
	case err != nil:
		g.Log.WarnContext(r.Context(), "gateway: search: database stopped answering", "error", err)
		g.Auth.Problem(w, r, http.StatusServiceUnavailable, problem.UpstreamUnavailable, "Service Unavailable", "the database is not reachable right now; retry", time.Second)

		return true
	case status >= 300: // the database's own words, as for /sql
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write(answer)

		return status >= 500
	}

	hits := []SearchHit{}
	if err := json.Unmarshal(answer, &hits); err != nil {
		g.Log.ErrorContext(r.Context(), "gateway: search: unexpected answer", "error", err)
		g.problem(w, r, http.StatusBadGateway, problem.UpstreamUnavailable, "Bad Gateway", "the database gave an answer that could not be read")

		return false
	}

	// That one database of several has nothing is no sign that something is missing.
	if t.logSearches && (len(hits) > 0 || visitOf(r.Context()) == nil) {
		g.recordSearch(orgID, t.id, words, len(hits) > 0)
	}

	if semantic {
		// Without vectors (not made yet, or the API is down) the words still find something.
		if nearErr != nil {
			g.Log.WarnContext(r.Context(), "gateway: semantic search", "database", t.id, "error", nearErr)
		}
		semantic = nearErr == nil && len(near) > 0

		if semantic {
			hits = fuse(limit, hits, near)
		} else {
			hits = hits[:min(limit, len(hits))]
		}
		g.syncVectors(orgID, t.id, false)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": hits, "semantic": semantic})

	return false
}

const hitColumns = "d.path AS path, split_part(b.anchor, '::', 1) AS section, b.block_type AS block_type, b.content AS content, " +
	"b.depth AS depth, b.lang AS lang, b.pre AS pre"

// searchSQL is the query of `mq-db find`: blocks that match by word, ranked by BM25, and those
// that hold the words as they are written, which finds them inside a run of Japanese or Chinese.
func searchSQL(words string, limit int) string {
	q := sqlText(words)
	like := sqlText("%" + likeText(words) + "%")

	return "SELECT " + hitColumns + ", bm25(b.content, " + q + ") AS score " +
		"FROM blocks b JOIN documents d ON d.id = b.document_id " +
		"WHERE match(b.content, " + q + ") OR b.content LIKE " + like + ` ESCAPE '\' ` +
		"ORDER BY score DESC, d.path, b.pre LIMIT " + strconv.Itoa(limit)
}
