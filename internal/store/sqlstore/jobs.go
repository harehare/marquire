package sqlstore

import (
	"context"
	"encoding/json"
	"github.com/harehare/marquire/internal/ids"
	"time"

	"github.com/harehare/marquire/internal/store"
)

func nullJSON(j json.RawMessage) any {
	if len(j) == 0 {
		return nil
	}

	return string(j)
}

// fenced runs an UPDATE restricted to the worker that still owns the operation.
func (s *Store) fenced(ctx context.Context, q string, args ...any) error {
	res, err := s.exec(ctx, q, args...)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrLeaseLost
	}

	return nil
}

func (s *Store) ClaimOperation(ctx context.Context, owner string, now time.Time, lease time.Duration) (store.Operation, error) {
	lock := ""
	if s.d == postgres {
		lock = " FOR UPDATE SKIP LOCKED"
	}
	// The inner SELECT picks the oldest due operation that has no older unfinished operation on
	// the same target; the UPDATE takes it. The unique index on running targets backstops this.
	row := s.queryRow(ctx, `UPDATE operations
		SET
			state = 'running',
			lease_owner = ?,
			lease_expires_at = ?,
			lease_epoch = lease_epoch + 1,
			attempt = attempt + 1,
			updated_at = ?
		WHERE id = (
			SELECT
				o.id
			FROM
				operations o
			WHERE
				((o.state = 'pending' AND o.next_run_at <= ?) OR (o.state = 'running' AND o.lease_expires_at < ?))

			AND NOT EXISTS (
				SELECT
					1
				FROM
					operations p
				WHERE
					p.target = o.target AND p.id <> o.id AND p.state IN ('pending', 'running')
				  	AND (p.created_at < o.created_at OR (p.created_at = o.created_at AND p.id < o.id)))
				ORDER BY
					o.next_run_at, o.created_at, o.id
				LIMIT 1`+lock+`
			)
		RETURNING `+opCols,
		owner,
		micros(now.Add(lease)),
		micros(now),
		micros(now),
		micros(now))

	o, err := scanOperation(row)

	return o, err
}

func (s *Store) ExtendLease(ctx context.Context, id string, epoch int64, now time.Time, lease time.Duration) error {
	return s.fenced(ctx, `UPDATE operations SET lease_expires_at = ?, updated_at = ? WHERE id = ? AND lease_epoch = ? AND state = 'running'`,
		micros(now.Add(lease)), micros(now), id, epoch)
}

func (s *Store) CheckpointOperation(ctx context.Context, id string, epoch int64, cp store.Checkpoint) error {
	return s.fenced(ctx, `UPDATE operations SET phase = ?, step_index = ?, step = ?, progress = ?, error = COALESCE(?, error), updated_at = ?
		WHERE id = ? AND lease_epoch = ? AND state = 'running'`,
		cp.Phase, cp.StepIndex, cp.Step, cp.Progress, nullJSON(cp.Error), micros(cp.At), id, epoch)
}

func (s *Store) RetryOperation(ctx context.Context, id string, epoch int64, nextRun time.Time, lastError json.RawMessage, now time.Time) error {
	return s.fenced(ctx, `UPDATE operations SET state = 'pending', next_run_at = ?, error = ?, lease_owner = NULL, lease_expires_at = NULL, updated_at = ?
		WHERE id = ? AND lease_epoch = ? AND state = 'running'`,
		micros(nextRun), nullJSON(lastError), micros(now), id, epoch)
}

func (s *Store) FinishOperation(ctx context.Context, id string, epoch int64, state store.OperationState, lastError json.RawMessage, now time.Time) error {
	progress := "progress"
	if state == store.OperationSucceeded {
		progress = "1"
	}

	return s.fenced(ctx, `UPDATE operations SET state = ?, progress = `+progress+`, error = ?, lease_owner = NULL, lease_expires_at = NULL, updated_at = ?, finished_at = ?
		WHERE id = ? AND lease_epoch = ? AND state = 'running'`,
		state, nullJSON(lastError), micros(now), micros(now), id, epoch)
}

func (s *Store) HasActiveOperation(ctx context.Context, target string) (bool, error) {
	n, err := s.count(ctx, `SELECT count(*) FROM operations WHERE target = ? AND state IN ('pending', 'running')`, target)
	return n > 0, err
}

func (s *Store) ListDriftedDatabases(ctx context.Context, now time.Time, cooldown time.Duration, limit int) ([]store.Database, error) {
	rows, err := s.query(ctx, `SELECT `+dbCols+` FROM databases d
		WHERE
			d.deleted_at IS NULL
		  	AND (d.state = 'deleting' OR (d.state = 'active' AND d.generation > d.observed_generation))
		  	AND NOT EXISTS (SELECT 1 FROM operations o WHERE o.target = 'databases/' || d.id AND o.state IN ('pending', 'running'))
		  	AND NOT EXISTS (SELECT 1 FROM operations o WHERE o.target = 'databases/' || d.id AND o.state = 'failed' AND o.finished_at > ?)
		ORDER BY
			d.updated_at, d.id LIMIT ?`, micros(now.Add(-cooldown)), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Database

	for rows.Next() {
		d, err := scanDatabase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}

	return out, rows.Err()
}

func (s *Store) GetDatabaseAny(ctx context.Context, id ids.DatabaseID) (store.Database, error) {
	return scanDatabase(s.queryRow(ctx, `SELECT `+dbCols+` FROM databases WHERE id = ?`, id))
}

func (s *Store) SetDatabaseStatus(ctx context.Context, id ids.DatabaseID, state store.DatabaseState, observed *int64, deletedAt *time.Time, at time.Time) error {
	return s.one(ctx, `UPDATE databases SET state = ?, observed_generation = COALESCE(?, observed_generation), deleted_at = COALESCE(?, deleted_at), updated_at = ? WHERE id = ?`,
		state, observed, nullMicros(deletedAt), micros(at), id)
}

func (s *Store) SetBackupStatus(ctx context.Context, orgID ids.OrgID, id string, state store.BackupState, bytes int64) error {
	return s.one(ctx, `UPDATE backups SET state = ?, bytes = ? WHERE org_id = ? AND id = ?`, state, bytes, orgID, id)
}
