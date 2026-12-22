package sqlstore_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"github.com/harehare/marquire/internal/ids"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/store/sqlstore"
	"github.com/harehare/marquire/internal/store/storetest"
)

func TestSQLite(t *testing.T) {
	storetest.Run(t, func(t *testing.T) store.Store {
		s, err := sqlstore.Open(context.Background(), "sqlite://"+filepath.Join(t.TempDir(), "t.db"))
		if err != nil {
			t.Fatal(err)
		}

		return s
	})
}

// TestPostgres runs the same suite against a real PostgreSQL when MARQUIRE_TEST_PG_URL is set.
// Each case gets its own schema so cases do not share rows.
func TestPostgres(t *testing.T) {
	base := os.Getenv("MARQUIRE_TEST_PG_URL")
	if base == "" {
		t.Skip("MARQUIRE_TEST_PG_URL not set")
	}
	storetest.Run(t, func(t *testing.T) store.Store {
		b := make([]byte, 6)
		_, _ = rand.Read(b)
		schema := "t_" + hex.EncodeToString(b)

		admin, err := sqlstore.Open(context.Background(), base)
		if err != nil {
			t.Fatal(err)
		}

		if err := admin.Exec(context.Background(), "CREATE SCHEMA "+schema); err != nil {
			t.Fatal(err)
		}
		admin.Close()

		sep := "?"
		if containsQuery(base) {
			sep = "&"
		}

		s, err := sqlstore.Open(context.Background(), base+sep+"search_path="+schema)
		if err != nil {
			t.Fatal(err)
		}

		return s
	})
}

// changes: waiters are signalled after a write is committed, and only then.
func changes(t *testing.T, writer, waiter *sqlstore.Store) {
	t.Helper()
	ctx := context.Background()
	signalled := func(ch <-chan struct{}, within time.Duration) bool {
		select {
		case <-ch:
			return true
		case <-time.After(within):
			return false
		}
	}
	run := strconv.FormatInt(time.Now().UnixNano(), 36)
	put := func(s store.Store, id string) error {
		id += "-" + run
		// The PostgreSQL database may be a developer's own: leave no rows behind.
		t.Cleanup(func() { _ = writer.DeleteOp(ctx, store.InstanceBackup, ids.DatabaseID(id), id) })
		_, err := s.PutOp(ctx, store.InstanceOp{ID: id, Kind: store.InstanceBackup, AgentID: "a1", DatabaseID: ids.DatabaseID(id), BackupID: id, CreatedAt: time.Now()})
		return err
	}

	// The first signal of a PostgreSQL listener says that it has started.
	if first := waiter.Changed(); writer != waiter && !signalled(first, 5*time.Second) {
		t.Fatal("the listener did not start")
	}

	ch := waiter.Changed()
	if err := writer.Tx(ctx, func(tx store.Store) error {
		if err := put(tx, "rolled-back"); err != nil {
			return err
		}

		return errors.New("no")
	}); err == nil {
		t.Fatal("the transaction should fail")
	}

	if signalled(ch, 200*time.Millisecond) {
		t.Fatal("signalled for a write that was rolled back")
	}

	if err := writer.Tx(ctx, func(tx store.Store) error {
		if err := put(tx, "committed"); err != nil {
			return err
		}

		if signalled(ch, 200*time.Millisecond) {
			t.Error("signalled before the commit")
		}

		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if !signalled(ch, 5*time.Second) {
		t.Fatal("no signal after the commit")
	}
}

func TestSQLiteSignalsChanges(t *testing.T) {
	s, err := sqlstore.Open(context.Background(), "sqlite://"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	changes(t, s, s)
}

// Two connections stand for two control planes.
func TestPostgresSignalsChangesBetweenProcesses(t *testing.T) {
	base := os.Getenv("MARQUIRE_TEST_PG_URL")
	if base == "" {
		t.Skip("MARQUIRE_TEST_PG_URL not set")
	}
	open := func() *sqlstore.Store {
		s, err := sqlstore.Open(context.Background(), base)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })

		return s
	}

	changes(t, open(), open())
}

func containsQuery(s string) bool {
	for _, c := range s {
		if c == '?' {
			return true
		}
	}

	return false
}

// The application only appends, but a database administrator could edit rows; verification
// must catch that.
func TestAuditLogTamperingIsDetected(t *testing.T) {
	ctx := context.Background()

	s, err := sqlstore.Open(ctx, "sqlite://"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for i := 0; i < 4; i++ {
		if _, err := s.AppendAudit(ctx, store.AuditEvent{At: time.Unix(int64(i), 0), OrgID: "o", Actor: "u", Action: "member.add", Target: "t", Detail: "d"}); err != nil {
			t.Fatal(err)
		}
	}

	verify := func() error {
		all, _ := s.ListAudit(ctx, 0, 100)
		_, err := store.VerifyAudit("", 0, all)

		return err
	}
	if err := verify(); err != nil {
		t.Fatal(err)
	}

	if err := s.Exec(ctx, `UPDATE audit_log SET actor = 'mallory' WHERE seq = 2`); err != nil {
		t.Fatal(err)
	}

	if err := verify(); err == nil {
		t.Fatal("an edited entry went unnoticed")
	}

	if err := s.Exec(ctx, `UPDATE audit_log SET actor = 'u' WHERE seq = 2`); err != nil {
		t.Fatal(err)
	}

	if err := s.Exec(ctx, `DELETE FROM audit_log WHERE seq = 3`); err != nil {
		t.Fatal(err)
	}

	if err := verify(); err == nil {
		t.Fatal("a deleted entry went unnoticed")
	}
}

func TestAReportSignalsOnlyWhatWaitersCanSee(t *testing.T) {
	ctx := context.Background()
	s, err := sqlstore.Open(ctx, "sqlite://"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now()
	id := ids.NewDatabaseID()
	if err := s.PutInstance(ctx, store.Instance{DatabaseID: id, OrgID: ids.NewOrgID(), MqdbVersion: "1", Generation: 1, DataKey: "k", Run: store.RunRunning, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	if err := s.ClaimInstance(ctx, id, "a1"); err != nil {
		t.Fatal(err)
	}

	signals := func(r store.InstanceReport) bool {
		t.Helper()
		changed := s.Changed()
		now = now.Add(time.Second)

		if err := s.ReportInstance(ctx, id, "a1", r, now); err != nil {
			t.Fatal(err)
		}

		select {
		case <-changed:
			return true
		default:
			return false
		}
	}

	running := store.InstanceReport{ObservedGeneration: 1, Phase: store.PhaseRunning, Addr: "h:1"}
	if !signals(running) {
		t.Error("a new phase did not signal")
	}

	if signals(running) {
		t.Error("the same report signalled again")
	}

	if got, err := s.GetInstance(ctx, id); err != nil || got.ReportedAt == nil || !got.ReportedAt.Equal(now.Truncate(time.Microsecond)) {
		t.Errorf("a repeated report must still be recorded: %v %v", got.ReportedAt, err)
	}

	first, later := now, now.Add(time.Minute)
	running.ReplicatedAt = &first
	if !signals(running) {
		t.Error("the first copy did not signal")
	}

	running.ReplicatedAt = &later
	if signals(running) {
		t.Error("a fresher copy signalled")
	}

	running.Message = "cannot move"
	if !signals(running) {
		t.Error("a new message did not signal")
	}

	if err := s.ReportInstance(ctx, id, "a2", running, now); !errors.Is(err, store.ErrConflict) {
		t.Errorf("another agent's report: %v", err)
	}
}
