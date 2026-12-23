package handler_test

import (
	"context"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// cowPair makes a database and a branch of it that shares its pages, both running on a host.
func cowPair(t *testing.T, e *env, u user) (src, br store.Database) {
	t.Helper()
	ctx := context.Background()
	now := e.now()

	inst := func(d store.Database) {
		if err := e.store.PutInstance(ctx, store.Instance{DatabaseID: d.ID, OrgID: u.OrgID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "k", Run: store.RunStopped, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}

		if err := e.store.ClaimInstance(ctx, d.ID, "a1"); err != nil {
			t.Fatal(err)
		}
	}
	src = activeDB(t, e, u.OrgID, "docs")
	inst(src)

	exp := now.Add(time.Hour)
	br = store.Database{ID: ids.NewDatabaseID(), OrgID: u.OrgID, Name: "pr-1", MqdbVersion: "0.4.2", State: "active", Version: 1, Generation: 1, BranchedFrom: src.ID, ExpiresAt: &exp, CreatedAt: now, UpdatedAt: now}
	if err := e.store.CreateDatabase(ctx, br); err != nil {
		t.Fatal(err)
	}
	inst(br)

	if err := e.store.SetInstanceCow(ctx, br.ID, src.ID); err != nil {
		t.Fatal(err)
	}

	return src, br
}

func TestMergeABranchOnItsSource(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src, br := cowPair(t, e, u)
	hdr := func() []string { return []string{"Idempotency-Key", key()} }
	merge := func(id ids.DatabaseID) resp {
		return e.do("POST", "/databases/"+string(id)+"/merge", u.Token, nil, hdr()...)
	}

	// The source is no branch, and nothing is there for an unknown database.
	problem(t, merge(src.ID), 409, "conflict")
	problem(t, e.do("POST", "/databases/"+ids.New()+"/merge", u.Token, nil, hdr()...), 404, "not-found")

	r := merge(br.ID)
	if r.Status != 202 {
		t.Fatalf("merge: %d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)

	if op.Type != gen.MergeBranch || op.Target != br.ID.Resource() {
		t.Fatalf("operation: %+v", op)
	}
	// Busy now: not twice. And the source is being changed too, so nothing else may touch it.
	problem(t, merge(br.ID), 409, "conflict")
}

func TestAMergeNeedsTheBranchToShareItsSourcesPages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	src, br := cowPair(t, e, u)
	hdr := func() []string { return []string{"Idempotency-Key", key()} }

	// A branch made from a copy is no use to merge by.
	if err := e.store.SetInstanceCow(ctx, br.ID, ""); err != nil {
		t.Fatal(err)
	}

	problem(t, e.do("POST", "/databases/"+string(br.ID)+"/merge", u.Token, nil, hdr()...), 409, "conflict")

	// A source that is being compacted cannot take it.
	if err := e.store.SetInstanceCow(ctx, br.ID, src.ID); err != nil {
		t.Fatal(err)
	}

	if err := e.store.HoldInstance(ctx, src.ID, "compact", e.now()); err != nil {
		t.Fatal(err)
	}

	problem(t, e.do("POST", "/databases/"+string(br.ID)+"/merge", u.Token, nil, hdr()...), 409, "conflict")
}

func TestAMergeNeedsWriteOnBothDatabases(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	_, br := cowPair(t, e, u)

	// A token for the branch alone must not change the source through it.
	only := e.do("POST", "/tokens", u.Token, map[string]any{"name": "ci", "scopes": []string{"db:write"}, "database_ids": []string{string(br.ID)}})
	if only.Status != 201 && only.Status != 200 {
		t.Fatalf("cannot make a database-limited token: %d %s", only.Status, only.Body)
	}
	var tok struct {
		Secret string `json:"secret"`
	}
	only.decode(t, &tok)

	r := e.do("POST", "/databases/"+string(br.ID)+"/merge", tok.Secret, nil, "Idempotency-Key", key())
	problem(t, r, 403, "forbidden")

}

func TestResetABranch(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src, br := cowPair(t, e, u)
	hdr := func() []string { return []string{"Idempotency-Key", key()} }

	problem(t, e.do("POST", "/databases/"+string(src.ID)+"/reset", u.Token, nil, hdr()...), 409, "conflict")

	r := e.do("POST", "/databases/"+string(br.ID)+"/reset", u.Token, map[string]any{"to_fork": true}, hdr()...)
	if r.Status != 202 {
		t.Fatalf("reset: %d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)

	if op.Type != gen.ResetBranchToFork {
		t.Fatalf("operation: %+v", op)
	}
	// Busy now; and with no body it is a reset to the source as it is.
	problem(t, e.do("POST", "/databases/"+string(br.ID)+"/reset", u.Token, nil, hdr()...), 409, "conflict")
}

func TestAPlainResetIsToTheSourceAsItIs(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	_, br := cowPair(t, e, u)

	r := e.do("POST", "/databases/"+string(br.ID)+"/reset", u.Token, nil, "Idempotency-Key", key())
	if r.Status != 202 {
		t.Fatalf("reset: %d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)

	if op.Type != gen.ResetBranch {
		t.Fatalf("operation: %+v", op)
	}
}

func TestABranchWithBranchesOfItsOwnIsNotReset(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	_, br := cowPair(t, e, u)

	// Others read this branch's pages, which a reset would take from under them.
	child := activeDB(t, e, u.OrgID, "child")
	now := e.now()

	if err := e.store.PutInstance(ctx, store.Instance{DatabaseID: child.ID, OrgID: u.OrgID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "k", Run: store.RunStopped, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	if err := e.store.SetInstanceCow(ctx, child.ID, br.ID); err != nil {
		t.Fatal(err)
	}

	problem(t, e.do("POST", "/databases/"+string(br.ID)+"/reset", u.Token, nil, "Idempotency-Key", key()), 409, "conflict")

}

func TestAProtectedDatabaseIsNotDeletedOrCopiedAsProtected(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src, br := cowPair(t, e, u)
	hdr := func(etag string) []string { return []string{"If-Match", etag, "Idempotency-Key", key()} }

	// Only an administrator turns protection on, and a token that may write is not one.
	w := e.do("POST", "/tokens", u.Token, map[string]any{"name": "ci", "scopes": []string{"db:read", "db:write"}})
	var tok struct {
		Secret string `json:"secret"`
	}
	w.decode(t, &tok)

	_, etag := e.getDB(u.Token, string(src.ID))
	body := map[string]any{"config": map[string]any{"protected": true}}
	problem(t, e.do("PATCH", "/databases/"+string(src.ID), tok.Secret, body, hdr(etag)...), 403, "forbidden")

	if r := e.do("PATCH", "/databases/"+string(src.ID), u.Token, body, hdr(etag)...); r.Status != 202 {
		t.Fatalf("protect: %d %s", r.Status, r.Body)
	}

	if d, _ := e.getDB(u.Token, string(src.ID)); d.Config.Protected == nil || !*d.Config.Protected {
		t.Fatalf("not protected: %+v", d.Config)
	}

	// It cannot be deleted while it is. A branch of it is free to be written to.
	_, etag = e.getDB(u.Token, string(src.ID))
	problem(t, e.do("DELETE", "/databases/"+string(src.ID), u.Token, nil, hdr(etag)...), 409, "conflict")

	if d, _ := e.getDB(u.Token, string(br.ID)); d.Config.Protected != nil && *d.Config.Protected {
		t.Fatalf("a branch is protected: %+v", d.Config)
	}

}

// Undoing a merge writes the source as a merge does, and is accepted and refused the same way.
func TestAMergeIsUndoneUnderTheRulesOfAMerge(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src, br := cowPair(t, e, u)
	revert := func(id ids.DatabaseID, token string) resp {
		return e.do("POST", "/databases/"+string(id)+"/revert-merge", token, nil, "Idempotency-Key", key())
	}

	problem(t, revert(src.ID, u.Token), 409, "conflict")

	only := e.do("POST", "/tokens", u.Token, map[string]any{"name": "ci", "scopes": []string{"db:write"}, "database_ids": []string{string(br.ID)}})
	var made struct {
		Secret string `json:"secret"`
	}
	only.decode(t, &made)

	if r := revert(br.ID, made.Secret); r.Status != 403 {
		t.Fatalf("a token for the branch alone: %d %s", r.Status, r.Body)
	}

	r := revert(br.ID, u.Token)
	if r.Status != 202 {
		t.Fatalf("revert: %d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)

	if op.Type != gen.RevertMerge || op.Target != br.ID.Resource() {
		t.Fatalf("operation: %+v", op)
	}
	problem(t, revert(br.ID, u.Token), 409, "conflict")
}
