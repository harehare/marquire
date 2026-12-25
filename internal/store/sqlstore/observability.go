package sqlstore

import (
	"context"
	"database/sql"
	"github.com/harehare/marquire/internal/ids"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/store"
)

func (s *Store) TouchAgent(ctx context.Context, id string, at time.Time) error {
	res, err := s.exec(ctx, `UPDATE agents SET last_seen_at = ? WHERE id = ?`, micros(at), id)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}

	_, err = s.exec(ctx, `INSERT INTO agents (id, first_seen_at, last_seen_at) VALUES (?, ?, ?)`, id, micros(at), micros(at))
	if err == store.ErrAlreadyExists { // two first polls raced; the other one inserted
		return s.one(ctx, `UPDATE agents SET last_seen_at = ? WHERE id = ?`, micros(at), id)
	}

	return err
}

func (s *Store) SetAgentCapacity(ctx context.Context, id string, freeBytes int64, maxDatabases int) error {
	_, err := s.exec(ctx, `UPDATE agents SET free_bytes = ?, max_databases = ? WHERE id = ?`, freeBytes, maxDatabases, id)
	return err
}

func (s *Store) ListAgents(ctx context.Context) ([]store.Agent, error) {
	rows, err := s.query(ctx, `SELECT id, first_seen_at, last_seen_at, free_bytes, max_databases,
		(SELECT COUNT(*) FROM instances i WHERE i.agent_id = agents.id AND i.run <> 'absent') FROM agents ORDER BY id`)
	if err != nil {
		return nil, err
	}

	return collect(rows, func(r scanner) (store.Agent, error) {
		var a store.Agent

		var first, last int64
		if err := r.Scan(&a.ID, &first, &last, &a.FreeBytes, &a.MaxDatabases, &a.Databases); err != nil {
			return a, err
		}
		a.FirstSeen, a.LastSeen = fromMicros(first), fromMicros(last)

		return a, nil
	})
}

func (s *Store) OperationStats(ctx context.Context) (map[store.OperationState]int, *time.Time, error) {
	rows, err := s.query(ctx, `SELECT state, count(*) FROM operations GROUP BY state`)
	if err != nil {
		return nil, nil, err
	}
	by := map[store.OperationState]int{}

	by2, err := collect(rows, func(r scanner) ([2]any, error) {
		var st string
		var n int
		err := r.Scan(&st, &n)

		return [2]any{st, n}, err
	})
	if err != nil {
		return nil, nil, err
	}

	for _, kv := range by2 {
		by[store.OperationState(kv[0].(string))] = kv[1].(int)
	}

	var oldest sql.NullInt64
	if err := s.queryRow(ctx, `SELECT min(created_at) FROM operations WHERE state IN ('pending', 'running')`).Scan(&oldest); err != nil {
		return nil, nil, err
	}

	return by, ptrTime(oldest), nil
}

func (s *Store) InstanceStats(ctx context.Context) (map[string]int, error) {
	rows, err := s.query(ctx, `SELECT CASE WHEN phase = '' THEN 'unknown' ELSE phase END, count(*) FROM instances GROUP BY 1`)
	if err != nil {
		return nil, err
	}

	kv, err := collect(rows, func(r scanner) ([2]any, error) {
		var p string
		var n int
		err := r.Scan(&p, &n)

		return [2]any{p, n}, err
	})
	if err != nil {
		return nil, err
	}

	out := map[string]int{}
	for _, e := range kv {
		out[e[0].(string)] = e[1].(int)
	}

	return out, nil
}

func (s *Store) AppendAudit(ctx context.Context, e store.AuditEvent) (store.AuditEvent, error) {
	err := s.Tx(ctx, func(tx store.Store) error {
		t := tx.(*Store)

		lock := ""
		if t.d == postgres {
			lock = " FOR UPDATE" // serialize appenders; SQLite's write lock already does
		}
		var seq int64

		var prev string
		if err := t.queryRow(ctx, `SELECT seq, hash FROM audit_head WHERE id = 1`+lock).Scan(&seq, &prev); err != nil {
			return err
		}
		e.Seq, e.PrevHash = seq+1, prev

		e.Hash = store.AuditHash(e)
		if _, err := t.exec(ctx, `INSERT INTO audit_log (seq, at, org_id, actor, action, target, detail, prev_hash, hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			e.Seq, micros(e.At), e.OrgID, e.Actor, e.Action, e.Target, e.Detail, e.PrevHash, e.Hash); err != nil {
			return err
		}

		return t.one(ctx, `UPDATE audit_head SET seq = ?, hash = ? WHERE id = 1 AND seq = ?`, e.Seq, e.Hash, seq)
	})

	return e, err
}

func (s *Store) AuditStart(ctx context.Context) (seq int64, hash string, err error) {
	err = s.queryRow(ctx, `SELECT seq, hash FROM audit_start WHERE id = 1`).Scan(&seq, &hash)
	return seq, hash, err
}

func (s *Store) PruneAudit(ctx context.Context, before, now time.Time) (removed int64, err error) {
	err = s.Tx(ctx, func(tx store.Store) error {
		t := tx.(*Store)

		start, _, err := t.AuditStart(ctx)
		if err != nil {
			return err
		}

		// Up to the first entry to keep, or all of them. Entries made meanwhile come after it.
		var last sql.NullInt64
		if err := t.queryRow(ctx, `SELECT COALESCE((SELECT min(seq) - 1 FROM audit_log WHERE at >= ?), (SELECT max(seq) FROM audit_log))`, micros(before)).Scan(&last); err != nil {
			return err
		}

		if !last.Valid || last.Int64 <= start {
			return nil
		}

		var hash string
		if err := t.queryRow(ctx, `SELECT hash FROM audit_log WHERE seq = ?`, last.Int64).Scan(&hash); err != nil {
			return err
		}
		// Of several processes that prune at once, one moves the start.
		res, err := t.exec(ctx, `UPDATE audit_start SET seq = ?, hash = ? WHERE id = 1 AND seq = ?`, last.Int64, hash, start)
		if err != nil {
			return err
		}

		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}

		res, err = t.exec(ctx, `DELETE FROM audit_log WHERE seq <= ?`, last.Int64)
		if err != nil {
			return err
		}

		if removed, err = res.RowsAffected(); err != nil {
			return err
		}

		_, err = t.AppendAudit(ctx, store.AuditEvent{At: now, Actor: "system", Action: store.AuditLogPrune, Target: "audit-log", Detail: store.PruneNote(last.Int64, hash)})

		return err
	})
	if err != nil {
		return 0, err
	}

	return removed, nil
}

func (s *Store) DeleteStale(ctx context.Context, before time.Time) error {
	if _, err := s.exec(ctx, `DELETE FROM email_tokens WHERE expires_at < ?`, micros(before)); err != nil {
		return err
	}
	_, err := s.exec(ctx, `DELETE FROM idempotency_keys WHERE created_at < ?`, micros(before))

	return err
}

func (s *Store) ListOrgAudit(ctx context.Context, orgID ids.OrgID, action string, p store.Page) ([]store.AuditEvent, *store.Cursor, error) {
	q := `SELECT seq, at, org_id, actor, action, target, detail, prev_hash, hash FROM audit_log WHERE org_id = ?`
	args := []any{orgID}

	if action != "" {
		// The action is a prefix such as "token."; "_" and "%" are escaped so they match themselves.
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(action)
		q += ` AND action LIKE ? ESCAPE '\'`
		args = append(args, esc+"%")
	}

	if p.After != nil {
		seq, err := strconv.ParseInt(p.After.ID, 10, 64)
		if err != nil {
			return nil, nil, store.ErrNotFound
		}
		q += ` AND seq < ?`
		args = append(args, seq)
	}
	q += ` ORDER BY seq DESC LIMIT ?`
	args = append(args, p.Size+1)

	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}

	items, err := collect(rows, func(r scanner) (store.AuditEvent, error) {
		var e store.AuditEvent

		var at int64
		if err := r.Scan(&e.Seq, &at, &e.OrgID, &e.Actor, &e.Action, &e.Target, &e.Detail, &e.PrevHash, &e.Hash); err != nil {
			return e, err
		}
		e.At = fromMicros(at)

		return e, nil
	})
	if err != nil {
		return nil, nil, err
	}
	var next *store.Cursor

	if len(items) > p.Size {
		items = items[:p.Size]
		last := items[len(items)-1]
		next = &store.Cursor{CreatedAt: last.At, ID: strconv.FormatInt(last.Seq, 10)}
	}

	return items, next, nil
}

func (s *Store) ListAudit(ctx context.Context, after int64, limit int) ([]store.AuditEvent, error) {
	rows, err := s.query(ctx, `SELECT seq, at, org_id, actor, action, target, detail, prev_hash, hash FROM audit_log WHERE seq > ? ORDER BY seq LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, func(r scanner) (store.AuditEvent, error) {
		var e store.AuditEvent

		var at int64
		if err := r.Scan(&e.Seq, &at, &e.OrgID, &e.Actor, &e.Action, &e.Target, &e.Detail, &e.PrevHash, &e.Hash); err != nil {
			return e, err
		}
		e.At = fromMicros(at)

		return e, nil
	})
}
