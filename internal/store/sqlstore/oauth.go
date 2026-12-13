package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/harehare/marquire/internal/ids"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/store"
)

func (s *Store) CreateOAuthClient(ctx context.Context, c store.OAuthClient) error {
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `INSERT INTO oauth_clients (id, name, redirect_uris, created_at) VALUES (?, ?, ?, ?)`, c.ID, c.Name, string(uris), micros(c.CreatedAt))

	return err
}

func (s *Store) GetOAuthClient(ctx context.Context, id string) (store.OAuthClient, error) {
	var c store.OAuthClient
	var uris string
	var created int64

	if err := s.queryRow(ctx, `SELECT id, name, redirect_uris, created_at FROM oauth_clients WHERE id = ?`, id).Scan(&c.ID, &c.Name, &uris, &created); err != nil {
		return c, notFound(err)
	}
	c.CreatedAt = fromMicros(created)

	return c, json.Unmarshal([]byte(uris), &c.RedirectURIs)
}

const grantCols = `id, user_id, org_id, client_id, client_name, scopes, database_ids, created_at, last_used_at, revoked_at`

func scanGrant(r scanner) (store.OAuthGrant, error) {
	var g store.OAuthGrant
	var scopes, dbs string
	var created int64

	var used, revoked sql.NullInt64
	if err := r.Scan(&g.ID, &g.UserID, &g.OrgID, &g.ClientID, &g.ClientName, &scopes, &dbs, &created, &used, &revoked); err != nil {
		return g, notFound(err)
	}

	g.Scopes = strings.Split(scopes, ",")
	if dbs != "" {
		g.DatabaseIDs = ids.DatabaseIDs(strings.Split(dbs, ","))
	}
	g.CreatedAt, g.LastUsedAt, g.RevokedAt = fromMicros(created), ptrTime(used), ptrTime(revoked)

	return g, nil
}

func (s *Store) CreateOAuthGrant(ctx context.Context, g store.OAuthGrant) error {
	_, err := s.exec(ctx, `INSERT INTO oauth_grants (`+grantCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		g.ID, g.UserID, g.OrgID, g.ClientID, g.ClientName, strings.Join(g.Scopes, ","), strings.Join(ids.Strings(g.DatabaseIDs), ","), micros(g.CreatedAt),
		nullMicros(g.LastUsedAt), nullMicros(g.RevokedAt))

	return err
}

func (s *Store) GetOAuthGrant(ctx context.Context, id string) (store.OAuthGrant, error) {
	return scanGrant(s.queryRow(ctx, `SELECT `+grantCols+` FROM oauth_grants WHERE id = ?`, id))
}

func (s *Store) ListOAuthGrants(ctx context.Context, userID string) ([]store.OAuthGrant, error) {
	rows, err := s.query(ctx, `SELECT `+grantCols+` FROM oauth_grants WHERE user_id = ? AND revoked_at IS NULL AND last_used_at IS NOT NULL ORDER BY created_at DESC, id DESC LIMIT 100`, userID)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanGrant)
}

func (s *Store) TouchOAuthGrant(ctx context.Context, id string, at time.Time) error {
	return s.one(ctx, `UPDATE oauth_grants SET last_used_at = ? WHERE id = ?`, micros(at), id)
}

func (s *Store) RevokeOAuthGrant(ctx context.Context, id string, at time.Time) error {
	if _, err := s.exec(ctx, `UPDATE oauth_grants SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, micros(at), id); err != nil {
		return err
	}
	_, err := s.exec(ctx, `UPDATE tokens SET revoked_at = ? WHERE grant_id = ? AND revoked_at IS NULL`, micros(at), id)

	return err
}

func (s *Store) CreateOAuthSecret(ctx context.Context, v store.OAuthSecret) error {
	_, err := s.exec(ctx, `INSERT INTO oauth_secrets (id, kind, grant_id, hash, redirect_uri, challenge, expires_at, used_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.Kind, v.GrantID, v.Hash, v.RedirectURI, v.Challenge, micros(v.ExpiresAt), nullMicros(v.UsedAt))

	return err
}

func (s *Store) GetOAuthSecret(ctx context.Context, id string) (store.OAuthSecret, error) {
	var v store.OAuthSecret
	var expires int64
	var used sql.NullInt64

	err := s.queryRow(ctx, `SELECT id, kind, grant_id, hash, redirect_uri, challenge, expires_at, used_at FROM oauth_secrets WHERE id = ?`, id).
		Scan(&v.ID, &v.Kind, &v.GrantID, &v.Hash, &v.RedirectURI, &v.Challenge, &expires, &used)
	if err != nil {
		return v, notFound(err)
	}
	v.ExpiresAt, v.UsedAt = fromMicros(expires), ptrTime(used)

	return v, nil
}

func (s *Store) ConsumeOAuthSecret(ctx context.Context, id string, at time.Time) error {
	return s.one(ctx, `UPDATE oauth_secrets SET used_at = ? WHERE id = ? AND used_at IS NULL`, micros(at), id)
}

func (s *Store) DeleteExpiredGrantTokens(ctx context.Context, grantID string, now time.Time) error {
	_, err := s.exec(ctx, `DELETE FROM tokens WHERE grant_id = ? AND expires_at <= ?`, grantID, micros(now))
	return err
}

func (s *Store) CleanOAuth(ctx context.Context, now time.Time) error {
	if _, err := s.exec(ctx, `DELETE FROM oauth_secrets WHERE expires_at <= ?`, micros(now)); err != nil {
		return err
	}
	// A grant with no secret left was never redeemed, or can no longer be refreshed.
	if _, err := s.exec(ctx, `DELETE FROM oauth_grants WHERE created_at <= ? AND NOT EXISTS (SELECT 1 FROM oauth_secrets WHERE grant_id = oauth_grants.id)`, micros(now.Add(-time.Hour))); err != nil {
		return err
	}
	_, err := s.exec(ctx, `DELETE FROM oauth_clients WHERE created_at <= ? AND NOT EXISTS (SELECT 1 FROM oauth_grants WHERE client_id = oauth_clients.id)`, micros(now.AddDate(0, -1, 0)))

	return err
}
