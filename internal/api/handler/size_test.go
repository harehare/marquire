package handler_test

import (
	"context"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// The usage report carries each database's size as its agent last measured it, keeps the reading
// across reports that have none, and has no size for a database never measured.
func TestUsageReportsTheMeasuredSize(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	now := e.now()
	mk := func(name string) string {
		d := store.Database{ID: ids.NewDatabaseID(), OrgID: u.OrgID, Name: name, MqdbVersion: "0.4.2", State: "active", Version: 1, Generation: 1, CreatedAt: now, UpdatedAt: now}
		if err := e.store.CreateDatabase(ctx, d); err != nil {
			t.Fatal(err)
		}

		in := store.Instance{DatabaseID: d.ID, OrgID: u.OrgID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "k", Run: "running", CreatedAt: now, UpdatedAt: now}
		if err := e.store.PutInstance(ctx, in); err != nil {
			t.Fatal(err)
		}

		if err := e.store.ClaimInstance(ctx, d.ID, "a"); err != nil {
			t.Fatal(err)
		}

		return string(d.ID)
	}
	measured, never := mk("measured"), mk("never")
	rep := store.InstanceReport{Phase: "running", Addr: "127.0.0.1:1", ObservedGeneration: 1}

	rep.Measure = &store.Measure{StoreBytes: 8192, Documents: 7}
	if err := e.store.ReportInstance(ctx, ids.DatabaseID(measured), "a", rep, time.Now()); err != nil {
		t.Fatal(err)
	}

	rep.Measure = nil // an ordinary report must not wipe the reading
	if err := e.store.ReportInstance(ctx, ids.DatabaseID(measured), "a", rep, time.Now()); err != nil {
		t.Fatal(err)
	}

	var out gen.UsageReport
	e.do("GET", "/usage", u.Token, nil).decode(t, &out)

	by := map[string]gen.UsageByDatabase{}
	for _, d := range out.Databases {
		by[d.DatabaseId] = d
	}

	m := by[measured]
	if m.SizeBytes == nil || *m.SizeBytes != 8192 || m.DocumentCount == nil || *m.DocumentCount != 7 || m.MeasuredTime == nil {
		t.Fatalf("measured: %+v", m)
	}

	if n, ok := by[never]; !ok || n.SizeBytes != nil {
		t.Fatalf("never measured: %+v %v", n, ok)
	}
	out = gen.UsageReport{}
	e.do("GET", "/usage?database_id="+never, u.Token, nil).decode(t, &out)

	if len(out.Databases) != 1 || out.Databases[0].DatabaseId != never {
		t.Fatalf("filtered: %+v", out.Databases)
	}
}
