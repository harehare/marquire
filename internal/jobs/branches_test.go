package jobs_test

import (
	"strings"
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

// A branch with no snapshot shares the source's pages: the job asks for no backup, and the branch
// is made by Branch, not Restore.
func TestACopyOnWriteBranchIsMadeWithoutASnapshot(t *testing.T) {
	e := newEnv(t)
	src, _ := e.database("docs")
	e.drain(e.worker("w1"))

	now := e.clk.Now()
	exp := now.Add(time.Hour)
	d := store.Database{ID: ids.NewDatabaseID(), OrgID: e.org.ID, Name: "preview", MqdbVersion: src.MqdbVersion, State: "creating", Version: 1, Generation: 1,
		RestoredFromDatabase: src.ID, BranchedFrom: src.ID, ExpiresAt: &exp, CreatedAt: now, UpdatedAt: now}
	must(t, e.st.CreateDatabase(ctx, d))
	bop := e.op("branch_database", d.ID, d.ID.Resource())
	e.drain(e.worker("w1"))

	if got := e.get(bop); got.State != "succeeded" {
		t.Fatalf("operation: %+v", got)
	}

	if got := e.db(d); got.State != "active" {
		t.Fatalf("branch: %+v", got)
	}

	if e.prov.BranchedFrom(d.ID) != src.ID || e.prov.RestoredFrom(d.ID) != nil {
		t.Fatalf("made by %q, restored: %v", e.prov.BranchedFrom(d.ID), e.prov.RestoredFrom(d.ID))
	}
}

func TestAFailedCopyOnWriteBranchIsMarkedFailedAndRemoved(t *testing.T) {
	e := newEnv(t)
	src, _ := e.database("docs")
	e.drain(e.worker("w1"))

	e.prov.Inject("Branch", provision.ErrPermanent)
	now := e.clk.Now()
	exp := now.Add(time.Hour)
	d := store.Database{ID: ids.NewDatabaseID(), OrgID: e.org.ID, Name: "preview", MqdbVersion: src.MqdbVersion, State: "creating", Version: 1, Generation: 1,
		RestoredFromDatabase: src.ID, BranchedFrom: src.ID, ExpiresAt: &exp, CreatedAt: now, UpdatedAt: now}
	must(t, e.st.CreateDatabase(ctx, d))
	bop := e.op("branch_database", d.ID, d.ID.Resource())
	e.drain(e.worker("w1"))

	if got := e.get(bop); got.State != "failed" {
		t.Fatalf("operation: %+v", got)
	}

	if got := e.db(d); got.State != "failed" {
		t.Fatalf("branch: %+v", got)
	}
}

// A branch that other branches read pages from is not deleted at its time: they go first.
func TestAnExpiredBranchWithBranchesOfItsOwnStaysUntilTheyAreGone(t *testing.T) {
	e := newEnv(t)
	src, _ := e.database("docs")
	e.drain(e.worker("w1"))

	mid, _, _ := e.branch(src, "mid", time.Hour)
	leaf, _, _ := e.branch(src, "leaf", 3*time.Hour)
	e.drain(e.worker("w1"))
	for _, d := range []store.Database{mid, leaf} {
		must(t, e.st.PutInstance(ctx, store.Instance{DatabaseID: d.ID, OrgID: e.org.ID, MqdbVersion: d.MqdbVersion, Generation: 1, DataKey: "k", Run: store.RunStopped, CreatedAt: e.clk.Now(), UpdatedAt: e.clk.Now()}))
	}
	must(t, e.st.SetInstanceCow(ctx, leaf.ID, mid.ID))

	sch := jobs.NewScheduler(e.st, e.log)
	sch.Now = e.clk.Now
	e.clk.Add(2 * time.Hour) // mid is due; leaf is not

	if n, err := sch.ExpireBranches(ctx); err != nil || n != 0 {
		t.Fatalf("mid was deleted under its branch: %d %v", n, err)
	}

	if got := e.db(mid); got.State != "active" {
		t.Fatalf("mid: %+v", got)
	}
	e.clk.Add(2 * time.Hour) // now both are due

	if n, err := sch.ExpireBranches(ctx); err != nil || n != 1 {
		t.Fatalf("the leaf first: %d %v", n, err)
	}
	e.drain(e.worker("w1"))
	// The real provisioner removes the instance when it destroys the database; the fake does not.
	must(t, e.st.DeleteInstance(ctx, leaf.ID))

	if n, err := sch.ExpireBranches(ctx); err != nil || n != 1 {
		t.Fatalf("then mid: %d %v", n, err)
	}
}

// cowBranch makes a database that is a branch sharing its source's pages, and its instance as the
// provisioner would leave it.
func (e *env) cowBranch(src store.Database, name string, ttl time.Duration) store.Database {
	e.t.Helper()
	now := e.clk.Now()
	exp := now.Add(ttl)
	d := store.Database{ID: ids.NewDatabaseID(), OrgID: e.org.ID, Name: name, MqdbVersion: src.MqdbVersion, State: "creating", Version: 1, Generation: 1,
		RestoredFromDatabase: src.ID, BranchedFrom: src.ID, ExpiresAt: &exp, CreatedAt: now, UpdatedAt: now}
	must(e.t, e.st.CreateDatabase(ctx, d))
	e.op("branch_database", d.ID, d.ID.Resource())
	e.drain(e.worker("w1"))
	must(e.t, e.st.PutInstance(ctx, store.Instance{DatabaseID: d.ID, OrgID: e.org.ID, MqdbVersion: d.MqdbVersion, Generation: 1, DataKey: "k", Run: store.RunStopped, CreatedAt: now, UpdatedAt: now}))
	must(e.t, e.st.SetInstanceCow(ctx, d.ID, src.ID))

	return d
}

func TestDetachingABranchKeepsItAndTakesABackup(t *testing.T) {
	e := newEnv(t)
	src, _ := e.database("docs")
	e.drain(e.worker("w1"))
	br := e.cowBranch(src, "preview", time.Hour)

	b := store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: br.ID, Kind: store.BackupCompact, State: store.BackupPending, CreatedAt: e.clk.Now()}
	must(t, e.st.CreateBackup(ctx, b))
	op := e.op("detach_database", br.ID, "backups/"+b.ID)
	e.drain(e.worker("w1"))

	if got := e.get(op); got.State != "succeeded" {
		t.Fatalf("operation: %+v", got)
	}

	got, err := e.st.GetDatabase(ctx, e.org.ID, br.ID)
	if err != nil || got.BranchedFrom != "" || got.ExpiresAt != nil || got.State != "active" {
		t.Fatalf("not promoted: %+v %v", got, err)
	}

	if bk, _ := e.st.GetBackup(ctx, e.org.ID, b.ID); bk.State != store.BackupAvailable {
		t.Fatalf("backup: %+v", bk)
	}

	if e.prov.BranchedFrom(br.ID) != "" {
		t.Fatal("the provisioner still has it sharing pages")
	}
	// It does not expire any more.
	e.clk.Add(48 * time.Hour)
	sch := jobs.NewScheduler(e.st, e.log)
	sch.Now = e.clk.Now

	if n, _ := sch.ExpireBranches(ctx); n != 0 {
		t.Fatalf("a detached branch expired: %d", n)
	}
}

func TestAFailedDetachLeavesTheBranchAsItWas(t *testing.T) {
	e := newEnv(t)
	src, _ := e.database("docs")
	e.drain(e.worker("w1"))
	br := e.cowBranch(src, "preview", time.Hour)

	e.prov.Inject("Detach", provision.ErrPermanent)
	b := store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: br.ID, Kind: store.BackupCompact, State: store.BackupPending, CreatedAt: e.clk.Now()}
	must(t, e.st.CreateBackup(ctx, b))
	op := e.op("detach_database", br.ID, "backups/"+b.ID)
	e.drain(e.worker("w1"))

	if got := e.get(op); got.State != "failed" {
		t.Fatalf("operation: %+v", got)
	}

	if got, _ := e.st.GetDatabase(ctx, e.org.ID, br.ID); got.BranchedFrom != src.ID || got.ExpiresAt == nil {
		t.Fatalf("it was promoted: %+v", got)
	}

	if bk, _ := e.st.GetBackup(ctx, e.org.ID, b.ID); bk.State != store.BackupFailed {
		t.Fatalf("backup: %+v", bk)
	}
}

// A branch from a point in time is a restore of a backup the person has, replayed to the time.
// That backup is not a snapshot, so it must not be dropped when the branch is ready, nor when it fails.
func TestABranchFromAPointInTimeKeepsTheBackupItIsMadeFrom(t *testing.T) {
	for _, fail := range []bool{false, true} {
		e := newEnv(t)
		src := e.activeDB("docs")
		b := store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: src.ID, Kind: "manual", State: "pending", CreatedAt: e.clk.Now()}
		must(t, e.st.CreateBackup(ctx, b))
		e.op("create_backup", src.ID, "backups/"+b.ID)
		e.drain(e.worker("w"))

		if fail {
			e.prov.Inject("Restore", provision.ErrPermanent)
		}
		now := e.clk.Now()
		exp := now.Add(time.Hour)
		at := now.Add(-time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
		d := store.Database{ID: ids.NewDatabaseID(), OrgID: e.org.ID, Name: "then", MqdbVersion: src.MqdbVersion, State: "creating", Version: 1, Generation: 1,
			RestoredFromDatabase: src.ID, RestoredFromBackup: b.ID, RestoredToTime: at, BranchedFrom: src.ID, ExpiresAt: &exp, CreatedAt: now, UpdatedAt: now}
		must(t, e.st.CreateDatabase(ctx, d))
		op := e.op("branch_database", d.ID, d.ID.Resource())
		e.drain(e.worker("w"))

		want := map[bool]string{false: "succeeded", true: "failed"}[fail]
		if got := e.get(op); string(got.State) != want {
			t.Fatalf("fail=%v: operation %+v, want %s", fail, got, want)
		}

		if got, err := e.st.GetBackup(ctx, e.org.ID, b.ID); err != nil || got.State != store.BackupAvailable {
			t.Fatalf("fail=%v: the person's backup was %+v, %v", fail, got, err)
		}

		if !fail && e.prov.RestoredTo(d.ID) != at {
			t.Fatalf("restored to %q, want %q", e.prov.RestoredTo(d.ID), at)
		}
	}
}

func TestABranchIsMergedOnItsSource(t *testing.T) {
	e := newEnv(t)
	src, _ := e.database("docs")
	e.drain(e.worker("w1"))
	br := e.cowBranch(src, "preview", time.Hour)

	op := e.op("merge_branch", br.ID, br.ID.Resource())
	e.drain(e.worker("w1"))

	if got := e.get(op); got.State != "succeeded" {
		t.Fatalf("operation: %+v", got)
	}

	if m := e.prov.Merged(src.ID); len(m) != 2 || m[0] != string(br.ID) || m[1] != op.ID {
		t.Fatalf("merged on the source: %v", m)
	}
	// The branch is still there, still a branch.
	if got := e.db(br); got.State != "active" || got.BranchedFrom != src.ID {
		t.Fatalf("branch: %+v", got)
	}
}

func TestAMergeThatConflictsFailsAndLeavesBothAsTheyWere(t *testing.T) {
	e := newEnv(t)
	src, _ := e.database("docs")
	e.drain(e.worker("w1"))
	br := e.cowBranch(src, "preview", time.Hour)
	must(t, e.prov.ConflictOnMerge(br.ID))

	op := e.op("merge_branch", br.ID, br.ID.Resource())
	e.drain(e.worker("w1"))

	got := e.get(op)
	if got.State != "failed" || !strings.Contains(string(got.Error), "a.md: changed differently on both sides") {
		t.Fatalf("a conflict names its paths: %+v / %s", got, got.Error)
	}

	if len(e.prov.Merged(src.ID)) != 0 {
		t.Fatalf("a conflict merged %v", e.prov.Merged(src.ID))
	}

	if s, b := e.db(src), e.db(br); s.State != "active" || b.State != "active" {
		t.Fatalf("source %+v, branch %+v", s, b)
	}
}

func TestABranchIsReset(t *testing.T) {
	e := newEnv(t)
	src, _ := e.database("docs")
	e.drain(e.worker("w1"))
	br := e.cowBranch(src, "preview", time.Hour)

	for _, c := range []struct {
		typ  string
		want string
	}{{"reset_branch", "base"}, {"reset_branch_to_fork", "fork"}} {
		op := e.op(c.typ, br.ID, br.ID.Resource())
		e.drain(e.worker("w1"))

		if got := e.get(op); got.State != "succeeded" {
			t.Fatalf("%s: %+v", c.typ, got)
		}

		if got := e.prov.ResetTo(br.ID); got != c.want {
			t.Fatalf("%s reset to %q, want %q", c.typ, got, c.want)
		}
	}
}
