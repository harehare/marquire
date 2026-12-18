package handler_test

import (
	"context"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func intp(n int) *int { return &n }

// A database may say how long it waits before it scales to zero. Under 30 seconds is refused,
// and keeping one running (0) is a limit of the plan.
func TestIdleAfterOfADatabase(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	hdr := func() []string { return []string{"Idempotency-Key", key()} }

	problem(t, e.do("POST", "/databases", u.Token, map[string]any{"name": "fast", "config": map[string]any{"idle_after_s": 10}}, hdr()...), 422, "invalid-request")
	// The free plan has no always-on database.
	problem(t, e.do("POST", "/databases", u.Token, map[string]any{"name": "on", "config": map[string]any{"idle_after_s": 0}}, hdr()...), 403, "quota-exceeded")

	r := e.do("POST", "/databases", u.Token, map[string]any{"name": "slow", "config": map[string]any{"idle_after_s": 3600}}, hdr()...)
	if r.Status != 202 {
		t.Fatalf("a slow one: %d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)
	id := (*op.Resource)[len("databases/"):]

	d, _ := e.getDB(u.Token, id)
	if d.Config.IdleAfterS == nil || *d.Config.IdleAfterS != 3600 {
		t.Fatalf("config = %+v", d.Config)
	}

	// On the pro plan one may stay on, up to five, and a database may change to it.
	if err := e.store.SetOrgPlan(ctx, u.OrgID, "pro"); err != nil {
		t.Fatal(err)
	}
	d, tag := e.getDB(u.Token, id)
	r = e.do("PATCH", "/databases/"+d.Id, u.Token, map[string]any{"config": map[string]any{"idle_after_s": 0}}, append(hdr(), "If-Match", tag)...)

	if r.Status != 202 {
		t.Fatalf("always on: %d %s", r.Status, r.Body)
	}
	d, _ = e.getDB(u.Token, id)

	if d.Config.IdleAfterS == nil || *d.Config.IdleAfterS != 0 {
		t.Fatalf("config = %+v", d.Config)
	}

	for i := 2; i <= 5; i++ {
		r := e.do("POST", "/databases", u.Token, map[string]any{"name": "on" + string(rune('a'+i)), "config": map[string]any{"idle_after_s": 0}}, hdr()...)
		if r.Status != 202 {
			t.Fatalf("always on #%d: %d %s", i, r.Status, r.Body)
		}
	}
	problem(t, e.do("POST", "/databases", u.Token, map[string]any{"name": "sixth", "config": map[string]any{"idle_after_s": 0}}, hdr()...), 403, "quota-exceeded")
}

// Waking a database starts it without a query, and it counts as use.
func TestWakeADatabase(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	now := e.now()

	d := store.Database{ID: ids.NewDatabaseID(), OrgID: u.OrgID, Name: "docs", MqdbVersion: "0.4.2", State: "active", Version: 1, Generation: 1, CreatedAt: now, UpdatedAt: now}
	if err := e.store.CreateDatabase(ctx, d); err != nil {
		t.Fatal(err)
	}

	in := store.Instance{DatabaseID: d.ID, OrgID: u.OrgID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "k", Run: store.RunStopped, CreatedAt: now, UpdatedAt: now}
	if err := e.store.PutInstance(ctx, in); err != nil {
		t.Fatal(err)
	}

	var w gen.WakeStatus
	r := e.do("POST", "/databases/"+string(d.ID)+"/wake", u.Token, nil)

	if r.Status != 202 {
		t.Fatalf("wake: %d %s", r.Status, r.Body)
	}
	r.decode(t, &w)

	if w.State != gen.WakeStatusStateStarting || w.Phase == nil || *w.Phase != gen.WakeStatusPhaseStopped || w.RetryAfterSeconds == nil || *w.RetryAfterSeconds < 1 {
		t.Fatalf("state = %q, phase %v, retry %v", w.State, w.Phase, w.RetryAfterSeconds)
	}

	got, _ := e.store.GetInstance(ctx, d.ID)
	if got.Run != store.RunRunning || got.LastRequestAt == nil {
		t.Fatalf("instance after wake: %+v", got)
	}

	// A running one answers running.
	if err := e.store.ClaimInstance(ctx, d.ID, "a"); err != nil {
		t.Fatal(err)
	}

	if err := e.store.ReportInstance(ctx, d.ID, "a", store.InstanceReport{Phase: store.PhaseRunning, Addr: "x:1"}, now); err != nil {
		t.Fatal(err)
	}
	e.do("POST", "/databases/"+string(d.ID)+"/wake", u.Token, nil).decode(t, &w)

	if w.State != gen.WakeStatusStateRunning || w.Phase == nil || *w.Phase != gen.WakeStatusPhaseRunning {
		t.Fatalf("state = %q, phase %v", w.State, w.Phase)
	}

	problem(t, e.do("POST", "/databases/"+ids.New()+"/wake", u.Token, nil), 404, "not-found")
	other := e.verifiedUser("b@example.com")
	problem(t, e.do("POST", "/databases/"+string(d.ID)+"/wake", other.Token, nil), 404, "not-found")
}
