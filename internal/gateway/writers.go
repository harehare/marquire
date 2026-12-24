package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
)

// writers remembers whose changes to a branch the store has already been told of, so that only
// a person's first one costs a write.
type writers struct {
	mu   sync.Mutex
	seen map[writer]bool
}

type writer struct {
	branch ids.DatabaseID
	user   string
}

const maxWriters = 10_000

func (w *writers) has(k writer) bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.seen[k]
}

func (w *writers) add(k writer) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.seen == nil || len(w.seen) >= maxWriters {
		w.seen = map[writer]bool{}
	}
	w.seen[k] = true
}

// noteWriter records that the caller is about to change a branch: they may not approve it.
func (g *Gateway) noteWriter(ctx context.Context, caller *Caller, id ids.DatabaseID) error {
	k := writer{id, caller.UserID}
	if caller.UserID == "" || g.writers.has(k) {
		return nil
	}

	if err := g.Store.AddBranchWriter(ctx, id, caller.UserID); err != nil {
		return err
	}
	g.writers.add(k)

	return nil
}

// branchSQL is the caller to run SQL on a branch as. What only reads runs with the reader's key,
// so that the instance, not the look at the text here, is what makes sure it does; anything else
// counts as a change by the caller.
func (g *Gateway) branchSQL(w http.ResponseWriter, r *http.Request, caller *Caller, id ids.DatabaseID) (*Caller, error) {
	if !caller.Can(gen.DbWrite) && !caller.Can(gen.DbAdmin) {
		return caller, nil
	}

	if readsOnly(w, r) {
		return readOnly(caller), nil
	}

	return caller, g.noteWriter(r.Context(), caller, id)
}

// readsOnly says whether every statement of a /sql, batch or transaction request plainly only
// reads, and puts the body back.
func readsOnly(w http.ResponseWriter, r *http.Request) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), errReader{err}))

	var req struct {
		Query      json.RawMessage   `json:"query"`
		Queries    []json.RawMessage `json:"queries"`
		Statements []json.RawMessage `json:"statements"`
	}
	if err != nil || json.Unmarshal(body, &req) != nil {
		return false
	}

	all := append(req.Queries, req.Statements...)
	if req.Query != nil {
		all = append(all, req.Query)
	}

	for _, s := range all {
		if !isRead(statementText(s)) {
			return false
		}
	}

	return len(all) > 0
}

// isRead says whether sql is a single statement of a kind that only reads. When in doubt it is not.
func isRead(sql string) bool {
	sql = strings.TrimRight(strings.TrimSpace(sql), "; \t\r\n")
	if strings.Contains(sql, ";") {
		return false
	}

	word, _, _ := strings.Cut(strings.Join(strings.Fields(sql), " "), " ")
	switch strings.ToUpper(word) {
	case "SELECT", "SHOW", "EXPLAIN", "DESCRIBE":
		return true
	}

	return false
}
