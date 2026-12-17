package storetest

import (
	"slices"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

func adminCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"the overview counts what the service holds": func(t *testing.T, s store.Store) {
			o1, _ := newOrg(t, s, "one")
			newOrg(t, s, "two")
			newDatabase(t, s, o1.ID, "a", base)
			newDatabase(t, s, o1.ID, "b", base)
			newOp(t, s, o1.ID, "databases/a", base)

			ov, err := s.Overview(ctx)
			if err != nil {
				t.Fatal(err)
			}

			if ov.Users != 2 || ov.Orgs != 2 || ov.Databases["creating"] != 2 || ov.Operations["pending"] != 1 {
				t.Fatalf("%+v", ov)
			}

			if n, _ := s.CountOrgDatabases(ctx, o1.ID); n != 2 {
				t.Fatalf("databases = %d", n)
			}
		},
		"health reports the oldest due operation and nothing when none waits": func(t *testing.T, s store.Store) {
			o, _ := newOrg(t, s, "one")

			h, err := s.Health(ctx, base.Add(time.Hour), base)
			if err != nil || h.OldestDueOperation != nil || h.OldestDueDelivery != nil || h.StaleInstances != 0 {
				t.Fatalf("%+v %v", h, err)
			}
			newOp(t, s, o.ID, "databases/a", base)
			newOp(t, s, o.ID, "databases/b", base.Add(10*time.Minute))

			h, err = s.Health(ctx, base.Add(time.Hour), base)
			if err != nil || h.OldestDueOperation == nil || !h.OldestDueOperation.Equal(base) {
				t.Fatalf("%+v %v", h, err)
			}

			if h, _ := s.Health(ctx, base.Add(-time.Hour), base); h.OldestDueOperation != nil {
				t.Fatalf("an operation that is not due yet was reported: %+v", h)
			}
		},
		"organizations list oldest first in pages and their plan can change": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aa")
			b, _ := newOrg(t, s, "bb")
			c, _ := newOrg(t, s, "cc")

			p1, next, err := s.ListOrgs(ctx, store.Page{Size: 2})
			if err != nil || len(p1) != 2 || next == nil {
				t.Fatalf("%+v %v %v", p1, next, err)
			}

			p2, next, err := s.ListOrgs(ctx, store.Page{Size: 2, After: next})
			if err != nil || len(p2) != 1 || next != nil {
				t.Fatalf("%+v %v %v", p2, next, err)
			}

			seen := map[string]bool{string(p1[0].ID): true, string(p1[1].ID): true, string(p2[0].ID): true}
			if !seen[string(a.ID)] || !seen[string(b.ID)] || !seen[string(c.ID)] {
				t.Fatalf("missing an organization: %v", seen)
			}

			if err := s.SetOrgPlan(ctx, b.ID, "pro"); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetOrg(ctx, b.ID); got.Plan != "pro" {
				t.Fatalf("%+v", got)
			}
			is(t, s.SetOrgPlan(ctx, "nope", "pro"), store.ErrNotFound)

			dbs, mem, zero := 7, int64(512<<20), 0
			if err := s.SetOrgLimits(ctx, b.ID, plan.Override{MaxDatabases: &dbs, DBMemoryBytes: &mem, MaxTokens: &zero}); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetOrg(ctx, b.ID); got.LimitOverrides.MaxDatabases == nil || *got.LimitOverrides.MaxDatabases != 7 ||
				*got.LimitOverrides.DBMemoryBytes != 512<<20 || got.LimitOverrides.MaxTokens == nil || *got.LimitOverrides.MaxTokens != 0 || got.LimitOverrides.MaxMembers != nil {
				t.Fatalf("limits not kept: %+v", got.LimitOverrides)
			}

			if listed, _, _ := s.ListOrgs(ctx, store.Page{Size: 10}); !slices.ContainsFunc(listed, func(o store.Org) bool { return o.ID == b.ID && o.LimitOverrides.MaxDatabases != nil }) {
				t.Fatalf("a listed organization lacks its limits: %+v", listed)
			}

			if err := s.SetOrgLimits(ctx, b.ID, plan.Override{}); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetOrg(ctx, b.ID); !got.LimitOverrides.IsZero() {
				t.Fatalf("limits not removed: %+v", got.LimitOverrides)
			}
			is(t, s.SetOrgLimits(ctx, "nope", plan.Override{}), store.ErrNotFound)

			if err := s.SetOrgSuspended(ctx, b.ID, true); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetOrg(ctx, b.ID); !got.Suspended {
				t.Fatalf("not suspended: %+v", got)
			}

			all, _, _ := s.ListOrgs(ctx, store.Page{Size: 10})
			n := 0

			for _, o := range all {
				if o.Suspended {
					n++
				}
			}

			if n != 1 {
				t.Fatalf("one organization is suspended, the list says %d: %+v", n, all)
			}

			if err := s.SetOrgSuspended(ctx, b.ID, false); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetOrg(ctx, b.ID); got.Suspended {
				t.Fatalf("still suspended: %+v", got)
			}
			is(t, s.SetOrgSuspended(ctx, "nope", true), store.ErrNotFound)
		},
		"a user can be suspended and restored": func(t *testing.T, s store.Store) {
			u := newUser(t, s, "a@example.com")
			other := newUser(t, s, "b@example.com")

			if err := s.SetUserSuspended(ctx, u.ID, true); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetUser(ctx, u.ID); !got.Suspended {
				t.Fatalf("not suspended: %+v", got)
			}

			if got, _ := s.GetUserByEmail(ctx, "a@example.com"); !got.Suspended {
				t.Fatalf("not suspended by email: %+v", got)
			}

			if got, _ := s.GetUser(ctx, other.ID); got.Suspended {
				t.Fatalf("the other user is suspended: %+v", got)
			}

			if err := s.SetUserSuspended(ctx, u.ID, false); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetUser(ctx, u.ID); got.Suspended {
				t.Fatalf("still suspended: %+v", got)
			}
			is(t, s.SetUserSuspended(ctx, "nope", true), store.ErrNotFound)
		},
		"operations can be listed by state across organizations": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aa")
			b, _ := newOrg(t, s, "bb")
			newOp(t, s, a.ID, "databases/a", base)
			newOp(t, s, b.ID, "databases/b", base.Add(time.Second))

			ops, _, err := s.ListOperationsByState(ctx, "pending", store.Page{Size: 10})
			if err != nil || len(ops) != 2 || ops[0].OrgID != a.ID {
				t.Fatalf("want both, oldest first: %+v %v", ops, err)
			}

			if ops, _, _ := s.ListOperationsByState(ctx, "failed", store.Page{Size: 10}); len(ops) != 0 {
				t.Fatalf("%+v", ops)
			}
		},
		"platform admins are set by email": func(t *testing.T, s store.Store) {
			_, u := newOrg(t, s, "aa")
			if on, err := s.IsPlatformAdmin(ctx, u.ID); err != nil || on {
				t.Fatalf("%v %v", on, err)
			}

			if err := s.SetPlatformAdmin(ctx, u.Email, true); err != nil {
				t.Fatal(err)
			}

			if on, _ := s.IsPlatformAdmin(ctx, u.ID); !on {
				t.Fatal("not granted")
			}

			_ = s.SetPlatformAdmin(ctx, u.Email, false)
			if on, _ := s.IsPlatformAdmin(ctx, u.ID); on {
				t.Fatal("not revoked")
			}
			is(t, s.SetPlatformAdmin(ctx, "nobody@example.com", true), store.ErrNotFound)

			if on, _ := s.IsPlatformAdmin(ctx, "no-such-user"); on {
				t.Fatal("an unknown user is not an admin")
			}
		},
	}
}
