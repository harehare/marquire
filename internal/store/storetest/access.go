package storetest

import (
	"maps"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func accessCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"DatabaseAccess": func(t *testing.T, s store.Store) {
			must := func(err error) {
				t.Helper()

				if err != nil {
					t.Fatal(err)
				}
			}
			o, _ := newOrg(t, s, "acme")
			bob := newUser(t, s, "bob@example.com")
			must(s.CreateMembership(ctx, store.Membership{OrgID: o.ID, UserID: bob.ID, Role: store.RoleMember, CreatedAt: base}))
			docs, other := newDatabase(t, s, o.ID, "docs", base), newDatabase(t, s, o.ID, "other", base)

			branch := func(name string, of ids.DatabaseID) store.Database {
				exp := base.Add(time.Hour)
				d := store.Database{ID: ids.NewDatabaseID(), OrgID: o.ID, Name: name, MqdbVersion: "1", State: store.DatabaseActive, Version: 1, Generation: 1,
					BranchedFrom: of, ExpiresAt: &exp, CreatedAt: base, UpdatedAt: base}
				must(s.CreateDatabase(ctx, d))

				return d
			}
			b := branch("b", docs.ID)
			bb := branch("bb", b.ID)

			want := func(w map[ids.DatabaseID]store.Access) {
				t.Helper()

				got, err := s.ListDatabaseAccess(ctx, o.ID, bob.ID)
				must(err)

				if !maps.Equal(got, w) {
					t.Fatalf("got %v, want %v", got, w)
				}
			}
			want(map[ids.DatabaseID]store.Access{})

			org, err := s.GetOrg(ctx, o.ID)
			must(err)

			if org.MemberAccess != store.AccessWrite {
				t.Fatalf("a new organization gives %q", org.MemberAccess)
			}
			must(s.SetOrgMemberAccess(ctx, o.ID, store.AccessNone))

			if org, err = s.GetOrg(ctx, o.ID); err != nil || org.MemberAccess != store.AccessNone {
				t.Fatalf("%q %v", org.MemberAccess, err)
			}

			must(s.PutDatabaseAccess(ctx, o.ID, docs.ID, bob.ID, store.AccessWrite, base))
			must(s.PutDatabaseAccess(ctx, o.ID, docs.ID, bob.ID, store.AccessRead, base))
			want(map[ids.DatabaseID]store.Access{docs.ID: store.AccessRead, b.ID: store.AccessRead, bb.ID: store.AccessRead})

			for _, id := range []ids.DatabaseID{docs.ID, b.ID, bb.ID} {
				if got, err := s.ListAccessTo(ctx, o.ID, id); err != nil || len(got) != 1 || got[bob.ID] != store.AccessRead {
					t.Fatalf("%v %v", got, err)
				}
			}

			// A branch that stops being one keeps what it had, and no longer follows.
			must(s.PromoteBranch(ctx, o.ID, b.ID, base))
			must(s.CopyDatabaseAccess(ctx, o.ID, docs.ID, other.ID, base))
			must(s.DeleteDatabaseAccess(ctx, o.ID, docs.ID, bob.ID))
			is(t, s.DeleteDatabaseAccess(ctx, o.ID, docs.ID, bob.ID), store.ErrNotFound)
			want(map[ids.DatabaseID]store.Access{other.ID: store.AccessRead, b.ID: store.AccessRead, bb.ID: store.AccessRead})

			tok := store.Token{ID: ids.New(), UserID: bob.ID, OrgID: o.ID, Name: "n", Prefix: "abcd1234", Hash: "x", Scopes: []string{"db:read"}, Kind: store.TokenAPI, CreatedAt: base}
			must(s.CreateToken(ctx, tok))

			if h, err := s.GetTokenHolder(ctx, "abcd1234"); err != nil || h.MemberAccess != store.AccessNone || !h.OwnAccess {
				t.Fatalf("%+v %v", h, err)
			}

			// Joining again does not bring it back.
			must(s.DeleteMembership(ctx, o.ID, bob.ID))
			want(map[ids.DatabaseID]store.Access{})
		},
	}
}
