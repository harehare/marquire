package handler_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/browserauth"
	"github.com/harehare/marquire/internal/oauth"
)

// console sends requests as a console tab signed in with tok does.
func (e *env) console(tok gen.TokenCreated) func(method, path string, body any) resp {
	h := browserauth.Handler(e.h, "", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) })

	return func(method, path string, body any) resp {
		e.t.Helper()
		plain := e.h
		e.h = h
		defer func() { e.h = plain }()

		return e.do(method, path, "", body, browserauth.Header, tok.Token.Id, "Cookie", "marquire_session_"+tok.Token.Id+"="+tok.Secret)
	}
}

func TestTheConsoleMakesTokensOnlyForSomeoneLatelyConfirmed(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	ses := e.signIn(t, u, "Firefox", "192.0.2.1:4000")
	do := e.console(ses)
	body := map[string]any{"name": "ci", "scopes": []string{"db:read"}}

	r := do("POST", "/tokens", body)
	if r.Status != 201 {
		t.Fatalf("just signed in: %d %s", r.Status, r.Body)
	}
	var api gen.TokenCreated
	r.decode(t, &api)

	if api.Secret == "" {
		t.Fatal("an API token came without its secret")
	}
	e.advance(11 * time.Minute)

	problem(t, do("POST", "/tokens", body), 403, "confirmation-required")
	problem(t, do("POST", "/tokens/"+api.Token.Id+"/rotate", nil), 403, "confirmation-required")
	problem(t, do("POST", "/ci-trusts", map[string]any{"repository": "acme/site", "database_ids": []string{"0190a000-0000-7000-8000-000000000000"}, "scopes": []string{"db:read"}}), 403, "confirmation-required")

	// Moving to another organization gives no secret, so it asks nothing, and is no confirmation.
	r = do("POST", "/tokens", map[string]any{"name": "console", "scopes": []string{"db:read"}, "expires_in_days": 30, "kind": "session"})
	if r.Status != 201 {
		t.Fatalf("another session: %d %s", r.Status, r.Body)
	}
	var next gen.TokenCreated
	r.decode(t, &next)

	c := (&http.Response{Header: r.Header}).Cookies()
	if next.Secret != "" || len(c) != 1 {
		t.Fatalf("a session's token was in the answer: %+v, cookies %v", next, c)
	}
	next.Secret = c[0].Value
	problem(t, e.console(next)("POST", "/tokens", body), 403, "confirmation-required")

	// Whoever holds the bearer token has a credential already.
	if r := e.do("POST", "/tokens", ses.Secret, body); r.Status != 201 {
		t.Fatalf("with a bearer token: %d %s", r.Status, r.Body)
	}

	problem(t, do("POST", "/sessions/confirm", map[string]string{"password": "not the password"}), 403, "invalid-credentials")
	problem(t, do("POST", "/sessions/confirm", map[string]string{}), 403, "invalid-credentials")
	problem(t, do("POST", "/tokens", body), 403, "confirmation-required")

	if r := do("POST", "/sessions/confirm", map[string]string{"password": testPassword}); r.Status != 204 {
		t.Fatalf("confirm: %d %s", r.Status, r.Body)
	}

	if r := do("POST", "/tokens/"+api.Token.Id+"/rotate", nil); r.Status != 201 {
		t.Fatalf("rotate once confirmed: %d %s", r.Status, r.Body)
	}
	e.advance(11 * time.Minute)
	problem(t, do("POST", "/tokens", body), 403, "confirmation-required")
	problem(t, e.do("POST", "/sessions/confirm", u.Token, map[string]string{"password": testPassword}), 403, "forbidden")
}

func TestConfirmingTakesACodeWithMFAOn(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("mfa@example.com")
	do := e.console(e.signIn(t, u, "Firefox", "192.0.2.1:4000"))
	var setup gen.TotpSetup
	do("POST", "/mfa/totp/setup", nil).decode(t, &setup)

	if r := do("POST", "/mfa/totp/confirm", map[string]string{"code": e.totp(setup.Secret)}); r.Status != 200 {
		t.Fatalf("mfa on: %d %s", r.Status, r.Body)
	}
	e.advance(11 * time.Minute)
	problem(t, do("POST", "/sessions/confirm", map[string]string{"password": testPassword}), 403, "invalid-credentials")

	if r := do("POST", "/sessions/confirm", map[string]string{"code": e.totp(setup.Secret)}); r.Status != 204 {
		t.Fatalf("with a code: %d %s", r.Status, r.Body)
	}
}

func TestSomeoneWithNothingToEnterSignsInAgain(t *testing.T) {
	e, gh := newSSO(t)
	gh.set(oauth.Profile{Subject: "5", Email: "new@example.com", EmailVerified: true}, nil)
	in := func() func(string, string, any) resp {
		return e.console(e.mustExchange(t, e.signInWith(t, "github").Query().Get("sso")).Token)
	}
	body := map[string]any{"name": "ci", "scopes": []string{"db:read"}}
	do := in()
	e.advance(11 * time.Minute)
	problem(t, do("POST", "/tokens", body), 403, "sign-in-required")
	problem(t, do("POST", "/sessions/confirm", map[string]string{"password": "x"}), 403, "sign-in-required")

	if r := in()("POST", "/tokens", body); r.Status != 201 {
		t.Fatalf("signed in again: %d %s", r.Status, r.Body)
	}
}

func TestWhatLetsSomeoneBackInNeedsAConfirmation(t *testing.T) {
	e, _ := newSSO(t)
	u := e.verifiedUser("a@example.com")
	do := e.console(e.signIn(t, u, "Firefox", "192.0.2.1:4000"))
	invite := func() resp {
		return do("POST", "/orgs/"+string(u.OrgID)+"/invitations", map[string]string{"email": "b@example.com", "role": "member"})
	}
	e.advance(11 * time.Minute)
	problem(t, invite(), 403, "confirmation-required")
	problem(t, do("POST", "/oauth/github/link", nil), 403, "confirmation-required")
	// With a factor of its own a script could confirm itself.
	problem(t, do("POST", "/mfa/totp/setup", nil), 403, "confirmation-required")

	if r := do("POST", "/sessions/confirm", map[string]string{"password": testPassword}); r.Status != 204 {
		t.Fatalf("confirm: %d %s", r.Status, r.Body)
	}

	if r := invite(); r.Status != 201 {
		t.Fatalf("invite: %d %s", r.Status, r.Body)
	}

	for _, path := range []string{"/oauth/github/link", "/mfa/totp/setup"} {
		if r := do("POST", path, nil); r.Status != 200 {
			t.Errorf("%s: %d %s", path, r.Status, r.Body)
		}
	}
}

// Each of these would let a script in the page keep a way into the organization, or open one.
func TestChangingWhoGetsIntoAnOrganizationNeedsAConfirmation(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	do := e.console(e.signIn(t, u, "Firefox", "192.0.2.1:4000"))
	org := "/orgs/" + string(u.OrgID)
	calls := []struct {
		method, path string
		body         any
		confirmed    int // the answer once confirmed, which shows that the check was all that stood in the way
	}{
		{"PATCH", org + "/members/" + u.ID, map[string]string{"role": "owner"}, 200},
		{"PUT", org + "/sso", map[string]string{"issuer": "https://idp.example.com", "client_id": " ", "client_secret": "s"}, 422},
		{"PUT", org + "/sso/requirement", map[string]bool{"required": false}, 409},
		{"DELETE", org + "/sso", nil, 404},
		{"PUT", org + "/mfa-requirement", map[string]bool{"required": false}, 200},
		{"PUT", org + "/ip-allowlist", map[string][]string{"cidrs": {}}, 200},
	}
	e.advance(11 * time.Minute)

	for _, c := range calls {
		problem(t, do(c.method, c.path, c.body), 403, "confirmation-required")
		// Code with a token of its own is not asked.
		if r := e.do(c.method, c.path, u.Token, c.body); r.Status != c.confirmed {
			t.Errorf("%s %s with a bearer token: %d %s", c.method, c.path, r.Status, r.Body)
		}
	}

	if r := do("POST", "/sessions/confirm", map[string]string{"password": testPassword}); r.Status != 204 {
		t.Fatalf("confirm: %d %s", r.Status, r.Body)
	}

	for _, c := range calls {
		if r := do(c.method, c.path, c.body); r.Status != c.confirmed {
			t.Errorf("%s %s once confirmed: %d %s", c.method, c.path, r.Status, r.Body)
		}
	}
}

// An organization that requires multi-factor authentication shuts out everything but setting it up.
func TestSettingUpARequiredFactorCanBeConfirmed(t *testing.T) {
	e := newEnv(t)
	u := e.verifiedUser("a@example.com")
	do := e.console(e.signIn(t, u, "Firefox", "192.0.2.1:4000"))

	if err := e.store.SetOrgRequireMFA(t.Context(), u.OrgID, true); err != nil {
		t.Fatal(err)
	}
	e.advance(11 * time.Minute)
	problem(t, do("GET", "/databases", nil), 403, "org-mfa-required")
	problem(t, do("POST", "/mfa/totp/setup", nil), 403, "confirmation-required")

	if r := do("POST", "/sessions/confirm", map[string]string{"password": testPassword}); r.Status != 204 {
		t.Fatalf("confirm: %d %s", r.Status, r.Body)
	}

	if r := do("POST", "/mfa/totp/setup", nil); r.Status != 200 {
		t.Fatalf("setup: %d %s", r.Status, r.Body)
	}
}
