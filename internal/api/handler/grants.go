package handler

// What a person does about applications: deciding on the consent page, and ending access.

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

// person returns the caller if it is someone signed in, not a token made for code: allowing an
// application must not be something a leaked API token can do.
func person(ctx context.Context) (*principal, error) {
	p, err := needUser(ctx, true)
	if err != nil {
		return nil, err
	}

	if !p.signedIn() {
		return nil, errForbidden("sign in with your password or provider to manage applications; a session made with an API token does not count")
	}

	return p, nil
}

func (s *Server) openAuthzRequest(sealed string) (authzRequest, error) {
	var req authzRequest
	invalid := newError(400, problem.BadRequest, "Bad Request", "this authorization request is not valid any more; connect again from the application")

	if s.issuer == "" {
		return req, invalid
	}

	plain, err := s.cfg.Sealer.Open(sealed)
	if err != nil || json.Unmarshal([]byte(plain), &req) != nil || req.Purpose != authzPurpose || !s.cfg.Now().Before(req.ExpiresAt) {
		return req, invalid
	}

	return req, nil
}

func (s *Server) GetAuthorizationRequest(ctx context.Context, r gen.GetAuthorizationRequestRequestObject) (gen.GetAuthorizationRequestResponseObject, error) {
	p, err := person(ctx)
	if err != nil {
		return nil, err
	}

	req, err := s.openAuthzRequest(r.Params.Request)
	if err != nil {
		return nil, err
	}

	org, err := s.cfg.Store.GetOrg(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}

	u, err := url.Parse(req.RedirectURI)
	if err != nil {
		return nil, err
	}

	out := gen.GetAuthorizationRequest200JSONResponse{ClientName: req.ClientName, RedirectHost: u.Host, Loopback: loopbackHost(u.Hostname()),
		WriteRequested: req.Write, OrgId: string(org.ID), OrgName: org.Name}
	out.ClientDomain = clientDomain(req.ClientID)

	if req.Database != "" {
		out.Database = &req.Database
	}

	return out, nil
}

// clientDomain is who runs a client known by the address of its own description; nil for one
// that registered itself.
func clientDomain(id string) *string {
	if u, err := url.Parse(id); err == nil && u.Scheme == "https" {
		return &u.Host
	}

	return nil
}

func (s *Server) DecideAuthorizationRequest(ctx context.Context, r gen.DecideAuthorizationRequestRequestObject) (gen.DecideAuthorizationRequestResponseObject, error) {
	p, err := person(ctx)
	if err != nil {
		return nil, err
	}

	req, err := s.openAuthzRequest(r.Body.Request)
	if err != nil {
		return nil, err
	}

	if !r.Body.Approve {
		return gen.DecideAuthorizationRequest200JSONResponse{RedirectTo: redirectWith(s.issuer, req.RedirectURI, req.State, "error", "access_denied")}, nil
	}

	if err := s.needConfirmed(ctx, p); err != nil {
		return nil, err
	}

	var databases []string
	if r.Body.DatabaseIds != nil {
		for _, id := range *r.Body.DatabaseIds {
			if _, err := s.cfg.Store.GetDatabase(ctx, p.OrgID, ids.DatabaseID(id)); errors.Is(err, store.ErrNotFound) || !p.mayUse(ids.DatabaseID(id)) {
				return nil, errInvalid("database_ids", "no such database: "+id)
			} else if err != nil {
				return nil, err
			}
			databases = append(databases, id)
		}
	}

	scopes := []string{string(gen.DbRead)}
	if req.Write && r.Body.Write != nil && *r.Body.Write {
		scopes = append(scopes, string(gen.DbWrite))
	}

	now := s.cfg.Now()
	g := store.OAuthGrant{ID: ids.New(), UserID: p.UserID, OrgID: p.OrgID, ClientID: req.ClientID, ClientName: req.ClientName,
		Scopes: scopes, DatabaseIDs: ids.DatabaseIDs(databases), CreatedAt: now}

	var code string
	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.CreateOAuthGrant(ctx, g); err != nil {
			return err
		}
		var err error
		code, err = s.newSecret(ctx, tx, store.OAuthSecret{Kind: store.OAuthCode, GrantID: g.ID, RedirectURI: req.RedirectURI,
			Challenge: req.Challenge, ExpiresAt: now.Add(codeTTL)})
		if err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditGrantCreate, "grants/"+g.ID,
			"client "+req.ClientName+" scopes "+strings.Join(scopes, ",")+" databases "+strings.Join(databases, ","))
	})
	if err != nil {
		return nil, err
	}

	publisher := ""
	if d := clientDomain(req.ClientID); d != nil {
		publisher = *d
	}
	s.notifyConnected(ctx, p.UserID, p.OrgID, req.ClientName, publisher, len(databases), slices.Contains(scopes, string(gen.DbWrite)))

	return gen.DecideAuthorizationRequest200JSONResponse{RedirectTo: redirectWith(s.issuer, req.RedirectURI, req.State, "code", code)}, nil
}

func (s *Server) ListGrants(ctx context.Context, _ gen.ListGrantsRequestObject) (gen.ListGrantsResponseObject, error) {
	p, err := person(ctx)
	if err != nil {
		return nil, err
	}

	grants, err := s.cfg.Store.ListOAuthGrants(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	out := gen.ListGrants200JSONResponse{Items: []gen.Grant{}}
	for _, g := range grants {
		if g.LastUsedAt != nil && s.cfg.Now().Sub(*g.LastUsedAt) >= grantIdle || s.cfg.Now().Sub(g.CreatedAt) >= grantMax {
			continue // it can no longer be refreshed
		}
		item := gen.Grant{Id: g.ID, ClientName: g.ClientName, OrgId: string(g.OrgID), DatabaseIds: append([]gen.Uuid{}, ids.Strings(g.DatabaseIDs)...),
			CreateTime: g.CreatedAt, LastUseTime: g.LastUsedAt}
		for _, sc := range g.Scopes {
			item.Scopes = append(item.Scopes, gen.Scope(sc))
		}
		out.Items = append(out.Items, item)
	}

	return out, nil
}

func (s *Server) RevokeGrant(ctx context.Context, r gen.RevokeGrantRequestObject) (gen.RevokeGrantResponseObject, error) {
	p, err := person(ctx)
	if err != nil {
		return nil, err
	}

	g, err := s.cfg.Store.GetOAuthGrant(ctx, r.Id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (g.UserID != p.UserID || g.RevokedAt != nil)) {
		return nil, errNotFound("grant")
	} else if err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.RevokeOAuthGrant(ctx, g.ID, s.cfg.Now()); err != nil {
			return err
		}

		return s.audit(ctx, tx, g.OrgID, p.UserID, store.AuditGrantRevoke, "grants/"+g.ID, "client "+g.ClientName)
	})
	if err != nil {
		return nil, err
	}

	return gen.RevokeGrant204Response{}, nil
}
