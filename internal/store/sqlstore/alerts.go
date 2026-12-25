package sqlstore

import (
	"context"
	"database/sql"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

const alertSelect = `SELECT org_id, kind, database_id, detail, mailed, opened_at, resolved_at FROM alerts`

func scanAlert(r scanner) (store.Alert, error) {
	var a store.Alert
	var mailed, opened, resolved int64

	if err := r.Scan(&a.OrgID, &a.Kind, &a.DatabaseID, &a.Detail, &mailed, &opened, &resolved); err != nil {
		return a, notFound(err)
	}
	a.Mailed, a.OpenedAt = mailed != 0, fromMicros(opened)

	if resolved != 0 {
		at := fromMicros(resolved)
		a.ResolvedAt = &at
	}

	return a, nil
}

func resolvedMicros(a store.Alert) int64 {
	if a.ResolvedAt == nil {
		return 0
	}

	return micros(*a.ResolvedAt)
}

func changed(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()

	return n > 0, err
}

func (s *Store) OpenAlert(ctx context.Context, a store.Alert) (bool, error) {
	return changed(s.exec(ctx, `INSERT INTO alerts (org_id, kind, database_id, detail, mailed, opened_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, kind, database_id) DO UPDATE SET resolved_at = 0, detail = excluded.detail WHERE alerts.resolved_at <> 0`,
		a.OrgID, a.Kind, a.DatabaseID, a.Detail, flag(a.Mailed), micros(a.OpenedAt)))
}

func (s *Store) ResolveAlert(ctx context.Context, orgID ids.OrgID, kind store.AlertKind, dbID ids.DatabaseID, now time.Time) (bool, error) {
	return changed(s.exec(ctx, `UPDATE alerts SET resolved_at = ? WHERE org_id = ? AND kind = ? AND database_id = ? AND resolved_at = 0`, micros(now), orgID, kind, dbID))
}

func (s *Store) ListAlerts(ctx context.Context, orgID ids.OrgID) ([]store.Alert, error) {
	rows, err := s.query(ctx, alertSelect+` WHERE org_id = ? AND resolved_at = 0 ORDER BY opened_at DESC, kind, database_id`, orgID)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanAlert)
}

func (s *Store) ListAllAlerts(ctx context.Context) ([]store.Alert, error) {
	rows, err := s.query(ctx, alertSelect+` ORDER BY opened_at, org_id, kind, database_id`)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanAlert)
}

func (s *Store) MarkAlertMailed(ctx context.Context, a store.Alert) (bool, error) {
	return changed(s.exec(ctx, `UPDATE alerts SET mailed = 1 WHERE org_id = ? AND kind = ? AND database_id = ? AND mailed = 0 AND resolved_at = 0`, a.OrgID, a.Kind, a.DatabaseID))
}

func (s *Store) DeleteAlert(ctx context.Context, a store.Alert) (bool, error) {
	return changed(s.exec(ctx, `DELETE FROM alerts WHERE org_id = ? AND kind = ? AND database_id = ? AND mailed = ? AND resolved_at = ?`,
		a.OrgID, a.Kind, a.DatabaseID, flag(a.Mailed), resolvedMicros(a)))
}

func (s *Store) ListFailedInstances(ctx context.Context) ([]store.Instance, error) {
	rows, err := s.query(ctx, `SELECT `+instCols+` FROM instances WHERE run = 'running' AND phase = 'failed'
		AND database_id IN (SELECT id FROM databases WHERE state = 'active' AND deleted_at IS NULL) ORDER BY database_id`)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanInstance)
}

func scanText(r scanner) (v string, err error) {
	err = r.Scan(&v)
	return v, err
}

func (s *Store) ListNotified(ctx context.Context, orgID ids.OrgID, topic store.Topic) ([]string, error) {
	rows, err := s.query(ctx, `SELECT u.email FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.org_id = ? AND m.role IN ('owner', 'admin') AND NOT EXISTS (SELECT 1 FROM notification_mutes n WHERE n.user_id = m.user_id AND n.topic = ?)
		ORDER BY m.created_at, m.user_id`, orgID, topic)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanText)
}

func (s *Store) ListMutedTopics(ctx context.Context, userID string) ([]store.Topic, error) {
	rows, err := s.query(ctx, `SELECT topic FROM notification_mutes WHERE user_id = ? ORDER BY topic`, userID)
	if err != nil {
		return nil, err
	}

	return collect(rows, func(r scanner) (store.Topic, error) {
		v, err := scanText(r)
		return store.Topic(v), err
	})
}

func (s *Store) SetMutedTopics(ctx context.Context, userID string, topics []store.Topic) error {
	if _, err := s.exec(ctx, `DELETE FROM notification_mutes WHERE user_id = ?`, userID); err != nil {
		return err
	}

	for _, t := range topics {
		if _, err := s.exec(ctx, `INSERT INTO notification_mutes (user_id, topic) VALUES (?, ?)`, userID, t); err != nil {
			return err
		}
	}

	return nil
}
