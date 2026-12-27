package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

const (
	defaultHitsEach  = 5
	maxHitsEach      = 50
	maxSearched      = 100 // databases in one search
	searchedAtOnce   = 8
	searchAllWithin  = 45 * time.Second // proxies commonly give up at 60
	reasonNotRunning = "not_running"
	reasonTooMany    = "too_many"
)

type searchedDB struct {
	ID       ids.DatabaseID `json:"database_id"`
	Name     string         `json:"name"`
	Items    []SearchHit    `json:"items"`
	Semantic bool           `json:"semantic"`
}

type skippedDB struct {
	ID     ids.DatabaseID `json:"database_id"`
	Name   string         `json:"name"`
	Reason string         `json:"reason"`
}

type failedDB struct {
	ID     ids.DatabaseID `json:"database_id"`
	Name   string         `json:"name"`
	Status int            `json:"status"`
	Detail string         `json:"detail"`
}

type searchAllAnswer struct {
	Databases []searchedDB `json:"databases"`
	Skipped   []skippedDB  `json:"skipped"`
	Failed    []failedDB   `json:"failed"`
}

// visit is one database's part in a search of several.
type visit struct {
	wake bool
	// asleep is set when the database was not running, and was left so.
	asleep bool
	// embed makes the vector of the words once for all of them.
	embed func() ([][]float32, error)
}

type visitKey struct{}

func visitOf(ctx context.Context) *visit {
	v, _ := ctx.Value(visitKey{}).(*visit)
	return v
}

// answerBuffer keeps an answer instead of sending it.
type answerBuffer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *answerBuffer) Header() http.Header { return b.header }

func (b *answerBuffer) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *answerBuffer) Write(p []byte) (int, error) {
	b.WriteHeader(http.StatusOK)
	return b.body.Write(p)
}

// searchAll searches the caller's databases. Each goes through serve as a search of its own, so
// what a token may do, the limits and the counting are the same as for one.
func (g *Gateway) searchAll(w http.ResponseWriter, r *http.Request) {
	caller, _, no := g.authenticate(w, r)
	if no != nil {
		g.Auth.Problem(w, r, no.status, no.code, no.title, no.detail, no.retryAfter)
		return
	}

	if caller == nil {
		return
	}

	if !caller.Can(gen.DbRead) {
		g.problem(w, r, http.StatusForbidden, problem.Forbidden, "Forbidden", "token lacks scope "+string(gen.DbRead))
		return
	}

	var req struct {
		Query       string           `json:"query"`
		Limit       *int             `json:"limit"`
		Wake        bool             `json:"wake"`
		DatabaseIDs []ids.DatabaseID `json:"database_ids"`
	}

	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&req); err != nil {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", `send {"query": "words", "limit": 5, "wake": false, "database_ids": []}`)
		return
	}

	if words := strings.TrimSpace(req.Query); words == "" || utf8.RuneCountInString(words) > maxSearchRunes {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", fmt.Sprintf("query must have from 1 to %d characters", maxSearchRunes))
		return
	}

	limit := defaultHitsEach
	if req.Limit != nil {
		limit = *req.Limit
	}

	if limit < 1 || limit > maxHitsEach || len(req.DatabaseIDs) > maxSearched {
		g.problem(w, r, http.StatusBadRequest, problem.BadRequest, "Bad Request", fmt.Sprintf("limit must be from 1 to %d, and database_ids at most %d", maxHitsEach, maxSearched))
		return
	}

	dbs, no := g.searchable(r.Context(), caller, req.DatabaseIDs)
	if no != nil {
		g.Auth.Problem(w, r, no.status, no.code, no.title, no.detail, no.retryAfter)
		return
	}

	// Said once, rather than for every database.
	if spent, limit := g.spent(r.Context(), caller.OrgID); spent {
		no := refuseQuota(limit)
		g.Auth.Problem(w, r, no.status, no.code, no.title, no.detail, no.retryAfter)

		return
	}

	out := searchAllAnswer{Databases: []searchedDB{}, Skipped: []skippedDB{}, Failed: []failedDB{}}
	for _, d := range dbs[min(len(dbs), maxSearched):] {
		out.Skipped = append(out.Skipped, skippedDB{d.ID, d.Name, reasonTooMany})
	}
	dbs = dbs[:min(len(dbs), maxSearched)]

	ctx, cancel := context.WithTimeout(r.Context(), searchAllWithin)
	defer cancel()

	embed := sync.OnceValues(func() ([][]float32, error) {
		ectx, cancel := context.WithTimeout(ctx, embedQueryWithin)
		defer cancel()

		return g.Embed.Embed(ectx, []string{strings.TrimSpace(req.Query)})
	})

	body, err := json.Marshal(map[string]any{"query": req.Query, "limit": limit})
	if err != nil {
		g.problem(w, r, http.StatusInternalServerError, problem.Internal, "Internal Server Error", "internal error")
		return
	}

	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		slots = make(chan struct{}, searchedAtOnce)
	)

	for _, d := range dbs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()

			v := &visit{wake: req.Wake, embed: embed}
			ans := g.searchOne(r, context.WithValue(ctx, visitKey{}, v), d.ID, body)

			mu.Lock()
			defer mu.Unlock()

			if ans.header.Get("X-Marquire-Over-Limit") != "" {
				w.Header().Set("X-Marquire-Over-Limit", "true")
			}

			found := searchedDB{ID: d.ID, Name: d.Name}

			switch {
			case v.asleep:
				out.Skipped = append(out.Skipped, skippedDB{d.ID, d.Name, reasonNotRunning})
			case ans.status == http.StatusOK && json.Unmarshal(ans.body.Bytes(), &found) == nil:
				out.Databases = append(out.Databases, found)
			default:
				out.Failed = append(out.Failed, whyFailed(d, ans))
			}
		})
	}
	wg.Wait()

	if r.Context().Err() != nil {
		return // the caller has gone
	}

	// Scores of different databases do not compare: they depend on how rare a word is in each. So
	// each keeps its own list, those with a match first.
	slices.SortFunc(out.Databases, func(a, b searchedDB) int {
		return cmp.Or(cmp.Compare(min(len(b.Items), 1), min(len(a.Items), 1)), cmp.Compare(a.Name, b.Name))
	})
	slices.SortFunc(out.Skipped, func(a, b skippedDB) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(out.Failed, func(a, b failedDB) int { return cmp.Compare(a.Name, b.Name) })

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// searchable is the active databases the caller may use: those named, or all but the branches,
// which mostly hold what their database does.
func (g *Gateway) searchable(ctx context.Context, caller *Caller, only []ids.DatabaseID) ([]store.Database, *refusal) {
	var out []store.Database

	named := map[ids.DatabaseID]bool{}
	for _, id := range only {
		named[id] = true
	}

	page := store.Page{Size: 100}
	for {
		dbs, next, err := g.Store.ListDatabases(ctx, caller.OrgID, page)
		if err != nil {
			g.Log.ErrorContext(ctx, "gateway: search: list databases", "error", err)
			return nil, refuseStoreUnavailable
		}

		for _, d := range dbs {
			if caller.CanUseDatabase != nil && !caller.CanUseDatabase(d.ID) {
				continue
			}

			wanted := named[d.ID] || (len(only) == 0 && d.BranchedFrom == "")
			delete(named, d.ID)

			if wanted && d.State == store.DatabaseActive {
				out = append(out, d)
			}
		}

		if next == nil {
			break
		}
		page.After = next
	}

	if len(named) > 0 {
		return nil, refuseNotFound
	}

	return out, nil
}

func (g *Gateway) searchOne(r *http.Request, ctx context.Context, id ids.DatabaseID, body []byte) (ans *answerBuffer) {
	ans = &answerBuffer{header: http.Header{}}

	// Outside the goroutine of the request nothing else would keep a panic from ending the process.
	defer func() {
		if p := recover(); p != nil {
			g.Log.ErrorContext(ctx, "gateway: search: panic", "database", id, "panic", p)

			ans = &answerBuffer{header: http.Header{}, status: http.StatusInternalServerError}
		}
	}()

	sub := r.Clone(ctx)
	sub.Body, sub.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	sub.SetPathValue("id", string(id))
	g.serve(ans, sub, routeSearch)

	return ans
}

func whyFailed(d store.Database, ans *answerBuffer) failedDB {
	f := failedDB{ID: d.ID, Name: d.Name, Status: ans.status, Detail: "the database did not answer in time"}
	if ans.status == 0 { // nothing was written: time ran out
		f.Status = http.StatusServiceUnavailable
		return f
	}

	var p struct{ Detail, Error string }
	if json.Unmarshal(ans.body.Bytes(), &p) == nil && cmp.Or(p.Detail, p.Error) != "" {
		f.Detail = cmp.Or(p.Detail, p.Error)
	} else {
		f.Detail = "the search failed"
	}

	return f
}
