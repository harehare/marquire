package storetest

import (
	"errors"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func checkCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"Checks": func(t *testing.T, s store.Store) {
			must := func(err error) {
				t.Helper()

				if err != nil {
					t.Fatal(err)
				}
			}
			o, u := newOrg(t, s, "acme")
			d, gone := newDatabase(t, s, o.ID, "docs", base), newDatabase(t, s, o.ID, "gone", base)
			d.State, gone.State = store.DatabaseActive, store.DatabaseActive
			d.Version, gone.Version = d.Version+1, gone.Version+1
			must(s.UpdateDatabase(ctx, d))
			must(s.UpdateDatabase(ctx, gone))

			q := store.SavedQuery{ID: ids.New(), OrgID: o.ID, DatabaseID: d.ID, UserID: u.ID, Name: "mine", Query: "SELECT 1", Shared: true, CreatedAt: base, UpdatedAt: base}
			must(s.CreateSavedQuery(ctx, q))

			put := func(id string, every store.CheckEvery, next time.Time) {
				t.Helper()
				must(s.PutCheck(ctx, store.Check{OrgID: o.ID, DatabaseID: d.ID, ID: id, Every: every, NextRunAt: next, CreatedAt: base}))
			}
			put("a", store.CheckDaily, base)
			put(q.ID, store.CheckWeekly, base.Add(time.Hour))
			put("m", store.CheckManual, time.Time{})

			due := func(at time.Time, want ...string) []store.Check {
				t.Helper()

				list, err := s.ListDueChecks(ctx, at, 10)
				must(err)

				if len(list) != len(want) {
					t.Fatalf("due: %+v, want %v", list, want)
				}

				for i, c := range list {
					if c.ID != want[i] {
						t.Fatalf("due: %+v, want %v", list, want)
					}
				}

				return list
			}
			due(base.Add(-time.Second))
			list := due(base.Add(time.Hour), "a", q.ID)

			if list[1].QueryName != "mine" || list[1].Query != "SELECT 1" || list[0].Query != "" || list[0].State != "" || list[0].Rows != "[]" {
				t.Fatalf("%+v", list)
			}

			// Two who read the same run: one gets it.
			for _, want := range []bool{true, false} {
				if mine, err := s.ClaimCheck(ctx, list[0], base.Add(24*time.Hour)); err != nil || mine != want {
					t.Fatalf("%v %v, want %v", mine, err, want)
				}
			}
			due(base.Add(time.Hour), q.ID)

			res := store.CheckResult{State: store.CheckFound, Found: 3, Rows: `[{"path":"a.md"}]`, Detail: "x", RunAt: base.Add(time.Minute)}
			must(s.SetCheckResult(ctx, d.ID, "a", res))
			put("a", store.CheckManual, time.Time{}) // keeps the result

			c, err := s.GetCheck(ctx, d.ID, "a")
			must(err)

			if c.CheckResult != res || c.Every != store.CheckManual || !c.NextRunAt.IsZero() {
				t.Fatalf("%+v", c)
			}

			if err := s.SetCheckResult(ctx, d.ID, "nope", res); !errors.Is(err, store.ErrNotFound) {
				t.Fatal(err)
			}

			// It goes with the query, once that is private or deleted.
			q.Shared = false
			must(s.UpdateSavedQuery(ctx, q))

			if _, err := s.GetCheck(ctx, d.ID, q.ID); !errors.Is(err, store.ErrNotFound) {
				t.Fatal(err)
			}
			put(q.ID, store.CheckDaily, base)
			must(s.DeleteSavedQuery(ctx, q.ID))

			if all, err := s.ListChecks(ctx, d.ID); err != nil || len(all) != 2 {
				t.Fatalf("%+v %v", all, err)
			}
			must(s.DeleteCheck(ctx, d.ID, "m"))

			if err := s.DeleteCheck(ctx, d.ID, "m"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal(err)
			}

			// Nothing runs on a database that is gone, or for a suspended organization.
			put("a", store.CheckDaily, base)
			must(s.PutCheck(ctx, store.Check{OrgID: o.ID, DatabaseID: gone.ID, ID: "a", Every: store.CheckDaily, NextRunAt: base, CreatedAt: base}))
			gone, err = s.GetDatabaseAny(ctx, gone.ID)
			must(err)
			gone.State = store.DatabaseDeleting
			gone.Version++
			must(s.UpdateDatabase(ctx, gone))
			due(base, "a")
			must(s.SetOrgSuspended(ctx, o.ID, true))
			due(base)
		},
	}
}
