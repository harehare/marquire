package gateway_test

import (
	"context"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/datakey"
)

func (r *rig) protect(on bool) {
	r.t.Helper()
	ctx := context.Background()

	d, err := r.st.GetDatabase(ctx, r.org, r.db.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	d.Config.Protected = &on
	d.Version++

	if err := r.st.UpdateDatabase(ctx, d); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) lastKey() string {
	r.t.Helper()
	seen, _ := r.seenCopy()

	if len(seen) == 0 {
		return ""
	}

	return seen[len(seen)-1].Get("Authorization")
}

func TestAProtectedDatabaseRefusesAnImportBeforeAnythingIsSent(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.protect(true)

	archive := zipOf(t, file{name: "a.md", body: "# A"})
	code, _, body := r.importArchive(archive, "", r.tok(gen.DbWrite))

	if code != 403 || problemCode(t, body) != "database-protected" {
		t.Fatalf("import: %d %s", code, body)
	}

	if seen, _ := r.seenCopy(); len(seen) != 0 {
		t.Fatalf("%d requests reached the instance", len(seen))
	}

	r.protect(false)

	if code, a, body := r.importArchive(archive, "", r.tok(gen.DbWrite)); code != 200 || a.Imported != 1 {
		t.Fatalf("import after protection was turned off: %d %s", code, body)
	}
}

func TestAProtectedDatabaseRunsABatchWithTheReadersKey(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.protect(true)

	for _, scopes := range [][]gen.Scope{{gen.DbRead, gen.DbWrite}, {gen.DbRead, gen.DbWrite, gen.DbAdmin}} {
		if code, _, raw := r.batch(r.tok(scopes...), `{"queries":["SELECT 1","SELECT 2"]}`); code != 200 {
			t.Fatalf("batch %q: %d %s", scopes, code, raw)
		}

		if got := r.lastKey(); got != "Bearer "+datakey.Derive("instance-key", datakey.Reader) {
			t.Fatalf("batch %q went with %q", scopes, got)
		}
	}

	r.protect(false)

	if code, _, _ := r.batch(r.tok(gen.DbRead, gen.DbWrite), `{"queries":["SELECT 1"]}`); code != 200 || r.lastKey() != "Bearer "+datakey.Derive("instance-key", datakey.Writer) {
		t.Fatalf("after protection was turned off the writer's key is used again: %q", r.lastKey())
	}
}

func TestAProtectedDatabaseStillNeedsTheReadScopeToQuery(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	r.protect(true)

	if code, _, _ := r.post(r.path("sql"), r.tok(gen.DbWrite), `{"query":"select 1"}`); code != 403 {
		t.Fatalf("a write-only token: %d", code)
	}

	if code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead), `{"query":"select 1"}`); code != 200 {
		t.Fatalf("a reader: %d", code)
	}
}

func TestOnlyTheOneProtectedDatabaseIsProtected(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	body := `{"path":"a.md","content":"# A"}`

	if code, _, _ := r.do("PUT", r.path("documents"), r.tok(gen.DbWrite), body); code != 200 {
		t.Fatalf("put to a database that is not protected: %d", code)
	}
	r.protect(false) // explicitly off is the same as never set

	if code, _, _ := r.do("PUT", r.path("documents"), r.tok(gen.DbWrite), body); code != 200 {
		t.Fatalf("put with protection explicitly off: %d", code)
	}
}

// Protection is remembered with the database: while the store is down a protected database does
// not take a write that its remembered copy would have refused.
func TestProtectionHoldsWhileTheStoreIsDown(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	clk := newClock()
	r.gw.Now = clk.Now
	r.protect(true)

	if code, _, _ := r.do("PUT", r.path("documents"), r.tok(gen.DbWrite), `{"path":"a.md","content":"x"}`); code != 403 {
		t.Fatalf("warm-up: %d", code)
	}

	if code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead, gen.DbWrite), `{"query":"select 1"}`); code != 200 {
		t.Fatalf("warm-up query: %d", code)
	}

	warm, _ := r.seenCopy()

	authDown.Store(true)
	defer authDown.Store(false)

	if err := r.st.Close(); err != nil {
		t.Fatal(err)
	}

	code, resp, _ := r.do("PUT", r.path("documents"), r.tok(gen.DbWrite), `{"path":"a.md","content":"x"}`)
	if code != 403 || !strings.Contains(resp, "protected") {
		t.Fatalf("put while the store is down: %d %s", code, resp)
	}

	if seen, _ := r.seenCopy(); len(seen) != len(warm) {
		t.Fatalf("%d requests reached the instance", len(seen)-len(warm))
	}

	if code, _, _ := r.post(r.path("sql"), r.tok(gen.DbRead, gen.DbWrite), `{"query":"select 1"}`); code != 200 || r.lastKey() != "Bearer "+datakey.Derive("instance-key", datakey.Reader) {
		t.Fatalf("a query while the store is down: %d with %q", code, r.lastKey())
	}
}
