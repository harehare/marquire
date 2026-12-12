package storetest

import (
	"testing"

	"github.com/harehare/marquire/internal/store"
)

func identityCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"an identity is found by provider and subject, and listed for its user": func(t *testing.T, s store.Store) {
			u := newUser(t, s, "a@example.com")
			gh := store.Identity{Provider: "github", Subject: "42", UserID: u.ID, Email: "a@example.com", CreatedAt: base}

			g := store.Identity{Provider: "google", Subject: "9000", UserID: u.ID, Email: "a@gmail.com", CreatedAt: base}
			for _, i := range []store.Identity{g, gh} {
				if err := s.CreateIdentity(ctx, i); err != nil {
					t.Fatal(err)
				}
			}

			got, err := s.GetIdentity(ctx, "github", "42")
			if err != nil || got != gh {
				t.Fatalf("%+v %v", got, err)
			}
			_, err = s.GetIdentity(ctx, "github", "43")
			is(t, err, store.ErrNotFound)
			_, err = s.GetIdentity(ctx, "google", "42") // the same subject at another provider is someone else
			is(t, err, store.ErrNotFound)

			list, err := s.ListIdentities(ctx, u.ID)
			if err != nil || len(list) != 2 || list[0].Provider != "github" || list[1].Provider != "google" {
				t.Fatalf("%+v %v", list, err)
			}

			if other := newUser(t, s, "b@example.com"); func() bool { l, _ := s.ListIdentities(ctx, other.ID); return len(l) != 0 }() {
				t.Fatal("identities leaked to another user")
			}
		},
		"a provider account links to one user, and a user has one identity per provider": func(t *testing.T, s store.Store) {
			a, b := newUser(t, s, "a@example.com"), newUser(t, s, "b@example.com")
			if err := s.CreateIdentity(ctx, store.Identity{Provider: "github", Subject: "42", UserID: a.ID, Email: "a@example.com", CreatedAt: base}); err != nil {
				t.Fatal(err)
			}
			is(t, s.CreateIdentity(ctx, store.Identity{Provider: "github", Subject: "42", UserID: b.ID, Email: "b@example.com", CreatedAt: base}), store.ErrAlreadyExists)
			is(t, s.CreateIdentity(ctx, store.Identity{Provider: "github", Subject: "43", UserID: a.ID, Email: "a@example.com", CreatedAt: base}), store.ErrAlreadyExists)
		},
		"unlinking removes only that provider's identity": func(t *testing.T, s store.Store) {
			a, b := newUser(t, s, "a@example.com"), newUser(t, s, "b@example.com")
			for _, i := range []store.Identity{
				{Provider: "github", Subject: "42", UserID: a.ID, CreatedAt: base},
				{Provider: "google", Subject: "7", UserID: a.ID, CreatedAt: base},
				{Provider: "github", Subject: "99", UserID: b.ID, CreatedAt: base},
			} {
				if err := s.CreateIdentity(ctx, i); err != nil {
					t.Fatal(err)
				}
			}

			if err := s.DeleteIdentity(ctx, a.ID, "github"); err != nil {
				t.Fatal(err)
			}
			is(t, s.DeleteIdentity(ctx, a.ID, "github"), store.ErrNotFound)

			if l, _ := s.ListIdentities(ctx, a.ID); len(l) != 1 || l[0].Provider != "google" {
				t.Fatalf("%+v", l)
			}

			if _, err := s.GetIdentity(ctx, "github", "99"); err != nil {
				t.Fatalf("another user's identity must stay: %v", err)
			}
			// The freed provider account can be linked again, to anyone.
			if err := s.CreateIdentity(ctx, store.Identity{Provider: "github", Subject: "42", UserID: b.ID, CreatedAt: base}); err == nil {
				t.Fatal("b already has a github identity")
			}
		},
		"a user without a password gets one by setting it": func(t *testing.T, s store.Store) {
			u := store.User{ID: "u-sso", Email: "sso@example.com", PasswordHash: "unusable", CreatedAt: base, NoPassword: true}
			if err := s.CreateUser(ctx, u); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetUser(ctx, u.ID); !got.NoPassword {
				t.Fatal("NoPassword was not stored")
			}

			if got, _ := s.GetUserByEmail(ctx, u.Email); !got.NoPassword {
				t.Fatal("NoPassword was not read by email")
			}

			if err := s.SetPassword(ctx, u.ID, "real"); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetUser(ctx, u.ID); got.NoPassword || got.PasswordHash != "real" {
				t.Fatalf("%+v", got)
			}

			if plain := newUser(t, s, "plain@example.com"); plain.NoPassword {
				t.Fatal("ordinary users have passwords")
			}
		},
	}
}
