package app_test

import (
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/app"
)

// An organization's allowlist covers the API, the query path and MCP, cannot lock out the person
// saving it, and leaves a signed-in person able to move to another organization (ADR-0035).
func TestOrganizationIPAllowlist(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "fake:" + t.TempDir(), TrustedProxies: "192.0.2.1"})
	defer a.Close()

	apiToken := signupVerified(t, a, dir)
	// The test proxy says where each request comes from.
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
	const office, home = "203.0.113.7", "198.51.100.9"

	code, login := send(office, "POST", "/v1/login", "", `{"email":"a@example.com","password":"a long enough pass"}`)
	if code != 200 && code != 201 {
		t.Fatalf("login: %d %s", code, login)
	}
	session := between(t, login, `"secret":"`, `"`)
	_, me := send(office, "GET", "/v1/me", session, "")
	org := between(t, me, `"org":{`, `}`)
	id := between(t, org, `"id":"`, `"`)
	list := "/v1/orgs/" + id + "/ip-allowlist"

	_, other := send(office, "POST", "/v1/orgs", session, `{"name":"other"}`)
	otherID := between(t, other, `"id":"`, `"`)

	if code, b := send(office, "PUT", list, session, `{"cidrs":["198.51.100.0/24"]}`); code != 422 {
		t.Fatalf("saved a list without the caller: %d %s", code, b)
	}

	if code, b := send(office, "PUT", list, session, `{"cidrs":["nonsense"]}`); code != 422 {
		t.Fatalf("saved nonsense: %d %s", code, b)
	}

	if code, b := send(office, "PUT", list, session, `{"cidrs":["203.0.113.99/24","2001:db8::1"]}`); code != 200 || !strings.Contains(b, `"203.0.113.0/24"`) || !strings.Contains(b, `"2001:db8::1/128"`) {
		t.Fatalf("save: %d %s", code, b)
	}

	const db = "/v1/databases/00000000-0000-7000-8000-000000000000"
	for _, c := range [][3]string{
		{"GET", "/v1/databases", apiToken}, {"GET", "/v1/me", apiToken}, {"POST", db + "/sql", apiToken},
		{"GET", "/v1/databases", session}, {"PUT", list, session},
	} {
		body := `{"query":"SELECT 1"}`
		if c[0] == "PUT" {
			body = `{"cidrs":[]}`
		}

		if code, b := send(home, c[0], c[1], c[2], body); code != 403 || !strings.Contains(b, "ip-not-allowed") {
			t.Errorf("from outside %s %s: %d %s", c[0], c[1], code, b)
		}
	}

	if code, b := send(home, "POST", "/mcp", apiToken, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != 403 {
		t.Errorf("mcp from outside: %d %s", code, b)
	}

	if code, _ := send(office, "POST", "/mcp", apiToken, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != 200 {
		t.Errorf("mcp from inside: %d", code)
	}

	if code, _ := send(office, "GET", "/v1/databases", apiToken, ""); code != 200 {
		t.Errorf("from inside: %d", code)
	}

	// From outside, a signed-in person can see who they are and move away, nothing more.
	if code, _ := send(home, "GET", "/v1/me", session, ""); code != 200 {
		t.Errorf("me: %d", code)
	}

	if code, b := send(home, "POST", "/v1/tokens", session, `{"name":"x","scopes":["db:read"],"expires_in_days":1}`); code != 403 {
		t.Errorf("made a token from outside: %d %s", code, b)
	}

	code, b := send(home, "POST", "/v1/tokens", session, `{"name":"console","scopes":["db:read"],"expires_in_days":1,"org_id":"`+otherID+`","kind":"session"}`)
	if code != 201 {
		t.Fatalf("switch organization: %d %s", code, b)
	}

	if code, _ := send(home, "GET", "/v1/databases", between(t, b, `"secret":"`, `"`), ""); code != 200 {
		t.Errorf("the other organization: %d", code)
	}
}

func between(t *testing.T, s, after, before string) string {
	t.Helper()
	_, rest, ok := strings.Cut(s, after)
	v, _, ok2 := strings.Cut(rest, before)
	if !ok || !ok2 {
		t.Fatalf("no %q in %s", after, s)
	}

	return v
}
