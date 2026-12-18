package gateway_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/datakey"
	"github.com/harehare/marquire/internal/store"
)

type batchAnswer struct {
	Results []struct {
		Status int             `json:"status"`
		Body   json.RawMessage `json:"body"`
	} `json:"results"`
	Completed int    `json:"completed"`
	Stopped   string `json:"stopped"`
}

func (r *rig) batch(token, body string) (int, batchAnswer, string) {
	r.t.Helper()
	code, raw, _ := r.post(r.path("sql/batch"), token, body)

	var a batchAnswer
	if code == 200 {
		if err := json.Unmarshal([]byte(raw), &a); err != nil {
			r.t.Fatalf("answer %q: %v", raw, err)
		}
	}

	return code, a, raw
}

func TestABatchRunsStatementsInOrderWithTheCallersKey(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.reply = func(body string) (int, string) { return 200, `{"echo":` + body + `}` }

	code, a, raw := r.batch(r.tok(gen.DbRead, gen.DbWrite), `{"queries":["SELECT 1","SELECT 2","SELECT 3"]}`)
	if code != 200 || a.Completed != 3 || len(a.Results) != 3 || a.Stopped != "" {
		t.Fatalf("%d %s", code, raw)
	}

	if !strings.Contains(string(a.Results[1].Body), `"SELECT 2"`) {
		t.Fatalf("results are out of order: %s", raw)
	}

	hdrs, bodies := r.seenCopy()
	if len(bodies) != 3 || !strings.Contains(bodies[2], "SELECT 3") {
		t.Fatalf("upstream saw %q", bodies)
	}

	for _, h := range hdrs { // each one with the writer key, as a single write-scope request gets
		if h.Get("Authorization") != "Bearer "+datakey.Derive("instance-key", datakey.Writer) {
			t.Fatalf("authorization %q", h.Get("Authorization"))
		}
	}
}

func TestABatchStopsAtTheFirstFailureUnlessAskedNotTo(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.reply = func(body string) (int, string) {
		if strings.Contains(body, "BAD") {
			return 400, `syntax error`
		}

		return 200, `{"rows":[]}`
	}

	code, a, raw := r.batch(r.tok(gen.DbRead), `{"queries":["SELECT 1","BAD","SELECT 3"]}`)
	if code != 200 || a.Completed != 1 || len(a.Results) != 2 || a.Stopped != "error" || a.Results[1].Status != 400 {
		t.Fatalf("%d %s", code, raw)
	}

	if string(a.Results[1].Body) != `"syntax error"` { // text is kept as a string
		t.Fatalf("body %s", a.Results[1].Body)
	}

	if _, bodies := r.seenCopy(); len(bodies) != 2 {
		t.Fatalf("a statement after the failure ran: %q", bodies)
	}

	code, a, raw = r.batch(r.tok(gen.DbRead), `{"queries":["SELECT 1","BAD","SELECT 3"],"continue_on_error":true}`)
	if code != 200 || a.Completed != 2 || len(a.Results) != 3 || a.Stopped != "" {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestABatchIsCheckedBeforeAnythingRuns(t *testing.T) {
	r := newRig(t, "active", "running", "running")

	for _, body := range []string{`{}`, `{"queries":[]}`, `{"queries":[""]}`, `{"queries":["a"],"extra":1}`, `not json`,
		`{"queries":["` + strings.Repeat(`a","`, 60) + `a"]}`} {
		if code, _, raw := r.batch(r.tok(gen.DbRead), body); code != 400 {
			t.Fatalf("%.40q: %d %s", body, code, raw)
		}
	}

	if _, bodies := r.seenCopy(); len(bodies) != 0 {
		t.Fatalf("something ran: %q", bodies)
	}
	// Without the scope, nothing reaches the database either.
	if code, _, _ := r.batch(r.tok(gen.DbWrite), `{"queries":["SELECT 1"]}`); code != 403 {
		t.Fatalf("no read scope: %d", code)
	}
}

// Every statement of a batch is a query for the allowance: a batch is no way round it.
func TestEachStatementOfABatchCountsAsAQuery(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock()
	r.gw.Now = clk.Now

	ten, none := int64(10), 0
	if err := r.st.SetOrgLimits(ctx, r.org, planOverride(&ten, &none)); err != nil {
		t.Fatal(err)
	}

	if err := r.st.AddUsage(ctx, []store.UsageRow{{OrgID: r.org, DatabaseID: r.db.ID, Day: "2026-01-01", Queries: 7}}); err != nil {
		t.Fatal(err)
	}

	code, a, raw := r.batch(r.tok(gen.DbRead), `{"queries":["1","2","3","4","5"]}`) // 3 fit
	if code != 200 || a.Completed != 3 || a.Stopped != "quota" {
		t.Fatalf("%d %s", code, raw)
	}

	if err := r.gw.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	if n, _ := r.st.CountQueries(ctx, r.org, "2026-01-01", "2026-01-31"); n != 10 {
		t.Fatalf("january = %d, want 10", n)
	}
}

func TestABatchThatMeetsADownDatabaseIsABadGateway(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.reply = func(string) (int, string) { return 503, "down" }

	if code, _, raw := r.batch(r.tok(gen.DbRead), `{"queries":["SELECT 1"]}`); code != 502 || !strings.Contains(raw, "upstream-unavailable") {
		t.Fatalf("%d %s", code, raw)
	}
}
