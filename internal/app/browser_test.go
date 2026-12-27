package app_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/browserauth"
)

// tab is a console tab: it holds the browser's cookies and the ID of its session, never a token.
type tab struct {
	t       *testing.T
	h       http.Handler
	cookies map[string]*http.Cookie
	session string
}

func (b *tab) do(method, path string, body any, hdr ...string) (int, map[string]any) {
	b.t.Helper()

	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "/v1"+path, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(browserauth.Header, b.session)

	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}

	for _, c := range b.cookies {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	rec := httptest.NewRecorder()
	b.h.ServeHTTP(rec, req)

	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
			continue
		}

		if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge != 0 || !c.Expires.IsZero() {
			b.t.Errorf("cookie: %+v", c)
		}
		b.cookies[c.Name] = c
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)

	return rec.Code, out
}

// take uses the session an answer gives, which must not have its token in it.
func (b *tab) take(tok map[string]any) string {
	b.t.Helper()

	if tok["secret"] != "" {
		b.t.Fatalf("the page was given the session's token: %v", tok)
	}
	b.session = tok["token"].(map[string]any)["id"].(string)

	return b.session
}

func TestTheConsolesSessionIsInACookie(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	a := open(t, app.Settings{DataDir: dir})
	defer a.Close()

	b := &tab{t: t, h: a.Handler, cookies: map[string]*http.Cookie{}, session: "new"}
	account := map[string]string{"email": "console@example.com", "password": "a long enough pass"}

	code, out := b.do("POST", "/signup", account)
	if code != 201 {
		t.Fatalf("signup: %d %v", code, out)
	}
	b.take(out["token"].(map[string]any))

	b.session = "new"
	if code, out = b.do("POST", "/login", account); code != 200 {
		t.Fatalf("login: %d %v", code, out)
	}
	first := b.take(out["token"].(map[string]any))

	if code, _ := b.do("GET", "/me", nil); code != 200 {
		t.Fatalf("me: %d", code)
	}

	// Another site's page: the browser attaches the cookies, whatever the page sends.
	for name, hdr := range map[string][]string{
		"without the header":     {browserauth.Header, ""},
		"another session's name": {browserauth.Header, "0190a000-0000-7000-8000-000000000000"},
		"cross-site":             {"Sec-Fetch-Site", "cross-site"},
		"a sibling host":         {"Sec-Fetch-Site", "same-site"},
		"another origin":         {"Origin", "https://evil.example"},
	} {
		if code, out := b.do("GET", "/me", nil, hdr...); code != 401 && code != 403 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}

	if code, _ := b.do("GET", "/me", nil, "Origin", "http://example.com"); code != 200 { // httptest's own host
		t.Errorf("its own origin: %d", code)
	}

	// The gateway takes it too: a database that is not there, rather than no sign-in.
	if code, out := b.do("POST", "/databases/0190a000-0000-7000-8000-000000000000/sql", map[string]string{"query": "SELECT 1"}); code != 404 {
		t.Errorf("sql: %d %v", code, out)
	}

	// A second session, as when moving to another organization, sits beside the first.
	verifyEmail(t, a, dir)
	code, out = b.do("POST", "/tokens", map[string]any{"name": "console", "scopes": []string{"db:read"}, "expires_in_days": 30, "kind": "session"})

	if code != 201 {
		t.Fatalf("second session: %d %v", code, out)
	}
	second := b.take(out)

	if code, _ := b.do("DELETE", "/sessions/"+first, nil); code != 204 {
		t.Fatalf("log out of the first: %d", code)
	}

	if code, _ := b.do("GET", "/me", nil); code != 200 {
		t.Fatalf("the second after that: %d", code)
	}

	for name := range b.cookies {
		if strings.Contains(name, first) {
			t.Errorf("the cookie of the ended session is still there: %s", name)
		}
	}

	if code, _ := b.do("DELETE", "/sessions/"+second, nil); code != 204 {
		t.Fatal("log out")
	}

	if code, _ := b.do("GET", "/me", nil); code != 401 {
		t.Fatalf("after logging out: %d", code)
	}
}

func verifyEmail(t *testing.T, a *app.App, dir string) {
	t.Helper()

	files, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
	for _, f := range files {
		text, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}

		if m := regexp.MustCompile(`(?m)^\s+([a-z2-7]{26})$`).FindSubmatch(text); m != nil {
			if code, b := call(t, a.Handler, "POST", "/verify-email", "", map[string]string{"token": string(m[1])}); code != 204 {
				t.Fatalf("verify: %d %s", code, b)
			}

			return
		}
	}
	t.Fatal("no verification mail")
}
