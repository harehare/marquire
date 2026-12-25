package gateway_test

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// clock is a settable time source for the gateway.
type clock struct{ ns atomic.Int64 }

func newClock() *clock {
	c := &clock{}
	c.ns.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())

	return c
}
func (c *clock) Now() time.Time      { return time.Unix(0, c.ns.Load()).UTC() }
func (c *clock) Add(d time.Duration) { c.ns.Add(int64(d)) }

func problemCode(t *testing.T, body string) string {
	t.Helper()

	i := strings.Index(body, "urn:marquire:problem:")
	if i < 0 {
		t.Fatalf("not a problem: %s", body)
	}
	rest := body[i+len("urn:marquire:problem:"):]

	return rest[:strings.IndexByte(rest, '"')]
}

// The control plane's store goes away while a database keeps running: queries from callers and
// to databases the gateway has already seen must keep working, and everything else must say
// "try again" (503), never "your token is wrong" (401) or "no such database" (404).
func TestQueriesContinueWhileTheStoreIsDown(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock()
	r.gw.Now = clk.Now

	query := func(tok, path string) (int, string, http.Header) {
		return r.post(path, tok, `{"query":"select 1"}`)
	}
	if code, _, _ := query(r.tok(gen.DbRead), r.path("sql")); code != 200 {
		t.Fatalf("warm-up: %d", code)
	}

	authDown.Store(true)
	defer authDown.Store(false)

	if err := r.st.Close(); err != nil {
		t.Fatal(err)
	}

	if code, body, _ := query(r.tok(gen.DbRead), r.path("sql")); code != 200 || body != `{"rows":[]}` {
		t.Fatalf("a remembered caller, database and instance should still be served: %d %s", code, body)
	}
	// A credential the gateway has not seen cannot be checked: 503, not 401.
	code, body, hdr := query(string(r.org+":db:read,other"), r.path("sql"))
	if code != 503 || problemCode(t, body) != "service-unavailable" || hdr.Get("Retry-After") == "" {
		t.Fatalf("unseen token: %d %s %v", code, body, hdr)
	}
	// So is a database it has not seen: 503, not 404.
	code, body, _ = query(r.tok(gen.DbRead), "/v1/databases/01900000-0000-7000-8000-000000000009/sql")
	if code != 503 || problemCode(t, body) != "service-unavailable" {
		t.Fatalf("unseen database: %d %s", code, body)
	}

	// Remembering is for outages only, and it expires.
	clk.Add(11 * time.Minute)

	if code, body, _ := query(r.tok(gen.DbRead), r.path("sql")); code != 503 {
		t.Fatalf("stale memory outlived its limit: %d %s", code, body)
	}
}

func TestAHealthyStoreIsAlwaysTrustedOverMemory(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	if code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 200 {
		t.Fatalf("%d", code)
	}
	// The database starts deleting; the remembered "active" must not be served.
	d, _ := r.st.GetDatabase(ctx, r.org, r.db.ID)

	d.State, d.Version = "deleting", d.Version+1
	if err := r.st.UpdateDatabase(ctx, d); err != nil {
		t.Fatal(err)
	}

	if code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 409 || problemCode(t, body) != "database-not-active" {
		t.Fatalf("%d %s", code, body)
	}
	// A wrong credential is still a 401 while the store is healthy, even for a known token.
	if code, _, _ := r.post(r.path("sql"), "", `{}`); code != 401 {
		t.Fatalf("%d", code)
	}
}

// Waking a stopped database is a store write, so it needs the store; the caller is told to retry.
func TestAStoppedDatabaseCannotBeWokenWhileTheStoreIsDown(t *testing.T) {
	r := newRig(t, "active", "stopped", "stopped")
	// Nothing starts it in this rig, so the first request times out waiting. That is fine: it
	// still teaches the gateway the caller and the database.
	if code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 503 || problemCode(t, body) != "cold-start-timeout" {
		t.Fatalf("warm-up: %d %s", code, body)
	}

	if err := r.st.Close(); err != nil {
		t.Fatal(err)
	}

	authDown.Store(true)
	defer authDown.Store(false)

	code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	if code != 503 || problemCode(t, body) != "service-unavailable" {
		t.Fatalf("%d %s", code, body)
	}
}

func TestOneBusyDatabaseIsShedNotQueued(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.gw.MaxInflightPerDB = 2
	r.block = make(chan struct{})

	var wg sync.WaitGroup
	codes := make(chan int, 2)

	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
			codes <- c
		}()
	}
	// Wait until both are inside the upstream.
	deadline := time.Now().Add(3 * time.Second)

	for {
		h, _ := r.seenCopy()
		if len(h) == 2 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the held requests never reached the upstream")
		}
		time.Sleep(5 * time.Millisecond)
	}

	code, body, hdr := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	if code != 429 || problemCode(t, body) != "too-many-requests" || hdr.Get("Retry-After") == "" {
		t.Fatalf("third request: %d %s %v", code, body, hdr)
	}
	r.mu.Lock()
	close(r.block)
	r.block = nil
	r.mu.Unlock()
	wg.Wait()
	close(codes)

	for c := range codes {
		if c != 200 {
			t.Fatalf("a held request failed: %d", c)
		}
	}
	// A rejected request must not leak a slot.
	for i := 0; i < 4; i++ {
		if c, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); c != 200 {
			t.Fatalf("request %d after the surge: %d", i, c)
		}
	}
}

func TestTheGatewayAsAWholeHasALimitToo(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.gw.MaxInflight = 1
	r.block = make(chan struct{})
	done := make(chan int)

	go func() { c, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); done <- c }()
	deadline := time.Now().Add(3 * time.Second)

	for {
		if h, _ := r.seenCopy(); len(h) == 1 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("never reached the upstream")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 429 {
		t.Fatalf("%d", code)
	}
	r.mu.Lock()
	close(r.block)
	r.block = nil
	r.mu.Unlock()

	if c := <-done; c != 200 {
		t.Fatalf("%d", c)
	}

	for i := 0; i < 3; i++ { // slots are given back: with a limit of 1, sequential requests all pass
		if c, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); c != 200 {
			t.Fatalf("sequential request %d: %d", i, c)
		}
	}
}

func deadAddr(t *testing.T) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	return addr
}

func TestACircuitOpensAfterRepeatedConnectionFailuresAndClosesAgain(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock()
	r.gw.Now, r.gw.BreakerThreshold, r.gw.BreakerOpenFor = clk.Now, 3, 10*time.Second
	live := r.up.Listener.Addr().String()
	point := func(addr string) {
		t.Helper()

		if err := r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: "running", Addr: addr, ObservedGeneration: 1}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	point(deadAddr(t))

	for i := 0; i < 3; i++ {
		code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
		if code != 503 || problemCode(t, body) != "upstream-unavailable" {
			t.Fatalf("failure %d: %d %s", i, code, body)
		}
	}
	// Open: answered at once, without dialing.
	code, body, hdr := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	if code != 503 || problemCode(t, body) != "circuit-open" || hdr.Get("Retry-After") == "" {
		t.Fatalf("open circuit: %d %s %v", code, body, hdr)
	}
	// Even though the instance is healthy again, the circuit stays open until its time is up.
	point(live)

	if code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); problemCode(t, body) != "circuit-open" {
		t.Fatalf("closed too early: %d %s", code, body)
	}
	clk.Add(11 * time.Second)

	if code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 200 {
		t.Fatalf("trial request: %d %s", code, body)
	}

	for i := 0; i < 5; i++ {
		if code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 200 {
			t.Fatalf("after closing: %d", code)
		}
	}
	// Closing forgets the old failures: one new failure is just one failure, not a reopening.
	point(deadAddr(t))

	for i := 0; i < 2; i++ {
		if _, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); problemCode(t, body) != "upstream-unavailable" {
			t.Fatalf("failure %d after recovery: %s", i, body)
		}
	}
}

func TestAFailedTrialReopensTheCircuit(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock()

	r.gw.Now, r.gw.BreakerThreshold, r.gw.BreakerOpenFor = clk.Now, 2, 10*time.Second
	if err := r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: "running", Addr: deadAddr(t), ObservedGeneration: 1}, time.Now()); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	}
	clk.Add(11 * time.Second)

	if _, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); problemCode(t, body) != "upstream-unavailable" {
		t.Fatalf("the trial should reach the (dead) instance: %s", body)
	}

	if _, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); problemCode(t, body) != "circuit-open" {
		t.Fatalf("a failed trial should reopen the circuit: %s", body)
	}
}

func TestFailuresOfOneDatabaseDoNotOpenAnothersCircuit(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.gw.BreakerThreshold = 2
	other := "01900000-0000-7000-8000-0000000000aa"
	_ = other

	if err := r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: "running", Addr: deadAddr(t), ObservedGeneration: 1}, time.Now()); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 3; i++ {
		r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	}
	// Another database, in the same organization, keeps working.
	now := time.Now()
	d2 := r.db

	d2.ID, d2.Name = "01900000-0000-7000-8000-0000000000bb", "other"
	if err := r.st.CreateDatabase(ctx, d2); err != nil {
		t.Fatal(err)
	}

	in := store.Instance{DatabaseID: d2.ID, OrgID: r.org, MqdbVersion: "0.4.2", Generation: 1, DataKey: "sealed:k", Run: "running", CreatedAt: now, UpdatedAt: now}
	if err := r.st.PutInstance(ctx, in); err != nil {
		t.Fatal(err)
	}

	_ = r.st.ClaimInstance(ctx, d2.ID, "a")
	if err := r.st.ReportInstance(ctx, d2.ID, "a", store.InstanceReport{Phase: "running", Addr: r.up.Listener.Addr().String(), ObservedGeneration: 1}, now); err != nil {
		t.Fatal(err)
	}

	if code, body, _ := r.post("/v1/databases/"+string(d2.ID)+"/sql", r.tok(gen.DbRead), `{}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
}

// Each layer of memory has its own limit; refresh one and let the other age to see that.
func TestEachRememberedLayerExpiresOnItsOwn(t *testing.T) {
	// The caller is remembered afresh, the database is not.
	r := newRig(t, "active", "running", "running")
	clk := newClock()
	r.gw.Now = clk.Now
	r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	clk.Add(11 * time.Minute)
	// The same caller asks for a database that does not exist: the caller is refreshed, the database memory is not.
	if code, _, _ := r.post("/v1/databases/01900000-0000-7000-8000-0000000000cc/sql", r.tok(gen.DbRead), `{}`); code != 404 {
		t.Fatalf("%d", code)
	}

	authDown.Store(true)
	defer authDown.Store(false)

	if err := r.st.Close(); err != nil {
		t.Fatal(err)
	}

	if code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 503 {
		t.Fatalf("a database remembered for over the limit was served: %d %s", code, body)
	}
}

func TestACallerMemoryExpiresEvenWhenTheRouteIsFresh(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock()
	r.gw.Now = clk.Now
	r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	clk.Add(11 * time.Minute)
	// Another caller refreshes the database and instance memory, not the first caller's.
	if code, _, _ := r.post(r.path("sql"), string(r.org+":db:read,db:write"), `{}`); code != 200 {
		t.Fatalf("%d", code)
	}

	authDown.Store(true)
	defer authDown.Store(false)

	if err := r.st.Close(); err != nil {
		t.Fatal(err)
	}

	if code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 503 {
		t.Fatalf("a caller remembered for over the limit was served: %d", code)
	}

	if code, _, _ := r.post(r.path("sql"), string(r.org+":db:read,db:write"), `{}`); code != 200 {
		t.Fatalf("the fresh caller should be served: %d", code)
	}
}

// A remembered caller keeps its organization's address list: during an outage the same token from
// elsewhere is refused.
func TestMemoryDoesNotBypassTheAddressList(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	send := func(from string) int {
		t.Helper()
		req, _ := http.NewRequest("POST", r.srv.URL+r.path("sql"), strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+r.tok(gen.DbRead))
		req.Header.Set("X-Test-From", from)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()

		return res.StatusCode
	}

	if code := send("inside"); code != 200 {
		t.Fatalf("%d", code)
	}

	authDown.Store(true)
	defer authDown.Store(false)

	if in, out := send("inside"), send("outside"); in != 200 || out != 403 {
		t.Fatalf("from memory: inside %d, outside %d", in, out)
	}
}

// A trial that is refused after the circuit let it through (here by the monthly allowance) has no
// result. The next request must be able to try.
func TestATrialThatIsRefusedMakesRoomForAnother(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock()
	r.gw.Now, r.gw.BreakerThreshold, r.gw.BreakerOpenFor = clk.Now, 3, 10*time.Second
	live := r.up.Listener.Addr().String()
	point := func(addr string) {
		t.Helper()

		if err := r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: "running", Addr: addr, ObservedGeneration: 1}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	unlimited, few, many := 0, int64(3), int64(1000)
	r.limit(plan.Override{MaxQueriesPerMonth: &few, MaxConcurrentQueries: &unlimited, MaxRequestsPerSecond: &unlimited})
	point(deadAddr(t))

	for range 3 {
		r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	}
	point(live)
	clk.Add(11 * time.Second)

	if code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 403 || problemCode(t, body) != "quota-exceeded" {
		t.Fatalf("the trial should be refused: %d %s", code, body)
	}

	r.limit(plan.Override{MaxQueriesPerMonth: &many, MaxConcurrentQueries: &unlimited, MaxRequestsPerSecond: &unlimited})
	clk.Add(6 * time.Minute) // the allowance is read again

	if code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 200 {
		t.Fatalf("the circuit stayed open: %d %s", code, body)
	}
}

// waitSeen waits until n requests have reached the database.
func waitSeen(t *testing.T, r *rig, n int) {
	t.Helper()

	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if h, _ := r.seenCopy(); len(h) >= n {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("request %d never reached the upstream", n)
		}
	}
}

func TestCallersThatGoAwayDoNotOpenTheCircuit(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.gw.BreakerThreshold = 2
	r.gw.MaxInflightPerDB = 1 // a slot is free again once a request is wholly done
	hold := make(chan struct{})
	r.block = hold
	defer close(hold)

	for i := range 3 {
		// The slot of the request before is given back shortly after its caller has gone.
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			c, cancel := context.WithCancel(ctx)
			req, _ := http.NewRequestWithContext(c, http.MethodPost, r.srv.URL+r.path("sql"), strings.NewReader(`{}`))
			req.Header.Set("Authorization", "Bearer "+r.tok(gen.DbRead))

			answered := make(chan int, 1)
			go func() {
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					answered <- 0
					return
				}
				res.Body.Close()
				answered <- res.StatusCode
			}()

			early := 0
			select {
			case early = <-answered:
			case <-time.After(50 * time.Millisecond):
				waitSeen(t, r, i+1)
				cancel()
				<-answered
			}
			cancel()

			if early == 0 {
				break
			}

			if early != 429 || time.Now().After(deadline) {
				t.Fatalf("request %d: %d", i, early)
			}
		}
	}

	r.mu.Lock()
	r.block = nil
	r.mu.Unlock()

	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
		if code == 200 {
			return
		}

		if code != 429 || time.Now().After(deadline) {
			t.Fatalf("after callers went away: %d %s", code, body)
		}
	}
}

// The clients send a 503 again. A statement that may have run must not be answered with one.
func TestAStatementThatMayHaveRunIsNotSentAgain(t *testing.T) {
	const insert, read = `INSERT INTO t VALUES (1)`, `SELECT 1`

	for _, tt := range []struct {
		name, sql string
		scopes    []gen.Scope
		status    int
	}{
		{"a write", insert, []gen.Scope{gen.DbRead, gen.DbWrite}, 502},
		{"a write by an administrator", insert, []gen.Scope{gen.DbRead, gen.DbAdmin}, 502},
		{"a read by a writer", read, []gen.Scope{gen.DbRead, gen.DbWrite}, 503},
		{"anything with the reader's key", insert, []gen.Scope{gen.DbRead}, 503},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, "active", "running", "running")
			r.reply = func(string) (int, string) { panic(http.ErrAbortHandler) } // it ran; the answer is lost

			code, body, hdr := r.post(r.path("sql"), r.tok(tt.scopes...), `{"query":"`+tt.sql+`"}`)
			if code != tt.status || problemCode(t, body) != "upstream-unavailable" || (hdr.Get("Retry-After") != "") != (code == 503) {
				t.Fatalf("%d %s %v", code, body, hdr)
			}
		})
	}

	t.Run("through the client", func(t *testing.T) {
		r := newRig(t, "active", "running", "running")
		r.reply = func(string) (int, string) { panic(http.ErrAbortHandler) }

		_, err := client.New(r.srv.URL, r.tok(gen.DbRead, gen.DbWrite)).SQL(ctx, string(r.db.ID), insert)
		if seen, _ := r.seenCopy(); err == nil || len(seen) != 1 {
			t.Fatalf("reached the database %d times: %v", len(seen), err)
		}
	})

	t.Run("a write that was never sent", func(t *testing.T) {
		r := newRig(t, "active", "running", "running")
		r.up.Close()

		if code, body, hdr := r.post(r.path("sql"), r.tok(gen.DbRead, gen.DbWrite), `{"query":"`+insert+`"}`); code != 503 || hdr.Get("Retry-After") == "" {
			t.Fatalf("%d %s", code, body)
		}
	})
}
