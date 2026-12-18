package handler_test

import (
	"context"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// served gives d an instance an agent holds, as a database that has started has.
func served(t *testing.T, e *env, d store.Database) {
	t.Helper()
	ctx := context.Background()
	now := e.now()

	if err := e.store.PutInstance(ctx, store.Instance{DatabaseID: d.ID, OrgID: d.OrgID, MqdbVersion: d.MqdbVersion, Generation: 1, DataKey: "k", Run: store.RunRunning, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	if err := e.store.ClaimInstance(ctx, d.ID, "a1"); err != nil {
		t.Fatal(err)
	}
}

func TestCompactADatabase(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	d := activeDB(t, e, u.OrgID, "docs")
	hdr := func() []string { return []string{"Idempotency-Key", key()} }

	// Nothing has started it yet, so there is nothing to compact.
	problem(t, e.do("POST", "/databases/"+string(d.ID)+"/compact", u.Token, nil, hdr()...), 409, "conflict")
	served(t, e, d)

	r := e.do("POST", "/databases/"+string(d.ID)+"/compact", u.Token, nil, hdr()...)
	if r.Status != 202 {
		t.Fatalf("compact: %d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)

	if op.Type != gen.CompactDatabase || op.Target != "databases/"+string(d.ID) {
		t.Fatalf("operation = %+v", op)
	}

	// The backup it will take is already there, pending, and shown as a backup of the database.
	var backups gen.BackupList
	e.do("GET", "/databases/"+string(d.ID)+"/backups", u.Token, nil).decode(t, &backups)

	if len(backups.Items) != 1 || backups.Items[0].Kind != "compact" || backups.Items[0].State != "pending" {
		t.Fatalf("backups = %+v", backups.Items)
	}

	// It stops the database for a while, so a token that may only write is refused.
	var w gen.TokenCreated
	e.do("POST", "/tokens", u.Token, map[string]any{"name": "w", "scopes": []string{"db:read", "db:write"}}).decode(t, &w)
	problem(t, e.do("POST", "/databases/"+string(d.ID)+"/compact", w.Secret, nil, hdr()...), 403, "forbidden")
	// A database that is moving or held is refused.
	if err := e.store.HoldInstance(ctx, d.ID, "compact", time.Now()); err != nil {
		t.Fatal(err)
	}
	problem(t, e.do("POST", "/databases/"+string(d.ID)+"/compact", u.Token, nil, hdr()...), 409, "conflict")
	problem(t, e.do("POST", "/databases/"+ids.New()+"/compact", u.Token, nil, hdr()...), 404, "not-found")
}

func TestCompactNeedsRoomForTheNewBackup(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.verifiedUser("a@example.com")
	d := activeDB(t, e, u.OrgID, "docs")
	served(t, e, d)

	for i := 0; i < 5; i++ { // free allows five backups of a database
		if err := e.store.CreateBackup(ctx, store.Backup{ID: ids.New(), OrgID: u.OrgID, DatabaseID: d.ID, Kind: store.BackupManual, State: store.BackupAvailable, CreatedAt: e.now()}); err != nil {
			t.Fatal(err)
		}
	}
	problem(t, e.do("POST", "/databases/"+string(d.ID)+"/compact", u.Token, nil, "Idempotency-Key", key()), 403, "quota-exceeded")
}

func TestWakingAHeldDatabaseIsRefused(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	d := activeDB(t, e, u.OrgID, "docs")
	served(t, e, d)

	if err := e.store.HoldInstance(context.Background(), d.ID, "compact", time.Now()); err != nil {
		t.Fatal(err)
	}
	problem(t, e.do("POST", "/databases/"+string(d.ID)+"/wake", u.Token, nil), 409, "conflict")
}

func TestTheMaintenanceWindowSaysWhetherDatabasesMayBeCompacted(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	path := "/orgs/" + string(u.OrgID) + "/maintenance-window"

	var w gen.MaintenanceWindow
	if r := e.do("PUT", path, u.Token, map[string]any{"days": []string{"sun"}, "start": "03:00", "duration_minutes": 60}); r.Status != 200 {
		t.Fatalf("put: %d %s", r.Status, r.Body)
	} else {
		r.decode(t, &w)
	}

	if w.AutoCompact == nil || *w.AutoCompact {
		t.Fatalf("on by default: %+v", w)
	}

	e.do("PUT", path, u.Token, map[string]any{"days": []string{"sun"}, "start": "03:00", "duration_minutes": 60, "auto_compact": true}).decode(t, &w)
	got, _ := e.store.GetMaintenanceWindow(context.Background(), u.OrgID)

	if w.AutoCompact == nil || !*w.AutoCompact || !got.AutoCompact {
		t.Fatalf("not turned on: %+v, stored %+v", w, got)
	}
}
