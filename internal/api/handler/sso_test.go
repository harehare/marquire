package handler_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/api/handler"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// testIDP is an OpenID Connect provider. A code stands for a person: signing in with code "alice"
// gives the subject "sub-alice".
type testIDP struct {
	*httptest.Server
	mu     sync.Mutex
	issuer string // what its discovery document says it is; the address unless a test changes it
	seen   url.Values
}

func newTestIDP(t *testing.T) *testIDP {
	t.Helper()
	p := &testIDP{}
	mux := http.NewServeMux()
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	p.issuer = p.URL

	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": p.issuer, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token", "userinfo_endpoint": p.URL + "/userinfo"})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		p.mu.Lock()
		p.seen = r.PostForm
		p.mu.Unlock()

		if r.PostForm.Get("client_secret") != "the-secret" || r.PostForm.Get("code") == "" || r.PostForm.Get("code") == "bad" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))

			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "at-" + r.PostForm.Get("code")})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		who, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer at-")
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sub": "sub-" + who, "email": who + "@corp.example", "email_verified": true, "name": who})
	})

	return p
}

// orgSSO is an organization with an owner and a provider the test controls.
type orgSSO struct {
	*env
	idp   *testIDP
	owner user
	org   ids.OrgID
}

func newOrgSSO(t *testing.T, mut ...func(*handler.Config)) *orgSSO {
	t.Helper()
	e := newEnv(t, append([]func(*handler.Config){func(c *handler.Config) { c.PublicURL = publicURL; c.SSOAllowPrivate = true }}, mut...)...)
	owner := e.verifiedUser("owner@example.com")

	return &orgSSO{env: e, idp: newTestIDP(t), owner: owner, org: owner.OrgID}
}

func (o *orgSSO) config(t *testing.T, tok string, body map[string]any) resp {
	t.Helper()

	return o.do("PUT", "/orgs/"+string(o.org)+"/sso", tok, body)
}

func (o *orgSSO) configure(t *testing.T) {
	t.Helper()

	if r := o.config(t, o.owner.Token, map[string]any{"issuer": o.idp.URL, "client_id": "marquire", "client_secret": "the-secret"}); r.Status != 200 {
		t.Fatalf("configure: %d %s", r.Status, r.Body)
	}
}

// member makes a user who belongs to the organization with the role, and who has a password.
func (o *orgSSO) member(t *testing.T, email string, role store.Role) user {
	t.Helper()
	u := o.verifiedUser(email)

	if err := o.store.CreateMembership(t.Context(), store.Membership{OrgID: o.org, UserID: u.ID, Role: role, CreatedAt: o.now()}); err != nil {
		t.Fatal(err)
	}

	return u
}

// login signs in with the password, into the organization.
func (o *orgSSO) login(u user, org ids.OrgID) resp {
	body := map[string]any{"email": u.Email, "password": testPassword}
	if org != "" {
		body["org_id"] = string(org)
	}

	return o.do("POST", "/login", "", body)
}

func (o *orgSSO) session(t *testing.T, u user, org ids.OrgID) string {
	t.Helper()
	r := o.login(u, org)

	if r.Status != 200 {
		t.Fatalf("login of %s: %d %s", u.Email, r.Status, r.Body)
	}
	var a gen.AuthResult
	r.decode(t, &a)

	return a.Token.Secret
}

// ssoCallback is the provider sending the browser back to the organization's address.
func (o *orgSSO) ssoCallback(t *testing.T, state string, cookie *http.Cookie, code string, extra ...string) *url.URL {
	t.Helper()
	q := url.Values{"code": {code}, "state": {state}}

	for i := 0; i+1 < len(extra); i += 2 {
		q.Set(extra[i], extra[i+1])
	}

	if code == "" {
		q.Del("code")
	}

	hdr := []string{}
	if cookie != nil {
		hdr = append(hdr, "Cookie", cookie.Name+"="+cookie.Value)
	}

	r := o.do("GET", "/sso/"+string(o.org)+"/callback?"+q.Encode(), "", nil, hdr...)
	if r.Status != 302 {
		t.Fatalf("callback: %d %s", r.Status, r.Body)
	}

	if c := cookieNamed(r.Header, "marquire_oauth"); c == nil || c.MaxAge >= 0 || c.Path != "/v1/sso" {
		t.Fatalf("the cookie must be cleared where it was set: %v", r.Header["Set-Cookie"])
	}

	loc, err := url.Parse(r.Header.Get("Location"))
	if err != nil || loc.Scheme+"://"+loc.Host != publicURL {
		t.Fatalf("redirect %q must stay on the service", r.Header.Get("Location"))
	}

	return loc
}

// link runs the flow of a signed-in person linking the provider as the person the code names.
func (o *orgSSO) link(t *testing.T, tok, code string) *url.URL {
	t.Helper()
	r := o.do("POST", "/sso/"+string(o.org)+"/link", tok, nil)

	if r.Status != 200 {
		t.Fatalf("link: %d %s", r.Status, r.Body)
	}
	var red gen.OAuthRedirect
	r.decode(t, &red)

	loc, _ := url.Parse(red.Url)
	cookie := cookieNamed(r.Header, "marquire_oauth")

	if cookie == nil || cookie.Path != "/v1/sso" {
		t.Fatalf("cookie: %v", r.Header["Set-Cookie"])
	}

	return o.ssoCallback(t, loc.Query().Get("state"), cookie, code)
}

// signIn runs the sign-in flow as the person the code names and returns the console's redirect.
func (o *orgSSO) signIn(t *testing.T, code string) *url.URL {
	t.Helper()
	r := o.do("GET", "/sso/"+string(o.org)+"/start", "", nil)

	if r.Status != 302 {
		t.Fatalf("start: %d %s", r.Status, r.Body)
	}
	loc, _ := url.Parse(r.Header.Get("Location"))

	return o.ssoCallback(t, loc.Query().Get("state"), cookieNamed(r.Header, "marquire_oauth"), code)
}

func (o *orgSSO) exchangeSSO(t *testing.T, loc *url.URL) gen.AuthResult {
	t.Helper()
	code := loc.Query().Get("sso")

	if code == "" {
		t.Fatalf("no code in %v", loc)
	}
	r := o.exchange(code, "")

	if r.Status != 200 {
		t.Fatalf("exchange: %d %s", r.Status, r.Body)
	}
	var a gen.AuthResult
	r.decode(t, &a)

	return a
}

func TestAnAdministratorSetsTheProvider(t *testing.T) {
	o := newOrgSSO(t)
	url := "/orgs/" + string(o.org) + "/sso"

	// Before anything is set it still says where to register, so the provider can be set up first.
	var got gen.OrgSso
	o.do("GET", url, o.owner.Token, nil).decode(t, &got)

	if got.Configured || got.Required || got.CallbackUrl != publicURL+"/v1/sso/"+string(o.org)+"/callback" || got.LoginUrl != publicURL+"/login?sso_org="+string(o.org) {
		t.Fatalf("unset: %+v", got)
	}

	r := o.config(t, o.owner.Token, map[string]any{"issuer": o.idp.URL + "/", "client_id": "marquire", "client_secret": "the-secret"})
	if r.Status != 200 {
		t.Fatalf("set: %d %s", r.Status, r.Body)
	}
	r.decode(t, &got)

	if !got.Configured || got.Issuer == nil || *got.Issuer != o.idp.URL || got.ClientId == nil || *got.ClientId != "marquire" {
		t.Fatalf("set: %+v", got)
	}

	if strings.Contains(string(r.Body), "the-secret") || strings.Contains(string(o.do("GET", url, o.owner.Token, nil).Body), "the-secret") {
		t.Fatal("the client secret came back")
	}

	// The secret is kept sealed, not as given.
	if c, err := o.store.GetOrgSSO(t.Context(), o.org); err != nil || c.ClientSecret == "the-secret" || c.ClientSecret == "" || c.TokenEndpoint != o.idp.URL+"/token" {
		t.Fatalf("stored: %+v %v", c, err)
	}

	// Changing the client ID alone keeps the secret.
	if r := o.config(t, o.owner.Token, map[string]any{"issuer": o.idp.URL, "client_id": "marquire-2"}); r.Status != 200 {
		t.Fatalf("keep the secret: %d %s", r.Status, r.Body)
	}

	if !strings.Contains(o.audit(t), "org.sso_set") {
		t.Fatalf("not audited: %s", o.audit(t))
	}
}

func (o *orgSSO) audit(t *testing.T) string { t.Helper(); return o.auditActions() }

func TestTheProviderIsCheckedBeforeItIsKept(t *testing.T) {
	o := newOrgSSO(t)
	good := map[string]any{"issuer": o.idp.URL, "client_id": "marquire", "client_secret": "the-secret"}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for a, b := range good {
			m[a] = b
		}

		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}

		return m
	}

	for name, body := range map[string]map[string]any{
		"no secret the first time": with("client_secret", nil),
		"no client id":             with("client_id", ""),
		"not an address":           with("issuer", "not a url"),
		"a user in the address":    with("issuer", "https://user:pw@idp.example.com"),
		"nobody there":             with("issuer", "http://127.0.0.1:1"),
		"an issuer too long":       with("issuer", "https://idp.example.com/"+strings.Repeat("a", 600)),
	} {
		if r := o.config(t, o.owner.Token, body); r.Status != 422 && r.Status != 400 {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}

	// A provider that names a different issuer than the one asked is not the one asked.
	o.idp.mu.Lock()
	o.idp.issuer = "https://elsewhere.example"
	o.idp.mu.Unlock()
	problem(t, o.config(t, o.owner.Token, good), 422, "invalid-request")

	if _, err := o.store.GetOrgSSO(t.Context(), o.org); err == nil {
		t.Fatal("a provider that was refused was kept")
	}
}

func TestAPublicServiceDoesNotReachInternalAddresses(t *testing.T) {
	o := newOrgSSO(t, func(c *handler.Config) { c.SSOAllowPrivate = false })

	for _, issuer := range []string{o.idp.URL, "https://localhost", "https://127.0.0.1", "https://169.254.169.254", "https://10.0.0.5", "http://idp.example.com"} {
		problem(t, o.config(t, o.owner.Token, map[string]any{"issuer": issuer, "client_id": "c", "client_secret": "s"}), 422, "invalid-request")
	}
}

func TestOnlyAnAdministratorManagesTheProvider(t *testing.T) {
	o := newOrgSSO(t)
	member := o.member(t, "member@example.com", store.RoleMember)
	admin := o.member(t, "admin@example.com", store.RoleAdmin)
	url := "/orgs/" + string(o.org) + "/sso"
	body := map[string]any{"issuer": o.idp.URL, "client_id": "marquire", "client_secret": "the-secret"}

	// A member's own sign-in is limited to the databases; their API token is the default one for their own org.
	tok := o.session(t, member, o.org)
	problem(t, o.do("GET", url, tok, nil), 403, "forbidden")
	problem(t, o.do("PUT", url, tok, body), 403, "forbidden")
	problem(t, o.do("DELETE", url, tok, nil), 403, "forbidden")
	problem(t, o.do("PUT", url+"/requirement", tok, map[string]any{"required": true}), 403, "forbidden")
	problem(t, o.do("GET", url, "", nil), 401, "unauthorized")

	// Someone else's organization is not there.
	other := o.verifiedUser("other@example.com")
	problem(t, o.do("GET", url, other.Token, nil), 404, "not-found")
	problem(t, o.do("PUT", url, other.Token, body), 404, "not-found")

	if r := o.do("PUT", url, o.session(t, admin, o.org), body); r.Status != 200 {
		t.Fatalf("an administrator: %d %s", r.Status, r.Body)
	}
}

func TestAMemberLinksTheProviderAndSignsInWithIt(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)
	alice := o.member(t, "alice@example.com", store.RoleMember)

	// Not linked yet: the provider can say who it likes, and that is nobody here.
	if loc := o.signIn(t, "alice"); loc.Query().Get("sso_error") != "not_linked" || loc.Path != "/login" {
		t.Fatalf("an unlinked person: %v", loc)
	}

	loc := o.link(t, alice.Token, "alice")
	if loc.Path != "/settings/account" || loc.Query().Get("link_error") != "" || loc.Query().Get("linked") != "oidc:"+string(o.org) {
		t.Fatalf("link: %v", loc)
	}

	var ids gen.IdentityList
	o.do("GET", "/oauth/identities", alice.Token, nil).decode(t, &ids)

	if len(ids.Items) != 1 || ids.Items[0].Provider != "oidc:"+string(o.org) || ids.Items[0].OrgId == nil || *ids.Items[0].OrgId != string(o.org) {
		t.Fatalf("identities: %+v", ids)
	}

	a := o.exchangeSSO(t, o.signIn(t, "alice"))
	if a.User.Email != "alice@example.com" || a.Org.Id != string(o.org) || a.Org.Role == nil || *a.Org.Role != "member" {
		t.Fatalf("signed in as %+v in %+v", a.User, a.Org)
	}

	if r := o.do("GET", "/me", a.Token.Secret, nil); r.Status != 200 {
		t.Fatalf("the session: %d %s", r.Status, r.Body)
	}

	if tok, err := o.store.GetTokenByPrefix(t.Context(), a.Token.Token.Prefix); err != nil || !tok.SSO || tok.Kind != store.TokenSession || tok.OrgID != o.org {
		t.Fatalf("the session should say it came from the provider: %+v %v", tok, err)
	}

	if !strings.Contains(o.audit(t), "auth.sso_login") {
		t.Fatalf("not audited: %s", o.audit(t))
	}

	// It works once.
	if r := o.exchange(o.signInCode(t, "alice"), ""); r.Status != 200 {
		t.Fatalf("second sign-in: %d", r.Status)
	}
}

func (o *orgSSO) signInCode(t *testing.T, code string) string {
	t.Helper()

	return o.signIn(t, code).Query().Get("sso")
}

func TestASignInCodeIsForOneOrganizationAndWorksOnce(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)
	alice := o.member(t, "alice@example.com", store.RoleMember)
	o.link(t, alice.Token, "alice")

	code := o.signInCode(t, "alice")
	org, secret, ok := strings.Cut(code, ".")

	if !ok || org != string(o.org) || len(secret) < 20 {
		t.Fatalf("code %q", code)
	}

	// The same secret under another organization's name, or none, is nothing.
	for _, bad := range []string{ids.New() + "." + secret, secret, org + ".", org + ".x" + secret} {
		if r := o.exchange(bad, ""); r.Status != 400 {
			t.Errorf("%q: %d %s", bad, r.Status, r.Body)
		}
	}

	if r := o.exchange(code, ""); r.Status != 200 {
		t.Fatalf("the code: %d %s", r.Status, r.Body)
	}

	if r := o.exchange(code, ""); r.Status != 400 {
		t.Fatalf("the code again: %d", r.Status)
	}
}

func TestOnlyAMemberLinksTheProvider(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)
	stranger := o.verifiedUser("stranger@example.com")

	// A person who is not a member cannot tell that the organization has one.
	problem(t, o.do("POST", "/sso/"+string(o.org)+"/link", stranger.Token, nil), 404, "not-found")
	problem(t, o.do("POST", "/sso/"+string(o.org)+"/link", "", nil), 401, "unauthorized")

	// An unverified account cannot link anything either.
	unverified := o.signup("unverified@example.com")
	if err := o.store.CreateMembership(t.Context(), store.Membership{OrgID: o.org, UserID: unverified.ID, Role: store.RoleMember, CreatedAt: o.now()}); err != nil {
		t.Fatal(err)
	}
	problem(t, o.do("POST", "/sso/"+string(o.org)+"/link", unverified.Token, nil), 403, "email-not-verified")

	// Removed between starting and finishing.
	alice := o.member(t, "alice@example.com", store.RoleMember)
	r := o.do("POST", "/sso/"+string(o.org)+"/link", alice.Token, nil)

	var red gen.OAuthRedirect
	r.decode(t, &red)
	loc, _ := url.Parse(red.Url)

	if err := o.store.DeleteMembership(t.Context(), o.org, alice.ID); err != nil {
		t.Fatal(err)
	}

	if got := o.ssoCallback(t, loc.Query().Get("state"), cookieNamed(r.Header, "marquire_oauth"), "alice"); got.Query().Get("link_error") != "not_member" {
		t.Fatalf("%v", got)
	}
}

func TestAProvidersAccountIsOnePersons(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)
	alice := o.member(t, "alice@example.com", store.RoleMember)
	bob := o.member(t, "bob@example.com", store.RoleMember)

	o.link(t, alice.Token, "carol")

	// Bob cannot be the same account at the provider.
	if loc := o.link(t, bob.Token, "carol"); loc.Query().Get("link_error") != "taken" {
		t.Fatalf("%v", loc)
	}

	// And one person has one account there.
	if loc := o.link(t, alice.Token, "dave"); loc.Query().Get("link_error") == "" {
		t.Fatalf("a second account was linked: %v", loc)
	}

	// Linking the same account again is no harm.
	if loc := o.link(t, alice.Token, "carol"); loc.Query().Get("link_error") != "" {
		t.Fatalf("%v", loc)
	}
}

func TestSignInNeedsMembershipStill(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)
	alice := o.member(t, "alice@example.com", store.RoleMember)
	o.link(t, alice.Token, "alice")

	if err := o.store.DeleteMembership(t.Context(), o.org, alice.ID); err != nil {
		t.Fatal(err)
	}

	if loc := o.signIn(t, "alice"); loc.Query().Get("sso_error") != "not_member" {
		t.Fatalf("a person who left: %v", loc)
	}
}

func TestTheFlowRefusesWhatIsNotTheBrowsersOwn(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)

	start := func() (string, *http.Cookie) {
		r := o.do("GET", "/sso/"+string(o.org)+"/start", "", nil)
		loc, _ := url.Parse(r.Header.Get("Location"))

		return loc.Query().Get("state"), cookieNamed(r.Header, "marquire_oauth")
	}

	state, cookie := start()
	if cookie.Path != "/v1/sso" || !strings.Contains(cookie.Value, "") || !cookie.HttpOnly {
		t.Fatalf("cookie %+v", cookie)
	}

	for name, got := range map[string]*url.URL{
		"no cookie":     o.ssoCallback(t, state, nil, "alice"),
		"a wrong state": o.ssoCallback(t, "not-the-state", cookie, "alice"),
		"no state":      o.ssoCallback(t, "", cookie, "alice"),
	} {
		if got.Query().Get("sso_error") != "state" {
			t.Errorf("%s: %v", name, got)
		}
	}

	if got := o.ssoCallback(t, state, cookie, "alice", "error", "access_denied"); got.Query().Get("sso_error") != "denied" {
		t.Errorf("denied: %v", got)
	}

	if got := o.ssoCallback(t, state, cookie, ""); got.Query().Get("sso_error") != "failed" {
		t.Errorf("no code: %v", got)
	}

	if got := o.ssoCallback(t, state, cookie, "bad"); got.Query().Get("sso_error") != "failed" {
		t.Errorf("a code the provider refuses: %v", got)
	}

	// A cookie from another organization's start is not this one's.
	other := o.verifiedUser("other@example.com")
	o2 := &orgSSO{env: o.env, idp: o.idp, owner: other, org: other.OrgID}
	o2.configure(t)

	r := o.do("GET", "/sso/"+string(other.OrgID)+"/start", "", nil)
	loc, _ := url.Parse(r.Header.Get("Location"))
	cookie2 := cookieNamed(r.Header, "marquire_oauth")

	if got := o.ssoCallback(t, loc.Query().Get("state"), cookie2, "alice"); got.Query().Get("sso_error") != "state" {
		t.Errorf("another organization's cookie: %v", got)
	}
}

func TestTheStartSendsTheBrowserToTheProviderWithPKCE(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)

	r := o.do("GET", "/sso/"+string(o.org)+"/start", "", nil)
	if r.Status != 302 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	loc, _ := url.Parse(r.Header.Get("Location"))
	q := loc.Query()

	if !strings.HasPrefix(loc.String(), o.idp.URL+"/authorize?") || q.Get("client_id") != "marquire" || q.Get("redirect_uri") != publicURL+"/v1/sso/"+string(o.org)+"/callback" ||
		q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" {
		t.Fatalf("%v", loc)
	}

	// What the provider is sent back is what it was told: PKCE's verifier, the same redirect address.
	state := q.Get("state")
	o.ssoCallback(t, state, cookieNamed(r.Header, "marquire_oauth"), "alice")

	o.idp.mu.Lock()
	defer o.idp.mu.Unlock()

	if o.idp.seen.Get("code_verifier") == "" || o.idp.seen.Get("redirect_uri") != q.Get("redirect_uri") || o.idp.seen.Get("client_secret") != "the-secret" {
		t.Fatalf("token request: %v", o.idp.seen)
	}
}

func TestNothingToSignInWithIsNotFound(t *testing.T) {
	o := newOrgSSO(t)

	problem(t, o.do("GET", "/sso/"+string(o.org)+"/start", "", nil), 404, "not-found")
	problem(t, o.do("GET", "/sso/"+ids.New()+"/start", "", nil), 404, "not-found")
	problem(t, o.do("GET", "/sso/"+string(o.org)+"/callback?code=x&state=y", "", nil), 404, "not-found")

	// Nor does a service that does not know its own address, since the provider cannot send anyone back.
	o2 := newOrgSSO(t, func(c *handler.Config) { c.PublicURL = "" })
	o2.configure(t)
	problem(t, o2.do("GET", "/sso/"+string(o2.org)+"/start", "", nil), 404, "not-found")

	var got gen.OrgSso
	o2.do("GET", "/orgs/"+string(o2.org)+"/sso", o2.owner.Token, nil).decode(t, &got)

	if got.CallbackUrl != "" || got.LoginUrl != "" {
		t.Fatalf("addresses with no public address: %+v", got)
	}
}

func TestTheRequirementNeedsAProviderAndAPersonWhoUsesIt(t *testing.T) {
	o := newOrgSSO(t)
	url := "/orgs/" + string(o.org) + "/sso/requirement"

	problem(t, o.do("PUT", url, o.owner.Token, map[string]any{"required": true}), 409, "conflict")
	o.configure(t)
	// The administrator has to have signed in with it first, or they could shut themselves out.
	problem(t, o.do("PUT", url, o.owner.Token, map[string]any{"required": true}), 422, "invalid-request")

	o.link(t, o.owner.Token, "owner")

	var got gen.MfaRequirement
	o.do("PUT", url, o.owner.Token, map[string]any{"required": true}).decode(t, &got)

	if !got.Required {
		t.Fatal("not required")
	}

	var sso gen.OrgSso
	o.do("GET", "/orgs/"+string(o.org)+"/sso", o.owner.Token, nil).decode(t, &sso)

	if !sso.Required {
		t.Fatalf("%+v", sso)
	}

	if !strings.Contains(o.audit(t), "org.require_sso") {
		t.Fatalf("not audited: %s", o.audit(t))
	}

	// Turning it off needs nothing but the right to.
	if r := o.do("PUT", url, o.owner.Token, map[string]any{"required": false}); r.Status != 200 {
		t.Fatalf("off: %d %s", r.Status, r.Body)
	}
}

func TestAMemberMustSignInWithTheProviderOnceItIsRequired(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)
	alice := o.member(t, "alice@example.com", store.RoleMember)
	admin := o.member(t, "admin@example.com", store.RoleAdmin)

	o.link(t, alice.Token, "alice")
	o.link(t, admin.Token, "admin")
	o.link(t, o.owner.Token, "owner")

	before := o.session(t, alice, o.org) // a password session, made before
	adminPassword := o.session(t, admin, o.org)

	if r := o.do("GET", "/databases", before, nil); r.Status != 200 {
		t.Fatalf("before: %d", r.Status)
	}

	if r := o.do("PUT", "/orgs/"+string(o.org)+"/sso/requirement", o.owner.Token, map[string]any{"required": true}); r.Status != 200 {
		t.Fatalf("require: %d %s", r.Status, r.Body)
	}

	// The password sessions of a member and an administrator are refused, naming where to go.
	for name, tok := range map[string]string{"member": before, "admin": adminPassword} {
		r := o.do("GET", "/databases", tok, nil)
		problem(t, r, 403, "org-sso-required")

		if !strings.Contains(string(r.Body), "/login?sso_org="+string(o.org)) {
			t.Errorf("%s: it does not say where to sign in: %s", name, r.Body)
		}
	}

	// Signing in with a password into it is refused too.
	problem(t, o.login(alice, o.org), 403, "org-sso-required")
	problem(t, o.login(admin, o.org), 403, "org-sso-required")

	// Signing in with the provider is not.
	a := o.exchangeSSO(t, o.signIn(t, "alice"))
	if r := o.do("GET", "/databases", a.Token.Secret, nil); r.Status != 200 {
		t.Fatalf("sso session: %d %s", r.Status, r.Body)
	}

	// Looking around and moving to another organization stay possible from a refused session.
	if r := o.do("GET", "/me", before, nil); r.Status != 200 {
		t.Fatalf("me: %d", r.Status)
	}

	if r := o.do("GET", "/orgs", before, nil); r.Status != 200 {
		t.Fatalf("orgs: %d", r.Status)
	}

	// The owner is not held to it, and an API token is not a sign-in.
	if r := o.do("GET", "/databases", o.session(t, o.owner, o.org), nil); r.Status != 200 {
		t.Fatalf("the owner's password session: %d %s", r.Status, r.Body)
	}

	if r := o.do("GET", "/databases", o.owner.Token, nil); r.Status != 200 {
		t.Fatalf("an API token: %d", r.Status)
	}

	if r := o.do("GET", "/databases", alice.Token, nil); r.Status != 200 {
		t.Fatalf("a member's own API token: %d", r.Status)
	}
}

func TestAPasswordSignInStartsInAnOrganizationThatDoesNotRequireTheProvider(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)
	alice := o.member(t, "alice@example.com", store.RoleMember)
	o.link(t, alice.Token, "alice")
	o.link(t, o.owner.Token, "owner")
	o.do("PUT", "/orgs/"+string(o.org)+"/sso/requirement", o.owner.Token, map[string]any{"required": true})

	// Alice has her own organization too: a sign-in with no organization named goes there.
	r := o.login(alice, "")
	if r.Status != 200 {
		t.Fatalf("login: %d %s", r.Status, r.Body)
	}
	var a gen.AuthResult
	r.decode(t, &a)

	if a.Org.Id != string(alice.OrgID) {
		t.Fatalf("started in %s, want her own organization %s", a.Org.Id, alice.OrgID)
	}

	// From there she may ask for a session in the one that requires it; it is refused when used.
	var made gen.TokenCreated
	r = o.do("POST", "/tokens", a.Token.Secret, map[string]any{"name": "x", "kind": "session", "org_id": string(o.org), "scopes": []string{"db:read"}, "expires_in_days": 1})

	if r.Status != 201 {
		t.Fatalf("a session for another organization: %d %s", r.Status, r.Body)
	}
	r.decode(t, &made)
	problem(t, o.do("GET", "/databases", made.Secret, nil), 403, "org-sso-required")
}

func TestSignInWithAProviderTheWholeServiceTrustsIsRefusedWhereOnlyTheOrganizationsIsAccepted(t *testing.T) {
	gh := &fakeProvider{id: "github"}
	o := newOrgSSO(t, func(c *handler.Config) { c.OAuth = nil; _ = gh })
	o.configure(t)
	only := o.member(t, "only@example.com", store.RoleMember)
	o.link(t, only.Token, "only")
	o.link(t, o.owner.Token, "owner")

	// A person whose only organization requires it cannot get in by password.
	if err := o.store.DeleteMembership(t.Context(), only.OrgID, only.ID); err != nil {
		t.Fatal(err)
	}
	o.do("PUT", "/orgs/"+string(o.org)+"/sso/requirement", o.owner.Token, map[string]any{"required": true})

	problem(t, o.login(only, ""), 403, "org-sso-required")
}

func TestTheOrganizationsProviderStandsInForOurSecondFactor(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)
	alice := o.member(t, "alice@example.com", store.RoleMember)
	o.link(t, alice.Token, "alice")
	o.link(t, o.owner.Token, "owner")

	if err := o.store.SetOrgRequireMFA(t.Context(), o.org, true); err != nil {
		t.Fatal(err)
	}

	// With a password she would be asked to set up a second factor first...
	problem(t, o.do("GET", "/databases", o.session(t, alice, o.org), nil), 403, "org-mfa-required")

	// ...with the provider she is not: it is the provider's to ask.
	a := o.exchangeSSO(t, o.signIn(t, "alice"))
	if r := o.do("GET", "/databases", a.Token.Secret, nil); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
}

func TestUnlinkingTheProviderSignsNobodyOutOfTheirPassword(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)
	alice := o.member(t, "alice@example.com", store.RoleMember)
	o.link(t, alice.Token, "alice")

	if r := o.do("DELETE", "/sso/"+string(o.org)+"/link", alice.Token, nil); r.Status != 204 {
		t.Fatalf("unlink: %d %s", r.Status, r.Body)
	}

	if loc := o.signIn(t, "alice"); loc.Query().Get("sso_error") != "not_linked" {
		t.Fatalf("after unlinking: %v", loc)
	}

	problem(t, o.do("DELETE", "/sso/"+string(o.org)+"/link", alice.Token, nil), 404, "not-found")

	if r := o.login(alice, o.org); r.Status != 200 {
		t.Fatalf("the password still works: %d", r.Status)
	}
}

func TestRemovingTheProviderEndsTheRequirementAndTheLinks(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)
	alice := o.member(t, "alice@example.com", store.RoleMember)
	o.link(t, alice.Token, "alice")
	o.link(t, o.owner.Token, "owner")
	o.do("PUT", "/orgs/"+string(o.org)+"/sso/requirement", o.owner.Token, map[string]any{"required": true})
	problem(t, o.login(alice, o.org), 403, "org-sso-required")

	if r := o.do("DELETE", "/orgs/"+string(o.org)+"/sso", o.owner.Token, nil); r.Status != 204 {
		t.Fatalf("delete: %d %s", r.Status, r.Body)
	}

	if r := o.login(alice, o.org); r.Status != 200 {
		t.Fatalf("after: %d %s", r.Status, r.Body)
	}

	var ids gen.IdentityList
	o.do("GET", "/oauth/identities", alice.Token, nil).decode(t, &ids)

	if len(ids.Items) != 0 {
		t.Fatalf("the links outlived the provider: %+v", ids)
	}

	problem(t, o.do("DELETE", "/orgs/"+string(o.org)+"/sso", o.owner.Token, nil), 404, "not-found")
	problem(t, o.do("GET", "/sso/"+string(o.org)+"/start", "", nil), 404, "not-found")
	problem(t, o.do("PUT", "/orgs/"+string(o.org)+"/sso/requirement", o.owner.Token, map[string]any{"required": true}), 409, "conflict")

	if !strings.Contains(o.audit(t), "org.sso_delete") {
		t.Fatalf("not audited: %s", o.audit(t))
	}
}

func TestAnotherProviderDoesNotKnowThePeopleTheOldOneDid(t *testing.T) {
	o := newOrgSSO(t)
	o.configure(t)
	alice := o.member(t, "alice@example.com", store.RoleMember)
	o.link(t, alice.Token, "alice")

	second := newTestIDP(t)
	if r := o.config(t, o.owner.Token, map[string]any{"issuer": second.URL, "client_id": "marquire", "client_secret": "the-secret"}); r.Status != 200 {
		t.Fatalf("%d %s", r.Status, r.Body)
	}

	var ids gen.IdentityList
	o.do("GET", "/oauth/identities", alice.Token, nil).decode(t, &ids)

	if len(ids.Items) != 0 {
		t.Fatalf("identities from the old provider remain: %+v", ids)
	}
}

func TestMeTellsAMemberThatTheOrganizationHasAProvider(t *testing.T) {
	o := newOrgSSO(t)
	member := o.member(t, "alice@example.com", store.RoleMember)
	me := func(tok string) gen.Me {
		var m gen.Me
		o.do("GET", "/me", tok, nil).decode(t, &m)

		return m
	}
	tok := o.session(t, member, o.org)

	if m := me(tok); m.SsoConfigured == nil || *m.SsoConfigured || m.SsoRequired == nil || *m.SsoRequired {
		t.Fatalf("before: %+v %+v", m.SsoConfigured, m.SsoRequired)
	}
	o.configure(t)

	if m := me(tok); !*m.SsoConfigured || *m.SsoRequired {
		t.Fatalf("configured: %v %v", *m.SsoConfigured, *m.SsoRequired)
	}
	o.link(t, o.owner.Token, "owner")
	o.do("PUT", "/orgs/"+string(o.org)+"/sso/requirement", o.owner.Token, map[string]any{"required": true})

	// The member's password session is refused for everything but looking around, and this is that.
	if m := me(tok); !*m.SsoConfigured || !*m.SsoRequired {
		t.Fatalf("required: %v %v", *m.SsoConfigured, *m.SsoRequired)
	}

	// Without a public address nobody can sign in with it, so it is not offered.
	o2 := newOrgSSO(t, func(c *handler.Config) { c.PublicURL = "" })
	o2.configure(t)

	var m gen.Me
	o2.do("GET", "/me", o2.owner.Token, nil).decode(t, &m)

	if *m.SsoConfigured {
		t.Fatal("offered with no public address")
	}
}
