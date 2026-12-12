package storetest

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/store"
)

func backupCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"backup policy is upserted, scoped to its org, and listed only while enabled and the database exists": func(t *testing.T, s store.Store) {
			o1, _ := newOrg(t, s, "one")
			o2, _ := newOrg(t, s, "two")
			d1 := newDatabase(t, s, o1.ID, "a", base)
			d2 := newDatabase(t, s, o1.ID, "b", base)

			_, err := s.GetBackupPolicy(ctx, o1.ID, d1.ID)
			is(t, err, store.ErrNotFound)

			p := store.BackupPolicy{DatabaseID: d1.ID, OrgID: o1.ID, Enabled: true, IntervalSeconds: 3600, Retain: 7, UpdatedAt: base}
			if err := s.SetBackupPolicy(ctx, p); err != nil {
				t.Fatal(err)
			}

			p.IntervalSeconds, p.Retain, p.UpdatedAt = 7200, 3, base.Add(time.Hour)
			if err := s.SetBackupPolicy(ctx, p); err != nil {
				t.Fatal(err)
			}

			got, err := s.GetBackupPolicy(ctx, o1.ID, d1.ID)
			if err != nil || got.IntervalSeconds != 7200 || got.Retain != 3 || !got.Enabled || !got.UpdatedAt.Equal(base.Add(time.Hour)) {
				t.Fatalf("%+v %v", got, err)
			}

			if _, err := s.GetBackupPolicy(ctx, o2.ID, d1.ID); err == nil {
				t.Fatal("another org read the policy")
			}

			if err := s.SetBackupPolicy(ctx, store.BackupPolicy{DatabaseID: d2.ID, OrgID: o1.ID, Enabled: false, IntervalSeconds: 60, Retain: 1, UpdatedAt: base}); err != nil {
				t.Fatal(err)
			}

			list, err := s.ListBackupPolicies(ctx)
			if err != nil || len(list) != 1 || list[0].DatabaseID != d1.ID {
				t.Fatalf("a disabled policy was listed: %+v %v", list, err)
			}
			// A deleted database drops out.
			at := base.Add(2 * time.Hour)
			if err := s.SetDatabaseStatus(ctx, d1.ID, "deleting", nil, &at, at); err != nil {
				t.Fatal(err)
			}

			if list, _ = s.ListBackupPolicies(ctx); len(list) != 0 {
				t.Fatalf("a deleted database's policy was listed: %+v", list)
			}
		},
		"maintenance window is upserted, scoped to its org and removable": func(t *testing.T, s store.Store) {
			o1, _ := newOrg(t, s, "one")
			o2, _ := newOrg(t, s, "two")
			_, err := s.GetMaintenanceWindow(ctx, o1.ID)
			is(t, err, store.ErrNotFound)

			w := store.MaintenanceWindow{OrgID: o1.ID, Days: 0b0100010, StartMinute: 120, DurationMinutes: 60, UpdatedAt: base}
			if err := s.SetMaintenanceWindow(ctx, w); err != nil {
				t.Fatal(err)
			}

			w.StartMinute = 180
			if err := s.SetMaintenanceWindow(ctx, w); err != nil {
				t.Fatal(err)
			}

			got, err := s.GetMaintenanceWindow(ctx, o1.ID)
			if err != nil || got.StartMinute != 180 || got.Days != 0b0100010 || got.DurationMinutes != 60 {
				t.Fatalf("%+v %v", got, err)
			}
			_, err = s.GetMaintenanceWindow(ctx, o2.ID)
			is(t, err, store.ErrNotFound)
			is(t, s.DeleteMaintenanceWindow(ctx, o2.ID), store.ErrNotFound)

			if err := s.DeleteMaintenanceWindow(ctx, o1.ID); err != nil {
				t.Fatal(err)
			}
			_, err = s.GetMaintenanceWindow(ctx, o1.ID)
			is(t, err, store.ErrNotFound)
		},
		"a restored database remembers its source": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "one")
			src := newDatabase(t, s, o.ID, "src", base)

			d := store.Database{ID: "01900000-0000-7000-8000-000000000001", OrgID: o.ID, Name: "copy", MqdbVersion: "0.4.2", State: "creating",
				Version: 1, Generation: 1, RestoredFromDatabase: src.ID, RestoredFromBackup: "b1", RestoredToTime: "2026-01-01T00:00:03.250Z", CreatedAt: base, UpdatedAt: base}
			if err := s.CreateDatabase(ctx, d); err != nil {
				t.Fatal(err)
			}

			got, err := s.GetDatabase(ctx, o.ID, d.ID)
			if err != nil || got.RestoredFromDatabase != src.ID || got.RestoredFromBackup != "b1" || got.RestoredToTime != "2026-01-01T00:00:03.250Z" {
				t.Fatalf("%+v %v", got, err)
			}

			if plain, _ := s.GetDatabase(ctx, o.ID, src.ID); plain.RestoredFromDatabase != "" {
				t.Fatalf("a normal database claims a source: %+v", plain)
			}
		},
	}
}
