package handler

// The OAuth 2.1 authorization server of the remote MCP server (ADR-0034). These are the endpoints
// applications call; the person's side (consent, connected applications) is in grants.go.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

const (
	accessTTL   = time.Hour
	codeTTL     = 5 * time.Minute
	grantIdle   = 30 * 24 * time.Hour
	grantMax    = 90 * 24 * time.Hour
	requestTTL  = 10 * time.Minute
	metadataTTL = 5 * time.Minute
	// maxClientDocument bounds a registration and a client's metadata document.
	maxClientDocument = 64 << 10

	refreshPrefix = "mqo_"
)

// authzRequest is a checked authorization request on its way to the consent page. It travels
// sealed, so the page cannot change who is asking or where the answer goes.
type authzRequest struct {
	Purpose     string    `json:"p"`
	ClientID    string    `json:"client_id"`
	ClientName  string    `json:"client_name"`
	RedirectURI string    `json:"redirect_uri"`
	State       string    `json:"state,omitempty"`
	Challenge   string    `json:"challenge"`
	Write       bool      `json:"write,omitempty"`
	Database    string    `json:"database,omitempty"`
	ExpiresAt   time.Time `json:"exp"`
}

const authzPurpose = "mcp-authz"

type authzServer struct {
	s      *Server
	issuer string

	mu    sync.Mutex
	cache map[string]cachedClient
}

type cachedClient struct {
	client store.OAuthClient
	until  time.Time
}

// issuerOf is the authorization server's identifier for a public URL, or "" if OAuth must stay
// off: it needs an address of its own, over https unless it is this computer.
func issuerOf(publicURL string) string {
	u, err := url.Parse(strings.TrimSuffix(publicURL, "/"))
	if err != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.User != nil {
		return ""
	}

	if u.Scheme != "https" && !(u.Scheme == "http" && loopbackHost(u.Hostname())) {
		return ""
	}

	return u.Scheme + "://" + u.Host
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

// OAuthPatterns are the paths OAuth answers, as http.ServeMux patterns.
var OAuthPatterns = []string{
	"GET /.well-known/oauth-protected-resource", "GET /.well-known/oauth-protected-resource/mcp",
	"GET /.well-known/oauth-authorization-server", "GET /oauth/authorize", "POST /oauth/token", "POST /oauth/register",
}

// OAuth returns the authorization server, and the address of the metadata a refused MCP request
// points to. Both are empty when there is no usable public URL.
func (a *Authenticator) OAuth() (http.Handler, string) {
	s := a.s
	if s.issuer == "" {
		return nil, ""
	}
	z := &authzServer{s: s, issuer: s.issuer, cache: map[string]cachedClient{}}

	mux := http.NewServeMux()
	handlers := []http.HandlerFunc{z.resource, z.resource, z.metadata, z.authorize, z.token, z.register}
	for i, pattern := range OAuthPatterns {
		mux.HandleFunc(pattern, handlers[i])
	}

	return s.accessLog(mux), s.issuer + "/.well-known/oauth-protected-resource/mcp"
}

func retryAfterSeconds(wait time.Duration) string {
	return strconv.Itoa(int((wait + time.Second - 1) / time.Second))
}

func oauthJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, status int, code, description string) {
	oauthJSON(w, status, map[string]string{"error": code, "error_description": description})
}

var mcpScopes = []string{string(gen.DbRead), string(gen.DbWrite)}

func (z *authzServer) resource(w http.ResponseWriter, _ *http.Request) {
	oauthJSON(w, http.StatusOK, map[string]any{
		"resource": z.issuer + "/mcp", "authorization_servers": []string{z.issuer},
		"scopes_supported": mcpScopes, "bearer_methods_supported": []string{"header"}, "resource_name": "Marquire",
	})
}

func (z *authzServer) metadata(w http.ResponseWriter, _ *http.Request) {
	oauthJSON(w, http.StatusOK, map[string]any{
		"issuer": z.issuer, "authorization_endpoint": z.issuer + "/oauth/authorize",
		"token_endpoint": z.issuer + "/oauth/token", "registration_endpoint": z.issuer + "/oauth/register",
		"scopes_supported": mcpScopes, "response_types_supported": []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	})
}

// allowed counts one call from the caller's address and says whether it may go on.
func (z *authzServer) allowed(w http.ResponseWriter, r *http.Request, l RateLimiter) bool {
	ip := clientIP(z.s.withClientIP(r))
	ok, wait := l.Allow(ip)
	if !ok {
		w.Header().Set("Retry-After", retryAfterSeconds(wait))
		oauthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many requests")

		return false
	}
	l.Fail(ip)

	return true
}

func (z *authzServer) register(w http.ResponseWriter, r *http.Request) {
	if !z.allowed(w, r, z.s.lim.oauthRegisterIP) {
		return
	}

	var req struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxClientDocument)).Decode(&req); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "the body must be a JSON object")
		return
	}

	if !validRedirects(req.RedirectURIs) {
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "give 1 to 10 redirect_uris, each https or on a loopback address")
		return
	}

	now := z.s.cfg.Now()
	c := store.OAuthClient{ID: ids.New(), Name: clientName(req.ClientName), RedirectURIs: req.RedirectURIs, CreatedAt: now}
	if err := z.s.cfg.Store.CleanOAuth(r.Context(), now); err != nil {
		z.s.cfg.Logger.WarnContext(r.Context(), "oauth: clean up", "error", err)
	}

	if err := z.s.cfg.Store.CreateOAuthClient(r.Context(), c); err != nil {
		z.serverError(w, r, err)
		return
	}
	// Every client is public whatever it asked for: there are no client secrets.
	oauthJSON(w, http.StatusCreated, map[string]any{
		"client_id": c.ID, "client_name": c.Name, "redirect_uris": c.RedirectURIs, "token_endpoint_auth_method": "none",
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
		"client_id_issued_at": now.Unix(),
	})
}

func (z *authzServer) serverError(w http.ResponseWriter, r *http.Request, err error) {
	z.s.cfg.Logger.ErrorContext(r.Context(), "oauth", "path", r.URL.Path, "error", err)
	oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "try again shortly")
}

// clientName makes an application's own name safe to show.
func clientName(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return -1 // control characters, and marks that reorder the text around them
		}

		return r
	}, name))

	if runes := []rune(name); len(runes) > 80 {
		name = string(runes[:80])
	}

	if name == "" {
		return "An unnamed application"
	}

	return name
}

func validRedirects(uris []string) bool {
	if len(uris) == 0 || len(uris) > 10 {
		return false
	}

	for _, raw := range uris {
		u, err := url.Parse(raw)
		if err != nil || len(raw) > 2000 || u.Host == "" || u.Fragment != "" || u.User != nil {
			return false
		}

		if u.Scheme != "https" && !(u.Scheme == "http" && loopbackHost(u.Hostname())) {
			return false
		}
	}

	return true
}

// redirectMatches compares exactly, except that a loopback redirect may use any port: a program
// on this computer listens on whichever is free.
func redirectMatches(registered []string, got string) bool {
	g, err := url.Parse(got)
	if err != nil {
		return false
	}

	return slices.ContainsFunc(registered, func(want string) bool {
		if want == got {
			return true
		}
		w, err := url.Parse(want)

		return err == nil && w.Scheme == "http" && g.Scheme == "http" && loopbackHost(w.Hostname()) && w.Hostname() == g.Hostname() &&
			w.EscapedPath() == g.EscapedPath() && w.RawQuery == g.RawQuery && g.Fragment == "" && g.User == nil
	})
}

var errUnknownClient = errors.New("unknown client")

// client finds an application: a registration, or the metadata document its id is the address of.
func (z *authzServer) client(ctx context.Context, id string) (store.OAuthClient, error) {
	if !strings.HasPrefix(id, "https://") {
		c, err := z.s.cfg.Store.GetOAuthClient(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			err = errUnknownClient
		}

		return c, err
	}

	now := z.s.cfg.Now()
	z.mu.Lock()
	hit, ok := z.cache[id]
	z.mu.Unlock()

	if ok && now.Before(hit.until) {
		return hit.client, nil
	}

	c, err := z.fetchClient(ctx, id)
	if err != nil {
		return c, err
	}

	z.mu.Lock()
	if len(z.cache) >= 1000 {
		clear(z.cache)
	}
	z.cache[id] = cachedClient{c, now.Add(metadataTTL)}
	z.mu.Unlock()

	return c, nil
}

func (z *authzServer) fetchClient(ctx context.Context, id string) (store.OAuthClient, error) {
	u, err := url.Parse(id)
	if err != nil || u.Host == "" || u.Path == "" || u.Path == "/" || u.Fragment != "" || u.User != nil || len(id) > 2000 {
		return store.OAuthClient{}, errUnknownClient
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return store.OAuthClient{}, errUnknownClient
	}
	req.Header.Set("Accept", "application/json")

	res, err := z.s.cfg.ClientMetadata.Do(req)
	if err != nil {
		z.s.cfg.Logger.InfoContext(ctx, "oauth: cannot fetch a client metadata document", "client_id", id, "error", err)
		return store.OAuthClient{}, errUnknownClient
	}
	defer res.Body.Close()

	var doc struct {
		ClientID     string   `json:"client_id"`
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, maxClientDocument)).Decode(&doc) != nil ||
		doc.ClientID != id || !validRedirects(doc.RedirectURIs) {
		return store.OAuthClient{}, errUnknownClient
	}

	return store.OAuthClient{ID: id, Name: clientName(doc.ClientName), RedirectURIs: doc.RedirectURIs}, nil
}

// resourceOK reports whether a resource indicator names the MCP server, and which database its
// query pins.
func (z *authzServer) resourceOK(resource string) (database string, ok bool) {
	if resource == "" {
		return "", true
	}

	u, err := url.Parse(resource)
	if err != nil || u.Fragment != "" || u.Scheme+"://"+u.Host != z.issuer || strings.TrimSuffix(u.Path, "/") != "/mcp" {
		return "", false
	}

	return u.Query().Get("db"), true
}

// redirectWith adds the answer to a redirect URI, with the issuer (RFC 9207).
func redirectWith(issuer, redirectURI, state string, params ...string) string {
	u, err := url.Parse(redirectURI)
	if err != nil {
		return redirectURI // checked when the request was accepted
	}
	q := u.Query()
	for i := 0; i+1 < len(params); i += 2 {
		q.Set(params[i], params[i+1])
	}

	if state != "" {
		q.Set("state", state)
	}
	q.Set("iss", issuer)
	u.RawQuery = q.Encode()

	return u.String()
}

func (z *authzServer) authorize(w http.ResponseWriter, r *http.Request) {
	if !z.allowed(w, r, z.s.lim.oauthAuthorizeIP) {
		return
	}
	q := r.URL.Query()
	w.Header().Set("Cache-Control", "no-store")

	// Until the client and its redirect are known to belong together, errors are shown here:
	// redirecting would send the browser wherever the link says.
	c, err := z.client(r.Context(), q.Get("client_id"))
	if errors.Is(err, errUnknownClient) {
		http.Error(w, "This application is not registered here. Connect it again from the application.", http.StatusBadRequest)
		return
	} else if err != nil {
		z.serverError(w, r, err)
		return
	}

	redirect := q.Get("redirect_uri")
	if !redirectMatches(c.RedirectURIs, redirect) {
		http.Error(w, "This application did not register the address it asks to be sent back to.", http.StatusBadRequest)
		return
	}

	refuse := func(code, description string) {
		http.Redirect(w, r, redirectWith(z.issuer, redirect, q.Get("state"), "error", code, "error_description", description), http.StatusFound)
	}
	if q.Get("response_type") != "code" {
		refuse("unsupported_response_type", "only the authorization code flow is supported")
		return
	}

	if n := len(q.Get("code_challenge")); q.Get("code_challenge_method") != "S256" || n < 43 || n > 128 {
		refuse("invalid_request", "PKCE with S256 is required")
		return
	}

	database, ok := z.resourceOK(q.Get("resource"))
	if !ok {
		refuse("invalid_target", "the resource must be "+z.issuer+"/mcp")
		return
	}

	if len(q.Get("state")) > 2000 || len(database) > 200 {
		refuse("invalid_request", "a parameter is too long")
		return
	}

	if z.s.cfg.Sealer == nil {
		refuse("server_error", "not configured")
		return
	}

	payload, err := json.Marshal(authzRequest{Purpose: authzPurpose, ClientID: c.ID, ClientName: c.Name, RedirectURI: redirect,
		State: q.Get("state"), Challenge: q.Get("code_challenge"), Write: slices.Contains(strings.Fields(q.Get("scope")), string(gen.DbWrite)),
		Database: database, ExpiresAt: z.s.cfg.Now().Add(requestTTL)})
	if err != nil {
		z.serverError(w, r, err)
		return
	}

	sealed, err := z.s.cfg.Sealer.Seal(string(payload))
	if err != nil {
		z.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, z.issuer+"/authorize?request="+url.QueryEscape(sealed), http.StatusFound)
}

// errGrant is a refusal of the token endpoint.
type errGrant string

func (e errGrant) Error() string { return string(e) }

func (z *authzServer) token(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(z.s.withClientIP(r))
	if ok, wait := z.s.lim.oauthTokenIP.Allow(ip); !ok {
		w.Header().Set("Retry-After", retryAfterSeconds(wait))
		oauthError(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many failed requests")

		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxClientDocument)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "send a form")
		return
	}

	var res map[string]any
	var err error
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		res, err = z.exchange(r.Context(), r.PostForm, store.OAuthCode, r.PostForm.Get("code"))
	case "refresh_token":
		res, err = z.exchange(r.Context(), r.PostForm, store.OAuthRefresh, strings.TrimPrefix(r.PostForm.Get("refresh_token"), refreshPrefix))
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "use authorization_code or refresh_token")
		return
	}

	var refused errGrant
	if errors.As(err, &refused) {
		z.s.lim.oauthTokenIP.Fail(ip)
		oauthError(w, http.StatusBadRequest, "invalid_grant", string(refused))

		return
	} else if err != nil {
		z.serverError(w, r, err)
		return
	}
	oauthJSON(w, http.StatusOK, res)
}

// exchange trades a code or a refresh token, "id.secret", for new tokens. Using either twice
// means two parties hold it, so the whole grant ends.
func (z *authzServer) exchange(ctx context.Context, form url.Values, kind, presented string) (map[string]any, error) {
	st, now := z.s.cfg.Store, z.s.cfg.Now()
	id, secret, _ := strings.Cut(presented, ".")
	invalid := errGrant("the " + kind + " is invalid, expired or already used")

	v, err := st.GetOAuthSecret(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, invalid
	} else if err != nil {
		return nil, err
	}

	if matched, _ := z.s.cfg.Hasher.Match(secretInput(secret), v.Hash); !matched || v.Kind != kind {
		return nil, invalid
	}

	g, err := st.GetOAuthGrant(ctx, v.GrantID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, invalid
	} else if err != nil {
		return nil, err
	}

	end := func() (map[string]any, error) {
		if err := st.RevokeOAuthGrant(ctx, g.ID, now); err != nil {
			return nil, err
		}

		return nil, invalid
	}
	if v.UsedAt != nil {
		z.s.cfg.Logger.WarnContext(ctx, "oauth: a used "+kind+" was presented again; the grant ends", "grant", g.ID)
		return end()
	}

	if g.RevokedAt != nil || !now.Before(v.ExpiresAt) || form.Get("client_id") != g.ClientID {
		return nil, invalid
	}

	if _, ok := z.resourceOK(form.Get("resource")); !ok {
		return nil, invalid
	}

	if kind == store.OAuthCode {
		verifier := form.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))

		if len(verifier) < 43 || len(verifier) > 128 || base64.RawURLEncoding.EncodeToString(sum[:]) != v.Challenge || form.Get("redirect_uri") != v.RedirectURI {
			return nil, invalid
		}
	} else if g.LastUsedAt == nil || now.Sub(*g.LastUsedAt) >= grantIdle || now.Sub(g.CreatedAt) >= grantMax {
		return end()
	}

	if _, err := st.GetMembership(ctx, g.OrgID, g.UserID); errors.Is(err, store.ErrNotFound) {
		return end()
	} else if err != nil {
		return nil, err
	}

	var res map[string]any
	err = st.Tx(ctx, func(tx store.Store) error {
		if err := tx.ConsumeOAuthSecret(ctx, v.ID, now); errors.Is(err, store.ErrNotFound) {
			return invalid // another request got there first
		} else if err != nil {
			return err
		}
		var err error
		res, err = z.issue(ctx, tx, g, now)

		return err
	})

	return res, err
}

// secretInput separates these hashes from those of other secrets.
func secretInput(secret string) string { return "oauth:" + secret }

// newSecret stores a code or refresh token and returns what to hand out.
func (s *Server) newSecret(ctx context.Context, st store.Store, v store.OAuthSecret) (string, error) {
	secret := ids.Random(20)
	v.ID, v.Hash = ids.New(), s.cfg.Hasher.Hash(secretInput(secret))

	return v.ID + "." + secret, st.CreateOAuthSecret(ctx, v)
}

// issue makes the next access token and refresh token of a grant.
func (z *authzServer) issue(ctx context.Context, tx store.Store, g store.OAuthGrant, now time.Time) (map[string]any, error) {
	if err := tx.DeleteExpiredGrantTokens(ctx, g.ID, now); err != nil {
		return nil, err
	}

	access, prefix := auth.NewToken()
	expires := now.Add(accessTTL)
	if err := tx.CreateToken(ctx, store.Token{ID: ids.New(), UserID: g.UserID, OrgID: g.OrgID, Name: g.ClientName, Prefix: prefix,
		Hash: z.s.cfg.Hasher.Hash(access), Scopes: g.Scopes, DatabaseIDs: g.DatabaseIDs, CreatedAt: now, ExpiresAt: &expires,
		Kind: store.TokenOAuth, GrantID: g.ID}); err != nil {
		return nil, err
	}

	until := now.Add(grantIdle)
	if last := g.CreatedAt.Add(grantMax); last.Before(until) {
		until = last
	}

	refresh, err := z.s.newSecret(ctx, tx, store.OAuthSecret{Kind: store.OAuthRefresh, GrantID: g.ID, ExpiresAt: until})
	if err != nil {
		return nil, err
	}

	if err := tx.TouchOAuthGrant(ctx, g.ID, now); err != nil {
		return nil, err
	}

	return map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(accessTTL.Seconds()),
		"refresh_token": refreshPrefix + refresh, "scope": strings.Join(g.Scopes, " ")}, nil
}
