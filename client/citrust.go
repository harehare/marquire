package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// CITrust lets a GitHub repository's workflows get short-lived tokens without a stored secret.
type CITrust struct {
	ID          string     `json:"id,omitempty"`
	Repository  string     `json:"repository"`
	Ref         string     `json:"ref,omitempty"`
	Environment string     `json:"environment,omitempty"`
	Scopes      []string   `json:"scopes"`
	DatabaseIDs []string   `json:"database_ids"`
	LastUsed    *time.Time `json:"last_used_time,omitempty"`
}

// CreateCITrust makes a trust of the signed-in member.
func (c *Client) CreateCITrust(ctx context.Context, t CITrust) (CITrust, error) {
	t.ID, t.LastUsed = "", nil

	var out CITrust
	_, err := c.do(ctx, "POST", "/v1/ci-trusts", t, nil, &out)

	return out, err
}

// ListCITrusts lists the caller's trusts; all the organization's for an org:admin.
func (c *Client) ListCITrusts(ctx context.Context) ([]CITrust, error) {
	var out struct {
		Items []CITrust `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/ci-trusts", nil, nil, &out)

	return out.Items, err
}

// DeleteCITrust removes a trust and revokes the tokens issued under it.
func (c *Client) DeleteCITrust(ctx context.Context, id string) error {
	_, err := c.do(ctx, "DELETE", "/v1/ci-trusts/"+url.PathEscape(id), nil, nil, nil)
	return err
}

// ExchangeGitHubToken trades a GitHub Actions identity token for an access token of the trust,
// which lasts an hour. It needs no token of its own.
func (c *Client) ExchangeGitHubToken(ctx context.Context, trustID, idToken string) (string, error) {
	var out struct {
		Secret string `json:"secret"`
	}
	if _, err := c.do(ctx, "POST", "/v1/auth/github-actions", map[string]string{"trust_id": trustID, "id_token": idToken}, nil, &out); err != nil {
		return "", err
	}

	return out.Secret, nil
}

// GitHubIDToken asks the GitHub Actions runner for an identity token for audience, which is the
// service's address. requestURL and requestToken are what the runner puts in
// ACTIONS_ID_TOKEN_REQUEST_URL and ACTIONS_ID_TOKEN_REQUEST_TOKEN for a job with
// `permissions: id-token: write`.
func GitHubIDToken(ctx context.Context, requestURL, requestToken, audience string) (string, error) {
	u, err := url.Parse(requestURL)
	if err != nil {
		return "", errors.New("the runner's token address cannot be read")
	}
	q := u.Query()
	q.Set("audience", strings.TrimRight(audience, "/"))
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+requestToken)

	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return "", fmt.Errorf("asking the runner for an identity token: %w", err)
	}
	defer res.Body.Close()

	var out struct {
		Value string `json:"value"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out) != nil || out.Value == "" {
		return "", fmt.Errorf("the runner gave no identity token (HTTP %d)", res.StatusCode)
	}

	return out.Value, nil
}
