package handler_test

import (
	"context"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func activeDB(t *testing.T, e *env, org ids.OrgID, name string) store.Database {
	t.Helper()
	now := e.now()
	d := store.Database{ID: ids.NewDatabaseID(), OrgID: org, Name: name, MqdbVersion: "0.4.2", State: "active", Version: 1, Generation: 1, CreatedAt: now, UpdatedAt: now}

	if err := e.store.CreateDatabase(context.Background(), d); err != nil {
		t.Fatal(err)
	}

	return d
}

func TestBranchADatabase(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src := activeDB(t, e, u.OrgID, "docs")
	hdr := func() []string { return []string{"Idempotency-Key", key()} }

	r := e.do("POST", "/databases/"+string(src.ID)+"/branches", u.Token, map[string]any{"name": "preview"}, hdr()...)
	if r.Status != 202 {
		t.Fatalf("branch: %d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)

	if op.Type != gen.BranchDatabase {
		t.Fatalf("operation = %+v", op)
	}
	id := (*op.Resource)[len("databases/"):]

	d, _ := e.getDB(u.Token, id)
	if d.Branch == nil || d.Branch.DatabaseId != string(src.ID) || d.State != "creating" || d.RestoredFrom != nil {
		t.Fatalf("branch = %+v", d)
	}

	if want := e.now().Add(7 * 24 * time.Hour); d.Branch.ExpireTime.Sub(want).Abs() > time.Minute {
		t.Fatalf("expires %v, want about %v", d.Branch.ExpireTime, want)
	}

	// No backup of the source is taken.
	var backups gen.BackupList
	e.do("GET", "/databases/"+string(src.ID)+"/backups", u.Token, nil).decode(t, &backups)

	if len(backups.Items) != 0 {
		t.Fatalf("backups = %+v", backups.Items)
	}

	// A name that is taken, a time that is too short, and a database that is not there.
	problem(t, e.do("POST", "/databases/"+string(src.ID)+"/branches", u.Token, map[string]any{"name": "preview"}, hdr()...), 409, "conflict")
	problem(t, e.do("POST", "/databases/"+string(src.ID)+"/branches", u.Token, map[string]any{"name": "short", "ttl_seconds": 10}, hdr()...), 400, "bad-request")
	problem(t, e.do("POST", "/databases/"+ids.New()+"/branches", u.Token, map[string]any{"name": "x"}, hdr()...), 404, "not-found")

	// A branch does not count as a database: the source and these two are the free plan's three.
	for _, n := range []string{"b", "c"} {
		if r := e.do("POST", "/databases", u.Token, map[string]any{"name": n}, hdr()...); r.Status != 202 {
			t.Fatalf("database %s: %d %s", n, r.Status, r.Body)
		}
	}
}

func TestBranchesAreLimitedByThePlan(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src := activeDB(t, e, u.OrgID, "docs")
	hdr := func() []string { return []string{"Idempotency-Key", key()} }

	for _, n := range []string{"one", "two"} { // free allows two
		if r := e.do("POST", "/databases/"+string(src.ID)+"/branches", u.Token, map[string]any{"name": n}, hdr()...); r.Status != 202 {
			t.Fatalf("%s: %d %s", n, r.Status, r.Body)
		}
	}
	problem(t, e.do("POST", "/databases/"+string(src.ID)+"/branches", u.Token, map[string]any{"name": "three"}, hdr()...), 403, "quota-exceeded")
}

func TestATokenLimitedToADatabaseCannotBranchOutOfIt(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src := activeDB(t, e, u.OrgID, "docs")

	var lim gen.TokenCreated
	e.do("POST", "/tokens", u.Token, map[string]any{"name": "lim", "scopes": []string{"db:read", "db:write"}, "database_ids": []string{string(src.ID)}}).decode(t, &lim)
	problem(t, e.do("POST", "/databases/"+string(src.ID)+"/branches", lim.Secret, map[string]any{"name": "x"}, "Idempotency-Key", key()), 403, "forbidden")
}

// A branch takes no snapshot of its source, which then cannot be compacted, deleted or (the branch) backed up.
func TestACopyOnWriteBranchTakesNoSnapshotAndProtectsItsSource(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	hdr := func() []string { return []string{"Idempotency-Key", key()} }

	sized := func(name string, replicated bool) store.Database {
		d := activeDB(t, e, u.OrgID, name)
		d.Config.Replicated = &replicated
		d.Version++

		if err := e.store.UpdateDatabase(ctx, d); err != nil {
			t.Fatal(err)
		}
		now := e.now()
		in := store.Instance{DatabaseID: d.ID, OrgID: u.OrgID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "k", Run: store.RunStopped, CreatedAt: now, UpdatedAt: now}

		if err := e.store.PutInstance(ctx, in); err != nil {
			t.Fatal(err)
		}

		if err := e.store.ClaimInstance(ctx, d.ID, "a1"); err != nil {
			t.Fatal(err)
		}

		return d
	}
	src := sized("docs", false)

	var op gen.Operation
	e.do("POST", "/databases/"+string(src.ID)+"/branches", u.Token, map[string]any{"name": "pr-1"}, hdr()...).decode(t, &op)
	id := (*op.Resource)[len("databases/"):]

	got, err := e.store.GetDatabaseAny(ctx, ids.DatabaseID(id))
	if err != nil || got.RestoredFromBackup != "" || got.BranchedFrom != src.ID {
		t.Fatalf("branch: %+v %v", got, err)
	}

	if bs, _, _ := e.store.ListBackups(ctx, u.OrgID, src.ID, store.Page{Size: 10}); len(bs) != 0 {
		t.Fatalf("a snapshot was taken: %+v", bs)
	}

	// The job marks the instance; do it as it does, then try what must be refused.
	now := e.now()
	if err := e.store.PutInstance(ctx, store.Instance{DatabaseID: ids.DatabaseID(id), OrgID: u.OrgID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "k", Run: store.RunStopped, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	if err := e.store.SetInstanceCow(ctx, ids.DatabaseID(id), src.ID); err != nil {
		t.Fatal(err)
	}

	problem(t, e.do("POST", "/databases/"+string(src.ID)+"/compact", u.Token, nil, hdr()...), 409, "conflict")
	problem(t, e.do("POST", "/databases/"+id+"/backups", u.Token, nil, hdr()...), 409, "conflict")

	r := e.do("GET", "/databases/"+string(src.ID), u.Token, nil)
	etag := r.Header.Get("ETag")
	problem(t, e.do("DELETE", "/databases/"+string(src.ID), u.Token, nil, append(hdr(), "If-Match", etag)...), 409, "conflict")

	// A replicated source shares its pages too.
	rep := sized("replicated", true)
	if r := e.do("POST", "/databases/"+string(rep.ID)+"/branches", u.Token, map[string]any{"name": "pr-2"}, hdr()...); r.Status != 202 {
		t.Fatalf("branch of a replicated database: %d %s", r.Status, r.Body)
	}

	// A branch cannot be branched.
	problem(t, e.do("POST", "/databases/"+id+"/branches", u.Token, map[string]any{"name": "again"}, hdr()...), 409, "conflict")

}

func TestDetachABranchThatSharesPages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	hdr := func() []string { return []string{"Idempotency-Key", key()} }
	now := e.now()

	mk := func(name string, branchOf ids.DatabaseID) store.Database {
		var d store.Database
		if branchOf == "" {
			d = activeDB(t, e, u.OrgID, name)
		} else {
			exp := now.Add(time.Hour)
			d = store.Database{ID: ids.NewDatabaseID(), OrgID: u.OrgID, Name: name, MqdbVersion: "0.4.2", State: "active", Version: 1, Generation: 1, BranchedFrom: branchOf, ExpiresAt: &exp, CreatedAt: now, UpdatedAt: now}
			if err := e.store.CreateDatabase(ctx, d); err != nil {
				t.Fatal(err)
			}
		}

		if err := e.store.PutInstance(ctx, store.Instance{DatabaseID: d.ID, OrgID: u.OrgID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "k", Run: store.RunStopped, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}

		if err := e.store.ClaimInstance(ctx, d.ID, "a1"); err != nil {
			t.Fatal(err)
		}

		return d
	}
	src := mk("docs", "")
	br := mk("pr-1", src.ID)

	// Not a branch that shares pages: nothing to detach.
	problem(t, e.do("POST", "/databases/"+string(br.ID)+"/detach", u.Token, nil, hdr()...), 409, "conflict")
	problem(t, e.do("POST", "/databases/"+string(src.ID)+"/detach", u.Token, nil, hdr()...), 409, "conflict")

	if err := e.store.SetInstanceCow(ctx, br.ID, src.ID); err != nil {
		t.Fatal(err)
	}

	// The list says it shares pages.
	var l gen.DatabaseList
	e.do("GET", "/databases", u.Token, nil).decode(t, &l)

	for _, d := range l.Items {
		if d.Id == string(br.ID) && (d.Branch == nil || d.Branch.SharesPages == nil || !*d.Branch.SharesPages) {
			t.Fatalf("the list does not say it shares pages: %+v", d.Branch)
		}
	}

	r := e.do("POST", "/databases/"+string(br.ID)+"/detach", u.Token, nil, hdr()...)
	if r.Status != 202 {
		t.Fatalf("detach: %d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)

	if op.Type != gen.DetachDatabase {
		t.Fatalf("operation: %+v", op)
	}

	bs, _, _ := e.store.ListBackups(ctx, u.OrgID, br.ID, store.Page{Size: 10})
	if len(bs) != 1 || bs[0].Kind != store.BackupCompact || bs[0].State != store.BackupPending {
		t.Fatalf("backup: %+v", bs)
	}
	// Busy now: not twice.
	problem(t, e.do("POST", "/databases/"+string(br.ID)+"/detach", u.Token, nil, hdr()...), 409, "conflict")
}

// From the moment a branch is asked for, before the job has made it, its source is protected: what
// would rewrite or remove the pages it is about to share is refused.
func TestASourceIsProtectedWhileItsBranchIsBeingMade(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	hdr := func() []string { return []string{"Idempotency-Key", key()} }
	src := activeDB(t, e, u.OrgID, "docs")
	now := e.now()

	if err := e.store.PutInstance(ctx, store.Instance{DatabaseID: src.ID, OrgID: u.OrgID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "k", Run: store.RunStopped, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	if err := e.store.ClaimInstance(ctx, src.ID, "a1"); err != nil {
		t.Fatal(err)
	}

	if r := e.do("POST", "/databases/"+string(src.ID)+"/branches", u.Token, map[string]any{"name": "pr-1"}, hdr()...); r.Status != 202 {
		t.Fatalf("branch: %d %s", r.Status, r.Body)
	}

	if n, err := e.store.CountCowBranches(ctx, src.ID); err != nil || n != 1 {
		t.Fatalf("a branch being made is not counted: %d %v", n, err)
	}

	problem(t, e.do("POST", "/databases/"+string(src.ID)+"/compact", u.Token, nil, hdr()...), 409, "conflict")

	etag := e.do("GET", "/databases/"+string(src.ID), u.Token, nil).Header.Get("ETag")
	problem(t, e.do("DELETE", "/databases/"+string(src.ID), u.Token, nil, append(hdr(), "If-Match", etag)...), 409, "conflict")
}
