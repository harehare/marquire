package handler

import (
	"context"
	"errors"
	"fmt"
	"github.com/harehare/marquire/internal/ids"
	"strings"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/auth"
	mailer "github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

// DeleteAccount removes the caller's account for good. Databases are never deleted as a side
// effect: the caller deletes those first, so nothing is lost that was not asked for by name.
// Backups of already deleted databases are removed with the account.
func (s *Server) DeleteAccount(ctx context.Context, req gen.DeleteAccountRequestObject) (gen.DeleteAccountResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	if !p.signedIn() {
		return nil, errForbidden("sign in with your password or provider to delete the account; an API token, or a session made with one, cannot")
	}

	if ok, wait := s.lim.pwUser.Allow(p.UserID); !ok {
		return nil, errTooMany(wait)
	}

	u, err := s.cfg.Store.GetUser(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	if !strings.EqualFold(strings.TrimSpace(req.Body.ConfirmEmail), u.Email) {
		return nil, errConflict("confirm_email does not match the account")
	}

	wrong := func(detail string) error {
		s.lim.pwUser.Fail(u.ID)
		return newError(403, problem.InvalidCredentials, "Forbidden", detail)
	}
	if !u.NoPassword && !auth.VerifyPassword(deref(req.Body.Password), u.PasswordHash) {
		return nil, wrong("the password is wrong")
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if u.MFAEnabledAt != nil {
			// Checked in the transaction, so a recovery code is spent only if the account goes.
			ok, err := s.checkMFA(ctx, tx, u, deref(req.Body.Code))
			if err != nil {
				return err
			}

			if !ok {
				return wrong("the authentication code is missing or wrong")
			}
		}
		var memberships []store.OrgMembership

		page := store.Page{Size: 100}
		for {
			ms, next, err := tx.ListOrgsForUser(ctx, u.ID, page)
			if err != nil {
				return err
			}
			memberships = append(memberships, ms...)

			if next == nil {
				break
			}
			page.After = next
		}
		var solo []ids.OrgID

		for _, m := range memberships {
			if err := tx.LockOrg(ctx, m.Org.ID); err != nil {
				return err
			}

			members, err := tx.CountMembers(ctx, m.Org.ID)
			if err != nil {
				return err
			}

			if members > 1 {
				if m.Role == store.RoleOwner {
					owners, err := tx.CountOwners(ctx, m.Org.ID)
					if err != nil {
						return err
					}

					if owners <= 1 {
						return errConflict(fmt.Sprintf("you are the only owner of %q: invite another owner, or remove the other members, first", m.Org.Name))
					}
				}
				continue
			}

			if err := noDatabases(ctx, tx, m.Org); err != nil {
				return err
			}
			solo = append(solo, m.Org.ID)
		}

		for _, orgID := range solo {
			if err := s.dropBackups(ctx, tx, orgID); err != nil {
				return err
			}

			if err := tx.RetireOrg(ctx, orgID); err != nil {
				return err
			}
		}

		for _, m := range memberships {
			if err := s.audit(ctx, tx, m.Org.ID, u.ID, store.AuditUserDelete, "users/"+u.ID, ""); err != nil {
				return err
			}
		}

		return tx.DeleteUser(ctx, u.ID, u.Email)
	})
	if err != nil {
		return nil, err
	}

	body := "Your Marquire account has been deleted.\n\nIf you did not do this, contact the administrator."
	if err := s.cfg.Mailer.Send(ctx, mailer.Message{To: u.Email, Subject: "Your Marquire account was deleted", Body: body}); err != nil {
		s.cfg.Logger.WarnContext(ctx, "could not send the account deletion notice", "error", err)
	}

	return gen.DeleteAccount204Response{}, nil
}

// noDatabases refuses to remove an organization that has databases, or keeps deleted ones.
func noDatabases(ctx context.Context, tx store.Store, o store.Org) error {
	dbs, err := tx.CountDatabases(ctx, o.ID)
	if err != nil {
		return err
	}

	if dbs > 0 {
		return errConflict(fmt.Sprintf("%q still has %d database(s): delete them first, and wait until they are gone", o.Name, dbs))
	}

	kept, err := tx.CountDeletedDatabases(ctx, o.ID)
	if err != nil {
		return err
	}

	if kept > 0 {
		return errConflict(fmt.Sprintf("%q still keeps %d deleted database(s): purge them first", o.Name, kept))
	}

	return nil
}

// dropBackups forgets an organization's backups and queues the removal of what they stored.
func (s *Server) dropBackups(ctx context.Context, tx store.Store, orgID ids.OrgID) error {
	backups, err := tx.ListOrgBackups(ctx, orgID)
	if err != nil {
		return err
	}

	for _, b := range backups {
		if b.State == store.BackupPending {
			return errConflict("a backup is still being taken; try again when it finishes")
		}

		if err := tx.DeleteBackup(ctx, orgID, b.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}

		op := newOperation(ctx, orgID, store.OpDeleteBackup, b.DatabaseID.Resource(), "backups/"+b.ID, s.cfg.Now())
		if err := tx.CreateOperation(ctx, op); err != nil {
			return err
		}
	}

	return nil
}
