package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func (r *rig) op(kind store.InstanceOpKind, db, src, backup string) store.InstanceOp {
	r.t.Helper()

	op, err := r.st.PutOp(context.Background(), store.InstanceOp{ID: ids.New(), Kind: kind, AgentID: "a1", DatabaseID: ids.DatabaseID(db),
		SourceDatabaseID: ids.DatabaseID(src), BackupID: backup, MqdbVersion: "0.4.2", CreatedAt: time.Now()})
	if err != nil {
		r.t.Fatal(err)
	}

	return op
}

func (r *rig) untilOp(kind store.InstanceOpKind, db, backup string, states ...store.InstanceOpState) store.InstanceOp {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)

	var op store.InstanceOp
	for time.Now().Before(deadline) {
		op, _ = r.st.GetOp(context.Background(), kind, ids.DatabaseID(db), backup)
		for _, s := range states {
			if op.State == s {
				return op
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatalf("timed out waiting for %s %v; op is %+v", kind, states, op)

	return op
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func TestABackupIsTakenOnTheHostAndReported(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(in.DatabaseID), "running", phase("running"))

	r.op("backup", string(in.DatabaseID), "", "b1")

	op := r.untilOp("backup", string(in.DatabaseID), "b1", "succeeded", "failed", "rejected")
	if op.State != "succeeded" || op.Bytes <= 0 {
		t.Fatalf("%+v", op)
	}

	dir := filepath.Join(r.dir, "backups", string(in.DatabaseID), "b1")
	if !exists(filepath.Join(dir, "base-1-g1.mq-db")) || !exists(dir+".done") {
		t.Fatalf("backup directory is incomplete: %v", dir)
	}
	// The store of a new instance has its write-ahead log on, so backups can be restored to a time.
	if !exists(filepath.Join(r.dir, string(in.DatabaseID), "store.mq-db.wal")) {
		t.Fatal("the write-ahead log was not enabled")
	}
}

func TestABackupOfAStoreThisHostLacksIsRejectedAndAFailureIsRetried(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	r.op("backup", "no-such-database", "", "b1")

	if op := r.untilOp("backup", "no-such-database", "b1", "rejected", "succeeded"); op.State != "rejected" || !strings.Contains(op.Message, "no store") {
		t.Fatalf("%+v", op)
	}

	in := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(in.DatabaseID), "running", phase("running"))

	fail := filepath.Join(r.dir, string(in.DatabaseID), "backup-fails")
	if err := os.WriteFile(fail, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.op("backup", string(in.DatabaseID), "", "b2")

	op := r.untilOp("backup", string(in.DatabaseID), "b2", "failed", "succeeded")
	if op.State != "failed" || !strings.Contains(op.Message, "simulated backup failure") {
		t.Fatalf("%+v", op)
	}

	if exists(filepath.Join(r.dir, "backups", string(in.DatabaseID), "b2")) {
		t.Fatal("a failed backup left a directory that could be mistaken for one")
	}
	// Asking again after the cause is gone makes it run again.
	_ = os.Remove(fail)
	r.op("backup", string(in.DatabaseID), "", "b2")

	if op := r.untilOp("backup", string(in.DatabaseID), "b2", "succeeded"); op.Bytes <= 0 {
		t.Fatalf("%+v", op)
	}
}

func TestARestoreBuildsTheNewStoreAndTheInstanceThenOpensIt(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	src := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(src.DatabaseID), "running", phase("running"))

	srcStore := filepath.Join(r.dir, string(src.DatabaseID), "store.mq-db")
	if err := os.WriteFile(srcStore, []byte("the data of the source"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.op("backup", string(src.DatabaseID), "", "b1")
	r.untilOp("backup", string(src.DatabaseID), "b1", "succeeded")
	// Changes after the backup are not in the restored database.
	if err := os.WriteFile(srcStore, []byte("changed later"), 0o600); err != nil {
		t.Fatal(err)
	}

	dst := ids.New()
	r.op("restore", dst, string(src.DatabaseID), "b1")

	if op := r.untilOp("restore", dst, "b1", "succeeded", "failed", "rejected"); op.State != "succeeded" {
		t.Fatalf("%+v", op)
	}

	dstStore := filepath.Join(r.dir, dst, "store.mq-db")
	if b, _ := os.ReadFile(dstStore); string(b) != "the data of the source" {
		t.Fatalf("restored store: %q", b)
	}

	if !exists(dstStore + ".wal") {
		t.Fatal("the restored store has no write-ahead log")
	}

	// The instance, created afterwards, runs on that store and does not replace it.
	now := time.Now()
	if err := r.st.PutInstance(context.Background(), store.Instance{DatabaseID: ids.DatabaseID(dst), OrgID: ids.NewOrgID(), MqdbVersion: "0.4.2", Generation: 1,
		DataKey: "key-" + ids.Random(8), Run: "running", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	r.until(dst, "running", phase("running"))

	if b, _ := os.ReadFile(dstStore); string(b) != "the data of the source" {
		t.Fatalf("the instance replaced the restored store: %q", b)
	}
}

func TestARestoreOfABackupThisHostLacksIsRejectedAndLeavesNothing(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	dst := ids.New()
	r.op("restore", dst, "some-database", "missing")

	if op := r.untilOp("restore", dst, "missing", "rejected", "succeeded"); op.State != "rejected" || !strings.Contains(op.Message, "no such backup") {
		t.Fatalf("%+v", op)
	}

	if exists(filepath.Join(r.dir, dst)) {
		t.Fatal("a rejected restore created the database's directory")
	}
}

func TestDeletingABackupRemovesItFromTheHost(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(in.DatabaseID), "running", phase("running"))
	r.op("backup", string(in.DatabaseID), "", "b1")
	r.untilOp("backup", string(in.DatabaseID), "b1", "succeeded")
	dir := filepath.Join(r.dir, "backups", string(in.DatabaseID), "b1")

	r.op("delete_backup", string(in.DatabaseID), "", "b1")
	r.untilOp("delete_backup", string(in.DatabaseID), "b1", "succeeded")

	if exists(dir) || exists(dir+".done") {
		t.Fatal("the backup is still on the host")
	}
}

func TestAnOpIsRunOnceWhileItIsPendingAndSurvivesTheAgentRestarting(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(in.DatabaseID), "running", phase("running"))
	r.shutdown() // the agent is down when the op is asked for

	op := r.op("backup", string(in.DatabaseID), "", "b1")
	if got, _ := r.st.GetOp(context.Background(), "backup", in.DatabaseID, "b1"); got.State != "pending" {
		t.Fatalf("%+v", got)
	}
	r.start("a1", bins(t))

	if got := r.untilOp("backup", string(in.DatabaseID), "b1", "succeeded"); got.ID != op.ID {
		t.Fatalf("%+v", got)
	}
}

func TestTheLogIsArchivedIntoEachBackupOfARunningDatabaseUntilItIsDeleted(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(in.DatabaseID), "running", phase("running"))
	r.op("backup", string(in.DatabaseID), "", "b1")
	r.untilOp("backup", string(in.DatabaseID), "b1", "succeeded")
	dir := filepath.Join(r.dir, "backups", string(in.DatabaseID), "b1")
	archived := func() int {
		b, _ := os.ReadFile(filepath.Join(dir, "archived"))
		return strings.Count(string(b), "x")
	}

	deadline := time.Now().Add(5 * time.Second)
	for archived() < 3 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	if archived() < 3 {
		t.Fatalf("the log was archived %d times", archived())
	}

	r.op("delete_backup", string(in.DatabaseID), "", "b1")
	r.untilOp("delete_backup", string(in.DatabaseID), "b1", "succeeded")
	time.Sleep(300 * time.Millisecond) // several archive passes

	if exists(dir) {
		t.Fatal("archiving brought a deleted backup back")
	}
}

func TestARestoreToATimeIsPassedOnAndATimeBeforeTheBackupIsRejected(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	src := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(src.DatabaseID), "running", phase("running"))
	r.op("backup", string(src.DatabaseID), "", "b1")
	r.untilOp("backup", string(src.DatabaseID), "b1", "succeeded")

	at := "2026-12-06T09:05:03.250Z"
	dst := ids.New()
	r.op("restore", dst, string(src.DatabaseID), "b1")
	r.untilOp("restore", dst, "b1", "succeeded")
	// ToTime is part of the op, so ask with it set.
	timed, err := r.st.PutOp(context.Background(), store.InstanceOp{ID: ids.New(), Kind: "restore", AgentID: "a1", DatabaseID: ids.NewDatabaseID(),
		SourceDatabaseID: src.DatabaseID, BackupID: "b1", ToTime: at, MqdbVersion: "0.4.2", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	r.untilOp("restore", string(timed.DatabaseID), "b1", "succeeded")

	if b, _ := os.ReadFile(filepath.Join(r.dir, string(timed.DatabaseID), "store.mq-db.to-time")); string(b) != at {
		t.Fatalf("mq-db restore was not given the time: %q", b)
	}

	if exists(filepath.Join(r.dir, dst, "store.mq-db.to-time")) {
		t.Fatal("a restore without a time was given one")
	}

	early, _ := r.st.PutOp(context.Background(), store.InstanceOp{ID: ids.New(), Kind: "restore", AgentID: "a1", DatabaseID: ids.NewDatabaseID(),
		SourceDatabaseID: src.DatabaseID, BackupID: "b1", ToTime: "2000-01-01T00:00:00.000Z", MqdbVersion: "0.4.2", CreatedAt: time.Now()})

	got := r.untilOp("restore", string(early.DatabaseID), "b1", "rejected", "failed", "succeeded")
	if got.State != "rejected" || !strings.Contains(got.Message, "before the backup was taken") {
		t.Fatalf("%+v", got)
	}
}

func TestACompactionVacuumsOnlyADatabaseThatIsStopped(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	id := string(in.DatabaseID)
	r.until(id, "running", phase("running"))

	// Asked while mq-db still runs: refused, and the store is as it was.
	r.op("compact", id, "", "new")

	if op := r.untilOp("compact", id, "new", "failed", "succeeded"); op.State != "failed" || !strings.Contains(op.Message, "still running") {
		t.Fatalf("%+v", op)
	}

	storePath := filepath.Join(r.dir, id, "store.mq-db")
	if b, _ := os.ReadFile(storePath); string(b) == "vacuumed" {
		t.Fatal("compacted a store that was being served")
	}

	// Held stopped, it is compacted.
	if err := r.st.HoldInstance(context.Background(), in.DatabaseID, "compact", time.Now()); err != nil {
		t.Fatal(err)
	}
	r.until(id, "stopped", phase("stopped"))
	r.op("compact", id, "", "new2")

	op := r.untilOp("compact", id, "new2", "failed", "succeeded")
	if op.State != "succeeded" || !strings.Contains(op.Message, "before") {
		t.Fatalf("%+v", op)
	}

	if b, _ := os.ReadFile(storePath); string(b) != "vacuumed" {
		t.Fatalf("the store was not compacted: %q", b)
	}
}

func TestAFailedVacuumIsRetriedNotRemembered(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("stopped", 1, store.DatabaseConfig{})
	id := string(in.DatabaseID)
	r.until(id, "stopped", phase("stopped"))

	if err := os.WriteFile(filepath.Join(r.dir, id, "vacuum-fails"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.op("compact", id, "", "c1")

	op := r.untilOp("compact", id, "c1", "failed", "succeeded")
	if op.State != "failed" || !strings.Contains(op.Message, "simulated vacuum failure") {
		t.Fatalf("%+v", op)
	}

	if exists(filepath.Join(r.dir, id, "compacted-c1")) {
		t.Fatal("a failed compaction left the marker of a finished one")
	}
}

func TestAMeasurementVacuumsACopyAndLeavesTheStoreAlone(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("stopped", 1, store.DatabaseConfig{})
	id := string(in.DatabaseID)
	r.until(id, "stopped", phase("stopped"))

	storePath := filepath.Join(r.dir, id, "store.mq-db")
	if err := os.WriteFile(storePath, []byte("a store with a lot of dead space in it"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.op("measure", id, "", "m1")

	op := r.untilOp("measure", id, "m1", "failed", "succeeded", "rejected")
	// The stub's vacuum leaves 8 bytes ("vacuumed") of the 38.
	if op.State != "succeeded" || op.Bytes != 30 {
		t.Fatalf("%+v", op)
	}

	if b, _ := os.ReadFile(storePath); string(b) != "a store with a lot of dead space in it" {
		t.Fatalf("the store itself was changed: %q", b)
	}

	if exists(filepath.Join(r.dir, id, "measure.mq-db")) {
		t.Fatal("the copy was left behind")
	}
}

func TestAMeasurementOfARunningDatabaseIsRefused(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(in.DatabaseID), "running", phase("running"))
	r.op("measure", string(in.DatabaseID), "", "m1")

	if op := r.untilOp("measure", string(in.DatabaseID), "m1", "failed", "succeeded"); op.State != "failed" || !strings.Contains(op.Message, "running") {
		t.Fatalf("%+v", op)
	}
}

func TestABranchIsMadeAtOnceFromAStoreOnTheHostAndCannotBeBackedUpOrCompacted(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	base := r.put("stopped", 1, store.DatabaseConfig{})
	baseID := string(base.DatabaseID)
	r.until(baseID, "stopped", phase("stopped"))

	branchID := string(ids.New())
	r.op("branch", branchID, baseID, "branch")

	op := r.untilOp("branch", branchID, "branch", "succeeded", "failed", "rejected")
	if op.State != "succeeded" || op.Bytes <= 0 {
		t.Fatalf("%+v", op)
	}

	dir := filepath.Join(r.dir, branchID)
	if b, _ := os.ReadFile(filepath.Join(dir, "cow-base")); strings.TrimSpace(string(b)) != baseID {
		t.Fatalf("the branch does not say what it reads from: %q", b)
	}

	if exists(filepath.Join(dir, "store.mq-db.branching")) {
		t.Fatal("the half-made file was left behind")
	}

	// What shares pages and has no log cannot be backed up, compacted or measured.
	for _, kind := range []store.InstanceOpKind{"backup", "compact", "measure"} {
		r.op(kind, branchID, "", "x-"+string(kind))

		if got := r.untilOp(kind, branchID, "x-"+string(kind), "rejected", "succeeded", "failed"); got.State != "rejected" || !strings.Contains(got.Message, "branch") {
			t.Fatalf("%s of a branch: %+v", kind, got)
		}
	}

	// A branch is not branched again.
	again := string(ids.New())
	r.op("branch", again, branchID, "branch")

	if got := r.untilOp("branch", again, "branch", "rejected", "succeeded", "failed"); got.State != "rejected" || exists(filepath.Join(r.dir, again, "store.mq-db")) {
		t.Fatalf("a branch of a branch: %+v", got)
	}
}

func TestBranchingFromAMissingStoreIsRefused(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	br := string(ids.New())
	r.op("branch", br, string(ids.New()), "branch")

	if op := r.untilOp("branch", br, "branch", "rejected", "succeeded", "failed"); op.State != "rejected" || !strings.Contains(op.Message, "no store") {
		t.Fatalf("%+v", op)
	}
}

func TestADetachedBranchHasItsOwnPagesAndALogAndIsABranchNoMore(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	base := r.put("stopped", 1, store.DatabaseConfig{})
	baseID := string(base.DatabaseID)
	r.until(baseID, "stopped", phase("stopped"))

	branchID := string(ids.New())
	r.op("branch", branchID, baseID, "branch")

	if op := r.untilOp("branch", branchID, "branch", "succeeded", "failed", "rejected"); op.State != "succeeded" {
		t.Fatalf("%+v", op)
	}
	dir := filepath.Join(r.dir, branchID)

	r.op("detach", branchID, "", "d1")

	op := r.untilOp("detach", branchID, "d1", "succeeded", "failed", "rejected")
	if op.State != "succeeded" {
		t.Fatalf("%+v", op)
	}

	if exists(filepath.Join(dir, "cow-base")) {
		t.Fatal("it still says it reads its base's pages")
	}

	if !exists(filepath.Join(dir, "store.mq-db.wal")) {
		t.Fatal("it has no log")
	}

	if b, _ := os.ReadFile(filepath.Join(dir, "store.mq-db")); string(b) != "vacuumed" {
		t.Fatalf("the store was not rewritten: %q", b)
	}

	// Asked again after the report was lost, it is done: nothing is vacuumed twice.
	r.op("detach", branchID, "", "d1-again")

	if got := r.untilOp("detach", branchID, "d1-again", "succeeded", "failed", "rejected"); got.State != "rejected" {
		t.Fatalf("a database that is not a branch: %+v", got)
	}
	// And it can be backed up now.
	r.op("backup", branchID, "", "b1")

	if got := r.untilOp("backup", branchID, "b1", "succeeded", "failed", "rejected"); got.State != "succeeded" {
		t.Fatalf("backup of the detached branch: %+v", got)
	}
}

func TestADatabaseThatIsNotABranchCannotBeDetached(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	in := r.put("stopped", 1, store.DatabaseConfig{})
	id := string(in.DatabaseID)
	r.until(id, "stopped", phase("stopped"))
	r.op("detach", id, "", "d1")

	if op := r.untilOp("detach", id, "d1", "succeeded", "failed", "rejected"); op.State != "rejected" {
		t.Fatalf("%+v", op)
	}
}

// branchOf makes a copy-on-write branch of a stopped database on the host and returns both ids.
func branchOf(t *testing.T, r *rig) (baseID, branchID string) {
	t.Helper()

	base := r.put("stopped", 1, store.DatabaseConfig{})
	baseID = string(base.DatabaseID)
	r.until(baseID, "stopped", phase("stopped"))

	branchID = string(ids.New())
	r.op("branch", branchID, baseID, "branch")

	if op := r.untilOp("branch", branchID, "branch", "succeeded", "failed", "rejected"); op.State != "succeeded" {
		t.Fatalf("branch: %+v", op)
	}

	return baseID, branchID
}

func TestABranchIsMergedOnItsBaseAndTheReportSaysWhat(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	baseID, branchID := branchOf(t, r)

	r.op("merge", branchID, baseID, "m1")

	op := r.untilOp("merge", branchID, "m1", "succeeded", "failed", "rejected")
	if op.State != "succeeded" || !strings.Contains(op.Message, "2 added, 1 changed, 0 deleted, 1 already there") || !strings.Contains(op.Message, "a.md, b.md") {
		t.Fatalf("%+v", op)
	}

	if !exists(filepath.Join(r.dir, baseID, "merged-by-stub")) {
		t.Fatal("mq-db was not run on the base")
	}
	// The branch is still a branch: it keeps reading its base.
	if b, _ := os.ReadFile(filepath.Join(r.dir, branchID, "cow-base")); strings.TrimSpace(string(b)) != baseID {
		t.Fatalf("the branch lost its base: %q", b)
	}

	// A fast-forward is reported as such.
	_ = os.WriteFile(filepath.Join(r.dir, branchID, "fast-forward"), nil, 0o600)
	r.op("merge", branchID, baseID, "m2")

	if op := r.untilOp("merge", branchID, "m2", "succeeded", "failed", "rejected"); op.State != "succeeded" || !strings.Contains(op.Message, "fast-forward: 12 pages") {
		t.Fatalf("%+v", op)
	}
}

func TestAMergeThatConflictsMergesNothingAndNamesThePaths(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	baseID, branchID := branchOf(t, r)
	_ = os.WriteFile(filepath.Join(r.dir, branchID, "merge-conflict"), nil, 0o600)

	r.op("merge", branchID, baseID, "m1")

	op := r.untilOp("merge", branchID, "m1", "succeeded", "failed", "rejected")
	if op.State != "rejected" || !strings.Contains(op.Message, "a.md: changed differently on both sides") || !strings.Contains(op.Message, "b.md: deleted in the base") {
		t.Fatalf("a conflict is rejected with its paths: %+v", op)
	}
}

func TestAMergeNeedsAnMqdbThatCanDoIt(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	baseID, branchID := branchOf(t, r)
	_ = os.WriteFile(filepath.Join(r.dir, branchID, "old-mqdb"), nil, 0o600)
	r.op("merge", branchID, baseID, "m1")

	// An mq-db that does not know --json exits 2 as a conflict does: it must not be taken for one.
	op := r.untilOp("merge", branchID, "m1", "succeeded", "failed", "rejected")
	if op.State != "rejected" || !strings.Contains(op.Message, "no branch merge --json") {
		t.Fatalf("%+v", op)
	}
}

func TestAMergeThatFailsForAnotherReasonIsRetried(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	baseID, branchID := branchOf(t, r)
	_ = os.WriteFile(filepath.Join(r.dir, branchID, "branch-merge-fails"), nil, 0o600)
	r.op("merge", branchID, baseID, "m1")

	if op := r.untilOp("merge", branchID, "m1", "succeeded", "failed", "rejected"); op.State != "failed" || !strings.Contains(op.Message, "simulated failure") {
		t.Fatalf("%+v", op)
	}
}

func TestOnlyABranchOfThatBaseCanBeMergedOrReset(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	baseID, branchID := branchOf(t, r)

	other := r.put("stopped", 1, store.DatabaseConfig{})
	otherID := string(other.DatabaseID)
	r.until(otherID, "stopped", phase("stopped"))

	r.op("merge", branchID, otherID, "wrong-base")
	r.op("merge", baseID, otherID, "not-a-branch")
	r.op("reset", baseID, "", "not-a-branch")

	for _, c := range []struct {
		kind store.InstanceOpKind
		db   string
		key  string
	}{{"merge", branchID, "wrong-base"}, {"merge", baseID, "not-a-branch"}, {"reset", baseID, "not-a-branch"}} {
		if op := r.untilOp(c.kind, c.db, c.key, "succeeded", "failed", "rejected"); op.State != "rejected" {
			t.Fatalf("%s of %s: %+v", c.kind, c.db, op)
		}
	}
}

func TestABranchIsResetToItsBaseOrItsFork(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	_, branchID := branchOf(t, r)
	marker := filepath.Join(r.dir, branchID, "reset-by-stub")

	r.op("reset", branchID, "", "r1")

	if op := r.untilOp("reset", branchID, "r1", "succeeded", "failed", "rejected"); op.State != "succeeded" || !strings.Contains(op.Message, "base's newest commit") {
		t.Fatalf("%+v", op)
	}

	if b, _ := os.ReadFile(marker); strings.Contains(string(b), "--to-fork") {
		t.Fatalf("a plain reset went to the fork: %s", b)
	}

	r.op("reset_fork", branchID, "", "r2")

	if op := r.untilOp("reset_fork", branchID, "r2", "succeeded", "failed", "rejected"); op.State != "succeeded" || !strings.Contains(op.Message, "cut from") {
		t.Fatalf("%+v", op)
	}

	if b, _ := os.ReadFile(marker); !strings.Contains(string(b), "--to-fork") {
		t.Fatalf("a reset to the fork did not say so: %s", b)
	}
}

// An op runs again when its result did not arrive, and undoing twice would take back two merges.
func TestAMergeIsUndoneOncePerOperation(t *testing.T) {
	r := newRig(t, "a1", bins(t))
	baseID, branchID := branchOf(t, r)
	undone := func() int {
		b, _ := os.ReadFile(filepath.Join(r.dir, baseID, "reverted-by-stub"))
		return len(b)
	}
	revert := func(key string) store.InstanceOp {
		r.op("revert_merge", branchID, baseID, key)
		return r.untilOp("revert_merge", branchID, key, "succeeded", "failed", "rejected")
	}

	if op := revert("r1"); op.State != "succeeded" || undone() != 1 {
		t.Fatalf("%+v, undone %d times", op, undone())
	}

	// As if "r2" had already run: it was noted when the base was a generation behind.
	note := filepath.Join(r.dir, branchID, "reverting.json")
	_ = os.WriteFile(note, []byte(`{"key":"r2","generation":1}`), 0o600)

	if op := revert("r2"); op.State != "succeeded" || undone() != 1 {
		t.Fatalf("a repeated op undid again: %+v, undone %d times", op, undone())
	}

	// A merge that published pages cannot be undone, and no earlier one is undone in its place.
	_ = os.WriteFile(filepath.Join(r.dir, branchID, "merged-fast-forward"), nil, 0o600)

	if op := revert("r3"); op.State != "rejected" || undone() != 1 {
		t.Fatalf("%+v, undone %d times", op, undone())
	}
}
