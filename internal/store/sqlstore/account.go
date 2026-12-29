package sqlstore

import (
	"context"
	"github.com/harehare/marquire/internal/ids"

	"github.com/harehare/marquire/internal/store"
)

// DeleteUser removes the user and everything that is only about them. The audit log keeps the
// user's id and nothing else. Call it inside a transaction.
func (s *Store) DeleteUser(ctx context.Context, userID, email string) error {
	if _, err := s.exec(ctx, `DELETE FROM invitations WHERE invited_by = ? OR email = ?`, userID, email); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `DELETE FROM oauth_secrets WHERE grant_id IN (SELECT id FROM oauth_grants WHERE user_id = ?)`, userID); err != nil {
		return err
	}

	for _, table := range []string{"oauth_grants", "tokens", "memberships", "recovery_codes", "email_tokens", "identities", "ci_trusts", "branch_writers", "notification_mutes", "database_access"} {
		if _, err := s.exec(ctx, `DELETE FROM `+table+` WHERE user_id = ?`, userID); err != nil {
			return err
		}
	}

	// What they asked to have reviewed goes, and what they approved is no longer approved.
	if _, err := s.exec(ctx, `DELETE FROM reviews WHERE requested_by = ?`, userID); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `UPDATE reviews SET approved_by = '' WHERE approved_by = ?`, userID); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `DELETE FROM saved_queries WHERE user_id = ? AND shared = 0`, userID); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `UPDATE saved_queries SET user_id = '' WHERE user_id = ?`, userID); err != nil {
		return err
	}

	return s.one(ctx, `DELETE FROM users WHERE id = ?`, userID)
}

// RetireOrg removes everyone from an organization and empties it. The row itself stays, renamed,
// because operations and deleted databases point at it and jobs may still be removing its data.
// Call it inside a transaction.
func (s *Store) RetireOrg(ctx context.Context, orgID ids.OrgID) error {
	if _, err := s.exec(ctx, `DELETE FROM webhook_deliveries WHERE webhook_id IN (SELECT id FROM webhooks WHERE org_id = ?)`, orgID); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `DELETE FROM oauth_secrets WHERE grant_id IN (SELECT id FROM oauth_grants WHERE org_id = ?)`, orgID); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `DELETE FROM identities WHERE provider = ?`, "oidc:"+string(orgID)); err != nil {
		return err
	}

	for _, table := range []string{"oauth_grants", "webhooks", "backup_policies", "maintenance_windows", "invitations", "usage_alerts", "alerts", "idempotency_keys", "tokens", "checks", "saved_queries", "org_sso", "ci_trusts", "database_access", "memberships"} {
		if _, err := s.exec(ctx, `DELETE FROM `+table+` WHERE org_id = ?`, orgID); err != nil {
			return err
		}
	}

	return s.one(ctx, `UPDATE orgs SET name = ? WHERE id = ?`, "deleted-"+orgID, orgID)
}

// ListOrgBackups lists every backup of the organization, including those of deleted databases.
func (s *Store) ListOrgBackups(ctx context.Context, orgID ids.OrgID) ([]store.Backup, error) {
	rows, err := s.query(ctx, `SELECT `+backupCols+` FROM backups WHERE org_id = ? ORDER BY created_at, id`, orgID)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanBackup)
}
