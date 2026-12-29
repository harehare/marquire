package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/harehare/marquire/internal/ids"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/store"
)

type scanner interface{ Scan(dest ...any) error }

func (s *Store) count(ctx context.Context, q string, args ...any) (int, error) {
	var n int
	err := s.queryRow(ctx, q, args...).Scan(&n)

	return n, err
}

func (s *Store) one(ctx context.Context, q string, args ...any) error {
	res, err := s.exec(ctx, q, args...)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrNotFound
	}

	return nil
}

// list runs a keyset query and scans each row with scan.
func list[T any](s *Store, ctx context.Context, q string, args []any, size int, scan func(scanner) (T, error), cur func(T) store.Cursor) ([]T, *store.Cursor, error) {
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []T

	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, v)
	}

	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	out, next := trim(out, size, cur)

	return out, next, nil
}

// Users

const userCols = `id, email, password_hash, email_verified_at, mfa_secret, mfa_enabled_at, mfa_last_step, created_at, no_password, suspended`

func scanUser(r scanner) (store.User, error) {
	var u store.User
	var verified, mfaOn sql.NullInt64
	var secret sql.NullString

	var created int64
	if err := r.Scan(&u.ID, &u.Email, &u.PasswordHash, &verified, &secret, &mfaOn, &u.MFALastStep, &created, &u.NoPassword, &u.Suspended); err != nil {
		return u, notFound(err)
	}
	u.EmailVerifiedAt, u.MFAEnabledAt, u.MFASecret, u.CreatedAt = ptrTime(verified), ptrTime(mfaOn), secret.String, fromMicros(created)

	return u, nil
}

func (s *Store) CreateUser(ctx context.Context, u store.User) error {
	_, err := s.exec(ctx, `INSERT INTO users (id, email, password_hash, email_verified_at, created_at, no_password) VALUES (?, ?, ?, ?, ?, ?)`,
		u.ID, u.Email, u.PasswordHash, nullMicros(u.EmailVerifiedAt), micros(u.CreatedAt), u.NoPassword)

	return err
}

func (s *Store) GetUser(ctx context.Context, id string) (store.User, error) {
	return scanUser(s.queryRow(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

func (s *Store) GetUserByEmail(ctx context.Context, email string) (store.User, error) {
	return scanUser(s.queryRow(ctx, `SELECT `+userCols+` FROM users WHERE email = ?`, email))
}

func (s *Store) SetUserSuspended(ctx context.Context, userID string, suspended bool) error {
	return s.one(ctx, `UPDATE users SET suspended = ? WHERE id = ?`, suspended, userID)
}

func (s *Store) MarkEmailVerified(ctx context.Context, userID string, at time.Time) error {
	return s.one(ctx, `UPDATE users SET email_verified_at = COALESCE(email_verified_at, ?) WHERE id = ?`, micros(at), userID)
}

func (s *Store) SetPassword(ctx context.Context, userID, hash string) error {
	return s.one(ctx, `UPDATE users SET password_hash = ?, no_password = ? WHERE id = ?`, hash, false, userID)
}

func (s *Store) DisablePassword(ctx context.Context, userID, hash string) error {
	return s.one(ctx, `UPDATE users SET password_hash = ?, no_password = ? WHERE id = ?`, hash, true, userID)
}

// Identities

func scanIdentity(r scanner) (store.Identity, error) {
	var i store.Identity

	var created int64
	if err := r.Scan(&i.Provider, &i.Subject, &i.UserID, &i.Email, &created); err != nil {
		return i, notFound(err)
	}
	i.CreatedAt = fromMicros(created)

	return i, nil
}

func (s *Store) CreateIdentity(ctx context.Context, i store.Identity) error {
	_, err := s.exec(ctx, `INSERT INTO identities (provider, subject, user_id, email, created_at) VALUES (?, ?, ?, ?, ?)`,
		i.Provider, i.Subject, i.UserID, i.Email, micros(i.CreatedAt))

	return err
}

func (s *Store) GetIdentity(ctx context.Context, provider, subject string) (store.Identity, error) {
	return scanIdentity(s.queryRow(ctx, `SELECT provider, subject, user_id, email, created_at FROM identities WHERE provider = ? AND subject = ?`, provider, subject))
}

func (s *Store) ListIdentities(ctx context.Context, userID string) ([]store.Identity, error) {
	rows, err := s.query(ctx, `SELECT provider, subject, user_id, email, created_at FROM identities WHERE user_id = ? ORDER BY provider`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Identity

	for rows.Next() {
		i, err := scanIdentity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}

	return out, rows.Err()
}

func (s *Store) DeleteIdentity(ctx context.Context, userID, provider string) error {
	return s.one(ctx, `DELETE FROM identities WHERE user_id = ? AND provider = ?`, userID, provider)
}

// MFA

func (s *Store) SetMFASecret(ctx context.Context, userID, sealed string) error {
	res, err := s.exec(ctx, `UPDATE users SET mfa_secret = ? WHERE id = ? AND mfa_enabled_at IS NULL`, sealed, userID)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrConflict
	}

	return nil
}

func (s *Store) EnableMFA(ctx context.Context, userID string, at time.Time, hashes []string) error {
	if err := s.one(ctx, `UPDATE users SET mfa_enabled_at = ?, mfa_last_step = 0 WHERE id = ? AND mfa_secret IS NOT NULL AND mfa_enabled_at IS NULL`, micros(at), userID); err != nil {
		return err
	}

	return s.ReplaceRecoveryCodes(ctx, userID, hashes)
}

func (s *Store) DisableMFA(ctx context.Context, userID string) error {
	if _, err := s.exec(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return err
	}

	return s.one(ctx, `UPDATE users SET mfa_secret = NULL, mfa_enabled_at = NULL, mfa_last_step = 0 WHERE id = ?`, userID)
}

func (s *Store) ReplaceRecoveryCodes(ctx context.Context, userID string, hashes []string) error {
	if _, err := s.exec(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return err
	}

	for _, h := range hashes {
		if _, err := s.exec(ctx, `INSERT INTO recovery_codes (user_id, hash) VALUES (?, ?)`, userID, h); err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) AdvanceMFAStep(ctx context.Context, userID string, step int64) (bool, error) {
	res, err := s.exec(ctx, `UPDATE users SET mfa_last_step = ? WHERE id = ? AND mfa_last_step < ?`, step, userID, step)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()

	return n > 0, nil
}

func (s *Store) UseRecoveryCode(ctx context.Context, userID, hash string, at time.Time) (bool, error) {
	res, err := s.exec(ctx, `UPDATE recovery_codes SET used_at = ? WHERE user_id = ? AND hash = ? AND used_at IS NULL`, micros(at), userID, hash)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()

	return n > 0, nil
}

// Email tokens

func (s *Store) PutEmailToken(ctx context.Context, t store.EmailToken) error {
	_, err := s.exec(ctx, `INSERT INTO email_tokens (hash, user_id, purpose, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`,
		t.Hash, t.UserID, t.Purpose, micros(t.ExpiresAt), micros(t.CreatedAt))

	return err
}

func (s *Store) ConsumeEmailToken(ctx context.Context, hash, purpose string, now time.Time) (string, error) {
	if err := s.one(ctx, `UPDATE email_tokens SET used_at = ? WHERE hash = ? AND purpose = ? AND used_at IS NULL AND expires_at > ?`,
		micros(now), hash, purpose, micros(now)); err != nil {
		return "", err
	}
	var uid string
	err := s.queryRow(ctx, `SELECT user_id FROM email_tokens WHERE hash = ?`, hash).Scan(&uid)

	return uid, notFound(err)
}

// Orgs and memberships

func (s *Store) CreateOrg(ctx context.Context, o store.Org) error {
	_, err := s.exec(ctx, `INSERT INTO orgs (id, name, plan, created_at) VALUES (?, ?, ?, ?)`, o.ID, o.Name, o.Plan, micros(o.CreatedAt))
	return err
}

func (s *Store) GetOrg(ctx context.Context, id ids.OrgID) (store.Org, error) {
	var o store.Org
	var created int64
	var cidrs, overrides string
	err := s.queryRow(ctx, `SELECT id, name, plan, created_at, allowed_cidrs, require_mfa, require_sso, suspended, limit_overrides, member_access FROM orgs WHERE id = ?`, id).Scan(&o.ID, &o.Name, &o.Plan, &created, &cidrs, &o.RequireMFA, &o.RequireSSO, &o.Suspended, &overrides, &o.MemberAccess)
	o.CreatedAt = fromMicros(created)
	o.LimitOverrides = decodeOverrides(overrides)
	if cidrs != "" {
		o.AllowedCIDRs = strings.Split(cidrs, ",")
	}

	return o, notFound(err)
}

func (s *Store) SetOrgAllowedCIDRs(ctx context.Context, orgID ids.OrgID, cidrs []string) error {
	return s.one(ctx, `UPDATE orgs SET allowed_cidrs = ? WHERE id = ?`, strings.Join(cidrs, ","), orgID)
}

func (s *Store) SetOrgRequireMFA(ctx context.Context, orgID ids.OrgID, require bool) error {
	return s.one(ctx, `UPDATE orgs SET require_mfa = ? WHERE id = ?`, require, orgID)
}

func (s *Store) SetOrgRequireSSO(ctx context.Context, orgID ids.OrgID, require bool) error {
	return s.one(ctx, `UPDATE orgs SET require_sso = ? WHERE id = ?`, require, orgID)
}

func (s *Store) PutOrgSSO(ctx context.Context, o store.OrgSSO) error {
	if err := s.one(ctx, `UPDATE org_sso SET issuer = ?, client_id = ?, client_secret = ?, auth_endpoint = ?, token_endpoint = ?, userinfo_endpoint = ?, updated_at = ? WHERE org_id = ?`,
		o.Issuer, o.ClientID, o.ClientSecret, o.AuthEndpoint, o.TokenEndpoint, o.UserinfoEndpoint, micros(o.UpdatedAt), o.OrgID); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}

	_, err := s.exec(ctx, `INSERT INTO org_sso (org_id, issuer, client_id, client_secret, auth_endpoint, token_endpoint, userinfo_endpoint, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.OrgID, o.Issuer, o.ClientID, o.ClientSecret, o.AuthEndpoint, o.TokenEndpoint, o.UserinfoEndpoint, micros(o.CreatedAt), micros(o.UpdatedAt))

	return err
}

func (s *Store) GetOrgSSO(ctx context.Context, orgID ids.OrgID) (store.OrgSSO, error) {
	var o store.OrgSSO
	var created, updated int64
	err := s.queryRow(ctx, `SELECT org_id, issuer, client_id, client_secret, auth_endpoint, token_endpoint, userinfo_endpoint, created_at, updated_at FROM org_sso WHERE org_id = ?`, orgID).
		Scan(&o.OrgID, &o.Issuer, &o.ClientID, &o.ClientSecret, &o.AuthEndpoint, &o.TokenEndpoint, &o.UserinfoEndpoint, &created, &updated)
	o.CreatedAt, o.UpdatedAt = fromMicros(created), fromMicros(updated)

	return o, notFound(err)
}

func (s *Store) DeleteOrgSSO(ctx context.Context, orgID ids.OrgID) error {
	if _, err := s.exec(ctx, `DELETE FROM identities WHERE provider = ?`, "oidc:"+string(orgID)); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `UPDATE orgs SET require_sso = ? WHERE id = ?`, false, orgID); err != nil {
		return err
	}
	_, err := s.exec(ctx, `DELETE FROM org_sso WHERE org_id = ?`, orgID)

	return err
}

func (s *Store) SessionAddresses(ctx context.Context, userID string) ([]string, error) {
	rows, err := s.query(ctx, `SELECT ip FROM tokens WHERE user_id = ? AND kind = ? AND ip <> '' UNION SELECT last_used_ip FROM tokens WHERE user_id = ? AND kind = ? AND last_used_ip <> ''`,
		userID, store.TokenSession, userID, store.TokenSession)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}

	return out, rows.Err()
}

func (s *Store) LockUser(ctx context.Context, id string) error {
	q := `SELECT id FROM users WHERE id = ?`
	if s.d == postgres {
		q += ` FOR UPDATE`
	}
	var got string

	return notFound(s.queryRow(ctx, q, id).Scan(&got))
}

func (s *Store) CountOwnedOrgs(ctx context.Context, userID, plan string) (int, error) {
	var n int
	err := s.queryRow(ctx, `SELECT COUNT(*) FROM memberships m JOIN orgs o ON o.id = m.org_id WHERE m.user_id = ? AND m.role = ? AND o.plan = ?`, userID, store.RoleOwner, plan).Scan(&n)

	return n, err
}

func (s *Store) LockOrg(ctx context.Context, id ids.OrgID) error {
	q := `SELECT id FROM orgs WHERE id = ?`
	if s.d == postgres {
		q += ` FOR UPDATE`
	}
	var got string

	return notFound(s.queryRow(ctx, q, id).Scan(&got))
}

func (s *Store) ListOrgsForUser(ctx context.Context, userID string, p store.Page) ([]store.OrgMembership, *store.Cursor, error) {
	q, args := keyset(`SELECT o.id, o.name, o.plan, o.created_at, o.require_sso, m.role, m.created_at
		FROM memberships m JOIN orgs o ON o.id = m.org_id WHERE m.user_id = ?`, []any{userID}, p, "m.created_at", "o.id")

	return list(s, ctx, q, args, p.Size, func(r scanner) (store.OrgMembership, error) {
		var o store.OrgMembership

		var created, joined int64
		if err := r.Scan(&o.ID, &o.Name, &o.Plan, &created, &o.RequireSSO, &o.Role, &joined); err != nil {
			return o, err
		}
		o.CreatedAt, o.JoinedAt = fromMicros(created), fromMicros(joined)

		return o, nil
	}, func(o store.OrgMembership) store.Cursor { return store.Cursor{CreatedAt: o.JoinedAt, ID: string(o.ID)} })
}

func (s *Store) CreateMembership(ctx context.Context, m store.Membership) error {
	_, err := s.exec(ctx, `INSERT INTO memberships (org_id, user_id, role, created_at) VALUES (?, ?, ?, ?)`, m.OrgID, m.UserID, m.Role, micros(m.CreatedAt))
	return err
}

func (s *Store) GetMembership(ctx context.Context, orgID ids.OrgID, userID string) (store.Membership, error) {
	m := store.Membership{OrgID: orgID, UserID: userID}
	var created int64
	err := s.queryRow(ctx, `SELECT role, created_at FROM memberships WHERE org_id = ? AND user_id = ?`, orgID, userID).Scan(&m.Role, &created)
	m.CreatedAt = fromMicros(created)

	return m, notFound(err)
}

func (s *Store) ListMembers(ctx context.Context, orgID ids.OrgID, p store.Page) ([]store.Member, *store.Cursor, error) {
	q, args := keyset(`SELECT m.user_id, u.email, m.role, m.created_at FROM memberships m JOIN users u ON u.id = m.user_id WHERE m.org_id = ?`,
		[]any{orgID}, p, "m.created_at", "m.user_id")

	return list(s, ctx, q, args, p.Size, func(r scanner) (store.Member, error) {
		var m store.Member

		var created int64
		if err := r.Scan(&m.UserID, &m.Email, &m.Role, &created); err != nil {
			return m, err
		}
		m.CreatedAt = fromMicros(created)

		return m, nil
	}, func(m store.Member) store.Cursor { return store.Cursor{CreatedAt: m.CreatedAt, ID: m.UserID} })
}

func (s *Store) SetMemberRole(ctx context.Context, orgID ids.OrgID, userID string, role store.Role) error {
	return s.one(ctx, `UPDATE memberships SET role = ? WHERE org_id = ? AND user_id = ?`, role, orgID, userID)
}

func (s *Store) DeleteMembership(ctx context.Context, orgID ids.OrgID, userID string) error {
	// Joining again must not bring back the applications allowed before.
	if _, err := s.exec(ctx, `UPDATE oauth_grants SET revoked_at = ? WHERE org_id = ? AND user_id = ? AND revoked_at IS NULL`, micros(time.Now()), orgID, userID); err != nil {
		return err
	}

	// Nor their tokens and CI trusts: without the membership they are refused, but only until it returns.
	if _, err := s.exec(ctx, `UPDATE tokens SET revoked_at = ? WHERE org_id = ? AND user_id = ? AND revoked_at IS NULL`, micros(time.Now()), orgID, userID); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `DELETE FROM ci_trusts WHERE org_id = ? AND user_id = ?`, orgID, userID); err != nil {
		return err
	}

	// What they shared is the organization's; the rest was only theirs to see.
	if _, err := s.exec(ctx, `DELETE FROM saved_queries WHERE org_id = ? AND user_id = ? AND shared = 0`, orgID, userID); err != nil {
		return err
	}

	if _, err := s.exec(ctx, `DELETE FROM database_access WHERE org_id = ? AND user_id = ?`, orgID, userID); err != nil {
		return err
	}

	return s.one(ctx, `DELETE FROM memberships WHERE org_id = ? AND user_id = ?`, orgID, userID)
}

func (s *Store) CountOwners(ctx context.Context, orgID ids.OrgID) (int, error) {
	return s.count(ctx, `SELECT count(*) FROM memberships WHERE org_id = ? AND role = 'owner'`, orgID)
}

func (s *Store) CountMembers(ctx context.Context, orgID ids.OrgID) (int, error) {
	return s.count(ctx, `SELECT count(*) FROM memberships WHERE org_id = ?`, orgID)
}

// Invitations

const invCols = `id, org_id, email, role, invited_by, hash, expires_at, created_at, accepted_at, revoked_at`

func scanInvitation(r scanner) (store.Invitation, error) {
	var i store.Invitation
	var exp, created int64

	var acc, rev sql.NullInt64
	if err := r.Scan(&i.ID, &i.OrgID, &i.Email, &i.Role, &i.InvitedBy, &i.Hash, &exp, &created, &acc, &rev); err != nil {
		return i, notFound(err)
	}
	i.ExpiresAt, i.CreatedAt, i.AcceptedAt, i.RevokedAt = fromMicros(exp), fromMicros(created), ptrTime(acc), ptrTime(rev)

	return i, nil
}

func (s *Store) CreateInvitation(ctx context.Context, i store.Invitation) error {
	_, err := s.exec(ctx, `INSERT INTO invitations (`+invCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		i.ID, i.OrgID, i.Email, i.Role, i.InvitedBy, i.Hash, micros(i.ExpiresAt), micros(i.CreatedAt), nullMicros(i.AcceptedAt), nullMicros(i.RevokedAt))

	return err
}

func (s *Store) ListInvitations(ctx context.Context, orgID ids.OrgID, now time.Time, p store.Page) ([]store.Invitation, *store.Cursor, error) {
	q, args := keyset(`SELECT `+invCols+` FROM invitations WHERE org_id = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?`,
		[]any{orgID, micros(now)}, p, "created_at", "id")

	return list(s, ctx, q, args, p.Size, scanInvitation, func(i store.Invitation) store.Cursor { return store.Cursor{CreatedAt: i.CreatedAt, ID: i.ID} })
}

func (s *Store) RevokeInvitation(ctx context.Context, orgID ids.OrgID, id string, at time.Time) error {
	return s.one(ctx, `UPDATE invitations SET revoked_at = ? WHERE id = ? AND org_id = ? AND accepted_at IS NULL AND revoked_at IS NULL`, micros(at), id, orgID)
}

func (s *Store) RevokePendingInvitations(ctx context.Context, orgID ids.OrgID, email string, at time.Time) (int, error) {
	res, err := s.exec(ctx, `UPDATE invitations SET revoked_at = ? WHERE org_id = ? AND email = ? AND accepted_at IS NULL AND revoked_at IS NULL`, micros(at), orgID, email)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()

	return int(n), nil
}

func (s *Store) GetPendingInvitation(ctx context.Context, hash string, now time.Time) (store.Invitation, error) {
	return scanInvitation(s.queryRow(ctx, `SELECT `+invCols+` FROM invitations WHERE hash = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?`, hash, micros(now)))
}

func (s *Store) ConsumeInvitation(ctx context.Context, hash string, now time.Time) (store.Invitation, error) {
	if err := s.one(ctx, `UPDATE invitations SET accepted_at = ? WHERE hash = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?`,
		micros(now), hash, micros(now)); err != nil {
		return store.Invitation{}, err
	}

	return scanInvitation(s.queryRow(ctx, `SELECT `+invCols+` FROM invitations WHERE hash = ?`, hash))
}

// Tokens

const tokenCols = `id, user_id, org_id, name, prefix, hash, scopes, database_ids, created_at, expires_at, revoked_at, last_used_at, kind, user_agent, ip, last_used_ip, grant_id, sso, allowed_cidrs, person, confirmed_at`

func scanToken(r scanner) (store.Token, error) {
	var t store.Token
	var scopes, dbs, cidrs string
	var created int64

	var exp, rev, used, confirmed sql.NullInt64
	if err := r.Scan(&t.ID, &t.UserID, &t.OrgID, &t.Name, &t.Prefix, &t.Hash, &scopes, &dbs, &created, &exp, &rev, &used, &t.Kind, &t.UserAgent, &t.IP, &t.LastUsedIP, &t.GrantID, &t.SSO, &cidrs, &t.Person, &confirmed); err != nil {
		return t, notFound(err)
	}

	if cidrs != "" {
		t.AllowedCIDRs = strings.Split(cidrs, ",")
	}

	t.Scopes = strings.Split(scopes, ",")
	if dbs != "" {
		t.DatabaseIDs = ids.DatabaseIDs(strings.Split(dbs, ","))
	}
	t.CreatedAt = fromMicros(created)
	t.ExpiresAt, t.RevokedAt, t.LastUsedAt, t.ConfirmedAt = ptrTime(exp), ptrTime(rev), ptrTime(used), ptrTime(confirmed)

	return t, nil
}

func (s *Store) CreateToken(ctx context.Context, t store.Token) error {
	kind := t.Kind
	if kind == "" {
		kind = store.TokenAPI
	}
	_, err := s.exec(ctx, `INSERT INTO tokens (`+tokenCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.UserID, t.OrgID, t.Name, t.Prefix, t.Hash, strings.Join(t.Scopes, ","), strings.Join(ids.Strings(t.DatabaseIDs), ","), micros(t.CreatedAt),
		nullMicros(t.ExpiresAt), nullMicros(t.RevokedAt), nullMicros(t.LastUsedAt), kind, t.UserAgent, t.IP, t.LastUsedIP, t.GrantID, t.SSO, strings.Join(t.AllowedCIDRs, ","), t.Person, nullMicros(t.ConfirmedAt))

	return err
}

func (s *Store) GetTokenByPrefix(ctx context.Context, prefix string) (store.Token, error) {
	return scanToken(s.queryRow(ctx, `SELECT `+tokenCols+` FROM tokens WHERE prefix = ?`, prefix))
}

// withMore scans the columns that follow the ones a scan function knows.
type withMore struct {
	scanner
	more []any
}

func (w withMore) Scan(dest ...any) error { return w.scanner.Scan(append(dest, w.more...)...) }

func (s *Store) GetTokenHolder(ctx context.Context, prefix string) (store.TokenHolder, error) {
	var h store.TokenHolder
	var cidrs string
	var err error

	row := s.queryRow(ctx, `SELECT t.`+strings.ReplaceAll(tokenCols, ", ", ", t.")+`,
			m.role, u.email_verified_at IS NOT NULL, u.mfa_enabled_at IS NOT NULL, u.suspended,
			o.allowed_cidrs, o.require_mfa, o.require_sso, o.suspended, o.member_access,
			EXISTS (SELECT 1 FROM database_access x WHERE x.org_id = t.org_id AND x.user_id = t.user_id)
		FROM tokens t
		JOIN users u ON u.id = t.user_id
		JOIN memberships m ON m.org_id = t.org_id AND m.user_id = t.user_id
		JOIN orgs o ON o.id = t.org_id
		WHERE t.prefix = ?`, prefix)

	h.Token, err = scanToken(withMore{row, []any{&h.Role, &h.Verified, &h.MFA, &h.UserSuspended, &cidrs, &h.RequireMFA, &h.RequireSSO, &h.OrgSuspended, &h.MemberAccess, &h.OwnAccess}})
	if cidrs != "" {
		h.AllowedCIDRs = strings.Split(cidrs, ",")
	}

	return h, err
}

func (s *Store) ListTokens(ctx context.Context, orgID ids.OrgID, userID string, p store.Page) ([]store.Token, *store.Cursor, error) {
	q, args := keyset(`SELECT `+tokenCols+` FROM tokens WHERE org_id = ? AND user_id = ? AND kind = 'api' AND revoked_at IS NULL`, []any{orgID, userID}, p, "created_at", "id")
	return list(s, ctx, q, args, p.Size, scanToken, func(t store.Token) store.Cursor { return store.Cursor{CreatedAt: t.CreatedAt, ID: t.ID} })
}

func (s *Store) RevokeToken(ctx context.Context, orgID ids.OrgID, userID, id string, at time.Time) error {
	return s.one(ctx, `UPDATE tokens SET revoked_at = ? WHERE id = ? AND org_id = ? AND user_id = ? AND revoked_at IS NULL`, micros(at), id, orgID, userID)
}

func (s *Store) GetAPIToken(ctx context.Context, orgID ids.OrgID, id string) (store.Token, error) {
	return scanToken(s.queryRow(ctx, `SELECT `+tokenCols+` FROM tokens WHERE id = ? AND org_id = ? AND kind = 'api' AND revoked_at IS NULL`, id, orgID))
}

func (s *Store) ListOrgTokens(ctx context.Context, orgID ids.OrgID, p store.Page) ([]store.OwnedToken, *store.Cursor, error) {
	q, args := keyset(`SELECT t.`+strings.ReplaceAll(tokenCols, ", ", ", t.")+`, u.email FROM tokens t JOIN users u ON u.id = t.user_id
		WHERE t.org_id = ? AND t.kind = 'api' AND t.revoked_at IS NULL`, []any{orgID}, p, "t.created_at", "t.id")
	scan := func(r scanner) (o store.OwnedToken, err error) {
		o.Token, err = scanToken(withMore{r, []any{&o.Email}})
		return o, err
	}

	return list(s, ctx, q, args, p.Size, scan, func(o store.OwnedToken) store.Cursor { return store.Cursor{CreatedAt: o.CreatedAt, ID: o.ID} })
}

func (s *Store) ListExpiringTokens(ctx context.Context, now, until time.Time, limit int) ([]store.ExpiringToken, error) {
	rows, err := s.query(ctx, `SELECT t.id, t.name, t.prefix, u.email, o.name, t.expires_at
		FROM tokens t
		JOIN users u ON u.id = t.user_id
		JOIN memberships m ON m.org_id = t.org_id AND m.user_id = t.user_id
		JOIN orgs o ON o.id = t.org_id
		WHERE t.kind = 'api' AND t.revoked_at IS NULL AND t.expiry_warned_at = 0 AND NOT u.suspended AND NOT o.suspended
			AND t.expires_at > ? AND t.expires_at <= ? AND t.expires_at - t.created_at > ?
		ORDER BY t.expires_at LIMIT ?`, micros(now), micros(until), until.Sub(now).Microseconds(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []store.ExpiringToken

	for rows.Next() {
		var t store.ExpiringToken
		var exp int64
		if err := rows.Scan(&t.ID, &t.Name, &t.Prefix, &t.Email, &t.Org, &exp); err != nil {
			return nil, err
		}
		t.ExpiresAt = fromMicros(exp)
		out = append(out, t)
	}

	return out, rows.Err()
}

func (s *Store) MarkTokenExpiryWarned(ctx context.Context, id string, at time.Time) (bool, error) {
	res, err := s.exec(ctx, `UPDATE tokens SET expiry_warned_at = ? WHERE id = ? AND expiry_warned_at = 0`, micros(at), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()

	return n == 1, err
}

func (s *Store) RevokeUserTokens(ctx context.Context, userID, exceptID string, at time.Time) (int, error) {
	// A trust left behind would go on issuing tokens of a user who has just locked everyone out.
	if _, err := s.exec(ctx, `DELETE FROM ci_trusts WHERE user_id = ?`, userID); err != nil {
		return 0, err
	}

	// A refresh token must not bring back what this ends.
	if _, err := s.exec(ctx, `UPDATE oauth_grants SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`, micros(at), userID); err != nil {
		return 0, err
	}

	res, err := s.exec(ctx, `UPDATE tokens SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL AND id <> ?`, micros(at), userID, exceptID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()

	return int(n), nil
}

func (s *Store) TouchToken(ctx context.Context, id string, at time.Time, ip string) error {
	_, err := s.exec(ctx, `UPDATE tokens SET last_used_at = ?, last_used_ip = ? WHERE id = ?`, micros(at), ip, id)
	return err
}

// maxSessions bounds ListSessions. A person with more live sessions than this can end the
// others, which also ends the ones that are not shown.
const maxSessions = 100

func (s *Store) ListSessions(ctx context.Context, userID string, now time.Time) ([]store.Token, error) {
	rows, err := s.query(ctx, `SELECT `+tokenCols+` FROM tokens WHERE user_id = ? AND kind = 'session' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?) ORDER BY created_at DESC, id DESC LIMIT `+strconv.Itoa(maxSessions), userID, micros(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Token

	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}

	return out, rows.Err()
}

func (s *Store) ConfirmSession(ctx context.Context, id string, at time.Time) error {
	return s.one(ctx, `UPDATE tokens SET confirmed_at = ? WHERE id = ? AND kind = 'session' AND revoked_at IS NULL`, micros(at), id)
}

func (s *Store) RevokeSession(ctx context.Context, userID, id string, at time.Time) error {
	return s.one(ctx, `UPDATE tokens SET revoked_at = ? WHERE id = ? AND user_id = ? AND kind = 'session' AND revoked_at IS NULL`, micros(at), id, userID)
}

func (s *Store) RevokeUserSessions(ctx context.Context, userID, exceptID string, at time.Time) (int, error) {
	res, err := s.exec(ctx, `UPDATE tokens SET revoked_at = ? WHERE user_id = ? AND kind = 'session' AND revoked_at IS NULL AND id <> ?`, micros(at), userID, exceptID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()

	return int(n), nil
}

func (s *Store) SetTokenHash(ctx context.Context, id, hash string) error {
	return s.one(ctx, `UPDATE tokens SET hash = ? WHERE id = ?`, hash, id)
}

func (s *Store) CountTokens(ctx context.Context, orgID ids.OrgID) (int, error) {
	return s.count(ctx, `SELECT count(*) FROM tokens WHERE org_id = ? AND kind = 'api' AND revoked_at IS NULL`, orgID)
}

// Databases

const dbCols = `id, org_id, name, mqdb_version, state, config, version, generation, observed_generation, restored_from_database, restored_from_backup, restored_to_time, created_at, updated_at, deleted_at, branched_from, expires_at, purge_at`

func scanDatabase(r scanner) (store.Database, error) {
	var d store.Database
	var cfg string
	var created, updated int64

	var deleted, expires, purge sql.NullInt64
	if err := r.Scan(&d.ID, &d.OrgID, &d.Name, &d.MqdbVersion, &d.State, &cfg, &d.Version, &d.Generation, &d.ObservedGeneration, &d.RestoredFromDatabase, &d.RestoredFromBackup, &d.RestoredToTime, &created, &updated, &deleted, &d.BranchedFrom, &expires, &purge); err != nil {
		return d, notFound(err)
	}

	if err := json.Unmarshal([]byte(cfg), &d.Config); err != nil {
		return d, err
	}
	d.CreatedAt, d.UpdatedAt, d.DeletedAt, d.ExpiresAt = fromMicros(created), fromMicros(updated), ptrTime(deleted), ptrTime(expires)
	d.PurgeAt = ptrTime(purge)

	return d, nil
}

func (s *Store) CreateDatabase(ctx context.Context, d store.Database) error {
	cfg, err := json.Marshal(d.Config)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `INSERT INTO databases (`+dbCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.OrgID, d.Name, d.MqdbVersion, d.State, string(cfg), d.Version, d.Generation, d.ObservedGeneration, d.RestoredFromDatabase, d.RestoredFromBackup, d.RestoredToTime,
		micros(d.CreatedAt), micros(d.UpdatedAt), nullMicros(d.DeletedAt), d.BranchedFrom, nullMicros(d.ExpiresAt), nullMicros(d.PurgeAt))

	return err
}

func (s *Store) GetDatabase(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID) (store.Database, error) {
	return scanDatabase(s.queryRow(ctx, `SELECT `+dbCols+` FROM databases WHERE org_id = ? AND id = ? AND deleted_at IS NULL`, orgID, id))
}

func (s *Store) ListDatabases(ctx context.Context, orgID ids.OrgID, p store.Page) ([]store.Database, *store.Cursor, error) {
	q, args := keyset(`SELECT `+dbCols+` FROM databases WHERE org_id = ? AND deleted_at IS NULL`, []any{orgID}, p, "created_at", "id")
	return list(s, ctx, q, args, p.Size, scanDatabase, func(d store.Database) store.Cursor { return store.Cursor{CreatedAt: d.CreatedAt, ID: string(d.ID)} })
}

func (s *Store) UpdateDatabase(ctx context.Context, d store.Database) error {
	cfg, err := json.Marshal(d.Config)
	if err != nil {
		return err
	}

	res, err := s.exec(ctx, `UPDATE databases SET name = ?, mqdb_version = ?, state = ?, config = ?, version = ?, generation = ?, updated_at = ?, deleted_at = ?, purge_at = ?
		WHERE id = ? AND org_id = ? AND version = ?`,
		d.Name, d.MqdbVersion, d.State, string(cfg), d.Version, d.Generation, micros(d.UpdatedAt), nullMicros(d.DeletedAt), nullMicros(d.PurgeAt),
		d.ID, d.OrgID, d.Version-1)
	if err != nil {
		return err
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return store.ErrConflict
	}

	return nil
}

const deletedOnly = ` AND deleted_at IS NOT NULL AND purge_at IS NOT NULL`

func (s *Store) GetDeletedDatabase(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID) (store.Database, error) {
	return scanDatabase(s.queryRow(ctx, `SELECT `+dbCols+` FROM databases WHERE org_id = ? AND id = ?`+deletedOnly, orgID, id))
}

func (s *Store) ListDeletedDatabases(ctx context.Context, orgID ids.OrgID, p store.Page) ([]store.Database, *store.Cursor, error) {
	q, args := keyset(`SELECT `+dbCols+` FROM databases WHERE org_id = ?`+deletedOnly, []any{orgID}, p, "created_at", "id")
	return list(s, ctx, q, args, p.Size, scanDatabase, func(d store.Database) store.Cursor { return store.Cursor{CreatedAt: d.CreatedAt, ID: string(d.ID)} })
}

func (s *Store) CountDeletedDatabases(ctx context.Context, orgID ids.OrgID) (int, error) {
	return s.count(ctx, `SELECT count(*) FROM databases WHERE org_id = ?`+deletedOnly, orgID)
}

func (s *Store) ListPurgeDue(ctx context.Context, now time.Time, limit int) ([]store.Database, error) {
	rows, err := s.query(ctx, `SELECT `+dbCols+` FROM databases WHERE purge_at <= ?`+deletedOnly+`
		ORDER BY purge_at, id LIMIT ?`, micros(now), limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanDatabase)
}

// CountDatabases counts the databases that count against a plan: branches do not.
func (s *Store) CountDatabases(ctx context.Context, orgID ids.OrgID) (int, error) {
	return s.count(ctx, `SELECT count(*) FROM databases WHERE org_id = ? AND deleted_at IS NULL AND branched_from = ''`, orgID)
}

func (s *Store) PromoteBranch(ctx context.Context, orgID ids.OrgID, id ids.DatabaseID, at time.Time) error {
	return s.Tx(ctx, func(tx store.Store) error {
		// It followed its source until now. From here on it is on its own, starting from the same.
		if err := tx.CopyDatabaseAccess(ctx, orgID, id, id, at); err != nil {
			return err
		}

		return tx.(*Store).one(ctx, `UPDATE databases SET branched_from = '', expires_at = NULL, version = version + 1, updated_at = ?
			WHERE id = ? AND org_id = ? AND branched_from <> '' AND deleted_at IS NULL`, micros(at), id, orgID)
	})
}

func (s *Store) CountBranches(ctx context.Context, orgID ids.OrgID) (int, error) {
	return s.count(ctx, `SELECT count(*) FROM databases WHERE org_id = ? AND deleted_at IS NULL AND branched_from <> ''`, orgID)
}

func (s *Store) ListDatabasesNotAtVersion(ctx context.Context, version string, limit int) ([]store.Database, error) {
	rows, err := s.query(ctx, `SELECT `+dbCols+` FROM databases WHERE deleted_at IS NULL AND state = 'active' AND branched_from = '' AND mqdb_version <> ?
		ORDER BY updated_at, id LIMIT ?`, version, limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanDatabase)
}

func (s *Store) ListBranchIDs(ctx context.Context, orgID ids.OrgID, sources []ids.DatabaseID) ([]ids.DatabaseID, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	args := []any{orgID}
	for _, id := range sources {
		args = append(args, id)
	}

	rows, err := s.query(ctx, `SELECT id FROM databases WHERE org_id = ? AND branched_from IN (?`+strings.Repeat(", ?", len(sources)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ids.DatabaseID

	for rows.Next() {
		var id ids.DatabaseID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}

	return out, rows.Err()
}

func (s *Store) ListExpiredBranches(ctx context.Context, now time.Time, limit int) ([]store.Database, error) {
	rows, err := s.query(ctx, `SELECT `+dbCols+` FROM databases WHERE deleted_at IS NULL AND state <> 'deleting' AND expires_at IS NOT NULL AND expires_at <= ?
		ORDER BY expires_at, id LIMIT ?`, micros(now), limit)
	if err != nil {
		return nil, err
	}

	return collect(rows, scanDatabase)
}

// Operations

const opCols = `id, org_id, type, target, resource, state, step, progress, attempt, error, phase, step_index, next_run_at, lease_owner, lease_expires_at, lease_epoch, traceparent, created_at, updated_at, finished_at`

func scanOperation(r scanner) (store.Operation, error) {
	var o store.Operation
	var errText, owner sql.NullString
	var created, updated, nextRun int64

	var finished, leaseExp sql.NullInt64
	if err := r.Scan(&o.ID, &o.OrgID, &o.Type, &o.Target, &o.Resource, &o.State, &o.Step, &o.Progress, &o.Attempt, &errText,
		&o.Phase, &o.StepIndex, &nextRun, &owner, &leaseExp, &o.LeaseEpoch, &o.Traceparent, &created, &updated, &finished); err != nil {
		return o, notFound(err)
	}

	if errText.Valid {
		o.Error = json.RawMessage(errText.String)
	}
	o.LeaseOwner, o.LeaseExpiresAt, o.NextRunAt = owner.String, ptrTime(leaseExp), fromMicros(nextRun)
	o.CreatedAt, o.UpdatedAt, o.FinishedAt = fromMicros(created), fromMicros(updated), ptrTime(finished)

	return o, nil
}

func (s *Store) CreateOperation(ctx context.Context, o store.Operation) error {
	var errText any
	if len(o.Error) > 0 {
		errText = string(o.Error)
	}

	phase := o.Phase
	if phase == "" {
		phase = store.SagaForward
	}

	var owner any
	if o.LeaseOwner != "" {
		owner = o.LeaseOwner
	}
	_, err := s.exec(ctx, `INSERT INTO operations (`+opCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.ID, o.OrgID, o.Type, o.Target, o.Resource, o.State, o.Step, o.Progress, o.Attempt, errText,
		phase, o.StepIndex, micros(o.NextRunAt), owner, nullMicros(o.LeaseExpiresAt), o.LeaseEpoch, o.Traceparent,
		micros(o.CreatedAt), micros(o.UpdatedAt), nullMicros(o.FinishedAt))

	return err
}

func (s *Store) GetOperation(ctx context.Context, orgID ids.OrgID, id string) (store.Operation, error) {
	return scanOperation(s.queryRow(ctx, `SELECT `+opCols+` FROM operations WHERE org_id = ? AND id = ?`, orgID, id))
}

func (s *Store) ListOperations(ctx context.Context, orgID ids.OrgID, target string, p store.Page) ([]store.Operation, *store.Cursor, error) {
	base := `SELECT ` + opCols + ` FROM operations WHERE org_id = ?`
	args := []any{orgID}

	if target != "" {
		base += ` AND target = ?`
		args = append(args, target)
	}
	q, args := keyset(base, args, p, "created_at", "id")

	return list(s, ctx, q, args, p.Size, scanOperation, func(o store.Operation) store.Cursor { return store.Cursor{CreatedAt: o.CreatedAt, ID: o.ID} })
}

func (s *Store) CancelOperation(ctx context.Context, orgID ids.OrgID, id string, at time.Time) (store.Operation, error) {
	res, err := s.exec(ctx, `UPDATE operations SET state = 'cancelled', updated_at = ?, finished_at = ?
		WHERE org_id = ? AND id = ? AND state = 'pending'`, micros(at), micros(at), orgID, id)
	if err != nil {
		return store.Operation{}, err
	}

	o, err := s.GetOperation(ctx, orgID, id)
	if err != nil {
		return o, err
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return o, store.ErrConflict
	}

	return o, nil
}

// Backups

const backupCols = `id, org_id, database_id, kind, state, bytes, created_at`

func scanBackup(r scanner) (store.Backup, error) {
	var b store.Backup

	var created int64
	if err := r.Scan(&b.ID, &b.OrgID, &b.DatabaseID, &b.Kind, &b.State, &b.Bytes, &created); err != nil {
		return b, notFound(err)
	}
	b.CreatedAt = fromMicros(created)

	return b, nil
}

func (s *Store) CreateBackup(ctx context.Context, b store.Backup) error {
	_, err := s.exec(ctx, `INSERT INTO backups (`+backupCols+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		b.ID, b.OrgID, b.DatabaseID, b.Kind, b.State, b.Bytes, micros(b.CreatedAt))

	return err
}

func (s *Store) GetBackup(ctx context.Context, orgID ids.OrgID, id string) (store.Backup, error) {
	return scanBackup(s.queryRow(ctx, `SELECT `+backupCols+` FROM backups WHERE org_id = ? AND id = ?`, orgID, id))
}

func (s *Store) ListBackups(ctx context.Context, orgID ids.OrgID, databaseID ids.DatabaseID, p store.Page) ([]store.Backup, *store.Cursor, error) {
	q, args := keyset(`SELECT `+backupCols+` FROM backups WHERE org_id = ? AND database_id = ?`, []any{orgID, databaseID}, p, "created_at", "id")
	return list(s, ctx, q, args, p.Size, scanBackup, func(b store.Backup) store.Cursor { return store.Cursor{CreatedAt: b.CreatedAt, ID: b.ID} })
}

func (s *Store) DeleteBackup(ctx context.Context, orgID ids.OrgID, id string) error {
	return s.one(ctx, `DELETE FROM backups WHERE org_id = ? AND id = ?`, orgID, id)
}

func (s *Store) CountBackups(ctx context.Context, orgID ids.OrgID, databaseID ids.DatabaseID) (int, error) {
	return s.count(ctx, `SELECT count(*) FROM backups WHERE org_id = ? AND database_id = ?`, orgID, databaseID)
}

// Idempotency

func (s *Store) GetIdempotency(ctx context.Context, orgID ids.OrgID, key string, notBefore time.Time) (store.Idempotency, error) {
	i := store.Idempotency{OrgID: orgID, Key: key}
	var resp string
	var created int64

	err := s.queryRow(ctx, `SELECT request_hash, response, created_at FROM idempotency_keys
		WHERE org_id = ? AND idem_key = ? AND created_at >= ?`, orgID, key, micros(notBefore)).Scan(&i.RequestHash, &resp, &created)
	if err != nil {
		return i, notFound(err)
	}
	i.Response, i.CreatedAt = []byte(resp), fromMicros(created)

	return i, nil
}

func (s *Store) PutIdempotency(ctx context.Context, i store.Idempotency) error {
	// An expired key is replaced; a live one is a duplicate.
	if _, err := s.exec(ctx, `DELETE FROM idempotency_keys WHERE org_id = ? AND idem_key = ? AND created_at < ?`,
		i.OrgID, i.Key, micros(i.CreatedAt.Add(-24*time.Hour))); err != nil {
		return err
	}
	_, err := s.exec(ctx, `INSERT INTO idempotency_keys (org_id, idem_key, request_hash, response, created_at) VALUES (?, ?, ?, ?, ?)`,
		i.OrgID, i.Key, i.RequestHash, string(i.Response), micros(i.CreatedAt))

	return err
}

// sealedColumns lists where sealed values live: table, key column, value column.
var sealedColumns = [][3]string{
	{"users", "id", "mfa_secret"},
	{"webhooks", "id", "secret"},
	{"instances", "database_id", "data_key"},
	{"instances", "database_id", "next_data_key"},
	{"instances", "database_id", "prev_data_key"},
}

func (s *Store) ResealSecrets(ctx context.Context, fn func(string) (string, error)) (store.ResealStats, error) {
	var st store.ResealStats

	err := s.Tx(ctx, func(tx store.Store) error {
		t := tx.(*Store)

		for _, c := range sealedColumns {
			table, key, col := c[0], c[1], c[2]

			rows, err := t.query(ctx, `SELECT `+key+`, `+col+` FROM `+table+` WHERE `+col+` IS NOT NULL AND `+col+` <> ''`)
			if err != nil {
				return err
			}
			type kv struct{ k, v string }
			var all []kv

			for rows.Next() {
				var e kv
				if err := rows.Scan(&e.k, &e.v); err != nil {
					rows.Close()
					return err
				}
				all = append(all, e)
			}

			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()

			for _, e := range all {
				st.Seen++

				out, err := fn(e.v)
				if err != nil {
					return fmt.Errorf("%s.%s %s: %w", table, col, e.k, err)
				}

				if out == e.v {
					continue
				}

				if _, err := t.exec(ctx, `UPDATE `+table+` SET `+col+` = ? WHERE `+key+` = ?`, out, e.k); err != nil {
					return err
				}
				st.Rewritten++
			}
		}

		return nil
	})
	if err != nil {
		return store.ResealStats{}, err
	}

	return st, nil
}

func (s *Store) StorageUsed(ctx context.Context, orgID ids.OrgID) (int64, error) {
	var n int64
	err := s.queryRow(ctx, `SELECT
		CAST(
    		(SELECT COALESCE(SUM(store_bytes), 0) FROM instances WHERE org_id = ? AND run <> 'absent')
    		+
			(SELECT COALESCE(SUM(bytes), 0) FROM backups WHERE org_id = ?) AS BIGINT)`, orgID, orgID).Scan(&n)

	return n, err
}
