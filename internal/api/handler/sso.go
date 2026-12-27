package handler

// Single sign-on for one organization: an OpenID Connect provider its administrators register,
// signing in with it, and the requirement that members do.
//
// The provider's own flow is the one the global providers (GitHub, Google) use, with the same
// sealed cookie and the same one-time code. What differs is who is trusted. A global provider is
// trusted by the service to say whose address is whose. An organization's provider is trusted by
// that organization only, so it can never be taken to name a person: the first sign-in has to be
// made by the person themselves, signed in, linking it to their account (intent link). After that
// the provider's stable subject, not an address, says who is who.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/oauth"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/webhook"
)

func ssoKey(org ids.OrgID) string { return "oidc:" + string(org) }

// ssoURLs are the address to register with the provider and the one members sign in at. Both are
// empty when the service does not know its public address.
func (s *Server) ssoURLs(org ids.OrgID) (callback, login string) {
	if s.cfg.PublicURL == "" {
		return "", ""
	}
	base := strings.TrimRight(s.cfg.PublicURL, "/")

	return base + "/v1/sso/" + string(org) + "/callback", base + "/login?sso_org=" + string(org)
}

func (s *Server) toOrgSso(org store.Org, c *store.OrgSSO) gen.OrgSso {
	callback, login := s.ssoURLs(org.ID)
	out := gen.OrgSso{CallbackUrl: callback, LoginUrl: login, Required: org.RequireSSO}

	if c != nil {
		out.Configured, out.Issuer, out.ClientId, out.UpdateTime = true, &c.Issuer, &c.ClientID, &c.UpdatedAt
	}

	return out
}

func (s *Server) checkSSOURL(u string) error { return webhook.ValidateURL(u, s.cfg.SSOAllowPrivate) }

// ssoProvider builds the provider an organization signs in with. A missing one reads as no such
// organization, so that the sign-in page does not say which organizations exist.
func (s *Server) ssoProvider(ctx context.Context, org ids.OrgID) (*oauth.OIDC, error) {
	if s.cfg.PublicURL == "" {
		return nil, errNotFound("single sign-on")
	}

	c, err := s.cfg.Store.GetOrgSSO(ctx, org)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("single sign-on")
	} else if err != nil {
		return nil, err
	}

	secret, err := s.cfg.Sealer.Open(c.ClientSecret)
	if err != nil {
		return nil, err
	}

	return &oauth.OIDC{
		Config: oauth.Config{ClientID: c.ClientID, ClientSecret: secret, HTTP: s.cfg.SSOClient}, Key: ssoKey(org),
		Endpoints: oauth.Endpoints{Auth: c.AuthEndpoint, Token: c.TokenEndpoint, Userinfo: c.UserinfoEndpoint},
	}, nil
}

func (s *Server) GetOrgSso(ctx context.Context, req gen.GetOrgSsoRequestObject) (gen.GetOrgSsoResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	org, err := s.cfg.Store.GetOrg(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}

	c, err := s.cfg.Store.GetOrgSSO(ctx, p.OrgID)
	if errors.Is(err, store.ErrNotFound) {
		return gen.GetOrgSso200JSONResponse(s.toOrgSso(org, nil)), nil
	} else if err != nil {
		return nil, err
	}

	return gen.GetOrgSso200JSONResponse(s.toOrgSso(org, &c)), nil
}

func (s *Server) SetOrgSso(ctx context.Context, req gen.SetOrgSsoRequestObject) (gen.SetOrgSsoResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	if err := s.needConfirmed(ctx, p); err != nil {
		return nil, err
	}
	b := req.Body
	issuer := strings.TrimRight(strings.TrimSpace(b.Issuer), "/")
	clientID := strings.TrimSpace(b.ClientId)

	if err := s.checkSSOURL(issuer); err != nil {
		return nil, errInvalid("issuer", err.Error())
	}

	if clientID == "" {
		return nil, errInvalid("client_id", "give the client ID the provider registered for this service")
	}

	have, err := s.cfg.Store.GetOrgSSO(ctx, p.OrgID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	exists := err == nil
	sealed := have.ClientSecret

	switch {
	case b.ClientSecret != nil && *b.ClientSecret != "":
		if sealed, err = s.cfg.Sealer.Seal(*b.ClientSecret); err != nil {
			return nil, err
		}
	case !exists || have.Issuer != issuer:
		return nil, errInvalid("client_secret", "give the client secret the provider registered for this service")
	}

	// Read the provider's own account of itself now, so that a mistyped address is found here and
	// not by the first person to sign in.
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	ep, err := oauth.Discover(dctx, s.cfg.SSOClient, issuer, s.checkSSOURL)
	if err != nil {
		return nil, errInvalid("issuer", "cannot use this provider: "+err.Error())
	}

	now := s.cfg.Now()
	row := store.OrgSSO{OrgID: p.OrgID, Issuer: issuer, ClientID: clientID, ClientSecret: sealed,
		AuthEndpoint: ep.Auth, TokenEndpoint: ep.Token, UserinfoEndpoint: ep.Userinfo, CreatedAt: now, UpdatedAt: now}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		// A different provider does not know the people the old one did.
		if exists && have.Issuer != issuer {
			if err := tx.DeleteOrgSSO(ctx, p.OrgID); err != nil {
				return err
			}
		}

		if err := tx.PutOrgSSO(ctx, row); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditOrgSSOSet, p.OrgID.Resource(), issuer)
	})
	if err != nil {
		return nil, err
	}

	if !exists || have.Issuer != issuer || have.ClientID != clientID || have.ClientSecret != sealed {
		change := "The identity provider for single sign-on was set.\n\nIssuer:    " + strconv.Quote(issuer) + "\nClient ID: " + strconv.Quote(clientID)
		if exists && have.Issuer != issuer {
			change += "\nBefore:    " + strconv.Quote(have.Issuer) + "\n\nMembers have to link the new provider, and single sign-on is no longer required until it is turned on again."
		}
		s.notifyOrgSecurity(ctx, p, "", change)
	}

	org, err := s.cfg.Store.GetOrg(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}

	got, err := s.cfg.Store.GetOrgSSO(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}

	return gen.SetOrgSso200JSONResponse(s.toOrgSso(org, &got)), nil
}

func (s *Server) DeleteOrgSso(ctx context.Context, req gen.DeleteOrgSsoRequestObject) (gen.DeleteOrgSsoResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	if err := s.needConfirmed(ctx, p); err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if _, err := tx.GetOrgSSO(ctx, p.OrgID); err != nil {
			return err
		}

		if err := tx.DeleteOrgSSO(ctx, p.OrgID); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditOrgSSODelete, p.OrgID.Resource(), "")
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("single sign-on")
	} else if err != nil {
		return nil, err
	}

	s.notifyOrgSecurity(ctx, p, "", "The identity provider for single sign-on was removed. Single sign-on is not required any more.")

	return gen.DeleteOrgSso204Response{}, nil
}

func (s *Server) SetSsoRequirement(ctx context.Context, req gen.SetSsoRequirementRequestObject) (gen.SetSsoRequirementResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	if err := s.needConfirmed(ctx, p); err != nil {
		return nil, err
	}

	what := "not required"
	if req.Body.Required {
		what = "required"
	}

	was := req.Body.Required
	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return err
		}
		was = org.RequireSSO

		if _, err := tx.GetOrgSSO(ctx, p.OrgID); errors.Is(err, store.ErrNotFound) {
			return errConflict("set the organization's identity provider first")
		} else if err != nil {
			return err
		}

		// Whoever turns it on has signed in with it: that shows it works, and keeps them in.
		if req.Body.Required {
			have, err := tx.ListIdentities(ctx, p.UserID)
			if err != nil {
				return err
			}

			linked := false

			for _, i := range have {
				linked = linked || i.Provider == ssoKey(p.OrgID)
			}

			if !linked {
				return errInvalid("required", "link the provider to your own account first, and check that you can sign in with it")
			}
		}

		if err := tx.SetOrgRequireSSO(ctx, p.OrgID, req.Body.Required); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditOrgRequireSSO, p.OrgID.Resource(), what)
	})
	if err != nil {
		return nil, err
	}

	if was != req.Body.Required {
		s.notifyOrgSecurity(ctx, p, "", "Single sign-on is now "+what+" of the members.")
	}

	return gen.SetSsoRequirement200JSONResponse{Required: req.Body.Required}, nil
}

func (s *Server) StartSso(ctx context.Context, req gen.StartSsoRequestObject) (gen.StartSsoResponseObject, error) {
	ip := callerKey(ctx)
	if ok, wait := s.lim.oauthIP.Allow(ip); !ok {
		return nil, errTooMany(wait)
	}
	s.lim.oauthIP.Fail(ip) // every attempt counts

	p, err := s.ssoProvider(ctx, ids.OrgID(req.Id))
	if err != nil {
		return nil, err
	}

	loc, cookie, err := s.begin(p, intentLogin, "")
	if err != nil {
		return nil, err
	}

	return gen.StartSso302Response{Headers: gen.StartSso302ResponseHeaders{Location: &loc, SetCookie: &cookie}}, nil
}

func (s *Server) LinkSso(ctx context.Context, req gen.LinkSsoRequestObject) (gen.LinkSsoResponseObject, error) {
	pr, err := needUser(ctx, true)
	if err != nil {
		return nil, err
	}

	if err := s.needConfirmed(ctx, pr); err != nil {
		return nil, err
	}

	org := ids.OrgID(req.Id)
	// Only a member can link it, and a person who is not one cannot tell a provider is there.
	if _, err := s.cfg.Store.GetMembership(ctx, org, pr.UserID); err != nil {
		return nil, errNotFound("single sign-on")
	}

	p, err := s.ssoProvider(ctx, org)
	if err != nil {
		return nil, err
	}

	loc, cookie, err := s.begin(p, intentLink, pr.UserID)
	if err != nil {
		return nil, err
	}

	return gen.LinkSso200JSONResponse{Body: gen.OAuthRedirect{Url: loc}, Headers: gen.LinkSso200ResponseHeaders{SetCookie: &cookie}}, nil
}

func (s *Server) UnlinkSso(ctx context.Context, req gen.UnlinkSsoRequestObject) (gen.UnlinkSsoResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	org := ids.OrgID(req.Id)
	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		u, err := tx.GetUser(ctx, p.UserID)
		if err != nil {
			return err
		}

		have, err := tx.ListIdentities(ctx, p.UserID)
		if err != nil {
			return err
		}

		if u.NoPassword && len(have) <= 1 {
			return errConflict("this is the only way you can sign in: set a password first (use \"forgot password\" to receive a link), then unlink it")
		}

		if err := tx.DeleteIdentity(ctx, p.UserID, ssoKey(org)); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditIdentityUnlink, "users/"+p.UserID, ssoKey(org))
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("linked provider")
	} else if err != nil {
		return nil, err
	}

	return gen.UnlinkSso204Response{}, nil
}

func (s *Server) FinishSso(ctx context.Context, req gen.FinishSsoRequestObject) (gen.FinishSsoResponseObject, error) {
	org := ids.OrgID(req.Id)

	p, err := s.ssoProvider(ctx, org)
	if err != nil {
		return nil, err
	}

	ip := callerKey(ctx)
	if ok, wait := s.lim.oauthIP.Allow(ip); !ok {
		return nil, errTooMany(wait)
	}
	s.lim.oauthIP.Fail(ip)

	got := s.exchange(ctx, p, req.Params.MarquireOauth, req.Params.State, req.Params.Error, req.Params.Code)
	st := got.st
	// The page the browser goes back to, and the name of what it says.
	page, key := "/login", "sso_error"
	if st.Intent == intentLink {
		page, key = "/settings/account", "link_error"
	}

	fail := func(code string, args ...any) (gen.FinishSsoResponseObject, error) {
		if code == "failed" {
			s.cfg.Logger.WarnContext(ctx, "sign-in with an organization's provider failed", append([]any{"org", string(org)}, args...)...)
		}

		return s.backSSO(page, key, code), nil
	}

	if got.failure != "" {
		return fail(got.failure, got.log...)
	}

	if st.Intent == intentLink {
		// Only a member links it, now as well as when it began.
		if _, err := s.cfg.Store.GetMembership(ctx, org, st.UserID); err != nil {
			return fail("not_member")
		}

		res, err := s.linkIdentity(ctx, p, st.UserID, got.profile)
		if err != nil {
			return nil, err
		}

		r := ssoRedirect(res.(gen.FinishOAuth302Response))
		clear := s.cookieAt("/v1/sso", "", -1)
		r.Headers.SetCookie = &clear

		return r, nil
	}

	idn, err := s.cfg.Store.GetIdentity(ctx, p.ID(), got.profile.Subject)
	if errors.Is(err, store.ErrNotFound) {
		return fail("not_linked")
	} else if err != nil {
		return fail("failed", "error", err)
	}

	if _, err := s.cfg.Store.GetMembership(ctx, org, idn.UserID); err != nil {
		return fail("not_member")
	}

	secret := ids.Random(26)
	now := s.cfg.Now()

	if err := s.cfg.Store.PutEmailToken(ctx, store.EmailToken{Hash: s.cfg.Hasher.Hash("email:" + secret), UserID: idn.UserID, Purpose: purposeSSO + ":" + string(org), ExpiresAt: now.Add(ssoCodeTTL), CreatedAt: now}); err != nil {
		return fail("failed", "error", err)
	}

	return s.backSSO("/login", "sso", string(org)+"."+secret), nil
}

// backSSO is back for the organization's endpoints, which answer with their own response type.
func (s *Server) backSSO(page string, kv ...string) gen.FinishSsoResponseObject {
	r := ssoRedirect(s.back(page, kv...).(gen.FinishOAuth302Response))
	clear := s.cookieAt("/v1/sso", "", -1)
	r.Headers.SetCookie = &clear

	return r
}

func ssoRedirect(r gen.FinishOAuth302Response) gen.FinishSso302Response {
	return gen.FinishSso302Response{Headers: gen.FinishSso302ResponseHeaders{Location: r.Headers.Location, SetCookie: r.Headers.SetCookie}}
}
