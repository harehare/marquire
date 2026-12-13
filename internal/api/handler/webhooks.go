package handler

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/webhook"
)

const maxWebhooks = 10

func toWebhook(w store.Webhook) gen.Webhook {
	ev := make([]gen.WebhookEvent, len(w.Events))
	for i, e := range w.Events {
		ev[i] = gen.WebhookEvent(e)
	}

	return gen.Webhook{Id: w.ID, OrgId: string(w.OrgID), Url: w.URL, Description: w.Description, Events: ev, Enabled: w.Enabled, CreateTime: w.CreatedAt}
}

func toDelivery(d store.Delivery) gen.WebhookDelivery {
	out := gen.WebhookDelivery{Id: d.ID, WebhookId: d.WebhookID, EventId: d.EventID, EventType: d.EventType, State: gen.WebhookDeliveryState(d.State),
		Attempts: d.Attempts, LastStatus: d.LastStatus, LastError: d.LastError, CreateTime: d.CreatedAt, DeliverTime: d.DeliveredAt}
	if d.State == store.DeliveryPending {
		next := d.NextAttemptAt
		out.NextAttemptTime = &next
	}

	return out
}

func eventNames(in []gen.WebhookEvent) []string {
	out := make([]string, len(in))
	for i, e := range in {
		out[i] = string(e)
	}

	return out
}

// webhookAdmin checks that the caller administers the organization in the path.
func (s *Server) webhookAdmin(ctx context.Context, orgID ids.OrgID) (*principal, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	return p, ownOrg(p, orgID)
}

func (s *Server) ListWebhooks(ctx context.Context, req gen.ListWebhooksRequestObject) (gen.ListWebhooksResponseObject, error) {
	p, err := s.webhookAdmin(ctx, ids.OrgID(req.Id))
	if err != nil {
		return nil, err
	}

	page, err := pageFrom(req.Params.PageSize, req.Params.PageToken)
	if err != nil {
		return nil, err
	}

	items, next, err := s.cfg.Store.ListWebhooks(ctx, p.OrgID, page)
	if err != nil {
		return nil, err
	}

	out := gen.WebhookList{Items: make([]gen.Webhook, 0, len(items)), NextPageToken: nextToken(next)}
	for _, w := range items {
		out.Items = append(out.Items, toWebhook(w))
	}

	return gen.ListWebhooks200JSONResponse(out), nil
}

func (s *Server) validateHook(url *string, events *[]gen.WebhookEvent) ([]string, error) {
	if url != nil {
		if err := webhook.ValidateURL(*url, s.cfg.AllowPrivateWebhooks); err != nil {
			return nil, errInvalid("url", err.Error())
		}
	}

	if events == nil {
		return nil, nil
	}

	ev, err := webhook.ValidEvents(eventNames(*events))
	if err != nil {
		return nil, errInvalid("events", err.Error())
	}

	return ev, nil
}

func (s *Server) CreateWebhook(ctx context.Context, req gen.CreateWebhookRequestObject) (gen.CreateWebhookResponseObject, error) {
	p, err := s.webhookAdmin(ctx, ids.OrgID(req.Id))
	if err != nil {
		return nil, err
	}

	events, err := s.validateHook(&req.Body.Url, &req.Body.Events)
	if err != nil {
		return nil, err
	}
	secret := "whsec_" + ids.Random(32)

	sealed, err := s.cfg.Sealer.Seal(secret)
	if err != nil {
		return nil, err
	}
	w := store.Webhook{ID: ids.New(), OrgID: p.OrgID, URL: req.Body.Url, Description: deref(req.Body.Description), Events: events,
		Secret: sealed, Enabled: true, CreatedBy: p.UserID, CreatedAt: s.cfg.Now()}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		if n, err := tx.CountWebhooks(ctx, p.OrgID); err != nil {
			return err
		} else if n >= maxWebhooks {
			return errQuota("webhooks", maxWebhooks)
		}

		if err := tx.CreateWebhook(ctx, w); err != nil {
			return err
		}
		// The URL can hold a secret of its own, so only its host goes in the log.
		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditWebhookCreate, p.OrgID.Resource()+"/webhooks/"+w.ID, "host "+hostOf(w.URL)+" events "+strings.Join(events, ","))
	})
	if err != nil {
		return nil, err
	}

	return gen.CreateWebhook201JSONResponse{Webhook: toWebhook(w), Secret: secret}, nil
}

func hostOf(raw string) string {
	raw = strings.TrimPrefix(strings.TrimPrefix(raw, "https://"), "http://")
	if i := strings.IndexAny(raw, "/?#"); i >= 0 {
		raw = raw[:i]
	}

	if i := strings.LastIndex(raw, "@"); i >= 0 {
		raw = raw[i+1:]
	}

	return raw
}

func (s *Server) GetWebhook(ctx context.Context, req gen.GetWebhookRequestObject) (gen.GetWebhookResponseObject, error) {
	p, err := s.webhookAdmin(ctx, ids.OrgID(req.Id))
	if err != nil {
		return nil, err
	}

	w, err := s.cfg.Store.GetWebhook(ctx, p.OrgID, req.WebhookId)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("webhook")
	}

	if err != nil {
		return nil, err
	}

	return gen.GetWebhook200JSONResponse(toWebhook(w)), nil
}

func (s *Server) UpdateWebhook(ctx context.Context, req gen.UpdateWebhookRequestObject) (gen.UpdateWebhookResponseObject, error) {
	p, err := s.webhookAdmin(ctx, ids.OrgID(req.Id))
	if err != nil {
		return nil, err
	}

	events, err := s.validateHook(req.Body.Url, req.Body.Events)
	if err != nil {
		return nil, err
	}
	var out store.Webhook

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		w, err := tx.GetWebhook(ctx, p.OrgID, req.WebhookId)
		if errors.Is(err, store.ErrNotFound) {
			return errNotFound("webhook")
		}

		if err != nil {
			return err
		}

		if req.Body.Url != nil {
			w.URL = *req.Body.Url
		}

		if events != nil {
			w.Events = events
		}

		if req.Body.Description != nil {
			w.Description = *req.Body.Description
		}

		if req.Body.Enabled != nil {
			w.Enabled = *req.Body.Enabled
		}

		if err := tx.UpdateWebhook(ctx, w); err != nil {
			return err
		}
		out = w

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditWebhookUpdate, p.OrgID.Resource()+"/webhooks/"+w.ID, fmt.Sprintf("host %s enabled %v events %s", hostOf(w.URL), w.Enabled, strings.Join(w.Events, ",")))
	})
	if err != nil {
		return nil, err
	}

	return gen.UpdateWebhook200JSONResponse(toWebhook(out)), nil
}

func (s *Server) DeleteWebhook(ctx context.Context, req gen.DeleteWebhookRequestObject) (gen.DeleteWebhookResponseObject, error) {
	p, err := s.webhookAdmin(ctx, ids.OrgID(req.Id))
	if err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.DeleteWebhook(ctx, p.OrgID, req.WebhookId); errors.Is(err, store.ErrNotFound) {
			return errNotFound("webhook")
		} else if err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditWebhookDelete, p.OrgID.Resource()+"/webhooks/"+req.WebhookId, "")
	})
	if err != nil {
		return nil, err
	}

	return gen.DeleteWebhook204Response{}, nil
}

func (s *Server) ListWebhookDeliveries(ctx context.Context, req gen.ListWebhookDeliveriesRequestObject) (gen.ListWebhookDeliveriesResponseObject, error) {
	p, err := s.webhookAdmin(ctx, ids.OrgID(req.Id))
	if err != nil {
		return nil, err
	}

	if _, err := s.cfg.Store.GetWebhook(ctx, p.OrgID, req.WebhookId); errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("webhook")
	} else if err != nil {
		return nil, err
	}

	page, err := pageFrom(req.Params.PageSize, req.Params.PageToken)
	if err != nil {
		return nil, err
	}

	items, next, err := s.cfg.Store.ListDeliveries(ctx, p.OrgID, req.WebhookId, page)
	if err != nil {
		return nil, err
	}

	out := gen.WebhookDeliveryList{Items: make([]gen.WebhookDelivery, 0, len(items)), NextPageToken: nextToken(next)}
	for _, d := range items {
		out.Items = append(out.Items, toDelivery(d))
	}

	return gen.ListWebhookDeliveries200JSONResponse(out), nil
}

func (s *Server) TestWebhook(ctx context.Context, req gen.TestWebhookRequestObject) (gen.TestWebhookResponseObject, error) {
	p, err := s.webhookAdmin(ctx, ids.OrgID(req.Id))
	if err != nil {
		return nil, err
	}

	w, err := s.cfg.Store.GetWebhook(ctx, p.OrgID, req.WebhookId)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("webhook")
	}

	if err != nil {
		return nil, err
	}

	d, err := webhook.Enqueue(ctx, s.cfg.Store, w, webhook.Test, map[string]string{"message": "This is a test event from Marquire."}, s.cfg.Now())
	if err != nil {
		return nil, err
	}

	return gen.TestWebhook202JSONResponse(toDelivery(d)), nil
}
