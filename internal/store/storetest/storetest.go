// Package storetest is the contract test suite every store.Store implementation must pass.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

var (
	base = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ctx  = context.Background()
)

func newUser(t *testing.T, s store.Store, email string) store.User {
	t.Helper()

	u := store.User{ID: ids.New(), Email: email, PasswordHash: "h", CreatedAt: base}
	if err := s.CreateUser(ctx, u); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	return u
}

// newOrg creates an org with its owner.
func newOrg(t *testing.T, s store.Store, name string) (store.Org, store.User) {
	t.Helper()
	u := newUser(t, s, name+"@example.com")

	o := store.Org{ID: ids.NewOrgID(), Name: name, Plan: "free", CreatedAt: base}
	if err := s.CreateOrg(ctx, o); err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}

	if err := s.CreateMembership(ctx, store.Membership{OrgID: o.ID, UserID: u.ID, Role: "owner", CreatedAt: base}); err != nil {
		t.Fatal(err)
	}

	return o, u
}

func newDatabase(t *testing.T, s store.Store, org ids.OrgID, name string, at time.Time) store.Database {
	t.Helper()

	d := store.Database{ID: ids.NewDatabaseID(), OrgID: org, Name: name, MqdbVersion: "0.4.2", State: "creating", Version: 1, Generation: 1, CreatedAt: at, UpdatedAt: at}
	if err := s.CreateDatabase(ctx, d); err != nil {
		t.Fatalf("CreateDatabase: %v", err)
	}

	return d
}

func is(t *testing.T, got, want error) {
	t.Helper()

	if !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Run executes the suite. open must return a fresh, empty store each call.
func Run(t *testing.T, open func(t *testing.T) store.Store) {
	cases := map[string]func(*testing.T, store.Store){
		"an organization has an identity provider of its own, and can require it": func(t *testing.T, s store.Store) {
			u := newUser(t, s, "a@example.com")
			org := ids.OrgID(ids.New())

			if err := s.CreateOrg(ctx, store.Org{ID: org, Name: "acme", Plan: "free", CreatedAt: base}); err != nil {
				t.Fatal(err)
			}

			if _, err := s.GetOrgSSO(ctx, org); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("a provider that was never set: %v", err)
			}

			o := store.OrgSSO{OrgID: org, Issuer: "https://idp.example.com", ClientID: "cid", ClientSecret: "sealed", AuthEndpoint: "https://idp.example.com/a", TokenEndpoint: "https://idp.example.com/t", UserinfoEndpoint: "https://idp.example.com/u", CreatedAt: base, UpdatedAt: base}
			if err := s.PutOrgSSO(ctx, o); err != nil {
				t.Fatal(err)
			}

			if got, err := s.GetOrgSSO(ctx, org); err != nil || got.Issuer != o.Issuer || got.ClientSecret != "sealed" || got.UserinfoEndpoint != o.UserinfoEndpoint || !got.CreatedAt.Equal(base) {
				t.Fatalf("provider: %+v %v", got, err)
			}

			// Setting it again replaces it and keeps when it was first set.
			o.ClientID, o.UpdatedAt, o.CreatedAt = "cid2", base.Add(time.Hour), base.Add(time.Hour)
			if err := s.PutOrgSSO(ctx, o); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetOrgSSO(ctx, org); got.ClientID != "cid2" || !got.CreatedAt.Equal(base) || !got.UpdatedAt.Equal(base.Add(time.Hour)) {
				t.Fatalf("replaced: %+v", got)
			}

			if o, _ := s.GetOrg(ctx, org); o.RequireSSO {
				t.Fatal("required from the start")
			}

			if err := s.SetOrgRequireSSO(ctx, org, true); err != nil {
				t.Fatal(err)
			}

			if o, err := s.GetOrg(ctx, org); err != nil || !o.RequireSSO {
				t.Fatalf("org: %+v %v", o, err)
			}

			// The list of a person's organizations says which of them require it.
			if err := s.CreateMembership(ctx, store.Membership{OrgID: org, UserID: u.ID, Role: store.RoleMember, CreatedAt: base}); err != nil {
				t.Fatal(err)
			}

			if orgs, _, err := s.ListOrgsForUser(ctx, u.ID, store.Page{Size: 10}); err != nil || len(orgs) != 1 || !orgs[0].RequireSSO || orgs[0].Role != store.RoleMember {
				t.Fatalf("orgs of a user: %+v %v", orgs, err)
			}

			// A session made by signing in with it says so, and one that was not does not.
			for i, sso := range []bool{true, false} {
				tok := store.Token{ID: ids.New(), UserID: u.ID, OrgID: org, CreatedAt: base, Kind: store.TokenSession, SSO: sso, Prefix: fmt.Sprint("sp", i), Hash: fmt.Sprint("sh", i), Name: "login"}
				if err := s.CreateToken(ctx, tok); err != nil {
					t.Fatal(err)
				}

				if got, err := s.GetTokenByPrefix(ctx, tok.Prefix); err != nil || got.SSO != sso {
					t.Fatalf("token %d: %+v %v", i, got, err)
				}
			}

			// A token's address limit is kept as written and comes back in order; none comes back as none.
			for i, cidrs := range [][]string{{"203.0.113.0/24", "192.0.2.7/32"}, nil} {
				tok := store.Token{ID: ids.New(), UserID: u.ID, OrgID: org, CreatedAt: base, Kind: store.TokenAPI, AllowedCIDRs: cidrs, Prefix: fmt.Sprint("cp", i), Hash: fmt.Sprint("ch", i), Name: "ci", Scopes: []string{"db:read"}}
				if err := s.CreateToken(ctx, tok); err != nil {
					t.Fatal(err)
				}

				if got, err := s.GetTokenByPrefix(ctx, tok.Prefix); err != nil || !slices.Equal(got.AllowedCIDRs, cidrs) {
					t.Fatalf("token %d: %+v %v", i, got.AllowedCIDRs, err)
				}
			}

			// Identities made through it go with it, and so does the requirement.
			if err := s.CreateIdentity(ctx, store.Identity{Provider: "oidc:" + string(org), Subject: "sub-1", UserID: u.ID, Email: "a@example.com", CreatedAt: base}); err != nil {
				t.Fatal(err)
			}

			if err := s.CreateIdentity(ctx, store.Identity{Provider: "github", Subject: "42", UserID: u.ID, Email: "a@example.com", CreatedAt: base}); err != nil {
				t.Fatal(err)
			}

			if err := s.DeleteOrgSSO(ctx, org); err != nil {
				t.Fatal(err)
			}

			if _, err := s.GetOrgSSO(ctx, org); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("after delete: %v", err)
			}

			if o, _ := s.GetOrg(ctx, org); o.RequireSSO {
				t.Fatal("still required")
			}

			if _, err := s.GetIdentity(ctx, "oidc:"+string(org), "sub-1"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("the identity outlived its provider: %v", err)
			}

			if _, err := s.GetIdentity(ctx, "github", "42"); err != nil {
				t.Fatalf("another provider's identity was removed: %v", err)
			}
		},
		"an organization can require MFA, and sessions say where a user has been": func(t *testing.T, s store.Store) {
			u := newUser(t, s, "a@example.com")
			org := ids.New()
			if err := s.CreateOrg(ctx, store.Org{ID: ids.OrgID(org), Name: "acme", Plan: "free", CreatedAt: base}); err != nil {
				t.Fatal(err)
			}

			if err := s.SetOrgRequireMFA(ctx, ids.OrgID(org), true); err != nil {
				t.Fatal(err)
			}

			if o, err := s.GetOrg(ctx, ids.OrgID(org)); err != nil || !o.RequireMFA {
				t.Fatalf("org: %+v %v", o, err)
			}

			for i, tok := range []store.Token{{Kind: store.TokenSession, IP: "203.0.113.7"}, {Kind: store.TokenSession, IP: "203.0.113.7", LastUsedIP: "198.51.100.9"}, {Kind: store.TokenAPI, IP: "192.0.2.5"}} {
				tok.ID, tok.UserID, tok.OrgID, tok.CreatedAt = ids.New(), u.ID, ids.OrgID(org), base
				tok.Prefix, tok.Hash, tok.Name = fmt.Sprint("p", i), fmt.Sprint("h", i), "login"
				if err := s.CreateToken(ctx, tok); err != nil {
					t.Fatal(err)
				}

				if tok.LastUsedIP != "" {
					if err := s.TouchToken(ctx, tok.ID, base, tok.LastUsedIP); err != nil {
						t.Fatal(err)
					}
				}
			}

			got, err := s.SessionAddresses(ctx, u.ID)
			slices.Sort(got)
			if err != nil || !slices.Equal(got, []string{"198.51.100.9", "203.0.113.7"}) {
				t.Fatalf("addresses: %v %v", got, err)
			}
		},
		"user email is unique": func(t *testing.T, s store.Store) {
			newUser(t, s, "a@example.com")
			is(t, s.CreateUser(ctx, store.User{ID: ids.New(), Email: "a@example.com", PasswordHash: "h", CreatedAt: base}), store.ErrAlreadyExists)
			_, err := s.GetUserByEmail(ctx, "nobody@example.com")
			is(t, err, store.ErrNotFound)
		},
		"email verification token is single use and expires": func(t *testing.T, s store.Store) {
			u := newUser(t, s, "a@example.com")

			tok := store.EmailToken{Hash: "h1", UserID: u.ID, Purpose: "verify", ExpiresAt: base.Add(time.Hour), CreatedAt: base}
			if err := s.PutEmailToken(ctx, tok); err != nil {
				t.Fatal(err)
			}
			_, err := s.ConsumeEmailToken(ctx, "h1", "reset", base)
			is(t, err, store.ErrNotFound) // wrong purpose
			_, err = s.ConsumeEmailToken(ctx, "h1", "verify", base.Add(2*time.Hour))
			is(t, err, store.ErrNotFound) // expired

			uid, err := s.ConsumeEmailToken(ctx, "h1", "verify", base)
			if err != nil || uid != u.ID {
				t.Fatalf("consume: %q %v", uid, err)
			}
			_, err = s.ConsumeEmailToken(ctx, "h1", "verify", base)
			is(t, err, store.ErrNotFound) // already used

			if err := s.MarkEmailVerified(ctx, u.ID, base); err != nil {
				t.Fatal(err)
			}

			got, _ := s.GetUser(ctx, u.ID)
			if got.EmailVerifiedAt == nil {
				t.Fatal("not verified")
			}
		},
		"mfa lifecycle: pending, enable, replay guard, recovery codes, disable": func(t *testing.T, s store.Store) {
			u := newUser(t, s, "a@example.com")
			is(t, s.EnableMFA(ctx, u.ID, base, nil), store.ErrNotFound) // no pending secret

			if err := s.SetMFASecret(ctx, u.ID, "sealed"); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetUser(ctx, u.ID); got.MFASecret != "sealed" || got.MFAEnabledAt != nil {
				t.Fatalf("pending: %+v", got)
			}

			if err := s.EnableMFA(ctx, u.ID, base, []string{"c1", "c2"}); err != nil {
				t.Fatal(err)
			}
			is(t, s.SetMFASecret(ctx, u.ID, "other"), store.ErrConflict) // cannot swap a live secret
			ok, _ := s.AdvanceMFAStep(ctx, u.ID, 100)
			again, _ := s.AdvanceMFAStep(ctx, u.ID, 100)

			older, _ := s.AdvanceMFAStep(ctx, u.ID, 99)
			if !ok || again || older {
				t.Fatalf("step guard: %v %v %v", ok, again, older)
			}
			used, _ := s.UseRecoveryCode(ctx, u.ID, "c1", base)
			twice, _ := s.UseRecoveryCode(ctx, u.ID, "c1", base)

			unknown, _ := s.UseRecoveryCode(ctx, u.ID, "zz", base)
			if !used || twice || unknown {
				t.Fatalf("recovery: %v %v %v", used, twice, unknown)
			}

			if err := s.ReplaceRecoveryCodes(ctx, u.ID, []string{"n1"}); err != nil {
				t.Fatal(err)
			}

			if ok, _ := s.UseRecoveryCode(ctx, u.ID, "c2", base); ok {
				t.Fatal("old code survived regeneration")
			}

			if err := s.DisableMFA(ctx, u.ID); err != nil {
				t.Fatal(err)
			}

			if got, _ := s.GetUser(ctx, u.ID); got.MFASecret != "" || got.MFAEnabledAt != nil {
				t.Fatalf("after disable: %+v", got)
			}
		},
		"org names are unique; memberships are per user": func(t *testing.T, s store.Store) {
			o, owner := newOrg(t, s, "acme")
			is(t, s.CreateOrg(ctx, store.Org{ID: ids.NewOrgID(), Name: "acme", Plan: "free", CreatedAt: base}), store.ErrAlreadyExists)

			u := newUser(t, s, "member@example.com")
			if err := s.CreateMembership(ctx, store.Membership{OrgID: o.ID, UserID: u.ID, Role: "member", CreatedAt: base.Add(time.Second)}); err != nil {
				t.Fatal(err)
			}
			is(t, s.CreateMembership(ctx, store.Membership{OrgID: o.ID, UserID: u.ID, Role: "admin", CreatedAt: base}), store.ErrAlreadyExists)

			if n, _ := s.CountMembers(ctx, o.ID); n != 2 {
				t.Fatalf("members = %d", n)
			}

			if n, _ := s.CountOwners(ctx, o.ID); n != 1 {
				t.Fatalf("owners = %d", n)
			}

			ms, _, err := s.ListMembers(ctx, o.ID, store.Page{Size: 10})
			if err != nil || len(ms) != 2 || ms[0].UserID != owner.ID || ms[1].Email != "member@example.com" {
				t.Fatalf("members: %+v %v", ms, err)
			}

			orgs, _, err := s.ListOrgsForUser(ctx, u.ID, store.Page{Size: 10})
			if err != nil || len(orgs) != 1 || orgs[0].Role != "member" {
				t.Fatalf("orgs: %+v %v", orgs, err)
			}

			if err := s.DeleteMembership(ctx, o.ID, u.ID); err != nil {
				t.Fatal(err)
			}
			_, err = s.GetMembership(ctx, o.ID, u.ID)
			is(t, err, store.ErrNotFound)
		},
		"a token comes with what its use depends on, as it is now": func(t *testing.T, s store.Store) {
			o, u := newOrg(t, s, "acme")
			tok := store.Token{ID: ids.New(), UserID: u.ID, OrgID: o.ID, Name: "n", Prefix: "abcd1234", Hash: "x", Scopes: []string{"db:read"}, DatabaseIDs: []ids.DatabaseID{"d1"}, CreatedAt: base}

			if err := s.CreateToken(ctx, tok); err != nil {
				t.Fatal(err)
			}
			get := func() store.TokenHolder {
				t.Helper()

				h, err := s.GetTokenHolder(ctx, "abcd1234")
				if err != nil {
					t.Fatal(err)
				}

				return h
			}
			must := func(err error) {
				t.Helper()

				if err != nil {
					t.Fatal(err)
				}
			}
			was := get()

			if was.Token.ID != tok.ID || was.Token.Hash != "x" || len(was.Token.DatabaseIDs) != 1 || was.Role != store.RoleOwner ||
				was.Verified || was.MFA || was.UserSuspended || was.AllowedCIDRs != nil || was.RequireMFA || was.RequireSSO || was.OrgSuspended {
				t.Fatalf("%+v", was)
			}
			must(s.MarkEmailVerified(ctx, u.ID, base))
			must(s.SetUserSuspended(ctx, u.ID, true))
			must(s.SetOrgAllowedCIDRs(ctx, o.ID, []string{"10.0.0.0/8", "192.0.2.1/32"}))

			if h := get(); !h.Verified || !h.UserSuspended || !slices.Equal(h.AllowedCIDRs, []string{"10.0.0.0/8", "192.0.2.1/32"}) {
				t.Fatalf("%+v", h)
			}
			must(s.RevokeToken(ctx, o.ID, u.ID, tok.ID, base))

			if get().Token.RevokedAt == nil {
				t.Fatal("not revoked")
			}
			must(s.DeleteMembership(ctx, o.ID, u.ID))

			_, err := s.GetTokenHolder(ctx, "abcd1234")
			is(t, err, store.ErrNotFound)
			_, err = s.GetTokenHolder(ctx, "none")
			is(t, err, store.ErrNotFound)
		},
		"token lookup, listing and revoke are scoped to org and user": func(t *testing.T, s store.Store) {
			a, ua := newOrg(t, s, "aaa")
			b, ub := newOrg(t, s, "bbb")

			tok := store.Token{ID: ids.New(), UserID: ua.ID, OrgID: a.ID, Name: "n", Prefix: "abcd1234", Hash: "x", Scopes: []string{"db:read", "db:write"}, DatabaseIDs: []ids.DatabaseID{"d1", "d2"}, CreatedAt: base}
			if err := s.CreateToken(ctx, tok); err != nil {
				t.Fatal(err)
			}

			got, err := s.GetTokenByPrefix(ctx, "abcd1234")
			if err != nil || len(got.DatabaseIDs) != 2 || got.DatabaseIDs[1] != "d2" {
				t.Fatalf("database ids: %+v %v", got, err)
			}

			if err != nil || len(got.Scopes) != 2 || got.Scopes[1] != "db:write" {
				t.Fatalf("GetTokenByPrefix: %+v %v", got, err)
			}
			is(t, s.RevokeToken(ctx, b.ID, ub.ID, tok.ID, base), store.ErrNotFound) // other org
			is(t, s.RevokeToken(ctx, a.ID, ub.ID, tok.ID, base), store.ErrNotFound) // other user

			if n, _ := s.CountTokens(ctx, a.ID); n != 1 {
				t.Fatalf("tokens = %d", n)
			}

			if l, _, _ := s.ListTokens(ctx, a.ID, ub.ID, store.Page{Size: 10}); len(l) != 0 {
				t.Fatalf("another user's tokens listed: %v", l)
			}

			if err := s.RevokeToken(ctx, a.ID, ua.ID, tok.ID, base); err != nil {
				t.Fatal(err)
			}

			if l, _, _ := s.ListTokens(ctx, a.ID, ua.ID, store.Page{Size: 10}); len(l) != 0 {
				t.Fatalf("revoked token still listed: %v", l)
			}

			if n, _ := s.CountTokens(ctx, a.ID); n != 0 {
				t.Fatalf("tokens = %d", n)
			}
		},
		"database names are unique per org only": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aaa")
			b, _ := newOrg(t, s, "bbb")
			d := newDatabase(t, s, a.ID, "docs", base)
			newDatabase(t, s, b.ID, "docs", base)
			is(t, s.CreateDatabase(ctx, store.Database{ID: ids.NewDatabaseID(), OrgID: a.ID, Name: "docs", MqdbVersion: "0.4.2", State: "creating", Version: 1, Generation: 1, CreatedAt: base, UpdatedAt: base}), store.ErrAlreadyExists)
			// Renaming onto a taken name is rejected; onto a free one it works.
			other := newDatabase(t, s, a.ID, "other", base)
			other.Name, other.Version = "docs", 2
			is(t, s.UpdateDatabase(ctx, other), store.ErrAlreadyExists)

			d.Name, d.Version = "renamed", 2
			if err := s.UpdateDatabase(ctx, d); err != nil {
				t.Fatal(err)
			}

			got, _ := s.GetDatabase(ctx, a.ID, d.ID)
			if got.Name != "renamed" {
				t.Fatalf("name = %q", got.Name)
			}
		},
		"one org cannot see another's rows": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aaa")
			b, _ := newOrg(t, s, "bbb")
			d := newDatabase(t, s, a.ID, "docs", base)

			op := store.Operation{ID: ids.New(), OrgID: a.ID, Type: "create_database", Target: d.ID.Resource(), State: "pending", CreatedAt: base, UpdatedAt: base}
			if err := s.CreateOperation(ctx, op); err != nil {
				t.Fatal(err)
			}

			bk := store.Backup{ID: ids.New(), OrgID: a.ID, DatabaseID: d.ID, Kind: "manual", State: "pending", CreatedAt: base}
			if err := s.CreateBackup(ctx, bk); err != nil {
				t.Fatal(err)
			}
			_, err := s.GetDatabase(ctx, b.ID, d.ID)
			is(t, err, store.ErrNotFound)
			_, err = s.GetOperation(ctx, b.ID, op.ID)
			is(t, err, store.ErrNotFound)
			_, err = s.GetBackup(ctx, b.ID, bk.ID)
			is(t, err, store.ErrNotFound)
			is(t, s.DeleteBackup(ctx, b.ID, bk.ID), store.ErrNotFound)
			_, err = s.CancelOperation(ctx, b.ID, op.ID, base)
			is(t, err, store.ErrNotFound)

			if l, _, _ := s.ListDatabases(ctx, b.ID, store.Page{Size: 10}); len(l) != 0 {
				t.Errorf("databases leaked: %v", l)
			}

			if l, _, _ := s.ListBackups(ctx, b.ID, d.ID, store.Page{Size: 10}); len(l) != 0 {
				t.Errorf("backups leaked: %v", l)
			}

			if n, _ := s.CountDatabases(ctx, b.ID); n != 0 {
				t.Errorf("count leaked: %d", n)
			}
		},
		"update uses optimistic locking": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aaa")
			d := newDatabase(t, s, a.ID, "docs", base)
			next := d

			next.Version, next.Generation, next.MqdbVersion = 2, 2, "0.5.0"
			if err := s.UpdateDatabase(ctx, next); err != nil {
				t.Fatal(err)
			}
			is(t, s.UpdateDatabase(ctx, next), store.ErrConflict)

			got, _ := s.GetDatabase(ctx, a.ID, d.ID)
			if got.Version != 2 || got.MqdbVersion != "0.5.0" {
				t.Fatalf("got %+v", got)
			}
		},
		"deleted database frees its name and stops counting": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aaa")
			d := newDatabase(t, s, a.ID, "docs", base)
			d.Version, d.State = 2, "deleting"
			at := base.Add(time.Minute)

			d.DeletedAt = &at
			if err := s.UpdateDatabase(ctx, d); err != nil {
				t.Fatal(err)
			}
			_, err := s.GetDatabase(ctx, a.ID, d.ID)
			is(t, err, store.ErrNotFound)

			if n, _ := s.CountDatabases(ctx, a.ID); n != 0 {
				t.Fatalf("count = %d", n)
			}
			newDatabase(t, s, a.ID, "docs", base)
		},
		"paging walks every item once in order": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aaa")
			for i := 0; i < 7; i++ {
				// Same timestamp for several rows exercises the id tiebreak.
				newDatabase(t, s, a.ID, fmt.Sprintf("db-%d", i), base.Add(time.Duration(i/3)*time.Second))
			}
			var seen []string
			var after *store.Cursor

			for pages := 0; ; pages++ {
				if pages > 10 {
					t.Fatal("paging did not terminate")
				}

				items, next, err := s.ListDatabases(ctx, a.ID, store.Page{Size: 3, After: after})
				if err != nil {
					t.Fatal(err)
				}

				for _, d := range items {
					seen = append(seen, d.Name)
				}

				if next == nil {
					break
				}
				after = next
			}

			uniq := map[string]bool{}
			for _, n := range seen {
				uniq[n] = true
			}

			if len(seen) != 7 || len(uniq) != 7 {
				t.Fatalf("seen %v", seen)
			}
		},
		"cancel only affects pending operations": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aaa")
			mk := func(state store.OperationState) store.Operation {
				op := store.Operation{ID: ids.New(), OrgID: a.ID, Type: "create_database", Target: "databases/x", State: state, CreatedAt: base, UpdatedAt: base}
				if err := s.CreateOperation(ctx, op); err != nil {
					t.Fatal(err)
				}

				return op
			}
			p, r := mk("pending"), mk("running")

			got, err := s.CancelOperation(ctx, a.ID, p.ID, base)
			if err != nil || got.State != "cancelled" || got.FinishedAt == nil {
				t.Fatalf("cancel pending: %+v %v", got, err)
			}
			_, err = s.CancelOperation(ctx, a.ID, r.ID, base)
			is(t, err, store.ErrConflict)
		},
		"operations filter by target": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aaa")
			for _, target := range []string{"databases/x", "databases/y", "databases/x"} {
				if err := s.CreateOperation(ctx, store.Operation{ID: ids.New(), OrgID: a.ID, Type: "create_backup", Target: target, State: "pending", CreatedAt: base, UpdatedAt: base}); err != nil {
					t.Fatal(err)
				}
			}

			l, _, err := s.ListOperations(ctx, a.ID, "databases/x", store.Page{Size: 10})
			if err != nil || len(l) != 2 {
				t.Fatalf("got %d, %v", len(l), err)
			}
		},
		"idempotency keys are exact and expire": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aaa")

			i := store.Idempotency{OrgID: a.ID, Key: "key-12345", RequestHash: "h1", Response: []byte(`{"a":1}`), CreatedAt: base}
			if err := s.PutIdempotency(ctx, i); err != nil {
				t.Fatal(err)
			}
			is(t, s.PutIdempotency(ctx, i), store.ErrAlreadyExists)

			got, err := s.GetIdempotency(ctx, a.ID, "key-12345", base.Add(-time.Hour))
			if err != nil || string(got.Response) != `{"a":1}` || got.RequestHash != "h1" {
				t.Fatalf("got %+v %v", got, err)
			}
			_, err = s.GetIdempotency(ctx, a.ID, "key-12345", base.Add(time.Hour))
			is(t, err, store.ErrNotFound)

			i.CreatedAt, i.RequestHash = base.Add(25*time.Hour), "h2"
			if err := s.PutIdempotency(ctx, i); err != nil {
				t.Fatalf("expired key not replaced: %v", err)
			}
		},
		"backups count per database": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aaa")

			d1, d2 := newDatabase(t, s, a.ID, "one", base), newDatabase(t, s, a.ID, "two", base)
			for _, d := range []store.Database{d1, d1, d2} {
				if err := s.CreateBackup(ctx, store.Backup{ID: ids.New(), OrgID: a.ID, DatabaseID: d.ID, Kind: "manual", State: "pending", CreatedAt: base}); err != nil {
					t.Fatal(err)
				}
			}

			if n, _ := s.CountBackups(ctx, a.ID, d1.ID); n != 2 {
				t.Fatalf("count = %d", n)
			}
		},
		"tx rolls back on error and commits on success": func(t *testing.T, s store.Store) {
			a, _ := newOrg(t, s, "aaa")
			boom := errors.New("boom")
			err := s.Tx(ctx, func(tx store.Store) error {
				newDatabase(t, tx, a.ID, "rolled-back", base)
				return boom
			})
			is(t, err, boom)

			if n, _ := s.CountDatabases(ctx, a.ID); n != 0 {
				t.Fatalf("rollback failed: %d", n)
			}

			if err := s.Tx(ctx, func(tx store.Store) error {
				if err := tx.LockOrg(ctx, a.ID); err != nil {
					return err
				}
				newDatabase(t, tx, a.ID, "committed", base)

				return nil
			}); err != nil {
				t.Fatal(err)
			}

			if n, _ := s.CountDatabases(ctx, a.ID); n != 1 {
				t.Fatalf("commit failed: %d", n)
			}
		},
	}
	for name, fn := range jobCases() {
		cases[name] = fn
	}

	for name, fn := range usageCases() {
		cases[name] = fn
	}

	for name, fn := range insightCases() {
		cases[name] = fn
	}

	for name, fn := range backupCases() {
		cases[name] = fn
	}

	for name, fn := range observabilityCases() {
		cases[name] = fn
	}

	for name, fn := range instanceCases() {
		cases[name] = fn
	}

	for name, fn := range invitationCases() {
		cases[name] = fn
	}

	for name, fn := range reviewCases() {
		cases[name] = fn
	}

	for name, fn := range alertCases() {
		cases[name] = fn
	}

	for name, fn := range accessCases() {
		cases[name] = fn
	}

	for name, fn := range checkCases() {
		cases[name] = fn
	}

	for name, fn := range savedQueryCases() {
		cases[name] = fn
	}

	for name, fn := range ciTrustCases() {
		cases[name] = fn
	}

	for name, fn := range adminCases() {
		cases[name] = fn
	}

	for name, fn := range usageAlertCases() {
		cases[name] = fn
	}

	for name, fn := range webhookCases() {
		cases[name] = fn
	}

	for name, fn := range identityCases() {
		cases[name] = fn
	}

	for name, fn := range sessionCases() {
		cases[name] = fn
	}

	for name, fn := range resealCases() {
		cases[name] = fn
	}

	for name, fn := range passwordCases() {
		cases[name] = fn
	}

	for name, fn := range opCases() {
		cases[name] = fn
	}

	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			t.Cleanup(func() { s.Close() })
			fn(t, s)
		})
	}
}
