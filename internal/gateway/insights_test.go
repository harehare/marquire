package gateway_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/store"
)

func insightsOf(t *testing.T, r *rig) []store.InsightRow {
	t.Helper()

	rows, err := r.st.ListInsights(ctx, r.org, r.db.ID, "2026-01-01", "2026-12-31", store.InsightByCount, 500)
	if err != nil {
		t.Fatal(err)
	}

	return rows
}

func TestStatementsAreGroupedByShapeAndKeepNoLiteral(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.gw.Now = newClock().Now

	for _, q := range []string{"SELECT path FROM documents WHERE path = 'a.md'", "select path from documents where path = 'secret-b.md'", "SELECT 1"} {
		if c, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), fmt.Sprintf(`{"query":%q}`, q)); c != 200 {
			t.Fatalf("%d", c)
		}
	}

	if err := r.gw.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	rows := insightsOf(t, r)
	if len(rows) != 2 || rows[0].Queries != 2 || rows[0].Shape != "select path from documents where path = ?" {
		t.Fatalf("%+v", rows)
	}

	for _, x := range rows {
		if strings.Contains(x.Shape, "secret") || strings.Contains(x.Shape, "a.md") {
			t.Fatalf("a literal was kept: %q", x.Shape)
		}
	}
}

func TestABatchCountsEachStatementAndABodyThatIsNotAStatementCountsNone(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.gw.Now = newClock().Now

	r.post(r.path("sql/batch"), r.tok(gen.DbRead), `{"queries":["SELECT 1","SELECT 2","SELECT path FROM documents"]}`)
	r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	r.post(r.path("sql"), r.tok(gen.DbRead), `not json`)

	if err := r.gw.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	rows := insightsOf(t, r)
	if len(rows) != 2 || rows[0].Shape != "select ?" || rows[0].Queries != 2 {
		t.Fatalf("%+v", rows)
	}
}

func TestShapesPerDatabaseAndDayAreBounded(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.gw.Now = newClock().Now

	for i := 0; i < 260; i++ { // each is a different shape: the column name differs
		r.post(r.path("sql"), r.tok(gen.DbRead), fmt.Sprintf(`{"query":"SELECT c%d FROM t"}`, i))

		if i%100 == 99 { // the bound is on the day, not on what is written at once
			if err := r.gw.Flush(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}

	if err := r.gw.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	rows := insightsOf(t, r)
	if len(rows) > 201 {
		t.Fatalf("%d shapes kept", len(rows))
	}

	var total int64
	for _, x := range rows {
		total += x.Queries
	}

	if total != 260 {
		t.Fatalf("%d statements counted, want all 260", total)
	}
}
