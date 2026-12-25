package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/insights"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// maxShapesPerDay bounds how many different statement shapes one database keeps for a day. A
// program that builds statements with values in the text (no placeholders to remove) would
// otherwise make a row for each. The rest are counted under one shape, "other".
const maxShapesPerDay = 200

const otherShape = "other"

type insightKey struct {
	db      ids.DatabaseID
	day     string
	shapeID string
}

type insightDay struct {
	db  ids.DatabaseID
	day string
}

// insightBook is the shapes seen and not yet written. It is guarded by meter.mu.
type insightBook struct {
	rows   map[insightKey]*store.InsightRow
	shapes map[insightDay]int
}

func newInsightBook() insightBook {
	return insightBook{rows: map[insightKey]*store.InsightRow{}, shapes: map[insightDay]int{}}
}

// recordInsight adds one statement that has run: how long it took, whether the database refused
// or failed it, and how much it returned. The text is reduced to its shape first; nothing a
// caller wrote in a literal is kept.
func (g *Gateway) recordInsight(ctx context.Context, orgID ids.OrgID, dbID ids.DatabaseID, sql string, took time.Duration, failed bool, bytesOut int64) {
	shape := insights.Normalize(sql)
	if shape == "" {
		return
	}

	g.exportInsight(ctx, shape, took, failed)

	day := dayOf(g.Now())
	ms := took.Milliseconds()
	id := insights.ID(shape)

	g.meter.mu.Lock()
	defer g.meter.mu.Unlock()

	b := &g.meter.book

	k := insightKey{dbID, day, id}

	r := b.rows[k]
	if r == nil {
		d := insightDay{dbID, day}
		if b.shapes[d] >= maxShapesPerDay {
			id, shape = otherShape, otherShape
			k.shapeID = id

			r = b.rows[k]
		}

		if r == nil {
			r = &store.InsightRow{OrgID: orgID, DatabaseID: dbID, Day: day, ShapeID: id, Shape: shape}
			b.rows[k] = r
			b.shapes[d]++
		}
	}

	r.Queries++
	if failed {
		r.Errors++
	}

	r.TotalMS += ms
	r.MaxMS = max(r.MaxMS, ms)
	r.BytesOut += bytesOut
}

// takeInsights hands over what has been seen.
func (g *Gateway) takeInsights() []store.InsightRow {
	g.meter.mu.Lock()
	defer g.meter.mu.Unlock()

	out := make([]store.InsightRow, 0, len(g.meter.book.rows))
	for _, r := range g.meter.book.rows {
		out = append(out, *r)
	}

	g.meter.book = newInsightBook()

	return out
}

// putBackInsights returns rows that could not be written, merged with what has come in since.
func (g *Gateway) putBackInsights(rows []store.InsightRow) {
	g.meter.mu.Lock()
	defer g.meter.mu.Unlock()

	b := &g.meter.book

	for _, r := range rows {
		k := insightKey{r.DatabaseID, r.Day, r.ShapeID}
		if cur := b.rows[k]; cur != nil {
			cur.Queries += r.Queries
			cur.Errors += r.Errors
			cur.TotalMS += r.TotalMS
			cur.MaxMS = max(cur.MaxMS, r.MaxMS)
			cur.BytesOut += r.BytesOut

			continue
		}

		c := r
		b.rows[k] = &c
		b.shapes[insightDay{r.DatabaseID, r.Day}]++
	}
}

// flushInsights writes the shapes seen. A failure keeps them for the next try. It never fails
// the usage flush: insights are a view of the traffic, not what is billed.
func (g *Gateway) flushInsights(ctx context.Context) error {
	rows := g.takeInsights()
	if len(rows) == 0 {
		return nil
	}

	if err := g.Store.AddInsights(ctx, rows); err != nil {
		g.putBackInsights(rows)

		return err
	}

	return nil
}

// readStatement returns the "query" of a /sql request and puts the body back for the relay.
// Anything it cannot read is "": the request is relayed as it was, and the database answers it.
func readStatement(r *http.Request) string {
	if r.Body == nil {
		return ""
	}

	body, err := io.ReadAll(r.Body)
	// Whatever was read, and whatever error stopped it (a body over the limit), goes on to the proxy.
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), errReader{err}))

	if err != nil {
		return ""
	}

	var req struct {
		Query string `json:"query"`
	}
	if json.Unmarshal(body, &req) != nil {
		return ""
	}

	return req.Query
}

// errReader returns err after the data before it, or end of input if there is none.
type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) {
	if e.err != nil {
		return 0, e.err
	}

	return 0, io.EOF
}

// exportInsight sends the statement to OpenTelemetry in its general terms (the database semantic
// conventions): the shape and the operation on the request's span, and the time as a metric
// labelled only by operation and result. The shape has no literals, so it is safe to export.
func (g *Gateway) exportInsight(ctx context.Context, shape string, took time.Duration, failed bool) {
	op, _, _ := strings.Cut(shape, " ")
	if !knownOps[op] {
		op = "other"
	}

	result := "ok"
	if failed {
		result = "error"
	}

	g.Tel.M.QueryDuration.Record(ctx, took.Seconds(), telemetry.Attrs("db.operation.name", strings.ToUpper(op), "result", result))
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.String("db.system.name", "mq-db"),
		attribute.String("db.operation.name", strings.ToUpper(op)),
		attribute.String("db.query.text", shape),
	)
}

var knownOps = map[string]bool{"select": true, "insert": true, "update": true, "delete": true, "with": true, "create": true, "drop": true, "alter": true, "pragma": true}

// expireInsights drops figures past their retention, at most once an hour.
func (g *Gateway) expireInsights(ctx context.Context, now time.Time) {
	g.meter.mu.Lock()
	due := now.Sub(g.meter.lastExpire) >= time.Hour
	if due {
		g.meter.lastExpire = now
	}
	g.meter.mu.Unlock()

	if !due {
		return
	}

	oldest := dayOf(now.AddDate(0, 0, -insights.RetentionDays))
	if _, err := g.Store.DeleteInsightsBefore(ctx, oldest); err != nil && ctx.Err() == nil {
		g.Log.WarnContext(ctx, "gateway: expire insights", "error", err)
	}

	if _, err := g.Store.DeleteSearchesBefore(ctx, oldest); err != nil && ctx.Err() == nil {
		g.Log.WarnContext(ctx, "gateway: expire searches", "error", err)
	}
}
