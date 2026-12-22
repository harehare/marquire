// Package client is a Go client for the Marquire API: the control plane (accounts, databases,
// tokens, backups) and the data path (SQL, mq and documents). The CLI is built on it.
//
//	c := client.New("https://marquire.example.com", token)
//	db, _ := c.CreateDatabase(ctx, "notes") // waits until it is ready
//	_ = c.PutDocument(ctx, db.ID, "a.md", "# Hello")
//	res, _ := c.SQL(ctx, db.ID, "SELECT path FROM documents")
package client

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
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

// Client talks to one Marquire service with one token. The zero timeouts are sensible defaults.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
	// PollInterval and Timeout bound the wait for an asynchronous operation.
	PollInterval time.Duration
	Timeout      time.Duration
	// UserAgent is sent with every request. A sign-in records it, so its owner can recognize
	// the session in their session list. Default: "marquire-go-client".
	UserAgent string
	// AllowPlaintext lets the token go over http to another host, for a network that is
	// trusted as it is.
	AllowPlaintext bool
}

// requestTimeout bounds a request that is not a transfer.
const requestTimeout = 60 * time.Second

func New(baseURL, token string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, HTTP: newHTTPClient()}
}

// Error is an RFC 9457 problem returned by the service.
type Error struct {
	Status int
	// Type identifies the kind of problem, such as "urn:marquire:problem:ip-not-allowed".
	Type       string
	Title      string
	Detail     string
	RetryAfter int
}

func (e *Error) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("%s (HTTP %d): %s", e.Title, e.Status, e.Detail)
	}

	return fmt.Sprintf("%s (HTTP %d)", e.Title, e.Status)
}

type User struct {
	ID            string `json:"id"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
}

type Org struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Plan string `json:"plan"`
	Role string `json:"role,omitempty"`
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

type Database struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	State       string         `json:"state"`
	MqdbVersion string         `json:"mqdb_version"`
	Config      DatabaseConfig `json:"config"`
	CreateTime  string         `json:"create_time"`
	// DeleteTime and PurgeTime are set on a deleted database: when it was deleted, and when it
	// is removed for good.
	DeleteTime string `json:"delete_time,omitempty"`
	PurgeTime  string `json:"purge_time,omitempty"`
	// Branch is set on a branch: the database it was copied from and when it is deleted.
	Branch *struct {
		DatabaseID string `json:"database_id"`
		ExpireTime string `json:"expire_time"`
		// FromTime is set when the branch was made from the database as it was at that time.
		FromTime string `json:"from_time,omitempty"`
	} `json:"branch,omitempty"`
}

// DatabaseConfig holds a database's settings. A nil field is not set: in a request, the service
// leaves it as it is.
type DatabaseConfig struct {
	TimeoutS     *int  `json:"timeout_s,omitempty"`
	RateLimitRPS *int  `json:"rate_limit_rps,omitempty"`
	AccessLog    *bool `json:"access_log,omitempty"`
	Replicated   *bool `json:"replicated,omitempty"`
	// IdleAfterS is the seconds without a query before the database scales to zero; 0 keeps it
	// running (a plan limits how many may). Nil leaves the service's default.
	IdleAfterS *int `json:"idle_after_s,omitempty"`
	// Protected refuses writes made directly to the database, and deleting it: it changes by
	// merging a branch. Turning it on or off needs db:admin.
	Protected *bool `json:"protected,omitempty"`
}

// DatabaseSpec describes a database to create. Only Name is required.
type DatabaseSpec struct {
	Name        string          `json:"name"`
	MqdbVersion string          `json:"mqdb_version,omitempty"`
	Config      *DatabaseConfig `json:"config,omitempty"`
}

// DatabasePatch is a change to a database. At least one field must be set.
type DatabasePatch struct {
	Name        string          `json:"name,omitempty"`
	MqdbVersion string          `json:"mqdb_version,omitempty"`
	Config      *DatabaseConfig `json:"config,omitempty"`
}

type Member struct {
	UserID     string `json:"user_id"`
	Email      string `json:"email"`
	Role       string `json:"role"`
	CreateTime string `json:"create_time"`
}

type Invitation struct {
	ID         string `json:"id"`
	OrgID      string `json:"org_id"`
	Email      string `json:"email"`
	Role       string `json:"role"`
	InvitedBy  string `json:"invited_by"`
	CreateTime string `json:"create_time"`
	ExpireTime string `json:"expire_time"`
}

// AuditEvent is one entry of an organization's audit log.
type AuditEvent struct {
	Seq    int64  `json:"seq"`
	Time   string `json:"time"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Target string `json:"target"`
	Detail string `json:"detail"`
}

// Webhook is an endpoint that receives events. Events: operation.succeeded, operation.failed,
// member.joined, webhook.test, or "*" for all.
type Webhook struct {
	ID          string   `json:"id"`
	OrgID       string   `json:"org_id"`
	URL         string   `json:"url"`
	Description string   `json:"description"`
	Events      []string `json:"events"`
	Enabled     bool     `json:"enabled"`
	CreateTime  string   `json:"create_time"`
}

// WebhookCreated carries the signing secret, which is never shown again.
type WebhookCreated struct {
	Webhook Webhook `json:"webhook"`
	Secret  string  `json:"secret"`
}

// WebhookDelivery is one event on its way to a webhook.
type WebhookDelivery struct {
	ID          string `json:"id"`
	EventID     string `json:"event_id"`
	EventType   string `json:"event_type"`
	State       string `json:"state"` // pending, succeeded, failed
	Attempts    int    `json:"attempts"`
	LastStatus  int    `json:"last_status"`
	LastError   string `json:"last_error"`
	CreateTime  string `json:"create_time"`
	DeliverTime string `json:"deliver_time"`
}

type Operation struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Target   string `json:"target"`
	Resource string `json:"resource"`
	State    string `json:"state"`
	Error    *struct {
		Detail string `json:"detail"`
	} `json:"error"`
}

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

type Backup struct {
	ID         string `json:"id"`
	DatabaseID string `json:"database_id"`
	Kind       string `json:"kind"`
	State      string `json:"state"`
	Bytes      int64  `json:"bytes"`
	CreateTime string `json:"create_time"`
}

func (c *Client) do(ctx context.Context, method, path string, body any, hdr map[string]string, out any) (http.Header, error) {
	var rd io.Reader
	raw := false

	switch b := body.(type) {
	case nil:
	case io.Reader: // sent as is; the caller sets Content-Type
		rd, raw = b, true
	default:
		j, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(j)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return nil, err
	}

	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	req.Header.Set("User-Agent", cmpOr(c.UserAgent, "marquire-go-client"))

	if body != nil && !raw {
		req.Header.Set("Content-Type", "application/json")
	}

	for k, v := range hdr {
		req.Header.Set(k, v)
	}

	// A raw body is an archive being sent, which may be large.
	res, err := c.send(req, raw)
	if err != nil {
		return nil, errors.New(strings.ReplaceAll(err.Error(), c.Token, "[redacted]"))
	}
	defer res.Body.Close()

	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if res.StatusCode >= 300 {
		e := &Error{Status: res.StatusCode, Title: http.StatusText(res.StatusCode)}

		var p struct {
			Type       string `json:"type"`
			Title      string `json:"title"`
			Detail     string `json:"detail"`
			RetryAfter int    `json:"retry_after_seconds"`
		}
		if json.Unmarshal(b, &p) == nil && p.Title != "" {
			e.Type, e.Title, e.Detail, e.RetryAfter = p.Type, p.Title, p.Detail, p.RetryAfter
		}

		return res.Header, e
	}

	if out != nil && len(b) > 0 {
		if raw, ok := out.(*json.RawMessage); ok {
			*raw = append((*raw)[:0], b...)
		} else if err := json.Unmarshal(b, out); err != nil {
			return res.Header, fmt.Errorf("decode response: %w", err)
		}
	}

	return res.Header, nil
}

func newKey() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)

	return hex.EncodeToString(b)
}

func idem() map[string]string { return map[string]string{"Idempotency-Key": newKey()} }

// Signup creates a user and an organization and returns a token.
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

func (c *Client) ListMembers(ctx context.Context, orgID string) ([]Member, error) {
	var page struct {
		Items []Member `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/orgs/"+orgID+"/members?page_size=100", nil, nil, &page)

	return page.Items, err
}

func (c *Client) RemoveMember(ctx context.Context, orgID, userID string) error {
	_, err := c.do(ctx, "DELETE", "/v1/orgs/"+orgID+"/members/"+userID, nil, nil, nil)
	return err
}

// Invite mails an invitation to join the organization. role is member, admin or owner.
// The invitee accepts with the token in the mail (AcceptInvitation).
func (c *Client) Invite(ctx context.Context, orgID, email, role string) (Invitation, error) {
	var inv Invitation
	_, err := c.do(ctx, "POST", "/v1/orgs/"+orgID+"/invitations", map[string]string{"email": email, "role": role}, nil, &inv)

	return inv, err
}

// ListInvitations returns the pending invitations of the organization.
func (c *Client) ListInvitations(ctx context.Context, orgID string) ([]Invitation, error) {
	var page struct {
		Items []Invitation `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/orgs/"+orgID+"/invitations?page_size=100", nil, nil, &page)

	return page.Items, err
}

func (c *Client) RevokeInvitation(ctx context.Context, orgID, invitationID string) error {
	_, err := c.do(ctx, "DELETE", "/v1/orgs/"+orgID+"/invitations/"+invitationID, nil, nil, nil)
	return err
}

// AcceptInvitation joins the organization of a mailed invitation. The caller's address must be
// verified and be the one invited.
func (c *Client) AcceptInvitation(ctx context.Context, token string) (Org, error) {
	var o Org
	_, err := c.do(ctx, "POST", "/v1/invitations/accept", map[string]string{"token": token}, nil, &o)

	return o, err
}

// AuditLog returns up to limit of the organization's newest audit events (default 50, at most
// 1000), newest first. A non-empty action keeps events whose action starts with it ("token.").
// It needs org:admin.
func (c *Client) AuditLog(ctx context.Context, orgID, action string, limit int) ([]AuditEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	var all []AuditEvent
	token := ""

	for len(all) < limit {
		q := url.Values{"page_size": {strconv.Itoa(min(limit-len(all), 100))}}
		if action != "" {
			q.Set("action", action)
		}

		if token != "" {
			q.Set("page_token", token)
		}

		var page struct {
			Items []AuditEvent `json:"items"`
			Next  string       `json:"next_page_token"`
		}
		if _, err := c.do(ctx, "GET", "/v1/orgs/"+orgID+"/audit-log?"+q.Encode(), nil, nil, &page); err != nil {
			return nil, err
		}

		all = append(all, page.Items...)
		if page.Next == "" {
			break
		}
		token = page.Next
	}

	return all, nil
}

// CreateWebhook registers an https endpoint. Deliveries are signed with the returned secret
// (Marquire-Signature: t=<unix>,v1=<hex HMAC-SHA256 of "<unix>.<body>">). It needs org:admin.
func (c *Client) CreateWebhook(ctx context.Context, orgID, url string, events []string, description string) (WebhookCreated, error) {
	var out WebhookCreated
	_, err := c.do(ctx, "POST", "/v1/orgs/"+orgID+"/webhooks", map[string]any{"url": url, "events": events, "description": description}, nil, &out)

	return out, err
}

func (c *Client) ListWebhooks(ctx context.Context, orgID string) ([]Webhook, error) {
	var page struct {
		Items []Webhook `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/orgs/"+orgID+"/webhooks?page_size=100", nil, nil, &page)

	return page.Items, err
}

// SetWebhookEnabled pauses or resumes a webhook.
func (c *Client) SetWebhookEnabled(ctx context.Context, orgID, id string, enabled bool) (Webhook, error) {
	var w Webhook
	_, err := c.do(ctx, "PATCH", "/v1/orgs/"+orgID+"/webhooks/"+id, map[string]any{"enabled": enabled}, nil, &w)

	return w, err
}

func (c *Client) DeleteWebhook(ctx context.Context, orgID, id string) error {
	_, err := c.do(ctx, "DELETE", "/v1/orgs/"+orgID+"/webhooks/"+id, nil, nil, nil)
	return err
}

// WebhookDeliveries returns the newest deliveries to a webhook (up to 100).
func (c *Client) WebhookDeliveries(ctx context.Context, orgID, id string) ([]WebhookDelivery, error) {
	var page struct {
		Items []WebhookDelivery `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/orgs/"+orgID+"/webhooks/"+id+"/deliveries?page_size=100", nil, nil, &page)

	return page.Items, err
}

// TestWebhook queues a webhook.test event; read WebhookDeliveries to see the result.
func (c *Client) TestWebhook(ctx context.Context, orgID, id string) (WebhookDelivery, error) {
	var d WebhookDelivery
	_, err := c.do(ctx, "POST", "/v1/orgs/"+orgID+"/webhooks/"+id+"/test", nil, nil, &d)

	return d, err
}

func (c *Client) Me(ctx context.Context) (Me, error) {
	var m Me
	_, err := c.do(ctx, "GET", "/v1/me", nil, nil, &m)

	return m, err
}

func (c *Client) ListDatabases(ctx context.Context) ([]Database, error) {
	return c.listDatabases(ctx, "")
}

func (c *Client) listDatabases(ctx context.Context, filter string) ([]Database, error) {
	var all []Database
	tok := ""

	for {
		var page struct {
			Items []Database `json:"items"`
			Next  string     `json:"next_page_token"`
		}

		q := "/v1/databases?page_size=100" + filter
		if tok != "" {
			q += "&page_token=" + url.QueryEscape(tok)
		}

		if _, err := c.do(ctx, "GET", q, nil, nil, &page); err != nil {
			return nil, err
		}

		all = append(all, page.Items...)
		if page.Next == "" {
			return all, nil
		}
		tok = page.Next
	}
}

func (c *Client) GetDatabase(ctx context.Context, id string) (Database, error) {
	var d Database
	_, err := c.do(ctx, "GET", "/v1/databases/"+id, nil, nil, &d)

	return d, err
}

// FindDatabase accepts an ID or a name.
func (c *Client) FindDatabase(ctx context.Context, idOrName string) (Database, error) {
	if d, err := c.GetDatabase(ctx, idOrName); err == nil {
		return d, nil
	}

	dbs, err := c.ListDatabases(ctx)
	if err != nil {
		return Database{}, err
	}

	for _, d := range dbs {
		if d.Name == idOrName {
			return d, nil
		}
	}

	return Database{}, &Error{Status: 404, Title: "Not Found", Detail: "no database " + idOrName}
}

// CreateDatabase creates a database and waits until it is active.
func (c *Client) CreateDatabase(ctx context.Context, name string) (Database, error) {
	return c.CreateDatabaseWith(ctx, DatabaseSpec{Name: name})
}

// CreateDatabaseWith is CreateDatabase with settings. If the service accepted the request but the
// database did not become ready, the error comes with a Database that holds its ID and name.
func (c *Client) CreateDatabaseWith(ctx context.Context, spec DatabaseSpec) (Database, error) {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases", spec, idem(), &op); err != nil {
		return Database{}, err
	}
	accepted := Database{ID: strings.TrimPrefix(op.Resource, "databases/"), Name: spec.Name}

	if err := c.Wait(ctx, op.ID); err != nil {
		return accepted, err
	}

	d, err := c.GetDatabase(ctx, accepted.ID)
	if err != nil {
		return accepted, err
	}

	return d, nil
}

// UpdateDatabase changes a database and waits until the change is applied. It overwrites
// whatever the database's current version is.
func (c *Client) UpdateDatabase(ctx context.Context, id string, patch DatabasePatch) (Database, error) {
	h, err := c.do(ctx, "GET", "/v1/databases/"+id, nil, nil, nil)
	if err != nil {
		return Database{}, err
	}

	var op Operation
	if _, err := c.do(ctx, "PATCH", "/v1/databases/"+id, patch, map[string]string{"If-Match": h.Get("ETag"), "Idempotency-Key": newKey()}, &op); err != nil {
		return Database{}, err
	}

	if err := c.Wait(ctx, op.ID); err != nil {
		return Database{}, err
	}

	return c.GetDatabase(ctx, id)
}

// DeleteDatabase deletes a database and waits until it is gone from the list. Where the service
// keeps deleted databases for a while, UndeleteDatabase brings it back.
func (c *Client) DeleteDatabase(ctx context.Context, id string) error {
	return c.deleteDatabase(ctx, id, "")
}

// DeleteDatabaseNow deletes a database, its data and backups for good.
func (c *Client) DeleteDatabaseNow(ctx context.Context, id string) error {
	return c.deleteDatabase(ctx, id, "?purge=true")
}

// ListDeletedDatabases lists the databases that were deleted and can still be brought back.
func (c *Client) ListDeletedDatabases(ctx context.Context) ([]Database, error) {
	return c.listDatabases(ctx, "&deleted=true")
}

// UndeleteDatabase brings a deleted database back. A name other than "" renames it, for when
// another database has taken its old one.
func (c *Client) UndeleteDatabase(ctx context.Context, id, name string) (Database, error) {
	body := map[string]string{}
	if name != "" {
		body["name"] = name
	}

	var d Database
	_, err := c.do(ctx, "POST", "/v1/databases/"+id+"/undelete", body, nil, &d)

	return d, err
}

// PurgeDatabase removes a deleted database for good and waits until it is done.
func (c *Client) PurgeDatabase(ctx context.Context, id string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+id+"/purge", nil, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

func (c *Client) deleteDatabase(ctx context.Context, id, query string) error {
	h, err := c.do(ctx, "GET", "/v1/databases/"+id, nil, nil, nil)
	if err != nil {
		return err
	}

	var op Operation
	if _, err := c.do(ctx, "DELETE", "/v1/databases/"+id+query, nil, map[string]string{"If-Match": h.Get("ETag"), "Idempotency-Key": newKey()}, &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// Wait polls an operation until it succeeds, and returns an error if it fails or is cancelled.
func (c *Client) Wait(ctx context.Context, opID string) error {
	poll, timeout := c.PollInterval, c.Timeout
	if poll == 0 {
		poll = 500 * time.Millisecond
	}

	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	deadline := time.Now().Add(timeout)

	for {
		var op Operation
		if _, err := c.do(ctx, "GET", "/v1/operations/"+opID, nil, nil, &op); err != nil {
			return err
		}

		switch op.State {
		case "succeeded":
			return nil
		case "failed", "cancelled":
			if op.Error != nil {
				return fmt.Errorf("operation %s: %s", op.State, op.Error.Detail)
			}

			return fmt.Errorf("operation %s", op.State)
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("operation %s did not finish within %s", opID, timeout)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// retryable says whether a data request can be sent again after a wait: the database is starting
// (503), or the service had no room for it (429). Neither ran it.
func retryable(status int) bool {
	return status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests
}

// SQL runs a query and returns the response body as is. A cold start (503) and a rate limit (429)
// are retried.
func (c *Client) SQL(ctx context.Context, dbID, query string) (json.RawMessage, error) {
	return c.data(ctx, dbID, "sql", map[string]string{"query": query})
}

// Statement is SQL with the values for its $1, $2, ...
type Statement struct {
	Query  string `json:"query"`
	Params []any  `json:"params,omitempty"`
}

// SQLParams runs a query whose $1, $2, ... stand for params, so values need no quoting. Needs a
// database on mq-db 0.5 or later.
func (c *Client) SQLParams(ctx context.Context, dbID, query string, params ...any) (json.RawMessage, error) {
	return c.data(ctx, dbID, "sql", Statement{Query: query, Params: params})
}

// Transaction runs up to 50 statements that take effect together or not at all. Each counts as a
// query for the monthly allowance. Needs a database on mq-db 0.5 or later.
func (c *Client) Transaction(ctx context.Context, dbID string, statements ...Statement) (json.RawMessage, error) {
	return c.data(ctx, dbID, "sql/transaction", map[string]any{"statements": statements})
}

// BatchResult is the answer to one statement of SQLBatch.
type BatchResult struct {
	// Status is what the database answered (200 for a statement that worked).
	Status int `json:"status"`
	// Body is its answer: JSON as it came, or a JSON string for text.
	Body json.RawMessage `json:"body"`
}

// BatchAnswer is what SQLBatch returns.
type BatchAnswer struct {
	// Results has an entry for each statement that was run, in order.
	Results []BatchResult `json:"results"`
	// Completed is how many succeeded.
	Completed int `json:"completed"`
	// Stopped says why fewer ran than were sent: "error" (a statement failed), "quota" (the monthly
	// allowance ran out). Empty if every statement ran.
	Stopped string `json:"stopped,omitempty"`
}

// SQLBatch runs up to 50 statements in one request, in order. It is not a transaction: the
// statements that worked before a failure stay done. A failed statement ends the batch unless
// continueOnError is set. Each statement counts as a query for the monthly allowance.
func (c *Client) SQLBatch(ctx context.Context, dbID string, queries []string, continueOnError bool) (BatchAnswer, error) {
	body := map[string]any{"queries": queries}
	if continueOnError {
		body["continue_on_error"] = true
	}

	raw, err := c.data(ctx, dbID, "sql/batch", body)
	if err != nil {
		return BatchAnswer{}, err
	}

	var out BatchAnswer
	if err := json.Unmarshal(raw, &out); err != nil {
		return BatchAnswer{}, err
	}

	return out, nil
}

func (c *Client) data(ctx context.Context, dbID, kind string, body any) (json.RawMessage, error) {
	var out json.RawMessage

	var err error
	for i := 0; i < 6; i++ {
		_, err = c.do(ctx, "POST", "/v1/databases/"+dbID+"/"+kind, body, nil, &out)

		var e *Error
		if !errors.As(err, &e) || !retryable(e.Status) {
			return out, err
		}

		wait := time.Duration(max(e.RetryAfter, 1)) * time.Second
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}

	return out, err
}

// PutDocument creates or replaces a document.
func (c *Client) PutDocument(ctx context.Context, dbID, path, content string) error {
	var err error
	for i := 0; i < 6; i++ {
		_, err = c.do(ctx, "PUT", "/v1/databases/"+dbID+"/documents", map[string]string{"path": path, "content": content}, nil, nil)

		var e *Error
		if !errors.As(err, &e) || !retryable(e.Status) {
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(max(e.RetryAfter, 1)) * time.Second):
		}
	}

	return err
}

// ImportOptions shape an import. Strip drops that many leading directories from every path (the
// folder a repository archive wraps everything in); Prefix is put in front of every path.
type ImportOptions struct {
	Strip  int
	Prefix string
}

// ImportIssue is a file that was not imported, and why.
type ImportIssue struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ImportResult says what an import did. Skipped files were refused before upload (unsafe path,
// too large, not UTF-8); failed files were refused by the database. The lists are cut at 100
// entries, the counts are complete.
type ImportResult struct {
	Imported     int           `json:"imported"`
	Ignored      int           `json:"ignored"`
	Skipped      []ImportIssue `json:"skipped"`
	Failed       []ImportIssue `json:"failed"`
	SkippedCount int           `json:"skipped_count"`
	FailedCount  int           `json:"failed_count"`
	// Truncated means the import stopped at the service's limit (5000 files or 128 MiB unpacked).
	Truncated bool `json:"truncated"`
}

// Import uploads a zip or tar.gz archive (up to 32 MiB) and puts every Markdown file in it into
// the database as a document, keeping its path. One bad file does not stop the others.
func (c *Client) Import(ctx context.Context, dbID string, archive io.Reader, opt ImportOptions) (ImportResult, error) {
	q := url.Values{}
	if opt.Strip > 0 {
		q.Set("strip", strconv.Itoa(opt.Strip))
	}

	if opt.Prefix != "" {
		q.Set("prefix", opt.Prefix)
	}

	path := "/v1/databases/" + dbID + "/import"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var res ImportResult
	_, err := c.do(ctx, "POST", path, archive, map[string]string{"Content-Type": "application/gzip"}, &res)

	return res, err
}

// File is a document to import.
type File struct {
	Path    string
	Content []byte
}

// ImportFiles packs files into a tar.gz and imports them with one request. Keep a batch under
// about 4000 files and 24 MiB; ImportFilesBatched does that for you.
func (c *Client) ImportFiles(ctx context.Context, dbID string, files []File) (ImportResult, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)

	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.Path, Typeflag: tar.TypeReg, Size: int64(len(f.Content)), Mode: 0o644}); err != nil {
			return ImportResult{}, err
		}

		if _, err := tw.Write(f.Content); err != nil {
			return ImportResult{}, err
		}
	}

	if err := tw.Close(); err != nil {
		return ImportResult{}, err
	}

	if err := gz.Close(); err != nil {
		return ImportResult{}, err
	}

	return c.Import(ctx, dbID, &buf, ImportOptions{})
}

// ImportFilesBatched imports any number of files in as many requests as needed and adds the
// results up. progress, if not nil, is called after each batch with the files done so far.
func (c *Client) ImportFilesBatched(ctx context.Context, dbID string, next func() (File, bool, error), progress func(done int)) (ImportResult, error) {
	const maxFiles, maxBytes = 1000, 16 << 20
	var total ImportResult
	var batch []File
	size, done := 0, 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}

		r, err := c.ImportFiles(ctx, dbID, batch)
		if err != nil {
			return err
		}
		total.Imported += r.Imported
		total.Ignored += r.Ignored
		total.SkippedCount += r.SkippedCount
		total.FailedCount += r.FailedCount
		total.Skipped = append(total.Skipped, r.Skipped...)
		total.Failed = append(total.Failed, r.Failed...)
		total.Truncated = total.Truncated || r.Truncated
		done += len(batch)
		batch, size = nil, 0

		if progress != nil {
			progress(done)
		}

		return nil
	}

	for {
		f, ok, err := next()
		if err != nil {
			return total, err
		}

		if !ok {
			return total, flush()
		}

		if len(batch) >= maxFiles || size+len(f.Content) > maxBytes {
			if err := flush(); err != nil {
				return total, err
			}
		}
		batch, size = append(batch, f), size+len(f.Content)
	}
}

// sqlString quotes s as a SQL string literal.
func sqlString(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// likePrefix is a LIKE pattern that matches paths starting with prefix, whatever characters it holds.
func likePrefix(prefix string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return sqlString(r.Replace(prefix) + "%")
}

// DocumentInfo describes one document.
type DocumentInfo struct {
	Path  string `json:"path"`
	Title string `json:"title"`
	Tags  string `json:"tags"`
}

// ListDocuments returns documents whose path starts with prefix (empty for all), ordered by path.
// limit is capped at 1000 and defaults to 100; after, if not empty, returns only paths after it,
// which is how to page through more.
func (c *Client) ListDocuments(ctx context.Context, dbID, prefix, after string, limit int) ([]DocumentInfo, error) {
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000)

	q := "SELECT path, title, tags FROM documents WHERE path LIKE " + likePrefix(prefix) + ` ESCAPE '\'`
	if after != "" {
		q += " AND path > " + sqlString(after)
	}
	q += " ORDER BY path LIMIT " + strconv.Itoa(limit)

	raw, err := c.SQL(ctx, dbID, q)
	if err != nil {
		return nil, err
	}
	var out []DocumentInfo

	return out, json.Unmarshal(raw, &out)
}

// SearchHit is a block that matched a full-text search.
type SearchHit struct {
	Path      string `json:"path"`
	BlockType string `json:"block_type"`
	Content   string `json:"content"`
}

// Search finds blocks that match a full-text query, ordered by document path. limit is capped at 1000 and defaults to 20.
func (c *Client) Search(ctx context.Context, dbID, query string, limit int) ([]SearchHit, error) {
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 1000)

	raw, err := c.SQL(ctx, dbID, "SELECT d.path AS path, b.block_type AS block_type, b.content AS content FROM blocks b JOIN documents d ON d.id = b.document_id WHERE match(b.content, "+sqlString(query)+") ORDER BY d.path, b.pre LIMIT "+strconv.Itoa(limit))
	if err != nil {
		return nil, err
	}
	var out []SearchHit

	return out, json.Unmarshal(raw, &out)
}

// ReadDocument returns a document as Markdown, rebuilt by mq-db from its blocks: inline markup
// such as emphasis and links is not stored, so it is not restored. found is false if the path
// does not exist.
func (c *Client) ReadDocument(ctx context.Context, dbID, path string) (text string, found bool, err error) {
	raw, err := c.SQL(ctx, dbID, "SELECT id FROM documents WHERE path = "+sqlString(path))
	if err != nil {
		return "", false, err
	}

	var docs []struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &docs); err != nil || len(docs) == 0 {
		return "", false, err
	}

	// export_markdown takes one id; the path check covers a change since the lookup.
	raw, err = c.SQL(ctx, dbID, "SELECT markdown FROM export_markdown("+strconv.FormatInt(docs[0].ID, 10)+") WHERE path = "+sqlString(path))
	if err != nil {
		return "", false, err
	}

	var rows []struct {
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
		return "", false, err
	}

	return rows[0].Markdown, true, nil
}

func (c *Client) DeleteDocument(ctx context.Context, dbID, path string) error {
	_, err := c.do(ctx, "DELETE", "/v1/databases/"+dbID+"/documents?path="+url.QueryEscape(path), nil, nil, nil)
	return err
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

func cmpOr(v, def string) string {
	if v == "" {
		return def
	}

	return v
}

func (c *Client) RevokeToken(ctx context.Context, id string) error {
	_, err := c.do(ctx, "DELETE", "/v1/tokens/"+id, nil, nil, nil)
	return err
}

func (c *Client) ListBackups(ctx context.Context, dbID string) ([]Backup, error) {
	var page struct {
		Items []Backup `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/databases/"+dbID+"/backups?page_size=100", nil, nil, &page)

	return page.Items, err
}

// CreateBackup takes a manual backup and waits for it.
func (c *Client) CreateBackup(ctx context.Context, dbID string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/backups", nil, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// Restore creates a new database from a backup and waits for it. The source is not changed.
func (c *Client) Restore(ctx context.Context, dbID, backupID, newName string) (Database, error) {
	var op Operation

	body := map[string]string{"backup_id": backupID, "name": newName}
	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/restore", body, idem(), &op); err != nil {
		return Database{}, err
	}

	if err := c.Wait(ctx, op.ID); err != nil {
		return Database{}, err
	}

	return c.GetDatabase(ctx, strings.TrimPrefix(op.Resource, "databases/"))
}

// Branch copies a database into a new one that is deleted after ttl (zero: the service's default,
// 7 days) and waits for it. The source is not changed.
func (c *Client) Branch(ctx context.Context, dbID, newName string, ttl time.Duration) (Database, error) {
	return c.BranchAt(ctx, dbID, newName, ttl, time.Time{})
}

// BranchAt is Branch from the database as it was at a time: it is made from the newest backup
// taken at or before it, replayed to it. A zero time is now. A time before the database's oldest
// backup, or in the future, is refused.
func (c *Client) BranchAt(ctx context.Context, dbID, newName string, ttl time.Duration, from time.Time) (Database, error) {
	var op Operation

	body := map[string]any{"name": newName}
	if ttl > 0 {
		body["ttl_seconds"] = int(ttl / time.Second)
	}

	if !from.IsZero() {
		body["from_time"] = from.UTC().Format(time.RFC3339Nano)
	}

	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/branches", body, idem(), &op); err != nil {
		return Database{}, err
	}

	if err := c.Wait(ctx, op.ID); err != nil {
		return Database{}, err
	}

	return c.GetDatabase(ctx, strings.TrimPrefix(op.Resource, "databases/"))
}

// Compact reclaims the dead space in a database's store and waits for it to finish. The database
// is stopped while it runs (queries get 503 with Retry-After) and starts again with the next
// query. It takes a new backup, which counts against the backups of the database.
func (c *Client) Compact(ctx context.Context, dbID string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/compact", nil, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// Detach makes a branch that shares its source's pages a database of its own, and waits. The
// branch is stopped meanwhile, like a compaction (queries get 503 with a retry hint), and from
// then on it does not expire.
func (c *Client) Detach(ctx context.Context, dbID string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/detach", nil, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// Merge publishes a branch made at once (one that shares its source's pages) on the database it
// was made from, by document path, and waits for it. Both are stopped while it runs. If the same
// document was changed differently on both sides the error lists the paths and nothing is merged.
// The branch keeps its changes; Reset takes it back to its source.
func (c *Client) Merge(ctx context.Context, branchID string) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+branchID+"/merge", nil, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// Reset throws away a branch's changes and waits: it goes back to its source as it is now, or with
// toFork to the commit it was cut from. The branch is stopped while it runs; its source is not.
func (c *Client) Reset(ctx context.Context, branchID string, toFork bool) error {
	var op Operation
	if _, err := c.do(ctx, "POST", "/v1/databases/"+branchID+"/reset", map[string]any{"to_fork": toFork}, idem(), &op); err != nil {
		return err
	}

	return c.Wait(ctx, op.ID)
}

// Wake starts a database that is scaled to zero, so that the next query does not wait for it. It
// returns "running" or "starting".
func (c *Client) Wake(ctx context.Context, dbID string) (string, error) {
	var out struct {
		State string `json:"state"`
	}

	if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/wake", nil, nil, &out); err != nil {
		return "", err
	}

	return out.State, nil
}

// Insight is one shape of statement a database was asked: the text with its literals replaced by
// ?, how many times it ran, how many failed, and how long they took.
type Insight struct {
	ShapeID  string  `json:"shape_id"`
	Shape    string  `json:"shape"`
	Queries  int64   `json:"queries"`
	Errors   int64   `json:"errors"`
	TotalMS  int64   `json:"total_ms"`
	AvgMS    float64 `json:"avg_ms"`
	MaxMS    int64   `json:"max_ms"`
	BytesOut int64   `json:"bytes_out"`
}

// InsightOptions narrows Insights. Zero values use the service's defaults: the last 7 days, the
// 50 shapes that took the most time.
type InsightOptions struct {
	// From and To are UTC days, "YYYY-MM-DD".
	From, To string
	// Sort is total_time, count, max_time, errors or bytes_out.
	Sort  string
	Limit int
}

// Insights reports what a database was asked, grouped by the shape of the statement. It does not
// wake the database.
func (c *Client) Insights(ctx context.Context, dbID string, o InsightOptions) ([]Insight, error) {
	q := url.Values{}
	if o.From != "" {
		q.Set("from", o.From)
	}

	if o.To != "" {
		q.Set("to", o.To)
	}

	if o.Sort != "" {
		q.Set("sort", o.Sort)
	}

	if o.Limit > 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}

	path := "/v1/databases/" + dbID + "/insights"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}

	var out struct {
		Items []Insight `json:"items"`
	}
	if _, err := c.do(ctx, "GET", path, nil, nil, &out); err != nil {
		return nil, err
	}

	return out.Items, nil
}

// MetricPoint is what a database used over one span. MemoryBytes and CPUCores are nil where the
// host cannot measure them.
type MetricPoint struct {
	Time        time.Time `json:"time"`
	MemoryBytes *int64    `json:"memory_bytes,omitempty"`
	CPUCores    *float64  `json:"cpu_cores,omitempty"`
	StoreBytes  int64     `json:"store_bytes"`
	Documents   int64     `json:"documents"`
}

// Metrics is a database's usage over a range, with what its plan lets it use (zero when it is left
// to the host).
type Metrics struct {
	Range            string        `json:"range"`
	StepSeconds      int           `json:"step_seconds"`
	MemoryLimitBytes int64         `json:"memory_limit_bytes"`
	CPULimit         float64       `json:"cpu_limit"`
	Points           []MetricPoint `json:"points"`
}

// Metrics reports how much memory and CPU a database used, and how big its store was, over the
// last "1h", "24h" (the default when empty) or "7d". Spans when it was stopped have no points. It
// does not wake the database.
func (c *Client) Metrics(ctx context.Context, dbID, rng string) (*Metrics, error) {
	path := "/v1/databases/" + dbID + "/metrics"
	if rng != "" {
		path += "?range=" + url.QueryEscape(rng)
	}

	var out Metrics
	if _, err := c.do(ctx, "GET", path, nil, nil, &out); err != nil {
		return nil, err
	}

	return &out, nil
}

// WakeAndWait starts a database that is scaled to zero and returns when it serves queries. progress,
// if not nil, is called with the instance's phase each time it is asked.
func (c *Client) WakeAndWait(ctx context.Context, dbID string, progress func(phase string)) error {
	for {
		var out struct {
			State             string `json:"state"`
			Phase             string `json:"phase"`
			RetryAfterSeconds int    `json:"retry_after_seconds"`
		}

		if _, err := c.do(ctx, "POST", "/v1/databases/"+dbID+"/wake", nil, nil, &out); err != nil {
			return err
		}

		if progress != nil {
			progress(out.Phase)
		}

		if out.State == "running" {
			return nil
		}
		wait := time.Duration(max(out.RetryAfterSeconds, 1)) * time.Second

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// ServiceStatus is the public status of the service: operational, degraded or outage.
type ServiceStatus struct {
	Status     string `json:"status"`
	UpdateTime string `json:"update_time"`
	Components []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Detail string `json:"detail"`
	} `json:"components"`
}

// Status reads the public status. It needs no token.
func (c *Client) Status(ctx context.Context) (ServiceStatus, error) {
	var st ServiceStatus
	_, err := c.do(ctx, "GET", "/v1/status", nil, nil, &st)

	return st, err
}

// BackupExport is the state of an exported backup. State is pending, ready or failed.
type BackupExport struct {
	BackupID   string `json:"backup_id"`
	State      string `json:"state"`
	Bytes      int64  `json:"bytes"`
	ExpireTime string `json:"expire_time"`
	Message    string `json:"message"`
}

// ExportBackup asks for a downloadable copy of a backup and waits until it is ready. The copy is
// a gzipped tar of the backup directory (what `mq-db restore --from` reads) and is kept for 24
// hours. It needs db:admin.
func (c *Client) ExportBackup(ctx context.Context, backupID string) (BackupExport, error) {
	var ex BackupExport
	if _, err := c.do(ctx, "POST", "/v1/backups/"+backupID+"/export", nil, nil, &ex); err != nil {
		return ex, err
	}

	for ex.State == "pending" {
		select {
		case <-ctx.Done():
			return ex, ctx.Err()
		case <-time.After(max(c.PollInterval, 20*time.Millisecond)):
		}

		if _, err := c.do(ctx, "GET", "/v1/backups/"+backupID+"/export", nil, nil, &ex); err != nil {
			return ex, err
		}
	}

	if ex.State == "failed" {
		return ex, fmt.Errorf("export failed: %s", ex.Message)
	}

	return ex, nil
}

// DownloadBackup streams a ready export to w and returns the bytes written. Call ExportBackup first.
func (c *Client) DownloadBackup(ctx context.Context, backupID string, w io.Writer) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.BaseURL+"/v1/backups/"+backupID+"/download", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)

	res, err := c.send(req, true)
	if err != nil {
		return 0, errors.New(strings.ReplaceAll(err.Error(), c.Token, "[redacted]"))
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
		e := &Error{Status: res.StatusCode, Title: http.StatusText(res.StatusCode)}

		var p struct{ Title, Detail string }
		if json.Unmarshal(b, &p) == nil && p.Title != "" {
			e.Title, e.Detail = p.Title, p.Detail
		}

		return 0, e
	}

	return io.Copy(w, res.Body)
}

// Usage returns the monthly usage report as JSON. month is "YYYY-MM", or empty for this month.
func (c *Client) Usage(ctx context.Context, month string) (json.RawMessage, error) {
	var out json.RawMessage

	q := "/v1/usage"
	if month != "" {
		q += "?month=" + url.QueryEscape(month)
	}
	_, err := c.do(ctx, "GET", q, nil, nil, &out)

	return out, err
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
