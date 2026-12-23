package sqlstore

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

const trustCols = `id, org_id, user_id, repository, repository_id, ref, environment, scopes, database_ids, created_at, last_used_at`

func scanTrust(r scanner) (store.CITrust, error) {
	var t store.CITrust
	var scopes, dbs string
	var created int64
	var used sql.NullInt64

	if err := r.Scan(&t.ID, &t.OrgID, &t.UserID, &t.Repository, &t.RepositoryID, &t.Ref, &t.Environment, &scopes, &dbs, &created, &used); err != nil {
		return t, notFound(err)
	}
	t.Scopes, t.DatabaseIDs = strings.Split(scopes, ","), ids.DatabaseIDs(strings.Split(dbs, ","))
	t.CreatedAt, t.LastUsedAt = fromMicros(created), ptrTime(used)

	return t, nil
}

func (s *Store) CreateCITrust(ctx context.Context, t store.CITrust) error {
	_, err := s.exec(ctx, `INSERT INTO ci_trusts (`+trustCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.OrgID, t.UserID, t.Repository, t.RepositoryID, t.Ref, t.Environment, strings.Join(t.Scopes, ","), strings.Join(ids.Strings(t.DatabaseIDs), ","), micros(t.CreatedAt), nullMicros(t.LastUsedAt))

	return err
}

func (s *Store) GetCITrust(ctx context.Context, id string) (store.CITrust, error) {
	return scanTrust(s.queryRow(ctx, `SELECT `+trustCols+` FROM ci_trusts WHERE id = ?`, id))
}

func (s *Store) ListCITrusts(ctx context.Context, orgID ids.OrgID) ([]store.CITrust, error) {
	rows, err := s.query(ctx, `SELECT `+trustCols+` FROM ci_trusts WHERE org_id = ? ORDER BY created_at, id`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.CITrust

	for rows.Next() {
		t, err := scanTrust(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}

	return out, rows.Err()
}

func (s *Store) DeleteCITrust(ctx context.Context, orgID ids.OrgID, id string, at time.Time) error {
	if err := s.one(ctx, `DELETE FROM ci_trusts WHERE id = ? AND org_id = ?`, id, orgID); err != nil {
		return err
	}
	_, err := s.exec(ctx, `UPDATE tokens SET revoked_at = ? WHERE grant_id = ? AND kind = ? AND revoked_at IS NULL`, micros(at), id, store.TokenCI)

	return err
}

// UseCITrust notes a use and pins the repository's ID if none is yet: ErrNotFound if the trust is
// gone or is pinned to another.
func (s *Store) UseCITrust(ctx context.Context, id, repositoryID string, at time.Time) error {
	return s.one(ctx, `UPDATE ci_trusts SET repository_id = ?, last_used_at = ? WHERE id = ? AND repository_id IN ('', ?)`, repositoryID, micros(at), id, repositoryID)
}
