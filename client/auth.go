package client

import (
	"context"
	"net/url"
)

type User struct {
	ID            string `json:"id"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
}

type Me struct {
	User       User   `json:"user"`
	Org        Org    `json:"org"`
	Role       string `json:"role"`
	MFAEnabled bool   `json:"mfa_enabled"`
}

type AuthResult struct {
	User  User         `json:"user"`
	Org   Org          `json:"org"`
	Token TokenCreated `json:"token"`
}

// Secret is the bearer token to use with New.
func (a AuthResult) Secret() string { return a.Token.Secret }

type Token struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Prefix    string   `json:"prefix"`
	Scopes    []string `json:"scopes"`
	ExpiresAt string   `json:"expire_time,omitempty"`
	// AllowedCIDRs are the addresses the token may be used from; empty means anywhere the
	// organization allows.
	AllowedCIDRs []string `json:"allowed_cidrs,omitempty"`
}

// TokenCreated is returned once, when a token is created: Secret is never shown again.
type TokenCreated struct {
	Token  Token  `json:"token"`
	Secret string `json:"secret"`
}

// Signup creates a user and an organization and returns an API token, which expires after 90 days.
func (c *Client) Signup(ctx context.Context, email, password, org string) (AuthResult, error) {
	var r AuthResult

	body := map[string]string{"email": email, "password": password}
	if org != "" {
		body["org_name"] = org
	}
	_, err := c.do(ctx, "POST", "/v1/signup", body, nil, &r)

	return r, err
}

// Login issues a token. mfa is empty unless the account has MFA; orgID is empty for the first organization.
func (c *Client) Login(ctx context.Context, email, password, mfa, orgID string) (AuthResult, error) {
	var r AuthResult

	body := map[string]string{"email": email, "password": password}
	if mfa != "" {
		body["mfa_code"] = mfa
	}

	if orgID != "" {
		body["org_id"] = orgID
	}
	_, err := c.do(ctx, "POST", "/v1/login", body, nil, &r)

	return r, err
}

// VerifyEmail confirms an address with the token from the verification mail.
func (c *Client) VerifyEmail(ctx context.Context, token string) error {
	_, err := c.do(ctx, "POST", "/v1/verify-email", map[string]string{"token": token}, nil, nil)
	return err
}

// ResendVerification mails the token that confirms the signed-in user's address again.
func (c *Client) ResendVerification(ctx context.Context) error {
	_, err := c.do(ctx, "POST", "/v1/verify-email/resend", nil, nil, nil)
	return err
}

// RequestPasswordReset mails a reset token. It succeeds whether or not the address has an account.
func (c *Client) RequestPasswordReset(ctx context.Context, email string) error {
	_, err := c.do(ctx, "POST", "/v1/password-reset", map[string]string{"email": email}, nil, nil)
	return err
}

// ConfirmPasswordReset sets a new password with the mailed token. mfa is needed only when the account has MFA.
// Every token of the user is revoked, so sign in again afterwards.
func (c *Client) ConfirmPasswordReset(ctx context.Context, token, newPassword, mfa string) error {
	body := map[string]string{"token": token, "new_password": newPassword}
	if mfa != "" {
		body["mfa_code"] = mfa
	}
	_, err := c.do(ctx, "POST", "/v1/password-reset/confirm", body, nil, nil)

	return err
}

// ChangePassword sets a new password. The caller's other tokens are revoked; this client's token stays valid.
func (c *Client) ChangePassword(ctx context.Context, current, newPassword string) error {
	_, err := c.do(ctx, "POST", "/v1/me/password", map[string]string{"current_password": current, "new_password": newPassword}, nil, nil)
	return err
}

func (c *Client) Me(ctx context.Context) (Me, error) {
	var m Me
	_, err := c.do(ctx, "GET", "/v1/me", nil, nil, &m)

	return m, err
}

func (c *Client) ListTokens(ctx context.Context) ([]Token, error) {
	var page struct {
		Items []Token `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/tokens?page_size=100", nil, nil, &page)

	return page.Items, err
}

// CreateToken scopes are db:read, db:write, db:admin and org:admin. databaseIDs may be empty.
func (c *Client) CreateToken(ctx context.Context, name string, scopes []string, expiresInDays int, databaseIDs []string) (TokenCreated, error) {
	return c.CreateTokenWith(ctx, TokenOptions{Name: name, Scopes: scopes, ExpiresInDays: expiresInDays, DatabaseIDs: databaseIDs})
}

// TokenOptions describe a token to create. Only Name and Scopes are required.
type TokenOptions struct {
	Name   string
	Scopes []string
	// ExpiresInDays is 0 for a token that does not expire.
	ExpiresInDays int
	// DatabaseIDs limits the token to these databases; empty means all of the organization's.
	DatabaseIDs []string
	// AllowedCIDRs limits the token to these addresses or CIDR ranges (at most 20), as well as the
	// organization's own list. Requests from any other address get 403.
	AllowedCIDRs []string
}

// CreateTokenWith is CreateToken with every option.
func (c *Client) CreateTokenWith(ctx context.Context, o TokenOptions) (TokenCreated, error) {
	body := map[string]any{"name": o.Name, "scopes": o.Scopes}
	if o.ExpiresInDays > 0 {
		body["expires_in_days"] = o.ExpiresInDays
	}

	if len(o.DatabaseIDs) > 0 {
		body["database_ids"] = o.DatabaseIDs
	}

	if len(o.AllowedCIDRs) > 0 {
		body["allowed_cidrs"] = o.AllowedCIDRs
	}
	var t TokenCreated
	_, err := c.do(ctx, "POST", "/v1/tokens", body, nil, &t)

	return t, err
}

// Session is a sign-in: a browser or tool that logged in to the account.
type Session struct {
	ID         string `json:"id"`
	OrgID      string `json:"org_id"`
	UserAgent  string `json:"user_agent"`
	IP         string `json:"ip"`
	LastUsedIP string `json:"last_used_ip"`
	CreatedAt  string `json:"create_time"`
	LastUsedAt string `json:"last_used_time,omitempty"`
	ExpiresAt  string `json:"expire_time,omitempty"`
	// Current is true for the session that made the request.
	Current bool `json:"current"`
}

// ListSessions returns the caller's signed-in sessions in every organization, newest first.
func (c *Client) ListSessions(ctx context.Context) ([]Session, error) {
	var l struct {
		Items []Session `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/sessions", nil, nil, &l)

	return l.Items, err
}

// RevokeSession signs one session out. Revoking the current session is a log out.
func (c *Client) RevokeSession(ctx context.Context, id string) error {
	_, err := c.do(ctx, "DELETE", "/v1/sessions/"+id, nil, nil, nil)
	return err
}

// RevokeOtherSessions signs out every session but the current one and says how many it ended.
// API tokens are not touched.
func (c *Client) RevokeOtherSessions(ctx context.Context) (int, error) {
	var r struct {
		Revoked int `json:"revoked"`
	}
	_, err := c.do(ctx, "POST", "/v1/sessions/revoke-others", nil, nil, &r)

	return r.Revoked, err
}

func (c *Client) RevokeToken(ctx context.Context, id string) error {
	_, err := c.do(ctx, "DELETE", "/v1/tokens/"+id, nil, nil, nil)
	return err
}

// DeleteAccount deletes the account for good. The client's token must be a session (from Login),
// code is needed only with MFA on, and password only if the account has one. Databases in an
// organization nobody else belongs to must be deleted first.
func (c *Client) DeleteAccount(ctx context.Context, email, password, code string) error {
	body := map[string]string{"confirm_email": email}
	if password != "" {
		body["password"] = password
	}

	if code != "" {
		body["code"] = code
	}
	_, err := c.do(ctx, "POST", "/v1/me/delete", body, nil, nil)

	return err
}

// RotateToken replaces one of the caller's tokens with a new one that may do the same and lasts as
// long. The old one stops working at once; the client keeps its own token even if that was it.
func (c *Client) RotateToken(ctx context.Context, id string) (TokenCreated, error) {
	var t TokenCreated
	_, err := c.do(ctx, "POST", "/v1/tokens/"+id+"/rotate", nil, nil, &t)

	return t, err
}

// OrgToken is a member's API token, as an administrator sees it.
type OrgToken struct {
	Token  Token  `json:"token"`
	UserID string `json:"user_id"`
	Email  string `json:"email"`
}

// ListOrgTokens returns the API tokens of every member. Needs org:admin.
func (c *Client) ListOrgTokens(ctx context.Context, orgID string) ([]OrgToken, error) {
	var all []OrgToken

	for next := ""; ; {
		q := url.Values{"page_size": {"100"}}
		if next != "" {
			q.Set("page_token", next)
		}

		var page struct {
			Items []OrgToken `json:"items"`
			Next  string     `json:"next_page_token"`
		}
		if _, err := c.do(ctx, "GET", "/v1/orgs/"+orgID+"/tokens?"+q.Encode(), nil, nil, &page); err != nil {
			return nil, err
		}

		all = append(all, page.Items...)
		if next = page.Next; next == "" {
			return all, nil
		}
	}
}

// RevokeOrgToken revokes a member's API token. Needs org:admin; an owner's token takes an owner.
func (c *Client) RevokeOrgToken(ctx context.Context, orgID, id string) error {
	_, err := c.do(ctx, "DELETE", "/v1/orgs/"+orgID+"/tokens/"+id, nil, nil, nil)
	return err
}
