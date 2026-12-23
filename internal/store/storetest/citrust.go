package storetest

import (
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func ciTrustCases() map[string]func(*testing.T, store.Store) {
	return map[string]func(*testing.T, store.Store){
		"a CI trust is pinned to one repository and takes its tokens with it": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			tr := store.CITrust{ID: ids.New(), OrgID: o.ID, UserID: u.ID, Repository: "a/b", Ref: "refs/heads/main",
				Scopes: []string{"db:read", "db:write"}, DatabaseIDs: []ids.DatabaseID{ids.NewDatabaseID()}, CreatedAt: base}

			if err := s.CreateCITrust(ctx, tr); err != nil {
				t.Fatal(err)
			}

			got, err := s.ListCITrusts(ctx, o.ID)
			if err != nil || len(got) != 1 || got[0].Ref != tr.Ref || len(got[0].Scopes) != 2 || got[0].DatabaseIDs[0] != tr.DatabaseIDs[0] || got[0].LastUsedAt != nil {
				t.Fatalf("%+v %v", got, err)
			}

			for _, at := range []time.Duration{time.Minute, time.Hour} {
				if err := s.UseCITrust(ctx, tr.ID, "42", base.Add(at)); err != nil {
					t.Fatal(err)
				}
			}
			is(t, s.UseCITrust(ctx, tr.ID, "43", base), store.ErrNotFound)

			tok := store.Token{ID: ids.New(), UserID: u.ID, OrgID: o.ID, Name: "ci", Prefix: "ciprefix", Hash: "h", Scopes: tr.Scopes, CreatedAt: base, Kind: store.TokenCI, GrantID: tr.ID}
			if err := s.CreateToken(ctx, tok); err != nil {
				t.Fatal(err)
			}

			if n, err := s.CountTokens(ctx, o.ID); err != nil || n != 0 {
				t.Fatalf("a CI token counts: %d %v", n, err)
			}

			is(t, s.DeleteCITrust(ctx, "another-org", tr.ID, base), store.ErrNotFound)

			if err := s.DeleteCITrust(ctx, o.ID, tr.ID, base); err != nil {
				t.Fatal(err)
			}

			if got, err := s.GetTokenByPrefix(ctx, "ciprefix"); err != nil || got.RevokedAt == nil {
				t.Fatalf("the token outlives its trust: %+v %v", got, err)
			}
			_, err = s.GetCITrust(ctx, tr.ID)
			is(t, err, store.ErrNotFound)
		},
	}
}
