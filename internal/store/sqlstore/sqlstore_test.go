package sqlstore_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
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
