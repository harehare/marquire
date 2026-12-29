package sqlstore

import (
	"context"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

const checkSelect = `SELECT c.org_id, c.database_id, c.check_id, c.every, c.next_run_at, c.state, c.found, c.found_rows, c.detail, c.run_at, c.created_at, COALESCE(q.name, ''), COALESCE(q.query, '')
	FROM checks c LEFT JOIN saved_queries q ON q.id = c.check_id AND q.database_id = c.database_id`

func orZero(us int64) time.Time {
	if us == 0 {
		return time.Time{}
	}

	return fromMicros(us)
}

func zeroMicros(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}

	return micros(t)
}

func scanCheck(r scanner) (store.Check, error) {
	var c store.Check
	var next, run, created int64

	if err := r.Scan(&c.OrgID, &c.DatabaseID, &c.ID, &c.Every, &next, &c.State, &c.Found, &c.Rows, &c.Detail, &run, &created, &c.QueryName, &c.Query); err != nil {
		return c, notFound(err)
	}
	c.NextRunAt, c.RunAt, c.CreatedAt = orZero(next), orZero(run), fromMicros(created)

	return c, nil
}

func (s *Store) PutCheck(ctx context.Context, c store.Check) error {
	_, err := s.exec(ctx, `INSERT INTO checks (org_id, database_id, check_id, every, next_run_at, created_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (database_id, check_id) DO UPDATE SET every = excluded.every, next_run_at = excluded.next_run_at`,
		c.OrgID, c.DatabaseID, c.ID, c.Every, zeroMicros(c.NextRunAt), micros(c.CreatedAt))

	return err
}

func (s *Store) GetCheck(ctx context.Context, dbID ids.DatabaseID, id string) (store.Check, error) {
	return scanCheck(s.queryRow(ctx, checkSelect+` WHERE c.database_id = ? AND c.check_id = ?`, dbID, id))
}

func (s *Store) ListChecks(ctx context.Context, dbID ids.DatabaseID) ([]store.Check, error) {
	rows, err := s.query(ctx, checkSelect+` WHERE c.database_id = ? ORDER BY c.created_at, c.check_id`, dbID)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanCheck)
}

func (s *Store) DeleteCheck(ctx context.Context, dbID ids.DatabaseID, id string) error {
	return s.one(ctx, `DELETE FROM checks WHERE database_id = ? AND check_id = ?`, dbID, id)
}

func (s *Store) ListDueChecks(ctx context.Context, now time.Time, limit int) ([]store.Check, error) {
	rows, err := s.query(ctx, checkSelect+` JOIN databases d ON d.id = c.database_id JOIN orgs o ON o.id = c.org_id
		WHERE c.next_run_at <> 0 AND c.next_run_at <= ? AND d.state = 'active' AND d.deleted_at IS NULL AND NOT o.suspended
		ORDER BY c.next_run_at, c.database_id, c.check_id LIMIT ?`, micros(now), limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanCheck)
}

func (s *Store) ClaimCheck(ctx context.Context, c store.Check, next time.Time) (bool, error) {
	return changed(s.exec(ctx, `UPDATE checks SET next_run_at = ? WHERE database_id = ? AND check_id = ? AND next_run_at = ?`,
		zeroMicros(next), c.DatabaseID, c.ID, zeroMicros(c.NextRunAt)))
}

func (s *Store) SetCheckResult(ctx context.Context, dbID ids.DatabaseID, id string, r store.CheckResult) error {
	return s.one(ctx, `UPDATE checks SET state = ?, found = ?, found_rows = ?, detail = ?, run_at = ? WHERE database_id = ? AND check_id = ?`,
		r.State, r.Found, r.Rows, r.Detail, micros(r.RunAt), dbID, id)
}
