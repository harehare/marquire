// Package handler implements the control plane API generated from api/openapi.yaml.
//
// Infrastructure is reached only through interfaces (store.Store, mail.Mailer, RateLimiter,
// Clock), so each can be replaced from Config without touching the handlers.
package handler

import (
	"errors"
	"github.com/harehare/marquire/internal/checks"
	"github.com/harehare/marquire/internal/ids"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/legacy"
	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/oauth"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/provision"
	"github.com/harehare/marquire/internal/ratelimit"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/telemetry"
	"github.com/harehare/marquire/internal/webhook"
)

// RateLimiter counts failures per key. The in-memory ratelimit.Limiter satisfies it; a shared
// implementation (for several control plane processes) can replace it.
type RateLimiter interface {
	Allow(key string) (ok bool, retryAfter time.Duration)
	Fail(key string)
	Reset(key string)
}

// Config holds the Server's dependencies. Only Store, Mailer and Hasher are required.
type Config struct {
	Store  store.Store
	Mailer mail.Mailer
	Hasher *auth.Hasher
	Sealer *auth.Sealer
	// Now is the clock; tests inject their own.
	Now func() time.Time
	// NewLimiter builds a RateLimiter for max failures per window.
	NewLimiter         func(max int, window time.Duration) RateLimiter
	DefaultMqdbVersion string
	// DeleteGrace is how long a deleted database can be brought back; zero removes it at once.
	DeleteGrace time.Duration
	// Issuer is the name authenticator apps show for the TOTP entry.
	Issuer string
	Logger *slog.Logger
	// Checks runs the checks of databases when someone asks; nil means it cannot.
	Checks *checks.Runner
	// ExportDir is where backup exports uploaded by agents are kept. Empty disables exports.
	ExportDir string
	// AllowPrivateWebhooks lets webhooks use http and local addresses. For development only.
	AllowPrivateWebhooks bool
	// TrustedProxies are the reverse proxies whose X-Forwarded-For header is believed. Empty
	// means no header is trusted and the peer address is the client.
	TrustedProxies []netip.Prefix
	// Telemetry records metrics and traces; nil means none.
	Telemetry *telemetry.Telemetry
	// OAuth lists the identity providers people may sign in with. Signing in with one also needs
	// PublicURL, this service's address as browsers see it (https://marquire.example.com): the
	// provider sends the browser back to it, and the console is reached through it.
	OAuth     []oauth.Provider
	PublicURL string
	// GitHubActionsIssuer is who signs the identity tokens CI trusts accept; the default is
	// GitHub's. GitHubActionsClient fetches its keys.
	GitHubActionsIssuer string
	GitHubActionsClient *http.Client
	// ClientMetadata fetches the metadata documents OAuth clients identify themselves with. The
	// default refuses addresses that are not public.
	ClientMetadata *http.Client
	// SSOAllowPrivate lets an organization's identity provider be an http address or a local one.
	// For development only. SSOClient reaches providers; the default refuses non-public addresses
	// unless SSOAllowPrivate.
	SSOAllowPrivate bool
	SSOClient       *http.Client
	// NoReplication is set when the service knows nothing would copy a replicated database.
	NoReplication bool
	// NoSemanticSearch is set when the service has no embeddings API.
	NoSemanticSearch bool
}

type limiters struct {
	loginPair, loginEmail, loginIP, signupIP, verifyIP, mfaUser, resendUser RateLimiter
	// Password reset and change, and invitations.
	resetIP, resetEmail, confirmIP, pwUser, inviteOrg, deleteOrg RateLimiter
	// Sign-in with a provider: starts and callbacks, and wrong or reused one-time codes.
	oauthIP, oauthExchangeIP RateLimiter
	// Failed CI exchanges by address, and tokens issued by trust.
	ciIP, ciTrust RateLimiter
	// The authorization server of MCP clients: registrations, authorization requests, and failed
	// token requests.
	oauthRegisterIP, oauthAuthorizeIP, oauthTokenIP RateLimiter
	// Operators looking users up, per operator.
	adminLookup RateLimiter
	reviewMail  RateLimiter
}

// Server implements gen.StrictServerInterface.
type Server struct {
	cfg    Config
	router routers.Router
	lim    limiters
	status statusCache
	github *oauth.ActionsVerifier
	issuer string // of the authorization server; "" when OAuth is off
}

// NewWithAuth returns the API's http.Handler and the Authenticator, so other front doors (the
// gateway) check tokens exactly as the API does.
func NewWithAuth(cfg Config) (http.Handler, *Authenticator, error) {
	if cfg.Store == nil || cfg.Mailer == nil || cfg.Hasher == nil {
		return nil, nil, errors.New("handler: Store, Mailer and Hasher are required")
	}

	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}

	if cfg.Telemetry == nil {
		cfg.Telemetry = telemetry.Noop()
	}

	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}

	if cfg.DefaultMqdbVersion == "" {
		cfg.DefaultMqdbVersion = provision.MinMqdbVersion
	}

	if cfg.Issuer == "" {
		cfg.Issuer = "Marquire"
	}

	if cfg.NewLimiter == nil {
		now := cfg.Now
		cfg.NewLimiter = func(max int, window time.Duration) RateLimiter { return ratelimit.New(max, window, now) }
	}

	if cfg.Sealer == nil {
		return nil, nil, errors.New("handler: Sealer is required")
	}

	if cfg.SSOClient == nil {
		cfg.SSOClient = webhook.NewClient(cfg.SSOAllowPrivate, 10*time.Second)
	}

	if cfg.ClientMetadata == nil {
		cfg.ClientMetadata = webhook.NewClient(false, 5*time.Second)
	}

	spec, err := gen.GetSwagger()
	if err != nil {
		return nil, nil, err
	}

	router, err := legacy.NewRouter(spec)
	if err != nil {
		return nil, nil, err
	}
	s := &Server{cfg: cfg, router: router, lim: limiters{
		loginPair:   cfg.NewLimiter(5, 15*time.Minute),
		loginEmail:  cfg.NewLimiter(100, time.Hour),
		loginIP:     cfg.NewLimiter(30, 15*time.Minute),
		signupIP:    cfg.NewLimiter(10, time.Hour),
		verifyIP:    cfg.NewLimiter(10, 15*time.Minute),
		mfaUser:     cfg.NewLimiter(5, 15*time.Minute),
		resendUser:  cfg.NewLimiter(3, time.Hour),
		resetIP:     cfg.NewLimiter(10, time.Hour),
		resetEmail:  cfg.NewLimiter(3, time.Hour),
		confirmIP:   cfg.NewLimiter(10, 15*time.Minute),
		pwUser:      cfg.NewLimiter(5, 15*time.Minute),
		inviteOrg:   cfg.NewLimiter(20, time.Hour),
		deleteOrg:   cfg.NewLimiter(3, 24*time.Hour), // each new organization starts with a fresh allowance
		adminLookup: cfg.NewLimiter(60, time.Minute),
		reviewMail:  cfg.NewLimiter(20, time.Hour),

		oauthIP:         cfg.NewLimiter(40, 15*time.Minute),
		ciIP:            cfg.NewLimiter(30, 15*time.Minute),
		ciTrust:         cfg.NewLimiter(100, time.Hour),
		oauthExchangeIP: cfg.NewLimiter(10, 15*time.Minute),

		oauthRegisterIP:  cfg.NewLimiter(20, time.Hour),
		oauthAuthorizeIP: cfg.NewLimiter(40, 15*time.Minute),
		oauthTokenIP:     cfg.NewLimiter(20, 15*time.Minute),
	}, issuer: issuerOf(cfg.PublicURL),
		github: &oauth.ActionsVerifier{Issuer: cfg.GitHubActionsIssuer, HTTP: cfg.GitHubActionsClient, Now: cfg.Now}}
	strict := gen.NewStrictHandlerWithOptions(s, nil, gen.StrictHTTPServerOptions{
		RequestErrorHandlerFunc:  requestError,
		ResponseErrorHandlerFunc: responseError(cfg.Logger),
	})
	mux := gen.HandlerWithOptions(strict, gen.StdHTTPServerOptions{
		BaseURL:          "/v1",
		ErrorHandlerFunc: requestError,
	})
	routeOf := func(r *http.Request) string {
		if route, _, err := s.router.FindRoute(r); err == nil {
			return route.Path
		}

		return "unmatched"
	}

	return cfg.Telemetry.HTTPServer(routeOf, s.accessLog(s.secure(mux))), &Authenticator{s: s}, nil
}

var _ gen.StrictServerInterface = (*Server)(nil)

// Authenticator resolves bearer tokens to callers outside the generated API.
type Authenticator struct{ s *Server }

// Caller is an authenticated user acting in one org.
type Caller struct {
	UserID   string
	OrgID    ids.OrgID
	Role     store.Role
	Verified bool
	p        *principal
	s        *Server
}

// AllowsRequest reports whether the organization accepts the address r comes from. Resolve has
// checked it; this is for a caller remembered from an earlier request.
func (c Caller) AllowsRequest(r *http.Request) bool {
	ip := clientIP(c.s.withClientIP(r))

	return addressAllowed(c.p.cidrs, ip) && addressAllowed(c.p.tokenCIDRs, ip)
}

// Author is the user whose changes the caller's are: whoever made the token, except that what a CI
// workflow does is its repository's, not that of the member who set the trust up.
func (c Caller) Author() string {
	if c.p.Kind == store.TokenCI {
		return ""
	}

	return c.UserID
}

// Can reports whether the caller holds scope (token scopes within the role's limit).
func (c Caller) Can(scope gen.Scope) bool { return c.p.has(scope) }

// CanUseDatabase reports whether database id is there for the caller: their token reaches it, and
// their organization lets them at least read it.
func (c Caller) CanUseDatabase(id ids.DatabaseID) bool { return c.p.mayUse(id) }

// CanWriteDatabase reports whether their organization also lets them change it.
func (c Caller) CanWriteDatabase(id ids.DatabaseID) bool {
	return c.p.access(id) == store.AccessWrite
}

// Authenticate checks the Authorization header. On failure it has already written the
// problem+json response and returns false.
func (a *Authenticator) Authenticate(w http.ResponseWriter, r *http.Request) (Caller, bool) {
	c, res := a.Resolve(w, r)
	return c, res == AuthOK
}

// AuthResult is the outcome of Resolve.
type AuthResult int

const (
	AuthOK AuthResult = iota
	// AuthDenied: the credential is missing or wrong; the response has been written.
	AuthDenied
	// AuthUnavailable: the credential could not be checked because the store failed. Nothing
	// was written, so the caller may fall back to what it remembers, or answer 503 itself.
	AuthUnavailable
)

// Resolve is Authenticate that tells a rejected credential from an unreachable store.
func (a *Authenticator) Resolve(w http.ResponseWriter, r *http.Request) (Caller, AuthResult) {
	p, e := a.s.authenticate(r)
	switch {
	case e == nil && p.tokenRefusedIP != "":
		e = errTokenAddress(p.tokenRefusedIP)
	case e == nil && p.refusedIP != "":
		e = errAddress(p.refusedIP)
	case e == nil && p.needsMFA:
		e = errOrgMFA()
	case e == nil && p.needsSSO:
		e = errOrgSSO(p.OrgID)
	case e == nil && p.suspended:
		e = errSuspended()
	case e == nil:
		return Caller{s: a.s, UserID: p.UserID, OrgID: p.OrgID, Role: p.Role, Verified: p.Verified, p: p}, AuthOK
	case e.Status == http.StatusServiceUnavailable:
		return Caller{}, AuthUnavailable
	}
	writeProblem(w, r, e)

	return Caller{}, AuthDenied
}

// Problem writes an RFC 9457 error in the API's shape.
func (a *Authenticator) Problem(w http.ResponseWriter, r *http.Request, status int, code problem.Code, title, detail string, retryAfter time.Duration) {
	e := newError(status, code, title, detail)
	e.RetryAfter = retryAfter
	writeProblem(w, r, e)
}
