package gateway_test

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

func TestAQueryOverTheAllowanceDoesNotWakeTheDatabase(t *testing.T) {
	r := newRig(t, "active", "stopped", "stopped")
	none := int64(1)
	r.limit(plan.Override{MaxQueriesPerMonth: &none})

	if err := r.st.AddUsage(ctx, []store.UsageRow{{OrgID: r.org, DatabaseID: r.db.ID, Day: time.Now().UTC().Format("2006-01-02"), Queries: 1}}); err != nil {
		t.Fatal(err)
	}

	if code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 403 || problemCode(t, body) != "quota-exceeded" {
		t.Fatalf("%d %s", code, body)
	}

	if in, err := r.st.GetInstance(ctx, r.db.ID); err != nil || in.Run != store.RunStopped {
		t.Fatalf("run = %s, %v", in.Run, err)
	}
}

func TestRequestsWaitingForAStartCountAsInFlight(t *testing.T) {
	r := newRig(t, "active", "stopped", "stopped")
	r.gw.ColdStartTimeout = 5 * time.Second
	one := 1
	r.limit(plan.Override{MaxConcurrentQueries: &one})

	first := make(chan int, 1)
	go func() {
		code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
		first <- code
	}()

	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if in, _ := r.st.GetInstance(ctx, r.db.ID); in.Run == store.RunRunning {
			break // the first has asked for the start and waits
		}

		if time.Now().After(deadline) {
			t.Fatal("the database was never woken")
		}
	}

	if code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 429 {
		t.Errorf("a second request while the first waits: %d %s", code, body)
	}

	if err := r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: store.PhaseRunning, Addr: r.up.Listener.Addr().String(), ObservedGeneration: 1}, time.Now()); err != nil {
		t.Fatal(err)
	}

	if code := <-first; code != 200 {
		t.Errorf("the first: %d", code)
	}
}
