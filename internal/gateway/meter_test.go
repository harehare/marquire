package gateway_test

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/plan"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/store"
)

func usageOf(t *testing.T, r *rig, from, to string) []store.UsageRow {
	t.Helper()

	rows, err := r.st.ListUsage(ctx, r.org, from, to)
	if err != nil {
		t.Fatal(err)
	}

	return rows
}

func TestQueriesErrorsAndBytesAreCountedPerDay(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock()

	r.gw.Now = clk.Now
	for i := 0; i < 3; i++ {
		if c, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); c != 200 {
			t.Fatalf("%d", c)
		}
	}
	// None of these reach the database, so none is a query: no credential, no scope, unknown database.
	r.post(r.path("sql"), "", `{}`)
	r.post(r.path("sql"), r.tok(gen.Scope("other")), `{}`)
	r.post("/v1/databases/01900000-0000-7000-8000-0000000000dd/sql", r.tok(gen.DbRead), `{}`)
	// A failed connection is a query, and an error.
	if err := r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: "running", Addr: deadAddr(t), ObservedGeneration: 1}, time.Now()); err != nil {
		t.Fatal(err)
	}
	r.gw.BreakerThreshold = 100
	r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)

	if rows := usageOf(t, r, "2026-01-01", "2026-01-31"); len(rows) != 0 {
		t.Fatalf("written before the flush: %+v", rows)
	}

	if err := r.gw.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	rows := usageOf(t, r, "2026-01-01", "2026-01-31")
	if len(rows) != 1 || rows[0].Day != "2026-01-01" || rows[0].DatabaseID != r.db.ID {
		t.Fatalf("%+v", rows)
	}

	u := rows[0]
	if u.Queries != 4 || u.Errors != 1 || u.BytesOut < 33 {
		t.Fatalf("%+v (want 4 queries, 1 error, 3 x 11 bytes or more)", u)
	}
	// Flushing twice does not count twice.
	_ = r.gw.Flush(ctx)
	if rows := usageOf(t, r, "2026-01-01", "2026-01-31"); rows[0].Queries != 4 {
		t.Fatalf("double counted: %+v", rows)
	}
	clk.Add(24 * time.Hour)
	r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)

	_ = r.gw.Flush(ctx)
	if rows := usageOf(t, r, "2026-01-01", "2026-01-31"); len(rows) != 2 || rows[1].Day != "2026-01-02" {
		t.Fatalf("a new day should be a new row: %+v", rows)
	}
}

func TestTheMonthlyAllowanceIsEnforcedAndRenews(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock() // 2026-01-01
	r.gw.Now = clk.Now
	// The free plan allows 10,000; 9,998 are already used this month, 5,000 of them last month.
	must := func(err error) {
		t.Helper()

		if err != nil {
			t.Fatal(err)
		}
	}
	must(r.st.AddUsage(ctx, []store.UsageRow{
		{OrgID: r.org, DatabaseID: r.db.ID, Day: "2026-01-01", Queries: 9998},
		{OrgID: r.org, DatabaseID: r.db.ID, Day: "2025-12-31", Queries: 50000},
	}))

	for i := 0; i < 2; i++ {
		if c, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); c != 200 {
			t.Fatalf("query %d inside the allowance: %d", i, c)
		}
	}

	code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	if code != 403 || problemCode(t, body) != "quota-exceeded" {
		t.Fatalf("over the allowance: %d %s", code, body)
	}

	if h, _ := r.seenCopy(); len(h) != 2 {
		t.Fatalf("a refused query reached the database: %d upstream requests", len(h))
	}
	// A refused query is not counted as used.
	must(r.gw.Flush(ctx))

	if n, _ := r.st.CountQueries(ctx, r.org, "2026-01-01", "2026-01-31"); n != 10000 {
		t.Fatalf("january = %d, want 10000", n)
	}
	// The next month starts again.
	clk.Add(31 * 24 * time.Hour)

	if c, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); c != 200 {
		t.Fatalf("a new month: %d", c)
	}
}

func TestAnUnreachableMeterNeverBecomesAnOutage(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	if c, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); c != 200 {
		t.Fatalf("%d", c)
	}

	authDown.Store(true)
	defer authDown.Store(false)

	if err := r.st.Close(); err != nil {
		t.Fatal(err)
	}
	// The store is gone, so the allowance cannot be checked or written; queries still go through.
	if c, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); c != 200 {
		t.Fatalf("%d", c)
	}

	if err := r.gw.Flush(ctx); err == nil {
		t.Fatal("a flush to a closed store reported success")
	}
}

func TestRunningTimeIsSampledAndCapped(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock()
	r.gw.Now = clk.Now
	r.gw.SampleRunning(ctx) // the first call only sets the mark
	clk.Add(30 * time.Second)
	r.gw.SampleRunning(ctx)
	clk.Add(time.Hour) // a stall: it must not bill the whole gap
	r.gw.SampleRunning(ctx)

	if err := r.gw.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	rows := usageOf(t, r, "2026-01-01", "2026-01-31")

	var secs int64
	for _, u := range rows {
		secs += u.RunningSeconds
	}

	if secs != 90 {
		t.Fatalf("running seconds = %d, want 30 + 60", secs)
	}
}

func TestAPlanMayLetQueriesPassTheAllowanceBySome(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock()
	r.gw.Now = clk.Now

	ten, half := int64(10), 50 // 10 a month, and 50% more may pass: 15
	if err := r.st.SetOrgLimits(ctx, r.org, planOverride(&ten, &half)); err != nil {
		t.Fatal(err)
	}

	if err := r.st.AddUsage(ctx, []store.UsageRow{{OrgID: r.org, DatabaseID: r.db.ID, Day: "2026-01-01", Queries: 9}}); err != nil {
		t.Fatal(err)
	}

	for i := 1; i <= 6; i++ { // the 10th is the last inside; 11 to 15 are over
		code, _, hdr := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
		if code != 200 {
			t.Fatalf("query %d: %d", 9+i, code)
		}

		if over := hdr.Get("X-Marquire-Over-Limit") == "true"; over != (9+i > 10) {
			t.Fatalf("query %d: over header = %v", 9+i, over)
		}
	}
	// 9 + 6 = 15 have passed: that was everything the plan lets through.
	if code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 403 || problemCode(t, body) != "quota-exceeded" {
		t.Fatalf("past the overage: %d %s", code, body)
	}
}

func planOverride(max *int64, overage *int) plan.Override {
	return plan.Override{MaxQueriesPerMonth: max, QueryOveragePercent: overage}
}

func TestAQueryThatWaitedForTheDatabaseToStartIsACountedColdStart(t *testing.T) {
	r := newRig(t, "active", "stopped", "stopped")
	clk := newClock()
	r.gw.Now = clk.Now

	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: "running", Addr: r.up.Listener.Addr().String(), ObservedGeneration: 1}, time.Now())
	}()

	if code, _, hdr := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 200 || hdr.Get("X-Marquire-Cold-Start") != "true" {
		t.Fatalf("%d %v", code, hdr)
	}

	if code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 200 { // warm now
		t.Fatalf("%d", code)
	}

	if err := r.gw.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	rows := usageOf(t, r, "2026-01-01", "2026-01-31")
	if len(rows) != 1 || rows[0].Queries != 2 || rows[0].ColdStarts != 1 {
		t.Fatalf("%+v", rows)
	}
}
