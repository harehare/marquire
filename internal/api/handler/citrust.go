package handler

// Access for CI without a stored secret: a member says which GitHub repository's workflows may
// act for them on which databases, and a workflow exchanges the identity token GitHub gives it for
// a short-lived access token.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/oauth"
	"github.com/harehare/marquire/internal/store"
)

const (
	ciTokenTTL = time.Hour
	// maxCITrusts is per organization.
	maxCITrusts = 20
)

func toCITrust(t store.CITrust) gen.CiTrust {
	out := gen.CiTrust{Id: t.ID, Repository: t.Repository, CreateTime: t.CreatedAt, LastUsedTime: t.LastUsedAt, DatabaseIds: ids.Strings(t.DatabaseIDs)}
	for _, s := range t.Scopes {
		out.Scopes = append(out.Scopes, gen.Scope(s))
	}

	if t.Ref != "" {
		out.Ref = &t.Ref
	}

	if t.Environment != "" {
		out.Environment = &t.Environment
	}

	return out
}

func (s *Server) ListCiTrusts(ctx context.Context, _ gen.ListCiTrustsRequestObject) (gen.ListCiTrustsResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	all, err := s.cfg.Store.ListCITrusts(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}
	out := gen.CiTrustList{Items: []gen.CiTrust{}}

	for _, t := range all {
		if t.UserID == p.UserID || p.has(gen.OrgAdmin) {
			out.Items = append(out.Items, toCITrust(t))
		}
	}

	return gen.ListCiTrusts200JSONResponse(out), nil
}

// CreateCiTrust is making a token by other means, and is held to what making one is: no scope the
// caller does not hold, and no database it cannot reach.
func (s *Server) CreateCiTrust(ctx context.Context, req gen.CreateCiTrustRequestObject) (gen.CreateCiTrustResponseObject, error) {
	p, err := needUser(ctx, true)
	if err != nil {
		return nil, err
	}

	if err := s.needConfirmed(ctx, p); err != nil { // it makes tokens too
		return nil, err
	}

	if s.cfg.PublicURL == "" {
		return nil, errConflict("this service does not know its public address (MARQUIRE_PUBLIC_URL), which identity tokens have to name")
	}
	b := req.Body
	t := store.CITrust{ID: ids.New(), OrgID: p.OrgID, UserID: p.UserID, Repository: b.Repository, CreatedAt: s.cfg.Now()}

	if b.Ref != nil {
		t.Ref = strings.TrimSpace(*b.Ref)
	}

	if b.Environment != nil {
		t.Environment = strings.TrimSpace(*b.Environment)
	}

	for _, sc := range b.Scopes {
		if sc == gen.OrgAdmin {
			return nil, errInvalid("scopes", "a CI trust cannot grant org:admin")
		}

		if !p.has(sc) || !slices.Contains(roleScopes(p.Role), string(sc)) {
			return nil, errForbidden("cannot grant scope " + string(sc))
		}
		t.Scopes = append(t.Scopes, string(sc))
	}

	for _, id := range b.DatabaseIds {
		if !p.mayUse(ids.DatabaseID(id)) {
			return nil, errForbidden("this token cannot reach database " + id)
		}

		if _, err := s.cfg.Store.GetDatabase(ctx, p.OrgID, ids.DatabaseID(id)); errors.Is(err, store.ErrNotFound) {
			return nil, errInvalid("database_ids", "no such database: "+id)
		} else if err != nil {
			return nil, err
		}
		t.DatabaseIDs = append(t.DatabaseIDs, ids.DatabaseID(id))
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		have, err := tx.ListCITrusts(ctx, p.OrgID)
		if err != nil {
			return err
		}

		if len(have) >= maxCITrusts {
			return errQuota("CI trusts", maxCITrusts)
		}

		if err := tx.CreateCITrust(ctx, t); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditCITrustCreate, "ci-trusts/"+t.ID,
			"repository "+t.Repository+" ref "+t.Ref+" environment "+t.Environment+" scopes "+strings.Join(t.Scopes, ",")+" databases "+strings.Join(ids.Strings(t.DatabaseIDs), ","))
	})
	if err != nil {
		return nil, err
	}

	return gen.CreateCiTrust201JSONResponse(toCITrust(t)), nil
}

func (s *Server) DeleteCiTrust(ctx context.Context, req gen.DeleteCiTrustRequestObject) (gen.DeleteCiTrustResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		t, err := tx.GetCITrust(ctx, req.Id)
		if err != nil {
			return err
		}

		if t.OrgID != p.OrgID || (t.UserID != p.UserID && !p.has(gen.OrgAdmin)) {
			return store.ErrNotFound
		}

		if err := tx.DeleteCITrust(ctx, p.OrgID, t.ID, s.cfg.Now()); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditCITrustDelete, "ci-trusts/"+t.ID, "repository "+t.Repository)
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("CI trust")
	} else if err != nil {
		return nil, err
	}

	return gen.DeleteCiTrust204Response{}, nil
}

// ExchangeGithubToken needs no sign-in: the identity token is the credential.
func (s *Server) ExchangeGithubToken(ctx context.Context, req gen.ExchangeGithubTokenRequestObject) (gen.ExchangeGithubTokenResponseObject, error) {
	ip := callerKey(ctx)
	if ok, wait := s.lim.ciIP.Allow(ip); !ok {
		return nil, errTooMany(wait)
	}
	// What is said before the signature is checked and the repository matched does not tell
	// whether there is such a trust.
	refuse := func(why string) (gen.ExchangeGithubTokenResponseObject, error) {
		s.lim.ciIP.Fail(ip)
		return nil, errForbidden("the identity token is not accepted: " + why)
	}

	if s.cfg.PublicURL == "" {
		return nil, errNotFound("CI trust")
	}

	claims, err := s.github.Verify(ctx, req.Body.IdToken, strings.TrimRight(s.cfg.PublicURL, "/"))
	if errors.Is(err, oauth.ErrKeys) {
		s.cfg.Logger.WarnContext(ctx, "cannot verify a CI identity token", "error", err)
		return nil, errUnavailable()
	} else if err != nil {
		return refuse(err.Error())
	}

	const noTrust = "no trust of that ID names this repository"

	t, err := s.cfg.Store.GetCITrust(ctx, req.Body.TrustId)
	if errors.Is(err, store.ErrNotFound) {
		return refuse(noTrust)
	} else if err != nil {
		return nil, err
	}

	switch {
	case !strings.EqualFold(t.Repository, claims.Repository):
		return refuse(noTrust)
	case t.RepositoryID != "" && t.RepositoryID != claims.RepositoryID:
		return refuse("the repository of that name is not the one first trusted; make the trust again")
	case t.Ref != "" && t.Ref != claims.Ref:
		return refuse("the trust is only for ref " + t.Ref)
	case t.Environment != "" && t.Environment != claims.Environment:
		return refuse("the trust is only for environment " + t.Environment)
	}

	if ok, wait := s.lim.ciTrust.Allow(t.ID); !ok {
		return nil, errTooMany(wait)
	}
	s.lim.ciTrust.Fail(t.ID) // every token counts

	var tok gen.TokenCreated

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		// The member the token acts for still has to be one, and to be let in.
		if _, err := tx.GetMembership(ctx, t.OrgID, t.UserID); err != nil {
			return err
		}

		now := s.cfg.Now()
		if err := tx.UseCITrust(ctx, t.ID, claims.RepositoryID, now); err != nil {
			return err
		}

		if err := tx.DeleteExpiredGrantTokens(ctx, t.ID, now); err != nil {
			return err
		}
		secret, prefix := auth.NewToken()
		exp := now.Add(ciTokenTTL)
		row := store.Token{ID: ids.New(), UserID: t.UserID, OrgID: t.OrgID, Name: "GitHub Actions " + t.Repository, Prefix: prefix, Hash: s.cfg.Hasher.Hash(secret),
			Scopes: t.Scopes, DatabaseIDs: t.DatabaseIDs, CreatedAt: now, ExpiresAt: &exp, Kind: store.TokenCI, GrantID: t.ID}

		if err := tx.CreateToken(ctx, row); err != nil {
			return err
		}
		tok = gen.TokenCreated{Token: toToken(row), Secret: secret}

		return s.audit(ctx, tx, t.OrgID, t.UserID, store.AuditCITokenIssue, "ci-trusts/"+t.ID, "repository "+claims.Repository+" ref "+claims.Ref+" run "+claims.RunID)
	})
	if errors.Is(err, store.ErrNotFound) {
		return refuse(noTrust)
	} else if err != nil {
		return nil, err
	}

	return gen.ExchangeGithubToken201JSONResponse(tok), nil
}
