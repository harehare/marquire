package jobs_test

import (
	"sync"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/jobs"
	"github.com/harehare/marquire/internal/provision"
	"github.com/harehare/marquire/internal/store"
)

func (e *env) scheduler() *jobs.Scheduler {
	s := jobs.NewScheduler(e.st, e.log)
	s.Now = e.clk.Now

	return s
}

// activeDB creates a database and runs its create operation.
func (e *env) activeDB(name string) store.Database {
	e.t.Helper()
	d, _ := e.database(name)
	e.drain(e.worker("w"))

	if got := e.db(d); got.State != "active" {
		e.t.Fatalf("database is %s", got.State)
	}

	return d
}

func (e *env) policy(d store.Database, interval time.Duration, retain int) {
	e.t.Helper()
	must(e.t, e.st.SetBackupPolicy(ctx, store.BackupPolicy{DatabaseID: d.ID, OrgID: e.org.ID, Enabled: true,
		IntervalSeconds: int64(interval / time.Second), Retain: retain, UpdatedAt: e.clk.Now()}))
}

func (e *env) backups(d store.Database) []store.Backup {
	e.t.Helper()
	all, _, err := e.st.ListBackups(ctx, e.org.ID, d.ID, store.Page{Size: 100})
	must(e.t, err)

	return all
}

func kinds(bs []store.Backup, kind store.BackupKind) (n int) {
	for _, b := range bs {
		if b.Kind == kind {
			n++
		}
	}

	return
}

func TestScheduledBackupIsTakenOncePerInterval(t *testing.T) {
	e := newEnv(t)
	d := e.activeDB("docs")
	e.policy(d, time.Hour, 3)
	s, w := e.scheduler(), e.worker("w")

	must(t, s.RunOnce(ctx))
	must(t, s.RunOnce(ctx)) // a second look finds the first still in flight

	if bs := e.backups(d); len(bs) != 1 || bs[0].Kind != "scheduled" || bs[0].State != "pending" {
		t.Fatalf("%+v", bs)
	}
	e.drain(w)

	first := e.backups(d)[0]
	if first.State != "available" || !e.prov.HasBackup(d.ID, first.ID) {
		t.Fatalf("%+v", first)
	}

	e.clk.Add(59 * time.Minute)
	must(t, s.RunOnce(ctx))

	if n := len(e.backups(d)); n != 1 {
		t.Fatalf("a backup was taken early: %d", n)
	}
	e.clk.Add(time.Minute)
	must(t, s.RunOnce(ctx))

	if n := len(e.backups(d)); n != 2 {
		t.Fatalf("no backup when due: %d", n)
	}
}

func TestRetentionKeepsTheNewestAndSparesManualBackups(t *testing.T) {
	e := newEnv(t)
	d := e.activeDB("docs")
	e.policy(d, time.Hour, 2)
	s, w := e.scheduler(), e.worker("w")

	manual := store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: d.ID, Kind: "manual", State: "pending", CreatedAt: e.clk.Now()}
	must(t, e.st.CreateBackup(ctx, manual))
	e.op("create_backup", d.ID, "backups/"+manual.ID)
	e.drain(w)

	seen := map[string]bool{}
	var taken []string

	for i := 0; i < 5; i++ {
		e.clk.Add(time.Hour)
		must(t, s.RunOnce(ctx))
		e.drain(w)

		for _, b := range e.backups(d) {
			if b.Kind == "scheduled" && !seen[b.ID] {
				seen[b.ID] = true
				taken = append(taken, b.ID)
			}
		}
	}

	bs := e.backups(d)
	if kinds(bs, "scheduled") != 2 || kinds(bs, "manual") != 1 {
		t.Fatalf("scheduled=%d manual=%d: %+v", kinds(bs, "scheduled"), kinds(bs, "manual"), bs)
	}

	if !e.prov.HasBackup(d.ID, manual.ID) {
		t.Fatal("a manual backup was removed")
	}
	// The artifacts of expired backups are gone too, not just their records.
	alive := 0

	for _, b := range bs {
		if b.Kind == "scheduled" {
			alive++

			if !e.prov.HasBackup(d.ID, b.ID) {
				t.Fatalf("kept backup %s has no artifact", b.ID)
			}
		}
	}
	gone := 0

	for _, id := range ids4(bs, taken) {
		if !e.prov.HasBackup(d.ID, id) {
			gone++
		}
	}

	if alive != 2 || gone != 3 {
		t.Fatalf("alive=%d expired artifacts removed=%d", alive, gone)
	}
}

// ids4 returns the ids in all that are not in kept... of the scheduled ones taken, those no longer listed.
func ids4(current []store.Backup, taken []string) []string {
	have := map[string]bool{}
	for _, b := range current {
		have[b.ID] = true
	}
	var out []string

	for _, id := range taken {
		if !have[id] {
			out = append(out, id)
		}
	}

	return out
}

func TestScheduledWorkWaitsForTheMaintenanceWindow(t *testing.T) {
	e := newEnv(t)
	d := e.activeDB("docs") // the clock starts on Thursday 2026-01-01 00:00 UTC
	e.policy(d, time.Hour, 3)
	must(t, e.st.SetMaintenanceWindow(ctx, store.MaintenanceWindow{OrgID: e.org.ID, Days: 1 << time.Monday, StartMinute: 120, DurationMinutes: 60, UpdatedAt: e.clk.Now()}))
	s := e.scheduler()

	must(t, s.RunOnce(ctx))

	if n := len(e.backups(d)); n != 0 {
		t.Fatalf("a backup ran outside the window: %d", n)
	}
	e.clk.Add(4*24*time.Hour + 2*time.Hour + 10*time.Minute) // Monday 02:10
	must(t, s.RunOnce(ctx))

	if n := len(e.backups(d)); n != 1 {
		t.Fatalf("no backup inside the window: %d", n)
	}
	// Removing the window means always open.
	must(t, e.st.DeleteMaintenanceWindow(ctx, e.org.ID))
	e.clk.Add(3 * time.Hour)
	must(t, s.RunOnce(ctx))

	if n := len(e.backups(d)); n != 2 {
		t.Fatalf("%d", n)
	}
}

func TestNothingIsScheduledForADatabaseThatIsNotActiveOrAPolicyThatIsOff(t *testing.T) {
	e := newEnv(t)
	off := e.activeDB("off")
	creating, _ := e.database("new") // created after the drain: still creating
	e.policy(creating, time.Hour, 3)
	must(t, e.st.SetBackupPolicy(ctx, store.BackupPolicy{DatabaseID: off.ID, OrgID: e.org.ID, Enabled: false, IntervalSeconds: 3600, Retain: 3, UpdatedAt: e.clk.Now()}))
	s := e.scheduler()
	must(t, s.RunOnce(ctx))

	if len(e.backups(creating)) != 0 || len(e.backups(off)) != 0 {
		t.Fatal("scheduled a backup for a database that is not active or whose policy is off")
	}
}

// A schedule that keeps failing must not retry on every tick, and must stay visible.
func TestAFailedScheduledBackupIsNotRetriedAtOnce(t *testing.T) {
	e := newEnv(t)
	d := e.activeDB("docs")
	e.policy(d, time.Hour, 3)
	e.prov.Inject("Backup", provision.ErrPermanent)
	s, w := e.scheduler(), e.worker("w")

	must(t, s.RunOnce(ctx))
	e.drain(w)

	bs := e.backups(d)
	if len(bs) != 1 || bs[0].State != "failed" {
		t.Fatalf("%+v", bs)
	}

	for i := 0; i < 3; i++ {
		must(t, s.RunOnce(ctx))
	}

	if n := len(e.backups(d)); n != 1 {
		t.Fatalf("retried a failing backup on every tick: %d backups", n)
	}
	e.clk.Add(time.Hour)
	must(t, s.RunOnce(ctx))

	if n := len(e.backups(d)); n != 2 {
		t.Fatalf("did not try again at the next interval: %d", n)
	}
}

func TestNoRoomForAScheduledBackupLeavesManualOnesAlone(t *testing.T) {
	e := newEnv(t) // free plan: 5 backups per database
	d := e.activeDB("docs")
	e.policy(d, time.Hour, 1)

	for i := 0; i < 5; i++ {
		must(t, e.st.CreateBackup(ctx, store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: d.ID, Kind: "manual", State: "available", CreatedAt: e.clk.Now()}))
	}
	must(t, e.scheduler().RunOnce(ctx))

	bs := e.backups(d)
	if len(bs) != 5 || kinds(bs, "manual") != 5 {
		t.Fatalf("%+v", bs)
	}
}

func TestTwoSchedulersTakeOneBackup(t *testing.T) {
	e := newEnv(t)
	d := e.activeDB("docs")
	e.policy(d, time.Hour, 3)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = e.scheduler().RunOnce(ctx) }()
	}
	wg.Wait()

	if n := len(e.backups(d)); n != 1 {
		t.Fatalf("%d backups from concurrent schedulers", n)
	}
}

func TestRestoreCreatesAnIndependentDatabase(t *testing.T) {
	e := newEnv(t)
	src := e.activeDB("docs")
	b := store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: src.ID, Kind: "manual", State: "pending", CreatedAt: e.clk.Now()}
	must(t, e.st.CreateBackup(ctx, b))
	e.op("create_backup", src.ID, "backups/"+b.ID)
	e.drain(e.worker("w"))

	now := e.clk.Now()
	cp := store.Database{ID: ids.NewDatabaseID(), OrgID: e.org.ID, Name: "docs-restored", MqdbVersion: "0.4.2", State: "creating", Version: 1, Generation: 1,
		RestoredFromDatabase: src.ID, RestoredFromBackup: b.ID, CreatedAt: now, UpdatedAt: now}
	must(t, e.st.CreateDatabase(ctx, cp))
	op := e.op("restore_database", cp.ID, cp.ID.Resource())
	e.drain(e.worker("w"))

	if got := e.get(op); got.State != "succeeded" {
		t.Fatalf("%+v", got)
	}

	if db := e.db(cp); db.State != "active" || db.ObservedGeneration != 1 || db.RestoredFromBackup != b.ID {
		t.Fatalf("%+v", db)
	}

	if e.prov.RestoredFrom(cp.ID) == nil {
		t.Fatal("the restored database holds nothing from the backup")
	}

	if !e.prov.Exists(src.ID) || !e.prov.HasBackup(src.ID, b.ID) || e.db(src).State != "active" {
		t.Fatal("the source changed")
	}
}

func TestARestoreFromAMissingBackupFailsCleanlyAndLeavesTheSource(t *testing.T) {
	e := newEnv(t)
	src := e.activeDB("docs")
	now := e.clk.Now()
	cp := store.Database{ID: ids.NewDatabaseID(), OrgID: e.org.ID, Name: "copy", MqdbVersion: "0.4.2", State: "creating", Version: 1, Generation: 1,
		RestoredFromDatabase: src.ID, RestoredFromBackup: "no-such-backup", CreatedAt: now, UpdatedAt: now}
	must(t, e.st.CreateDatabase(ctx, cp))
	op := e.op("restore_database", cp.ID, cp.ID.Resource())
	e.drain(e.worker("w"))

	got := e.get(op)
	if got.State != "failed" || e.db(cp).State != "failed" || e.prov.Exists(cp.ID) {
		t.Fatalf("op=%s db=%s exists=%v", got.State, e.db(cp).State, e.prov.Exists(cp.ID))
	}

	if !e.prov.Exists(src.ID) || e.db(src).State != "active" {
		t.Fatal("the source was affected")
	}
}

func TestARestoreThatFailsAfterTheCopyIsRolledBack(t *testing.T) {
	e := newEnv(t)
	src := e.activeDB("docs")
	b := store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: src.ID, Kind: "manual", State: "pending", CreatedAt: e.clk.Now()}
	must(t, e.st.CreateBackup(ctx, b))
	e.op("create_backup", src.ID, "backups/"+b.ID)
	e.drain(e.worker("w"))
	now := e.clk.Now()
	cp := store.Database{ID: ids.NewDatabaseID(), OrgID: e.org.ID, Name: "copy", MqdbVersion: "0.4.2", State: "creating", Version: 1, Generation: 1,
		RestoredFromDatabase: src.ID, RestoredFromBackup: b.ID, CreatedAt: now, UpdatedAt: now}
	must(t, e.st.CreateDatabase(ctx, cp))
	e.prov.Inject("Ready", provision.ErrPermanent)
	op := e.op("restore_database", cp.ID, cp.ID.Resource())
	e.drain(e.worker("w"))

	if e.get(op).State != "failed" || e.prov.Exists(cp.ID) || e.db(cp).State != "failed" {
		t.Fatalf("not rolled back: %s exists=%v", e.get(op).State, e.prov.Exists(cp.ID))
	}
}

func TestDeleteBackupRemovesTheArtifact(t *testing.T) {
	e := newEnv(t)
	d := e.activeDB("docs")
	b := store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: d.ID, Kind: "manual", State: "pending", CreatedAt: e.clk.Now()}
	must(t, e.st.CreateBackup(ctx, b))
	e.op("create_backup", d.ID, "backups/"+b.ID)
	e.drain(e.worker("w"))

	if !e.prov.HasBackup(d.ID, b.ID) {
		t.Fatal("no artifact to remove")
	}
	must(t, e.st.DeleteBackup(ctx, e.org.ID, b.ID))
	op := e.op("delete_backup", d.ID, "backups/"+b.ID)
	e.drain(e.worker("w"))

	if e.get(op).State != "succeeded" || e.prov.HasBackup(d.ID, b.ID) {
		t.Fatal("artifact still there")
	}
}

func TestAuditLogRetentionIsOffUnlessAskedFor(t *testing.T) {
	e := newEnv(t)

	for range 3 {
		_, err := e.st.AppendAudit(ctx, store.AuditEvent{At: e.clk.Now().AddDate(0, 0, -40), OrgID: e.org.ID, Actor: "u", Action: "x", Target: "t"})
		must(t, err)
	}
	s := e.scheduler()
	must(t, s.RunOnce(ctx))

	if seq, _, err := e.st.AuditStart(ctx); err != nil || seq != 0 {
		t.Fatalf("pruned through %d without being asked: %v", seq, err)
	}
	s.AuditDays = 30
	must(t, s.RunOnce(ctx))
	must(t, s.RunOnce(ctx))

	if seq, _, err := e.st.AuditStart(ctx); err != nil || seq != 3 {
		t.Fatalf("pruned through %d: %v", seq, err)
	}

	left, err := e.st.ListAudit(ctx, 0, 100)
	must(t, err)

	if len(left) != 1 || left[0].Action != store.AuditLogPrune {
		t.Fatalf("%+v", left)
	}
}
