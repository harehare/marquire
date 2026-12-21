package oauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Endpoints are the three addresses of an OpenID Connect provider that signing in uses.
type Endpoints struct {
	Auth, Token, Userinfo string
}

// Discover reads the provider's discovery document (RFC 8414 / OpenID Connect Discovery) and
// returns its endpoints. The document must name the issuer it was fetched for, and every
// endpoint must pass check, which is where the caller refuses addresses it will not connect to.
// hc is the client to fetch with; it should be one that cannot reach internal addresses.
func Discover(ctx context.Context, hc *http.Client, issuer string, check func(string) error) (Endpoints, error) {
	issuer = strings.TrimRight(issuer, "/")

	if err := check(issuer); err != nil {
		return Endpoints{}, fmt.Errorf("the issuer: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return Endpoints{}, errors.New("the issuer is not a usable address")
	}
	req.Header.Set("Accept", "application/json")

	var doc struct {
		Issuer   string `json:"issuer"`
		Auth     string `json:"authorization_endpoint"`
		Token    string `json:"token_endpoint"`
		Userinfo string `json:"userinfo_endpoint"`
	}
	if err := getJSON(hc, req, &doc); err != nil {
		return Endpoints{}, err
	}

	if strings.TrimRight(doc.Issuer, "/") != issuer {
		return Endpoints{}, errors.New("the discovery document names a different issuer than the one asked for")
	}

	for name, u := range map[string]string{"authorization_endpoint": doc.Auth, "token_endpoint": doc.Token, "userinfo_endpoint": doc.Userinfo} {
		if u == "" {
			return Endpoints{}, fmt.Errorf("the discovery document has no %s", name)
		}

		if err := check(u); err != nil {
			return Endpoints{}, fmt.Errorf("%s: %w", name, err)
		}
	}

	return Endpoints{Auth: doc.Auth, Token: doc.Token, Userinfo: doc.Userinfo}, nil
}

// OIDC signs people in with one organization's OpenID Connect provider. As with Google, the
// profile comes from the userinfo endpoint with the access token that the token endpoint just
// handed over TLS, so the ID token's signature need not be checked.
type OIDC struct {
	Config
	// Key identifies the provider in this service: "oidc:" and the organization's ID.
	Key string
	Endpoints
}

func (o *OIDC) ID() string   { return o.Key }
func (o *OIDC) Name() string { return "Single sign-on" }

func (o *OIDC) AuthURL(redirectURI, state, challenge string) string {
	sep := "?"
	if strings.Contains(o.Auth, "?") {
		sep = "&"
	}

	return o.Auth + sep + url.Values{
		"client_id": {o.ClientID}, "redirect_uri": {redirectURI}, "state": {state}, "scope": {"openid email profile"},
		"response_type": {"code"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}.Encode()
}

func (o *OIDC) Exchange(ctx context.Context, code, verifier, redirectURI string) (Profile, error) {
	tok, err := exchangeCode(ctx, o.Config, o.Token, code, verifier, redirectURI)
	if err != nil {
		return Profile{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.Userinfo, nil)
	if err != nil {
		return Profile{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)

	var u struct {
		Sub           string   `json:"sub"`
		Email         string   `json:"email"`
		EmailVerified flexBool `json:"email_verified"`
		Name          string   `json:"name"`
	}
	if err := getJSON(o.client(), req, &u); err != nil {
		return Profile{}, err
	}

	if u.Sub == "" {
		return Profile{}, errors.New("oauth: the provider sent no subject")
	}

	return Profile{Subject: u.Sub, Email: u.Email, EmailVerified: bool(u.EmailVerified), Name: u.Name}, nil
}
