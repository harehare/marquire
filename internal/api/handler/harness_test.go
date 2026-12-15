package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/harehare/marquire/internal/ids"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/legacy"
	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/api/handler"
	"github.com/harehare/marquire/internal/auth"
	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/store"
	_ "github.com/harehare/marquire/internal/store/sqlstore"
)

// env is a running API whose every response is checked against api/openapi.yaml.
type env struct {
	t     *testing.T
	h     http.Handler
	authn *handler.Authenticator
	store store.Store
	mail  *mail.Recorder
	clock *atomic.Int64
	// ip is the peer address of requests; tests change it to act as another client.
	ip    string
	route func(*http.Request) (*openapi3filter.RequestValidationInput, error)
}

func newEnv(t *testing.T, mut ...func(*handler.Config)) *env {
	t.Helper()

	st, err := store.Open(context.Background(), "sqlite://"+filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	clock := &atomic.Int64{}
	clock.Store(time.Date(2026, 1, 1, 0, 0, 5, 0, time.UTC).UnixMicro())
	rec := &mail.Recorder{}
	pepper := []byte("test-pepper")

	cfg := handler.Config{
		Store: st, Mailer: rec, Hasher: auth.NewHasher(pepper), Sealer: auth.NewSealer(pepper),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return time.UnixMicro(clock.Add(1000)).UTC() },
	}
	for _, m := range mut {
		m(&cfg)
	}

	h, authn, err := handler.NewWithAuth(cfg)
	if err != nil {
		t.Fatal(err)
	}

	spec, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}

	router, err := legacy.NewRouter(spec)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, h: h, authn: authn, store: st, mail: rec, clock: clock, ip: "192.0.2.1:4000"}
	e.route = func(r *http.Request) (*openapi3filter.RequestValidationInput, error) {
		route, params, err := router.FindRoute(r)
		if err != nil {
			return nil, err
		}

		return &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route,
			Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc}}, nil
	}

	return e
}

func (e *env) now() time.Time { return time.UnixMicro(e.clock.Load()).UTC() }

func (e *env) advance(d time.Duration) { e.clock.Add(d.Microseconds()) }

type resp struct {
	Status int
	Header http.Header
	Body   []byte
}

func (r resp) decode(t *testing.T, v any) {
	t.Helper()

	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("decode %q: %v", r.Body, err)
	}
}

// do sends a request and fails the test if the response does not match the OpenAPI document.
func (e *env) do(method, path, token string, body any, hdr ...string) resp {
	e.t.Helper()
	var rd io.Reader

	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, "/v1"+path, rd)

	req.RemoteAddr = e.ip
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	out := resp{Status: rec.Code, Header: rec.Header(), Body: rec.Body.Bytes()}

	in, err := e.route(httptest.NewRequest(method, "/v1"+path, nil))
	if err != nil {
		e.t.Fatalf("%s %s is not in the OpenAPI document: %v", method, path, err)
	}

	if err := openapi3filter.ValidateResponse(context.Background(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: in, Status: out.Status, Header: out.Header,
		Body:    io.NopCloser(bytes.NewReader(out.Body)),
		Options: &openapi3filter.Options{IncludeResponseStatus: true},
	}); err != nil {
		e.t.Fatalf("%s %s -> %d violates the OpenAPI document: %v\nbody: %s", method, path, out.Status, err, out.Body)
	}

	return out
}

const testPassword = "correct horse battery"

type user struct {
	ID, Email string
	OrgID     ids.OrgID
	Token     string
}

// signup registers a user. The email stays unverified.
func (e *env) signup(email string) user {
	e.t.Helper()

	r := e.do("POST", "/signup", "", map[string]string{"email": email, "password": testPassword})
	if r.Status != 201 {
		e.t.Fatalf("signup %s: %d %s", email, r.Status, r.Body)
	}
	var a gen.AuthResult
	r.decode(e.t, &a)

	return user{ID: a.User.Id, Email: a.User.Email, OrgID: ids.OrgID(a.Org.Id), Token: a.Token.Secret}
}

var verifyToken = regexp.MustCompile(`(?m)^\s+([a-z2-7]{26})$`)

// verify confirms the user's email using the token from the newest mail.
func (e *env) verify(u user) {
	e.t.Helper()

	m, ok := e.mail.Last(u.Email)
	if !ok {
		e.t.Fatalf("no mail sent to %s", u.Email)
	}

	tok := verifyToken.FindStringSubmatch(m.Body)
	if tok == nil {
		e.t.Fatalf("no token in mail: %q", m.Body)
	}

	if r := e.do("POST", "/verify-email", "", map[string]string{"token": tok[1]}); r.Status != 204 {
		e.t.Fatalf("verify: %d %s", r.Status, r.Body)
	}
}

// verifiedUser is a signed-up user whose email is confirmed.
func (e *env) verifiedUser(email string) user {
	u := e.signup(email)
	e.verify(u)

	return u
}

var keyN atomic.Int64

func key() string {
	return "key-" + time.Now().Format("150405.000000") + "-" + string(rune('a'+keyN.Add(1)%26))
}

// createDB creates a database and returns its id and operation.
func (e *env) createDB(token, name string) (id string, op gen.Operation) {
	e.t.Helper()

	r := e.do("POST", "/databases", token, map[string]any{"name": name}, "Idempotency-Key", key())
	if r.Status != 202 {
		e.t.Fatalf("create %s: %d %s", name, r.Status, r.Body)
	}
	r.decode(e.t, &op)

	return strings.TrimPrefix(*op.Resource, "databases/"), op
}

func (e *env) getDB(token, id string) (gen.Database, string) {
	e.t.Helper()

	r := e.do("GET", "/databases/"+id, token, nil)
	if r.Status != 200 {
		e.t.Fatalf("get %s: %d %s", id, r.Status, r.Body)
	}
	var d gen.Database
	r.decode(e.t, &d)

	return d, r.Header.Get("ETag")
}

func problem(t *testing.T, r resp, status int, typ string) gen.Problem {
	t.Helper()

	if r.Status != status {
		t.Fatalf("status = %d, want %d: %s", r.Status, status, r.Body)
	}

	if ct := r.Header.Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("content-type = %q", ct)
	}
	var p gen.Problem
	r.decode(t, &p)

	if typ != "" && p.Type != "urn:marquire:problem:"+typ {
		t.Fatalf("problem type = %q, want %q (%s)", p.Type, typ, r.Body)
	}

	return p
}

// totp returns the current authenticator code for secret on the test clock.
func (e *env) totp(secret string) string {
	c, err := auth.TOTPCode(secret, auth.TOTPStep(e.now()))
	if err != nil {
		e.t.Fatal(err)
	}

	return c
}
