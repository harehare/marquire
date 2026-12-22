package gateway

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/store"
)

// The gateway's per-database maps must not keep entries for databases it no longer serves.
func TestPruneDropsWhatCanNoLongerBeUsed(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	g := &Gateway{
		Now:    func() time.Time { return now },
		Unseal: func(s string) (string, error) { return "plain-" + s, nil },
	}
	g.init()

	if !g.beginWithoutTouch("db1") {
		t.Fatal("not admitted")
	}
	g.release("db1")

	if len(g.inflight.perDB) != 0 {
		t.Errorf("inflight keeps idle databases: %v", g.inflight.perDB)
	}

	if _, err := g.key("sealed1"); err != nil {
		t.Fatal(err)
	}
	g.touched.due("db1", now)
	g.mem.putDB("org", store.Database{ID: "db1"}, now)
	g.mem.putInst(store.Instance{DatabaseID: "db1"}, now)

	g.prune()

	if len(g.touched.last) != 1 || len(g.keys.m) != 1 || len(g.mem.dbs) != 1 || len(g.mem.insts) != 1 {
		t.Fatalf("pruned fresh entries: touched=%d keys=%d dbs=%d insts=%d", len(g.touched.last), len(g.keys.m), len(g.mem.dbs), len(g.mem.insts))
	}

	now = now.Add(g.StaleFor)
	g.prune()

	if len(g.touched.last)+len(g.keys.m)+len(g.mem.dbs)+len(g.mem.insts) != 0 {
		t.Errorf("stale entries remain: touched=%d keys=%d dbs=%d insts=%d", len(g.touched.last), len(g.keys.m), len(g.mem.dbs), len(g.mem.insts))
	}
}
