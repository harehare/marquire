package app_test

import (
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/app"
	"github.com/harehare/marquire/internal/auth"
)

// An organization that requires MFA takes nothing from a member without it but setting it up, and
// its owners hear of sign-ins from new addresses (ADR-0036).
func TestOrganizationRequiresMFA(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	a := open(t, app.Settings{DataDir: dir, ProvisionerURL: "fake:" + t.TempDir(), TrustedProxies: "192.0.2.1"})
	defer a.Close()

	apiToken := signupVerified(t, a, dir)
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
	const login = `{"email":"a@example.com","password":"a long enough pass"}`
	signIn := func(from, body string) string {
		t.Helper()
		code, b := send(from, "POST", "/v1/login", "", body)
		if code != 200 {
			t.Fatalf("login: %d %s", code, b)
		}

		return between(t, b, `"secret":"`, `"`)
	}
	notices := func() (n int) {
		files, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
		for _, f := range files {
			b, _ := os.ReadFile(f)
			n += strings.Count(string(b), "New sign-in to your Marquire account")
		}

		return n
	}

	session := signIn("203.0.113.7", login)
	before := notices()
	signIn("203.0.113.7", login)

	if notices() != before {
		t.Fatal("told of a sign-in from the usual address")
	}

	signIn("198.51.100.9", login)

	if notices() != before+1 {
		t.Fatalf("new address: %d notices, had %d", notices(), before)
	}

	_, me := send("203.0.113.7", "GET", "/v1/me", session, "")
	id := between(t, between(t, me, `"org":{`, `}`), `"id":"`, `"`)
	rule := "/v1/orgs/" + id + "/mfa-requirement"

	if code, b := send("203.0.113.7", "PUT", rule, session, `{"required":true}`); code != 422 {
		t.Fatalf("required without having it: %d %s", code, b)
	}

	enable := func(token string) string {
		t.Helper()
		code, b := send("203.0.113.7", "POST", "/v1/mfa/totp/setup", token, "")
		if code != 200 {
			t.Fatalf("setup: %d %s", code, b)
		}
		secret := between(t, b, `"secret":"`, `"`)
		otp, err := auth.TOTPCode(secret, auth.TOTPStep(time.Now()))
		if err != nil {
			t.Fatal(err)
		}

		if code, b := send("203.0.113.7", "POST", "/v1/mfa/totp/confirm", token, `{"code":"`+otp+`"}`); code != 200 {
			t.Fatalf("confirm: %d %s", code, b)
		}

		return secret
	}
	enable(session)

	if code, b := send("203.0.113.7", "PUT", rule, session, `{"required":true}`); code != 200 {
		t.Fatalf("require: %d %s", code, b)
	}

	if code, _ := send("203.0.113.7", "GET", "/v1/databases", apiToken, ""); code != 200 {
		t.Fatalf("a member with MFA: %d", code)
	}

	// Invite a second member, who has no MFA.
	invites := "/v1/orgs/" + id + "/invitations"
	if code, b := send("203.0.113.7", "POST", invites, session, `{"email":"b@example.com","role":"member"}`); code != 201 {
		t.Fatalf("invite: %d %s", code, b)
	}
	code, b := send("203.0.113.7", "POST", "/v1/signup", "", `{"email":"b@example.com","password":"a long enough pass"}`)
	if code != 201 {
		t.Fatalf("signup: %d %s", code, b)
	}
	own := between(t, b, `"secret":"`, `"`)

	var verify, invitation string
	files, _ := filepath.Glob(filepath.Join(dir, "mailbox", "*.txt"))
	for _, f := range files {
		m, _ := os.ReadFile(f)
		if !strings.Contains(string(m), "b@example.com") {
			continue
		}

		if tok := mailToken.FindSubmatch(m); tok != nil {
			if strings.Contains(string(m), "invit") {
				invitation = string(tok[1])
			} else {
				verify = string(tok[1])
			}
		}
	}

	if code, b := send("203.0.113.7", "POST", "/v1/verify-email", "", `{"token":"`+verify+`"}`); code != 204 {
		t.Fatalf("verify: %d %s", code, b)
	}

	if code, b := send("203.0.113.7", "POST", "/v1/invitations/accept", own, `{"token":"`+invitation+`"}`); code != 200 {
		t.Fatalf("accept: %d %s", code, b)
	}

	member := signIn("203.0.113.7", `{"email":"b@example.com","password":"a long enough pass","org_id":"`+id+`"}`)

	for _, c := range [][2]string{{"GET", "/v1/databases"}, {"GET", "/v1/sessions"}} {
		if code, b := send("203.0.113.7", c[0], c[1], member, ""); code != 403 || !strings.Contains(b, "org-mfa-required") {
			t.Errorf("without MFA %s: %d %s", c[1], code, b)
		}
	}

	if code, _ := send("203.0.113.7", "POST", "/mcp", member, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != 403 {
		t.Errorf("mcp without MFA: %d", code)
	}

	if code, b := send("203.0.113.7", "GET", "/v1/me", member, ""); code != 200 || !strings.Contains(b, `"mfa_required":true`) {
		t.Errorf("me: %d %s", code, b)
	}
	// In their own organization nothing changes, and setting it up opens this one.
	if code, _ := send("203.0.113.7", "GET", "/v1/databases", own, ""); code != 200 {
		t.Errorf("own organization: %d", code)
	}
	enable(member)

	if code, b := send("203.0.113.7", "GET", "/v1/databases", member, ""); code != 200 {
		t.Errorf("after setting it up: %d %s", code, b)
	}
}

var mailToken = regexp.MustCompile(`(?m)^\s+([a-z2-7]{26})$`)
