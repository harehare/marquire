package sqlstore

import (
	"context"
	"database/sql"
	"github.com/harehare/marquire/internal/ids"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/store"
)

const webhookCols = `id, org_id, url, description, events, secret, enabled, created_by, created_at`

func scanWebhook(r scanner) (store.Webhook, error) {
	var w store.Webhook
	var events string

	var created int64
	if err := r.Scan(&w.ID, &w.OrgID, &w.URL, &w.Description, &events, &w.Secret, &w.Enabled, &w.CreatedBy, &created); err != nil {
		return w, notFound(err)
	}
	w.Events = strings.Split(events, ",")
	w.CreatedAt = fromMicros(created)

	return w, nil
}

func (s *Store) CreateWebhook(ctx context.Context, w store.Webhook) error {
	_, err := s.exec(ctx, `INSERT INTO webhooks (`+webhookCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ID, w.OrgID, w.URL, w.Description, strings.Join(w.Events, ","), w.Secret, w.Enabled, w.CreatedBy, micros(w.CreatedAt))

	return err
}

func (s *Store) GetWebhook(ctx context.Context, orgID ids.OrgID, id string) (store.Webhook, error) {
	return scanWebhook(s.queryRow(ctx, `SELECT `+webhookCols+` FROM webhooks WHERE org_id = ? AND id = ?`, orgID, id))
}

func (s *Store) ListWebhooks(ctx context.Context, orgID ids.OrgID, p store.Page) ([]store.Webhook, *store.Cursor, error) {
	q, args := keyset(`SELECT `+webhookCols+` FROM webhooks WHERE org_id = ?`, []any{orgID}, p, "created_at", "id")
	return list(s, ctx, q, args, p.Size, scanWebhook, func(w store.Webhook) store.Cursor { return store.Cursor{CreatedAt: w.CreatedAt, ID: w.ID} })
}

func (s *Store) ListEnabledWebhooks(ctx context.Context, orgID ids.OrgID) ([]store.Webhook, error) {
	rows, err := s.query(ctx, `SELECT `+webhookCols+` FROM webhooks WHERE org_id = ? AND enabled ORDER BY created_at, id`, orgID)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanWebhook)
}

func (s *Store) UpdateWebhook(ctx context.Context, w store.Webhook) error {
	return s.one(ctx, `UPDATE webhooks SET url = ?, description = ?, events = ?, enabled = ? WHERE org_id = ? AND id = ?`,
		w.URL, w.Description, strings.Join(w.Events, ","), w.Enabled, w.OrgID, w.ID)
}

func (s *Store) DeleteWebhook(ctx context.Context, orgID ids.OrgID, id string) error {
	return s.Tx(ctx, func(tx store.Store) error {
		t := tx.(*Store)
		if _, err := t.GetWebhook(ctx, orgID, id); err != nil {
			return err
		}

		if _, err := t.exec(ctx, `DELETE FROM webhook_deliveries WHERE webhook_id = ?`, id); err != nil {
			return err
		}

		return t.one(ctx, `DELETE FROM webhooks WHERE org_id = ? AND id = ?`, orgID, id)
	})
}

func (s *Store) CountWebhooks(ctx context.Context, orgID ids.OrgID) (int, error) {
	return s.count(ctx, `SELECT count(*) FROM webhooks WHERE org_id = ?`, orgID)
}

const deliveryCols = `id, webhook_id, org_id, event_id, event_type, payload, state, attempts, next_attempt_at, last_status, last_error, created_at, delivered_at`

func scanDelivery(r scanner) (store.Delivery, error) {
	var d store.Delivery
	var next, created int64

	var done sql.NullInt64
	if err := r.Scan(&d.ID, &d.WebhookID, &d.OrgID, &d.EventID, &d.EventType, &d.Payload, &d.State, &d.Attempts, &next, &d.LastStatus, &d.LastError, &created, &done); err != nil {
		return d, notFound(err)
	}
	d.NextAttemptAt, d.CreatedAt, d.DeliveredAt = fromMicros(next), fromMicros(created), ptrTime(done)

	return d, nil
}

func (s *Store) CreateDelivery(ctx context.Context, d store.Delivery) error {
	_, err := s.exec(ctx, `INSERT INTO webhook_deliveries (`+deliveryCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.WebhookID, d.OrgID, d.EventID, d.EventType, d.Payload, d.State, d.Attempts, micros(d.NextAttemptAt), d.LastStatus, d.LastError, micros(d.CreatedAt), nullMicros(d.DeliveredAt))

	return err
}

// ListDeliveries pages newest first. The cursor's ID is the delivery id, which is time-ordered (UUIDv7).
func (s *Store) ListDeliveries(ctx context.Context, orgID ids.OrgID, webhookID string, p store.Page) ([]store.Delivery, *store.Cursor, error) {
	q := `SELECT ` + deliveryCols + ` FROM webhook_deliveries WHERE org_id = ? AND webhook_id = ?`
	args := []any{orgID, webhookID}

	if p.After != nil {
		q += ` AND id < ?`
		args = append(args, p.After.ID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, p.Size+1)

	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}

	items, err := collect(rows, scanDelivery)
	if err != nil {
		return nil, nil, err
	}
	var next *store.Cursor

	if len(items) > p.Size {
		items = items[:p.Size]
		last := items[len(items)-1]
		next = &store.Cursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}

	return items, next, nil
}

func (s *Store) ClaimDeliveries(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]store.Delivery, error) {
	var out []store.Delivery
	err := s.Tx(ctx, func(tx store.Store) error {
		t := tx.(*Store)

		lock := ""
		if t.d == postgres {
			lock = " FOR UPDATE SKIP LOCKED"
		}

		rows, err := t.query(ctx, `SELECT `+deliveryCols+` FROM webhook_deliveries WHERE state = 'pending' AND next_attempt_at <= ? ORDER BY next_attempt_at, id LIMIT ?`+lock, micros(now), limit)
		if err != nil {
			return err
		}

		due, err := collect(rows, scanDelivery)
		if err != nil {
			return err
		}

		for _, d := range due {
			if _, err := t.exec(ctx, `UPDATE webhook_deliveries SET next_attempt_at = ? WHERE id = ?`, micros(now.Add(lease)), d.ID); err != nil {
				return err
			}
		}
		out = due

		return nil
	})

	return out, err
}

func (s *Store) FinishDelivery(ctx context.Context, d store.Delivery) error {
	return s.one(ctx, `UPDATE webhook_deliveries SET state = ?, attempts = ?, next_attempt_at = ?, last_status = ?, last_error = ?, delivered_at = ? WHERE id = ?`,
		d.State, d.Attempts, micros(d.NextAttemptAt), d.LastStatus, d.LastError, nullMicros(d.DeliveredAt), d.ID)
}

func (s *Store) DeleteOldDeliveries(ctx context.Context, before time.Time) (int, error) {
	res, err := s.exec(ctx, `DELETE FROM webhook_deliveries WHERE state <> 'pending' AND created_at < ?`, micros(before))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()

	return int(n), nil
}
