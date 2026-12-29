package sqlstore

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// A report is one write: its phase must not be visible without the reading sent with it.
func TestAReportIsWrittenWhole(t *testing.T) {
	ctx := context.Background()

	s, err := Open(ctx, "sqlite:"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now()
	in := store.Instance{DatabaseID: ids.NewDatabaseID(), OrgID: ids.NewOrgID(), MqdbVersion: "0.4.2", Run: store.RunStopped, CreatedAt: now, UpdatedAt: now}
	if err := s.PutInstance(ctx, in); err != nil {
		t.Fatal(err)
	}

	if err := s.ClaimInstance(ctx, in.DatabaseID, "a1"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.db.ExecContext(ctx, `DROP TABLE db_metrics`); err != nil { // the last write fails
		t.Fatal(err)
	}

	err = s.ReportInstance(ctx, in.DatabaseID, "a1", store.InstanceReport{Phase: store.PhaseStopped, Measure: &store.Measure{StoreBytes: 1}}, now)
	if err == nil {
		t.Fatal("want an error")
	}

	got, err := s.GetInstance(ctx, in.DatabaseID)
	if err != nil {
		t.Fatal(err)
	}

	if got.Phase != "" || got.StoreBytes != nil {
		t.Fatalf("half written: phase %q, size %v", got.Phase, got.StoreBytes)
	}
}
