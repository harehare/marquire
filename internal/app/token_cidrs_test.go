package app_test

import (
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/app"
)

// A token limited to addresses works only from them, on the API, the query path and MCP, while
// the person's own session and an unlimited token are not touched by it.
func TestTokenIPLimit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "fake:" + t.TempDir(), TrustedProxies: "192.0.2.1"})
	defer a.Close()

	unlimited := signupVerified(t, a, dir)
	send := func(from, method, path, token, body string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "192.0.2.1:1234"
		req.Header.Set("X-Forwarded-For", from)
		req.Header.Set("Content-Type", "application/json")

		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		a.Handler.ServeHTTP(rec, req)
		b, _ := io.ReadAll(rec.Body)

		return rec.Code, string(b)
	}
	const office, home, ci = "203.0.113.7", "198.51.100.9", "192.0.2.77"

	code, login := send(office, "POST", "/v1/login", "", `{"email":"a@example.com","password":"a long enough pass"}`)
	if code != 200 && code != 201 {
		t.Fatalf("login: %d %s", code, login)
	}
	session := between(t, login, `"secret":"`, `"`)

	for _, bad := range []string{`["nonsense"]`, `["203.0.113.0/24","x"]`} {
		if code, b := send(office, "POST", "/v1/tokens", session, `{"name":"ci","scopes":["db:read"],"allowed_cidrs":`+bad+`}`); code != 422 {
			t.Errorf("created a token limited to %s: %d %s", bad, code, b)
		}
	}

	if code, b := send(office, "POST", "/v1/tokens", session, `{"name":"s","scopes":["db:read"],"kind":"session","expires_in_days":1,"allowed_cidrs":["203.0.113.0/24"]}`); code != 422 {
		t.Errorf("a session took an address limit: %d %s", code, b)
	}

	// The address of the caller need not be on it: the person who makes the token is not the one who uses it.
	code, made := send(home, "POST", "/v1/tokens", session, `{"name":"ci","scopes":["db:read"],"allowed_cidrs":["192.0.2.77","203.0.113.99/24","203.0.113.1"]}`)
	if code != 201 || !strings.Contains(made, `"203.0.113.0/24"`) || !strings.Contains(made, `"192.0.2.77/32"`) || strings.Count(made, `"203.0.113.0/24"`) != 1 {
		t.Fatalf("create: %d %s", code, made)
	}
	limited := between(t, made, `"secret":"`, `"`)

	const db = "/v1/databases/00000000-0000-7000-8000-000000000000"
	for _, from := range []string{ci, office} {
		if code, b := send(from, "GET", "/v1/databases", limited, ""); code != 200 {
			t.Errorf("from %s: %d %s", from, code, b)
		}
	}

	for _, c := range [][3]string{{"GET", "/v1/databases", ""}, {"GET", "/v1/me", ""}, {"POST", db + "/sql", `{"query":"SELECT 1"}`}, {"POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`}} {
		// MCP answers in plain text, the others with a problem document that names the cause.
		if code, b := send(home, c[0], c[1], limited, c[2]); code != 403 || !strings.Contains(b, "this token") || (c[1] != "/mcp" && !strings.Contains(b, "ip-not-allowed")) {
			t.Errorf("from outside %s %s: %d %s", c[0], c[1], code, b)
		}
	}

	// It is the token that is limited, not the person.
	for _, tok := range []string{unlimited, session} {
		if code, b := send(home, "GET", "/v1/databases", tok, ""); code != 200 {
			t.Errorf("an unlimited credential from %s: %d %s", home, code, b)
		}
	}

	// The list shows it, so a person can see what a token is limited to.
	if _, list := send(office, "GET", "/v1/tokens", session, ""); !strings.Contains(list, `"allowed_cidrs":["192.0.2.77/32","203.0.113.0/24","203.0.113.1/32"]`) {
		t.Errorf("list: %s", list)
	}
}
