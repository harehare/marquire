package storetest

import (
	"fmt"
	"testing"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func usageCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"storage used is the measured stores and the backups of one organization": func(t *testing.T, s store.Store) {
			o1, _ := newOrg(t, s, "one")
			o2, _ := newOrg(t, s, "two")
			used := func(org ids.OrgID, want int64) {
				t.Helper()

				if n, err := s.StorageUsed(ctx, org); err != nil || n != want {
					t.Fatalf("used = %d, %v; want %d", n, err, want)
				}
			}
			used(o1.ID, 0)
			// keep adds a database of the given size (none if negative) with one backup.
			keep := func(org ids.OrgID, name string, size, backup int64) string {
				t.Helper()

				d := newDatabase(t, s, org, name, base)
				in := store.Instance{DatabaseID: d.ID, OrgID: org, MqdbVersion: "0.4.2", Generation: 1, DataKey: "sealed", Run: "running", CreatedAt: base, UpdatedAt: base}
				if err := s.PutInstance(ctx, in); err != nil {
					t.Fatal(err)
				}

				if err := s.ClaimInstance(ctx, d.ID, "a1"); err != nil {
					t.Fatal(err)
				}

				if size >= 0 {
					r := store.InstanceReport{Phase: "running", Addr: "x:1", ObservedGeneration: 1, Measure: &store.Measure{StoreBytes: size, Documents: 1}}
					if err := s.ReportInstance(ctx, d.ID, "a1", r, base); err != nil {
						t.Fatal(err)
					}
				}
				b := store.Backup{ID: ids.New(), OrgID: org, DatabaseID: d.ID, Kind: "manual", State: "available", Bytes: backup, CreatedAt: base}
				if err := s.CreateBackup(ctx, b); err != nil {
					t.Fatal(err)
				}

				return string(d.ID)
			}
			keep(o1.ID, "measured", 5<<30, 10)
			keep(o1.ID, "unmeasured", -1, 20)
			gone := keep(o1.ID, "gone", 1000, 0)
			keep(o2.ID, "other", 7, 8)

			if err := s.SetInstanceRun(ctx, ids.DatabaseID(gone), "absent", base); err != nil {
				t.Fatal(err)
			}
			used(o1.ID, 5<<30+30)
			used(o2.ID, 15)
		},
		"usage is added to, not replaced, and listed by range and organization": func(t *testing.T, s store.Store) {
			o1, _ := newOrg(t, s, "one")
			o2, _ := newOrg(t, s, "two")
			d1 := newDatabase(t, s, o1.ID, "a", base)
			d2 := newDatabase(t, s, o2.ID, "b", base)
			add := func(o, d, day string, q, e, b, r int64) {
				t.Helper()

				if err := s.AddUsage(ctx, []store.UsageRow{{OrgID: ids.OrgID(o), DatabaseID: ids.DatabaseID(d), Day: day, Queries: q, Errors: e, BytesOut: b, RunningSeconds: r}}); err != nil {
					t.Fatal(err)
				}
			}
			add(string(o1.ID), string(d1.ID), "2026-01-31", 5, 1, 100, 60)
			add(string(o1.ID), string(d1.ID), "2026-01-31", 3, 0, 50, 30)
			add(string(o1.ID), string(d1.ID), "2026-02-01", 7, 2, 10, 0)
			add(string(o2.ID), string(d2.ID), "2026-01-31", 99, 0, 0, 0)

			for _, c := range []int64{2, 1} { // cold starts are added up like the rest
				if err := s.AddUsage(ctx, []store.UsageRow{{OrgID: o1.ID, DatabaseID: d1.ID, Day: "2026-01-31", ColdStarts: c}}); err != nil {
					t.Fatal(err)
				}
			}

			rows, err := s.ListUsage(ctx, o1.ID, "2026-01-01", "2026-01-31")
			if err != nil || len(rows) != 1 || rows[0].ColdStarts != 3 || rows[0].Queries != 8 || rows[0].Errors != 1 || rows[0].BytesOut != 150 || rows[0].RunningSeconds != 90 {
				t.Fatalf("%+v %v", rows, err)
			}

			rows, _ = s.ListUsage(ctx, o1.ID, "2026-01-01", "2026-02-28")
			if len(rows) != 2 || rows[0].Day != "2026-01-31" || rows[1].Day != "2026-02-01" {
				t.Fatalf("not ordered by day: %+v", rows)
			}

			if n, err := s.CountQueries(ctx, o1.ID, "2026-01-01", "2026-01-31"); err != nil || n != 8 {
				t.Fatalf("january: %d %v", n, err)
			}

			if n, _ := s.CountQueries(ctx, o1.ID, "2026-02-01", "2026-02-28"); n != 7 {
				t.Fatalf("february: %d", n)
			}

			if n, _ := s.CountQueries(ctx, o2.ID, "2026-02-01", "2026-02-28"); n != 0 {
				t.Fatalf("an empty range must be 0, got %d", n)
			}

			if rows, _ := s.ListUsage(ctx, o2.ID, "2026-01-01", "2026-12-31"); len(rows) != 1 || rows[0].Queries != 99 {
				t.Fatalf("organizations leak into each other: %+v", rows)
			}
		},
		// The gateway keeps a batch that failed and sends all of it again, so a batch that is
		// written in part would count those rows twice.
		"a batch of usage is written whole or not at all": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "one")
			d := newDatabase(t, s, o.ID, "a", base)
			good := store.UsageRow{OrgID: o.ID, DatabaseID: d.ID, Day: "2026-01-31", Queries: 5}

			bad := store.UsageRow{OrgID: o.ID, DatabaseID: "no-such-database", Day: "2026-01-31", Queries: 1}
			if err := s.AddUsage(ctx, []store.UsageRow{good, bad}); err == nil {
				t.Fatal("a row for a database that does not exist was accepted")
			}

			if n, err := s.CountQueries(ctx, o.ID, "2026-01-01", "2026-01-31"); err != nil || n != 0 {
				t.Fatalf("part of the failed batch was kept: %d %v", n, err)
			}
		},
		"running instances are those running and serving": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "one")
			for i, c := range []struct {
				run   store.RunState
				phase store.InstancePhase
			}{{"running", "running"}, {"running", "starting"}, {"stopped", "stopped"}} {
				d := newDatabase(t, s, o.ID, string(rune('a'+i))+"db", base)

				in := store.Instance{DatabaseID: d.ID, OrgID: o.ID, MqdbVersion: "0.4.2", Generation: 1, DataKey: "k", Run: c.run, CreatedAt: base, UpdatedAt: base}
				if err := s.PutInstance(ctx, in); err != nil {
					t.Fatal(err)
				}

				if err := s.ClaimInstance(ctx, d.ID, "a"); err != nil {
					t.Fatal(err)
				}

				if err := s.ReportInstance(ctx, d.ID, "a", store.InstanceReport{Phase: c.phase, ObservedGeneration: 1}, base); err != nil {
					t.Fatal(err)
				}
			}

			got, err := s.ListRunningInstances(ctx, 10)
			if err != nil || len(got) != 1 {
				t.Fatalf("%+v %v", got, err)
			}
		},
	}
}

func insightCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"searches are kept where asked, add up, are bounded, and expire": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "sea")
			other, _ := newOrg(t, s, "sea2")
			d := newDatabase(t, s, o.ID, "a", base)
			row := func(day, words string, n, empty int64) store.SearchRow {
				return store.SearchRow{OrgID: o.ID, DatabaseID: d.ID, Day: day, Words: words, Searches: n, Empty: empty}
			}
			add := func(rows ...store.SearchRow) {
				t.Helper()

				if err := s.AddSearches(ctx, rows); err != nil {
					t.Fatal(err)
				}
			}
			list := func(org ids.OrgID, from, to string, empty bool, limit int) []store.SearchRow {
				t.Helper()

				got, err := s.ListSearches(ctx, org, d.ID, from, to, empty, limit)
				if err != nil {
					t.Fatal(err)
				}

				return got
			}

			add(row("2026-01-01", "x", 1, 1))

			if got := list(o.ID, "2026-01-01", "2026-01-31", false, 10); len(got) != 0 {
				t.Fatalf("kept without being asked: %+v", got)
			}

			on := true
			d.Config.SearchLog = &on
			d.Version++

			if err := s.UpdateDatabase(ctx, d); err != nil {
				t.Fatal(err)
			}

			add(row("2026-01-01", "deploy", 5, 0), row("2026-01-01", "vpn", 1, 1))
			add(row("2026-01-01", "deploy", 1, 0), row("2026-01-02", "vpn", 2, 1))

			got := list(o.ID, "2026-01-01", "2026-01-31", false, 10)
			if len(got) != 2 || got[0].Words != "deploy" || got[0].Searches != 6 || got[1].Searches != 3 || got[1].Empty != 2 {
				t.Fatalf("%+v", got)
			}

			if got := list(o.ID, "2026-01-01", "2026-01-31", true, 10); len(got) != 1 || got[0].Words != "vpn" {
				t.Fatalf("found nothing = %+v", got)
			}

			if got := list(other.ID, "2026-01-01", "2026-01-31", false, 10); len(got) != 0 {
				t.Fatalf("other organization = %+v", got)
			}

			if n, err := s.DeleteSearchesBefore(ctx, "2026-01-02"); err != nil || n != 2 {
				t.Fatalf("expired %d, %v; want 2", n, err)
			}

			var many []store.SearchRow
			for i := range store.MaxSearchesPerDay + 5 {
				many = append(many, row("2026-01-03", fmt.Sprint("w", i), 1, 0))
			}
			add(many...)
			add(row("2026-01-03", "w0", 1, 0)) // one that is there still counts

			if got := list(o.ID, "2026-01-03", "2026-01-03", false, 1000); len(got) != store.MaxSearchesPerDay || got[0].Words != "w0" || got[0].Searches != 2 {
				t.Fatalf("%d kept, first %+v", len(got), got[0])
			}

			if err := s.DeleteSearches(ctx, d.ID); err != nil {
				t.Fatal(err)
			}

			if got := list(o.ID, "2026-01-01", "2026-01-31", false, 10); len(got) != 0 {
				t.Fatalf("after deleting: %+v", got)
			}
		},
		"insights add up per shape and day, list by the chosen order, and expire": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "ins")
			other, _ := newOrg(t, s, "ins2")
			d := newDatabase(t, s, o.ID, "a", base)
			row := func(day, id string, q, e, total, max int64) store.InsightRow {
				return store.InsightRow{OrgID: o.ID, DatabaseID: d.ID, Day: day, ShapeID: id, Shape: "select " + id, Queries: q, Errors: e, TotalMS: total, MaxMS: max, BytesOut: q * 10}
			}

			if err := s.AddInsights(ctx, []store.InsightRow{row("2026-01-01", "slow", 2, 0, 900, 800), row("2026-01-01", "many", 50, 1, 100, 5)}); err != nil {
				t.Fatal(err)
			}
			// The same shape later: counts add, the longest stays the longest.
			if err := s.AddInsights(ctx, []store.InsightRow{row("2026-01-01", "slow", 1, 1, 100, 100), row("2026-01-02", "slow", 1, 0, 50, 50)}); err != nil {
				t.Fatal(err)
			}

			got, err := s.ListInsights(ctx, o.ID, d.ID, "2026-01-01", "2026-01-31", store.InsightByTotalTime, 10)
			if err != nil || len(got) != 2 || got[0].ShapeID != "slow" {
				t.Fatalf("by time = %+v, %v", got, err)
			}

			if g := got[0]; g.Queries != 4 || g.Errors != 1 || g.TotalMS != 1050 || g.MaxMS != 800 || g.BytesOut != 40 || g.Shape != "select slow" {
				t.Fatalf("slow = %+v", g)
			}

			if got, _ = s.ListInsights(ctx, o.ID, d.ID, "2026-01-01", "2026-01-31", store.InsightByCount, 1); len(got) != 1 || got[0].ShapeID != "many" {
				t.Fatalf("by count, limit 1 = %+v", got)
			}

			if got, _ = s.ListInsights(ctx, o.ID, d.ID, "2026-01-02", "2026-01-02", store.InsightByCount, 10); len(got) != 1 || got[0].Queries != 1 {
				t.Fatalf("one day = %+v", got)
			}
			// Another organization sees none of it, even with the database's ID.
			if got, _ = s.ListInsights(ctx, other.ID, d.ID, "2026-01-01", "2026-01-31", store.InsightByCount, 10); len(got) != 0 {
				t.Fatalf("other organization = %+v", got)
			}

			if n, err := s.DeleteInsightsBefore(ctx, "2026-01-02"); err != nil || n != 2 {
				t.Fatalf("expired %d, %v; want 2", n, err)
			}

			if got, _ = s.ListInsights(ctx, o.ID, d.ID, "2026-01-01", "2026-01-31", store.InsightByCount, 10); len(got) != 1 {
				t.Fatalf("after expiry = %+v", got)
			}
		},
	}
}
