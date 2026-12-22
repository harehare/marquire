package handler_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/api/handler"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/jobs"
	"github.com/harehare/marquire/internal/provision"
	"github.com/harehare/marquire/internal/store"
)

func TestDeleteKeepsUndeletesAndPurges(t *testing.T) {
	e := newEnv(t, func(c *handler.Config) { c.DeleteGrace = 7 * 24 * time.Hour })
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	worker := jobs.NewWorker(e.store, provision.NewFake(t.TempDir()), "w", log)
	sched := jobs.NewScheduler(e.store, log)
	sched.Now = e.now
	work := func() {
		t.Helper()

		for {
			busy, err := worker.RunOnce(ctx)
			if err != nil {
				t.Fatal(err)
			}

			if !busy {
				return
			}
		}
	}

	u := e.verifiedUser("a@example.com")
	d := activeDB(t, e, u.OrgID, "docs")
	served(t, e, d)

	if err := e.store.CreateBackup(ctx, store.Backup{ID: ids.New(), OrgID: u.OrgID, DatabaseID: d.ID, Kind: store.BackupManual, State: store.BackupAvailable, Bytes: 10, CreatedAt: e.now()}); err != nil {
		t.Fatal(err)
	}
	path := "/databases/" + string(d.ID)
	remove := func(query string) {
		t.Helper()

		_, etag := e.getDB(u.Token, string(d.ID))
		if r := e.do("DELETE", path+query, u.Token, nil, "If-Match", etag, "Idempotency-Key", key()); r.Status != 202 {
			t.Fatalf("delete: %d %s", r.Status, r.Body)
		}
		work()
		problem(t, e.do("GET", path, u.Token, nil), 404, "not-found")
	}
	deleted := func() []gen.Database {
		t.Helper()

		var l gen.DatabaseList
		e.do("GET", "/databases?deleted=true", u.Token, nil).decode(t, &l)

		return l.Items
	}
	backups := func() int {
		t.Helper()

		n, err := e.store.CountBackups(ctx, u.OrgID, d.ID)
		if err != nil {
			t.Fatal(err)
		}

		return n
	}

	remove("")

	if l := deleted(); len(l) != 1 || l[0].State != gen.DatabaseStateDeleted || l[0].PurgeTime == nil {
		t.Fatalf("deleted = %+v", l)
	}

	if in, err := e.store.GetInstance(ctx, d.ID); err != nil || in.Hold != "deleted" || in.Run != store.RunStopped {
		t.Fatalf("instance = %+v %v", in, err)
	}

	if backups() != 1 {
		t.Fatal("the backups of a kept database were removed")
	}

	// The name is free, so bringing the old one back needs another.
	other := activeDB(t, e, u.OrgID, "docs")
	problem(t, e.do("POST", path+"/undelete", u.Token, nil), 409, "conflict")

	if r := e.do("POST", path+"/undelete", u.Token, map[string]any{"name": "docs-again"}); r.Status != 200 {
		t.Fatalf("undelete: %d %s", r.Status, r.Body)
	}

	if got, _ := e.getDB(u.Token, string(d.ID)); got.Name != "docs-again" || got.State != gen.DatabaseStateActive {
		t.Fatalf("after undelete: %+v", got)
	}

	if in, err := e.store.GetInstance(ctx, d.ID); err != nil || in.Hold != "" {
		t.Fatalf("instance still held: %+v %v", in, err)
	}

	if len(deleted()) != 0 || other.ID == d.ID {
		t.Fatalf("deleted = %+v", deleted())
	}
	work() // the drift the delete left is applied

	// Nothing is removed before its time, and everything is after it.
	remove("")

	if n, err := sched.PurgeDeleted(ctx); err != nil || n != 0 {
		t.Fatalf("early purge: %d %v", n, err)
	}
	e.advance(8 * 24 * time.Hour)

	if n, err := sched.PurgeDeleted(ctx); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	work()

	if len(deleted()) != 0 || backups() != 0 {
		t.Fatalf("after the purge: %+v, %d backups", deleted(), backups())
	}
}
