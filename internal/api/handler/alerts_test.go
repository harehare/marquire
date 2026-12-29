package handler_test

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func TestAlertsAreTheOrganizationsOwn(t *testing.T) {
	e := newEnv(t)
	owner, stranger := e.verifiedUser("owner@example.com"), e.verifiedUser("x@example.com")
	id, _ := e.createDB(owner.Token, "docs")
	other, _ := e.createDB(owner.Token, "other")

	for _, a := range []store.Alert{{Kind: store.AlertBackupFailed, DatabaseID: ids.DatabaseID(id), Detail: "It has no good backup."}, {Kind: store.AlertStorageNear}, {Kind: store.AlertStorageFull}} {
		a.OrgID, a.OpenedAt = ids.OrgID(owner.OrgID), time.Now()
		if _, err := e.store.OpenAlert(t.Context(), a); err != nil {
			t.Fatal(err)
		}
	}
	count := func(token string) int {
		t.Helper()
		var l gen.AlertList
		e.do("GET", "/alerts", token, nil).decode(t, &l)

		return len(l.Items)
	}
	limited := func(db string) string {
		t.Helper()
		var tok gen.TokenCreated
		r := e.do("POST", "/tokens", owner.Token, map[string]any{"name": "t", "scopes": []string{"db:read"}, "database_ids": []string{db}})

		if r.Status != 201 {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
		r.decode(t, &tok)

		return tok.Secret
	}

	// "Near" goes without saying once it is full.
	if n := count(owner.Token); n != 2 {
		t.Fatalf("owner sees %d", n)
	}

	if a, b, c := count(stranger.Token), count(limited(id)), count(limited(other)); a != 0 || b != 1 || c != 0 {
		t.Fatalf("stranger %d, limited to it %d, to another %d", a, b, c)
	}
}

func TestNotificationsAreChosenInASession(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	is := func(usage, backups, databases, documents bool) {
		t.Helper()
		var n gen.Notifications
		e.do("GET", "/me/notifications", u.Token, nil).decode(t, &n)

		if n.Documents == nil || n.Usage != usage || n.Backups != backups || n.Databases != databases || *n.Documents != documents {
			t.Fatalf("%+v", n)
		}
	}
	is(true, true, true, true)

	want := map[string]any{"usage": true, "backups": false, "databases": true}
	problem(t, e.do("PUT", "/me/notifications", u.Token, want), 403, "forbidden")

	// Nor a session that an API token made.
	var made gen.TokenCreated
	e.do("POST", "/tokens", u.Token, map[string]any{"name": "s", "kind": "session", "expires_in_days": 1, "scopes": []string{"db:read"}}).decode(t, &made)
	problem(t, e.do("PUT", "/me/notifications", made.Secret, want), 403, "forbidden")

	if r := e.do("PUT", "/me/notifications", e.session(u), want); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	is(true, false, true, true)

	// A client that does not know of documents leaves them as they are.
	for _, body := range []map[string]any{{"usage": true, "backups": true, "databases": true, "documents": false}, {"usage": false, "backups": true, "databases": true}} {
		if r := e.do("PUT", "/me/notifications", e.session(u), body); r.Status != 200 {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
	}
	is(false, true, true, false)
}
