package agentapi_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
	_ "github.com/harehare/marquire/internal/store/sqlstore"
)

var ctx = context.Background()

func setup(t *testing.T, token string) (store.Store, *httptest.Server, *agentapi.Client) {
	t.Helper()

	st, err := store.Open(ctx, "sqlite:"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := &agentapi.Server{Store: st, Token: token, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Poll: 10 * time.Millisecond,
		Unseal: func(v string) (string, error) { return strings.TrimPrefix(v, "sealed:"), nil }}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	return st, srv, &agentapi.Client{Base: srv.URL, Token: token}
}

func put(t *testing.T, st store.Store) store.Instance {
	t.Helper()

	in := store.Instance{DatabaseID: ids.NewDatabaseID(), OrgID: ids.NewOrgID(), MqdbVersion: "0.4.2", Generation: 1, DataKey: "sealed:k1", Run: "running", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := st.PutInstance(ctx, in); err != nil {
		t.Fatal(err)
	}

	return in
}

func raw(t *testing.T, method, url, token, body string) int {
	t.Helper()

	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	return res.StatusCode
}

func TestRequiresTheAgentToken(t *testing.T) {
	_, srv, _ := setup(t, "secret")
	for _, tok := range []string{"", "wrong", "secre", "secret2"} {
		if c := raw(t, "GET", srv.URL+"/agent/v1/instances?agent=a1", tok, ""); c != 401 {
			t.Errorf("token %q: %d", tok, c)
		}
	}

	if c := raw(t, "GET", srv.URL+"/agent/v1/instances?agent=a1", "secret", ""); c != 200 {
		t.Errorf("right token: %d", c)
	}
	// An empty configured token disables the API entirely rather than accepting everyone.
	_, srv2, _ := setup(t, "")
	if c := raw(t, "GET", srv2.URL+"/agent/v1/instances?agent=a1", "", ""); c != 401 {
		t.Errorf("no token configured: %d", c)
	}
}

func TestListGivesThePlainKeyAndOnlyTheAgentsWork(t *testing.T) {
	st, _, c := setup(t, "secret")
	mine, other := put(t, st), put(t, st)
	_ = st.ClaimInstance(ctx, mine.DatabaseID, "a1")
	_ = st.ClaimInstance(ctx, other.DatabaseID, "a2")

	items, etag, changed, err := c.List(ctx, "a1", "", 0)
	if err != nil || !changed || etag == "" || len(items) != 1 || items[0].ID != string(mine.DatabaseID) || items[0].DataKey != "k1" || items[0].Run != "running" {
		t.Fatalf("%+v %q %v %v", items, etag, changed, err)
	}
}

// An agent is told what each database may use: its organization's plan, and what an operator set
// for the organization alone. A change reaches it in the next list, without restarting anything.
func TestListSaysWhatADatabaseMayUse(t *testing.T) {
	st, _, c := setup(t, "secret")

	org := store.Org{ID: ids.NewOrgID(), Name: "acme", Plan: "free", CreatedAt: time.Now()}
	if err := st.CreateOrg(ctx, org); err != nil {
		t.Fatal(err)
	}

	in := store.Instance{DatabaseID: ids.NewDatabaseID(), OrgID: org.ID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "sealed:k1", Run: "running", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := st.PutInstance(ctx, in); err != nil {
		t.Fatal(err)
	}
	_ = st.ClaimInstance(ctx, in.DatabaseID, "a1")

	list := func() agentapi.Instance {
		t.Helper()

		items, _, _, err := c.List(ctx, "a1", "", 0)
		if err != nil || len(items) != 1 {
			t.Fatalf("%+v %v", items, err)
		}

		return items[0]
	}

	if l := list().Limits; l == nil || l.MemoryBytes != 256<<20 || l.CPUs != 0.5 {
		t.Fatalf("the free plan's: %+v", l)
	}

	mem := int64(1 << 30)
	if err := st.SetOrgLimits(ctx, org.ID, plan.Override{DBMemoryBytes: &mem}); err != nil {
		t.Fatal(err)
	}

	if l := list().Limits; l == nil || l.MemoryBytes != 1<<30 || l.CPUs != 0.5 {
		t.Fatalf("the organization's own memory, the plan's CPU: %+v", l)
	}

	// An organization the control plane does not know leaves it to the agent.
	other := put(t, st)
	_ = st.ClaimInstance(ctx, other.DatabaseID, "a1")

	items, _, _, _ := c.List(ctx, "a1", "", 0)
	for _, it := range items {
		if it.ID == string(other.DatabaseID) && it.Limits != nil {
			t.Fatalf("limits of an unknown organization: %+v", it.Limits)
		}
	}
}

func TestLongPollWaitsForAChangeAndTimesOutQuietly(t *testing.T) {
	st, _, c := setup(t, "secret")
	in := put(t, st)
	_, etag, _, _ := c.List(ctx, "a1", "", 0)

	start := time.Now()

	_, _, changed, err := c.List(ctx, "a1", etag, time.Second)
	if err != nil || changed || time.Since(start) < 900*time.Millisecond {
		t.Fatalf("quiet poll: changed=%v err=%v after %v", changed, err, time.Since(start))
	}

	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = st.SetInstanceRun(ctx, in.DatabaseID, "stopped", time.Now())
	}()
	start = time.Now()

	items, etag2, changed, err := c.List(ctx, "a1", etag, 5*time.Second)
	if err != nil || !changed || etag2 == etag || items[0].Run != "stopped" {
		t.Fatalf("after change: %+v changed=%v err=%v", items, changed, err)
	}

	if d := time.Since(start); d < 100*time.Millisecond || d > 2*time.Second {
		t.Fatalf("returned after %v", d)
	}
}

func TestKeysAreSentOnlyToTheOwner(t *testing.T) {
	st, _, c := setup(t, "secret")
	in := put(t, st)

	items, etag, _, err := c.List(ctx, "a1", "", 0)
	if err != nil || len(items) != 1 || items[0].DataKey != "" {
		t.Fatalf("unclaimed: %+v %v", items, err)
	}

	if err := c.Claim(ctx, "a1", string(in.DatabaseID)); err != nil {
		t.Fatal(err)
	}

	items, _, changed, err := c.List(ctx, "a1", etag, 0)
	if err != nil || !changed || len(items) != 1 || items[0].DataKey != "k1" {
		t.Fatalf("claimed: %+v %v %v", items, changed, err)
	}
}

func TestClaimAndReport(t *testing.T) {
	st, _, c := setup(t, "secret")

	in := put(t, st)
	if err := c.Claim(ctx, "a1", string(in.DatabaseID)); err != nil {
		t.Fatal(err)
	}

	if err := c.Claim(ctx, "a2", string(in.DatabaseID)); err != agentapi.ErrConflict {
		t.Fatalf("second claim: %v", err)
	}

	if err := c.Claim(ctx, "a1", ids.New()); err != agentapi.ErrGone {
		t.Fatalf("unknown: %v", err)
	}

	r := agentapi.Report{Agent: "a1", ObservedGeneration: 1, Phase: "running", Addr: "127.0.0.1:8080"}
	if err := c.Report(ctx, string(in.DatabaseID), r); err != nil {
		t.Fatal(err)
	}

	r.Agent = "a2"
	if err := c.Report(ctx, string(in.DatabaseID), r); err != agentapi.ErrConflict {
		t.Fatalf("report by a stranger: %v", err)
	}

	got, _ := st.GetInstance(ctx, in.DatabaseID)
	if got.Phase != "running" || got.Addr != "127.0.0.1:8080" || got.ReportedAt == nil {
		t.Fatalf("%+v", got)
	}
}

func TestInputIsValidated(t *testing.T) {
	st, srv, _ := setup(t, "secret")
	in := put(t, st)
	u := srv.URL + "/agent/v1/instances/" + string(in.DatabaseID)

	cases := []struct{ name, url, body string }{
		{"bad agent id", u + "/claim", `{"agent":"../etc"}`},
		{"unknown field", u + "/claim", `{"agent":"a1","admin":true}`},
		{"bad phase", u + "/report", `{"agent":"a1","phase":"on fire"}`},
		{"bad address", u + "/report", `{"agent":"a1","phase":"running","addr":"http://evil/x"}`},
		{"not json", u + "/report", `nope`},
	}
	for _, c := range cases {
		if code := raw(t, "POST", c.url, "secret", c.body); code != 400 {
			t.Errorf("%s: %d", c.name, code)
		}
	}

	if code := raw(t, "GET", srv.URL+"/agent/v1/instances?agent=BAD ID", "secret", ""); code != 400 {
		t.Errorf("list with a bad agent id: %d", code)
	}
}

func TestOpsAreListedToTheirAgentOnlyAndWakeTheLongPoll(t *testing.T) {
	st, _, c := setup(t, "secret")

	_, etag, _, err := c.Work(ctx, "a1", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	// An op for a1 ends a1's long poll at once; a2's list does not change.
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = st.PutOp(ctx, store.InstanceOp{ID: "op1", Kind: "backup", AgentID: "a1", DatabaseID: "d1", BackupID: "b1", MqdbVersion: "0.4.2", CreatedAt: time.Now()})
	}()

	w, _, changed, err := c.Work(ctx, "a1", etag, 5*time.Second)
	if err != nil || !changed || len(w.Ops) != 1 {
		t.Fatalf("%+v %v %v", w, changed, err)
	}

	if op := w.Ops[0]; op.ID != "op1" || op.Kind != "backup" || op.DatabaseID != "d1" || op.BackupID != "b1" || op.MqdbVersion != "0.4.2" {
		t.Fatalf("%+v", op)
	}

	if w2, _, _, _ := c.Work(ctx, "a2", "", 0); len(w2.Ops) != 0 {
		t.Fatalf("another agent was shown the op: %+v", w2.Ops)
	}
	// Once reported, it is no longer work.
	if err := c.ReportOp(ctx, "op1", agentapi.OpReport{Agent: "a1", State: "succeeded", Bytes: 99}); err != nil {
		t.Fatal(err)
	}

	if w3, _, _, _ := c.Work(ctx, "a1", "", 0); len(w3.Ops) != 0 {
		t.Fatalf("a finished op is still listed: %+v", w3.Ops)
	}

	if got, _ := st.GetOp(ctx, "backup", "d1", "b1"); got.State != "succeeded" || got.Bytes != 99 {
		t.Fatalf("%+v", got)
	}
}

func TestOnlyTheOwningAgentCanReportAnOpAndTheReportIsChecked(t *testing.T) {
	st, srv, c := setup(t, "secret")

	_, _ = st.PutOp(ctx, store.InstanceOp{ID: "op1", Kind: "backup", AgentID: "a1", DatabaseID: "d1", BackupID: "b1", MqdbVersion: "0.4.2", CreatedAt: time.Now()})
	if err := c.ReportOp(ctx, "op1", agentapi.OpReport{Agent: "a2", State: "succeeded"}); err != agentapi.ErrConflict {
		t.Fatalf("another agent: %v", err)
	}

	if err := c.ReportOp(ctx, "nope", agentapi.OpReport{Agent: "a1", State: "succeeded"}); err != agentapi.ErrGone {
		t.Fatalf("unknown op: %v", err)
	}

	url := srv.URL + "/agent/v1/ops/op1/report"
	for name, body := range map[string]string{
		"pending is not a result": `{"agent":"a1","state":"pending"}`,
		"unknown state":           `{"agent":"a1","state":"done"}`,
		"negative size":           `{"agent":"a1","state":"succeeded","bytes":-1}`,
		"bad agent":               `{"agent":"A B","state":"succeeded"}`,
		"unknown field":           `{"agent":"a1","state":"succeeded","x":1}`,
	} {
		if code := raw(t, "POST", url, "secret", body); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}

	if code := raw(t, "POST", url, "", `{"agent":"a1","state":"succeeded"}`); code != 401 {
		t.Errorf("no token: %d", code)
	}

	if got, _ := st.GetOp(ctx, "backup", "d1", "b1"); got.State != "pending" {
		t.Fatalf("a bad report changed the op: %+v", got)
	}
}

// New databases are offered to one agent each, spread by free disk; one left unclaimed is soon
// offered to everyone.
func TestNewDatabasesAreOfferedByRoom(t *testing.T) {
	st, _, c := setup(t, "secret")
	now := time.Now()

	for id, free := range map[string]int64{"small": 10 << 30, "big": 30 << 30} {
		if err := st.TouchAgent(ctx, id, now); err != nil {
			t.Fatal(err)
		}

		if err := st.SetAgentCapacity(ctx, id, free, 0); err != nil {
			t.Fatal(err)
		}
	}

	for range 4 {
		put(t, st)
	}
	offered := func(agent string) int {
		t.Helper()
		items, _, _, err := c.List(ctx, agent, "", 0)
		if err != nil {
			t.Fatal(err)
		}

		return len(items)
	}

	if big, small := offered("big"), offered("small"); big != 3 || small != 1 {
		t.Fatalf("big %d, small %d", big, small)
	}
	old := put(t, st)
	old.CreatedAt = now.Add(-time.Hour)
	old.DatabaseID = ids.NewDatabaseID()

	if err := st.PutInstance(ctx, old); err != nil {
		t.Fatal(err)
	}
	// The one nobody took in time is shown to both.
	if total := offered("big") + offered("small"); total != 7 {
		t.Fatalf("offered %d times in all", total)
	}
}

// An op that failed and was asked for again before the agent looked is still news to it.
func TestAnOpAskedForAgainIsSentAgain(t *testing.T) {
	st, _, c := setup(t, "secret")
	asked := time.Now()
	op := store.InstanceOp{ID: ids.New(), Kind: store.InstanceBackup, AgentID: "a1", DatabaseID: ids.NewDatabaseID(), BackupID: "b1", MqdbVersion: "0.5.0", CreatedAt: asked}

	if _, err := st.PutOp(ctx, op); err != nil {
		t.Fatal(err)
	}
	work, etag, _, err := c.Work(ctx, "a1", "", 0)
	if err != nil || len(work.Ops) != 1 {
		t.Fatalf("%+v %v", work, err)
	}

	if err := st.ReportOp(ctx, work.Ops[0].ID, "a1", store.InstanceOpFailed, 0, "no luck", asked); err != nil {
		t.Fatal(err)
	}
	op.CreatedAt = asked.Add(time.Second)

	if _, err := st.PutOp(ctx, op); err != nil {
		t.Fatal(err)
	}

	if work, _, changed, err := c.Work(ctx, "a1", etag, 0); err != nil || !changed || len(work.Ops) != 1 {
		t.Fatalf("not sent again: %+v %v %v", work, changed, err)
	}
}

func TestReportKeepsEachSizeReadingAsMetrics(t *testing.T) {
	st, _, c := setup(t, "secret")
	in := put(t, st)

	if err := c.Claim(ctx, "a1", string(in.DatabaseID)); err != nil {
		t.Fatal(err)
	}
	size, docs, mem, cpu := int64(4096), int64(3), int64(50<<20), int64(2_000_000)

	// Memory and CPU come together or not at all: one without the other says nothing usable.
	for _, r := range []agentapi.Report{
		{Agent: "a1", Phase: "running", StoreBytes: &size, Documents: &docs, MemoryBytes: &mem, CPUMicros: &cpu},
		{Agent: "a1", Phase: "running", StoreBytes: &size, Documents: &docs, MemoryBytes: &mem},
	} {
		if err := c.Report(ctx, string(in.DatabaseID), r); err != nil {
			t.Fatal(err)
		}
		// The same minute replaces the earlier reading, so look at the first, then clear for the next.
		got, err := st.ListMetrics(ctx, in.DatabaseID, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		if err != nil || len(got) == 0 {
			t.Fatalf("readings = %+v, %v", got, err)
		}
		// Normally one: a report in the same minute replaces the earlier. Look at the newest.
		got = got[len(got)-1:]

		if r.CPUMicros != nil && (got[0].MemoryBytes == nil || *got[0].MemoryBytes != mem || *got[0].CPUMicros != cpu || got[0].StoreBytes != size) {
			t.Fatalf("with use: %+v", got[0])
		}

		if r.CPUMicros == nil && (got[0].MemoryBytes != nil || got[0].CPUMicros != nil || got[0].StoreBytes != size) {
			t.Fatalf("with half the use: %+v", got[0])
		}
	}

	if err := c.Report(ctx, string(in.DatabaseID), agentapi.Report{Agent: "a1", Phase: "running"}); err != nil {
		t.Fatal(err)
	}

	if got, _ := st.ListMetrics(ctx, in.DatabaseID, time.Now().Add(-time.Hour), time.Now().Add(time.Hour)); len(got) > 2 {
		t.Fatalf("a report without a size reading must add none: %+v", got) // two only if the minute turned
	}
}
