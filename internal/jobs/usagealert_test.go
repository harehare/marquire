package jobs_test

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/jobs"
	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/store"
	_ "github.com/harehare/marquire/internal/store/sqlstore"
)

func TestUsageAlerts(t *testing.T) {
	ctx := context.Background()

	st, err := store.Open(ctx, "sqlite:"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t0 := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

	org := store.Org{ID: ids.NewOrgID(), Name: "acme", Plan: "free", CreatedAt: t0} // free: 10,000 queries
	for i, e := range []struct {
		email string
		role  store.Role
	}{{"owner@example.com", store.RoleOwner}, {"admin@example.com", store.RoleAdmin}, {"member@example.com", store.RoleMember}} {
		u := store.User{ID: ids.New(), Email: e.email, PasswordHash: "x", CreatedAt: t0}
		if err := st.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}

		if i == 0 {
			if err := st.CreateOrg(ctx, org); err != nil {
				t.Fatal(err)
			}
		}

		if err := st.CreateMembership(ctx, store.Membership{OrgID: org.ID, UserID: u.ID, Role: e.role, CreatedAt: t0}); err != nil {
			t.Fatal(err)
		}
	}

	db := store.Database{ID: ids.NewDatabaseID(), OrgID: org.ID, Name: "docs", MqdbVersion: "0.4.2", State: "creating", Version: 1, Generation: 1, CreatedAt: t0, UpdatedAt: t0}
	if err := st.CreateDatabase(ctx, db); err != nil {
		t.Fatal(err)
	}
	rec := &mail.Recorder{}
	now := t0
	a := &jobs.UsageAlerter{Store: st, Mailer: rec, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now }}
	use := func(day string, n int64) {
		if err := st.AddUsage(ctx, []store.UsageRow{{OrgID: org.ID, DatabaseID: db.ID, Day: day, Queries: n}}); err != nil {
			t.Fatal(err)
		}

		if err := a.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}

	use("2026-03-05", 7000) // 70%

	if n := len(rec.Messages()); n != 0 {
		t.Fatalf("mailed below the threshold: %d", n)
	}
	use("2026-03-06", 1500) // 85%

	msgs := rec.Messages()
	if len(msgs) != 2 || !strings.Contains(msgs[0].Subject, "85%") && !strings.Contains(msgs[0].Subject, "80%") {
		t.Fatalf("want one mail each for the owner and the admin: %+v", msgs)
	}

	for _, m := range msgs {
		if m.To == "member@example.com" {
			t.Fatal("a plain member was mailed")
		}
	}
	use("2026-03-07", 100) // still under 100%: nothing new

	if n := len(rec.Messages()); n != 2 {
		t.Fatalf("repeated 80%% warning: %d", n)
	}
	use("2026-03-08", 2000) // 106%

	if n := len(rec.Messages()); n != 4 || !strings.Contains(rec.Messages()[3].Subject, "100%") {
		t.Fatalf("%+v", rec.Messages())
	}
	use("2026-03-09", 500)

	if n := len(rec.Messages()); n != 4 {
		t.Fatalf("repeated 100%% warning: %d", n)
	}
	// A new month starts fresh.
	now = time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)
	use("2026-04-01", 9000)

	if n := len(rec.Messages()); n != 6 {
		t.Fatalf("a new month should warn again: %d", n)
	}
}
