package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/harehare/marquire/internal/embed"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// Embedder makes the vectors semantic search ranks by.
type Embedder interface {
	ID() string
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

const (
	vectorTable = "marquire_embeddings" // in the database itself, keyed by content_hash

	embedBatch       = 64
	maxEmbedRunes    = 4000
	maxInsertBytes   = 512 << 10 // mq-db takes about 1 MiB
	embedQueryWithin = 5 * time.Second
	syncWithin       = 30 * time.Minute
	recheckEvery     = 30 * time.Second // merges and SQL change documents unseen
	maxSyncs         = 2

	minPool = 100
	rrfK    = 60 // of the paper on reciprocal rank fusion
)

// syncs is which databases are having their vectors brought up to date.
type syncs struct {
	mu      sync.Mutex
	running map[ids.DatabaseID]bool // true: documents changed since it began
	checked map[ids.DatabaseID]time.Time
	slots   chan struct{}
}

func newSyncs() *syncs {
	return &syncs{running: map[ids.DatabaseID]bool{}, checked: map[ids.DatabaseID]time.Time{}, slots: make(chan struct{}, maxSyncs)}
}

func (s *syncs) begin(id ids.DatabaseID, changed bool, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if again, on := s.running[id]; on {
		s.running[id] = again || changed
		return false
	}

	if !changed && now.Sub(s.checked[id]) < recheckEvery {
		return false
	}
	s.running[id] = false

	return true
}

// next says whether to go round again. If not, the sync has ended.
func (s *syncs) next(id ids.DatabaseID, now time.Time, failed bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running[id] && !failed {
		s.running[id] = false
		return true
	}
	delete(s.running, id)
	s.checked[id] = now

	return false
}

func (s *syncs) prune(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for id, at := range s.checked {
		if now.Sub(at) >= recheckEvery {
			delete(s.checked, id)
		}
	}
}

// syncVectors starts embedding, in the background, the blocks that have no vector yet.
func (g *Gateway) syncVectors(orgID ids.OrgID, id ids.DatabaseID, changed bool) {
	if g.Embed == nil || !g.syncs.begin(id, changed, g.Now()) {
		return
	}

	go func() {
		g.syncs.slots <- struct{}{}
		defer func() { <-g.syncs.slots }()

		for {
			ctx, cancel := context.WithTimeout(context.Background(), syncWithin)
			err := g.syncOnce(ctx, orgID, id)
			cancel()

			if err != nil {
				g.Log.Warn("gateway: embed documents", "database", id, "error", err)
			}

			if !g.syncs.next(id, g.Now(), err != nil) {
				return
			}
		}
	}()
}

func (g *Gateway) syncOnce(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()

	if ok, _ := g.reserve(ctx, orgID, id, 0); !ok || g.hostLow(ctx, id) {
		return errors.New("no room for more vectors")
	}

	in, err := g.Store.GetInstance(ctx, id)
	if err != nil {
		return err
	}

	if in.Run != store.RunRunning || in.Phase != store.PhaseRunning {
		return nil // the next search starts it and asks again
	}

	key, err := g.key(in.DataKey)
	if err != nil {
		return err
	}

	if !g.begin(id) {
		return errors.New("the database is busy")
	}
	defer g.end(id)

	return g.embedMissing(ctx, target{id: id, addr: in.Addr, key: key})
}

func (g *Gateway) embedMissing(ctx context.Context, t target) error {
	model := sqlText(g.Embed.ID())

	if err := g.run(ctx, t, "CREATE TABLE IF NOT EXISTS "+vectorTable+" (content_hash TEXT, embedding TEXT, model TEXT)", nil); err != nil {
		return err
	}

	const gone = "content_hash NOT IN (SELECT content_hash FROM blocks)"

	var n []struct{ Total, Other, Stale int }
	if err := g.run(ctx, t, "SELECT COUNT(*) AS total, SUM(CASE WHEN model <> "+model+" THEN 1 ELSE 0 END) AS other, SUM(CASE WHEN "+gone+" THEN 1 ELSE 0 END) AS stale FROM "+vectorTable, &n); err != nil {
		return err
	}

	if len(n) == 1 && n[0].Other > 0 {
		if err := g.run(ctx, t, "DELETE FROM "+vectorTable+" WHERE model <> "+model, nil); err != nil {
			return err
		}
	}

	// A few stale rows do no harm, and deleting rewrites the table.
	if len(n) == 1 && n[0].Stale*10 > n[0].Total {
		if err := g.run(ctx, t, "DELETE FROM "+vectorTable+" WHERE "+gone, nil); err != nil {
			return err
		}
	}

	last := ""

	for {
		var todo []struct {
			Hash    string `json:"content_hash"`
			Content string `json:"content"`
		}
		if err := g.run(ctx, t, "SELECT DISTINCT content_hash, content FROM blocks WHERE block_type NOT IN ('yaml', 'toml') AND trim(content) <> '' "+
			"AND content_hash NOT IN (SELECT content_hash FROM "+vectorTable+") ORDER BY content_hash LIMIT "+strconv.Itoa(embedBatch), &todo); err != nil {
			return err
		}

		if len(todo) == 0 {
			return nil
		}

		if todo[0].Hash == last {
			return errors.New("the vectors written do not show")
		}
		last = todo[0].Hash

		texts := make([]string, len(todo))
		for i, x := range todo {
			texts[i] = cutRunes(x.Content, maxEmbedRunes)
		}

		vs, err := g.embedAll(ctx, texts)
		if err != nil {
			return err
		}

		var rows []string
		size := 0

		flush := func() error {
			if len(rows) == 0 {
				return nil
			}
			err := g.run(ctx, t, "INSERT INTO "+vectorTable+" (content_hash, embedding, model) VALUES "+strings.Join(rows, ", "), nil)
			rows, size = rows[:0], 0

			return err
		}

		for i, x := range todo {
			row := "(" + sqlText(x.Hash) + ", '" + vectorText(vs[i]) + "', " + model + ")"
			if size+len(row) > maxInsertBytes {
				if err := flush(); err != nil {
					return err
				}
			}
			rows = append(rows, row)
			size += len(row)
		}

		if err := flush(); err != nil {
			return err
		}
	}
}

// embedAll leaves an empty vector for a text the API refuses on its own, so that one block does
// not hold up the rest. If it refuses them all, the settings are wrong, not the texts.
func (g *Gateway) embedAll(ctx context.Context, texts []string) ([][]float32, error) {
	vs, err := g.Embed.Embed(ctx, texts)
	if !errors.Is(err, embed.ErrRefused) {
		return vs, err
	}

	vs, refused := make([][]float32, len(texts)), 0

	for i, s := range texts {
		one, err := g.Embed.Embed(ctx, []string{s})

		switch {
		case errors.Is(err, embed.ErrRefused):
			refused++
		case err != nil:
			return nil, err
		default:
			vs[i] = one[0]
		}
	}

	if refused == len(texts) {
		return nil, err
	}

	return vs, nil
}

// run asks an instance for something that is not a caller's statement. out may be nil.
func (g *Gateway) run(ctx context.Context, t target, sql string, out any) error {
	status, _, answer, err := g.ask(ctx, t, sql)
	if err != nil {
		return err
	}

	if status >= 300 {
		return fmt.Errorf("the database answered %d: %s", status, cutRunes(string(answer), 200))
	}

	if out == nil {
		return nil
	}

	return json.Unmarshal(answer, out)
}

var errLargeAnswer = errors.New("the answer is too large")

func (g *Gateway) ask(ctx context.Context, t target, sql string) (status int, contentType string, answer []byte, err error) {
	body, err := json.Marshal(map[string]string{"query": sql})
	if err != nil {
		return 0, "", nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, upstreamURL(t.addr, "/sql").String(), bytes.NewReader(body))
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+t.key)
	req.Header.Set("Content-Type", "application/json")

	res, err := g.proxy.Transport.RoundTrip(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer res.Body.Close()

	answer, err = io.ReadAll(io.LimitReader(res.Body, maxBatchAnswer+1))
	if err == nil && len(answer) > maxBatchAnswer {
		err = errLargeAnswer
	}

	return res.StatusCode, res.Header.Get("Content-Type"), answer, err
}

// similar finds the blocks closest in meaning to words.
func (g *Gateway) similar(ctx context.Context, t target, words string, n int) ([]SearchHit, error) {
	embed := func() ([][]float32, error) {
		ectx, cancel := context.WithTimeout(ctx, embedQueryWithin)
		defer cancel()

		return g.Embed.Embed(ectx, []string{words})
	}
	if v := visitOf(ctx); v != nil {
		embed = v.embed
	}

	vs, err := embed()
	if err != nil {
		return nil, err
	}

	var hits []SearchHit
	err = g.run(ctx, t, "SELECT "+hitColumns+", v.score AS score FROM vector_search('"+vectorTable+"', 'embedding', '"+vectorText(vs[0])+"', "+strconv.Itoa(n)+") v "+
		"JOIN blocks b ON b.content_hash = v.content_hash JOIN documents d ON d.id = b.document_id "+
		"WHERE v.model = "+sqlText(g.Embed.ID())+" ORDER BY score DESC, d.path, b.pre LIMIT "+strconv.Itoa(n), &hits)

	return hits, err
}

// fuse merges rankings by reciprocal rank: what is high in either comes first, in both even more so.
func fuse(limit int, rankings ...[]SearchHit) []SearchHit {
	type place struct {
		path string
		pre  int
	}

	at := map[place]int{}
	out := []SearchHit{}

	for _, ranking := range rankings {
		for i, h := range ranking {
			k := place{h.Path, h.Pre}
			j, ok := at[k]

			if !ok {
				j = len(out)
				at[k] = j
				h.Score = 0
				out = append(out, h)
			}
			out[j].Score += 1 / float64(rrfK+i+1)
		}
	}

	slices.SortStableFunc(out, func(a, b SearchHit) int { return cmp.Compare(b.Score, a.Score) })

	return out[:min(limit, len(out))]
}

func vectorText(v []float32) string {
	var b strings.Builder

	b.WriteByte('[')

	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'g', 4, 32)) // enough to rank by, and a third of the size
	}
	b.WriteByte(']')

	return b.String()
}

func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func cutRunes(s string, n int) string {
	if rs := []rune(s); len(rs) > n {
		return string(rs[:n])
	}

	return s
}
