package handler

import (
	"context"
	"errors"
	"github.com/harehare/marquire/internal/ids"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/mcpserver"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

type principal struct {
	TokenID  string
	UserID   string
	OrgID    ids.OrgID
	Role     store.Role
	Verified bool
	// Kind is the token's: a session someone signed in to, or an API token.
	Kind string
	// person is set for a session someone signed in to make.
	person bool
	scopes map[string]bool
	// refusedIP is set when the organization does not accept the caller's address.
	refusedIP string
	// tokenCIDRs is the token's own list of addresses, and tokenRefusedIP is set when the caller's
	// address is not on it.
	tokenCIDRs     []string
	tokenRefusedIP string
	// needsMFA is set when the organization requires a second factor the user has not set up.
	needsMFA bool
	// needsSSO is set when the organization requires its identity provider, and this session was
	// not made by signing in with it.
	needsSSO bool
	// suspended is set when a platform administrator has suspended the organization.
	suspended bool
	// cidrs is the organization's allowlist.
	cidrs []string
	// dbs is the set of databases a limited token may use; nil means every database of the org.
	dbs map[ids.DatabaseID]bool
}

// mayUse reports whether the caller may act on database id.
func (p *principal) mayUse(id ids.DatabaseID) bool { return p.dbs == nil || p.dbs[id] }

type (
	principalKey struct{}
	clientIPKey  struct{}
	userAgentKey struct{}
)

func principalFrom(ctx context.Context) *principal {
	p, _ := ctx.Value(principalKey{}).(*principal)
	return p
}

func withPrincipal(ctx context.Context, p *principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

func clientIP(ctx context.Context) string {
	ip, _ := ctx.Value(clientIPKey{}).(string)
	return ip
}

// rateKey is what a caller's address counts as. An IPv6 host usually has a whole /64 to choose
// from, so that is one caller.
func rateKey(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || a.Unmap().Is4() {
		return ip
	}
	p, err := a.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}

	return p.String()
}

// withClientIP records the caller's address for rate limiting. Forwarding headers are ignored
// unless the direct peer is a configured trusted proxy: otherwise a client could forge them to
// dodge limits. From a trusted proxy, the right-most X-Forwarded-For entry that is not itself a
// trusted proxy is the client.
func (s *Server) withClientIP(r *http.Request) context.Context {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}

	if s.trusted(host) {
		hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		for i := len(hops) - 1; i >= 0; i-- {
			h := strings.TrimSpace(hops[i])
			if _, err := netip.ParseAddr(h); err != nil {
				break
			}

			host = h
			if !s.trusted(h) {
				break
			}
		}
	}
	ctx := context.WithValue(r.Context(), clientIPKey{}, host)

	return context.WithValue(ctx, userAgentKey{}, cleanUserAgent(r.UserAgent()))
}

// maxUserAgent bounds what is stored of a client's self-description.
const maxUserAgent = 200

// cleanUserAgent drops control characters and cuts the value to a stored size. It is shown back
// to its owner, so it must not carry anything but printable text.
func cleanUserAgent(ua string) string {
	ua = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}

		return r
	}, ua)
	if len(ua) > maxUserAgent {
		ua = strings.ToValidUTF8(ua[:maxUserAgent], "")
	}

	return strings.TrimSpace(ua)
}

func userAgent(ctx context.Context) string {
	ua, _ := ctx.Value(userAgentKey{}).(string)
	return ua
}

func (s *Server) trusted(host string) bool {
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}

	for _, p := range s.cfg.TrustedProxies {
		if p.Contains(ip.Unmap()) {
			return true
		}
	}

	return false
}

var allScopes = []string{string(gen.DbRead), string(gen.DbWrite), string(gen.DbAdmin), string(gen.OrgAdmin)}

// roleScopes is the most a role may do; a token can hold fewer but never more.
func roleScopes(role store.Role) []string {
	if role == store.RoleMember {
		return []string{string(gen.DbRead), string(gen.DbWrite)}
	}

	return allScopes
}

// has reports whether the caller holds scope. org:admin grants everything; db:admin grants db:*.
func (p *principal) has(scope gen.Scope) bool {
	if p.scopes[string(scope)] || p.scopes[string(gen.OrgAdmin)] {
		return true
	}

	return strings.HasPrefix(string(scope), "db:") && p.scopes[string(gen.DbAdmin)]
}

// need returns the caller if it holds scope. Anything but a read also needs a verified email.
func need(ctx context.Context, scope gen.Scope) (*principal, error) {
	p, err := needUser(ctx, scope != gen.DbRead)
	if err != nil {
		return nil, err
	}

	if !p.has(scope) {
		return nil, errForbidden("token lacks scope " + string(scope))
	}

	return p, nil
}

// needUser returns the caller; with verified set, the caller's email must be confirmed.
func needUser(ctx context.Context, verified bool) (*principal, error) {
	p := principalFrom(ctx)
	if p == nil {
		return nil, errUnauthorized()
	}

	if verified && !p.Verified {
		return nil, newError(403, problem.EmailNotVerified, "Email Not Verified", "confirm your email address first (POST /v1/verify-email)")
	}

	return p, nil
}

const touchInterval = time.Minute

// authenticate resolves the bearer token to a user acting in an org. Membership is checked on
// every request, so removing a member or changing a role takes effect at once.
func (s *Server) authenticate(r *http.Request) (*principal, *Error) {
	ctx := r.Context()

	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return nil, errUnauthorized()
	}

	prefix, err := auth.ParseToken(token)
	if err != nil {
		return nil, errUnauthorized()
	}

	t, err := s.cfg.Store.GetTokenByPrefix(ctx, prefix)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, s.unavailable(ctx, err)
	}

	if err != nil {
		return nil, errUnauthorized()
	}

	matched, current := s.cfg.Hasher.Match(token, t.Hash)
	if !matched {
		return nil, errUnauthorized()
	}

	if !current {
		// Matched under a previous pepper: move the token to the current one, so the old pepper
		// can be retired once every token in use has been seen. Failing here costs nothing; the
		// token still works and moves on its next use.
		_ = s.cfg.Store.SetTokenHash(ctx, t.ID, s.cfg.Hasher.Hash(token))
	}

	// An application's access token is for the MCP server, whose own calls into the API are the
	// only ones that carry this mark.
	if t.Kind == store.TokenOAuth && !mcpserver.InProcess(ctx) {
		return nil, errUnauthorized()
	}

	now := s.cfg.Now()
	if t.RevokedAt != nil || (t.ExpiresAt != nil && !now.Before(*t.ExpiresAt)) {
		return nil, errUnauthorized()
	}

	user, err := s.cfg.Store.GetUser(ctx, t.UserID)
	if err != nil {
		return nil, s.notFoundOr(ctx, err)
	}

	if user.Suspended {
		return nil, errUserSuspended()
	}

	m, err := s.cfg.Store.GetMembership(ctx, t.OrgID, t.UserID)
	if err != nil {
		return nil, s.notFoundOr(ctx, err)
	}

	org, err := s.cfg.Store.GetOrg(ctx, t.OrgID)
	if err != nil {
		return nil, s.notFoundOr(ctx, err)
	}

	ip := clientIP(s.withClientIP(r))
	if t.LastUsedAt == nil || now.Sub(*t.LastUsedAt) > touchInterval || (t.Kind == store.TokenSession && ip != "" && ip != t.LastUsedIP) {
		_ = s.cfg.Store.TouchToken(ctx, t.ID, now, ip)
	}

	allowed := map[string]bool{}
	for _, sc := range roleScopes(m.Role) {
		allowed[sc] = true
	}

	p := &principal{TokenID: t.ID, UserID: user.ID, OrgID: t.OrgID, Role: m.Role, Verified: user.EmailVerifiedAt != nil, Kind: t.Kind, person: t.Person, scopes: map[string]bool{}, cidrs: org.AllowedCIDRs}
	if !addressAllowed(org.AllowedCIDRs, ip) {
		p.refusedIP = ip
	}
	if p.tokenCIDRs = t.AllowedCIDRs; !addressAllowed(t.AllowedCIDRs, ip) {
		p.tokenRefusedIP = ip
	}
	// Signing in with the organization's provider is the provider's second factor, not ours.
	p.needsMFA = org.RequireMFA && user.MFAEnabledAt == nil && !t.SSO
	p.needsSSO = org.RequireSSO && t.Kind == store.TokenSession && !t.SSO && m.Role != store.RoleOwner
	p.suspended = org.Suspended
	for _, sc := range t.Scopes {
		if allowed[sc] {
			p.scopes[sc] = true
		}
	}

	if len(t.DatabaseIDs) > 0 {
		p.dbs = map[ids.DatabaseID]bool{}
		for _, id := range t.DatabaseIDs {
			p.dbs[id] = true
		}
		// The token reaches the branches of its databases too: a branch holds what its source
		// held, and merging it takes the source, which the token must reach anyway.
		branches, err := s.cfg.Store.ListBranchIDs(ctx, t.OrgID, t.DatabaseIDs)
		if err != nil {
			return nil, s.unavailable(ctx, err)
		}

		for _, id := range branches {
			p.dbs[id] = true
		}
	}

	return p, nil
}

// unavailable logs a store failure met while authenticating and reports it as a 503.
func (s *Server) unavailable(ctx context.Context, err error) *Error {
	s.cfg.Logger.ErrorContext(ctx, "authenticate: store unavailable", "error", err)
	return errUnavailable()
}

// notFoundOr is 401 for a row that is gone (the token's user or membership was removed) and 503
// for any other failure.
func (s *Server) notFoundOr(ctx context.Context, err error) *Error {
	if errors.Is(err, store.ErrNotFound) {
		return errUnauthorized()
	}

	return s.unavailable(ctx, err)
}
