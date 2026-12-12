package storetest

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func invitationCases() map[string]func(*testing.T, store.Store) {
	inv := func(org store.Org, by store.User, email, hash string) store.Invitation {
		return store.Invitation{ID: ids.New(), OrgID: org.ID, Email: email, Role: "member", InvitedBy: by.ID, Hash: hash, ExpiresAt: base.Add(time.Hour), CreatedAt: base}
	}

	return map[string]func(*testing.T, store.Store){
		"an invitation is pending until accepted, and works once": func(t *testing.T, s store.Store) {
			o, owner := newOrg(t, s, "acme")

			i := inv(o, owner, "new@example.com", "h1")
			if err := s.CreateInvitation(ctx, i); err != nil {
				t.Fatal(err)
			}

			got, _, err := s.ListInvitations(ctx, o.ID, base, store.Page{Size: 10})
			if err != nil || len(got) != 1 || got[0].Email != "new@example.com" {
				t.Fatalf("%+v %v", got, err)
			}

			c, err := s.ConsumeInvitation(ctx, "h1", base.Add(time.Minute))
			if err != nil || c.ID != i.ID || c.Role != "member" || c.AcceptedAt == nil {
				t.Fatalf("%+v %v", c, err)
			}
			_, err = s.ConsumeInvitation(ctx, "h1", base.Add(time.Minute))
			is(t, err, store.ErrNotFound)

			got, _, _ = s.ListInvitations(ctx, o.ID, base, store.Page{Size: 10})
			if len(got) != 0 {
				t.Fatalf("accepted invitation is still listed: %+v", got)
			}
		},
		"an expired invitation cannot be accepted and is not listed": func(t *testing.T, s store.Store) {
			o, owner := newOrg(t, s, "acme")
			if err := s.CreateInvitation(ctx, inv(o, owner, "a@example.com", "h1")); err != nil {
				t.Fatal(err)
			}
			_, err := s.ConsumeInvitation(ctx, "h1", base.Add(2*time.Hour))
			is(t, err, store.ErrNotFound)

			got, _, _ := s.ListInvitations(ctx, o.ID, base.Add(2*time.Hour), store.Page{Size: 10})
			if len(got) != 0 {
				t.Fatalf("expired invitation is listed: %+v", got)
			}
		},
		"one pending invitation per address, and re-inviting revokes the old one": func(t *testing.T, s store.Store) {
			o, owner := newOrg(t, s, "acme")
			if err := s.CreateInvitation(ctx, inv(o, owner, "a@example.com", "h1")); err != nil {
				t.Fatal(err)
			}
			is(t, s.CreateInvitation(ctx, inv(o, owner, "a@example.com", "h2")), store.ErrAlreadyExists)

			n, err := s.RevokePendingInvitations(ctx, o.ID, "a@example.com", base)
			if err != nil || n != 1 {
				t.Fatalf("%d %v", n, err)
			}

			if err := s.CreateInvitation(ctx, inv(o, owner, "a@example.com", "h3")); err != nil {
				t.Fatal(err)
			}
			_, err = s.ConsumeInvitation(ctx, "h1", base)
			is(t, err, store.ErrNotFound)

			if _, err := s.ConsumeInvitation(ctx, "h3", base); err != nil {
				t.Fatal(err)
			}
		},
		"revoking is scoped to the organization": func(t *testing.T, s store.Store) {
			o1, owner1 := newOrg(t, s, "one")
			o2, _ := newOrg(t, s, "two")

			i := inv(o1, owner1, "a@example.com", "h1")
			if err := s.CreateInvitation(ctx, i); err != nil {
				t.Fatal(err)
			}
			is(t, s.RevokeInvitation(ctx, o2.ID, i.ID, base), store.ErrNotFound)

			if err := s.RevokeInvitation(ctx, o1.ID, i.ID, base); err != nil {
				t.Fatal(err)
			}
			is(t, s.RevokeInvitation(ctx, o1.ID, i.ID, base), store.ErrNotFound)
			_, err := s.ConsumeInvitation(ctx, "h1", base)
			is(t, err, store.ErrNotFound)
		},
		"listing pages through invitations": func(t *testing.T, s store.Store) {
			o, owner := newOrg(t, s, "acme")
			for i, e := range []string{"a@example.com", "b@example.com", "c@example.com"} {
				x := inv(o, owner, e, "h"+e)

				x.CreatedAt = base.Add(time.Duration(i) * time.Second)
				if err := s.CreateInvitation(ctx, x); err != nil {
					t.Fatal(err)
				}
			}

			p1, next, err := s.ListInvitations(ctx, o.ID, base, store.Page{Size: 2})
			if err != nil || len(p1) != 2 || next == nil {
				t.Fatalf("%+v %v %v", p1, next, err)
			}

			p2, next, err := s.ListInvitations(ctx, o.ID, base, store.Page{Size: 2, After: next})
			if err != nil || len(p2) != 1 || next != nil || p2[0].Email != "c@example.com" {
				t.Fatalf("%+v %v %v", p2, next, err)
			}
		},
	}
}

func passwordCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"SetPassword replaces the hash": func(t *testing.T, s store.Store) {
			u := newUser(t, s, "a@example.com")
			if err := s.SetPassword(ctx, u.ID, "new-hash"); err != nil {
				t.Fatal(err)
			}

			got, _ := s.GetUser(ctx, u.ID)
			if got.PasswordHash != "new-hash" {
				t.Fatalf("hash = %q", got.PasswordHash)
			}
			is(t, s.SetPassword(ctx, ids.New(), "x"), store.ErrNotFound)
		},
		"RevokeUserTokens revokes all but the excepted one": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			var all []store.Token

			for _, p := range []string{"p1", "p2", "p3"} {
				tk := store.Token{ID: ids.New(), UserID: u.ID, OrgID: o.ID, Name: p, Prefix: p, Hash: p, Scopes: []string{"db:read"}, CreatedAt: base}
				if err := s.CreateToken(ctx, tk); err != nil {
					t.Fatal(err)
				}
				all = append(all, tk)
			}

			n, err := s.RevokeUserTokens(ctx, u.ID, all[1].ID, base)
			if err != nil || n != 2 {
				t.Fatalf("%d %v", n, err)
			}

			for i, tk := range all {
				got, _ := s.GetTokenByPrefix(ctx, tk.Prefix)
				if (got.RevokedAt == nil) != (i == 1) {
					t.Fatalf("token %d revoked = %v", i, got.RevokedAt)
				}
			}
		},
	}
}
