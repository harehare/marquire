package handler_test

import (
	"context"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func TestRotateDatabaseKey(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	now := e.now()
	mk := func(state string, withInstance bool) string {
		d := store.Database{ID: ids.NewDatabaseID(), OrgID: u.OrgID, Name: "d" + ids.Random(6), MqdbVersion: "0.4.2", State: store.DatabaseState(state), Version: 1, Generation: 1, CreatedAt: now, UpdatedAt: now}
		if err := e.store.CreateDatabase(ctx, d); err != nil {
			t.Fatal(err)
		}

		if withInstance {
			in := store.Instance{DatabaseID: d.ID, OrgID: u.OrgID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "sealed", Run: "running", CreatedAt: now, UpdatedAt: now}
			if err := e.store.PutInstance(ctx, in); err != nil {
				t.Fatal(err)
			}
		}

		return string(d.ID)
	}
	id := mk("active", true)

	var out gen.KeyRotation

	r := e.do("POST", "/databases/"+id+"/rotate-key", u.Token, map[string]any{"revoke_previous": true})
	if r.Status != 202 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	r.decode(t, &out)

	if out.State != gen.Rotating || !out.RevokePrevious {
		t.Fatalf("%+v", out)
	}

	in, _ := e.store.GetInstance(ctx, ids.DatabaseID(id))
	if in.NextDataKey == "" || in.NextDataKey == in.DataKey || !in.RevokeOld || in.KeyEpoch != 1 {
		t.Fatalf("staged: %+v", in)
	}

	problem(t, e.do("POST", "/databases/"+id+"/rotate-key", u.Token, nil), 409, "conflict") // one at a time
	problem(t, e.do("POST", "/databases/"+mk("creating", true)+"/rotate-key", u.Token, nil), 409, "conflict")
	problem(t, e.do("POST", "/databases/"+mk("active", false)+"/rotate-key", u.Token, nil), 409, "conflict")
	problem(t, e.do("POST", "/databases/"+ids.New()+"/rotate-key", u.Token, nil), 404, "not-found")

	// Needs db:admin, and another organization's database is not found.
	var rw gen.TokenCreated
	e.do("POST", "/tokens", u.Token, map[string]any{"name": "rw", "scopes": []string{"db:read", "db:write"}}).decode(t, &rw)
	problem(t, e.do("POST", "/databases/"+mk("active", true)+"/rotate-key", rw.Secret, nil), 403, "forbidden")
	other := e.verifiedUser("b@example.com")
	problem(t, e.do("POST", "/databases/"+id+"/rotate-key", other.Token, nil), 404, "not-found")

	if !strings.Contains(e.auditActions(), "database.rotate_key") {
		t.Fatalf("not audited: %s", e.auditActions())
	}
	// A rotation without a body keeps the previous key.
	id2 := mk("active", true)
	if r := e.do("POST", "/databases/"+id2+"/rotate-key", u.Token, nil); r.Status != 202 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	if in, _ := e.store.GetInstance(ctx, ids.DatabaseID(id2)); in.RevokeOld {
		t.Fatal("revoke_previous must default to false")
	}
}
