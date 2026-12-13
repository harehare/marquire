package handler_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// readyBackup records a backup of a database in the given state, as a finished job would.
func (e *env) readyBackup(u user, dbID ids.DatabaseID, state string) string {
	e.t.Helper()

	b := store.Backup{ID: ids.New(), OrgID: u.OrgID, DatabaseID: dbID, Kind: "manual", State: store.BackupState(state), Bytes: 10, CreatedAt: time.Now()}
	if err := e.store.CreateBackup(context.Background(), b); err != nil {
		e.t.Fatal(err)
	}

	return b.ID
}

func (e *env) auditActions() string {
	e.t.Helper()

	evs, err := e.store.ListAudit(context.Background(), 0, 1000)
	if err != nil {
		e.t.Fatal(err)
	}

	var a []string
	for _, ev := range evs {
		a = append(a, string(ev.Action))
	}

	return strings.Join(a, " ")
}

func TestBackupPolicy(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	id, _ := e.createDB(u.Token, "docs")

	// Unset: off, with the defaults it would start from.
	var bp gen.BackupPolicy
	e.do("GET", "/databases/"+id+"/backup-policy", u.Token, nil).decode(t, &bp)

	if bp.Enabled || bp.IntervalSeconds != 86400 || bp.Retain != 7 {
		t.Fatalf("%+v", bp)
	}

	r := e.do("PUT", "/databases/"+id+"/backup-policy", u.Token, map[string]any{"enabled": true, "interval_seconds": 7200, "retain": 3})
	if r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	e.do("GET", "/databases/"+id+"/backup-policy", u.Token, nil).decode(t, &bp)

	if !bp.Enabled || bp.IntervalSeconds != 7200 || bp.Retain != 3 || bp.UpdateTime == nil {
		t.Fatalf("%+v", bp)
	}

	// Bounds: the interval is checked by the schema, the retention against the plan (free: 5 backups, one kept free for manual ones).
	problem(t, e.do("PUT", "/databases/"+id+"/backup-policy", u.Token, map[string]any{"enabled": true, "interval_seconds": 60, "retain": 3}), 400, "bad-request")
	problem(t, e.do("PUT", "/databases/"+id+"/backup-policy", u.Token, map[string]any{"enabled": true, "interval_seconds": 3600, "retain": 0}), 400, "bad-request")

	p := problem(t, e.do("PUT", "/databases/"+id+"/backup-policy", u.Token, map[string]any{"enabled": true, "interval_seconds": 3600, "retain": 5}), 422, "invalid-request")
	if p.Detail == nil || !strings.Contains(*p.Detail, "at most 4") {
		t.Fatalf("detail: %v", p.Detail)
	}
	e.do("GET", "/databases/"+id+"/backup-policy", u.Token, nil).decode(t, &bp)

	if bp.Retain != 3 {
		t.Fatal("a rejected policy changed the stored one")
	}

	// Scopes and tenancy.
	var ro gen.TokenCreated
	e.do("POST", "/tokens", u.Token, map[string]any{"name": "ro", "scopes": []string{"db:read"}}).decode(t, &ro)
	problem(t, e.do("PUT", "/databases/"+id+"/backup-policy", ro.Secret, map[string]any{"enabled": false, "interval_seconds": 3600, "retain": 1}), 403, "forbidden")

	if r := e.do("GET", "/databases/"+id+"/backup-policy", ro.Secret, nil); r.Status != 200 {
		t.Fatalf("read-only token cannot read: %d", r.Status)
	}
	other := e.verifiedUser("b@example.com")
	problem(t, e.do("GET", "/databases/"+id+"/backup-policy", other.Token, nil), 404, "not-found")
	problem(t, e.do("PUT", "/databases/"+id+"/backup-policy", other.Token, map[string]any{"enabled": true, "interval_seconds": 3600, "retain": 1}), 404, "not-found")

	if !strings.Contains(e.auditActions(), "backup_policy.set") {
		t.Fatalf("not audited: %s", e.auditActions())
	}
}

func TestMaintenanceWindow(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	path := "/orgs/" + string(u.OrgID) + "/maintenance-window"

	problem(t, e.do("GET", string(path), u.Token, nil), 404, "not-found")

	body := map[string]any{"days": []string{"sat", "sun"}, "start": "02:30", "duration_minutes": 90}
	if r := e.do("PUT", string(path), u.Token, body); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	var w gen.MaintenanceWindow
	e.do("GET", string(path), u.Token, nil).decode(t, &w)

	if len(w.Days) != 2 || w.Days[0] != gen.Sun || w.Days[1] != gen.Sat || w.Start != "02:30" || w.DurationMinutes != 90 {
		t.Fatalf("%+v", w)
	}

	stored, err := e.store.GetMaintenanceWindow(context.Background(), u.OrgID)
	if err != nil || stored.Days != 1<<0|1<<6 || stored.StartMinute != 150 {
		t.Fatalf("%+v %v", stored, err)
	}

	for name, bad := range map[string]map[string]any{
		"start not a time": {"days": []string{"mon"}, "start": "25:00", "duration_minutes": 60},
		"too short":        {"days": []string{"mon"}, "start": "02:00", "duration_minutes": 5},
		"no days":          {"days": []string{}, "start": "02:00", "duration_minutes": 60},
		"unknown day":      {"days": []string{"funday"}, "start": "02:00", "duration_minutes": 60},
		"duplicate day":    {"days": []string{"mon", "mon"}, "start": "02:00", "duration_minutes": 60},
	} {
		if r := e.do("PUT", string(path), u.Token, bad); r.Status != 400 && r.Status != 422 {
			t.Errorf("%s: status %d", name, r.Status)
		}
	}

	other := e.verifiedUser("b@example.com")
	if r := e.do("GET", string(path), other.Token, nil); r.Status != 403 && r.Status != 404 {
		t.Fatalf("another organization read the window: %d", r.Status)
	}

	if r := e.do("PUT", string(path), other.Token, body); r.Status != 403 && r.Status != 404 {
		t.Fatalf("another organization set the window: %d", r.Status)
	}

	if r := e.do("DELETE", string(path), u.Token, nil); r.Status != 204 {
		t.Fatalf("%d", r.Status)
	}
	problem(t, e.do("GET", string(path), u.Token, nil), 404, "not-found")
	problem(t, e.do("DELETE", string(path), u.Token, nil), 404, "not-found")

	if a := e.auditActions(); !strings.Contains(a, "maintenance_window.set") || !strings.Contains(a, "maintenance_window.delete") {
		t.Fatalf("not audited: %s", a)
	}
}

func TestRestoreCreatesANewDatabaseFromABackup(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src, _ := e.createDB(u.Token, "docs")
	ready := e.readyBackup(u, ids.DatabaseID(src), "available")
	pending := e.readyBackup(u, ids.DatabaseID(src), "pending")
	failed := e.readyBackup(u, ids.DatabaseID(src), "failed")
	otherDB, _ := e.createDB(u.Token, "other")
	foreign := e.readyBackup(u, ids.DatabaseID(otherDB), "available")
	restore := func(backup, name string, hdr ...string) resp {
		return e.do("POST", "/databases/"+src+"/restore", u.Token, map[string]any{"backup_id": backup, "name": name}, append([]string{"Idempotency-Key", key()}, hdr...)...)
	}

	k := key()

	r := restore(ready, "docs-restored", "Idempotency-Key", k)
	if r.Status != 202 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)

	if op.Type != "restore_database" || op.State != "pending" {
		t.Fatalf("%+v", op)
	}
	newID := strings.TrimPrefix(*op.Resource, "databases/")

	d, _ := e.getDB(u.Token, newID)
	if d.Name != "docs-restored" || d.State != "creating" || d.RestoredFrom == nil || d.RestoredFrom.BackupId != ready || d.RestoredFrom.DatabaseId != src {
		t.Fatalf("%+v", d)
	}

	if srcDB, _ := e.getDB(u.Token, src); srcDB.RestoredFrom != nil || srcDB.Version != 1 {
		t.Fatalf("the source changed: %+v", srcDB)
	}

	// The same request again is the same operation.
	again := e.do("POST", "/databases/"+src+"/restore", u.Token, map[string]any{"backup_id": ready, "name": "docs-restored"}, "Idempotency-Key", k)
	var op2 gen.Operation
	again.decode(t, &op2)

	if again.Status != 202 || op2.Id != op.Id {
		t.Fatalf("replay: %d %s", again.Status, again.Body)
	}

	problem(t, restore(pending, "copy-one"), 409, "conflict")
	problem(t, restore(failed, "copy-two"), 409, "conflict")
	problem(t, restore(foreign, "copy-three"), 404, "not-found") // a backup of another database
	problem(t, restore(ids.New(), "copy-four"), 404, "not-found")

	if !strings.Contains(e.auditActions(), "database.restore") {
		t.Fatal("not audited")
	}

	// Free plan: 3 databases; docs, other and docs-restored fill it.
	problem(t, restore(ready, "one-too-many"), 403, "quota-exceeded")

	// Another organization cannot restore from, or see, this backup.
	other := e.verifiedUser("b@example.com")
	problem(t, e.do("POST", "/databases/"+src+"/restore", other.Token, map[string]any{"backup_id": ready, "name": "stolen"}, "Idempotency-Key", key()), 404, "not-found")
}

func TestDeletingABackupQueuesRemovalOfWhatItStored(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	id, _ := e.createDB(u.Token, "docs")

	b := e.readyBackup(u, ids.DatabaseID(id), "available")
	if r := e.do("DELETE", "/backups/"+b, u.Token, nil); r.Status != 204 {
		t.Fatalf("%d", r.Status)
	}

	ops, _, err := e.store.ListOperations(context.Background(), u.OrgID, "databases/"+id, store.Page{Size: 10})
	if err != nil {
		t.Fatal(err)
	}
	found := false

	for _, o := range ops {
		if o.Type == "delete_backup" && o.Resource == "backups/"+b && o.State == "pending" {
			found = true
		}
	}

	if !found {
		t.Fatalf("no delete_backup operation: %+v", ops)
	}
}

func TestRestoreRejectsATakenName(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	id, _ := e.createDB(u.Token, "docs")
	b := e.readyBackup(u, ids.DatabaseID(id), "available")
	problem(t, e.do("POST", "/databases/"+id+"/restore", u.Token, map[string]any{"backup_id": b, "name": "docs"}, "Idempotency-Key", key()), 409, "conflict")
}

// A failing store is not the caller's fault: it must read as "retry" (503), never as a rejected
// token (401), or clients throw away working credentials during an outage.
func TestStoreOutageIsReportedAs503NotAsABadToken(t *testing.T) {
	e := newEnv(t)

	u := e.verifiedUser("a@example.com")
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	r := e.do("GET", "/me", u.Token, nil)
	problem(t, r, 503, "service-unavailable")

	if r.Header.Get("Retry-After") == "" {
		t.Fatal("no Retry-After")
	}
	// A malformed token is still the caller's mistake.
	problem(t, e.do("GET", "/me", "not-a-token", nil), 401, "unauthorized")
}

func TestUsageReportAndOrgUsage(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	id, _ := e.createDB(u.Token, "docs")
	id2, _ := e.createDB(u.Token, "other")
	now := e.store // the harness clock is 2026-01-01
	add := func(db, day string, q, er, b, s int64) {
		if err := now.AddUsage(context.Background(), []store.UsageRow{{OrgID: u.OrgID, DatabaseID: ids.DatabaseID(db), Day: day, Queries: q, Errors: er, BytesOut: b, RunningSeconds: s}}); err != nil {
			t.Fatal(err)
		}
	}
	add(id, "2026-01-01", 10, 1, 1000, 60)
	add(id, "2026-01-02", 5, 0, 500, 30)
	add(id2, "2026-01-02", 2, 2, 20, 10)
	add(id, "2025-12-31", 99, 9, 9, 9) // last month

	var rep gen.UsageReport

	if r := e.do("GET", "/usage", u.Token, nil); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	} else {
		r.decode(t, &rep)
	}

	if rep.Month != "2026-01" || rep.From != "2026-01-01" || rep.To != "2026-01-31" || rep.QueriesLimit != 10000 {
		t.Fatalf("%+v", rep)
	}

	if rep.Totals.Queries != 17 || rep.Totals.Errors != 3 || rep.Totals.BytesOut != 1520 || rep.Totals.RunningSeconds != 100 {
		t.Fatalf("totals %+v", rep.Totals)
	}

	if len(rep.Databases) != 2 || len(rep.Days) != 2 || rep.Days[0].Day != "2026-01-01" || rep.Days[1].Queries != 7 {
		t.Fatalf("%+v", rep)
	}

	var one gen.UsageReport
	e.do("GET", "/usage?database_id="+id2, u.Token, nil).decode(t, &one)

	if one.Totals.Queries != 2 || len(one.Databases) != 1 {
		t.Fatalf("filtered: %+v", one)
	}
	var dec gen.UsageReport
	e.do("GET", "/usage?month=2025-12", u.Token, nil).decode(t, &dec)

	if dec.Totals.Queries != 99 || dec.From != "2025-12-01" || dec.To != "2025-12-31" {
		t.Fatalf("december: %+v", dec)
	}

	if r := e.do("GET", "/usage?month=2025-13", u.Token, nil); r.Status != 400 && r.Status != 422 {
		t.Fatalf("bad month: %d", r.Status)
	}

	// Another organization sees none of it.
	other := e.verifiedUser("b@example.com")
	var empty gen.UsageReport
	e.do("GET", "/usage", other.Token, nil).decode(t, &empty)

	if empty.Totals.Queries != 0 || len(empty.Databases) != 0 {
		t.Fatalf("leaked: %+v", empty)
	}

	// The org page shows the month's queries and the allowance.
	var org gen.Org
	e.do("GET", "/orgs/"+string(u.OrgID), u.Token, nil).decode(t, &org)

	if org.Usage.QueriesThisMonth != 17 || org.Limits.MaxQueriesPerMonth != 10000 {
		t.Fatalf("%+v %+v", org.Usage, org.Limits)
	}
}

func TestRestoreToATimeIsValidatedStoredAndShown(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src, _ := e.createDB(u.Token, "docs")
	// The test clock stands at 2026-01-01T00:00:05Z; the backup was taken just before.
	made := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)

	b := store.Backup{ID: ids.New(), OrgID: u.OrgID, DatabaseID: ids.DatabaseID(src), Kind: "manual", State: "available", Bytes: 10, CreatedAt: made}
	if err := e.store.CreateBackup(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	bk := b.ID
	restore := func(name string, at any) resp {
		body := map[string]any{"backup_id": bk, "name": name}
		if at != nil {
			body["to_time"] = at
		}

		return e.do("POST", "/databases/"+src+"/restore", u.Token, body, "Idempotency-Key", key())
	}

	problem(t, restore("future", "2026-01-01T02:00:00Z"), 422, "invalid-request")
	problem(t, restore("ancient", "2000-01-01T00:00:00Z"), 422, "invalid-request") // before the backup
	problem(t, restore("garbage", "yesterday"), 400, "bad-request")

	at := made.Add(20 * time.Second).Add(250 * time.Millisecond)

	r := restore("pitr", at.Format(time.RFC3339Nano))
	if r.Status != 202 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	var op gen.Operation
	r.decode(t, &op)

	d, _ := e.getDB(u.Token, strings.TrimPrefix(*op.Resource, "databases/"))
	if d.RestoredFrom == nil || d.RestoredFrom.ToTime == nil || !d.RestoredFrom.ToTime.Equal(at) {
		t.Fatalf("the time was not kept: %+v", d.RestoredFrom)
	}

	got, _ := e.store.GetDatabaseAny(context.Background(), ids.DatabaseID(d.Id))
	if got.RestoredToTime != at.Format("2006-01-02T15:04:05.000Z") {
		t.Fatalf("stored as %q", got.RestoredToTime)
	}
	// No time: the latest, and nothing is shown.
	r = restore("latest", nil)
	r.decode(t, &op)

	if d, _ := e.getDB(u.Token, strings.TrimPrefix(*op.Resource, "databases/")); d.RestoredFrom == nil || d.RestoredFrom.ToTime != nil {
		t.Fatalf("%+v", d.RestoredFrom)
	}
}

// Without an agent that holds the backup (the local stand-in has none), an export is refused
// clearly rather than hanging, and nobody else's backup can be named.
func TestBackupExportNeedsAnAgentAndTheOwner(t *testing.T) {
	e := newEnv(t)
	alice := e.verifiedUser("alice@example.com")
	mallory := e.verifiedUser("mallory@example.com")
	id, _ := e.createDB(alice.Token, "docs")
	bid := e.readyBackup(alice, ids.DatabaseID(id), "available")

	problem(t, e.do("POST", "/backups/"+bid+"/export", alice.Token, nil), 409, "conflict")
	problem(t, e.do("POST", "/backups/"+bid+"/export", mallory.Token, nil), 404, "not-found")
	problem(t, e.do("GET", "/backups/"+bid+"/export", alice.Token, nil), 404, "not-found")
	problem(t, e.do("GET", "/backups/"+bid+"/download", alice.Token, nil), 404, "not-found")
	problem(t, e.do("GET", "/backups/"+bid+"/download", mallory.Token, nil), 404, "not-found")
}

func TestBackupsCountAgainstTheStorageLimit(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	src, _ := e.createDB(u.Token, "docs")

	b := store.Backup{ID: ids.New(), OrgID: u.OrgID, DatabaseID: ids.DatabaseID(src), Kind: "manual", State: "available", Bytes: 60_000_000, CreatedAt: time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)}
	if err := e.store.CreateBackup(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	restore := func() resp {
		return e.do("POST", "/databases/"+src+"/restore", u.Token, map[string]any{"backup_id": b.ID, "name": "copy"}, "Idempotency-Key", key())
	}
	backup := func() resp {
		return e.do("POST", "/databases/"+src+"/backups", u.Token, nil, "Idempotency-Key", key())
	}
	// 60 MB kept and 60 MB more to restore is over 100 MB; a backup still fits.
	problem(t, restore(), 403, "quota-exceeded")

	if r := backup(); r.Status != 202 {
		t.Fatalf("under the limit: %d %s", r.Status, r.Body)
	}

	var me gen.Me
	e.do("GET", "/me", u.Token, nil).decode(t, &me)

	if me.Org.Usage.StorageBytes != 60_000_000 || me.Org.Limits.MaxStorageBytes != 100_000_000 {
		t.Fatalf("%+v %+v", me.Org.Usage, me.Org.Limits)
	}
	big := b
	big.ID, big.Bytes = ids.New(), 40_000_000

	if err := e.store.CreateBackup(context.Background(), big); err != nil {
		t.Fatal(err)
	}
	problem(t, backup(), 403, "quota-exceeded")
}
