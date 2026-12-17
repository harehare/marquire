package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	mailer "github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/webhook"
)

const inviteTTL = 7 * 24 * time.Hour

func toInvitation(i store.Invitation) gen.Invitation {
	return gen.Invitation{Id: i.ID, OrgId: string(i.OrgID), Email: i.Email, Role: gen.Role(i.Role), InvitedBy: i.InvitedBy, CreateTime: i.CreatedAt, ExpireTime: i.ExpiresAt}
}

func (s *Server) ListInvitations(ctx context.Context, req gen.ListInvitationsRequestObject) (gen.ListInvitationsResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	page, err := pageFrom(req.Params.PageSize, req.Params.PageToken)
	if err != nil {
		return nil, err
	}

	items, next, err := s.cfg.Store.ListInvitations(ctx, p.OrgID, s.cfg.Now(), page)
	if err != nil {
		return nil, err
	}

	out := gen.InvitationList{Items: make([]gen.Invitation, 0, len(items)), NextPageToken: nextToken(next)}
	for _, i := range items {
		out.Items = append(out.Items, toInvitation(i))
	}

	return gen.ListInvitations200JSONResponse(out), nil
}

// CreateInvitation mails an invitation. Nothing is revealed about whether the address has an
// account: the invitee accepts after signing up or signing in. A new invitation replaces a pending one.
func (s *Server) CreateInvitation(ctx context.Context, req gen.CreateInvitationRequestObject) (gen.CreateInvitationResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	role := store.Role(req.Body.Role)
	if role == store.RoleOwner && p.Role != store.RoleOwner {
		return nil, errForbidden("only an owner can invite an owner")
	}

	email, err := normalizeEmail(string(req.Body.Email))
	if err != nil {
		return nil, err
	}

	if ok, wait := s.lim.inviteOrg.Allow(string(p.OrgID)); !ok {
		return nil, errTooMany(wait)
	}
	s.lim.inviteOrg.Fail(string(p.OrgID)) // every invitation counts: it sends mail to a stranger
	secret := ids.Random(16)
	now := s.cfg.Now()
	inv := store.Invitation{ID: ids.New(), OrgID: p.OrgID, Email: email, Role: role, InvitedBy: p.UserID,
		Hash: s.cfg.Hasher.Hash("invite:" + secret), ExpiresAt: now.Add(inviteTTL), CreatedAt: now}
	var org store.Org
	var inviter store.User

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		var err error
		if org, err = tx.GetOrg(ctx, p.OrgID); err != nil {
			return err
		}

		if err := tx.LockOrg(ctx, org.ID); err != nil {
			return err
		}

		if n, err := tx.CountMembers(ctx, org.ID); err != nil {
			return err
		} else if limit := plan.For(org.Plan, org.LimitOverrides).MaxMembers; n >= limit {
			return errQuota("members", limit)
		}

		if u, err := tx.GetUserByEmail(ctx, email); err == nil {
			if _, err := tx.GetMembership(ctx, org.ID, u.ID); err == nil {
				return errConflict("that user is already a member")
			}
		}

		if inviter, err = tx.GetUser(ctx, p.UserID); err != nil {
			return err
		}

		if _, err := tx.RevokePendingInvitations(ctx, org.ID, email, now); err != nil {
			return err
		}

		if err := tx.CreateInvitation(ctx, inv); err != nil {
			return err
		}

		return s.audit(ctx, tx, org.ID, p.UserID, store.AuditInvitationCreate, org.ID.Resource()+"/invitations/"+inv.ID, "role "+string(role))
	})
	if err != nil {
		return nil, err
	}

	body := fmt.Sprintf("%s invited you to join the organization %q on Marquire as %s.\n\nInvitation token:\n\n  %s\n\nSign in (or sign up with this address and verify it), then send the token to POST /v1/invitations/accept as {\"token\":\"...\"}. It expires in 7 days.\n\nIf you do not know this person, ignore this mail.",
		inviter.Email, org.Name, role, secret)
	if err := s.cfg.Mailer.Send(ctx, mailer.Message{To: email, Subject: fmt.Sprintf("You are invited to %s on Marquire", org.Name), Body: body}); err != nil {
		// An invitation nobody can read is useless: withdraw it and say so.
		s.cfg.Logger.ErrorContext(ctx, "send invitation mail", slog.Any("err", err))
		_ = s.cfg.Store.RevokeInvitation(context.WithoutCancel(ctx), org.ID, inv.ID, s.cfg.Now())

		return nil, newError(502, problem.MailFailed, "Bad Gateway", "the invitation mail could not be sent; try again later")
	}

	return gen.CreateInvitation201JSONResponse(toInvitation(inv)), nil
}

func (s *Server) RevokeInvitation(ctx context.Context, req gen.RevokeInvitationRequestObject) (gen.RevokeInvitationResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.RevokeInvitation(ctx, p.OrgID, req.InvitationId, s.cfg.Now()); errors.Is(err, store.ErrNotFound) {
			return errNotFound("invitation")
		} else if err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditInvitationRevoke, p.OrgID.Resource()+"/invitations/"+req.InvitationId, "")
	})
	if err != nil {
		return nil, err
	}

	return gen.RevokeInvitation204Response{}, nil
}

// AcceptInvitation adds the caller to the organization. The caller must have confirmed the
// address the invitation was sent to, so a leaked token is useless to anyone else.
func (s *Server) AcceptInvitation(ctx context.Context, req gen.AcceptInvitationRequestObject) (gen.AcceptInvitationResponseObject, error) {
	p, err := needUser(ctx, true)
	if err != nil {
		return nil, err
	}

	ip := clientIP(ctx)
	if ok, wait := s.lim.confirmIP.Allow(ip); !ok {
		return nil, errTooMany(wait)
	}

	u, err := s.cfg.Store.GetUser(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	var org store.Org
	var role store.Role

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		now := s.cfg.Now()

		inv, err := s.consumeInvitation(ctx, tx, strings.TrimSpace(req.Body.Token), now)
		if err != nil {
			return err
		}
		// Errors from here on roll the transaction back, so the invitation stays pending.
		if inv.Email != u.Email {
			return errForbidden("this invitation was sent to a different address")
		}

		if org, err = tx.GetOrg(ctx, inv.OrgID); err != nil {
			return err
		}

		if err := tx.LockOrg(ctx, org.ID); err != nil {
			return err
		}

		if n, err := tx.CountMembers(ctx, org.ID); err != nil {
			return err
		} else if limit := plan.For(org.Plan, org.LimitOverrides).MaxMembers; n >= limit {
			return errQuota("members", limit)
		}

		if err := tx.CreateMembership(ctx, store.Membership{OrgID: org.ID, UserID: u.ID, Role: inv.Role, CreatedAt: now}); errors.Is(err, store.ErrAlreadyExists) {
			return errConflict("you are already a member of that organization")
		} else if err != nil {
			return err
		}

		role = inv.Role
		if err := webhook.Emit(ctx, tx, org.ID, webhook.MemberJoined, map[string]string{"user_id": u.ID, "email": u.Email, "role": string(inv.Role)}, now); err != nil {
			return err
		}

		return s.audit(ctx, tx, org.ID, u.ID, store.AuditInvitationAccept, org.ID.Resource()+"/members/"+u.ID, "role "+string(inv.Role))
	})
	if errors.Is(err, store.ErrNotFound) {
		s.lim.confirmIP.Fail(ip)
		return nil, newError(400, problem.InvalidToken, "Bad Request", "the invitation token is invalid, expired, revoked or already used")
	}

	if err != nil {
		return nil, err
	}

	return gen.AcceptInvitation200JSONResponse(toOrg(org, role)), nil
}
