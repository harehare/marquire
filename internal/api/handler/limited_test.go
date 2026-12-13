package handler_test

import (
	"context"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// A token limited to some databases sees and uses only those, and cannot reach the organization.
func TestATokenLimitedToDatabases(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	now := e.now()
	mk := func(name string) string {
		d := store.Database{ID: ids.NewDatabaseID(), OrgID: u.OrgID, Name: name, MqdbVersion: "0.4.2", State: "active", Version: 1, Generation: 1, CreatedAt: now, UpdatedAt: now}
		if err := e.store.CreateDatabase(ctx, d); err != nil {
			t.Fatal(err)
		}

		return string(d.ID)
	}
	mine, other := mk("mine"), mk("other")

	var lim gen.TokenCreated

	r := e.do("POST", "/tokens", u.Token, map[string]any{"name": "lim", "scopes": []string{"db:read", "db:write"}, "database_ids": []string{mine}})
	if r.Status != 201 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	r.decode(t, &lim)

	if lim.Token.DatabaseIds == nil || len(*lim.Token.DatabaseIds) != 1 || (*lim.Token.DatabaseIds)[0] != mine {
		t.Fatalf("token: %+v", lim.Token)
	}

	problem(t, e.do("POST", "/tokens", u.Token, map[string]any{"name": "dup", "scopes": []string{"db:read"}, "database_ids": []string{mine, mine}}), 400, "bad-request")

	var list gen.DatabaseList
	e.do("GET", "/databases", lim.Secret, nil).decode(t, &list)

	if len(list.Items) != 1 || list.Items[0].Id != mine {
		t.Fatalf("limited token lists %+v", list.Items)
	}

	if r := e.do("GET", "/databases/"+mine, lim.Secret, nil); r.Status != 200 {
		t.Fatalf("own database: %d", r.Status)
	}
	problem(t, e.do("GET", "/databases/"+other, lim.Secret, nil), 404, "not-found")
	problem(t, e.do("GET", "/databases/"+other+"/backups", lim.Secret, nil), 404, "not-found")
	problem(t, e.do("POST", "/databases", lim.Secret, map[string]any{"name": "new"}), 403, "forbidden")
	problem(t, e.do("GET", "/tokens", lim.Secret, nil), 403, "forbidden")
	problem(t, e.do("POST", "/tokens", lim.Secret, map[string]any{"name": "more", "scopes": []string{"db:read"}}), 403, "forbidden")
	problem(t, e.do("POST", "/databases/"+mine+"/restore", lim.Secret, map[string]any{"backup_id": ids.New(), "name": "copy"}), 403, "forbidden")

	if r := e.do("GET", "/me", lim.Secret, nil); r.Status != 200 {
		t.Fatalf("/me: %d", r.Status)
	}

	// The owner's own token is unaffected, and sees both.
	e.do("GET", "/databases", u.Token, nil).decode(t, &list)

	if len(list.Items) != 2 {
		t.Fatalf("owner lists %d", len(list.Items))
	}

	problem(t, e.do("POST", "/tokens", u.Token, map[string]any{"name": "x", "scopes": []string{"org:admin"}, "database_ids": []string{mine}}), 422, "invalid-request")
	problem(t, e.do("POST", "/tokens", u.Token, map[string]any{"name": "x", "scopes": []string{"db:read"}, "database_ids": []string{ids.New()}}), 422, "invalid-request")
	someone := e.verifiedUser("b@example.com")
	problem(t, e.do("POST", "/tokens", someone.Token, map[string]any{"name": "x", "scopes": []string{"db:read"}, "database_ids": []string{mine}}), 422, "invalid-request")
}
