package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"

	"github.com/harehare/marquire/internal/store"
)

func (s *Store) group(ctx context.Context, q string, args ...any) (map[string]int64, error) {
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}

	for rows.Next() {
		var k string
		var n int64

		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}

	return out, rows.Err()
}

func (s *Store) count64(ctx context.Context, q string, args ...any) (int64, error) {
	var n int64
	err := s.queryRow(ctx, q, args...).Scan(&n)

	return n, err
}

func scanOrg(r scanner) (store.Org, error) {
	var o store.Org

	var created int64

	var overrides string
	if err := r.Scan(&o.ID, &o.Name, &o.Plan, &created, &o.Suspended, &overrides); err != nil {
		return o, notFound(err)
	}
	o.CreatedAt = fromMicros(created)
	o.LimitOverrides = decodeOverrides(overrides)

	return o, nil
}

const orgCols = `id, name, plan, created_at, suspended, limit_overrides`

// A limit that cannot be read is not applied: the plan's is, which is the safe side.
func decodeOverrides(s string) (o plan.Override) {
	if s != "" {
		_ = json.Unmarshal([]byte(s), &o)
	}

	return o
}

func (s *Store) SetOrgLimits(ctx context.Context, orgID ids.OrgID, o plan.Override) error {
	text := ""

	if !o.IsZero() {
		b, err := json.Marshal(o)
		if err != nil {
			return err
		}
		text = string(b)
	}

	return s.one(ctx, `UPDATE orgs SET limit_overrides = ? WHERE id = ?`, text, orgID)
}

func (s *Store) Overview(ctx context.Context) (store.Overview, error) {
	var o store.Overview

	var err error
	if o.Users, err = s.count64(ctx, `SELECT COUNT(*) FROM users`); err != nil {
		return o, err
	}

	if o.Orgs, err = s.count64(ctx, `SELECT COUNT(*) FROM orgs`); err != nil {
		return o, err
	}

	if o.Databases, err = s.group(ctx, `SELECT state, COUNT(*) FROM databases WHERE deleted_at IS NULL GROUP BY state`); err != nil {
		return o, err
	}

	if o.Operations, err = s.group(ctx, `SELECT state, COUNT(*) FROM operations GROUP BY state`); err != nil {
		return o, err
	}

	if o.RunningInstances, err = s.count64(ctx, `SELECT COUNT(*) FROM instances WHERE run = 'running' AND phase = 'running'`); err != nil {
		return o, err
	}

	if o.DeliveriesDue, err = s.count64(ctx, `SELECT COUNT(*) FROM webhook_deliveries WHERE state = 'pending'`); err != nil {
		return o, err
	}
	o.DeliveriesFailed, err = s.count64(ctx, `SELECT COUNT(*) FROM webhook_deliveries WHERE state = 'failed'`)

	return o, err
}

func (s *Store) Health(ctx context.Context, now, staleBefore time.Time) (store.Health, error) {
	var h store.Health
	oldest := func(q string, args ...any) (*time.Time, error) {
		var v sql.NullInt64
		if err := s.queryRow(ctx, q, args...).Scan(&v); err != nil {
			return nil, err
		}

		return ptrTime(v), nil
	}
	var err error
	// A running operation whose lease lapsed is due again, like a pending one that reached its time.
	if h.OldestDueOperation, err = oldest(`SELECT MIN(CASE WHEN state = 'pending' THEN (CASE WHEN next_run_at > created_at THEN next_run_at ELSE created_at END) ELSE lease_expires_at END) FROM operations
		WHERE (state = 'pending' AND next_run_at <= ?) OR (state = 'running' AND lease_expires_at < ?)`, micros(now), micros(now)); err != nil {
		return h, err
	}

	if h.RunningInstances, err = s.count64(ctx, `SELECT COUNT(*) FROM instances WHERE run = 'running' AND agent_id <> ''`); err != nil {
		return h, err
	}

	if h.StaleInstances, err = s.count64(ctx, `SELECT COUNT(*) FROM instances WHERE run = 'running' AND agent_id <> ''
		AND (reported_at IS NULL OR reported_at < ?) AND created_at < ?`, micros(staleBefore), micros(staleBefore)); err != nil {
		return h, err
	}
	h.OldestDueDelivery, err = oldest(`SELECT MIN(next_attempt_at) FROM webhook_deliveries WHERE state = 'pending' AND next_attempt_at <= ?`, micros(now))

	return h, err
}

func (s *Store) ListOrgs(ctx context.Context, p store.Page) ([]store.Org, *store.Cursor, error) {
	q, args := keyset(`SELECT `+orgCols+` FROM orgs WHERE 1 = 1`, nil, p, "created_at", "id")
	return list(s, ctx, q, args, p.Size, scanOrg, func(o store.Org) store.Cursor { return store.Cursor{CreatedAt: o.CreatedAt, ID: string(o.ID)} })
}

func (s *Store) CountOrgDatabases(ctx context.Context, orgID ids.OrgID) (int64, error) {
	return s.count64(ctx, `SELECT COUNT(*) FROM databases WHERE org_id = ? AND deleted_at IS NULL`, orgID)
}

func (s *Store) RenameOrg(ctx context.Context, orgID ids.OrgID, name string) error {
	return s.one(ctx, `UPDATE orgs SET name = ? WHERE id = ?`, name, orgID)
}

func (s *Store) SetOrgPlan(ctx context.Context, orgID ids.OrgID, plan string) error {
	return s.one(ctx, `UPDATE orgs SET plan = ? WHERE id = ?`, plan, orgID)
}

func (s *Store) SetOrgSuspended(ctx context.Context, orgID ids.OrgID, suspended bool) error {
	return s.one(ctx, `UPDATE orgs SET suspended = ? WHERE id = ?`, suspended, orgID)
}

func (s *Store) ListOperationsByState(ctx context.Context, state store.OperationState, p store.Page) ([]store.Operation, *store.Cursor, error) {
	q, args := keyset(`SELECT `+opCols+` FROM operations WHERE state = ?`, []any{state}, p, "created_at", "id")
	return list(s, ctx, q, args, p.Size, scanOperation, func(o store.Operation) store.Cursor { return store.Cursor{CreatedAt: o.CreatedAt, ID: o.ID} })
}

func (s *Store) IsPlatformAdmin(ctx context.Context, userID string) (bool, error) {
	var on bool

	err := s.queryRow(ctx, `SELECT platform_admin FROM users WHERE id = ?`, userID).Scan(&on)
	if err == sql.ErrNoRows {
		return false, nil
	}

	return on, err
}

func (s *Store) SetPlatformAdmin(ctx context.Context, email string, on bool) error {
	return s.one(ctx, `UPDATE users SET platform_admin = ? WHERE email = ?`, on, email)
}
