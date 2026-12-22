package client

import (
	"context"
)

// OAuthProvider is an identity provider the service lets people sign in with.
type OAuthProvider struct {
	ID   string `json:"id"` // "github" or "google"
	Name string `json:"name"`
}

// OAuthProviders lists the providers the service offers. Empty if none is configured. It needs no token.
func (c *Client) OAuthProviders(ctx context.Context) ([]OAuthProvider, error) {
	var l struct {
		Items []OAuthProvider `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/oauth/providers", nil, nil, &l)

	return l.Items, err
}

// ExchangeOAuthCode trades the one-time code from a provider sign-in (the sso= value of the
// address the browser was sent back to) for a session. mfaCode is needed when the account has
// multi-factor authentication: without it the error has type .../mfa-required and the code stays usable.
func (c *Client) ExchangeOAuthCode(ctx context.Context, code, mfaCode string) (AuthResult, error) {
	body := map[string]string{"code": code}
	if mfaCode != "" {
		body["mfa_code"] = mfaCode
	}
	var r AuthResult
	_, err := c.do(ctx, "POST", "/v1/oauth/exchange", body, nil, &r)

	return r, err
}

// Identity is a provider account linked to the signed-in user.
type Identity struct {
	Provider  string `json:"provider"`
	Email     string `json:"email"`
	CreatedAt string `json:"create_time"`
}

func (c *Client) ListIdentities(ctx context.Context) ([]Identity, error) {
	var l struct {
		Items []Identity `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/oauth/identities", nil, nil, &l)

	return l.Items, err
}

// UnlinkOAuthProvider fails with 409 if it is the user's only way to sign in.
func (c *Client) UnlinkOAuthProvider(ctx context.Context, provider string) error {
	_, err := c.do(ctx, "DELETE", "/v1/oauth/"+provider+"/link", nil, nil, nil)
	return err
}

// OrgSSO is an organization's own sign-in provider. The client secret is never returned.
type OrgSSO struct {
	Configured  bool   `json:"configured"`
	Required    bool   `json:"required"`
	Issuer      string `json:"issuer"`
	ClientID    string `json:"client_id"`
	CallbackURL string `json:"callback_url"` // register this at the provider; empty if the service has no public address
	LoginURL    string `json:"login_url"`
	UpdateTime  string `json:"update_time"`
}

func (c *Client) GetOrgSSO(ctx context.Context, orgID string) (OrgSSO, error) {
	var s OrgSSO
	_, err := c.do(ctx, "GET", "/v1/orgs/"+orgID+"/sso", nil, nil, &s)

	return s, err
}

// SetOrgSSO connects the organization's OpenID Connect provider. The service checks the issuer's
// discovery document first. clientSecret may be empty to keep the one already stored, unless the
// issuer changes. Needs an admin.
func (c *Client) SetOrgSSO(ctx context.Context, orgID, issuer, clientID, clientSecret string) (OrgSSO, error) {
	body := map[string]string{"issuer": issuer, "client_id": clientID}
	if clientSecret != "" {
		body["client_secret"] = clientSecret
	}
	var s OrgSSO
	_, err := c.do(ctx, "PUT", "/v1/orgs/"+orgID+"/sso", body, nil, &s)

	return s, err
}

// DeleteOrgSSO removes the provider, which unlinks everyone and ends the requirement.
func (c *Client) DeleteOrgSSO(ctx context.Context, orgID string) error {
	_, err := c.do(ctx, "DELETE", "/v1/orgs/"+orgID+"/sso", nil, nil, nil)
	return err
}

// RequireSSO makes members and admins sign in with the provider (owners are exempt). The caller
// must have linked the provider themselves, which is done in the browser, on the account page.
func (c *Client) RequireSSO(ctx context.Context, orgID string, required bool) error {
	_, err := c.do(ctx, "PUT", "/v1/orgs/"+orgID+"/sso/requirement", map[string]bool{"required": required}, nil, nil)
	return err
}

// UnlinkSSO unlinks the caller's account from the organization's provider.
func (c *Client) UnlinkSSO(ctx context.Context, orgID string) error {
	_, err := c.do(ctx, "DELETE", "/v1/sso/"+orgID+"/link", nil, nil, nil)
	return err
}
