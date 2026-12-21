package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/harehare/marquire/internal/app"
)

// idp answers an OpenID Connect discovery request, which is all that connecting it needs.
func idp(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": srv.URL, "authorization_endpoint": srv.URL + "/a", "token_endpoint": srv.URL + "/t", "userinfo_endpoint": srv.URL + "/u"})
	}))
	t.Cleanup(srv.Close)

	return srv
}

func TestTheOrganizationsProviderIsManaged(t *testing.T) {
	startService(t, func(s *app.Settings) { s.WebhookAllowPrivate = true; s.PublicURL = "https://marquire.test" })
	p := idp(t)

	_, _, err := run(t, ssoCmd)
	wantErr(t, err, "usage: marquire sso")
	_, _, err = run(t, ssoCmd, "bogus")
	wantErr(t, err, "unknown sso command")

	out, _, err := run(t, ssoCmd, "show")
	if err != nil || !strings.Contains(out, "not configured") || !strings.Contains(out, "https://marquire.test/v1/sso/") {
		t.Fatalf("show before: %q %v", out, err)
	}

	// It needs the client ID, and a secret to start with.
	_, _, err = run(t, ssoCmd, "set", p.URL)
	wantErr(t, err, "usage: marquire sso set")
	t.Setenv("MARQUIRE_SSO_CLIENT_SECRET", "the-secret")
	_, _, err = run(t, ssoCmd, "set", "http://127.0.0.1:1", "-client-id", "marquire")
	wantErr(t, err)

	_, errOut, err := run(t, ssoCmd, "set", p.URL, "-client-id", "marquire")
	if err != nil || !strings.Contains(errOut, "/v1/sso/") || !strings.Contains(errOut, "/callback") {
		t.Fatalf("set: %q %v", errOut, err)
	}

	out, _, err = run(t, ssoCmd, "show")
	if err != nil || !strings.Contains(out, p.URL) || !strings.Contains(out, "marquire") || strings.Contains(out, "the-secret") || !strings.Contains(out, "required  false") {
		t.Fatalf("show: %q %v", out, err)
	}

	// The stored secret can stay when only the client ID changes.
	t.Setenv("MARQUIRE_SSO_CLIENT_SECRET", "")
	if _, _, err = run(t, ssoCmd, "set", p.URL, "-client-id", "marquire-2", "-keep-secret"); err != nil {
		t.Fatal(err)
	}

	// Requiring it needs the caller to have linked it, which is done in the browser.
	_, _, err = run(t, ssoCmd, "require")
	wantErr(t, err, "link the provider")
	_, _, err = run(t, ssoCmd, "unrequire")
	if err != nil {
		t.Fatal(err)
	}

	// Nothing is linked from here.
	_, _, err = run(t, ssoCmd, "unlink")
	wantErr(t, err)

	if _, _, err = run(t, ssoCmd, "rm"); err != nil {
		t.Fatal(err)
	}

	out, _, _ = run(t, ssoCmd, "show")
	if !strings.Contains(out, "not configured") {
		t.Fatalf("after rm: %q", out)
	}
	_, _, err = run(t, ssoCmd, "rm")
	wantErr(t, err)
}
