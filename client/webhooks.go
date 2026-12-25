package client

import (
	"context"
)

// Webhook is an endpoint that receives events. Events: operation.succeeded, operation.failed,
// member.joined, review.requested, review.approved, alert.opened, alert.resolved, webhook.test, or
// "*" for all.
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
