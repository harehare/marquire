package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/oauth"
)

func TestPKCEChallengeIsTheS256OfTheVerifier(t *testing.T) {
	v, c := oauth.NewPKCE()

	sum := sha256.Sum256([]byte(v))
	if c != base64.RawURLEncoding.EncodeToString(sum[:]) || len(v) < 43 {
		t.Fatalf("verifier %q challenge %q", v, c)
	}

	if v2, _ := oauth.NewPKCE(); v2 == v {
		t.Fatal("verifiers repeat")
	}
}

// fakeToken answers the token request, checking what a provider would check.
func fakeToken(t *testing.T, mux *http.ServeMux, path string, ok func(url.Values) bool, body string, status int) {
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Method != "POST" || !ok(r.PostForm) {
			t.Errorf("bad token request: %s %v", r.Method, r.PostForm)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
}

func wantForm(r url.Values) bool {
	return r.Get("grant_type") == "authorization_code" && r.Get("code") == "the-code" && r.Get("code_verifier") == "the-verifier" &&
		r.Get("redirect_uri") == "https://app/cb" && r.Get("client_id") == "id" && r.Get("client_secret") == "secret"
}

func TestGitHub(t *testing.T) {
	mux := http.NewServeMux()
	fakeToken(t, mux, "/token", wantForm, `{"access_token":"gho_abc","token_type":"bearer"}`, 200)
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gho_abc" || r.Header.Get("User-Agent") == "" {
			t.Errorf("user request: %v", r.Header)
		}
		_, _ = w.Write([]byte(`{"id":4242,"login":"octo","name":""}`))
	})
	mux.HandleFunc("/user/emails", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"email":"other@example.com","primary":false,"verified":true},{"email":"Octo@Example.com","primary":true,"verified":true}]`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	g := oauth.NewGitHub(oauth.Config{ClientID: "id", ClientSecret: "secret"})
	g.TokenEndpoint, g.APIBase = srv.URL+"/token", srv.URL

	p, err := g.Exchange(context.Background(), "the-code", "the-verifier", "https://app/cb")
	if err != nil || p.Subject != "4242" || p.Email != "Octo@Example.com" || !p.EmailVerified || p.Name != "octo" {
		t.Fatalf("%+v %v", p, err)
	}

	u, _ := url.Parse(g.AuthURL("https://app/cb", "st", "ch"))

	q := u.Query()
	if u.Host != "github.com" || q.Get("state") != "st" || q.Get("code_challenge") != "ch" || q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "id" || !strings.Contains(q.Get("scope"), "user:email") {
		t.Fatalf("auth url: %s", u)
	}
}

func TestGitHubUnverifiedPrimaryAddressIsReportedAsSuch(t *testing.T) {
	mux := http.NewServeMux()
	fakeToken(t, mux, "/token", wantForm, `{"access_token":"t"}`, 200)
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"id":1,"login":"x"}`)) })
	mux.HandleFunc("/user/emails", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"email":"a@example.com","primary":true,"verified":false},{"email":"b@example.com","primary":false,"verified":true}]`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	g := oauth.NewGitHub(oauth.Config{ClientID: "id", ClientSecret: "secret"})
	g.TokenEndpoint, g.APIBase = srv.URL+"/token", srv.URL

	p, err := g.Exchange(context.Background(), "the-code", "the-verifier", "https://app/cb")
	if err != nil || p.EmailVerified || p.Email != "a@example.com" {
		t.Fatalf("a verified secondary address must not stand in for the primary: %+v %v", p, err)
	}
}

func TestGoogle(t *testing.T) {
	for name, verified := range map[string]string{"bool": `true`, "string": `"true"`} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			fakeToken(t, mux, "/token", wantForm, `{"access_token":"ya29","id_token":"x"}`, 200)
			mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer ya29" {
					t.Errorf("userinfo: %v", r.Header)
				}
				_, _ = w.Write([]byte(`{"sub":"1099","email":"me@example.com","email_verified":` + verified + `,"name":"Me"}`))
			})

			srv := httptest.NewServer(mux)
			defer srv.Close()
			g := oauth.NewGoogle(oauth.Config{ClientID: "id", ClientSecret: "secret"})
			g.TokenEndpoint, g.UserinfoEndpoint = srv.URL+"/token", srv.URL+"/userinfo"

			p, err := g.Exchange(context.Background(), "the-code", "the-verifier", "https://app/cb")
			if err != nil || p != (oauth.Profile{Subject: "1099", Email: "me@example.com", EmailVerified: true, Name: "Me"}) {
				t.Fatalf("%+v %v", p, err)
			}
		})
	}
}

func TestErrorsNeverEchoTheProvidersBody(t *testing.T) {
	secret := "SECRET-BODY-TEXT"
	for name, tc := range map[string]struct {
		body   string
		status int
	}{
		"github-style refusal": {`{"error":"bad_verification_code","error_description":"` + secret + `"}`, 200},
		"google-style refusal": {`{"error":"invalid_grant","error_description":"` + secret + `"}`, 400},
		"server error":         {secret, 500},
		"no token":             {`{"token_type":"bearer"}`, 200},
	} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})

			srv := httptest.NewServer(mux)
			defer srv.Close()
			g := oauth.NewGoogle(oauth.Config{ClientID: "id", ClientSecret: "secret"})
			g.TokenEndpoint = srv.URL + "/token"

			_, err := g.Exchange(context.Background(), "c", "v", "r")
			if err == nil || strings.Contains(err.Error(), secret) {
				t.Fatalf("error %v", err)
			}
		})
	}
}

func TestProfileEndpointFailureIsAnError(t *testing.T) {
	mux := http.NewServeMux()
	fakeToken(t, mux, "/token", wantForm, `{"access_token":"t"}`, 200)
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })

	srv := httptest.NewServer(mux)
	defer srv.Close()
	g := oauth.NewGoogle(oauth.Config{ClientID: "id", ClientSecret: "secret"})

	g.TokenEndpoint, g.UserinfoEndpoint = srv.URL+"/token", srv.URL+"/userinfo"
	if _, err := g.Exchange(context.Background(), "the-code", "the-verifier", "https://app/cb"); err == nil {
		t.Fatal("expected an error")
	}
}
