package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/jobs"
	"github.com/harehare/marquire/internal/provision"
	"github.com/harehare/marquire/internal/store"
	_ "github.com/harehare/marquire/internal/store/sqlstore"
)

var ctx = context.Background()

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type env struct {
	t     *testing.T
	st    store.Store
	prov  *provision.Fake
	clk   *clock
	org   store.Org
	log   *slog.Logger
	cache int
}

func newEnv(t *testing.T) *env {
	t.Helper()

	st, err := store.Open(ctx, "sqlite:"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{t: t, st: st, prov: provision.NewFake(t.TempDir()), clk: &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	u := store.User{ID: ids.New(), Email: "a@example.com", PasswordHash: "h", CreatedAt: e.clk.Now()}
	must(t, st.CreateUser(ctx, u))
	e.org = store.Org{ID: ids.NewOrgID(), Name: "acme", Plan: "free", CreatedAt: e.clk.Now()}
	must(t, st.CreateOrg(ctx, e.org))

	return e
}

func must(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}

func (e *env) worker(owner string) *jobs.Worker {
	w := jobs.NewWorker(e.st, e.prov, owner, e.log)
	w.Now, w.Rand = e.clk.Now, func() float64 { return 0 } // backoff = half of the nominal delay
	w.BackoffBase, w.BackoffMax, w.MaxAttempts = 10*time.Second, 80*time.Second, 4

	return w
}

// database creates a database row in "creating" state and the create operation, as the API does.
func (e *env) database(name string) (store.Database, store.Operation) {
	e.t.Helper()
	now := e.clk.Now()
	d := store.Database{ID: ids.NewDatabaseID(), OrgID: e.org.ID, Name: name, MqdbVersion: "0.4.2", State: "creating", Version: 1, Generation: 1, CreatedAt: now, UpdatedAt: now}
	must(e.t, e.st.CreateDatabase(ctx, d))

	return d, e.op("create_database", d.ID, d.ID.Resource())
}

func (e *env) op(typ string, dbID ids.DatabaseID, resource string) store.Operation {
	e.t.Helper()
	e.clk.Add(time.Millisecond) // distinct creation times give a stable order
	now := e.clk.Now()
	op := store.Operation{ID: ids.New(), OrgID: e.org.ID, Type: store.OperationType(typ), Target: dbID.Resource(), Resource: resource, State: "pending", Step: "queued", CreatedAt: now, UpdatedAt: now}
	must(e.t, e.st.CreateOperation(ctx, op))

	return op
}

func (e *env) get(op store.Operation) store.Operation {
	e.t.Helper()
	o, err := e.st.GetOperation(ctx, e.org.ID, op.ID)
	must(e.t, err)

	return o
}

func (e *env) db(d store.Database) store.Database {
	e.t.Helper()
	got, err := e.st.GetDatabaseAny(ctx, d.ID)
	must(e.t, err)

	return got
}

func (e *env) drain(w *jobs.Worker) int {
	e.t.Helper()
	n := 0

	for {
		did, err := w.RunOnce(ctx)
		must(e.t, err)

		if !did {
			return n
		}
		n++
	}
}

func TestCreateDatabaseBecomesActive(t *testing.T) {
	e := newEnv(t)
	d, op := e.database("docs")
	e.drain(e.worker("w1"))

	got, db := e.get(op), e.db(d)
	if got.State != "succeeded" || got.Progress != 1 || got.FinishedAt == nil || got.Attempt != 1 {
		t.Fatalf("operation: %+v", got)
	}

	if db.State != "active" || db.ObservedGeneration != db.Generation || db.Version != d.Version {
		t.Fatalf("database: %+v", db)
	}

	if !e.prov.Exists(d.ID) || e.prov.Applied(d.ID) != 1 {
		t.Fatal("nothing was provisioned")
	}
}

func TestTransientFailureRetriesWithBackoff(t *testing.T) {
	e := newEnv(t)
	d, op := e.database("docs")
	e.prov.Inject("Ensure", errors.New("connection reset"), errors.New("connection reset"))
	w := e.worker("w1")

	if did, _ := w.RunOnce(ctx); !did {
		t.Fatal("nothing ran")
	}

	got := e.get(op)
	if got.State != "pending" || got.Attempt != 1 || !got.NextRunAt.Equal(e.clk.Now().Add(5*time.Second)) || got.Step != "provision" {
		t.Fatalf("after first failure: %+v", got)
	}

	if string(got.Error) == "" || e.db(d).State != "creating" {
		t.Fatalf("error not recorded or database state moved: %s %s", got.Error, e.db(d).State)
	}

	if e.drain(w) != 0 {
		t.Fatal("retried before the backoff elapsed")
	}
	e.clk.Add(5 * time.Second)
	w.RunOnce(ctx) // second failure; the delay doubles: base*2 = 20s, jitter-free half = 10s

	if got = e.get(op); got.Attempt != 2 || !got.NextRunAt.Equal(e.clk.Now().Add(10*time.Second)) {
		t.Fatalf("after second failure: %+v", got)
	}
	e.clk.Add(10 * time.Second)
	e.drain(w)

	got = e.get(op)
	if got.State != "succeeded" || got.Attempt != 3 || e.db(d).State != "active" {
		t.Fatalf("final: %+v / %s", got, e.db(d).State)
	}

	if e.prov.Calls("Ensure") != 3 {
		t.Fatalf("Ensure ran %d times", e.prov.Calls("Ensure"))
	}
}

func TestPermanentFailureCompensates(t *testing.T) {
	e := newEnv(t)
	d, op := e.database("docs")
	// Ensure works, then verification fails for good: the provisioned resource must be destroyed.
	e.prov.Inject("Ready", fmt.Errorf("image missing: %w", provision.ErrPermanent))
	e.drain(e.worker("w1"))

	got := e.get(op)
	if got.State != "failed" || got.Attempt != 1 || got.FinishedAt == nil {
		t.Fatalf("operation: %+v", got)
	}

	if want := `"detail":"image missing: permanent failure"`; !contains(string(got.Error), want) || !contains(string(got.Error), `"step":"activate"`) {
		t.Fatalf("error = %s", got.Error)
	}

	if e.db(d).State != "failed" {
		t.Fatalf("database state = %s", e.db(d).State)
	}

	if e.prov.Exists(d.ID) || e.prov.Calls("Destroy") != 1 {
		t.Fatal("the half-created database was not cleaned up")
	}
}

func TestRetriesAreExhaustedThenCompensated(t *testing.T) {
	e := newEnv(t)

	d, op := e.database("docs")
	for i := 0; i < 10; i++ {
		e.prov.Inject("Ready", errors.New("not ready"))
	}

	w := e.worker("w1")
	for i := 0; i < 20 && e.get(op).State != "failed"; i++ {
		e.drain(w)
		e.clk.Add(time.Minute)
	}

	got := e.get(op)
	if got.State != "failed" || got.Attempt != 4 {
		t.Fatalf("operation: %+v", got)
	}

	if e.prov.Calls("Ready") != 4 || e.prov.Exists(d.ID) || e.db(d).State != "failed" {
		t.Fatalf("ready=%d exists=%v state=%s", e.prov.Calls("Ready"), e.prov.Exists(d.ID), e.db(d).State)
	}
}

func TestUndoFailureIsRetriedThenReportedAsLeak(t *testing.T) {
	e := newEnv(t)
	d, op := e.database("docs")
	e.prov.Inject("Ready", fmt.Errorf("bad: %w", provision.ErrPermanent))

	for i := 0; i < 20; i++ {
		e.prov.Inject("Destroy", errors.New("provider down"))
	}

	w := e.worker("w1")
	for i := 0; i < 30 && e.get(op).State != "failed"; i++ {
		e.drain(w)
		e.clk.Add(time.Minute)
	}

	got := e.get(op)
	if got.State != "failed" || !contains(string(got.Error), "cleanup_failed") || !contains(string(got.Error), "provider down") {
		t.Fatalf("operation: %+v %s", got, got.Error)
	}

	if got.Attempt != 8 { // twice MaxAttempts
		t.Fatalf("attempts = %d", got.Attempt)
	}

	if e.db(d).State != "failed" || !e.prov.Exists(d.ID) {
		t.Fatal("expected a failed database with the leaked resource still visible")
	}
}

// noStatus is a store that cannot record that a database failed.
type noStatus struct{ store.Store }

func (noStatus) SetDatabaseStatus(context.Context, ids.DatabaseID, store.DatabaseState, *int64, *time.Time, time.Time) error {
	return errors.New("status write refused")
}

func TestOnFailIsRetriedOnlySoOften(t *testing.T) {
	e := newEnv(t)
	_, op := e.database("docs")
	e.prov.Inject("Ensure", fmt.Errorf("bad spec: %w", provision.ErrPermanent))
	w := e.worker("w1")
	w.Store = noStatus{e.st}

	for i := 0; i < 20 && e.get(op).State != "failed"; i++ {
		e.drain(w)
		e.clk.Add(time.Hour)
	}

	got := e.get(op)
	if got.State != "failed" || !contains(string(got.Error), "on_fail_failed") || !contains(string(got.Error), "bad spec") {
		t.Fatalf("operation: %+v %s", got, got.Error)
	}

	if got.Attempt != 12 { // three times MaxAttempts
		t.Fatalf("attempt: %d", got.Attempt)
	}
}

func TestCrashResumesFromTheCheckpoint(t *testing.T) {
	e := newEnv(t)
	d, op := e.database("docs")

	// Worker A runs step 0 ("provision"), checkpoints step 1, and dies before running it.
	a, err := e.st.ClaimOperation(ctx, "A", e.clk.Now(), 30*time.Second)
	must(t, err)
	must(t, e.prov.Ensure(ctx, provision.Spec{ID: d.ID, Generation: 1}))
	must(t, e.st.CheckpointOperation(ctx, a.ID, a.LeaseEpoch, store.Checkpoint{Phase: "forward", StepIndex: 1, Step: "activate", At: e.clk.Now()}))

	w := e.worker("B")
	if e.drain(w) != 0 {
		t.Fatal("took over a live lease")
	}
	e.clk.Add(time.Minute)
	e.drain(w)

	got := e.get(op)
	if got.State != "succeeded" || got.Attempt != 2 || got.LeaseOwner != "" {
		t.Fatalf("operation: %+v", got)
	}

	if e.prov.Calls("Ensure") != 1 {
		t.Fatalf("a finished step ran again: Ensure x%d", e.prov.Calls("Ensure"))
	}

	if e.db(d).State != "active" {
		t.Fatalf("state = %s", e.db(d).State)
	}
	// The dead worker wakes up and tries to write: it is fenced out.
	if err := e.st.FinishOperation(ctx, a.ID, a.LeaseEpoch, "failed", nil, e.clk.Now()); !errors.Is(err, store.ErrLeaseLost) {
		t.Fatalf("zombie finish: %v", err)
	}

	if e.get(op).State != "succeeded" {
		t.Fatal("zombie overwrote the result")
	}
}

func TestCrashDuringCompensationResumes(t *testing.T) {
	e := newEnv(t)
	d, op := e.database("docs")
	must(t, e.prov.Ensure(ctx, provision.Spec{ID: d.ID, Generation: 1}))
	a, _ := e.st.ClaimOperation(ctx, "A", e.clk.Now(), 30*time.Second)
	must(t, e.st.CheckpointOperation(ctx, a.ID, a.LeaseEpoch, store.Checkpoint{Phase: "compensate", StepIndex: 1, Step: "undo:activate", At: e.clk.Now(),
		Error: []byte(`{"step":"verify","attempt":1,"detail":"boom"}`)}))
	e.clk.Add(time.Minute)
	e.drain(e.worker("B"))

	got := e.get(op)
	if got.State != "failed" || !contains(string(got.Error), "boom") || e.prov.Exists(d.ID) || e.db(d).State != "failed" {
		t.Fatalf("operation %+v exists=%v db=%s", got, e.prov.Exists(d.ID), e.db(d).State)
	}
}

type slowProvisioner struct {
	provision.Provisioner
	release chan struct{}
	started chan struct{}
}

func (s *slowProvisioner) Ensure(ctx context.Context, sp provision.Spec) error {
	close(s.started)

	select {
	case <-s.release:
	case <-ctx.Done():
		return ctx.Err()
	}

	return s.Provisioner.Ensure(ctx, sp)
}

func TestHeartbeatKeepsALongStepOwned(t *testing.T) {
	e := newEnv(t)
	_, op := e.database("docs")
	sp := &slowProvisioner{Provisioner: e.prov, release: make(chan struct{}), started: make(chan struct{})}
	w := jobs.NewWorker(e.st, sp, "w1", e.log) // real clock
	w.Lease = 150 * time.Millisecond
	done := make(chan struct{})

	go func() { w.RunOnce(ctx); close(done) }()
	<-sp.started
	time.Sleep(500 * time.Millisecond) // more than three lease periods

	if _, err := e.st.ClaimOperation(ctx, "thief", time.Now(), w.Lease); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the lease expired during a long step: %v", err)
	}
	close(sp.release)
	<-done

	if got := e.get(op); got.State != "succeeded" || got.Attempt != 1 {
		t.Fatalf("operation: %+v", got)
	}
}

func TestConcurrentWorkersRunEachOperationOnce(t *testing.T) {
	e := newEnv(t)
	const n = 20
	var dbs []store.Database

	for i := 0; i < n; i++ {
		d, _ := e.database(fmt.Sprintf("db%02d", i))
		dbs = append(dbs, d)
	}

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()

			w := e.worker(fmt.Sprintf("w%d", i))
			for {
				did, err := w.RunOnce(ctx)
				if err != nil {
					t.Error(err)
					return
				}

				if !did {
					return
				}
			}
		}(i)
	}
	wg.Wait()

	if e.prov.Calls("Ensure") != n {
		t.Fatalf("Ensure ran %d times for %d databases", e.prov.Calls("Ensure"), n)
	}

	for _, d := range dbs {
		if e.db(d).State != "active" {
			t.Fatalf("%s is %s", d.Name, e.db(d).State)
		}
	}
}

func TestOperationsOnOneDatabaseRunInOrderAndDeleteFreesTheName(t *testing.T) {
	e := newEnv(t)
	d, create := e.database("docs")
	e.drain(e.worker("w"))
	e.clk.Add(time.Second)
	// The user renames-and-resizes, then deletes, before anything has run.
	upd := e.op("update_database", d.ID, d.ID.Resource())
	must(t, e.st.UpdateDatabase(ctx, func() store.Database { x := e.db(d); x.Version++; x.Generation++; return x }()))
	del := e.op("delete_database", d.ID, d.ID.Resource())
	must(t, e.st.SetDatabaseStatus(ctx, d.ID, "deleting", nil, nil, e.clk.Now()))

	// Two workers: the delete must still wait for the update.
	w1, w2 := e.worker("w1"), e.worker("w2")
	if did, _ := w1.RunOnce(ctx); !did || e.get(upd).State != "succeeded" {
		t.Fatalf("update: %+v", e.get(upd))
	}

	if did, _ := w2.RunOnce(ctx); !did || e.get(del).State != "succeeded" {
		t.Fatalf("delete: %+v", e.get(del))
	}

	if e.get(create).State != "succeeded" || e.prov.Exists(d.ID) {
		t.Fatal("resource not removed")
	}

	if _, err := e.st.GetDatabase(ctx, e.org.ID, d.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted database is still visible: %v", err)
	}
	// The name is free again.
	nd, _ := e.database("docs")
	if nd.ID == d.ID {
		t.Fatal("unexpected id reuse")
	}
	// Deleting twice is harmless.
	again := e.op("delete_database", d.ID, d.ID.Resource())
	e.drain(e.worker("w"))

	if e.get(again).State != "succeeded" {
		t.Fatalf("second delete: %+v", e.get(again))
	}
}

func TestReconcilerAppliesDriftAndRetriesAfterCooldown(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	w := e.worker("w")
	e.drain(w)
	r := jobs.NewReconciler(e.st, e.log)
	r.Now, r.Cooldown = e.clk.Now, time.Minute

	if n, err := r.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("in-sync database scheduled work: %d %v", n, err)
	}
	// The user changes the spec; the API would also create an operation. Here it does not,
	// as if the request was lost after the write.
	x := e.db(d)
	x.Version++
	x.Generation++
	must(t, e.st.UpdateDatabase(ctx, x))
	e.prov.Inject("Ensure", errors.New("provider down"), errors.New("provider down"), errors.New("provider down"), errors.New("provider down"))

	if n, _ := r.RunOnce(ctx); n != 1 {
		t.Fatalf("drift not scheduled: %d", n)
	}

	if n, _ := r.RunOnce(ctx); n != 0 {
		t.Fatalf("scheduled twice while one is pending: %d", n)
	}

	for i := 0; i < 10; i++ { // let it fail through its retries
		e.drain(w)
		e.clk.Add(30 * time.Second)
	}

	if db := e.db(d); db.ObservedGeneration != 1 || db.State != "active" {
		t.Fatalf("database changed despite the failed apply: %+v", db)
	}
	// Failed operation + cooldown: do not hammer. A fresh failure within the cooldown blocks.
	if n, _ := r.RunOnce(ctx); n != 1 {
		t.Fatalf("expected a retry once the cooldown passed: %d", n)
	}
	e.drain(w)

	if db := e.db(d); db.ObservedGeneration != 2 {
		t.Fatalf("drift not repaired: %+v", db)
	}

	if n, _ := r.RunOnce(ctx); n != 0 {
		t.Fatalf("converged database scheduled work: %d", n)
	}
}

func TestReconcilerFinishesAnAbandonedDelete(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	e.drain(e.worker("w"))
	must(t, e.st.SetDatabaseStatus(ctx, d.ID, "deleting", nil, nil, e.clk.Now())) // delete requested, operation lost
	r := jobs.NewReconciler(e.st, e.log)

	r.Now = e.clk.Now
	if n, _ := r.RunOnce(ctx); n != 1 {
		t.Fatalf("scheduled %d", n)
	}
	e.drain(e.worker("w"))

	if e.prov.Exists(d.ID) || e.db(d).DeletedAt == nil {
		t.Fatal("delete not completed")
	}

	if n, _ := r.RunOnce(ctx); n != 0 {
		t.Fatalf("deleted database scheduled work: %d", n)
	}
}

type bumpOnEnsure struct {
	provision.Provisioner
	bump func()
}

func (b *bumpOnEnsure) Ensure(ctx context.Context, s provision.Spec) error {
	err := b.Provisioner.Ensure(ctx, s)
	b.bump()

	return err
}

func TestChangeDuringApplyIsNotMarkedObserved(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	e.drain(e.worker("w"))
	upd := e.op("update_database", d.ID, d.ID.Resource())
	x := e.db(d)
	x.Version++
	x.Generation++
	must(t, e.st.UpdateDatabase(ctx, x))
	racing := &bumpOnEnsure{Provisioner: e.prov, bump: func() { // the user edits while we apply generation 2
		y := e.db(d)
		y.Version++
		y.Generation++
		must(t, e.st.UpdateDatabase(ctx, y))
	}}
	w := e.worker("w")
	w.Prov = racing
	e.drain(w)

	if e.get(upd).State != "succeeded" {
		t.Fatal("update failed")
	}

	if db := e.db(d); db.Generation != 3 || db.ObservedGeneration != 2 {
		t.Fatalf("observed must be the applied generation (2), not the latest (3): %+v", db)
	}
	r := jobs.NewReconciler(e.st, e.log)

	r.Now = e.clk.Now
	if n, _ := r.RunOnce(ctx); n != 1 {
		t.Fatalf("the missed change was not rescheduled: %d", n)
	}
}

func TestBackupSucceedsAndFailureIsRecorded(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	w := e.worker("w")
	e.drain(w)
	mk := func() (store.Backup, store.Operation) {
		b := store.Backup{ID: ids.New(), OrgID: e.org.ID, DatabaseID: d.ID, Kind: "manual", State: "pending", CreatedAt: e.clk.Now()}
		must(t, e.st.CreateBackup(ctx, b))

		return b, e.op("create_backup", d.ID, "backups/"+b.ID)
	}
	b1, op1 := mk()
	e.drain(w)

	got, _ := e.st.GetBackup(ctx, e.org.ID, b1.ID)
	if e.get(op1).State != "succeeded" || got.State != "available" || got.Bytes == 0 || !e.prov.HasBackup(d.ID, b1.ID) {
		t.Fatalf("backup: %+v op %+v", got, e.get(op1))
	}
	b2, op2 := mk()
	e.prov.Inject("Backup", fmt.Errorf("disk full: %w", provision.ErrPermanent))
	e.drain(w)

	got, _ = e.st.GetBackup(ctx, e.org.ID, b2.ID)
	if e.get(op2).State != "failed" || got.State != "failed" || e.prov.HasBackup(d.ID, b2.ID) {
		t.Fatalf("failed backup: %+v op %+v", got, e.get(op2))
	}

	if e.db(d).State != "active" {
		t.Fatal("a failed backup must not affect the database")
	}
}

func TestUnknownOperationTypeFailsInsteadOfLoopingForever(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	e.drain(e.worker("w"))
	op := e.op("teleport", d.ID, d.ID.Resource())
	e.drain(e.worker("w"))

	if got := e.get(op); got.State != "failed" || !contains(string(got.Error), "teleport") {
		t.Fatalf("%+v", got)
	}
}

func TestBackoffGrowsAndIsCapped(t *testing.T) {
	w := jobs.NewWorker(nil, nil, "w", slog.Default())
	w.BackoffBase, w.BackoffMax = time.Second, 10*time.Second
	w.Rand = func() float64 { return 0 }

	want := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	for i, d := range want {
		if got := w.Backoff(i + 1); got != d {
			t.Errorf("attempt %d: %v, want %v", i+1, got, d)
		}
	}

	w.Rand = func() float64 { return 0.999999 }
	if got := w.Backoff(20); got < 9*time.Second || got > 10*time.Second {
		t.Errorf("full jitter at the cap: %v", got)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}

	return -1
}

func TestDeletingADatabaseRemovesItsBackups(t *testing.T) {
	e := newEnv(t)
	d, _ := e.database("docs")
	keep, _ := e.database("other")
	w := e.worker("w")
	e.drain(w)

	for _, b := range []store.Backup{{ID: ids.New(), DatabaseID: d.ID}, {ID: ids.New(), DatabaseID: d.ID}, {ID: ids.New(), DatabaseID: keep.ID}} {
		b.OrgID, b.Kind, b.State, b.CreatedAt = e.org.ID, "manual", "available", e.clk.Now()
		must(t, e.st.CreateBackup(ctx, b))
	}
	e.op("delete_database", d.ID, d.ID.Resource())
	must(t, e.st.SetDatabaseStatus(ctx, d.ID, "deleting", nil, nil, e.clk.Now()))
	e.drain(w)
	e.clk.Add(time.Second)
	e.drain(w) // the removals the deletion queued

	if n, err := e.st.CountBackups(ctx, e.org.ID, d.ID); err != nil || n != 0 {
		t.Fatalf("backups left: %d %v", n, err)
	}

	if n, err := e.st.CountBackups(ctx, e.org.ID, keep.ID); err != nil || n != 1 {
		t.Fatalf("another database's backups: %d %v", n, err)
	}

	if got := e.prov.Calls("DeleteBackup"); got != 2 {
		t.Fatalf("removed %d artifacts, want 2", got)
	}
}
