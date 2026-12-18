package sqlstore

import (
	"context"
	"github.com/harehare/marquire/internal/ids"
	"time"

	"github.com/harehare/marquire/internal/store"
)

// AddUsage writes the batch in one transaction: the caller sends a failed batch again, so a part
// of it must never be kept.
func (s *Store) AddUsage(ctx context.Context, rows []store.UsageRow) error {
	return s.Tx(ctx, func(tx store.Store) error {
		t := tx.(*Store)
		for _, r := range rows {
			if _, err := t.exec(ctx, `INSERT INTO usage_daily (org_id, database_id, day, queries, errors, bytes_out, running_seconds, cold_starts) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (org_id, database_id, day) DO UPDATE SET queries = usage_daily.queries + excluded.queries,
				errors = usage_daily.errors + excluded.errors, bytes_out = usage_daily.bytes_out + excluded.bytes_out,
				running_seconds = usage_daily.running_seconds + excluded.running_seconds,
				cold_starts = usage_daily.cold_starts + excluded.cold_starts`,
				r.OrgID, r.DatabaseID, r.Day, r.Queries, r.Errors, r.BytesOut, r.RunningSeconds, r.ColdStarts); err != nil {
				return err
			}
		}

		return nil
	})
}

func (s *Store) ListUsage(ctx context.Context, orgID ids.OrgID, fromDay, toDay string) ([]store.UsageRow, error) {
	rows, err := s.query(ctx, `SELECT org_id, database_id, day, queries, errors, bytes_out, running_seconds, cold_starts FROM usage_daily
		WHERE org_id = ? AND day >= ? AND day <= ? ORDER BY day, database_id`, orgID, fromDay, toDay)
	if err != nil {
		return nil, err
	}

	return collect(rows, func(r scanner) (store.UsageRow, error) {
		var u store.UsageRow
		err := r.Scan(&u.OrgID, &u.DatabaseID, &u.Day, &u.Queries, &u.Errors, &u.BytesOut, &u.RunningSeconds, &u.ColdStarts)

		return u, err
	})
}

func (s *Store) CountQueries(ctx context.Context, orgID ids.OrgID, fromDay, toDay string) (int64, error) {
	var n int64
	err := s.queryRow(ctx, `SELECT COALESCE(SUM(queries), 0) FROM usage_daily WHERE org_id = ? AND day >= ? AND day <= ?`, orgID, fromDay, toDay).Scan(&n)

	return n, err
}

func (s *Store) ListRunningInstances(ctx context.Context, limit int) ([]store.Instance, error) {
	rows, err := s.query(ctx, `SELECT `+instCols+` FROM instances WHERE run = 'running' AND phase = 'running' ORDER BY database_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanInstance)
}

func (s *Store) QueriesByOrg(ctx context.Context, fromDay, toDay string) ([]store.OrgQueries, error) {
	rows, err := s.query(ctx, `SELECT u.org_id, o.plan, o.limit_overrides, SUM(u.queries) FROM usage_daily u JOIN orgs o ON o.id = u.org_id
		WHERE u.day >= ? AND u.day <= ? GROUP BY u.org_id, o.plan, o.limit_overrides HAVING SUM(u.queries) > 0 ORDER BY u.org_id`, fromDay, toDay)
	if err != nil {
		return nil, err
	}

	return collect(rows, func(r scanner) (store.OrgQueries, error) {
		var q store.OrgQueries

		var overrides string
		err := r.Scan(&q.OrgID, &q.Plan, &overrides, &q.Queries)
		q.Overrides = decodeOverrides(overrides)

		return q, err
	})
}

func (s *Store) ClaimUsageAlert(ctx context.Context, orgID ids.OrgID, month string, threshold int, now time.Time) (bool, error) {
	res, err := s.exec(ctx, `INSERT INTO usage_alerts (org_id, month, threshold, sent_at) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`, orgID, month, threshold, now.UTC())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()

	return n > 0, err
}
