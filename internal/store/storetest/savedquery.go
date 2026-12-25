package storetest

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func savedQueryCases() map[string]func(*testing.T, store.Store) {
	setup := func(t *testing.T, s store.Store) (o store.Org, d store.Database, owner, bob store.User, names func(user string) string) {
		o, owner = newOrg(t, s, "acme")
		bob = newUser(t, s, "bob@example.com")

		if err := s.CreateMembership(ctx, store.Membership{OrgID: o.ID, UserID: bob.ID, Role: "member", CreatedAt: base}); err != nil {
			t.Fatal(err)
		}
		d = newDatabase(t, s, o.ID, "docs", base)

		for _, q := range []store.SavedQuery{{Name: "private", UserID: bob.ID}, {Name: "Shared", UserID: bob.ID, Shared: true}, {Name: "mine", UserID: owner.ID}} {
			q.ID, q.OrgID, q.DatabaseID, q.Query, q.CreatedAt, q.UpdatedAt = ids.New(), o.ID, d.ID, "SELECT 1", base, base
			if err := s.CreateSavedQuery(ctx, q); err != nil {
				t.Fatal(err)
			}
		}

		names = func(user string) string {
			t.Helper()

			all, err := s.ListSavedQueries(ctx, d.ID, user)
			if err != nil {
				t.Fatal(err)
			}
			out := ""

			for _, q := range all {
				out += q.Name + "(" + q.Author + ") "
			}

			return out
		}

		return o, d, owner, bob, names
	}
	want := func(t *testing.T, got, want string) {
		t.Helper()

		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}

	return map[string]func(*testing.T, store.Store){
		"a saved query is seen by its author, or by all once shared": func(t *testing.T, s store.Store) {
			_, d, owner, bob, names := setup(t, s)
			want(t, names(owner.ID), "mine(acme@example.com) Shared(bob@example.com) ")
			want(t, names(bob.ID), "private(bob@example.com) Shared(bob@example.com) ")

			all, _ := s.ListSavedQueries(ctx, d.ID, bob.ID)
			q := all[0]
			q.Name, q.Query, q.Shared, q.UpdatedAt = "public", "SELECT 2", true, base.Add(time.Hour)

			if err := s.UpdateSavedQuery(ctx, q); err != nil {
				t.Fatal(err)
			}

			if got, err := s.GetSavedQuery(ctx, d.ID, q.ID); err != nil || got.Query != "SELECT 2" || !got.UpdatedAt.Equal(q.UpdatedAt) || !got.CreatedAt.Equal(base) {
				t.Fatalf("%+v %v", got, err)
			}
			want(t, names(owner.ID), "mine(acme@example.com) public(bob@example.com) Shared(bob@example.com) ")

			_, err := s.GetSavedQuery(ctx, "another", q.ID)
			is(t, err, store.ErrNotFound)

			if err := s.DeleteSavedQuery(ctx, q.ID); err != nil {
				t.Fatal(err)
			}
			is(t, s.DeleteSavedQuery(ctx, q.ID), store.ErrNotFound)
		},
		"what a member shared stays when they leave, and the rest goes": func(t *testing.T, s store.Store) {
			o, d, owner, bob, names := setup(t, s)

			if err := s.DeleteMembership(ctx, o.ID, bob.ID); err != nil {
				t.Fatal(err)
			}
			want(t, names(bob.ID), "Shared() ")
			want(t, names(owner.ID), "mine(acme@example.com) Shared() ")

			if err := s.DeleteUser(ctx, bob.ID, bob.Email); err != nil {
				t.Fatal(err)
			}
			want(t, names(owner.ID), "mine(acme@example.com) Shared() ")

			if all, _ := s.ListSavedQueries(ctx, d.ID, owner.ID); all[1].UserID != "" {
				t.Fatalf("a deleted user is still named: %+v", all[1])
			}
		},
		"saved queries go with their database": func(t *testing.T, s store.Store) {
			_, d, owner, _, names := setup(t, s)

			if err := s.DeleteInstance(ctx, d.ID); err != nil {
				t.Fatal(err)
			}
			want(t, names(owner.ID), "")
		},
	}
}
