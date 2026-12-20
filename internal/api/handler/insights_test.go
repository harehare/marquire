package handler_test

import (
	"context"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func TestInsightsOfADatabase(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	id, _ := e.createDB(u.Token, "docs")
	other := e.verifiedUser("b@example.com")

	day := e.now().Format("2006-01-02")
	row := func(shape string, q, errs, total, max int64) store.InsightRow {
		return store.InsightRow{OrgID: u.OrgID, DatabaseID: ids.DatabaseID(id), Day: day, ShapeID: shape, Shape: "select " + shape, Queries: q, Errors: errs, TotalMS: total, MaxMS: max, BytesOut: q}
	}

	if err := e.store.AddInsights(ctx, []store.InsightRow{row("slow", 2, 1, 1000, 900), row("many", 100, 0, 200, 4)}); err != nil {
		t.Fatal(err)
	}

	get := func(token, query string) resp { return e.do("GET", "/databases/"+id+"/insights"+query, token, nil) }

	var rep gen.InsightReport
	if r := get(u.Token, ""); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	} else {
		r.decode(t, &rep)
	}

	if len(rep.Items) != 2 || rep.Items[0].ShapeId != "slow" || rep.Items[0].AvgMs != 500 || rep.Items[0].Errors != 1 {
		t.Fatalf("by total time: %+v", rep.Items)
	}

	get(u.Token, "?sort=count&limit=1").decode(t, &rep)

	if len(rep.Items) != 1 || rep.Items[0].ShapeId != "many" {
		t.Fatalf("by count, one: %+v", rep.Items)
	}

	problem(t, get(u.Token, "?sort=bogus"), 400, "bad-request")
	problem(t, get(u.Token, "?from=2026-02-02&to=2026-02-01"), 422, "invalid-request")
	// Another organization finds no such database.
	problem(t, get(other.Token, ""), 404, "not-found")
	problem(t, e.do("GET", "/databases/"+id+"/insights", "", nil), 401, "unauthorized")
}
