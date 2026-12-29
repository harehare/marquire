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
	// confirmedAt is when they last showed that it is them.
	confirmedAt *time.Time
	scopes      map[string]bool
	// held is what the token was made with, before the role limits it to scopes.
	held map[string]bool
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
	// memberAccess is what a member may do with a database that given does not name.
	memberAccess store.Access
	given        map[ids.DatabaseID]store.Access
	// readOnly is set on what onDatabase returns for a database the caller may only read.
	readOnly bool
}

// tokenReaches reports whether the token is not limited to databases other than id.
func (p *principal) tokenReaches(id ids.DatabaseID) bool { return p.dbs == nil || p.dbs[id] }

// access is what the caller may do with database id, short of what the token's scopes leave out.
func (p *principal) access(id ids.DatabaseID) store.Access {
	switch {
	case !p.tokenReaches(id):
		return store.AccessNone
	case p.manages():
		return store.AccessWrite
	}

	if a, ok := p.given[id]; ok {
		return a
	}

	return p.memberAccess
}

// mayUse reports whether the caller may at least read database id.
func (p *principal) mayUse(id ids.DatabaseID) bool { return p.access(id) != store.AccessNone }

// onDatabase is the caller as far as database id goes: without the scopes to change it if they may
// only read it, and nil if it is not to exist for them.
func (p *principal) onDatabase(id ids.DatabaseID) *principal {
	switch p.access(id) {
	case store.AccessWrite:
		return p
	case store.AccessRead:
		q := *p
		q.readOnly, q.scopes = true, map[string]bool{string(gen.DbRead): p.has(gen.DbRead)}

		return &q
	}

	return nil
}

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

// callerKey is what limits by address count a request under.
func callerKey(ctx context.Context) string { return rateKey(clientIP(ctx)) }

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
func (p *principal) has(scope gen.Scope) bool { return covers(p.scopes, scope) }

func covers(scopes map[string]bool, scope gen.Scope) bool {
	if scopes[string(scope)] || scopes[string(gen.OrgAdmin)] {
		return true
	}

	return strings.HasPrefix(string(scope), "db:") && scopes[string(gen.DbAdmin)]
}

// need returns the caller if it holds scope. Anything but a read also needs a verified email.
func need(ctx context.Context, scope gen.Scope) (*principal, error) {
	p, err := needUser(ctx, scope != gen.DbRead)
	if err != nil {
		return nil, err
	}

	if !p.has(scope) {
		if p.readOnly && scope == gen.DbWrite {
			return nil, errReadOnly()
		}

		return nil, errForbidden("token lacks scope " + string(scope))
	}

	return p, nil
}

func errReadOnly() *Error {
	return errForbidden("you may only read this database; an owner or admin of the organization can let you change it")
}

// needUser returns the caller; with verified set, the caller's email must be confirmed.
func needUser(ctx context.Context, verified bool) (*principal, error) {
	p := principalFrom(ctx)
	if p == nil {
		return nil, errUnauthorized()
	}

	if verified && !p.Verified {
		return nil, newError(403, problem.EmailNotVerified, "Email Not Verified", "confirm your email address first, with the token in the mail you were sent")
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

	h, err := s.cfg.Store.GetTokenHolder(ctx, prefix)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, s.unavailable(ctx, err)
	}

	if err != nil {
		return nil, errUnauthorized()
	}

	t := h.Token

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

	if h.UserSuspended {
		return nil, errUserSuspended()
	}

	ip := clientIP(s.withClientIP(r))
	if t.LastUsedAt == nil || now.Sub(*t.LastUsedAt) > touchInterval || (t.Kind == store.TokenSession && ip != "" && ip != t.LastUsedIP) {
		_ = s.cfg.Store.TouchToken(ctx, t.ID, now, ip)
	}

	allowed := map[string]bool{}
	for _, sc := range roleScopes(h.Role) {
		allowed[sc] = true
	}

	p := &principal{TokenID: t.ID, UserID: t.UserID, OrgID: t.OrgID, Role: h.Role, Verified: h.Verified, Kind: t.Kind, person: t.Person, confirmedAt: t.ConfirmedAt, scopes: map[string]bool{}, held: map[string]bool{}, cidrs: h.AllowedCIDRs}
	if !addressAllowed(h.AllowedCIDRs, ip) {
		p.refusedIP = ip
	}
	if p.tokenCIDRs = t.AllowedCIDRs; !addressAllowed(t.AllowedCIDRs, ip) {
		p.tokenRefusedIP = ip
	}
	// Signing in with the organization's provider is the provider's second factor, not ours.
	p.needsMFA = h.RequireMFA && !h.MFA && !t.SSO
	p.needsSSO = h.RequireSSO && t.Kind == store.TokenSession && !t.SSO && h.Role != store.RoleOwner
	p.suspended = h.OrgSuspended
	for _, sc := range t.Scopes {
		p.held[sc] = true

		if allowed[sc] {
			p.scopes[sc] = true
		}
	}

	p.memberAccess = h.MemberAccess
	if h.OwnAccess && !p.manages() {
		if p.given, err = s.cfg.Store.ListDatabaseAccess(ctx, t.OrgID, t.UserID); err != nil {
			return nil, s.unavailable(ctx, err)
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
