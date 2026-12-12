package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/harehare/marquire/client"
	"github.com/harehare/marquire/internal/problem"
)

// HTTPOptions configure the remote server.
type HTTPOptions struct {
	// PublicURL is the address browsers reach the service at, if it differs from the Host the
	// service sees. It is one of the two origins a browser may call from.
	PublicURL string
	Version   string
	// ResourceMetadata is where an OAuth client learns how to sign in (RFC 9728). Empty when the
	// server takes API tokens only.
	ResourceMetadata string
}

// maxMessage caps one request: the largest document the API takes, with room for escaping.
const maxMessage = 4 << 20

// protocolVersions are the revisions with a handshake that this answers (see modern.go for the
// one without).
var protocolVersions = map[string]bool{protocolVersion: true, "2025-03-26": true}

// Handler serves MCP over Streamable HTTP, without sessions: every POST is one message and gets
// one JSON answer, so any control plane process can take any request. api is the public API,
// which every tool goes through with the caller's own token. The URL chooses what stdio takes as
// flags: ?db=NAME pins one database and ?write=true allows changes.
func Handler(api http.Handler, o HTTPOptions) http.Handler {
	public, _ := url.Parse(o.PublicURL)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Browsers send Origin. Refusing foreign ones keeps a web page from reaching a server on
		// the user's own network through DNS rebinding.
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Host == "" || (u.Host != r.Host && (public == nil || u.Host != public.Host)) {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
		}

		if r.Method != http.MethodPost { // no server-initiated stream and no session to end
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "use POST", http.StatusMethodNotAllowed)

			return
		}

		write := false
		if v := r.URL.Query().Get("write"); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				http.Error(w, "write must be true or false", http.StatusBadRequest)
				return
			}
			write = b
		}

		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			o.unauthorized(w, write, false)
			return
		}

		c := client.New("http://mcp.internal", token)
		c.HTTP = &http.Client{Transport: &local{api: api, from: r}}
		c.UserAgent = "marquire-mcp"

		// A bad token is an HTTP 401, not a failing tool. Other refusals (a token without the
		// scope to read the account) are left to the tools.
		var refused *client.Error
		if _, err := c.Me(r.Context()); errors.As(err, &refused) {
			switch {
			case refused.Status == http.StatusUnauthorized:
				o.unauthorized(w, write, true)
				return
			case strings.HasSuffix(refused.Type, ":"+string(problem.IPNotAllowed)), strings.HasSuffix(refused.Type, ":"+string(problem.OrgMFARequired)):
				http.Error(w, refused.Detail, http.StatusForbidden)
				return
			}
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMessage))
		if err != nil {
			http.Error(w, "request too large or unreadable", http.StatusRequestEntityTooLarge)
			return
		}
		s := New(c, Options{Database: r.URL.Query().Get("db"), Write: write, Version: o.Version})

		var req request
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, response(nil, nil, &rpcError{Code: -32700, Message: "parse error"}))
			return
		}

		envelope, stateless := modern(r, req)
		if v := r.Header.Get("MCP-Protocol-Version"); !stateless && v != "" && !protocolVersions[v] {
			http.Error(w, "unsupported MCP-Protocol-Version", http.StatusBadRequest)
			return
		}

		// A notification, or an answer to a request this server never makes.
		if req.ID == nil || req.Method == "" {
			w.WriteHeader(http.StatusAccepted)
			return
		}

		if stateless {
			s.serveModern(w, r, req, envelope)
			return
		}
		result, rerr := s.dispatch(r.Context(), req)
		writeJSON(w, http.StatusOK, response(req.ID, result, rerr))
	})
}

// unauthorized answers 401, telling an OAuth client where to sign in and what to ask for.
func (o HTTPOptions) unauthorized(w http.ResponseWriter, write, invalid bool) {
	challenge := `Bearer realm="marquire"`
	if invalid {
		challenge += `, error="invalid_token"`
	}

	if o.ResourceMetadata != "" {
		scope := "db:read"
		if write {
			scope += " db:write"
		}
		challenge += `, resource_metadata="` + o.ResourceMetadata + `", scope="` + scope + `"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	http.Error(w, "a valid token is required: sign in with OAuth, or send Authorization: Bearer <API token>", http.StatusUnauthorized)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type inProcess struct{}

// InProcess reports whether a request is one the MCP server makes into the API for its caller.
// Only this process can set it, so it cannot be claimed from outside.
func InProcess(ctx context.Context) bool {
	v, _ := ctx.Value(inProcess{}).(bool)
	return v
}

// local is a transport that hands a request to the API in this process. The request keeps the
// address the MCP caller came from, for the audit log and rate limits.
type local struct {
	api  http.Handler
	from *http.Request
}

func (l *local) RoundTrip(req *http.Request) (*http.Response, error) {
	in := req.Clone(context.WithValue(req.Context(), inProcess{}, true))
	// Shape it as a server receives one: the API's router does not match an absolute URL.
	in.URL = &url.URL{Path: req.URL.Path, RawPath: req.URL.RawPath, RawQuery: req.URL.RawQuery}
	in.RemoteAddr, in.RequestURI, in.Host = l.from.RemoteAddr, in.URL.RequestURI(), l.from.Host
	if in.Body == nil {
		in.Body = http.NoBody
	}

	for _, v := range l.from.Header.Values("X-Forwarded-For") {
		in.Header.Add("X-Forwarded-For", v)
	}
	rec := &recorder{header: http.Header{}}
	l.api.ServeHTTP(rec, in)

	if rec.status == 0 {
		rec.status = http.StatusOK
	}

	return &http.Response{StatusCode: rec.status, Status: http.StatusText(rec.status), Header: rec.header,
		Body: io.NopCloser(&rec.body), ContentLength: int64(rec.body.Len()), Request: req}, nil
}

type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 && status >= 200 {
		r.status = status
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return r.body.Write(b)
}
