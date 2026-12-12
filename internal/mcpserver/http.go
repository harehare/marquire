package mcpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/harehare/marquire/client"
)

// HTTPOptions configure the remote server.
type HTTPOptions struct {
	// PublicURL is the address browsers reach the service at, if it differs from the Host the
	// service sees. It is one of the two origins a browser may call from.
	PublicURL string
	Version   string
}

// maxMessage caps one request: the largest document the API takes, with room for escaping.
const maxMessage = 4 << 20

// protocolVersions are the revisions of MCP whose Streamable HTTP transport this answers.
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

		if v := r.Header.Get("MCP-Protocol-Version"); v != "" && !protocolVersions[v] {
			http.Error(w, "unsupported MCP-Protocol-Version", http.StatusBadRequest)
			return
		}

		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" {
			unauthorized(w)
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

		c := client.New("http://mcp.internal", token)
		c.HTTP = &http.Client{Transport: &local{api: api, from: r}}
		c.UserAgent = "marquire-mcp"

		// A bad token is an HTTP 401, not a failing tool. Other refusals (a token without the
		// scope to read the account) are left to the tools.
		var refused *client.Error
		if _, err := c.Me(r.Context()); errors.As(err, &refused) && refused.Status == http.StatusUnauthorized {
			unauthorized(w)
			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMessage))
		if err != nil {
			http.Error(w, "request too large or unreadable", http.StatusRequestEntityTooLarge)
			return
		}
		s := New(c, Options{Database: r.URL.Query().Get("db"), Write: write, Version: o.Version})

		var req request
		if err := json.Unmarshal(body, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, response(nil, nil, &rpcError{-32700, "parse error"}))
			return
		}

		// A notification, or an answer to a request this server never makes.
		if req.ID == nil || req.Method == "" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		result, rerr := s.dispatch(r.Context(), req)
		writeJSON(w, http.StatusOK, response(req.ID, result, rerr))
	})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="marquire"`)
	http.Error(w, "a valid API token is required: Authorization: Bearer <token>", http.StatusUnauthorized)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// local is a transport that hands a request to the API in this process. The request keeps the
// address the MCP caller came from, for the audit log and rate limits.
type local struct {
	api  http.Handler
	from *http.Request
}

func (l *local) RoundTrip(req *http.Request) (*http.Response, error) {
	in := req.Clone(req.Context())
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
