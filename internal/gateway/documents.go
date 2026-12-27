package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/problem"
)

const (
	defaultDocs  = 100
	maxDocs      = 1000
	maxPathRunes = 1000
)

// DocumentInfo describes one document.
type DocumentInfo struct {
	Path  string `json:"path"`
	Title string `json:"title"`
	Tags  string `json:"tags"`
}

// listDocuments answers a page of documents, by path.
func (g *Gateway) listDocuments(w http.ResponseWriter, r *http.Request, orgID ids.OrgID, t target) (failed bool) {
	q := r.URL.Query()
	prefix, after, limit := q.Get("prefix"), q.Get("after"), defaultDocs

	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxDocs {
			g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", fmt.Sprintf("limit must be from 1 to %d", maxDocs))
			return false
		}
		limit = n
	}

	if !pathParam(prefix) || !pathParam(after) {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", fmt.Sprintf("prefix and after must be text of at most %d characters", maxPathRunes))
		return false
	}

	// One more than asked for says whether there is another page.
	sql := "SELECT path, title, tags FROM documents WHERE path LIKE " + sqlText(likeText(prefix)+"%") + ` ESCAPE '\'`
	if after != "" {
		sql += " AND path > " + sqlText(after)
	}
	sql += " ORDER BY path LIMIT " + strconv.Itoa(limit+1)

	docs := []DocumentInfo{}
	if ok, failed := g.read(w, r, orgID, t, sql, &docs); !ok {
		return failed
	}

	out := struct {
		Items     []DocumentInfo `json:"items"`
		NextAfter string         `json:"next_after,omitempty"`
	}{Items: docs}
	if len(docs) > limit {
		out.Items, out.NextAfter = docs[:limit], docs[limit-1].Path
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)

	return false
}

// readDocument answers one document as Markdown, which mq-db makes from its blocks.
func (g *Gateway) readDocument(w http.ResponseWriter, r *http.Request, orgID ids.OrgID, t target) (failed bool) {
	path := r.URL.Query().Get("path")
	if path == "" || !pathParam(path) {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", fmt.Sprintf("path must have from 1 to %d characters", maxPathRunes))
		return false
	}

	if v := r.URL.Query().Get("version"); v != "" {
		return g.readVersion(w, r, t, path, v)
	}

	var found []struct {
		ID int64 `json:"id"`
	}
	if ok, failed := g.read(w, r, orgID, t, "SELECT id FROM documents WHERE path = "+sqlText(path), &found); !ok {
		return failed
	}

	var text []struct {
		Markdown string `json:"markdown"`
	}

	if len(found) > 0 {
		// The path is checked again: the document may have been replaced since.
		sql := "SELECT markdown FROM export_markdown(" + strconv.FormatInt(found[0].ID, 10) + ") WHERE path = " + sqlText(path)
		if ok, failed := g.read(w, r, orgID, t, sql, &text); !ok {
			return failed
		}
	}

	if len(text) == 0 {
		g.problem(w, r, http.StatusNotFound, problem.DocumentNotFound, "Not Found", "no document with that path")
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"path": path, "content": text[0].Markdown})

	return false
}

func pathParam(s string) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= maxPathRunes
}

// likeText is s for a LIKE pattern with ESCAPE '\', where it matches itself.
func likeText(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// read asks the instance and reads the rows into out. If it is not ok the answer has been written,
// and failed says whether that was the instance's doing.
func (g *Gateway) read(w http.ResponseWriter, r *http.Request, orgID ids.OrgID, t target, sql string, out any) (ok, failed bool) {
	began := time.Now()
	status, contentType, answer, err := g.ask(r.Context(), t, sql)
	g.recordInsight(r.Context(), orgID, t.id, sql, time.Since(began), err != nil || status >= 300, int64(len(answer)))

	switch {
	case errors.Is(err, errLargeAnswer):
		g.problem(w, r, http.StatusRequestEntityTooLarge, problem.PayloadTooLarge, "Payload Too Large", fmt.Sprintf("the answer is over %d MiB", maxBatchAnswer>>20))
		return false, false
	case err != nil:
		g.Log.WarnContext(r.Context(), "gateway: documents: database stopped answering", "error", err)
		g.Auth.Problem(w, r, http.StatusServiceUnavailable, problem.UpstreamUnavailable, "Service Unavailable", "the database is not reachable right now; retry", time.Second)

		return false, true
	case status >= 300: // the database's own words, as for /sql
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write(answer)

		return false, status >= 500
	}

	if err := json.Unmarshal(answer, out); err != nil {
		g.Log.ErrorContext(r.Context(), "gateway: documents: unexpected answer", "error", err)
		g.problem(w, r, http.StatusBadGateway, problem.UpstreamUnavailable, "Bad Gateway", "the database gave an answer that could not be read")

		return false, false
	}

	return true, false
}
