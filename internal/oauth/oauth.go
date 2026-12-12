// Package oauth signs people in with an identity provider (GitHub, Google) using the OAuth 2.0
// authorization code flow with PKCE. It speaks only to the provider; accounts, sessions and
// the state that ties a callback to its start are the API's business.
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Profile is what a provider says about the person who signed in.
type Profile struct {
	// Subject is the provider's stable id for the person. The email address can change; this cannot.
	Subject string
	Email   string
	// EmailVerified is true only when the provider vouches that the person controls Email.
	EmailVerified bool
	Name          string
}

// Provider is one identity provider the service is configured for.
type Provider interface {
	// ID is the short name used in URLs: "github", "google".
	ID() string
	// Name is what a button says.
	Name() string
	// AuthURL is where to send the browser to sign in.
	AuthURL(redirectURI, state, challenge string) string
	// Exchange trades the code the provider sent back for the person's profile.
	Exchange(ctx context.Context, code, verifier, redirectURI string) (Profile, error)
}

// NewPKCE returns a code verifier and its S256 challenge (RFC 7636).
func NewPKCE() (verifier, challenge string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the system's randomness is gone; nothing safe can follow
	}
	verifier = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))

	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

// Config is the client registered with a provider.
type Config struct {
	ClientID, ClientSecret string
	// HTTP is used for every call to the provider. Default: a client with a 10 s timeout.
	HTTP *http.Client
}

func (c Config) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}

	return &http.Client{Timeout: 10 * time.Second}
}

const maxBody = 1 << 20

// getJSON sends req and decodes a JSON answer. The provider's body is never put in an error: it
// may hold a token or personal data.
func getJSON(hc *http.Client, req *http.Request, out any) error {
	res, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("oauth: %s: %w", req.URL.Host, errors.Unwrap(err))
	}
	defer res.Body.Close()

	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if err != nil {
		return fmt.Errorf("oauth: read %s: %w", req.URL.Host, err)
	}

	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("oauth: %s answered %d", req.URL.Host, res.StatusCode)
	}

	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("oauth: %s sent something that is not JSON", req.URL.Host)
	}

	return nil
}

// exchangeCode runs the token request shared by both providers and returns the access token.
func exchangeCode(ctx context.Context, c Config, tokenURL, code, verifier, redirectURI string) (string, error) {
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI},
		"client_id": {c.ClientID}, "client_secret": {c.ClientSecret}, "code_verifier": {verifier},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	var tok struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	// GitHub answers 200 with an error field; Google answers 400. Read both shapes.
	res, err := c.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("oauth: %s: %w", req.URL.Host, errors.Unwrap(err))
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, maxBody))

	_ = json.Unmarshal(b, &tok)
	switch {
	case tok.Error != "":
		return "", fmt.Errorf("oauth: %s refused the code: %s", req.URL.Host, tok.Error)
	case res.StatusCode != http.StatusOK:
		return "", fmt.Errorf("oauth: %s answered %d to the code", req.URL.Host, res.StatusCode)
	case tok.AccessToken == "":
		return "", fmt.Errorf("oauth: %s sent no access token", req.URL.Host)
	}

	return tok.AccessToken, nil
}

// GitHub signs in with a GitHub account. Its address is the primary one, and only when GitHub
// has verified it.
type GitHub struct {
	Config
	// Endpoints, overridable for tests and GitHub Enterprise.
	AuthEndpoint, TokenEndpoint, APIBase string
}

func NewGitHub(c Config) *GitHub {
	return &GitHub{Config: c, AuthEndpoint: "https://github.com/login/oauth/authorize", TokenEndpoint: "https://github.com/login/oauth/access_token", APIBase: "https://api.github.com"}
}

func (*GitHub) ID() string   { return "github" }
func (*GitHub) Name() string { return "GitHub" }

func (g *GitHub) AuthURL(redirectURI, state, challenge string) string {
	return g.AuthEndpoint + "?" + url.Values{
		"client_id": {g.ClientID}, "redirect_uri": {redirectURI}, "state": {state}, "scope": {"read:user user:email"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}.Encode()
}

func (g *GitHub) Exchange(ctx context.Context, code, verifier, redirectURI string) (Profile, error) {
	tok, err := exchangeCode(ctx, g.Config, g.TokenEndpoint, code, verifier, redirectURI)
	if err != nil {
		return Profile{}, err
	}
	get := func(path string, out any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.APIBase+path, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "marquire")

		return getJSON(g.client(), req, out)
	}

	var u struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := get("/user", &u); err != nil {
		return Profile{}, err
	}

	if u.ID == 0 {
		return Profile{}, errors.New("oauth: github sent no user id")
	}

	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := get("/user/emails", &emails); err != nil {
		return Profile{}, err
	}
	p := Profile{Subject: strconv.FormatInt(u.ID, 10), Name: cmpOr(u.Name, u.Login)}

	for _, e := range emails {
		if e.Primary {
			p.Email, p.EmailVerified = e.Email, e.Verified
		}
	}

	return p, nil
}

// Google signs in with a Google account (OpenID Connect). The profile comes from the userinfo
// endpoint with the access token, which was just handed to us over TLS by Google's token
// endpoint, so the ID token's signature need not be checked.
type Google struct {
	Config
	AuthEndpoint, TokenEndpoint, UserinfoEndpoint string
}

func NewGoogle(c Config) *Google {
	return &Google{Config: c, AuthEndpoint: "https://accounts.google.com/o/oauth2/v2/auth", TokenEndpoint: "https://oauth2.googleapis.com/token", UserinfoEndpoint: "https://openidconnect.googleapis.com/v1/userinfo"}
}

func (*Google) ID() string   { return "google" }
func (*Google) Name() string { return "Google" }

func (g *Google) AuthURL(redirectURI, state, challenge string) string {
	return g.AuthEndpoint + "?" + url.Values{
		"client_id": {g.ClientID}, "redirect_uri": {redirectURI}, "state": {state}, "scope": {"openid email profile"},
		"response_type": {"code"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}.Encode()
}

// flexBool reads true from true or "true": Google has sent both.
type flexBool bool

func (b *flexBool) UnmarshalJSON(d []byte) error {
	*b = flexBool(strings.Trim(string(d), `"`) == "true")
	return nil
}

func (g *Google) Exchange(ctx context.Context, code, verifier, redirectURI string) (Profile, error) {
	tok, err := exchangeCode(ctx, g.Config, g.TokenEndpoint, code, verifier, redirectURI)
	if err != nil {
		return Profile{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.UserinfoEndpoint, nil)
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
	if err := getJSON(g.client(), req, &u); err != nil {
		return Profile{}, err
	}

	if u.Sub == "" {
		return Profile{}, errors.New("oauth: google sent no subject")
	}

	return Profile{Subject: u.Sub, Email: u.Email, EmailVerified: bool(u.EmailVerified), Name: u.Name}, nil
}

func cmpOr(v, def string) string {
	if v == "" {
		return def
	}

	return v
}
