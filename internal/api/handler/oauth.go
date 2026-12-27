package handler

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/oauth"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

// Signing in with an identity provider. The browser leaves for the provider and comes
// back to /callback, which can only answer with a redirect, so it hands the console a one-time
// code (/login?sso=CODE) that the console trades for a session with POST /oauth/exchange. The
// session token never travels in a URL.

const (
	oauthCookie     = "marquire_oauth"
	oauthCookieTTL  = 10 * time.Minute
	purposeSSO      = "sso"
	ssoCodeTTL      = 5 * time.Minute
	intentLogin     = "login"
	intentLink      = "link"
	maxOAuthProfile = 254
)

// oauthState is what the start of a flow remembers for its end. It lives in a sealed cookie, so
// the server keeps nothing, and a callback only counts in the browser that began it.
type oauthState struct {
	State    string `json:"s"`
	Verifier string `json:"v"`
	Provider string `json:"p"`
	Intent   string `json:"i"`
	UserID   string `json:"u,omitempty"` // who is linking, for intent link
	Expires  int64  `json:"e"`
}

func (s *Server) providers() map[string]oauth.Provider {
	m := map[string]oauth.Provider{}
	if s.cfg.PublicURL == "" {
		return m
	}

	for _, p := range s.cfg.OAuth {
		m[p.ID()] = p
	}

	return m
}

func (s *Server) provider(id string) (oauth.Provider, error) {
	p, ok := s.providers()[id]
	if !ok {
		return nil, errNotFound("sign-in provider")
	}

	return p, nil
}

func (s *Server) redirectURI(p oauth.Provider) string {
	if org, ok := strings.CutPrefix(p.ID(), "oidc:"); ok {
		return strings.TrimRight(s.cfg.PublicURL, "/") + "/v1/sso/" + org + "/callback"
	}

	return strings.TrimRight(s.cfg.PublicURL, "/") + "/v1/oauth/" + p.ID() + "/callback"
}

func (s *Server) cookie(value string, ttl time.Duration) string {
	return s.cookieAt("/v1/oauth", value, ttl)
}

// cookieAt is the flow's cookie for the address its provider sends the browser back to.
func (s *Server) cookieAt(path, value string, ttl time.Duration) string {
	c := http.Cookie{Name: oauthCookie, Value: value, Path: path, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: strings.HasPrefix(s.cfg.PublicURL, "https://"), MaxAge: int(ttl.Seconds())}
	if ttl < 0 {
		c.MaxAge = -1
	}

	return c.String()
}

// begin makes the state for a flow and the address of the provider's sign-in page.
func (s *Server) begin(p oauth.Provider, intent, userID string) (redirect, cookie string, err error) {
	verifier, challenge := oauth.NewPKCE()
	st := oauthState{State: ids.Random(26), Verifier: verifier, Provider: p.ID(), Intent: intent, UserID: userID, Expires: s.cfg.Now().Add(oauthCookieTTL).Unix()}

	raw, err := json.Marshal(st)
	if err != nil {
		return "", "", err
	}

	sealed, err := s.cfg.Sealer.Seal(string(raw))
	if err != nil {
		return "", "", err
	}

	path := "/v1/oauth"
	if strings.HasPrefix(p.ID(), "oidc:") {
		path = "/v1/sso"
	}

	return p.AuthURL(s.redirectURI(p), st.State, challenge), s.cookieAt(path, sealed, oauthCookieTTL), nil
}

func (s *Server) ListOAuthProviders(context.Context, gen.ListOAuthProvidersRequestObject) (gen.ListOAuthProvidersResponseObject, error) {
	out := gen.OAuthProviderList{Items: []gen.OAuthProvider{}}

	for _, id := range []string{"github", "google"} { // a fixed order, so the buttons do not move
		if p, ok := s.providers()[id]; ok {
			out.Items = append(out.Items, gen.OAuthProvider{Id: gen.OAuthProviderId(id), Name: p.Name()})
		}
	}

	return gen.ListOAuthProviders200JSONResponse(out), nil
}

func (s *Server) StartOAuth(ctx context.Context, req gen.StartOAuthRequestObject) (gen.StartOAuthResponseObject, error) {
	p, err := s.provider(string(req.Provider))
	if err != nil {
		return nil, err
	}

	ip := callerKey(ctx)
	if ok, wait := s.lim.oauthIP.Allow(ip); !ok {
		return nil, errTooMany(wait)
	}
	s.lim.oauthIP.Fail(ip) // every attempt counts

	loc, cookie, err := s.begin(p, intentLogin, "")
	if err != nil {
		return nil, err
	}

	return gen.StartOAuth302Response{Headers: gen.StartOAuth302ResponseHeaders{Location: &loc, SetCookie: &cookie}}, nil
}

func (s *Server) LinkOAuthProvider(ctx context.Context, req gen.LinkOAuthProviderRequestObject) (gen.LinkOAuthProviderResponseObject, error) {
	p, err := s.provider(string(req.Provider))
	if err != nil {
		return nil, err
	}

	pr, err := needUser(ctx, true)
	if err != nil {
		return nil, err
	}

	if err := s.needConfirmed(ctx, pr); err != nil {
		return nil, err
	}

	loc, cookie, err := s.begin(p, intentLink, pr.UserID)
	if err != nil {
		return nil, err
	}

	return gen.LinkOAuthProvider200JSONResponse{Body: gen.OAuthRedirect{Url: loc}, Headers: gen.LinkOAuthProvider200ResponseHeaders{SetCookie: &cookie}}, nil
}

// back is the redirect to the console. The flow ends here whether it worked or not: the browser
// is on a provider's page or ours, and a JSON error would be a blank screen.
func (s *Server) back(page string, kv ...string) gen.FinishOAuthResponseObject {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}

	loc := strings.TrimRight(s.cfg.PublicURL, "/") + page
	if len(q) > 0 {
		loc += "?" + q.Encode()
	}
	clear := s.cookie("", -1)

	return gen.FinishOAuth302Response{Headers: gen.FinishOAuth302ResponseHeaders{Location: &loc, SetCookie: &clear}}
}

// exchanged is what a callback learned: the state its start sealed, and the person the provider
// vouches for, or the code to send the console back with when it could not.
type exchanged struct {
	st      oauthState
	profile oauth.Profile
	failure string
	log     []any
}

// exchange checks that a callback belongs to the browser that began it, and trades its code for the
// provider's profile of the person.
func (s *Server) exchange(ctx context.Context, p oauth.Provider, cookie, state, errParam, code *string) exchanged {
	var out exchanged

	if c := deref(cookie); c != "" {
		if raw, err := s.cfg.Sealer.Open(c); err == nil {
			_ = json.Unmarshal([]byte(raw), &out.st)
		}
	}
	st := out.st
	// The cookie must be ours, for this provider, unexpired, and its state must be the one the
	// provider sent back: without that, anyone could make a browser finish a flow they started.
	given := deref(state)
	if st.State == "" || st.Provider != p.ID() || s.cfg.Now().Unix() > st.Expires || subtle.ConstantTimeCompare([]byte(st.State), []byte(given)) != 1 {
		out.failure = "state"
		return out
	}

	if deref(errParam) != "" {
		out.failure = "denied"
		return out
	}

	c := deref(code)
	if c == "" {
		out.failure, out.log = "failed", []any{"reason", "no code"}
		return out
	}

	xctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	profile, err := p.Exchange(xctx, c, st.Verifier, s.redirectURI(p))
	if err != nil {
		out.failure, out.log = "failed", []any{"error", err}
		return out
	}

	if profile.Subject == "" || len(profile.Email) > maxOAuthProfile {
		out.failure, out.log = "failed", []any{"reason", "unusable profile"}
		return out
	}
	out.profile = profile

	return out
}

func (s *Server) FinishOAuth(ctx context.Context, req gen.FinishOAuthRequestObject) (gen.FinishOAuthResponseObject, error) {
	p, err := s.provider(string(req.Provider))
	if err != nil {
		return nil, err
	}

	ip := callerKey(ctx)
	if ok, wait := s.lim.oauthIP.Allow(ip); !ok {
		return nil, errTooMany(wait)
	}
	s.lim.oauthIP.Fail(ip)

	got := s.exchange(ctx, p, req.Params.MarquireOauth, req.Params.State, req.Params.Error, req.Params.Code)
	st, profile := got.st, got.profile

	fail := func(code string, args ...any) (gen.FinishOAuthResponseObject, error) {
		page := "/login"
		if st.Intent == intentLink {
			page = "/settings/account"
		}

		key := "sso_error"
		if st.Intent == intentLink {
			key = "link_error"
		}

		if code == "failed" {
			s.cfg.Logger.WarnContext(ctx, "sign-in with a provider failed", append([]any{"provider", p.ID()}, args...)...)
		}

		return s.back(page, key, code), nil
	}

	if got.failure != "" {
		return fail(got.failure, got.log...)
	}

	if st.Intent == intentLink {
		return s.linkIdentity(ctx, p, st.UserID, profile)
	}
	user, err := s.identityUser(ctx, p, profile)

	var e *Error
	switch {
	case errors.As(err, &e) && e.Code == "email-unverified":
		return fail("email_unverified")
	case errors.As(err, &e) && e.Code == "too-many-requests":
		return fail("busy")
	case err != nil:
		return fail("failed", "error", err)
	}
	// Hand the console a code it can trade for a session. It works once.
	secret := ids.Random(26)

	now := s.cfg.Now()
	if err := s.cfg.Store.PutEmailToken(ctx, store.EmailToken{Hash: s.cfg.Hasher.Hash("email:" + secret), UserID: user.ID, Purpose: purposeSSO, ExpiresAt: now.Add(ssoCodeTTL), CreatedAt: now}); err != nil {
		return fail("failed", "error", err)
	}

	return s.back("/login", "sso", secret), nil
}

// linkIdentity adds the provider account to a user who is signed in.
func (s *Server) linkIdentity(ctx context.Context, p oauth.Provider, userID string, profile oauth.Profile) (gen.FinishOAuthResponseObject, error) {
	back := func(code string) (gen.FinishOAuthResponseObject, error) {
		return s.back("/settings/account", "link_error", code), nil
	}
	if userID == "" {
		return back("state")
	}
	err := s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if have, err := tx.GetIdentity(ctx, p.ID(), profile.Subject); err == nil {
			if have.UserID == userID {
				return nil // already linked to this account: nothing to do
			}

			return errConflict("taken")
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}

		if err := tx.CreateIdentity(ctx, store.Identity{Provider: p.ID(), Subject: profile.Subject, UserID: userID, Email: profile.Email, CreatedAt: s.cfg.Now()}); err != nil {
			if errors.Is(err, store.ErrAlreadyExists) {
				return errConflict("already_linked")
			}

			return err
		}

		return s.audit(ctx, tx, "", userID, store.AuditIdentityLink, "users/"+userID, p.ID())
	})

	var e *Error
	switch {
	case errors.As(err, &e) && e.Status == http.StatusConflict:
		return back(e.Detail)
	case err != nil:
		s.cfg.Logger.WarnContext(ctx, "link provider failed", "provider", p.ID(), "error", err)
		return back("failed")
	}

	return s.back("/settings/account", "linked", p.ID()), nil
}

// identityUser finds, links or creates the user a provider account stands for.
//
//   - The account is already linked: that user.
//   - Otherwise its address must be one the provider has verified. If a user has that address,
//     the account is linked to them. If not, a user and an organization are created.
//
// An address that was registered but never confirmed is not proof of anything: whoever
// registered it chose its password. Such a user is taken over by the person who now proves the
// address: the password is made unusable and their sessions and tokens end, so nothing the
// first registrant knows still works.
func (s *Server) identityUser(ctx context.Context, p oauth.Provider, profile oauth.Profile) (store.User, error) {
	if idn, err := s.cfg.Store.GetIdentity(ctx, p.ID(), profile.Subject); err == nil {
		return s.cfg.Store.GetUser(ctx, idn.UserID)
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.User{}, err
	}

	if profile.Email == "" || !profile.EmailVerified {
		return store.User{}, newError(http.StatusForbidden, problem.EmailUnverified, "Forbidden", "the provider has not verified an email address for this account")
	}

	email, err := normalizeEmail(profile.Email)
	if err != nil {
		return store.User{}, newError(http.StatusForbidden, problem.EmailUnverified, "Forbidden", "the provider's email address is not usable")
	}
	var user store.User
	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		now := s.cfg.Now()
		link := func(u store.User) error {
			return tx.CreateIdentity(ctx, store.Identity{Provider: p.ID(), Subject: profile.Subject, UserID: u.ID, Email: email, CreatedAt: now})
		}

		existing, err := tx.GetUserByEmail(ctx, email)
		switch {
		case err == nil:
			if existing.EmailVerifiedAt == nil {
				unusable, err := unusablePasswordHash()
				if err != nil {
					return err
				}

				if err := tx.DisablePassword(ctx, existing.ID, unusable); err != nil {
					return err
				}

				if err := tx.MarkEmailVerified(ctx, existing.ID, now); err != nil {
					return err
				}

				if _, err := tx.RevokeUserTokens(ctx, existing.ID, "", now); err != nil {
					return err
				}
				existing.NoPassword, existing.EmailVerifiedAt = true, &now
			}

			if err := link(existing); err != nil {
				return err
			}
			user = existing

			return s.audit(ctx, tx, "", user.ID, store.AuditIdentityLink, "users/"+user.ID, p.ID()+" by address")
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		// A new person. Creating accounts is limited per address like sign-up is.
		if ok, wait := s.lim.signupIP.Allow(callerKey(ctx)); !ok {
			return errTooMany(wait)
		}
		s.lim.signupIP.Fail(callerKey(ctx))

		unusable, err := unusablePasswordHash()
		if err != nil {
			return err
		}
		user = store.User{ID: ids.New(), Email: email, PasswordHash: unusable, NoPassword: true, EmailVerifiedAt: &now, CreatedAt: now}
		org := store.Org{ID: ids.NewOrgID(), Name: "org-" + ids.Random(4), Plan: "free", CreatedAt: now}

		if err := tx.CreateUser(ctx, user); err != nil {
			return err
		}

		if err := tx.CreateOrg(ctx, org); err != nil {
			return err
		}

		if err := tx.CreateMembership(ctx, store.Membership{OrgID: org.ID, UserID: user.ID, Role: store.RoleOwner, CreatedAt: now}); err != nil {
			return err
		}

		if err := link(user); err != nil {
			return err
		}

		return s.audit(ctx, tx, org.ID, user.ID, store.AuditUserSignup, "users/"+user.ID, "org "+org.Name+" via "+p.ID())
	})

	return user, err
}

// unusablePasswordHash is a valid password hash of random bytes that nobody knows.
func unusablePasswordHash() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}

	return auth.HashPassword(fmt.Sprintf("%x", b))
}

func (s *Server) ExchangeOAuthCode(ctx context.Context, req gen.ExchangeOAuthCodeRequestObject) (gen.ExchangeOAuthCodeResponseObject, error) {
	ip := callerKey(ctx)
	if ok, wait := s.lim.oauthExchangeIP.Allow(ip); !ok {
		return nil, errTooMany(wait)
	}
	var user store.User
	var res gen.AuthResult
	var unfamiliar bool
	var orgID ids.OrgID
	err := s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		now := s.cfg.Now()

		// A code from an organization's own provider names it: "ORG.CODE".
		secret, purpose := strings.TrimSpace(req.Body.Code), purposeSSO
		if o, rest, ok := strings.Cut(secret, "."); ok {
			orgID, secret, purpose = ids.OrgID(o), rest, purposeSSO+":"+o
		}

		uid, err := s.consumeEmailToken(ctx, tx, secret, purpose, now)
		if err != nil {
			return err
		}

		if user, err = tx.GetUser(ctx, uid); err != nil {
			return err
		}

		if user.MFAEnabledAt != nil && orgID == "" {
			// The provider vouched for who this is; the second factor is still ours to ask for.
			// Returning an error rolls the transaction back, so a missing or wrong code does
			// not use up the one-time code.
			code := deref(req.Body.MfaCode)
			if code == "" {
				return newError(401, problem.MFARequired, "Unauthorized", "this account requires a multi-factor code (mfa_code)")
			}

			if ok, err := s.checkMFA(ctx, tx, user, code); err != nil {
				return err
			} else if !ok {
				return newError(401, problem.InvalidMFACode, "Unauthorized", "the multi-factor code is wrong or was already used")
			}
		}

		var org store.OrgMembership

		if orgID != "" {
			// The provider of an organization says who this is; the second factor is its own to ask for.
			m, err := tx.GetMembership(ctx, orgID, user.ID)
			if err != nil {
				return errForbidden("you are not a member of that organization")
			}

			o, err := tx.GetOrg(ctx, orgID)
			if err != nil {
				return err
			}
			org = store.OrgMembership{Org: o, Role: m.Role}
		} else if org, err = s.firstOrg(ctx, tx, user.ID); err != nil {
			return err
		}

		unfamiliar = s.newSignInSource(ctx, tx, user.ID, clientIP(ctx))

		tok, err := s.startSessionVia(ctx, tx, user, org, orgID != "")
		if err != nil {
			return err
		}
		res = gen.AuthResult{User: toUser(user), Org: toOrg(org.Org, org.Role), Token: tok}

		return s.audit(ctx, tx, org.ID, user.ID, store.AuditAuthSSOLogin, "users/"+user.ID, "")
	})

	var e *Error
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.lim.oauthExchangeIP.Fail(ip)
		return nil, newError(400, problem.InvalidToken, "Bad Request", "the code is invalid, expired or already used")
	case errors.As(err, &e) && e.Code == "invalid-mfa-code":
		s.lim.oauthExchangeIP.Fail(ip)
		return nil, err
	case err != nil:
		return nil, err
	}

	if unfamiliar {
		s.notifySignIn(ctx, user.Email)
	}

	keepSession(ctx, &res.Token)

	return gen.ExchangeOAuthCode200JSONResponse(res), nil
}

func (s *Server) ListIdentities(ctx context.Context, _ gen.ListIdentitiesRequestObject) (gen.ListIdentitiesResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	items, err := s.cfg.Store.ListIdentities(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	out := gen.IdentityList{Items: make([]gen.Identity, 0, len(items))}
	for _, i := range items {
		id := gen.Identity{Provider: i.Provider, Email: i.Email, CreateTime: i.CreatedAt}
		if org, ok := strings.CutPrefix(i.Provider, "oidc:"); ok {
			id.OrgId = &org
		}
		out.Items = append(out.Items, id)
	}

	return gen.ListIdentities200JSONResponse(out), nil
}

func (s *Server) UnlinkOAuthProvider(ctx context.Context, req gen.UnlinkOAuthProviderRequestObject) (gen.UnlinkOAuthProviderResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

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

		if err := tx.DeleteIdentity(ctx, p.UserID, string(req.Provider)); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditIdentityUnlink, "users/"+p.UserID, string(req.Provider))
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("linked provider")
	} else if err != nil {
		return nil, err
	}

	return gen.UnlinkOAuthProvider204Response{}, nil
}
