package jobs_test

import (
	"testing"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/provision"
	"github.com/harehare/marquire/internal/store"
)

// compact makes the rows the API makes for a compaction of d: a pending backup and the operation.
func (e *env) compact(d store.Database) (store.Operation, store.Backup) {
	e.t.Helper()
	b := store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: d.ID, Kind: store.BackupCompact, State: store.BackupPending, CreatedAt: e.clk.Now()}
	must(e.t, e.st.CreateBackup(ctx, b))

	return e.op("compact_database", d.ID, "backups/"+b.ID), b
}

func TestACompactionTakesTheNewBackupAndLetsTheDatabaseBeWokenAgain(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	e.drain(e.worker("w1"))

	op, b := e.compact(d)
	e.drain(e.worker("w1"))

	if got := e.get(op); got.State != "succeeded" {
		t.Fatalf("operation: %+v", got)
	}

	if got, err := e.st.GetBackup(ctx, e.org.ID, b.ID); err != nil || got.State != store.BackupAvailable || got.Kind != store.BackupCompact {
		t.Fatalf("backup: %+v %v", got, err)
	}

	if !e.prov.HasBackup(d.ID, b.ID) {
		t.Fatal("the provisioner holds no backup")
	}

	if e.prov.Calls("Compact") != 1 || e.prov.Calls("Release") < 1 {
		t.Fatalf("compact %d, release %d", e.prov.Calls("Compact"), e.prov.Calls("Release"))
	}
}

func TestAFailedCompactionReleasesTheDatabaseAndFailsTheBackup(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	e.drain(e.worker("w1"))

	e.prov.Inject("Compact", provision.ErrPermanent)
	op, b := e.compact(d)
	e.drain(e.worker("w1"))

	if got := e.get(op); got.State != "failed" {
		t.Fatalf("operation: %+v", got)
	}

	if got, _ := e.st.GetBackup(ctx, e.org.ID, b.ID); got.State != store.BackupFailed {
		t.Fatalf("backup: %+v", got)
	}
	// Whatever happened, the database must not stay stopped for good.
	if e.prov.Calls("Release") < 1 {
		t.Fatal("the hold was never lifted")
	}

	if got := e.db(d); got.State != "active" {
		t.Fatalf("database: %+v", got)
	}
}
