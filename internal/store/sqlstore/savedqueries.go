package sqlstore

import (
	"context"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

const savedSelect = `SELECT q.id, q.org_id, q.database_id, q.user_id, q.name, q.query, q.shared, q.created_at, q.updated_at, COALESCE(u.email, '')
	FROM saved_queries q LEFT JOIN memberships m ON m.org_id = q.org_id AND m.user_id = q.user_id LEFT JOIN users u ON u.id = m.user_id`

func scanSaved(r scanner) (store.SavedQuery, error) {
	var q store.SavedQuery
	var shared, created, updated int64

	if err := r.Scan(&q.ID, &q.OrgID, &q.DatabaseID, &q.UserID, &q.Name, &q.Query, &shared, &created, &updated, &q.Author); err != nil {
		return q, notFound(err)
	}
	q.Shared, q.CreatedAt, q.UpdatedAt = shared != 0, fromMicros(created), fromMicros(updated)

	return q, nil
}

func flag(b bool) int {
	if b {
		return 1
	}

	return 0
}

func (s *Store) CreateSavedQuery(ctx context.Context, q store.SavedQuery) error {
	_, err := s.exec(ctx, `INSERT INTO saved_queries (id, org_id, database_id, user_id, name, query, shared, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		q.ID, q.OrgID, q.DatabaseID, q.UserID, q.Name, q.Query, flag(q.Shared), micros(q.CreatedAt), micros(q.UpdatedAt))

	return err
}

func (s *Store) GetSavedQuery(ctx context.Context, dbID ids.DatabaseID, id string) (store.SavedQuery, error) {
	return scanSaved(s.queryRow(ctx, savedSelect+` WHERE q.id = ? AND q.database_id = ?`, id, dbID))
}

func (s *Store) ListSavedQueries(ctx context.Context, dbID ids.DatabaseID, userID string) ([]store.SavedQuery, error) {
	rows, err := s.query(ctx, savedSelect+` WHERE q.database_id = ? AND (q.user_id = ? OR q.shared = 1) ORDER BY LOWER(q.name), q.id`, dbID, userID)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanSaved)
}

func (s *Store) UpdateSavedQuery(ctx context.Context, q store.SavedQuery) error {
	if !q.Shared {
		if err := s.dropCheck(ctx, q.ID); err != nil {
			return err
		}
	}

	return s.one(ctx, `UPDATE saved_queries SET name = ?, query = ?, shared = ?, updated_at = ? WHERE id = ?`, q.Name, q.Query, flag(q.Shared), micros(q.UpdatedAt), q.ID)
}

func (s *Store) DeleteSavedQuery(ctx context.Context, id string) error {
	if err := s.dropCheck(ctx, id); err != nil {
		return err
	}

	return s.one(ctx, `DELETE FROM saved_queries WHERE id = ?`, id)
}

func (s *Store) dropCheck(ctx context.Context, id string) error {
	_, err := s.exec(ctx, `DELETE FROM checks WHERE check_id = ?`, id)
	return err
}
