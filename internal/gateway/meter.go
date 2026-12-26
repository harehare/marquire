package gateway

import (
	"context"
	"errors"
	"github.com/harehare/marquire/internal/ids"
	"net/http"
	"sync"
	"time"

	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// Metering counts what each database does and what it costs to keep running, per UTC day, and
// enforces the plan's monthly query allowance. Counts are kept in memory and written to the
// store in batches, so a query never waits for a write; a crash loses at most one batch
// (FlushEvery). The allowance is therefore approximate by that margin, and it is checked per
// process: several gateways would each admit up to the allowance until their next reload.

type usageKey struct {
	org ids.OrgID
	db  ids.DatabaseID
	day string
}

type monthState struct {
	month    string // "2026-01"
	count    int64  // queries so far this month, committed and pending
	limit    int64  // the plan's allowance
	hard     int64  // where queries are refused: the allowance plus what the plan lets pass it
	loadedAt time.Time
}

type meter struct {
	mu         sync.Mutex
	pending    map[usageKey]*store.UsageRow
	months     map[ids.OrgID]*monthState
	lastRun    time.Time
	book       insightBook
	lastExpire time.Time
	searches   map[searchKey]*store.SearchRow
}

func newMeter() *meter {
	return &meter{pending: map[usageKey]*store.UsageRow{}, months: map[ids.OrgID]*monthState{}, book: newInsightBook(), searches: map[searchKey]*store.SearchRow{}}
}

func dayOf(t time.Time) string   { return t.UTC().Format("2006-01-02") }
func monthOf(t time.Time) string { return t.UTC().Format("2006-01") }

func monthRange(t time.Time) (from, to string) {
	u := t.UTC()
	first := time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)

	return dayOf(first), dayOf(first.AddDate(0, 1, -1))
}

// reloadEvery bounds how stale the in-memory monthly count may be relative to other gateways.
const reloadEvery = 5 * time.Minute

// FlushEvery is how often counts are written to the store.
const FlushEvery = 30 * time.Second

// admit reports whether one more query fits in the organization's monthly allowance, and counts
// it if so. over says it is past the allowance but within what the plan lets pass it. If the
// store cannot be asked it admits: a metering failure must not become an outage.
func (g *Gateway) admit(ctx context.Context, orgID ids.OrgID) (ok bool, limit int64, over bool) {
	st := g.month(ctx, orgID)
	if st == nil {
		return true, 0, false
	}
	g.meter.mu.Lock()
	defer g.meter.mu.Unlock()

	if st.count >= st.hard {
		return false, st.limit, false
	}
	st.count++

	return true, st.limit, st.count > st.limit
}

// spent reports whether the allowance is used up, without counting anything.
func (g *Gateway) spent(ctx context.Context, orgID ids.OrgID) (spent bool, limit int64) {
	st := g.month(ctx, orgID)
	if st == nil {
		return false, 0
	}
	g.meter.mu.Lock()
	defer g.meter.mu.Unlock()

	return st.count >= st.hard, st.limit
}

// month returns the organization's count for this month, or nil if the store cannot be asked.
func (g *Gateway) month(ctx context.Context, orgID ids.OrgID) *monthState {
	now := g.Now()
	g.meter.mu.Lock()
	st := g.meter.months[orgID]
	fresh := st != nil && st.month == monthOf(now) && now.Sub(st.loadedAt) < reloadEvery
	g.meter.mu.Unlock()

	if fresh {
		return st
	}

	return g.loadMonth(ctx, orgID, now)
}

func (g *Gateway) loadMonth(ctx context.Context, orgID ids.OrgID, now time.Time) *monthState {
	org, err := g.Store.GetOrg(ctx, orgID)
	if err != nil {
		g.Log.WarnContext(ctx, "gateway: metering: plan lookup failed; admitting", "error", err)
		return nil
	}
	from, to := monthRange(now)

	committed, err := g.Store.CountQueries(ctx, orgID, from, to)
	if err != nil {
		g.Log.WarnContext(ctx, "gateway: metering: usage lookup failed; admitting", "error", err)
		return nil
	}
	g.meter.mu.Lock()
	defer g.meter.mu.Unlock()

	var pending int64
	for k, r := range g.meter.pending {
		if k.org == orgID && k.day >= from && k.day <= to {
			pending += r.Queries
		}
	}
	limits := plan.For(org.Plan, org.LimitOverrides)
	st := &monthState{month: monthOf(now), count: committed + pending, limit: limits.MaxQueriesPerMonth, loadedAt: now,
		hard: limits.MaxQueriesPerMonth + limits.MaxQueriesPerMonth*int64(limits.QueryOveragePercent)/100}
	g.meter.months[orgID] = st

	return st
}

// recordColdStart notes that a query waited for its database to start.
func (g *Gateway) recordColdStart(orgID ids.OrgID, dbID ids.DatabaseID) {
	k := usageKey{orgID, dbID, dayOf(g.Now())}
	g.meter.mu.Lock()
	defer g.meter.mu.Unlock()

	r := g.meter.pending[k]
	if r == nil {
		r = &store.UsageRow{OrgID: orgID, DatabaseID: dbID, Day: k.day}
		g.meter.pending[k] = r
	}
	r.ColdStarts++
}

// record adds one finished query to today's row.
func (g *Gateway) record(orgID ids.OrgID, dbID ids.DatabaseID, failed bool, bytesOut int64) {
	k := usageKey{orgID, dbID, dayOf(g.Now())}
	g.meter.mu.Lock()
	defer g.meter.mu.Unlock()

	r := g.meter.pending[k]
	if r == nil {
		r = &store.UsageRow{OrgID: orgID, DatabaseID: dbID, Day: k.day}
		g.meter.pending[k] = r
	}

	r.Queries++
	if failed {
		r.Errors++
	}
	r.BytesOut += bytesOut
}

// SampleRunning (called by Reap) charges every running database for the time since the last sample, at most a
// minute (a stalled process must not bill a gap it could not have measured).
func (g *Gateway) SampleRunning(ctx context.Context) {
	g.init()
	now := g.Now()
	g.meter.mu.Lock()
	last := g.meter.lastRun
	g.meter.lastRun = now
	g.meter.mu.Unlock()

	if last.IsZero() {
		return
	}

	secs := int64(now.Sub(last) / time.Second)
	if secs <= 0 {
		g.meter.mu.Lock()
		g.meter.lastRun = last // too soon: keep the older mark so the time is not lost
		g.meter.mu.Unlock()

		return
	}

	if secs > 60 {
		secs = 60
	}

	in, err := g.Store.ListRunningInstances(ctx, 5000)
	if err != nil {
		return
	}
	g.meter.mu.Lock()
	defer g.meter.mu.Unlock()

	for _, i := range in {
		k := usageKey{i.OrgID, i.DatabaseID, dayOf(now)}

		r := g.meter.pending[k]
		if r == nil {
			r = &store.UsageRow{OrgID: i.OrgID, DatabaseID: i.DatabaseID, Day: k.day}
			g.meter.pending[k] = r
		}
		r.RunningSeconds += secs
	}
}

// Flush writes pending counts to the store. On failure they are kept for the next try.
func (g *Gateway) Flush(ctx context.Context) error {
	g.init()
	g.meter.mu.Lock()

	rows := make([]store.UsageRow, 0, len(g.meter.pending))
	for _, r := range g.meter.pending {
		rows = append(rows, *r)
	}
	g.meter.pending = map[usageKey]*store.UsageRow{}
	g.meter.mu.Unlock()

	if len(rows) == 0 {
		return g.flushViews(ctx)
	}

	if err := g.Store.AddUsage(ctx, rows); err != nil {
		g.meter.mu.Lock() // put them back, merged with anything recorded meanwhile
		for _, r := range rows {
			k := usageKey{r.OrgID, r.DatabaseID, r.Day}
			if cur := g.meter.pending[k]; cur != nil {
				cur.Queries += r.Queries
				cur.Errors += r.Errors
				cur.BytesOut += r.BytesOut
				cur.RunningSeconds += r.RunningSeconds
				cur.ColdStarts += r.ColdStarts
			} else {
				c := r
				g.meter.pending[k] = &c
			}
		}
		g.meter.mu.Unlock()

		return err
	}

	return g.flushViews(ctx)
}

// flushViews writes what is kept for people to look at, which one failing does not hold up the other.
func (g *Gateway) flushViews(ctx context.Context) error {
	return errors.Join(g.flushInsights(ctx), g.flushSearches(ctx))
}

// statusWriter remembers the status and the bytes of a response.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(c int) {
	if w.status == 0 {
		w.status = c
	}
	w.ResponseWriter.WriteHeader(c)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)

	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
