package storetest

import (
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func resealCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"a token's hash can be replaced": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")

			tok := store.Token{ID: ids.New(), UserID: u.ID, OrgID: o.ID, Name: "n", Prefix: "abcd1234", Hash: "old", Scopes: []string{"db:read"}, CreatedAt: base}
			if err := s.CreateToken(ctx, tok); err != nil {
				t.Fatal(err)
			}

			if err := s.SetTokenHash(ctx, tok.ID, "new"); err != nil {
				t.Fatal(err)
			}

			got, err := s.GetTokenByPrefix(ctx, "abcd1234")
			if err != nil || got.Hash != "new" {
				t.Fatalf("%+v %v", got, err)
			}
			is(t, s.SetTokenHash(ctx, ids.New(), "x"), store.ErrNotFound)
		},
		"resealing rewrites every sealed value and skips empty ones": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			if err := s.SetMFASecret(ctx, u.ID, "old-mfa"); err != nil {
				t.Fatal(err)
			}

			w := store.Webhook{ID: ids.New(), OrgID: o.ID, URL: "https://example.com/a", Events: []string{"*"}, Secret: "old-hook", Enabled: true, CreatedBy: u.ID, CreatedAt: base}
			if err := s.CreateWebhook(ctx, w); err != nil {
				t.Fatal(err)
			}
			d := newDatabase(t, s, o.ID, "d1", base)

			in := store.Instance{DatabaseID: d.ID, OrgID: o.ID, MqdbVersion: "0.4.2", Config: store.DatabaseConfig{}, Generation: 1, DataKey: "old-key", Run: "running", CreatedAt: base, UpdatedAt: base}
			if err := s.PutInstance(ctx, in); err != nil {
				t.Fatal(err)
			}
			up := func(v string) (string, error) { return strings.Replace(v, "old", "new", 1), nil }

			st, err := s.ResealSecrets(ctx, up)
			if err != nil || st.Seen != 3 || st.Rewritten != 3 {
				t.Fatalf("%+v %v", st, err)
			}

			if got, _ := s.GetUser(ctx, u.ID); got.MFASecret != "new-mfa" {
				t.Fatalf("mfa: %q", got.MFASecret)
			}

			if got, _ := s.GetWebhook(ctx, o.ID, w.ID); got.Secret != "new-hook" {
				t.Fatalf("webhook: %q", got.Secret)
			}

			if got, _ := s.GetInstance(ctx, d.ID); got.DataKey != "new-key" || got.NextDataKey != "" {
				t.Fatalf("instance: %+v", got)
			}
			// A second run finds nothing left to change.
			if st, err := s.ResealSecrets(ctx, up); err != nil || st.Seen != 3 || st.Rewritten != 0 {
				t.Fatalf("second run: %+v %v", st, err)
			}
		},
		"a value that cannot be resealed aborts the run and changes nothing": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			if err := s.SetMFASecret(ctx, u.ID, "good"); err != nil {
				t.Fatal(err)
			}

			if err := s.CreateWebhook(ctx, store.Webhook{ID: ids.New(), OrgID: o.ID, URL: "https://example.com/a", Events: []string{"*"}, Secret: "bad", Enabled: true, CreatedBy: u.ID, CreatedAt: base}); err != nil {
				t.Fatal(err)
			}

			_, err := s.ResealSecrets(ctx, func(v string) (string, error) {
				if v == "bad" {
					return "", store.ErrNotFound
				}

				return "changed", nil
			})
			if err == nil {
				t.Fatal("expected an error")
			}

			if got, _ := s.GetUser(ctx, u.ID); got.MFASecret != "good" {
				t.Fatalf("a failed run must roll back: %q", got.MFASecret)
			}
		},
	}
}
