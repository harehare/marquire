package oauth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/oauth"
)

// idp is an OpenID Connect provider that answers from a script.
type idp struct {
	*httptest.Server
	doc      map[string]string
	userinfo map[string]any
	token    string
	seen     url.Values
}

func newIDP(t *testing.T) *idp {
	t.Helper()
	p := &idp{token: "access-1", userinfo: map[string]any{"sub": "u-1", "email": "a@corp.example", "email_verified": true, "name": "A"}}
	mux := http.NewServeMux()
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)

	p.doc = map[string]string{"issuer": p.URL, "authorization_endpoint": p.URL + "/auth", "token_endpoint": p.URL + "/token", "userinfo_endpoint": p.URL + "/userinfo"}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(p.doc) })
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		p.seen = r.PostForm

		if r.PostForm.Get("code") != "good" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))

			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": p.token})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+p.token {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}
		_ = json.NewEncoder(w).Encode(p.userinfo)
	})

	return p
}

func anything(string) error { return nil }

func TestDiscoverReadsTheEndpoints(t *testing.T) {
	p := newIDP(t)

	// A trailing slash on what the administrator typed is no matter.
	ep, err := oauth.Discover(context.Background(), p.Client(), p.URL+"/", anything)
	if err != nil || ep.Auth != p.URL+"/auth" || ep.Token != p.URL+"/token" || ep.Userinfo != p.URL+"/userinfo" {
		t.Fatalf("%+v %v", ep, err)
	}
}

func TestDiscoverRefusesWhatIsNotTheProvider(t *testing.T) {
	for name, edit := range map[string]func(*idp){
		"another issuer":    func(p *idp) { p.doc["issuer"] = "https://elsewhere.example" },
		"no token endpoint": func(p *idp) { delete(p.doc, "token_endpoint") },
		"no userinfo":       func(p *idp) { p.doc["userinfo_endpoint"] = "" },
		"no authorize page": func(p *idp) { delete(p.doc, "authorization_endpoint") },
	} {
		t.Run(name, func(t *testing.T) {
			p := newIDP(t)
			edit(p)

			if _, err := oauth.Discover(context.Background(), p.Client(), p.URL, anything); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestDiscoverChecksEveryAddressItWillUse(t *testing.T) {
	p := newIDP(t)
	var asked []string

	_, err := oauth.Discover(context.Background(), p.Client(), p.URL, func(u string) error {
		asked = append(asked, u)

		if strings.HasSuffix(u, "/userinfo") {
			return http.ErrNotSupported
		}

		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "userinfo_endpoint") {
		t.Fatalf("%v", err)
	}

	if len(asked) < 2 || asked[0] != p.URL {
		t.Fatalf("asked %v: the issuer comes first, before anything is fetched", asked)
	}

	// The issuer alone being refused stops before any request.
	hit := false
	p.Config.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true })

	if _, err := oauth.Discover(context.Background(), p.Client(), p.URL, func(string) error { return http.ErrNotSupported }); err == nil || hit {
		t.Fatalf("%v, requested: %v", err, hit)
	}
}

func TestDiscoverOfAnUnreachableOrBrokenProvider(t *testing.T) {
	p := newIDP(t)
	p.Close()

	if _, err := oauth.Discover(context.Background(), p.Client(), p.URL, anything); err == nil {
		t.Fatal("a provider that is down was accepted")
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }))
	defer bad.Close()

	if _, err := oauth.Discover(context.Background(), bad.Client(), bad.URL, anything); err == nil {
		t.Fatal("something that is not JSON was accepted")
	}
}

func provider(p *idp) *oauth.OIDC {
	ep, _ := oauth.Discover(context.Background(), p.Client(), p.URL, anything)

	return &oauth.OIDC{Config: oauth.Config{ClientID: "cid", ClientSecret: "csecret", HTTP: p.Client()}, Key: "oidc:org-1", Endpoints: ep}
}

func TestOIDCSendsTheBrowserToTheProviderWithPKCE(t *testing.T) {
	o := provider(newIDP(t))

	if o.ID() != "oidc:org-1" || o.Name() == "" {
		t.Fatalf("%q %q", o.ID(), o.Name())
	}

	u, err := url.Parse(o.AuthURL("https://m.example/v1/sso/org-1/callback", "st", "ch"))
	if err != nil {
		t.Fatal(err)
	}

	q := u.Query()
	for k, want := range map[string]string{"client_id": "cid", "redirect_uri": "https://m.example/v1/sso/org-1/callback", "state": "st", "response_type": "code", "code_challenge": "ch", "code_challenge_method": "S256", "scope": "openid email profile"} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}

	if !strings.HasSuffix(u.Path, "/auth") {
		t.Fatalf("path %q", u.Path)
	}

	// An authorization endpoint that already has a query keeps it.
	o.Auth += "?tenant=t1"

	if u, _ := url.Parse(o.AuthURL("r", "s", "c")); u.Query().Get("tenant") != "t1" || u.Query().Get("state") != "s" {
		t.Fatalf("%v", u)
	}
}

func TestOIDCExchangesTheCodeForTheProfile(t *testing.T) {
	p := newIDP(t)
	o := provider(p)

	got, err := o.Exchange(context.Background(), "good", "verifier-1", "https://m.example/cb")
	if err != nil || got.Subject != "u-1" || got.Email != "a@corp.example" || !got.EmailVerified || got.Name != "A" {
		t.Fatalf("%+v %v", got, err)
	}

	for k, want := range map[string]string{"grant_type": "authorization_code", "code": "good", "code_verifier": "verifier-1", "redirect_uri": "https://m.example/cb", "client_id": "cid", "client_secret": "csecret"} {
		if p.seen.Get(k) != want {
			t.Errorf("token request %s = %q, want %q", k, p.seen.Get(k), want)
		}
	}
}

func TestOIDCRefusesABadCodeAndAProfileWithoutASubject(t *testing.T) {
	p := newIDP(t)
	o := provider(p)

	if _, err := o.Exchange(context.Background(), "bad", "v", "r"); err == nil || strings.Contains(err.Error(), "invalid_grant") == false {
		t.Fatalf("a refused code: %v", err)
	}

	delete(p.userinfo, "sub")

	if _, err := o.Exchange(context.Background(), "good", "v", "r"); err == nil {
		t.Fatal("a profile with no subject was accepted")
	}

	// An email the provider does not vouch for says so; it is not made up.
	p.userinfo = map[string]any{"sub": "u-2", "email": "b@corp.example"}

	if got, err := o.Exchange(context.Background(), "good", "v", "r"); err != nil || got.EmailVerified || got.Subject != "u-2" {
		t.Fatalf("%+v %v", got, err)
	}

	// The string "true" counts, as some providers send it.
	p.userinfo = map[string]any{"sub": "u-3", "email_verified": "true"}

	if got, _ := o.Exchange(context.Background(), "good", "v", "r"); !got.EmailVerified {
		t.Fatalf("%+v", got)
	}
}
