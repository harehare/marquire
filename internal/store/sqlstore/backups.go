package sqlstore

import (
	"context"
	"github.com/harehare/marquire/internal/ids"

	"github.com/harehare/marquire/internal/store"
)

func (s *Store) GetBackupPolicy(ctx context.Context, orgID ids.OrgID, databaseID ids.DatabaseID) (store.BackupPolicy, error) {
	return scanPolicy(s.queryRow(ctx, `SELECT `+policyCols+` FROM backup_policies WHERE org_id = ? AND database_id = ?`, orgID, databaseID))
}

const policyCols = `database_id, org_id, enabled, interval_seconds, retain, updated_at`

func scanPolicy(r scanner) (store.BackupPolicy, error) {
	var p store.BackupPolicy

	var at int64
	if err := r.Scan(&p.DatabaseID, &p.OrgID, &p.Enabled, &p.IntervalSeconds, &p.Retain, &at); err != nil {
		return p, notFound(err)
	}
	p.UpdatedAt = fromMicros(at)

	return p, nil
}

func (s *Store) SetBackupPolicy(ctx context.Context, p store.BackupPolicy) error {
	_, err := s.exec(ctx, `INSERT INTO backup_policies (`+policyCols+`) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (database_id) DO UPDATE SET enabled = excluded.enabled, interval_seconds = excluded.interval_seconds,
		retain = excluded.retain, updated_at = excluded.updated_at`,
		p.DatabaseID, p.OrgID, p.Enabled, p.IntervalSeconds, p.Retain, micros(p.UpdatedAt))

	return err
}

func (s *Store) ListBackupPolicies(ctx context.Context) ([]store.BackupPolicy, error) {
	rows, err := s.query(ctx, `SELECT p.database_id, p.org_id, p.enabled, p.interval_seconds, p.retain, p.updated_at
		FROM backup_policies p JOIN databases d ON d.id = p.database_id
		WHERE p.enabled AND d.deleted_at IS NULL ORDER BY p.database_id`)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanPolicy)
}

func (s *Store) GetMaintenanceWindow(ctx context.Context, orgID ids.OrgID) (store.MaintenanceWindow, error) {
	var w store.MaintenanceWindow
	var at int64

	err := s.queryRow(ctx, `SELECT org_id, days, start_minute, duration_minutes, auto_compact, updated_at FROM maintenance_windows WHERE org_id = ?`, orgID).
		Scan(&w.OrgID, &w.Days, &w.StartMinute, &w.DurationMinutes, &w.AutoCompact, &at)
	if err != nil {
		return w, notFound(err)
	}
	w.UpdatedAt = fromMicros(at)

	return w, nil
}

func (s *Store) SetMaintenanceWindow(ctx context.Context, w store.MaintenanceWindow) error {
	_, err := s.exec(ctx, `INSERT INTO maintenance_windows (org_id, days, start_minute, duration_minutes, auto_compact, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id) DO UPDATE SET days = excluded.days, start_minute = excluded.start_minute,
		duration_minutes = excluded.duration_minutes, auto_compact = excluded.auto_compact, updated_at = excluded.updated_at`,
		w.OrgID, w.Days, w.StartMinute, w.DurationMinutes, w.AutoCompact, micros(w.UpdatedAt))

	return err
}

func (s *Store) DeleteMaintenanceWindow(ctx context.Context, orgID ids.OrgID) error {
	return s.one(ctx, `DELETE FROM maintenance_windows WHERE org_id = ?`, orgID)
}
