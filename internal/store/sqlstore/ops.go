package sqlstore

import (
	"context"
	"github.com/harehare/marquire/internal/ids"
	"time"

	"github.com/harehare/marquire/internal/store"
)

const iopCols = `id, kind, agent_id, database_id, source_database_id, backup_id, to_time, mqdb_version, state, bytes, message, created_at, updated_at`

func scanOp(r scanner) (store.InstanceOp, error) {
	var op store.InstanceOp

	var created, updated int64
	if err := r.Scan(&op.ID, &op.Kind, &op.AgentID, &op.DatabaseID, &op.SourceDatabaseID, &op.BackupID, &op.ToTime, &op.MqdbVersion,
		&op.State, &op.Bytes, &op.Message, &created, &updated); err != nil {
		return op, notFound(err)
	}
	op.CreatedAt, op.UpdatedAt = fromMicros(created), fromMicros(updated)

	return op, nil
}

func (s *Store) PutOp(ctx context.Context, op store.InstanceOp) (store.InstanceOp, error) {
	// A failed op is asked for again; a pending or finished one is left as it is.
	if _, err := s.execChange(ctx, `UPDATE instance_ops SET state = 'pending', message = '', updated_at = ?
		WHERE kind = ? AND database_id = ? AND backup_id = ? AND state = 'failed'`,
		micros(op.CreatedAt), op.Kind, op.DatabaseID, op.BackupID); err != nil {
		return op, err
	}

	_, err := s.execChange(ctx, `INSERT INTO instance_ops (`+iopCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', 0, '', ?, ?)`,
		op.ID, op.Kind, op.AgentID, op.DatabaseID, op.SourceDatabaseID, op.BackupID, op.ToTime, op.MqdbVersion, micros(op.CreatedAt), micros(op.CreatedAt))
	if err != nil && err != store.ErrAlreadyExists {
		return op, err
	}

	return s.GetOp(ctx, op.Kind, op.DatabaseID, op.BackupID)
}

func (s *Store) GetOp(ctx context.Context, kind store.InstanceOpKind, databaseID ids.DatabaseID, backupID string) (store.InstanceOp, error) {
	return scanOp(s.queryRow(ctx, `SELECT `+iopCols+` FROM instance_ops WHERE kind = ? AND database_id = ? AND backup_id = ?`, kind, databaseID, backupID))
}

func (s *Store) ListPendingOps(ctx context.Context, agentID string) ([]store.InstanceOp, error) {
	rows, err := s.query(ctx, `SELECT `+iopCols+` FROM instance_ops WHERE agent_id = ? AND state = 'pending' ORDER BY created_at, id`, agentID)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanOp)
}

func (s *Store) ReportOp(ctx context.Context, id, agentID string, state store.InstanceOpState, bytes int64, message string, at time.Time) error {
	res, err := s.execChange(ctx, `UPDATE instance_ops SET state = ?, bytes = ?, message = ?, updated_at = ? WHERE id = ? AND agent_id = ?`,
		state, bytes, message, micros(at), id, agentID)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}

	if _, err := scanOp(s.queryRow(ctx, `SELECT `+iopCols+` FROM instance_ops WHERE id = ?`, id)); err != nil {
		return err
	}

	return store.ErrConflict
}

func (s *Store) DeleteBackupOps(ctx context.Context, databaseID ids.DatabaseID, backupID string) error {
	_, err := s.execChange(ctx, `DELETE FROM instance_ops WHERE kind IN ('backup', 'delete_backup', 'export') AND database_id = ? AND backup_id = ?`, databaseID, backupID)
	return err
}

func (s *Store) DeleteOp(ctx context.Context, kind store.InstanceOpKind, databaseID ids.DatabaseID, backupID string) error {
	_, err := s.execChange(ctx, `DELETE FROM instance_ops WHERE kind = ? AND database_id = ? AND backup_id = ?`, kind, databaseID, backupID)
	return err
}

func (s *Store) ListOpsBefore(ctx context.Context, kind store.InstanceOpKind, t time.Time, limit int) ([]store.InstanceOp, error) {
	rows, err := s.query(ctx, `SELECT `+iopCols+` FROM instance_ops WHERE kind = ? AND updated_at < ? ORDER BY updated_at, id LIMIT ?`, kind, micros(t), limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanOp)
}
