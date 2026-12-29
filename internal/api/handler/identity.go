package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/browserauth"
	"github.com/harehare/marquire/internal/ids"
	mailer "github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

const (
	loginTokenDays = 30
	// signupTokenDays is long enough to set things up with, and its owner is told before it ends.
	signupTokenDays = 90
	verifyTTL       = 24 * time.Hour
	purposeVerify   = "verify-email"
)

func normalizeEmail(raw string) (string, error) {
	addr, err := mail.ParseAddress(strings.TrimSpace(raw))
	if err != nil || addr.Name != "" {
		return "", errInvalid("email", "invalid email address")
	}

	return strings.ToLower(addr.Address), nil
}

func toUser(u store.User) gen.User {
	return gen.User{Id: u.ID, Email: u.Email, EmailVerified: u.EmailVerifiedAt != nil, CreateTime: u.CreatedAt}
}

func toOrg(o store.Org, role store.Role) gen.Org {
	r := gen.Role(role)
	out := gen.Org{Id: string(o.ID), Name: o.Name, Plan: o.Plan, Role: &r, Suspended: &o.Suspended, CreateTime: o.CreatedAt}

	if o.MemberAccess != "" { // it was read with the rest
		a := gen.Access(o.MemberAccess)
		out.MemberAccess = &a
	}

	return out
}

// orgDetail adds the plan's limits and the org's current usage.
func (s *Server) orgDetail(ctx context.Context, o store.Org, role store.Role) (gen.Org, error) {
	out := toOrg(o, role)
	l := plan.For(o.Plan, o.LimitOverrides)
	limits := toLimits(l)
	out.Limits = &limits

	dbs, err := s.cfg.Store.CountDatabases(ctx, o.ID)
	if err != nil {
		return out, err
	}

	toks, err := s.cfg.Store.CountTokens(ctx, o.ID)
	if err != nil {
		return out, err
	}

	mem, err := s.cfg.Store.CountMembers(ctx, o.ID)
	if err != nil {
		return out, err
	}
	from, to := monthBounds(s.cfg.Now())
	q, err := s.cfg.Store.CountQueries(ctx, o.ID, from, to)
	if err != nil {
		return out, err
	}
	stored, err := s.cfg.Store.StorageUsed(ctx, o.ID)
	out.Usage = &gen.Usage{Databases: dbs, Tokens: toks, Members: mem, QueriesThisMonth: q, StorageBytes: stored}

	return out, err
}

// issueToken stores a new token and returns it with its one-time secret.
// A session also records where it came from, so its owner can recognize it in the session list.
func (s *Server) issueToken(ctx context.Context, st store.Store, kind, userID string, orgID ids.OrgID, name string, scopes, databaseIDs []string, expires *time.Time, cidrs ...string) (gen.TokenCreated, error) {
	return s.issueTokenVia(ctx, st, kind, userID, orgID, name, scopes, databaseIDs, expires, false, false, nil, cidrs...)
}

// databasesNote names the databases a token is limited to.
func databasesNote(ids []string) string {
	if len(ids) == 0 {
		return ""
	}

	return " databases " + strings.Join(ids, ",")
}

// issueTokenVia is issueToken that says whether the sign-in was made with the organization's own
// identity provider, whether a person made it by signing in, and when they last showed that it is them.
func (s *Server) issueTokenVia(ctx context.Context, st store.Store, kind, userID string, orgID ids.OrgID, name string, scopes, databaseIDs []string, expires *time.Time, sso, person bool, confirmed *time.Time, cidrs ...string) (gen.TokenCreated, error) {
	secret, prefix := auth.NewToken()

	t := store.Token{ID: ids.New(), UserID: userID, OrgID: orgID, Name: name, Prefix: prefix, Hash: s.cfg.Hasher.Hash(secret),
		Scopes: scopes, DatabaseIDs: ids.DatabaseIDs(databaseIDs), CreatedAt: s.cfg.Now(), ExpiresAt: expires, Kind: kind, SSO: sso, Person: person, ConfirmedAt: confirmed, AllowedCIDRs: cidrs}
	if kind == store.TokenSession {
		t.UserAgent, t.IP = userAgent(ctx), clientIP(ctx)
	}

	if err := st.CreateToken(ctx, t); err != nil {
		return gen.TokenCreated{}, err
	}

	action := store.AuditTokenCreate
	if kind == store.TokenSession {
		action = store.AuditSessionCreate
	}

	what := strings.Join(scopes, ",")
	if person && len(scopes) == len(allScopes) {
		what = "of the role"
	}

	if err := s.audit(ctx, st, orgID, userID, action, "tokens/"+t.ID, "name "+name+" scopes "+what+databasesNote(databaseIDs)+tokenCIDRNote(cidrs)); err != nil {
		return gen.TokenCreated{}, err
	}

	return gen.TokenCreated{Token: toToken(t), Secret: secret}, nil
}

// sendVerification stores a verification token and mails it. A mail failure is logged, not
// returned: the user can ask for another message.
func (s *Server) sendVerification(ctx context.Context, st store.Store, u store.User) {
	secret := ids.Random(16)

	now := s.cfg.Now()
	if err := st.PutEmailToken(ctx, store.EmailToken{Hash: s.cfg.Hasher.Hash("email:" + secret), UserID: u.ID, Purpose: purposeVerify, ExpiresAt: now.Add(verifyTTL), CreatedAt: now}); err != nil {
		s.cfg.Logger.Error("store verification token", "err", err)
		return
	}

	body := fmt.Sprintf("Confirm your email address for Marquire.\n\nVerification token:\n\n  %[1]s\n\nPaste it into the box at the top of the console, or run:\n\n  marquire verify %[1]s\n\nWithout either, send it to POST /v1/verify-email as {\"token\":\"...\"}. It expires in 24 hours.", secret)
	if err := s.cfg.Mailer.Send(ctx, mailer.Message{To: u.Email, Subject: "Confirm your Marquire email address", Body: body}); err != nil {
		s.cfg.Logger.Error("send verification mail", slog.Any("err", err))
	}
}

func (s *Server) Signup(ctx context.Context, req gen.SignupRequestObject) (gen.SignupResponseObject, error) {
	ip := callerKey(ctx)
	if ok, wait := s.lim.signupIP.Allow(ip); !ok {
		return nil, errTooMany(wait)
	}
	s.lim.signupIP.Fail(ip) // every attempt counts, successful or not

	email, err := normalizeEmail(string(req.Body.Email))
	if err != nil {
		return nil, err
	}

	hash, err := auth.HashPassword(req.Body.Password)
	if err != nil {
		return nil, err
	}
	now := s.cfg.Now()
	expires := now.AddDate(0, 0, signupTokenDays)
	user := store.User{ID: ids.New(), Email: email, PasswordHash: hash, CreatedAt: now}

	org := store.Org{ID: ids.NewOrgID(), Name: "org-" + ids.Random(4), Plan: "free", CreatedAt: now}
	if req.Body.OrgName != nil {
		org.Name = *req.Body.OrgName
	}
	var tok gen.TokenCreated

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.CreateUser(ctx, user); err != nil {
			if errors.Is(err, store.ErrAlreadyExists) {
				return errConflict("this email is already registered")
			}

			return err
		}

		if err := tx.CreateOrg(ctx, org); err != nil {
			if errors.Is(err, store.ErrAlreadyExists) {
				return errConflict(fmt.Sprintf("organization name %q is taken", org.Name))
			}

			return err
		}

		if err := tx.CreateMembership(ctx, store.Membership{OrgID: org.ID, UserID: user.ID, Role: store.RoleOwner, CreatedAt: now}); err != nil {
			return err
		}

		if err := s.audit(ctx, tx, org.ID, user.ID, store.AuditUserSignup, "users/"+user.ID, "org "+org.Name); err != nil {
			return err
		}
		if browserauth.Is(ctx) { // the console signs in; it has no use for an API token
			tok, err = s.startSession(ctx, tx, user, store.OrgMembership{Org: org, Role: store.RoleOwner})
		} else {
			tok, err = s.issueToken(ctx, tx, store.TokenAPI, user.ID, org.ID, "default", allScopes, nil, &expires)
		}

		return err
	})
	if err != nil {
		return nil, err
	}
	s.sendVerification(ctx, s.cfg.Store, user)
	keepSession(ctx, &tok)

	return gen.Signup201JSONResponse{User: toUser(user), Org: toOrg(org, store.RoleOwner), Token: tok}, nil
}

// startSession signs the user in to org: a session token, valid loginTokenDays.
func (s *Server) startSession(ctx context.Context, st store.Store, user store.User, org store.OrgMembership) (gen.TokenCreated, error) {
	return s.startSessionVia(ctx, st, user, org, false)
}

func (s *Server) startSessionVia(ctx context.Context, st store.Store, user store.User, org store.OrgMembership, sso bool) (gen.TokenCreated, error) {
	now := s.cfg.Now()
	exp := now.AddDate(0, 0, loginTokenDays)

	// Every scope: the role limits a session on each request, so a changed role needs no new sign-in.
	tok, err := s.issueTokenVia(ctx, st, store.TokenSession, user.ID, org.ID, "login", allScopes, nil, &exp, sso, true, &now)
	tok.Token.Scopes = within(tok.Token.Scopes, org.Role)

	return tok, err
}

// holdsTo says whether a person's role in an organization is held to the requirement that they
// sign in with its identity provider. Owners are not, so that a provider that fails cannot lock
// everyone out.
func holdsTo(o store.OrgMembership) bool { return o.RequireSSO && o.Role != store.RoleOwner }

// ownOrgFor makes an organization for someone who is in none, as signing up does: without one they
// could not sign in at all.
func (s *Server) ownOrgFor(ctx context.Context, st store.Store, userID string) (store.OrgMembership, error) {
	now := s.cfg.Now()
	org := store.Org{ID: ids.NewOrgID(), Name: "org-" + ids.Random(4), Plan: "free", CreatedAt: now}
	err := st.Tx(ctx, func(tx store.Store) error {
		if err := tx.CreateOrg(ctx, org); err != nil {
			return err
		}

		if err := tx.CreateMembership(ctx, store.Membership{OrgID: org.ID, UserID: userID, Role: store.RoleOwner, CreatedAt: now}); err != nil {
			return err
		}

		return s.audit(ctx, tx, org.ID, userID, store.AuditOrgCreate, org.ID.Resource(), "name "+org.Name)
	})

	return store.OrgMembership{Org: org, Role: store.RoleOwner}, err
}

// firstOrg is the organization a sign-in made with a password, or with a provider the whole
// service trusts, starts in: the person's first that does not require its own provider. When
// every one of them does, the sign-in is refused, naming the first.
func (s *Server) firstOrg(ctx context.Context, st store.Store, userID string) (store.OrgMembership, error) {
	orgs, _, err := st.ListOrgsForUser(ctx, userID, store.Page{Size: 100})
	if err != nil {
		return store.OrgMembership{}, err
	}

	if len(orgs) == 0 { // they left, were removed, or it was deleted
		return s.ownOrgFor(ctx, st, userID)
	}

	for _, o := range orgs {
		if !holdsTo(o) {
			return o, nil
		}
	}

	return store.OrgMembership{}, errOrgSSO(orgs[0].ID)
}

func (s *Server) Login(ctx context.Context, req gen.LoginRequestObject) (gen.LoginResponseObject, error) {
	bad := newError(401, problem.InvalidCredentials, "Unauthorized", "invalid email or password")
	ip := clientIP(ctx)

	email, err := normalizeEmail(string(req.Body.Email))
	if err != nil {
		return nil, bad
	}

	// The tight limit is per address and caller, so that someone guessing does not lock the
	// owner out. The one per address alone only stops guessing spread over many callers.
	emailKey, from := email, rateKey(ip)
	pair := emailKey + " " + from
	for _, l := range []struct {
		lim RateLimiter
		key string
	}{{s.lim.loginPair, pair}, {s.lim.loginEmail, emailKey}, {s.lim.loginIP, from}} {
		if ok, wait := l.lim.Allow(l.key); !ok {
			return nil, errTooMany(wait)
		}
	}
	fail := func(e *Error) error {
		s.lim.loginPair.Fail(pair)
		s.lim.loginEmail.Fail(emailKey)
		s.lim.loginIP.Fail(from)

		if aerr := s.audit(ctx, s.cfg.Store, "", "anonymous", store.AuditAuthLoginFailed, emailRef(emailKey), string(e.Code)); aerr != nil {
			s.cfg.Logger.ErrorContext(ctx, "audit", "error", aerr)
		}

		return e
	}

	user, err := s.cfg.Store.GetUserByEmail(ctx, email)
	if errors.Is(err, store.ErrNotFound) {
		auth.VerifyPassword(req.Body.Password, auth.DummyHash) // same timing as a wrong password
		return nil, fail(bad)
	}

	if err != nil {
		return nil, err
	}

	if !auth.VerifyPassword(req.Body.Password, user.PasswordHash) {
		return nil, fail(bad)
	}

	if user.Suspended {
		return nil, errUserSuspended()
	}

	if user.MFAEnabledAt != nil {
		code := deref(req.Body.MfaCode)
		if code == "" {
			return nil, newError(401, problem.MFARequired, "Unauthorized", "this account requires a multi-factor code (mfa_code)")
		}

		ok, err := s.checkMFA(ctx, s.cfg.Store, user, code)
		if err != nil {
			return nil, err
		}

		if !ok {
			return nil, fail(newError(401, problem.InvalidMFACode, "Unauthorized", "the multi-factor code is wrong or was already used"))
		}
	}

	var org store.OrgMembership

	if req.Body.OrgId != nil {
		o, err := s.cfg.Store.GetOrg(ctx, ids.OrgID(*req.Body.OrgId))

		m, merr := s.cfg.Store.GetMembership(ctx, ids.OrgID(*req.Body.OrgId), user.ID)
		if err != nil || merr != nil {
			return nil, errForbidden("you are not a member of that organization")
		}
		org = store.OrgMembership{Org: o, Role: m.Role}
	} else {
		if org, err = s.firstOrg(ctx, s.cfg.Store, user.ID); err != nil {
			return nil, err
		}
	}

	if holdsTo(org) {
		return nil, errOrgSSO(org.ID)
	}
	s.lim.loginPair.Reset(pair)

	unfamiliar := s.newSignInSource(ctx, s.cfg.Store, user.ID, ip)

	tok, err := s.startSession(ctx, s.cfg.Store, user, org)
	if err != nil {
		return nil, err
	}

	if unfamiliar {
		s.notifySignIn(ctx, user.Email)
	}

	keepSession(ctx, &tok)

	return gen.Login200JSONResponse{User: toUser(user), Org: toOrg(org.Org, org.Role), Token: tok}, nil
}

func (s *Server) VerifyEmail(ctx context.Context, req gen.VerifyEmailRequestObject) (gen.VerifyEmailResponseObject, error) {
	ip := callerKey(ctx)
	if ok, wait := s.lim.verifyIP.Allow(ip); !ok {
		return nil, errTooMany(wait)
	}

	err := s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		now := s.cfg.Now()

		uid, err := s.consumeEmailToken(ctx, tx, strings.TrimSpace(req.Body.Token), purposeVerify, now)
		if err != nil {
			return err
		}

		if err := tx.MarkEmailVerified(ctx, uid, now); err != nil {
			return err
		}

		return s.audit(ctx, tx, "", uid, store.AuditUserEmailVerify, "users/"+uid, "")
	})
	if errors.Is(err, store.ErrNotFound) {
		s.lim.verifyIP.Fail(ip)
		return nil, newError(400, problem.InvalidToken, "Bad Request", "the verification token is invalid, expired or already used")
	}

	if err != nil {
		return nil, err
	}

	return gen.VerifyEmail204Response{}, nil
}

func (s *Server) ResendVerification(ctx context.Context, _ gen.ResendVerificationRequestObject) (gen.ResendVerificationResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	if p.Verified {
		return gen.ResendVerification204Response{}, nil
	}

	if ok, wait := s.lim.resendUser.Allow(p.UserID); !ok {
		return nil, errTooMany(wait)
	}
	s.lim.resendUser.Fail(p.UserID)

	u, err := s.cfg.Store.GetUser(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	s.sendVerification(ctx, s.cfg.Store, u)

	return gen.ResendVerification204Response{}, nil
}

func (s *Server) GetMe(ctx context.Context, _ gen.GetMeRequestObject) (gen.GetMeResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	u, err := s.cfg.Store.GetUser(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	o, err := s.cfg.Store.GetOrg(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}

	detail, err := s.orgDetail(ctx, o, p.Role)
	if err != nil {
		return nil, err
	}

	admin, err := s.cfg.Store.IsPlatformAdmin(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	// Members cannot read the provider's settings, but they link it, so they are told it is there.
	_, ssoErr := s.cfg.Store.GetOrgSSO(ctx, o.ID)
	if ssoErr != nil && !errors.Is(ssoErr, store.ErrNotFound) {
		return nil, ssoErr
	}
	configured := ssoErr == nil && s.cfg.PublicURL != ""

	return gen.GetMe200JSONResponse{User: toUser(u), Org: detail, Role: gen.Role(p.Role), MfaEnabled: u.MFAEnabledAt != nil, MfaRequired: o.RequireMFA, PlatformAdmin: &admin, SsoConfigured: &configured, SsoRequired: &o.RequireSSO}, nil
}

// tokenCIDRNote is what the audit log says of a token's address limit: nothing when it has none.
func tokenCIDRNote(cidrs []string) string {
	if len(cidrs) == 0 {
		return ""
	}

	return " from " + strings.Join(cidrs, " ")
}
