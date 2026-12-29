package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/harehare/marquire/internal/ids"
	"time"

	"github.com/harehare/marquire/internal/store"
)

const instCols = `database_id, org_id, mqdb_version, config, generation, data_key, run, agent_id, observed_generation, phase, addr, message, reported_at, last_request_at, traceparent, created_at, updated_at, next_data_key, prev_data_key, revoke_old, key_epoch, observed_key_epoch, keys_rotated_at, store_bytes, documents, measured_at, replicated_at, epoch, replica_epoch, move_to, hold, dead_bytes, dead_measured_at, cow_of`

func scanInstance(r scanner) (store.Instance, error) {
	var in store.Instance
	var cfg string
	var reported, last, rotated, bytes, docs, measured, replicated, dead, deadAt sql.NullInt64
	var created, updated int64

	var revoke int
	if err := r.Scan(&in.DatabaseID, &in.OrgID, &in.MqdbVersion, &cfg, &in.Generation, &in.DataKey, &in.Run, &in.AgentID,
		&in.ObservedGeneration, &in.Phase, &in.Addr, &in.Message, &reported, &last, &in.Traceparent, &created, &updated,
		&in.NextDataKey, &in.PrevDataKey, &revoke, &in.KeyEpoch, &in.ObservedKeyEpoch, &rotated, &bytes, &docs, &measured, &replicated, &in.Epoch, &in.ReplicaEpoch, &in.MoveTo, &in.Hold, &dead, &deadAt, &in.CowOf); err != nil {
		return in, notFound(err)
	}

	if err := json.Unmarshal([]byte(cfg), &in.Config); err != nil {
		return in, err
	}
	in.ReportedAt, in.LastRequestAt, in.KeysRotatedAt = ptrTime(reported), ptrTime(last), ptrTime(rotated)
	in.RevokeOld = revoke != 0
	in.StoreBytes, in.Documents, in.MeasuredAt = ptrInt(bytes), ptrInt(docs), ptrTime(measured)
	in.ReplicatedAt = ptrTime(replicated)
	in.DeadBytes, in.DeadMeasuredAt = ptrInt(dead), ptrTime(deadAt)
	in.CreatedAt, in.UpdatedAt = fromMicros(created), fromMicros(updated)

	return in, nil
}

func (s *Store) PutInstance(ctx context.Context, in store.Instance) error {
	cfg, err := json.Marshal(in.Config)
	if err != nil {
		return err
	}
	// Update first: the common case is a spec change on an existing instance.
	res, err := s.execChange(ctx, `UPDATE instances SET mqdb_version = ?, config = ?, generation = ?, traceparent = ?, updated_at = ? WHERE database_id = ? AND run <> 'absent'`,
		in.MqdbVersion, string(cfg), in.Generation, in.Traceparent, micros(in.UpdatedAt), in.DatabaseID)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n > 0 {
		if _, err := s.exec(ctx, `UPDATE instances SET idle_after_s = ? WHERE database_id = ?`, in.Config.IdleAfterColumn(), in.DatabaseID); err != nil {
			return err
		}

		if in.Config.Replicated == nil || !*in.Config.Replicated { // no copy to speak of
			_, err = s.exec(ctx, `UPDATE instances SET replicated_at = NULL WHERE database_id = ?`, in.DatabaseID)
		}

		return err
	}

	_, err = s.execChange(ctx, `INSERT INTO instances (`+instCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, '', 0, '', '', '', NULL, NULL, ?, ?, ?, '', '', 0, 0, 0, NULL, NULL, NULL, NULL, NULL, 0, 0, '', '', NULL, NULL, '')`,
		in.DatabaseID, in.OrgID, in.MqdbVersion, string(cfg), in.Generation, in.DataKey, in.Run, in.Traceparent, micros(in.CreatedAt), micros(in.UpdatedAt))
	if err == store.ErrAlreadyExists {
		return store.ErrConflict // exists and is absent: a deleted instance cannot be revived
	}

	if err != nil {
		return err
	}

	_, err = s.exec(ctx, `UPDATE instances SET idle_after_s = ? WHERE database_id = ?`, in.Config.IdleAfterColumn(), in.DatabaseID)

	return err
}

func (s *Store) GetInstance(ctx context.Context, id ids.DatabaseID) (store.Instance, error) {
	return scanInstance(s.queryRow(ctx, `SELECT `+instCols+` FROM instances WHERE database_id = ?`, id))
}

func (s *Store) ListInstances(ctx context.Context, agentID string) ([]store.Instance, error) {
	rows, err := s.query(ctx, `SELECT `+instCols+` FROM instances WHERE agent_id = ? OR agent_id = '' ORDER BY created_at, database_id`, agentID)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanInstance)
}

func collect[T any](rows *sql.Rows, scan func(scanner) (T, error)) ([]T, error) {
	defer rows.Close()
	var out []T

	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}

	return out, rows.Err()
}

func (s *Store) ClaimInstance(ctx context.Context, id ids.DatabaseID, agentID string) error {
	res, err := s.execChange(ctx, `UPDATE instances SET agent_id = ? WHERE database_id = ? AND (agent_id = '' OR agent_id = ?)`, agentID, id, agentID)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}

	if _, err := s.GetInstance(ctx, id); err != nil {
		return err
	}

	return store.ErrConflict
}

func (s *Store) TakeOverInstance(ctx context.Context, id ids.DatabaseID, from string, to string, at time.Time) error {
	res, err := s.execChange(ctx, `UPDATE instances SET agent_id = ?, epoch = epoch + 1, observed_generation = 0, observed_key_epoch = 0, phase = '', addr = '', message = '', reported_at = NULL, move_to = '', updated_at = ?
		WHERE database_id = ? AND agent_id = ? AND run <> 'absent'`, to, micros(at), id, from)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrConflict
	}

	return nil
}

func (s *Store) SetInstanceMove(ctx context.Context, id ids.DatabaseID, from string, to string, at time.Time) error {
	return s.moved(s.execChange(ctx, `UPDATE instances SET move_to = ?, updated_at = ? WHERE database_id = ? AND agent_id = ? AND run <> 'absent'`, to, micros(at), id, from))
}

func (s *Store) FinishMove(ctx context.Context, id ids.DatabaseID, from string, epoch int64, at time.Time) error {
	// Expressions on the right see the row as it was: replica_epoch is the epoch being left.
	return s.moved(s.execChange(ctx, `UPDATE instances SET agent_id = move_to, move_to = '', replica_epoch = epoch, epoch = epoch + 1, replicated_at = ?,
		observed_generation = 0, observed_key_epoch = 0, phase = '', addr = '', message = '', reported_at = NULL, updated_at = ?
		WHERE database_id = ? AND agent_id = ? AND epoch = ? AND move_to <> '' AND run <> 'absent'`, micros(at), micros(at), id, from, epoch))
}

// moved turns an update that matched nothing into ErrConflict.
func (s *Store) moved(res sql.Result, err error) error {
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrConflict
	}

	return nil
}

func (s *Store) ReportInstance(ctx context.Context, id ids.DatabaseID, agentID string, r store.InstanceReport, at time.Time) error {
	// One transaction: a reader that sees the new phase sees the reading sent with it.
	return s.Tx(ctx, func(tx store.Store) error {
		return tx.(*Store).reportInstance(ctx, id, agentID, r, at)
	})
}

func (s *Store) reportInstance(ctx context.Context, id ids.DatabaseID, agentID string, r store.InstanceReport, at time.Time) error {
	// Waiters are signalled only when what they look at differs. Every agent is woken by a
	// signal, and most reports only say that nothing has changed.
	res, err := s.execChange(ctx, `UPDATE instances SET observed_generation = ?, observed_key_epoch = ?, phase = ?, addr = ?, message = ?, reported_at = ?
		WHERE database_id = ? AND agent_id = ? AND epoch = ? AND (observed_generation <> ? OR observed_key_epoch <> ? OR phase <> ? OR addr <> ? OR message <> ?)`,
		r.ObservedGeneration, r.ObservedKeyEpoch, r.Phase, r.Addr, r.Message, micros(at), id, agentID, r.Epoch,
		r.ObservedGeneration, r.ObservedKeyEpoch, r.Phase, r.Addr, r.Message)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n == 0 {
		res, err = s.exec(ctx, `UPDATE instances SET reported_at = ? WHERE database_id = ? AND agent_id = ? AND epoch = ?`, micros(at), id, agentID, r.Epoch)
		if err != nil {
			return err
		}
	}

	if n, _ := res.RowsAffected(); n > 0 {
		if r.Measure != nil {
			_, err = s.exec(ctx, `UPDATE instances SET store_bytes = ?, documents = ?, measured_at = ? WHERE database_id = ?`, r.Measure.StoreBytes, r.Measure.Documents, micros(at), id)

			if err == nil {
				// One reading a minute at most: a repeat within the minute replaces the earlier one.
				_, err = s.exec(ctx, `INSERT INTO db_metrics (database_id, sampled_at, store_bytes, documents, memory_bytes, cpu_micros) VALUES (?, ?, ?, ?, ?, ?)
					ON CONFLICT (database_id, sampled_at) DO UPDATE SET store_bytes = excluded.store_bytes, documents = excluded.documents, memory_bytes = excluded.memory_bytes, cpu_micros = excluded.cpu_micros`,
					id, micros(at.Truncate(time.Minute)), r.Measure.StoreBytes, r.Measure.Documents, r.Measure.MemoryBytes, r.Measure.CPUMicros)
			}
		}

		if err == nil && r.ReplicatedAt != nil {
			err = s.replicatedAt(ctx, id, *r.ReplicatedAt)
		}

		return err
	}

	if _, err := s.GetInstance(ctx, id); err != nil {
		return err
	}

	return store.ErrConflict
}

// replicatedAt records how fresh the copy of a database is. The first copy of an epoch changes
// the work list, so it is signalled; a fresher one of the same epoch does not.
func (s *Store) replicatedAt(ctx context.Context, id ids.DatabaseID, at time.Time) error {
	res, err := s.execChange(ctx, `UPDATE instances SET replicated_at = ?, replica_epoch = epoch WHERE database_id = ? AND (replicated_at IS NULL OR replica_epoch <> epoch)`, micros(at), id)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	_, err = s.exec(ctx, `UPDATE instances SET replicated_at = ? WHERE database_id = ?`, micros(at), id)

	return err
}

func (s *Store) ListOrgInstances(ctx context.Context, orgID ids.OrgID) ([]store.Instance, error) {
	rows, err := s.query(ctx, `SELECT `+instCols+` FROM instances WHERE org_id = ? AND run <> 'absent' ORDER BY created_at, database_id`, orgID)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanInstance)
}

func ptrInt(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}

	return &n.Int64
}

func (s *Store) SetInstanceRun(ctx context.Context, id ids.DatabaseID, run store.RunState, at time.Time) error {
	res, err := s.execChange(ctx, `UPDATE instances SET run = ?, updated_at = ? WHERE database_id = ? AND run <> 'absent' AND (? <> 'running' OR hold = '')`, run, micros(at), id, string(run))
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}

	in, err := s.GetInstance(ctx, id)
	if err != nil {
		return err
	}

	if in.Hold != "" && in.Run != store.RunAbsent && run == store.RunRunning {
		return store.ErrHeld
	}

	if in.Run == store.RunAbsent && run == store.RunAbsent {
		return nil
	}

	return store.ErrConflict
}

// HoldInstance stops an instance and keeps it stopped (see Instance.Hold). Holding a held
// instance for the same reason succeeds; for another reason, ErrHeld.
func (s *Store) HoldInstance(ctx context.Context, id ids.DatabaseID, why string, at time.Time) error {
	res, err := s.execChange(ctx, `UPDATE instances SET hold = ?, run = 'stopped', updated_at = ? WHERE database_id = ? AND run <> 'absent' AND (hold = '' OR hold = ?)`, why, micros(at), id, why)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}

	in, err := s.GetInstance(ctx, id)
	if err != nil {
		return err
	}

	if in.Run == store.RunAbsent {
		return store.ErrConflict
	}

	return store.ErrHeld
}

// ReleaseInstance lifts a hold. The instance stays stopped: the next query wakes it. Releasing
// an instance that is not held, or that is gone, succeeds.
func (s *Store) ReleaseInstance(ctx context.Context, id ids.DatabaseID, at time.Time) error {
	// What was measured before no longer holds, whatever the hold was for.
	_, err := s.execChange(ctx, `UPDATE instances SET hold = '', dead_bytes = NULL, dead_measured_at = NULL, updated_at = ? WHERE database_id = ? AND hold <> ''`, micros(at), id)
	return err
}

func (s *Store) SetInstanceDead(ctx context.Context, id ids.DatabaseID, bytes int64, at time.Time) error {
	return s.one(ctx, `UPDATE instances SET dead_bytes = ?, dead_measured_at = ? WHERE database_id = ?`, bytes, micros(at), id)
}

func (s *Store) SetInstanceCow(ctx context.Context, id, base ids.DatabaseID) error {
	return s.one(ctx, `UPDATE instances SET cow_of = ? WHERE database_id = ?`, base, id)
}

func (s *Store) ExpireBranchesOf(ctx context.Context, base ids.DatabaseID, at time.Time) (int, error) {
	res, err := s.execChange(ctx, `UPDATE databases SET expires_at = ?, version = version + 1, updated_at = ?
		WHERE deleted_at IS NULL AND expires_at IS NOT NULL AND id IN (SELECT database_id FROM instances WHERE cow_of = ? AND run <> 'absent')`, micros(at), micros(at), base)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()

	return int(n), err
}

func (s *Store) CountCowBranches(ctx context.Context, base ids.DatabaseID) (int, error) {
	var n int

	// The second count is the branches still being made: they have no instance marked yet, and the
	// source must be left alone from the moment one is asked for.
	err := s.queryRow(ctx, `SELECT
		(SELECT COUNT(*) FROM instances WHERE cow_of = ? AND run <> 'absent') +
		(SELECT COUNT(*) FROM databases d WHERE d.branched_from = ?
			AND EXISTS (SELECT 1 FROM operations o WHERE o.target = 'databases/' || d.id AND o.type = 'branch_database' AND o.state IN ('pending', 'running'))
			AND NOT EXISTS (SELECT 1 FROM instances i WHERE i.database_id = d.id AND i.cow_of <> ''))`, base, base).Scan(&n)

	return n, err
}

func (s *Store) ListMeasurable(ctx context.Context, before time.Time, maxBytes int64, limit int) ([]store.Instance, error) {
	rows, err := s.query(ctx, `SELECT `+instCols+` FROM instances
		WHERE run = 'stopped' AND phase = 'stopped' AND hold = '' AND agent_id <> '' AND cow_of = '' AND store_bytes IS NOT NULL AND store_bytes <= ?
		AND (dead_measured_at IS NULL OR dead_measured_at < ?)
		ORDER BY COALESCE(dead_measured_at, 0), database_id LIMIT ?`, maxBytes, micros(before), limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanInstance)
}

func (s *Store) TouchInstance(ctx context.Context, id ids.DatabaseID, at time.Time) error {
	return s.one(ctx, `UPDATE instances SET last_request_at = ? WHERE database_id = ?`, micros(at), id)
}

func (s *Store) ListIdleInstances(ctx context.Context, now time.Time, defaultIdle time.Duration, limit int) ([]store.Instance, error) {
	rows, err := s.query(ctx, `SELECT `+instCols+` FROM instances
		WHERE run = 'running' AND phase = 'running' AND idle_after_s >= 0
		AND COALESCE(last_request_at, reported_at, created_at) < CAST(? AS BIGINT) - (CASE WHEN idle_after_s = 0 THEN CAST(? AS BIGINT) ELSE idle_after_s * 1000000 END)
		ORDER BY COALESCE(last_request_at, reported_at, created_at), database_id LIMIT ?`, micros(now), defaultIdle.Microseconds(), limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanInstance)
}

func (s *Store) ListAlwaysOnStopped(ctx context.Context, limit int) ([]store.Instance, error) {
	rows, err := s.query(ctx, `SELECT `+instCols+` FROM instances WHERE run = 'stopped' AND hold = '' AND idle_after_s < 0 ORDER BY database_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanInstance)
}

func (s *Store) DeleteInstance(ctx context.Context, id ids.DatabaseID) error {
	// A branch made for a pull request is gone in days: its readings go with it, not seven days later.
	if _, err := s.exec(ctx, `DELETE FROM db_metrics WHERE database_id = ?`, id); err != nil {
		return err
	}

	if err := s.DeleteSearches(ctx, id); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `DELETE FROM alerts WHERE database_id = ?`, id); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `DELETE FROM checks WHERE database_id = ?`, id); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `DELETE FROM saved_queries WHERE database_id = ?`, id); err != nil {
		return err
	}

	_, err := s.execChange(ctx, `DELETE FROM instances WHERE database_id = ?`, id)

	return err
}

func (s *Store) BeginKeyRotation(ctx context.Context, id ids.DatabaseID, next string, revokeOld bool, at time.Time) (store.Instance, error) {
	revoke := 0
	if revokeOld {
		revoke = 1
	}

	res, err := s.execChange(ctx, `UPDATE instances SET next_data_key = ?, revoke_old = ?, key_epoch = key_epoch + 1, updated_at = ?
		WHERE database_id = ? AND run <> 'absent' AND next_data_key = ''`, next, revoke, micros(at), id)
	if err != nil {
		return store.Instance{}, err
	}

	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := s.GetInstance(ctx, id); err != nil {
			return store.Instance{}, err
		}

		return store.Instance{}, store.ErrConflict
	}

	return s.GetInstance(ctx, id)
}

// The new key is current only once the agent has applied the epoch that added it, so the
// gateway never presents a key the instance does not know yet. The epoch moves again so the
// agent applies the final set (without the old key, when it was revoked).
func (s *Store) PromoteStagedKeys(ctx context.Context, at time.Time) ([]ids.DatabaseID, error) {
	rows, err := s.query(ctx, `UPDATE instances SET
			prev_data_key = CASE WHEN revoke_old = 1 THEN '' ELSE data_key END,
			data_key = next_data_key, next_data_key = '', revoke_old = 0,
			key_epoch = key_epoch + 1, keys_rotated_at = ?, updated_at = ?
		WHERE next_data_key <> '' AND observed_key_epoch >= key_epoch AND run <> 'absent'
		RETURNING database_id`, micros(at), micros(at))
	if err != nil {
		return nil, err
	}

	return s.changedIDs(ctx, rows)
}

func (s *Store) ExpirePreviousKeys(ctx context.Context, before, at time.Time) ([]ids.DatabaseID, error) {
	rows, err := s.query(ctx, `UPDATE instances SET prev_data_key = '', key_epoch = key_epoch + 1, updated_at = ?
		WHERE prev_data_key <> '' AND keys_rotated_at < ? AND run <> 'absent'
		RETURNING database_id`, micros(at), micros(before))
	if err != nil {
		return nil, err
	}

	return s.changedIDs(ctx, rows)
}

// changedIDs collects the ids an UPDATE ... RETURNING wrote, and signals if there were any.
func (s *Store) changedIDs(ctx context.Context, rows *sql.Rows) ([]ids.DatabaseID, error) {
	found, err := collectIDs(rows)
	if err == nil && len(found) > 0 {
		s.changed(ctx)
	}

	return ids.DatabaseIDs(found), err
}

func collectIDs(rows *sql.Rows) ([]string, error) {
	return collect(rows, func(r scanner) (string, error) {
		var id string
		return id, r.Scan(&id)
	})
}
