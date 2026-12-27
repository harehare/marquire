package gateway_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/datakey"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// add makes another database, served by the same instance.
func (r *rig) add(name string, org ids.OrgID, run store.RunState, change func(*store.Database)) ids.DatabaseID {
	r.t.Helper()
	now := time.Now()

	d := store.Database{ID: ids.NewDatabaseID(), OrgID: org, Name: name, MqdbVersion: "0.4.2", State: store.DatabaseActive, Version: 1, Generation: 1, CreatedAt: now, UpdatedAt: now}
	if change != nil {
		change(&d)
	}

	phase := store.PhaseRunning
	if run != store.RunRunning {
		phase = store.PhaseStopped
	}

	for _, err := range []error{
		r.st.CreateDatabase(ctx, d),
		r.st.PutInstance(ctx, store.Instance{DatabaseID: d.ID, OrgID: org, MqdbVersion: "0.4.2", Generation: 1, DataKey: "sealed:" + name, Run: run, CreatedAt: now, UpdatedAt: now}),
		r.st.ClaimInstance(ctx, d.ID, "a"),
		r.st.ReportInstance(ctx, d.ID, "a", store.InstanceReport{Phase: phase, Addr: r.up.Listener.Addr().String(), ObservedGeneration: 1}, now),
	} {
		if err != nil {
			r.t.Fatal(err)
		}
	}

	return d.ID
}

type allFound struct {
	Databases []struct {
		Name  string
		Items []struct{ Path string }
	}
	Skipped []struct{ Name, Reason string }
	Failed  []struct {
		Name, Detail string
		Status       int
	}
}

func (f allFound) String() string {
	var b strings.Builder
	for _, d := range f.Databases {
		fmt.Fprintf(&b, "%s:%d ", d.Name, len(d.Items))
	}

	for _, d := range f.Skipped {
		fmt.Fprintf(&b, "skipped %s(%s) ", d.Name, d.Reason)
	}

	for _, d := range f.Failed {
		fmt.Fprintf(&b, "failed %s(%d %s) ", d.Name, d.Status, d.Detail)
	}

	return strings.TrimSpace(b.String())
}

func (r *rig) searchAll(token, body string) (int, allFound, string) {
	r.t.Helper()
	code, raw, _ := r.post("/v1/search", token, body)

	var f allFound
	_ = json.Unmarshal([]byte(raw), &f)

	return code, f, raw
}

func TestSearchingEveryDatabaseIsSearchingEach(t *testing.T) {
	r := newRig(t, "active", "running", "running") // "docs"
	r.answers(200, oneHit)
	r.add("alpha", r.org, store.RunRunning, nil)
	asleep := r.add("asleep", r.org, store.RunStopped, nil)
	branch := r.add("docs-pr", r.org, store.RunRunning, func(d *store.Database) { d.BranchedFrom = r.db.ID })
	r.add("creating", r.org, store.RunRunning, func(d *store.Database) { d.State = store.DatabaseCreating })

	other := ids.NewOrgID()
	if err := r.st.CreateOrg(ctx, store.Org{ID: other, Name: "other", Plan: "free", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	theirs := r.add("theirs", other, store.RunRunning, nil)

	admin := r.tok(gen.DbRead, gen.DbWrite, gen.DbAdmin)
	code, got, raw := r.searchAll(admin, `{"query":"x"}`)

	if code != 200 || got.String() != "alpha:1 docs:1 skipped asleep(not_running)" {
		t.Fatalf("%d %s\n%s", code, got, raw)
	}

	// Whatever the token may do, each is asked with its own reader's key.
	seen, bodies := r.seenCopy()
	keys := map[string]bool{}

	for i, h := range seen {
		keys[h.Get("Authorization")] = true

		if !strings.Contains(bodies[i], "LIMIT 5") {
			t.Errorf("sent %s", bodies[i])
		}
	}

	if len(seen) != 2 || !keys["Bearer "+datakey.Derive("instance-key", datakey.Reader)] || !keys["Bearer "+datakey.Derive("alpha", datakey.Reader)] {
		t.Fatalf("%d requests with %v", len(seen), keys)
	}

	// The one asleep was left so.
	if in, err := r.st.GetInstance(ctx, asleep); err != nil || in.Run != store.RunStopped {
		t.Fatalf("%v %v", in.Run, err)
	}

	if code, got, _ := r.searchAll(admin, `{"query":"x","database_ids":["`+string(branch)+`"]}`); code != 200 || got.String() != "docs-pr:1" {
		t.Fatalf("a branch by name: %d %s", code, got)
	}

	if code, _, _ := r.searchAll(admin, `{"query":"x","database_ids":["`+string(theirs)+`"]}`); code != 404 {
		t.Fatalf("another organization's: %d", code)
	}

	// A token for one database learns of no other.
	limited := r.tok(gen.DbRead) + "@" + string(r.db.ID)
	if code, got, raw := r.searchAll(limited, `{"query":"x"}`); code != 200 || got.String() != "docs:1" {
		t.Fatalf("limited: %d %s", code, raw)
	}

	if code, _, _ := r.searchAll(limited, `{"query":"x","database_ids":["`+string(asleep)+`"]}`); code != 404 {
		t.Fatalf("limited, by name: %d", code)
	}

	for token, want := range map[string]int{r.tok(gen.DbWrite): 403, "": 401} {
		if code, _, _ := r.searchAll(token, `{"query":"x"}`); code != want {
			t.Errorf("token %q: %d, want %d", token, code, want)
		}
	}

	for _, body := range []string{``, `{}`, `{"query":" "}`, `{"query":"x","limit":0}`, `{"query":"x","limit":51}`, `{"query":"x","nope":1}`} {
		if code, _, _ := r.searchAll(admin, body); code != 400 {
			t.Errorf("%s: %d", body, code)
		}
	}
}

func TestSearchingEveryDatabaseCanStartThem(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.answers(200, oneHit)
	id := r.add("asleep", r.org, store.RunStopped, nil)

	go func() { // the agent
		for range 100 {
			if in, err := r.st.GetInstance(ctx, id); err == nil && in.Run == store.RunRunning {
				_ = r.st.ReportInstance(ctx, id, "a", store.InstanceReport{Phase: store.PhaseRunning, Addr: r.up.Listener.Addr().String(), ObservedGeneration: 1}, time.Now())
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	if code, got, raw := r.searchAll(r.tok(gen.DbRead), `{"query":"x","wake":true}`); code != 200 || got.String() != "asleep:1 docs:1" {
		t.Fatalf("%d %s", code, raw)
	}
}

func TestOneDatabaseThatFailsDoesNotFailTheSearch(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.add("alpha", r.org, store.RunRunning, nil)
	r.add("empty", r.org, store.RunRunning, nil)

	var n atomic.Int32

	r.reply = func(string) (int, string) {
		switch n.Add(1) {
		case 1:
			return 200, oneHit
		case 2:
			return 400, `{"error":"no such table: blocks"}`
		}

		return 200, `[]`
	}

	code, got, raw := r.searchAll(r.tok(gen.DbRead), `{"query":"x"}`)
	if code != 200 || len(got.Databases) != 2 || len(got.Failed) != 1 || got.Failed[0].Status != 400 || got.Failed[0].Detail != "no such table: blocks" {
		t.Fatalf("%d %s", code, raw)
	}

	if len(got.Databases[0].Items) != 1 || len(got.Databases[1].Items) != 0 {
		t.Fatalf("the one with a match does not come first: %s", got)
	}
}
