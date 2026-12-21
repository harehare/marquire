package handler_test

import (
	"context"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func protectedDB(t *testing.T, e *env, org ids.OrgID, name string) store.Database {
	t.Helper()
	d := activeDB(t, e, org, name)
	on := true
	d.Config.Protected = &on
	d.Version++

	if err := e.store.UpdateDatabase(context.Background(), d); err != nil {
		t.Fatal(err)
	}

	return d
}

func (e *env) tokenWith(u user, scopes ...string) string {
	e.t.Helper()
	r := e.do("POST", "/tokens", u.Token, map[string]any{"name": "t-" + strings.Join(scopes, "-"), "scopes": scopes})

	var tok struct {
		Secret string `json:"secret"`
	}
	r.decode(e.t, &tok)

	if tok.Secret == "" {
		e.t.Fatalf("no token: %d %s", r.Status, r.Body)
	}

	return tok.Secret
}

func TestADatabaseCanBeCreatedProtected(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")

	r := e.do("POST", "/databases", u.Token, map[string]any{"name": "prod", "config": map[string]any{"protected": true}}, "Idempotency-Key", key())
	if r.Status != 202 {
		t.Fatalf("create: %d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)

	d, _ := e.getDB(u.Token, strings.TrimPrefix(*op.Resource, "databases/"))
	if d.Config.Protected == nil || !*d.Config.Protected {
		t.Fatalf("config: %+v", d.Config)
	}

	// Without it, the field is left out rather than false.
	id, _ := e.createDB(u.Token, "open")
	if d, _ := e.getDB(u.Token, id); d.Config.Protected != nil {
		t.Fatalf("config of an ordinary database: %+v", d.Config)
	}
}

func TestOnlyAnAdministratorChangesProtection(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	writer := e.tokenWith(u, "db:read", "db:write")
	src := activeDB(t, e, u.OrgID, "docs")
	patch := func(tok string, body map[string]any) resp {
		_, etag := e.getDB(u.Token, string(src.ID))

		return e.do("PATCH", "/databases/"+string(src.ID), tok, body, "If-Match", etag, "Idempotency-Key", key())
	}
	finish := func() { // the update is out of the way: the next one may start
		t.Helper()
		ctx := context.Background()
		ops, _, _ := e.store.ListOperations(ctx, u.OrgID, src.ID.Resource(), store.Page{Size: 50})

		for _, op := range ops {
			if op.State == store.OperationPending {
				if _, err := e.store.CancelOperation(ctx, u.OrgID, op.ID, e.now()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	// A writer can neither turn it on nor off.
	problem(t, patch(writer, map[string]any{"config": map[string]any{"protected": true}}), 403, "forbidden")

	if r := patch(u.Token, map[string]any{"config": map[string]any{"protected": true}}); r.Status != 202 {
		t.Fatalf("protect: %d %s", r.Status, r.Body)
	}
	finish()
	problem(t, patch(writer, map[string]any{"config": map[string]any{"protected": false}}), 403, "forbidden")

	// Saying what it already is changes nothing, and a writer's other changes are theirs to make.
	if r := patch(writer, map[string]any{"config": map[string]any{"protected": true}}); r.Status != 202 {
		t.Fatalf("a writer repeating the setting: %d %s", r.Status, r.Body)
	}
	finish()

	if r := patch(writer, map[string]any{"name": "renamed"}); r.Status != 202 {
		t.Fatalf("a writer renaming a protected database: %d %s", r.Status, r.Body)
	}
	finish()

	if d, _ := e.getDB(u.Token, string(src.ID)); d.Name != "renamed" || d.Config.Protected == nil || !*d.Config.Protected {
		t.Fatalf("after: %+v", d)
	}

	if r := patch(u.Token, map[string]any{"config": map[string]any{"protected": false}}); r.Status != 202 {
		t.Fatalf("unprotect: %d %s", r.Status, r.Body)
	}
	finish()

	if d, _ := e.getDB(u.Token, string(src.ID)); d.Config.Protected == nil || *d.Config.Protected {
		t.Fatalf("still protected: %+v", d.Config)
	}

	if !strings.Contains(e.auditActions(), "database.update") {
		t.Fatalf("not audited: %s", e.auditActions())
	}
}

func TestAProtectedDatabaseIsNotDeleted(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src := protectedDB(t, e, u.OrgID, "prod")

	_, etag := e.getDB(u.Token, string(src.ID))
	r := e.do("DELETE", "/databases/"+string(src.ID), u.Token, nil, "If-Match", etag, "Idempotency-Key", key())
	problem(t, r, 409, "conflict")

	if !strings.Contains(string(r.Body), "protected") {
		t.Fatalf("the reason is not given: %s", r.Body)
	}

	if d, _ := e.getDB(u.Token, string(src.ID)); d.State != "active" {
		t.Fatalf("state: %s", d.State)
	}

	// An ordinary one is deleted as before.
	open := activeDB(t, e, u.OrgID, "scratch")
	_, etag = e.getDB(u.Token, string(open.ID))

	if r := e.do("DELETE", "/databases/"+string(open.ID), u.Token, nil, "If-Match", etag, "Idempotency-Key", key()); r.Status != 202 {
		t.Fatalf("delete: %d %s", r.Status, r.Body)
	}
}

func TestABranchOrARestoreOfAProtectedDatabaseIsNotProtected(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src := protectedDB(t, e, u.OrgID, "prod")

	r := e.do("POST", "/databases/"+string(src.ID)+"/branches", u.Token, map[string]any{"name": "pr-1"}, "Idempotency-Key", key())
	if r.Status != 202 {
		t.Fatalf("branch: %d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)

	if d, _ := e.getDB(u.Token, strings.TrimPrefix(*op.Resource, "databases/")); d.Config.Protected != nil && *d.Config.Protected {
		t.Fatalf("the branch is protected: %+v", d.Config)
	}

	bk := e.readyBackup(u, src.ID, "available")
	r = e.do("POST", "/databases/"+string(src.ID)+"/restore", u.Token, map[string]any{"backup_id": bk, "name": "prod-restored"}, "Idempotency-Key", key())
	if r.Status != 202 {
		t.Fatalf("restore: %d %s", r.Status, r.Body)
	}
	r.decode(t, &op)

	if d, _ := e.getDB(u.Token, strings.TrimPrefix(*op.Resource, "databases/")); d.Config.Protected != nil && *d.Config.Protected {
		t.Fatalf("the restored database is protected: %+v", d.Config)
	}

	if d, _ := e.getDB(u.Token, string(src.ID)); d.Config.Protected == nil || !*d.Config.Protected {
		t.Fatalf("the source lost its protection: %+v", d.Config)
	}
}

// What merges into a protected database is what makes it worth protecting: nothing here may stop it.
func TestAProtectedDatabaseTakesAMerge(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src, br := cowPair(t, e, u)
	on := true
	d, _ := e.store.GetDatabase(context.Background(), u.OrgID, src.ID)
	d.Config.Protected = &on
	d.Version++

	if err := e.store.UpdateDatabase(context.Background(), d); err != nil {
		t.Fatal(err)
	}

	if r := e.do("POST", "/databases/"+string(br.ID)+"/merge", u.Token, nil, "Idempotency-Key", key()); r.Status != 202 {
		t.Fatalf("merge into a protected database: %d %s", r.Status, r.Body)
	}
}
