package client

import (
	"context"
)

// TOTPSetup is a new second factor, not yet in use: add it to an authenticator, then confirm it.
type TOTPSetup struct {
	Secret string `json:"secret"`
	URI    string `json:"otpauth_uri"`
}

// SetupTOTP makes a secret for MFA. It does nothing until ConfirmTOTP.
func (c *Client) SetupTOTP(ctx context.Context) (TOTPSetup, error) {
	var s TOTPSetup
	_, err := c.do(ctx, "POST", "/v1/mfa/totp/setup", nil, nil, &s)

	return s, err
}

type recoveryCodes struct {
	Codes []string `json:"recovery_codes"`
}

// ConfirmTOTP turns MFA on with a code from the authenticator, and returns the recovery codes,
// which are shown only this once.
func (c *Client) ConfirmTOTP(ctx context.Context, code string) ([]string, error) {
	var r recoveryCodes
	_, err := c.do(ctx, "POST", "/v1/mfa/totp/confirm", map[string]string{"code": code}, nil, &r)

	return r.Codes, err
}

// DisableTOTP turns MFA off.
func (c *Client) DisableTOTP(ctx context.Context, password, code string) error {
	_, err := c.do(ctx, "POST", "/v1/mfa/totp/disable", map[string]string{"password": password, "code": code}, nil, nil)

	return err
}

// RegenerateRecoveryCodes replaces the recovery codes; the old ones stop working.
func (c *Client) RegenerateRecoveryCodes(ctx context.Context, code string) ([]string, error) {
	var r recoveryCodes
	_, err := c.do(ctx, "POST", "/v1/mfa/recovery-codes/regenerate", map[string]string{"code": code}, nil, &r)

	return r.Codes, err
}

// IPAllowlist is where an organization's tokens may be used from.
type IPAllowlist struct {
	// CIDRs is empty when any address is allowed.
	CIDRs []string `json:"cidrs"`
	// YourIP is the address the service sees for the request that asked.
	YourIP string `json:"your_ip"`
}

// GetIPAllowlist reads the organization's allowlist. Needs an owner or admin.
func (c *Client) GetIPAllowlist(ctx context.Context, orgID string) (IPAllowlist, error) {
	var l IPAllowlist
	_, err := c.do(ctx, "GET", "/v1/orgs/"+orgID+"/ip-allowlist", nil, nil, &l)

	return l, err
}

// SetIPAllowlist replaces it; none allows any address. It must include the caller's own.
func (c *Client) SetIPAllowlist(ctx context.Context, orgID string, cidrs []string) (IPAllowlist, error) {
	if cidrs == nil {
		cidrs = []string{}
	}
	var l IPAllowlist
	_, err := c.do(ctx, "PUT", "/v1/orgs/"+orgID+"/ip-allowlist", map[string]any{"cidrs": cidrs}, nil, &l)

	return l, err
}

// RotateKey starts replacing a database's internal key, without downtime. revokePrevious ends the
// old key as soon as the switch is done, for one that has leaked.
func (c *Client) RotateKey(ctx context.Context, dbID string, revokePrevious bool) error {
	_, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/rotate-key", map[string]bool{"revoke_previous": revokePrevious}, nil, nil)

	return err
}
