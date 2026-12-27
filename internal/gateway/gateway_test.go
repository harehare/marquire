package gateway_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/datakey"
	"github.com/harehare/marquire/internal/gateway"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
	_ "github.com/harehare/marquire/internal/store/sqlstore"
)

var ctx = context.Background()

// auth treats "Bearer <org>:<scopes>" as a token, which is enough to test the gateway alone.
type auth struct{}

// authDown makes the fake authenticator behave as if the token store were unreachable.
var authDown atomic.Bool

func (auth) Authenticate(w http.ResponseWriter, r *http.Request) (gateway.Caller, gateway.Outcome) {
	if authDown.Load() {
		return gateway.Caller{}, gateway.Unavailable
	}

	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.Contains(tok, ":") {
		auth{}.Problem(w, r, 401, "unauthorized", "Unauthorized", "no", 0)
		return gateway.Caller{}, gateway.Denied
	}
	org, scopes, _ := strings.Cut(tok, ":")
	scopes, only, limited := strings.Cut(scopes, "@") // "<org>:<scopes>@<database id>" is limited to that database

	c := gateway.Caller{OrgID: ids.OrgID(org), Can: func(s gen.Scope) bool { return strings.Contains(scopes, string(s)) }}
	if limited {
		c.CanUseDatabase = func(id ids.DatabaseID) bool { return string(id) == only }
	}
	c.AllowsRequest = func(r *http.Request) bool { return r.Header.Get("X-Test-From") != "outside" }

	return c, gateway.Authenticated
}

func (auth) Problem(w http.ResponseWriter, r *http.Request, status int, code problem.Code, title, detail string, retry time.Duration) {
	w.Header().Set("Content-Type", "application/problem+json")

	if retry > 0 {
		w.Header().Set("Retry-After", "2")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "type": "urn:marquire:problem:" + code, "detail": detail})
}

type rig struct {
	t      *testing.T
	st     store.Store
	gw     *gateway.Gateway
	srv    *httptest.Server
	org    ids.OrgID
	db     store.Database
	up     *httptest.Server
	mu     sync.Mutex
	seen   []http.Header
	bodies []string
	// peers are the distinct client addresses the upstream has seen: one per connection.
	peers map[string]bool
	// delay, when set, makes every upstream request take that long, so requests overlap.
	delay time.Duration
	// block, when set, holds every upstream request until it is closed.
	block chan struct{}
	// reply, when set, answers each upstream request from its body instead of with an empty result.
	reply func(body string) (status int, answer string)
}

func newRig(t *testing.T, state, run, phase string) *rig {
	t.Helper()

	st, err := store.Open(ctx, "sqlite:"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &rig{t: t, st: st, org: ids.NewOrgID()}
	r.up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		r.mu.Lock()

		r.seen, r.bodies = append(r.seen, q.Header.Clone()), append(r.bodies, string(b))
		if r.peers == nil {
			r.peers = map[string]bool{}
		}
		r.peers[q.RemoteAddr] = true
		hold, delay, reply := r.block, r.delay, r.reply
		r.mu.Unlock()
		time.Sleep(delay)

		if hold != nil {
			<-hold
		}
		w.Header().Set("X-Upstream-Path", q.URL.Path+"?"+q.URL.RawQuery)

		if reply != nil {
			status, answer := reply(string(b))
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer)

			return
		}
		_, _ = io.WriteString(w, `{"rows":[]}`)
	}))
	t.Cleanup(r.up.Close)

	now := time.Now()
	if err := st.CreateOrg(ctx, store.Org{ID: r.org, Name: "acme", Plan: "free", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}

	// Many tests send more than a free organization may; the shares have tests of their own.
	unlimited := 0
	if err := st.SetOrgLimits(ctx, r.org, plan.Override{MaxConcurrentQueries: &unlimited, MaxRequestsPerSecond: &unlimited}); err != nil {
		t.Fatal(err)
	}

	r.db = store.Database{ID: ids.NewDatabaseID(), OrgID: r.org, Name: "docs", MqdbVersion: "0.4.2", State: store.DatabaseState(state), Version: 1, Generation: 1, CreatedAt: now, UpdatedAt: now}
	if err := st.CreateDatabase(ctx, r.db); err != nil {
		t.Fatal(err)
	}

	in := store.Instance{DatabaseID: r.db.ID, OrgID: r.org, MqdbVersion: "0.4.2", Generation: 1, DataKey: "sealed:instance-key", Run: store.RunState(run), CreatedAt: now, UpdatedAt: now}
	if err := st.PutInstance(ctx, in); err != nil {
		t.Fatal(err)
	}

	if err := st.ClaimInstance(ctx, r.db.ID, "a"); err != nil {
		t.Fatal(err)
	}

	if err := st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: store.InstancePhase(phase), Addr: r.up.Listener.Addr().String(), ObservedGeneration: 1}, now.Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	r.gw = &gateway.Gateway{Store: st, Auth: auth{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Unseal:           func(s string) (string, error) { return strings.TrimPrefix(s, "sealed:"), nil },
		ColdStartTimeout: 400 * time.Millisecond, Poll: 10 * time.Millisecond, IdleAfter: time.Minute}
	r.srv = httptest.NewServer(r.gw.Handler())
	t.Cleanup(r.srv.Close)

	return r
}

func (r *rig) post(path, token, body string, hdr ...string) (int, string, http.Header) {
	r.t.Helper()
	return r.do("POST", path, token, body, hdr...)
}

func (r *rig) do(method, path, token, body string, hdr ...string) (int, string, http.Header) {
	r.t.Helper()

	req, _ := http.NewRequest(method, r.srv.URL+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)

	return res.StatusCode, string(b), res.Header
}

func (r *rig) seenCopy() ([]http.Header, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]http.Header(nil), r.seen...), append([]string(nil), r.bodies...)
}

func (r *rig) tok(scopes ...gen.Scope) string {
	return string(r.org) + ":" + strings.Join(slices.Collect(func(yield func(string) bool) {
		for _, s := range scopes {
			if !yield(string(s)) {
				return
			}
		}
	}), " ")
}
func (r *rig) path(kind string) string { return "/v1/databases/" + string(r.db.ID) + "/" + kind }

func TestProxiesWithThePlatformKeyAndNothingOfTheCaller(t *testing.T) {
	r := newRig(t, "active", "running", "running")

	code, body, hdr := r.post(r.path("sql")+"?x=1", r.tok(gen.DbRead), `{"query":"select 1"}`,
		"Api-Key", "caller-api-key", "Cookie", "session=1", "X-Forwarded-For", "9.9.9.9")
	if code != 200 || body != `{"rows":[]}` {
		t.Fatalf("%d %s", code, body)
	}

	if hdr.Get("X-Upstream-Path") != "/sql?" {
		t.Fatalf("upstream path = %q", hdr.Get("X-Upstream-Path"))
	}

	if hdr.Get("X-Marquire-Cold-Start") != "" {
		t.Fatal("warm request marked cold")
	}
	seen, bodies := r.seenCopy()
	h := seen[0]
	// A caller who may only read is given the instance's read-only key, not its key.
	if h.Get("Authorization") != "Bearer "+datakey.Derive("instance-key", datakey.Reader) || h.Get("Api-Key") != "" || h.Get("Cookie") != "" || h.Get("X-Forwarded-For") != "" {
		t.Fatalf("headers sent upstream: %v", h)
	}

	if bodies[0] != `{"query":"select 1"}` {
		t.Fatalf("body = %q", bodies[0])
	}
	// mq-db releases still have /mq, which reads files; it is deliberately not exposed.
	if code, _, _ := r.post(r.path("mq"), r.tok(gen.DbRead), `{}`); code != 404 {
		t.Fatalf("mq: %d", code)
	}
}

func TestAccessRules(t *testing.T) {
	r := newRig(t, "active", "running", "running")

	cases := []struct {
		name, path, token string
		want              int
	}{
		{"no token", r.path("sql"), "", 401},
		{"no read scope", r.path("sql"), r.tok(gen.DbWrite), 403},
		{"another org", r.path("sql"), ids.New() + ":db:read", 404},
		{"unknown database", "/v1/databases/" + ids.New() + "/sql", r.tok(gen.DbRead), 404},
		{"not a uuid", "/v1/databases/docs/sql", r.tok(gen.DbRead), 404},
	}
	for _, c := range cases {
		if code, _, _ := r.post(c.path, c.token, `{}`); code != c.want {
			t.Errorf("%s: %d, want %d", c.name, code, c.want)
		}
	}

	if seen, _ := r.seenCopy(); len(seen) != 0 {
		t.Fatalf("%d requests reached the instance", len(seen))
	}
}

// A token limited to one database reaches it and nothing else; another database answers as if it
// did not exist, and nothing of the refused request reaches an instance.
func TestALimitedTokenReachesOnlyItsDatabases(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	if code, _, _ := r.post(r.path("sql"), string(r.org)+":db:read@"+string(r.db.ID), `{}`); code != 200 {
		t.Fatalf("its own database: %d", code)
	}

	seen, _ := r.seenCopy()
	if code, _, _ := r.post(r.path("sql"), string(r.org)+":db:read@"+ids.New(), `{}`); code != 404 {
		t.Fatalf("another database: %d", code)
	}

	if after, _ := r.seenCopy(); len(after) != len(seen) {
		t.Fatal("a refused request reached the instance")
	}
}

func TestOnlyActiveDatabasesAreQueryable(t *testing.T) {
	for _, state := range []string{"creating", "deleting", "failed"} {
		r := newRig(t, state, "running", "running")

		code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
		if code != 409 || !strings.Contains(body, state) {
			t.Errorf("%s: %d %s", state, code, body)
		}
	}
}

func TestColdStartWaitsForTheAgent(t *testing.T) {
	r := newRig(t, "active", "stopped", "stopped")

	go func() { // the agent: starts the instance a little later
		for {
			in, _ := r.st.GetInstance(ctx, r.db.ID)
			if in.Run == "running" {
				time.Sleep(80 * time.Millisecond)
				_ = r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: "running", Addr: r.up.Listener.Addr().String(), ObservedGeneration: 1}, time.Now())

				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	start := time.Now()

	code, _, hdr := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	if code != 200 || hdr.Get("X-Marquire-Cold-Start") != "true" || time.Since(start) < 80*time.Millisecond {
		t.Fatalf("cold start: %d %v after %v", code, hdr, time.Since(start))
	}

	if in, _ := r.st.GetInstance(ctx, r.db.ID); in.Run != "running" {
		t.Fatalf("run = %s", in.Run)
	}
}

func TestColdStartTimeoutAsksTheClientToRetry(t *testing.T) {
	r := newRig(t, "active", "stopped", "stopped") // no agent will answer
	start := time.Now()

	code, body, hdr := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	if code != 503 || hdr.Get("Retry-After") == "" || !strings.Contains(body, "cold-start-timeout") {
		t.Fatalf("%d %v %s", code, hdr, body)
	}

	if d := time.Since(start); d < 350*time.Millisecond || d > 3*time.Second {
		t.Fatalf("waited %v", d)
	}

	if seen, _ := r.seenCopy(); len(seen) != 0 {
		t.Fatal("proxied to an instance that is not running")
	}
}

// Asked to stop and then to run again before the agent has told of the stop, an instance still
// looks as if it ran.
func TestARequestDuringAStopWaitsForTheNewStart(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	time.Sleep(5 * time.Millisecond) // later than the report
	gone := deadAddr(t)

	if err := r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: store.PhaseRunning, Addr: gone, ObservedGeneration: 1}, time.Now()); err != nil {
		t.Fatal(err)
	}

	for _, run := range []store.RunState{store.RunStopped, store.RunRunning} {
		if err := r.st.SetInstanceRun(ctx, r.db.ID, run, time.Now().Add(time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}

	go func() {
		time.Sleep(80 * time.Millisecond)
		_ = r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: store.PhaseRunning, Addr: r.up.Listener.Addr().String(), ObservedGeneration: 1}, time.Now())
	}()

	if code, body, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
}

// An agent that never saw the stop has nothing new to report: what it runs is used as it is.
func TestAStopTheAgentNeverSawDelaysNothing(t *testing.T) {
	r := newRig(t, "active", "running", "running")

	if err := r.st.SetInstanceRun(ctx, r.db.ID, store.RunRunning, time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	if code, body, hdr := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 200 || hdr.Get("X-Marquire-Cold-Start") != "" {
		t.Fatalf("%d %s %v", code, body, hdr)
	}
}

func TestADeadInstanceIsAnErrorTheClientCanRetry(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.up.Close() // the process died; the store still says running

	code, body, hdr := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	if code != 503 || hdr.Get("Retry-After") == "" || !strings.Contains(body, "upstream-unavailable") {
		t.Fatalf("%d %v %s", code, hdr, body)
	}
}

func TestRequestBodyIsLimited(t *testing.T) {
	r := newRig(t, "active", "running", "running")

	code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), strings.Repeat("x", 2<<20))
	if code == 200 {
		t.Fatal("a 2 MiB body was accepted")
	}

	_, bodies := r.seenCopy()
	for _, b := range bodies {
		if len(b) > 1<<20 {
			t.Fatalf("%d bytes reached the instance", len(b))
		}
	}
}

func TestIdleDatabasesScaleToZeroUnlessBusy(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clock := time.Now()

	r.gw.Now = func() time.Time { return clock }
	if n := r.gw.ReapOnce(ctx); n != 0 {
		t.Fatalf("a fresh instance was stopped: %d", n)
	}
	clock = clock.Add(2 * time.Minute)

	if n := r.gw.ReapOnce(ctx); n != 1 {
		t.Fatalf("reaped %d", n)
	}

	if in, _ := r.st.GetInstance(ctx, r.db.ID); in.Run != "stopped" {
		t.Fatalf("run = %s", in.Run)
	}
	// A request after the reaper's decision wakes it again.
	_ = r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: "stopped", ObservedGeneration: 1}, clock)

	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: "running", Addr: r.up.Listener.Addr().String(), ObservedGeneration: 1}, time.Now())
	}()

	if code, _, hdr := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`); code != 200 || hdr.Get("X-Marquire-Cold-Start") != "true" {
		t.Fatalf("wake: %d %v", code, hdr)
	}
}

func TestTheKeyIsTheNarrowestOneTheCallersScopesNeed(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	for _, c := range []struct {
		scopes []gen.Scope
		want   string
	}{
		{[]gen.Scope{gen.DbRead}, "Bearer " + datakey.Derive("instance-key", datakey.Reader)},
		{[]gen.Scope{gen.DbRead, gen.DbWrite}, "Bearer " + datakey.Derive("instance-key", datakey.Writer)},
		{[]gen.Scope{gen.DbRead, gen.DbWrite, gen.DbAdmin}, "Bearer instance-key"},
		{[]gen.Scope{gen.DbRead, gen.DbAdmin}, "Bearer instance-key"},
		{[]gen.Scope{gen.DbWrite}, ""}, // may not even read: refused before anything is sent
	} {
		before, _ := r.seenCopy()
		code, _, _ := r.post(r.path("sql"), r.tok(c.scopes...), `{"query":"select 1"}`)

		after, _ := r.seenCopy()
		if c.want == "" {
			if code != 403 || len(after) != len(before) {
				t.Errorf("%q: %d, %d requests reached the instance", c.scopes, code, len(after)-len(before))
			}
			continue
		}

		if code != 200 || len(after) != len(before)+1 || after[len(after)-1].Get("Authorization") != c.want {
			t.Errorf("%q: %d, authorization %q, want %q", c.scopes, code, after[len(after)-1].Get("Authorization"), c.want)
		}
	}
}

func TestDocumentsCanBeWrittenWithTheWriteScopeAndTheFullKey(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	body := `{"path":"notes/a.md","content":"# A"}`

	// A reader may not, and nothing reaches the instance.
	if code, _, _ := r.do("PUT", r.path("documents"), r.tok(gen.DbRead), body); code != 403 {
		t.Fatalf("a reader put a document: %d", code)
	}

	if code, _, _ := r.do("DELETE", r.path("documents")+"?path=notes/a.md", r.tok(gen.DbRead), ""); code != 403 {
		t.Fatalf("a reader deleted a document: %d", code)
	}

	if code, _, _ := r.do("PUT", r.path("documents"), "", body); code != 401 {
		t.Fatalf("no token: %d", code)
	}

	if code, _, _ := r.do("PUT", "/v1/databases/"+ids.New()+"/documents", r.tok(gen.DbWrite), body); code != 404 {
		t.Fatalf("unknown database: %d", code)
	}

	if code, _, _ := r.do("PUT", r.path("documents"), ids.New()+":db:write", body); code != 404 {
		t.Fatalf("another org: %d", code)
	}

	if seen, _ := r.seenCopy(); len(seen) != 0 {
		t.Fatalf("%d requests reached the instance", len(seen))
	}

	code, _, hdr := r.do("PUT", r.path("documents")+"?evil=1", r.tok(gen.DbWrite), body, "Api-Key", "caller")
	if code != 200 || hdr.Get("X-Upstream-Path") != "/documents?" {
		t.Fatalf("put: %d %v", code, hdr)
	}

	code, _, hdr = r.do("DELETE", r.path("documents")+"?path=notes%2Fa%20b.md&evil=1", r.tok(gen.DbWrite), "")
	if code != 200 || hdr.Get("X-Upstream-Path") != "/documents?path=notes%2Fa+b.md" {
		t.Fatalf("delete forwards only the path: %d %q", code, hdr.Get("X-Upstream-Path"))
	}

	seen, bodies := r.seenCopy()
	if len(seen) != 2 || bodies[0] != body {
		t.Fatalf("%d requests, bodies %q", len(seen), bodies)
	}

	for _, h := range seen {
		// db:write without db:admin gets the writer key, which cannot change schema.
		if h.Get("Authorization") != "Bearer "+datakey.Derive("instance-key", datakey.Writer) || h.Get("Api-Key") != "" {
			t.Fatalf("headers sent upstream: %v", h)
		}
	}
	// Other methods are not routes.
	if code, _, _ := r.do("PATCH", r.path("documents"), r.tok(gen.DbWrite), ""); code != 405 && code != 404 {
		t.Fatalf("PATCH: %d", code)
	}
}

func TestTheGatewaySwitchesToTheNewKeyOnlyOnceTheAgentHasApplied(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.gw.KeyGrace = time.Minute
	auth := func() string {
		before, _ := r.seenCopy()
		if code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead, gen.DbWrite, gen.DbAdmin), `{"query":"select 1"}`); code != 200 {
			t.Fatalf("query: %d", code)
		}

		after, _ := r.seenCopy()
		if len(after) != len(before)+1 {
			t.Fatal("the request did not reach the instance")
		}

		return after[len(after)-1].Get("Authorization")
	}
	report := func(epoch int64) {
		if err := r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: "running", Addr: r.up.Listener.Addr().String(), ObservedGeneration: 1, ObservedKeyEpoch: epoch}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	if auth() != "Bearer instance-key" {
		t.Fatal("before rotating")
	}

	staged, err := r.st.BeginKeyRotation(ctx, r.db.ID, "sealed:next-key", false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// The agent has not applied the staged key: the instance would refuse it, so keep the old one.
	r.gw.SweepKeys(ctx)

	if auth() != "Bearer instance-key" {
		t.Fatal("the gateway switched before the instance accepted the new key")
	}
	report(staged.KeyEpoch)
	r.gw.SweepKeys(ctx)

	if auth() != "Bearer next-key" {
		t.Fatal("the gateway did not switch once the key was applied")
	}
	// A reader gets a key derived from the new one.
	before, _ := r.seenCopy()
	r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)

	after, _ := r.seenCopy()
	if after[len(before)].Get("Authorization") != "Bearer "+datakey.Derive("next-key", datakey.Reader) {
		t.Fatal("a reader's key does not follow the rotation")
	}
	// The previous key is dropped only after the grace period.
	r.gw.SweepKeys(ctx)

	if in, _ := r.st.GetInstance(ctx, r.db.ID); in.PrevDataKey == "" {
		t.Fatal("the previous key was dropped before the grace period")
	}
	r.gw.KeyGrace = -time.Minute
	r.gw.SweepKeys(ctx)

	if in, _ := r.st.GetInstance(ctx, r.db.ID); in.PrevDataKey != "" {
		t.Fatal("the previous key outlived the grace period")
	}
}

// Under load the gateway reuses its connections to a database. If it kept only a few idle ones,
// every burst would open and close dozens of sockets, and a busy service would run out of local
// ports ("can't assign requested address") and answer 503. The load test found this at about
// 5,000 queries a second.
func TestReusesConnectionsToTheDatabaseUnderConcurrency(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.mu.Lock()
	r.delay = 25 * time.Millisecond // long enough that the 32 requests of a round overlap
	r.mu.Unlock()

	const workers, rounds = 32, 8
	for round := 0; round < rounds; round++ {
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()

				if code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{"query":"SELECT 1"}`); code != 200 {
					t.Errorf("status %d", code)
				}
			}()
		}
		wg.Wait()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// 32 at a time can need 32 connections, once. Eight rounds must not need 8 times that.
	if n := len(r.peers); n > workers+8 {
		t.Fatalf("%d connections for %d requests: they are not being reused", n, workers*rounds)
	}
}

// An instance on another host serves TLS and says so in its address.
func TestInstancesServingTLSAreVerified(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"rows":["tls"]}`) }))
	t.Cleanup(up.Close)

	if err := r.st.ReportInstance(ctx, r.db.ID, "a", store.InstanceReport{Phase: store.PhaseRunning, Addr: up.URL, ObservedGeneration: 1}, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Newer than the report, so that the address is tried first (see serving).
	if err := r.st.SetInstanceRun(ctx, r.db.ID, store.RunRunning, time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	query := func(trust *tls.Config) (int, string) {
		gw := &gateway.Gateway{Store: r.st, Auth: auth{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), UpstreamTLS: trust,
			Unseal: func(s string) (string, error) { return strings.TrimPrefix(s, "sealed:"), nil }}
		srv := httptest.NewServer(gw.Handler())
		defer srv.Close()

		req, _ := http.NewRequest("POST", srv.URL+"/v1/databases/"+string(r.db.ID)+"/sql", strings.NewReader(`{"query":"select 1"}`))
		req.Header.Set("Authorization", "Bearer "+r.tok(gen.DbRead))

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)

		return res.StatusCode, string(b)
	}

	trusted := up.Client().Transport.(*http.Transport).TLSClientConfig
	if code, body := query(trusted); code != 200 || !strings.Contains(body, "tls") {
		t.Fatalf("trusted: %d %s", code, body)
	}

	if code, _ := query(nil); code != 503 {
		t.Fatalf("a certificate from an unknown authority: %d", code)
	}
}

func TestADatabaseIsReapedByItsOwnIdleTime(t *testing.T) {
	r := newRig(t, "active", "running", "running") // the gateway's idle time is one minute
	clock := time.Now()
	r.gw.Now = func() time.Time { return clock }

	in, err := r.st.GetInstance(ctx, r.db.ID)
	if err != nil {
		t.Fatal(err)
	}
	slow := 3600
	in.Config.IdleAfterS = &slow
	in.Generation++
	in.UpdatedAt = clock

	if err := r.st.PutInstance(ctx, in); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(30 * time.Minute) // well past the gateway's minute

	if n := r.gw.ReapOnce(ctx); n != 0 {
		t.Fatalf("a database that waits an hour was stopped after half of it: %d", n)
	}
	clock = clock.Add(31 * time.Minute)

	if n := r.gw.ReapOnce(ctx); n != 1 {
		t.Fatalf("reaped %d after an hour", n)
	}
}

func TestAnAlwaysOnDatabaseIsNeverReapedAndIsStartedAgain(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clock := time.Now()
	r.gw.Now = func() time.Time { return clock }

	in, _ := r.st.GetInstance(ctx, r.db.ID)
	never := 0
	in.Config.IdleAfterS = &never
	in.Generation++
	in.UpdatedAt = clock

	if err := r.st.PutInstance(ctx, in); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(30 * 24 * time.Hour)

	if n := r.gw.ReapOnce(ctx); n != 0 {
		t.Fatalf("an always-on database was reaped after a month: %d", n)
	}

	// Something stopped it (it was made always-on while it was stopped, say): the next pass starts it.
	if err := r.st.SetInstanceRun(ctx, r.db.ID, store.RunStopped, clock); err != nil {
		t.Fatal(err)
	}
	r.gw.ReapOnce(ctx)

	if got, _ := r.st.GetInstance(ctx, r.db.ID); got.Run != store.RunRunning {
		t.Fatalf("run = %s", got.Run)
	}
}

func TestAHeldDatabaseIsNotWokenAndTheClientIsToRetryLater(t *testing.T) {
	r := newRig(t, "active", "stopped", "stopped")

	if err := r.st.HoldInstance(ctx, r.db.ID, "compact", time.Now()); err != nil {
		t.Fatal(err)
	}
	start := time.Now()

	code, body, hdr := r.post(r.path("sql"), r.tok(gen.DbRead), `{}`)
	if code != 503 || hdr.Get("Retry-After") == "" || !strings.Contains(body, "compacted") {
		t.Fatalf("%d %v %s", code, hdr, body)
	}
	// It answers at once: it does not wait for a start that will not come.
	if d := time.Since(start); d > 300*time.Millisecond {
		t.Fatalf("waited %v", d)
	}

	if got, _ := r.st.GetInstance(ctx, r.db.ID); got.Run != store.RunStopped {
		t.Fatalf("the query woke a held database: run = %s", got.Run)
	}
}

// A protected database takes no direct write: documents are refused before anything is sent, and
// SQL goes with the reader's key whatever the token, so the instance itself refuses a change. A
// reader is not affected, and the database writes again once protection is off.
func TestAProtectedDatabaseTakesNoDirectWrite(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	protect := func(on bool) {
		t.Helper()
		ctx := context.Background()
		d, err := r.st.GetDatabase(ctx, r.org, r.db.ID)
		if err != nil {
			t.Fatal(err)
		}
		d.Config.Protected = &on
		d.Version++

		if err := r.st.UpdateDatabase(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	protect(true)

	body := `{"path":"notes/a.md","content":"# A"}`
	before, _ := r.seenCopy()

	for _, scopes := range [][]gen.Scope{{gen.DbRead, gen.DbWrite}, {gen.DbRead, gen.DbWrite, gen.DbAdmin}} {
		if code, resp, _ := r.do("PUT", r.path("documents"), r.tok(scopes...), body); code != 403 || !strings.Contains(resp, "protected") {
			t.Fatalf("put %q: %d %s", scopes, code, resp)
		}

		if code, _, _ := r.do("DELETE", r.path("documents")+"?path=notes/a.md", r.tok(scopes...), ""); code != 403 {
			t.Fatalf("delete %q: %d", scopes, code)
		}
	}

	if after, _ := r.seenCopy(); len(after) != len(before) {
		t.Fatalf("%d requests reached the instance", len(after)-len(before))
	}

	// SQL still runs, with the reader's key, even for an administrator's.
	for _, scopes := range [][]gen.Scope{{gen.DbRead, gen.DbWrite}, {gen.DbRead, gen.DbWrite, gen.DbAdmin}} {
		code, _, _ := r.post(r.path("sql"), r.tok(scopes...), `{"query":"select 1"}`)

		after, _ := r.seenCopy()
		if got := after[len(after)-1].Get("Authorization"); code != 200 || got != "Bearer "+datakey.Derive("instance-key", datakey.Reader) {
			t.Fatalf("sql %q: %d with %q", scopes, code, got)
		}
	}

	protect(false)

	if code, _, _ := r.do("PUT", r.path("documents"), r.tok(gen.DbRead, gen.DbWrite), body); code != 200 {
		t.Fatalf("put after protection was turned off: %d", code)
	}
}

func TestARefusedStatementIsAProblem(t *testing.T) {
	r := newRig(t, "active", "running", "running")

	for _, said := range []string{`{"error":"unknown table: nope"}`, "unknown table: nope\n"} {
		r.answers(400, said)

		for _, path := range []string{"sql", "sql/transaction"} {
			body := `{"query":"SELECT * FROM nope"}`
			if path == "sql/transaction" {
				body = `{"statements":["SELECT * FROM nope"]}`
			}

			code, got, hdr := r.post(r.path(path), r.tok(gen.DbRead), body)

			var p struct {
				Type, Title, Detail, Error string
				Status                     int
			}
			if err := json.Unmarshal([]byte(got), &p); err != nil || code != 400 || hdr.Get("Content-Type") != "application/problem+json" ||
				!strings.HasPrefix(hdr.Get("Server-Timing"), "db;dur=") ||
				p.Type != "urn:marquire:problem:bad-request" || p.Status != 400 || p.Detail != "unknown table: nope" || p.Error != p.Detail {
				t.Fatalf("%s %q: %d %s %v", path, said, code, got, err)
			}
		}
	}
}
