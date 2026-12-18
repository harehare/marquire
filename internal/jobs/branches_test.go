package jobs_test

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/jobs"
	"github.com/harehare/marquire/internal/provision"
	"github.com/harehare/marquire/internal/store"
)

// branch makes the rows the API makes for a branch of src: the snapshot, the database and the operation.
func (e *env) branch(src store.Database, name string, ttl time.Duration) (store.Database, store.Operation, store.Backup) {
	e.t.Helper()
	now := e.clk.Now()
	snap := store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: src.ID, Kind: store.BackupBranch, State: store.BackupPending, CreatedAt: now}
	must(e.t, e.st.CreateBackup(ctx, snap))

	exp := now.Add(ttl)
	d := store.Database{ID: ids.NewDatabaseID(), OrgID: e.org.ID, Name: name, MqdbVersion: src.MqdbVersion, State: "creating", Version: 1, Generation: 1,
		RestoredFromDatabase: src.ID, RestoredFromBackup: snap.ID, BranchedFrom: src.ID, ExpiresAt: &exp, CreatedAt: now, UpdatedAt: now}
	must(e.t, e.st.CreateDatabase(ctx, d))

	return d, e.op("branch_database", d.ID, d.ID.Resource()), snap
}

func TestBranchCopiesTheSourceAndDropsItsSnapshot(t *testing.T) {
	e := newEnv(t)
	src, op := e.database("docs")
	e.drain(e.worker("w1"))

	if got := e.get(op); got.State != "succeeded" {
		t.Fatalf("source: %+v", got)
	}

	br, bop, snap := e.branch(src, "preview", time.Hour)
	e.drain(e.worker("w1"))

	if got := e.get(bop); got.State != "succeeded" {
		t.Fatalf("branch operation: %+v", got)
	}

	if got := e.db(br); got.State != "active" || got.BranchedFrom != src.ID {
		t.Fatalf("branch: %+v", got)
	}

	if e.prov.RestoredFrom(br.ID) == nil {
		t.Fatal("the branch holds nothing of the source")
	}
	// The snapshot is not the person's to keep: its record is gone, and what it stored is queued for removal.
	if _, err := e.st.GetBackup(ctx, e.org.ID, snap.ID); err != store.ErrNotFound {
		t.Fatalf("the snapshot is still there: %v", err)
	}
	// The source was not touched.
	if got := e.db(src); got.State != "active" || got.Generation != src.Generation {
		t.Fatalf("source: %+v", got)
	}
}

func TestAFailedBranchIsMarkedFailedAndLeavesNoSnapshot(t *testing.T) {
	e := newEnv(t)
	src, _ := e.database("docs")
	e.drain(e.worker("w1"))

	e.prov.Inject("Restore", provision.ErrPermanent)
	br, bop, snap := e.branch(src, "preview", time.Hour)
	e.drain(e.worker("w1"))

	if got := e.get(bop); got.State != "failed" {
		t.Fatalf("operation: %+v", got)
	}

	if got := e.db(br); got.State != "failed" {
		t.Fatalf("branch: %+v", got)
	}

	if _, err := e.st.GetBackup(ctx, e.org.ID, snap.ID); err != store.ErrNotFound {
		t.Fatalf("the snapshot is still there: %v", err)
	}
}

func TestBranchesPastTheirTimeAreDeleted(t *testing.T) {
	e := newEnv(t)
	src, _ := e.database("docs")
	e.drain(e.worker("w1"))

	br, _, _ := e.branch(src, "preview", time.Hour)
	long, _, _ := e.branch(src, "long", 24*time.Hour)
	e.drain(e.worker("w1"))

	sch := jobs.NewScheduler(e.st, e.log)
	sch.Now = e.clk.Now

	if n, err := sch.ExpireBranches(ctx); err != nil || n != 0 {
		t.Fatalf("before the time: %d %v", n, err)
	}
	e.clk.Add(2 * time.Hour)

	if n, err := sch.ExpireBranches(ctx); err != nil || n != 1 {
		t.Fatalf("after two hours: %d %v", n, err)
	}

	if got := e.db(br); got.State != "deleting" {
		t.Fatalf("branch: %+v", got)
	}

	if got := e.db(long); got.State != "active" {
		t.Fatalf("a branch with time left: %+v", got)
	}
	// Asked again before the delete has run, it does not make a second one.
	if n, _ := sch.ExpireBranches(ctx); n != 0 {
		t.Fatalf("twice: %d", n)
	}
	e.drain(e.worker("w1"))

	if _, err := e.st.GetDatabase(ctx, e.org.ID, br.ID); err != store.ErrNotFound {
		t.Fatalf("the branch is still there: %v", err)
	}

	if e.prov.Exists(br.ID) {
		t.Fatal("its data was not removed")
	}

	if e.db(src).State != "active" {
		t.Fatal("the source went with it")
	}
}
