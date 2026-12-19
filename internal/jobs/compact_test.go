package jobs_test

import (
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/mail"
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

// putOp records an instance op as the agent leaves it: what the control plane reads back to learn
// how far a rewrite got.
func (e *env) putOp(kind store.InstanceOpKind, db ids.DatabaseID, backup string, state store.InstanceOpState, bytes int64) {
	e.t.Helper()
	op, err := e.st.PutOp(ctx, store.InstanceOp{ID: ids.New(), Kind: kind, AgentID: "a", DatabaseID: db, BackupID: backup, MqdbVersion: "0.4.2", CreatedAt: e.clk.Now()})
	must(e.t, err)
	must(e.t, e.st.ReportOp(ctx, op.ID, "a", state, bytes, "", e.clk.Now()))
}

// The store was rewritten but the base backup failed: the new log is covered by nothing, so a new
// backup is queued at once and runs.
func TestAFailedCompactionAfterTheVacuumTakesAnotherBackup(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	e.drain(e.worker("w1"))

	op, b := e.compact(d)
	e.putOp(store.InstanceCompact, d.ID, b.ID, store.InstanceOpSucceeded, 0) // the vacuum was done
	e.prov.Inject("Compact", provision.ErrPermanent)                         // and then the backup failed
	e.drain(e.worker("w1"))

	if got := e.get(op); got.State != "failed" {
		t.Fatalf("operation: %+v", got)
	}

	if got, _ := e.st.GetBackup(ctx, e.org.ID, b.ID); got.State != store.BackupFailed {
		t.Fatalf("the failed backup: %+v", got)
	}
	// Another one was made, ran, and is available.
	var rescue []store.Backup

	all, _, _ := e.st.ListBackups(ctx, e.org.ID, d.ID, store.Page{Size: 10})
	for _, x := range all {
		if x.ID != b.ID {
			rescue = append(rescue, x)
		}
	}

	if len(rescue) != 1 || rescue[0].State != store.BackupAvailable || rescue[0].Kind != store.BackupCompact {
		t.Fatalf("recovery backup: %+v", rescue)
	}
}

// If the base backup was in fact taken and only its record was lost, that backup is recorded.
func TestAFailedCompactionWhoseBackupWasTakenRecordsIt(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	e.drain(e.worker("w1"))

	op, b := e.compact(d)
	e.putOp(store.InstanceCompact, d.ID, b.ID, store.InstanceOpSucceeded, 0)
	e.putOp(store.InstanceBackup, d.ID, b.ID, store.InstanceOpSucceeded, 4242)
	e.prov.Inject("Compact", provision.ErrPermanent)
	e.drain(e.worker("w1"))

	if got := e.get(op); got.State != "failed" {
		t.Fatalf("operation: %+v", got)
	}

	if got, _ := e.st.GetBackup(ctx, e.org.ID, b.ID); got.State != store.BackupAvailable || got.Bytes != 4242 {
		t.Fatalf("the backup: %+v", got)
	}

	if all, _, _ := e.st.ListBackups(ctx, e.org.ID, d.ID, store.Page{Size: 10}); len(all) != 1 {
		t.Fatalf("an extra backup was queued: %+v", all)
	}
}

// A failure before the store was touched leaves nothing to rescue.
func TestAFailedCompactionBeforeTheVacuumTakesNoExtraBackup(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	e.drain(e.worker("w1"))

	e.prov.Inject("Compact", provision.ErrPermanent)
	e.compact(d)
	e.drain(e.worker("w1"))

	if all, _, _ := e.st.ListBackups(ctx, e.org.ID, d.ID, store.Page{Size: 10}); len(all) != 1 {
		t.Fatalf("backups: %+v", all)
	}
}

// Owners and admins are told how a compaction ended, and nobody else.
func TestHowACompactionEndedIsMailedToOwnersAndAdmins(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	e.drain(e.worker("w1"))

	for email, role := range map[string]store.Role{"owner@example.com": store.RoleOwner, "admin@example.com": store.RoleAdmin, "member@example.com": store.RoleMember} {
		u := store.User{ID: ids.New(), Email: email, PasswordHash: "h", CreatedAt: e.clk.Now()}
		must(t, e.st.CreateUser(ctx, u))
		must(t, e.st.CreateMembership(ctx, store.Membership{OrgID: e.org.ID, UserID: u.ID, Role: role, CreatedAt: e.clk.Now()}))
	}
	rec := &mail.Recorder{}
	w := e.worker("w1")
	w.Mailer = rec

	e.compact(d)
	e.drain(w)

	if len(rec.Messages()) != 2 {
		t.Fatalf("mails: %+v", rec.Messages())
	}

	if m, ok := rec.Last("owner@example.com"); !ok || !strings.Contains(m.Subject, "docs was compacted") {
		t.Fatalf("owner: %+v", m)
	}

	if _, ok := rec.Last("member@example.com"); ok {
		t.Fatal("a plain member was mailed")
	}

	e.prov.Inject("Compact", provision.ErrPermanent)
	e.compact(d)
	e.drain(w)

	if m, ok := rec.Last("admin@example.com"); !ok || !strings.Contains(m.Subject, "could not be compacted") {
		t.Fatalf("admin: %+v", m)
	}
}
