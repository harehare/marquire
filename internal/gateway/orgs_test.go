package gateway_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/datakey"
	"github.com/harehare/marquire/internal/plan"
)

func (r *rig) limit(o plan.Override) {
	r.t.Helper()

	if err := r.st.SetOrgLimits(ctx, r.org, o); err != nil {
		r.t.Fatal(err)
	}
}

func TestOrganizationRequestRate(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	rate := 2
	r.limit(plan.Override{MaxRequestsPerSecond: &rate})
	now := time.Now()
	r.gw.Now = func() time.Time { return now }

	path := "/v1/databases/" + string(r.db.ID) + "/sql"
	send := func() (int, http.Header) {
		status, _, h := r.post(path, r.tok(gen.DbRead), `{"query":"SELECT 1"}`)
		return status, h
	}

	for i := range 2 * rate { // the burst
		if status, _ := send(); status != 200 {
			t.Fatalf("request %d: %d", i, status)
		}
	}

	if status, h := send(); status != 429 || h.Get("Retry-After") == "" {
		t.Fatalf("over the rate: %d %v", status, h)
	}

	now = now.Add(time.Second)

	if status, _ := send(); status != 200 {
		t.Fatalf("after a second: %d", status)
	}
}

func TestOrganizationRequestsInFlight(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	one := 1
	r.limit(plan.Override{MaxConcurrentQueries: &one})
	r.block = make(chan struct{})

	path := "/v1/databases/" + string(r.db.ID) + "/sql"
	first := make(chan int, 1)

	go func() {
		status, _, _ := r.post(path, r.tok(gen.DbRead), `{"query":"SELECT 1"}`)
		first <- status
	}()

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if seen, _ := r.seenCopy(); len(seen) == 1 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the first request never reached the database")
		}
	}

	if status, body, _ := r.post(path, r.tok(gen.DbRead), `{"query":"SELECT 1"}`); status != 429 {
		t.Errorf("a second request in flight: %d %s", status, body)
	}
	close(r.block)

	if status := <-first; status != 200 {
		t.Fatalf("the first request: %d", status)
	}

	if status, body, _ := r.post(path, r.tok(gen.DbRead), `{"query":"SELECT 1"}`); status != 200 {
		t.Errorf("after the first ended: %d %s", status, body)
	}
}

func TestHostShortOfDiskTakesNoWrites(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	if err := r.st.TouchAgent(ctx, "a", time.Now()); err != nil {
		t.Fatal(err)
	}

	if err := r.st.SetAgentCapacity(ctx, "a", 1<<20, 0); err != nil {
		t.Fatal(err)
	}

	base := "/v1/databases/" + string(r.db.ID)

	if status, body, _ := r.do("PUT", base+"/documents", r.tok(gen.DbWrite), `{"path":"a.md","content":"a"}`); status != 503 {
		t.Errorf("a document write: %d %s", status, body)
	}

	status, body, h := r.post(base+"/sql", r.tok(gen.DbRead, gen.DbWrite), `{"query":"SELECT 1"}`)
	if status != 200 || h.Get("X-Marquire-Storage-Full") != "true" {
		t.Errorf("a query: %d %s %v", status, body, h)
	}

	if status, body, _ := r.do("DELETE", base+"/documents?path=a.md", r.tok(gen.DbWrite), ""); status != 200 {
		t.Errorf("a deletion: %d %s", status, body)
	}
}

func TestTransactionIsReadOnlyOnAProtectedDatabase(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	db, err := r.st.GetDatabase(ctx, r.org, r.db.ID)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	db.Config.Protected, db.Version = &yes, db.Version+1

	if err := r.st.UpdateDatabase(ctx, db); err != nil {
		t.Fatal(err)
	}

	path := "/v1/databases/" + string(r.db.ID) + "/sql/transaction"
	body := `{"statements":["DELETE FROM t",{"query":"SELECT $1","params":[1]}]}`

	status, answer, h := r.post(path, r.tok(gen.DbRead, gen.DbWrite, gen.DbAdmin), body)
	if status != 200 || h.Get("X-Marquire-Protected") != "true" {
		t.Fatalf("%d %s %v", status, answer, h)
	}
	seen, bodies := r.seenCopy()

	if len(seen) != 1 || bodies[0] != body {
		t.Fatalf("upstream got %d requests: %q", len(seen), bodies)
	}
	// The instance key of this rig; the reader's is derived from it, and the database refuses its writes.
	if got := seen[0].Get("Authorization"); got != "Bearer "+datakey.Derive("instance-key", datakey.Reader) {
		t.Errorf("a protected database got another key than the reader's: %s", got)
	}

	if status, answer, _ := r.post(path, r.tok(gen.DbRead), `{"statements":[]}`); status != 400 {
		t.Errorf("no statements: %d %s", status, answer)
	}
}

func TestLargeAnswerIsRefused(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.reply = func(string) (int, string) { return 200, strings.Repeat("x", 33<<20) }

	status, body, _ := r.post("/v1/databases/"+string(r.db.ID)+"/sql", r.tok(gen.DbRead), `{"query":"SELECT 1"}`)
	// A server that does not declare the length has its answer cut short instead.
	if status != 413 && len(body) > 32<<20 {
		t.Fatalf("%d, %d bytes relayed", status, len(body))
	}
}
