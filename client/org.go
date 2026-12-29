package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

type Org struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Plan string `json:"plan"`
	Role string `json:"role,omitempty"`
	// MemberAccess is what members may do with a database on which they were given no access of
	// their own. Me tells it; the list of organizations does not.
	MemberAccess string `json:"member_access,omitempty"`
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

func (c *Client) ListMembers(ctx context.Context, orgID string) ([]Member, error) {
	var page struct {
		Items []Member `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/orgs/"+orgID+"/members?page_size=100", nil, nil, &page)

	return page.Items, err
}

// SetMemberRole changes a member's role: member, admin or owner.
func (c *Client) SetMemberRole(ctx context.Context, orgID, userID, role string) (Member, error) {
	var m Member
	_, err := c.do(ctx, "PATCH", "/v1/orgs/"+orgID+"/members/"+userID, map[string]string{"role": role}, nil, &m)

	return m, err
}

// RemoveMember removes a member. Someone signed in leaves by naming themselves.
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

// ListOrgs lists the organizations the caller belongs to. A token works in one of them: sign in
// with Login and its ID to work in another.
func (c *Client) ListOrgs(ctx context.Context) ([]Org, error) {
	var page struct {
		Items []Org `json:"items"`
	}
	_, err := c.do(ctx, "GET", "/v1/orgs?page_size=100", nil, nil, &page)

	return page.Items, err
}

// CreateOrg makes an organization the caller owns. Needs a verified email address.
func (c *Client) CreateOrg(ctx context.Context, name string) (Org, error) {
	var o Org
	_, err := c.do(ctx, "POST", "/v1/orgs", map[string]string{"name": name}, nil, &o)

	return o, err
}

// RenameOrg changes the organization's name. Its ID stays.
func (c *Client) RenameOrg(ctx context.Context, orgID, name string) (Org, error) {
	var o Org
	_, err := c.do(ctx, "PATCH", "/v1/orgs/"+orgID, map[string]string{"name": name}, nil, &o)

	return o, err
}

// DeleteOrg deletes an organization without databases for good. The client's token must be a
// session (from Login) of an owner, and name the organization's name.
func (c *Client) DeleteOrg(ctx context.Context, orgID, name string) error {
	_, err := c.do(ctx, "POST", "/v1/orgs/"+orgID+"/delete", map[string]string{"confirm_name": name}, nil, nil)
	return err
}

// MaintenanceWindow is when the service may do scheduled work on an organization's databases,
// weekly, in UTC.
type MaintenanceWindow struct {
	Days []string `json:"days"` // sun to sat
	// Start is HH:MM.
	Start           string `json:"start"`
	DurationMinutes int    `json:"duration_minutes"`
	// AutoCompact lets it compact stopped databases that would shrink enough.
	AutoCompact bool `json:"auto_compact"`
}

// GetMaintenanceWindow reads the window; nil if none is set, and work then runs at any time.
func (c *Client) GetMaintenanceWindow(ctx context.Context, orgID string) (*MaintenanceWindow, error) {
	var w MaintenanceWindow
	_, err := c.do(ctx, "GET", "/v1/orgs/"+orgID+"/maintenance-window", nil, nil, &w)

	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	return &w, nil
}

// SetMaintenanceWindow replaces the window.
func (c *Client) SetMaintenanceWindow(ctx context.Context, orgID string, w MaintenanceWindow) error {
	_, err := c.do(ctx, "PUT", "/v1/orgs/"+orgID+"/maintenance-window", w, nil, nil)
	return err
}

// DeleteMaintenanceWindow removes it.
func (c *Client) DeleteMaintenanceWindow(ctx context.Context, orgID string) error {
	_, err := c.do(ctx, "DELETE", "/v1/orgs/"+orgID+"/maintenance-window", nil, nil, nil)
	return err
}
