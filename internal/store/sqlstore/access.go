package sqlstore

import (
	"context"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

func (s *Store) SetOrgMemberAccess(ctx context.Context, orgID ids.OrgID, a store.Access) error {
	return s.one(ctx, `UPDATE orgs SET member_access = ? WHERE id = ?`, a, orgID)
}

func (s *Store) ListDatabaseAccess(ctx context.Context, orgID ids.OrgID, userID string) (map[ids.DatabaseID]store.Access, error) {
	rows, err := s.query(ctx, `WITH RECURSIVE given (id, access) AS (
			SELECT database_id, access FROM database_access WHERE org_id = ? AND user_id = ?
			UNION ALL
			SELECT d.id, g.access FROM databases d JOIN given g ON d.branched_from = g.id WHERE d.org_id = ?
		) SELECT id, access FROM given`, orgID, userID, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[ids.DatabaseID]store.Access{}

	for rows.Next() {
		var id ids.DatabaseID
		var a store.Access

		if err := rows.Scan(&id, &a); err != nil {
			return nil, err
		}
		out[id] = a
	}

	return out, rows.Err()
}

// accessRoot is the database whose access goes for the one given: itself, or what the branch it is
// was made from. Its parameters are the database and the organization, twice the latter.
const accessRoot = `WITH RECURSIVE up (id, source) AS (
		SELECT id, branched_from FROM databases WHERE id = ? AND org_id = ?
		UNION ALL
		SELECT d.id, d.branched_from FROM databases d JOIN up ON d.id = up.source WHERE d.org_id = ?
	) SELECT id FROM up WHERE source = ''`

func (s *Store) ListAccessTo(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID) (map[string]store.Access, error) {
	rows, err := s.query(ctx, `SELECT user_id, access FROM database_access WHERE org_id = ? AND database_id IN (`+accessRoot+`)`, orgID, id, orgID, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]store.Access{}

	for rows.Next() {
		var user string
		var a store.Access

		if err := rows.Scan(&user, &a); err != nil {
			return nil, err
		}
		out[user] = a
	}

	return out, rows.Err()
}

func (s *Store) PutDatabaseAccess(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID, userID string, a store.Access, at time.Time) error {
	_, err := s.exec(ctx, `INSERT INTO database_access (org_id, database_id, user_id, access, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (database_id, user_id) DO UPDATE SET access = excluded.access, updated_at = excluded.updated_at`, orgID, id, userID, a, micros(at))

	return err
}

func (s *Store) DeleteDatabaseAccess(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID, userID string) error {
	return s.one(ctx, `DELETE FROM database_access WHERE org_id = ? AND database_id = ? AND user_id = ?`, orgID, id, userID)
}

func (s *Store) CopyDatabaseAccess(ctx context.Context, orgID ids.OrgID, from, to ids.DatabaseID, at time.Time) error {
	given, err := s.ListAccessTo(ctx, orgID, from)
	if err != nil {
		return err
	}

	for user, a := range given {
		if err := s.PutDatabaseAccess(ctx, orgID, to, user, a, at); err != nil {
			return err
		}
	}

	return nil
}
