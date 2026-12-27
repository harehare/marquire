package storetest

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func sessionCases() map[string]func(*testing.T, store.Store) {
	mk := func(t *testing.T, s store.Store, o store.Org, u store.User, kind, name string, at time.Time, exp *time.Time) store.Token {
		t.Helper()

		tok := store.Token{ID: ids.New(), UserID: u.ID, OrgID: o.ID, Name: name, Prefix: ids.Random(8), Hash: "h", Scopes: []string{"db:read"}, CreatedAt: at, ExpiresAt: exp, Kind: kind, UserAgent: "Firefox", IP: "192.0.2.7"}
		if err := s.CreateToken(ctx, tok); err != nil {
			t.Fatal(err)
		}

		return tok
	}

	return map[string]func(*testing.T, store.Store){
		"a session remembers when its person was last confirmed": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			future := base.Add(time.Hour)
			ses := mk(t, s, o, u, store.TokenSession, "login", base, &future)
			api := mk(t, s, o, u, store.TokenAPI, "ci", base, nil)

			if got, err := s.GetTokenByPrefix(ctx, ses.Prefix); err != nil || got.ConfirmedAt != nil {
				t.Fatalf("before: %v %v", got.ConfirmedAt, err)
			}

			if err := s.ConfirmSession(ctx, ses.ID, base); err != nil {
				t.Fatal(err)
			}

			if got, err := s.GetTokenByPrefix(ctx, ses.Prefix); err != nil || got.ConfirmedAt == nil || !got.ConfirmedAt.Equal(base) {
				t.Fatalf("after: %v %v", got.ConfirmedAt, err)
			}

			if err := s.ConfirmSession(ctx, api.ID, base); err == nil {
				t.Fatal("an API token was confirmed")
			}
		},
		"sessions are listed apart from API tokens, newest first, without expired or revoked ones": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			past, future := base.Add(-time.Hour), base.Add(time.Hour)
			api := mk(t, s, o, u, "", "ci", base, nil) // an empty kind means api
			old := mk(t, s, o, u, store.TokenSession, "login", base, &future)
			cur := mk(t, s, o, u, store.TokenSession, "login", base.Add(time.Minute), &future)
			mk(t, s, o, u, store.TokenSession, "login", base, &past) // expired

			gone := mk(t, s, o, u, store.TokenSession, "login", base, &future)
			if err := s.RevokeSession(ctx, u.ID, gone.ID, base); err != nil {
				t.Fatal(err)
			}
			other, ou := newOrg(t, s, "other")
			mk(t, s, other, ou, store.TokenSession, "login", base, &future) // someone else's

			got, err := s.ListSessions(ctx, u.ID, base)
			if err != nil || len(got) != 2 || got[0].ID != cur.ID || got[1].ID != old.ID {
				t.Fatalf("sessions: %+v %v", got, err)
			}

			if got[0].UserAgent != "Firefox" || got[0].IP != "192.0.2.7" || got[0].Kind != store.TokenSession {
				t.Fatalf("metadata was not kept: %+v", got[0])
			}

			toks, _, err := s.ListTokens(ctx, o.ID, u.ID, store.Page{Size: 10})
			if err != nil || len(toks) != 1 || toks[0].ID != api.ID {
				t.Fatalf("the token list must hold API tokens only: %+v %v", toks, err)
			}

			if n, _ := s.CountTokens(ctx, o.ID); n != 1 {
				t.Fatalf("sessions must not count toward the token limit: %d", n)
			}
		},
		"an organization's API tokens are listed with their owners": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")

			v := newUser(t, s, "second@example.com")
			if err := s.CreateMembership(ctx, store.Membership{OrgID: o.ID, UserID: v.ID, Role: "member", CreatedAt: base}); err != nil {
				t.Fatal(err)
			}
			a := mk(t, s, o, u, store.TokenAPI, "a", base, nil)
			b := mk(t, s, o, v, store.TokenAPI, "b", base.Add(time.Minute), nil)
			login := mk(t, s, o, v, store.TokenSession, "login", base, nil)
			gone := mk(t, s, o, v, store.TokenAPI, "gone", base, nil)
			is(t, s.RevokeToken(ctx, o.ID, v.ID, gone.ID, base), nil)

			other, ou := newOrg(t, s, "other")
			mk(t, s, other, ou, store.TokenAPI, "theirs", base, nil)

			first, next, err := s.ListOrgTokens(ctx, o.ID, store.Page{Size: 1})
			if err != nil || len(first) != 1 || first[0].ID != a.ID || first[0].Email != "acme@example.com" || next == nil {
				t.Fatalf("first page: %+v %v %v", first, next, err)
			}

			rest, next, err := s.ListOrgTokens(ctx, o.ID, store.Page{Size: 5, After: next})
			if err != nil || len(rest) != 1 || rest[0].ID != b.ID || rest[0].Email != "second@example.com" || next != nil {
				t.Fatalf("second page: %+v %v %v", rest, next, err)
			}

			if got, err := s.GetAPIToken(ctx, o.ID, b.ID); err != nil || got.UserID != v.ID {
				t.Fatalf("%+v %v", got, err)
			}

			for _, id := range []string{login.ID, gone.ID} {
				_, err := s.GetAPIToken(ctx, o.ID, id)
				is(t, err, store.ErrNotFound)
			}
			_, err = s.GetAPIToken(ctx, other.ID, b.ID)
			is(t, err, store.ErrNotFound)
		},
		"a user's sessions span organizations": func(t *testing.T, s store.Store) {
			o1, u := newOrg(t, s, "one")

			o2 := store.Org{ID: ids.NewOrgID(), Name: "two", Plan: "free", CreatedAt: base}
			if err := s.CreateOrg(ctx, o2); err != nil {
				t.Fatal(err)
			}

			if err := s.CreateMembership(ctx, store.Membership{OrgID: o2.ID, UserID: u.ID, Role: "member", CreatedAt: base}); err != nil {
				t.Fatal(err)
			}
			future := base.Add(time.Hour)
			mk(t, s, o1, u, store.TokenSession, "login", base, &future)
			mk(t, s, o2, u, store.TokenSession, "console", base, &future)

			if got, _ := s.ListSessions(ctx, u.ID, base); len(got) != 2 {
				t.Fatalf("%+v", got)
			}
		},
		"revoking a session only touches that user's session": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			_, stranger := newOrg(t, s, "stranger")
			future := base.Add(time.Hour)
			api := mk(t, s, o, u, store.TokenAPI, "ci", base, nil)
			sess := mk(t, s, o, u, store.TokenSession, "login", base, &future)
			is(t, s.RevokeSession(ctx, stranger.ID, sess.ID, base), store.ErrNotFound) // not theirs
			is(t, s.RevokeSession(ctx, u.ID, api.ID, base), store.ErrNotFound)         // not a session

			if err := s.RevokeSession(ctx, u.ID, sess.ID, base); err != nil {
				t.Fatal(err)
			}
			is(t, s.RevokeSession(ctx, u.ID, sess.ID, base), store.ErrNotFound) // already revoked
		},
		"revoking the other sessions keeps the current one and every API token": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			future := base.Add(time.Hour)
			api := mk(t, s, o, u, store.TokenAPI, "ci", base, nil)
			keep := mk(t, s, o, u, store.TokenSession, "login", base, &future)
			mk(t, s, o, u, store.TokenSession, "login", base, &future)
			mk(t, s, o, u, store.TokenSession, "login", base, &future)

			n, err := s.RevokeUserSessions(ctx, u.ID, keep.ID, base)
			if err != nil || n != 2 {
				t.Fatalf("%d %v", n, err)
			}

			if got, _ := s.ListSessions(ctx, u.ID, base); len(got) != 1 || got[0].ID != keep.ID {
				t.Fatalf("%+v", got)
			}

			if toks, _, _ := s.ListTokens(ctx, o.ID, u.ID, store.Page{Size: 10}); len(toks) != 1 || toks[0].ID != api.ID {
				t.Fatalf("the API token must survive: %+v", toks)
			}
		},
		"touching a token records where it was used from": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")

			tok := mk(t, s, o, u, store.TokenSession, "login", base, nil)
			if err := s.TouchToken(ctx, tok.ID, base.Add(time.Minute), "198.51.100.9"); err != nil {
				t.Fatal(err)
			}

			got, err := s.GetTokenByPrefix(ctx, tok.Prefix)
			if err != nil || got.LastUsedIP != "198.51.100.9" || got.LastUsedAt == nil || !got.LastUsedAt.Equal(base.Add(time.Minute)) {
				t.Fatalf("%+v %v", got, err)
			}
		},
	}
}
