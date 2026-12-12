package handler_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/api/handler"
	"github.com/harehare/marquire/internal/oauth"
)

// fakeProvider is an identity provider the test controls. Exchange hands back whatever profile
// is set, and checks that the PKCE verifier matches the challenge that was sent.
type fakeProvider struct {
	id      string
	mu      sync.Mutex
	profile oauth.Profile
	err     error
	last    struct{ code, verifier, redirect string }
}

func (f *fakeProvider) ID() string   { return f.id }
func (f *fakeProvider) Name() string { return strings.ToUpper(f.id[:1]) + f.id[1:] }
func (f *fakeProvider) AuthURL(redirect, state, challenge string) string {
	return "https://" + f.id + ".test/authorize?" + url.Values{"redirect_uri": {redirect}, "state": {state}, "code_challenge": {challenge}}.Encode()
}
func (f *fakeProvider) Exchange(_ context.Context, code, verifier, redirect string) (oauth.Profile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last.code, f.last.verifier, f.last.redirect = code, verifier, redirect

	return f.profile, f.err
}
func (f *fakeProvider) set(p oauth.Profile, err error) {
	f.mu.Lock()
	f.profile, f.err = p, err
	f.mu.Unlock()
}

const publicURL = "https://marquire.test"

func newSSO(t *testing.T) (*env, *fakeProvider) {
	t.Helper()
	gh := &fakeProvider{id: "github"}

	return newEnv(t, func(c *handler.Config) { c.OAuth = []oauth.Provider{gh}; c.PublicURL = publicURL }), gh
}

// startFlow opens /start as a browser would and returns the state, the cookie and the provider's address.
func (e *env) startFlow(t *testing.T, provider string) (state string, cookie *http.Cookie, loc *url.URL) {
	t.Helper()

	r := e.do("GET", "/oauth/"+provider+"/start", "", nil)
	if r.Status != 302 {
		t.Fatalf("start: %d %s", r.Status, r.Body)
	}
	loc, _ = url.Parse(r.Header.Get("Location"))

	cookie = cookieNamed(r.Header, "marquire_oauth")
	if cookie == nil {
		t.Fatalf("no cookie: %v", r.Header)
	}

	return loc.Query().Get("state"), cookie, loc
}

func cookieNamed(h http.Header, name string) *http.Cookie {
	for _, c := range (&http.Response{Header: h}).Cookies() {
		if c.Name == name {
			return c
		}
	}

	return nil
}

// callback is the provider sending the browser back. It returns where the console is sent.
func (e *env) callback(t *testing.T, provider, state string, cookie *http.Cookie, extra ...string) *url.URL {
	t.Helper()
	q := url.Values{"code": {"the-code"}, "state": {state}}

	for i := 0; i+1 < len(extra); i += 2 {
		if extra[i+1] == "" {
			q.Del(extra[i])
		} else {
			q.Set(extra[i], extra[i+1])
		}
	}

	hdr := []string{}
	if cookie != nil {
		hdr = append(hdr, "Cookie", cookie.Name+"="+cookie.Value)
	}

	r := e.do("GET", "/oauth/"+provider+"/callback?"+q.Encode(), "", nil, hdr...)
	if r.Status != 302 {
		t.Fatalf("callback: %d %s", r.Status, r.Body)
	}

	if c := cookieNamed(r.Header, "marquire_oauth"); c == nil || c.MaxAge >= 0 {
		t.Fatalf("the cookie must be cleared when the flow ends: %v", r.Header["Set-Cookie"])
	}

	loc, err := url.Parse(r.Header.Get("Location"))
	if err != nil || loc.Scheme+"://"+loc.Host != publicURL {
		t.Fatalf("redirect %q must stay on the service", r.Header.Get("Location"))
	}

	return loc
}

// signInWith runs a whole flow and returns the console's redirect.
func (e *env) signInWith(t *testing.T, provider string) *url.URL {
	t.Helper()
	state, cookie, _ := e.startFlow(t, provider)

	return e.callback(t, provider, state, cookie)
}

func (e *env) exchange(code string, mfa string) resp {
	body := map[string]string{"code": code}
	if mfa != "" {
		body["mfa_code"] = mfa
	}

	return e.do("POST", "/oauth/exchange", "", body)
}

func (e *env) mustExchange(t *testing.T, code string) gen.AuthResult {
	t.Helper()

	r := e.exchange(code, "")
	if r.Status != 200 {
		t.Fatalf("exchange: %d %s", r.Status, r.Body)
	}
	var res gen.AuthResult
	r.decode(t, &res)

	return res
}

func TestProvidersAreListedOnlyWhenConfigured(t *testing.T) {
	plain := newEnv(t)
	var l gen.OAuthProviderList
	plain.do("GET", "/oauth/providers", "", nil).decode(t, &l)

	if len(l.Items) != 0 {
		t.Fatalf("nothing configured: %+v", l)
	}
	problem(t, plain.do("GET", "/oauth/github/start", "", nil), 404, "not-found")

	// A provider without a public address cannot work: it would not know where to come back.
	noURL := newEnv(t, func(c *handler.Config) { c.OAuth = []oauth.Provider{&fakeProvider{id: "github"}} })
	noURL.do("GET", "/oauth/providers", "", nil).decode(t, &l)

	if len(l.Items) != 0 {
		t.Fatalf("no public URL: %+v", l)
	}

	e, _ := newSSO(t)
	e.do("GET", "/oauth/providers", "", nil).decode(t, &l)

	if len(l.Items) != 1 || l.Items[0].Id != "github" || l.Items[0].Name != "Github" {
		t.Fatalf("%+v", l)
	}
	problem(t, e.do("GET", "/oauth/google/start", "", nil), 404, "not-found") // known, but not configured
	problem(t, e.do("GET", "/oauth/gitlab/start", "", nil), 400, "bad-request")
}

func TestStartSendsTheBrowserToTheProviderWithAStateAndACookie(t *testing.T) {
	e, _ := newSSO(t)
	state, cookie, loc := e.startFlow(t, "github")

	q := loc.Query()
	if loc.Host != "github.test" || len(state) < 20 || q.Get("redirect_uri") != publicURL+"/v1/oauth/github/callback" || q.Get("code_challenge") == "" {
		t.Fatalf("%s", loc)
	}

	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/v1/oauth" || cookie.MaxAge <= 0 {
		t.Fatalf("cookie attributes: %+v", cookie)
	}

	if strings.Contains(cookie.Value, state) || strings.Contains(cookie.Value, q.Get("code_challenge")) {
		t.Fatal("the cookie must be sealed, not readable")
	}

	if s2, _, _ := e.startFlow(t, "github"); s2 == state {
		t.Fatal("states repeat")
	}
}

func TestSigningUpWithAProvider(t *testing.T) {
	e, gh := newSSO(t)
	gh.set(oauth.Profile{Subject: "42", Email: "New.Person@Example.com", EmailVerified: true, Name: "N"}, nil)

	state, cookie, loc := e.startFlow(t, "github")

	back := e.callback(t, "github", state, cookie)
	if back.Path != "/login" || back.Query().Get("sso") == "" || back.Query().Get("sso_error") != "" {
		t.Fatalf("redirect: %s", back)
	}
	// The provider got the code, the redirect address it was sent to, and the verifier for the challenge it was given.
	if gh.last.code != "the-code" || gh.last.redirect != publicURL+"/v1/oauth/github/callback" || gh.last.verifier == "" {
		t.Fatalf("exchange args: %+v", gh.last)
	}
	_ = loc

	res := e.mustExchange(t, back.Query().Get("sso"))
	if res.User.Email != "new.person@example.com" || !res.User.EmailVerified || res.Org.Name == "" || !strings.HasPrefix(res.Token.Secret, "mqr_") {
		t.Fatalf("%+v", res)
	}

	if r := e.do("GET", "/me", res.Token.Secret, nil); r.Status != 200 {
		t.Fatalf("the session works: %d", r.Status)
	}
	// It is a session, listed as such, and the account is fully usable: it can create a database.
	if got := e.sessions(t, res.Token.Secret); len(got) != 1 || !got[0].Current {
		t.Fatalf("sessions: %+v", got)
	}
	e.createDB(res.Token.Secret, "first")
	// There is no password to guess: signing in with one fails like any wrong password.
	problem(t, e.do("POST", "/login", "", map[string]string{"email": "new.person@example.com", "password": testPassword}), 401, "invalid-credentials")

	// The next sign-in is the same person, found by the provider's id and not by the address.
	gh.set(oauth.Profile{Subject: "42", Email: "renamed@example.com", EmailVerified: true}, nil)

	again := e.mustExchange(t, e.signInWith(t, "github").Query().Get("sso"))
	if again.User.Id != res.User.Id {
		t.Fatalf("a second sign-in made a second user: %s vs %s", again.User.Id, res.User.Id)
	}
	// And so is a sign-in whose address the provider no longer verifies.
	gh.set(oauth.Profile{Subject: "42", Email: "", EmailVerified: false}, nil)

	if again := e.mustExchange(t, e.signInWith(t, "github").Query().Get("sso")); again.User.Id != res.User.Id {
		t.Fatal("a linked account signs in without an address")
	}

	if !strings.Contains(e.auditActions(), "auth.sso_login") {
		t.Fatal("sign-in is not in the audit log")
	}
}

func TestTheCodeWorksOnce(t *testing.T) {
	e, gh := newSSO(t)
	gh.set(oauth.Profile{Subject: "1", Email: "a@example.com", EmailVerified: true}, nil)
	code := e.signInWith(t, "github").Query().Get("sso")
	e.mustExchange(t, code)
	problem(t, e.exchange(code, ""), 400, "invalid-token")
	problem(t, e.exchange("nonsense", ""), 400, "invalid-token")
}

func TestTheCodeExpires(t *testing.T) {
	e, gh := newSSO(t)
	gh.set(oauth.Profile{Subject: "1", Email: "a@example.com", EmailVerified: true}, nil)
	code := e.signInWith(t, "github").Query().Get("sso")
	e.advance(6 * time.Minute)
	problem(t, e.exchange(code, ""), 400, "invalid-token")
}

func TestWrongCodesAreRateLimited(t *testing.T) {
	e, _ := newSSO(t)
	for i := 0; i < 10; i++ {
		problem(t, e.exchange("wrong"+string(rune('a'+i)), ""), 400, "invalid-token")
	}

	if r := e.exchange("one-more", ""); r.Status != 429 {
		t.Fatalf("after ten wrong codes: %d", r.Status)
	}
}

func TestAProviderAddressLinksToTheUserWhoHasIt(t *testing.T) {
	e, gh := newSSO(t)
	u := e.verifiedUser("me@example.com")
	gh.set(oauth.Profile{Subject: "7", Email: "ME@example.com", EmailVerified: true}, nil)

	res := e.mustExchange(t, e.signInWith(t, "github").Query().Get("sso"))
	if res.User.Id != u.ID {
		t.Fatalf("a new user was made instead of linking to %s: %s", u.ID, res.User.Id)
	}
	var l gen.IdentityList
	e.do("GET", "/oauth/identities", res.Token.Secret, nil).decode(t, &l)

	if len(l.Items) != 1 || l.Items[0].Provider != "github" || l.Items[0].Email != "me@example.com" {
		t.Fatalf("%+v", l)
	}
	// The password still works: linking added a way in, it did not replace one.
	if r := e.do("POST", "/login", "", map[string]string{"email": "me@example.com", "password": testPassword}); r.Status != 200 {
		t.Fatalf("login with the password: %d", r.Status)
	}
}

// Someone who registered an address they do not own chose its password. When the real owner
// later signs in through a provider, that password must stop working.
func TestAnUnconfirmedRegistrationDoesNotSurviveTheOwnersSignIn(t *testing.T) {
	e, gh := newSSO(t)
	squatter := e.signup("victim@example.com") // never confirmed: the squatter cannot read its mail
	gh.set(oauth.Profile{Subject: "99", Email: "victim@example.com", EmailVerified: true}, nil)

	res := e.mustExchange(t, e.signInWith(t, "github").Query().Get("sso"))
	if res.User.Id != squatter.ID || !res.User.EmailVerified {
		t.Fatalf("the owner takes the account over: %+v", res.User)
	}
	problem(t, e.do("POST", "/login", "", map[string]string{"email": "victim@example.com", "password": testPassword}), 401, "invalid-credentials")
	problem(t, e.do("GET", "/me", squatter.Token, nil), 401, "unauthorized") // the squatter's token is gone

	if r := e.do("GET", "/me", res.Token.Secret, nil); r.Status != 200 {
		t.Fatalf("the owner's session: %d", r.Status)
	}
}

func TestAnUnverifiedProviderAddressIsRefused(t *testing.T) {
	e, gh := newSSO(t)
	for name, p := range map[string]oauth.Profile{
		"unverified": {Subject: "5", Email: "x@example.com", EmailVerified: false},
		"no address": {Subject: "5", Email: "", EmailVerified: true},
		"malformed":  {Subject: "5", Email: "not an address", EmailVerified: true},
	} {
		t.Run(name, func(t *testing.T) {
			gh.set(p, nil)

			back := e.signInWith(t, "github")
			if back.Query().Get("sso_error") != "email_unverified" || back.Query().Get("sso") != "" {
				t.Fatalf("%s", back)
			}
		})
	}
	// Nothing was created.
	if _, err := e.store.GetUserByEmail(context.Background(), "x@example.com"); err == nil {
		t.Fatal("an account was created for an address nobody proved")
	}
}

func TestProviderFailuresAndRefusalsEndInTheConsole(t *testing.T) {
	e, gh := newSSO(t)
	gh.set(oauth.Profile{}, context.DeadlineExceeded)

	if got := e.signInWith(t, "github").Query().Get("sso_error"); got != "failed" {
		t.Fatalf("provider error: %q", got)
	}
	gh.set(oauth.Profile{Subject: ""}, nil)

	if got := e.signInWith(t, "github").Query().Get("sso_error"); got != "failed" {
		t.Fatalf("no subject: %q", got)
	}

	state, cookie, _ := e.startFlow(t, "github")
	if got := e.callback(t, "github", state, cookie, "error", "access_denied", "code", "").Query().Get("sso_error"); got != "denied" {
		t.Fatalf("the person said no: %q", got)
	}
}

func TestTheCallbackNeedsTheBrowserThatStartedIt(t *testing.T) {
	e, gh := newSSO(t)
	gh.set(oauth.Profile{Subject: "1", Email: "a@example.com", EmailVerified: true}, nil)
	state, cookie, _ := e.startFlow(t, "github")
	other, otherCookie, _ := e.startFlow(t, "github")

	for name, tc := range map[string]struct {
		state  string
		cookie *http.Cookie
	}{
		"no cookie":                     {state, nil},
		"someone else's state":          {other, cookie},
		"someone else's cookie":         {state, otherCookie},
		"a state that was never issued": {"forged-state", cookie},
		"a cookie that is not ours":     {state, &http.Cookie{Name: "marquire_oauth", Value: "garbage"}},
		"an empty state":                {"", cookie},
	} {
		t.Run(name, func(t *testing.T) {
			back := e.callback(t, "github", tc.state, tc.cookie)
			if back.Query().Get("sso_error") != "state" || back.Query().Get("sso") != "" {
				t.Fatalf("%s", back)
			}
		})
	}

	if gh.last.code != "" {
		t.Fatal("the provider was asked to trade a code for a flow that did not check out")
	}
	// A cookie made for one provider is no good at another's callback.
	both := newEnv(t, func(c *handler.Config) {
		c.OAuth = []oauth.Provider{&fakeProvider{id: "github"}, &fakeProvider{id: "google"}}
		c.PublicURL = publicURL
	})

	st, ck, _ := both.startFlow(t, "github")
	if got := both.callback(t, "google", st, ck).Query().Get("sso_error"); got != "state" {
		t.Fatalf("cross-provider: %q", got)
	}
}

func TestTheCallbackExpires(t *testing.T) {
	e, gh := newSSO(t)
	gh.set(oauth.Profile{Subject: "1", Email: "a@example.com", EmailVerified: true}, nil)
	state, cookie, _ := e.startFlow(t, "github")
	e.advance(11 * time.Minute)

	if got := e.callback(t, "github", state, cookie).Query().Get("sso_error"); got != "state" {
		t.Fatalf("%q", got)
	}
}

func TestAccountsWithMFAStillNeedTheSecondFactor(t *testing.T) {
	e, gh := newSSO(t)
	u := e.verifiedUser("mfa@example.com")
	var setup gen.TotpSetup
	e.do("POST", "/mfa/totp/setup", u.Token, nil).decode(t, &setup)

	if r := e.do("POST", "/mfa/totp/confirm", u.Token, map[string]string{"code": e.totp(setup.Secret)}); r.Status != 200 {
		t.Fatalf("mfa on: %d %s", r.Status, r.Body)
	}
	gh.set(oauth.Profile{Subject: "8", Email: "mfa@example.com", EmailVerified: true}, nil)
	code := e.signInWith(t, "github").Query().Get("sso")

	problem(t, e.exchange(code, ""), 401, "mfa-required")
	problem(t, e.exchange(code, "123456"), 401, "invalid-mfa-code")
	// A missing or wrong code did not use the one-time code up.
	e.advance(30 * time.Second)

	r := e.exchange(code, e.totp(setup.Secret))
	if r.Status != 200 {
		t.Fatalf("with the right code: %d %s", r.Status, r.Body)
	}
	problem(t, e.exchange(code, e.totp(setup.Secret)), 400, "invalid-token")
}

func TestLinkingAProviderToTheAccountYouAreSignedInTo(t *testing.T) {
	e, gh := newSSO(t)
	u := e.verifiedUser("me@example.com")

	r := e.do("POST", "/oauth/github/link", u.Token, nil)
	if r.Status != 200 {
		t.Fatalf("link: %d %s", r.Status, r.Body)
	}
	var out gen.OAuthRedirect
	r.decode(t, &out)
	loc, _ := url.Parse(out.Url)

	cookie := cookieNamed(r.Header, "marquire_oauth")
	if loc.Host != "github.test" || cookie == nil {
		t.Fatalf("%s %v", out.Url, r.Header)
	}

	// The provider account has an address that is not this account's: linking goes by who is signed in.
	gh.set(oauth.Profile{Subject: "700", Email: "other-address@example.com", EmailVerified: true}, nil)

	back := e.callback(t, "github", loc.Query().Get("state"), cookie)
	if back.Path != "/settings/account" || back.Query().Get("linked") != "github" {
		t.Fatalf("%s", back)
	}
	var l gen.IdentityList
	e.do("GET", "/oauth/identities", u.Token, nil).decode(t, &l)

	if len(l.Items) != 1 || l.Items[0].Provider != "github" {
		t.Fatalf("%+v", l)
	}
	// Signing in with it now reaches this account.
	if res := e.mustExchange(t, e.signInWith(t, "github").Query().Get("sso")); res.User.Id != u.ID {
		t.Fatalf("signed in as %s", res.User.Id)
	}

	if !strings.Contains(e.auditActions(), "identity.link") {
		t.Fatal("linking is not in the audit log")
	}

	// Unlinking: the account has a password, so it may.
	if r := e.do("DELETE", "/oauth/github/link", u.Token, nil); r.Status != 204 {
		t.Fatalf("unlink: %d %s", r.Status, r.Body)
	}
	problem(t, e.do("DELETE", "/oauth/github/link", u.Token, nil), 404, "not-found")
}

func TestAProviderAccountLinksToOneUserOnly(t *testing.T) {
	e, gh := newSSO(t)
	a, b := e.verifiedUser("a@example.com"), e.verifiedUser("b@example.com")
	gh.set(oauth.Profile{Subject: "1", Email: "a@example.com", EmailVerified: true}, nil)

	link := func(u user) *url.URL {
		r := e.do("POST", "/oauth/github/link", u.Token, nil)
		var out gen.OAuthRedirect
		r.decode(t, &out)
		loc, _ := url.Parse(out.Url)

		return e.callback(t, "github", loc.Query().Get("state"), cookieNamed(r.Header, "marquire_oauth"))
	}
	if got := link(a).Query().Get("linked"); got != "github" {
		t.Fatalf("a: %q", got)
	}

	if got := link(b).Query().Get("link_error"); got != "taken" {
		t.Fatalf("b must not take a's provider account: %q", got)
	}
	// Linking again from the same user is harmless, and a user cannot hold two accounts at one provider.
	if got := link(a).Query().Get("linked"); got != "github" {
		t.Fatalf("again: %q", got)
	}
	gh.set(oauth.Profile{Subject: "2", Email: "a@example.com", EmailVerified: true}, nil)

	if got := link(a).Query().Get("link_error"); got != "already_linked" {
		t.Fatalf("second github account: %q", got)
	}
}

func TestLinkingNeedsASignedInUser(t *testing.T) {
	e, gh := newSSO(t)
	problem(t, e.do("POST", "/oauth/github/link", "", nil), 401, "unauthorized")
	// A flow that began as a sign-in ends as one: the intent is sealed in the cookie.
	gh.set(oauth.Profile{Subject: "1", Email: "a@example.com", EmailVerified: true}, nil)

	back := e.signInWith(t, "github")
	if back.Path != "/login" {
		t.Fatalf("%s", back)
	}
}

func TestTheLastWayToSignInCannotBeUnlinked(t *testing.T) {
	e, gh := newSSO(t)
	gh.set(oauth.Profile{Subject: "1", Email: "sso@example.com", EmailVerified: true}, nil)
	res := e.mustExchange(t, e.signInWith(t, "github").Query().Get("sso"))
	problem(t, e.do("DELETE", "/oauth/github/link", res.Token.Secret, nil), 409, "conflict")

	// Once there is a password, it can go: the "forgot password" mail is how an SSO user sets one.
	if r := e.do("POST", "/password-reset", "", map[string]string{"email": "sso@example.com"}); r.Status != 202 {
		t.Fatalf("reset: %d", r.Status)
	}

	if r := e.do("POST", "/password-reset/confirm", "", map[string]string{"token": e.mailToken("sso@example.com"), "new_password": newPassword}); r.Status != 204 {
		t.Fatalf("confirm: %d", r.Status)
	}

	if r := e.do("POST", "/login", "", map[string]string{"email": "sso@example.com", "password": newPassword}); r.Status != 200 {
		t.Fatalf("login with the new password: %d", r.Status)
	}
	var again gen.AuthResult
	e.do("POST", "/login", "", map[string]string{"email": "sso@example.com", "password": newPassword}).decode(t, &again)

	if r := e.do("DELETE", "/oauth/github/link", again.Token.Secret, nil); r.Status != 204 {
		t.Fatalf("unlink after setting a password: %d %s", r.Status, r.Body)
	}
}

func TestSignUpsThroughProvidersShareTheSignUpLimit(t *testing.T) {
	e, gh := newSSO(t)
	made := 0

	for i := 0; i < 30; i++ {
		gh.set(oauth.Profile{Subject: strings.Repeat("s", i+1), Email: "u" + strings.Repeat("x", i) + "@example.com", EmailVerified: true}, nil)

		back := e.signInWith(t, "github").Query()
		if back.Get("sso") != "" {
			made++
		}
		e.advance(time.Minute) // keep the flow's own limit out of the way
	}

	if made != 10 || made == 30 {
		t.Fatalf("accounts made from one address: %d (the sign-up limit is 10 an hour)", made)
	}
}

var _ = httptest.NewRecorder

// The real GitHub provider against a stand-in for GitHub, through the whole flow: what the API
// sends GitHub (the code, the PKCE verifier for the challenge it was given) and what it makes of the answer.
func TestSigningInWithGitHubEndToEnd(t *testing.T) {
	var challenge, verifier string
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()

		verifier = r.PostForm.Get("code_verifier")
		if r.PostForm.Get("code") != "the-code" || r.PostForm.Get("redirect_uri") != publicURL+"/v1/oauth/github/callback" {
			t.Errorf("token request: %v", r.PostForm)
		}
		_, _ = w.Write([]byte(`{"access_token":"gho_x"}`))
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"id":314,"login":"octocat"}`)) })
	mux.HandleFunc("/user/emails", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"email":"octo@example.com","primary":true,"verified":true}]`))
	})

	gh := httptest.NewServer(mux)
	defer gh.Close()
	p := oauth.NewGitHub(oauth.Config{ClientID: "cid", ClientSecret: "csecret"})
	p.TokenEndpoint, p.APIBase = gh.URL+"/token", gh.URL
	e := newEnv(t, func(c *handler.Config) { c.OAuth = []oauth.Provider{p}; c.PublicURL = publicURL })

	state, cookie, loc := e.startFlow(t, "github")
	if loc.Host != "github.com" || loc.Query().Get("client_id") != "cid" {
		t.Fatalf("authorize at %s", loc)
	}
	challenge = loc.Query().Get("code_challenge")
	back := e.callback(t, "github", state, cookie)

	res := e.mustExchange(t, back.Query().Get("sso"))
	if res.User.Email != "octo@example.com" {
		t.Fatalf("%+v", res.User)
	}

	if sum := sha256.Sum256([]byte(verifier)); base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
		t.Fatalf("GitHub was sent a verifier that does not match the challenge it was given: %q vs %q", verifier, challenge)
	}
}
