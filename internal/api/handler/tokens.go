package handler

import (
	"context"
	"errors"
	"github.com/harehare/marquire/internal/ids"
	"slices"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// within is what a role leaves of scopes.
func within(scopes []gen.Scope, role store.Role) []gen.Scope {
	allowed := roleScopes(role)
	return slices.DeleteFunc(scopes, func(sc gen.Scope) bool { return !slices.Contains(allowed, string(sc)) })
}

func toToken(t store.Token) gen.Token {
	out := gen.Token{Id: t.ID, OrgId: string(t.OrgID), Name: t.Name, Prefix: t.Prefix, CreateTime: t.CreatedAt, ExpireTime: t.ExpiresAt, LastUsedTime: t.LastUsedAt}
	for _, sc := range t.Scopes {
		out.Scopes = append(out.Scopes, gen.Scope(sc))
	}

	if len(t.DatabaseIDs) > 0 {
		dbs := ids.Strings(t.DatabaseIDs)
		out.DatabaseIds = &dbs
	}

	if len(t.AllowedCIDRs) > 0 {
		c := append([]string{}, t.AllowedCIDRs...)
		out.AllowedCidrs = &c
	}

	return out
}

// tokenCIDRs reads the addresses a new token is limited to, in their canonical form. A session is
// the person's own sign-in and moves with them, so it takes none.
func tokenCIDRs(raw *[]string, kind string) ([]string, error) {
	if raw == nil || len(*raw) == 0 {
		return nil, nil
	}

	if kind != store.TokenAPI {
		return nil, errInvalid("allowed_cidrs", "only an API token can be limited to addresses")
	}

	var out []string

	seen := map[string]bool{}

	for _, r := range *raw {
		c, ok := parseCIDR(r)
		if !ok {
			return nil, errInvalid("allowed_cidrs", "not an address or CIDR range: "+r)
		}

		if !seen[c.String()] {
			seen[c.String()] = true
			out = append(out, c.String())
		}
	}

	return out, nil
}

func (s *Server) ListTokens(ctx context.Context, req gen.ListTokensRequestObject) (gen.ListTokensResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	page, err := pageFrom(req.Params.PageSize, req.Params.PageToken)
	if err != nil {
		return nil, err
	}

	items, next, err := s.cfg.Store.ListTokens(ctx, p.OrgID, p.UserID, page)
	if err != nil {
		return nil, err
	}

	out := gen.TokenList{Items: make([]gen.Token, 0, len(items)), NextPageToken: nextToken(next)}
	for _, t := range items {
		out.Items = append(out.Items, toToken(t))
	}

	return gen.ListTokens200JSONResponse(out), nil
}

// CreateToken mints a token for the caller. It can never carry a scope the caller's own token
// lacks, nor one the caller's role in the target org forbids.
func (s *Server) CreateToken(ctx context.Context, req gen.CreateTokenRequestObject) (gen.CreateTokenResponseObject, error) {
	p, err := needUser(ctx, true)
	if err != nil {
		return nil, err
	}

	orgID, role := p.OrgID, p.Role
	// In an organization that refuses the caller, only moving to another one is possible.
	switching := req.Body.OrgId != nil && ids.OrgID(*req.Body.OrgId) != p.OrgID && req.Body.Kind != nil && string(*req.Body.Kind) == store.TokenSession
	if p.refusedIP != "" && !switching {
		return nil, errAddress(p.refusedIP)
	}

	if p.needsMFA && !switching {
		return nil, errOrgMFA()
	}

	if p.needsSSO && !switching {
		return nil, errOrgSSO(p.OrgID)
	}

	if req.Body.OrgId != nil && ids.OrgID(*req.Body.OrgId) != p.OrgID {
		m, err := s.cfg.Store.GetMembership(ctx, ids.OrgID(*req.Body.OrgId), p.UserID)
		if err != nil {
			return nil, errForbidden("you are not a member of that organization")
		}
		orgID, role = m.OrgID, m.Role
	}
	allowed := roleScopes(role)
	// A session made from a sign-in may hold all that one holds: the role limits both on each request.
	following := req.Body.Kind != nil && string(*req.Body.Kind) == store.TokenSession && p.signedIn()
	var scopes []string

	for _, sc := range req.Body.Scopes {
		if following && covers(p.held, sc) {
			// granted
		} else if !p.has(sc) || !slices.Contains(allowed, string(sc)) {
			return nil, errForbidden("cannot grant scope " + string(sc))
		}

		if !slices.Contains(scopes, string(sc)) {
			scopes = append(scopes, string(sc))
		}
	}
	var dbIDs []string

	if req.Body.DatabaseIds != nil && len(*req.Body.DatabaseIds) > 0 {
		if slices.Contains(scopes, string(gen.OrgAdmin)) {
			return nil, errInvalid("database_ids", "a token limited to databases cannot hold org:admin")
		}

		for _, id := range *req.Body.DatabaseIds {
			if !p.mayUse(ids.DatabaseID(id)) {
				return nil, errForbidden("this token cannot reach database " + id)
			}

			if _, err := s.cfg.Store.GetDatabase(ctx, orgID, ids.DatabaseID(id)); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return nil, errInvalid("database_ids", "no such database: "+id)
				}

				return nil, err
			}

			if !slices.Contains(dbIDs, id) {
				dbIDs = append(dbIDs, id)
			}
		}
	}
	var exp *time.Time

	if d := req.Body.ExpiresInDays; d != nil {
		t := s.cfg.Now().AddDate(0, 0, *d)
		exp = &t
	}
	kind := store.TokenAPI

	if req.Body.Kind != nil && *req.Body.Kind == gen.TokenCreateKindSession {
		if exp == nil {
			return nil, errInvalid("expires_in_days", "a session must expire")
		}
		kind = store.TokenSession
	}
	cidrs, err := tokenCIDRs(req.Body.AllowedCidrs, kind)
	if err != nil {
		return nil, err
	}
	var tok gen.TokenCreated

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		org, err := tx.GetOrg(ctx, orgID)
		if err != nil {
			return err
		}

		if err := tx.LockOrg(ctx, orgID); err != nil {
			return err
		}

		if kind == store.TokenAPI {
			n, err := tx.CountTokens(ctx, orgID)
			if err != nil {
				return err
			}

			if limit := plan.For(org.Plan, org.LimitOverrides).MaxTokens; n >= limit {
				return errQuota("active tokens", limit)
			}
		}
		// A session made from a session is as much a person's; one made with an API token is not.
		tok, err = s.issueTokenVia(ctx, tx, kind, p.UserID, orgID, req.Body.Name, scopes, dbIDs, exp, false, kind == store.TokenSession && p.signedIn(), cidrs...)

		return err
	})
	if err != nil {
		return nil, err
	}
	tok.Token.Scopes = within(tok.Token.Scopes, role)

	return gen.CreateToken201JSONResponse(tok), nil
}

func (s *Server) RevokeToken(ctx context.Context, req gen.RevokeTokenRequestObject) (gen.RevokeTokenResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.RevokeToken(ctx, p.OrgID, p.UserID, req.Id, s.cfg.Now()); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditTokenRevoke, "tokens/"+req.Id, "")
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("token")
	} else if err != nil {
		return nil, err
	}

	return gen.RevokeToken204Response{}, nil
}
