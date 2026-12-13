package handler

import (
	"context"
	"errors"
	"fmt"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

// ownOrg returns the caller's org if id names it. A token acts in one org only, so any other
// id looks like a missing resource.
func ownOrg(p *principal, id ids.OrgID) error {
	if id != p.OrgID {
		return errNotFound("organization")
	}

	return nil
}

func (s *Server) ListOrgs(ctx context.Context, req gen.ListOrgsRequestObject) (gen.ListOrgsResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	page, err := pageFrom(req.Params.PageSize, req.Params.PageToken)
	if err != nil {
		return nil, err
	}

	items, next, err := s.cfg.Store.ListOrgsForUser(ctx, p.UserID, page)
	if err != nil {
		return nil, err
	}

	out := gen.OrgList{Items: make([]gen.Org, 0, len(items)), NextPageToken: nextToken(next)}
	for _, o := range items {
		out.Items = append(out.Items, toOrg(o.Org, o.Role))
	}

	return gen.ListOrgs200JSONResponse(out), nil
}

func (s *Server) CreateOrg(ctx context.Context, req gen.CreateOrgRequestObject) (gen.CreateOrgResponseObject, error) {
	p, err := needUser(ctx, true)
	if err != nil {
		return nil, err
	}
	now := s.cfg.Now()
	org := store.Org{ID: ids.NewOrgID(), Name: req.Body.Name, Plan: "free", CreatedAt: now}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		// Locked, so that requests made together are counted one after another.
		if err := tx.LockUser(ctx, p.UserID); err != nil {
			return err
		}

		owned, err := tx.CountOwnedOrgs(ctx, p.UserID, org.Plan)
		if err != nil {
			return err
		}

		if owned >= plan.MaxFreeOrgsPerUser {
			return newError(403, problem.QuotaExceeded, "Forbidden", fmt.Sprintf("you can own at most %d free organizations", plan.MaxFreeOrgsPerUser))
		}

		if err := tx.CreateOrg(ctx, org); err != nil {
			return err
		}

		if err := tx.CreateMembership(ctx, store.Membership{OrgID: org.ID, UserID: p.UserID, Role: store.RoleOwner, CreatedAt: now}); err != nil {
			return err
		}

		return s.audit(ctx, tx, org.ID, p.UserID, store.AuditOrgCreate, org.ID.Resource(), "name "+org.Name)
	})
	if errors.Is(err, store.ErrAlreadyExists) {
		return nil, errConflict("organization name " + req.Body.Name + " is taken")
	}

	if err != nil {
		return nil, err
	}

	return gen.CreateOrg201JSONResponse(toOrg(org, store.RoleOwner)), nil
}

func (s *Server) GetOrg(ctx context.Context, req gen.GetOrgRequestObject) (gen.GetOrgResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	o, err := s.cfg.Store.GetOrg(ctx, p.OrgID)
	if err != nil {
		return nil, err
	}

	detail, err := s.orgDetail(ctx, o, p.Role)
	if err != nil {
		return nil, err
	}

	return gen.GetOrg200JSONResponse(detail), nil
}

func toMember(m store.Member) gen.Member {
	return gen.Member{UserId: m.UserID, Email: m.Email, Role: gen.Role(m.Role), CreateTime: m.CreatedAt}
}

func (s *Server) ListMembers(ctx context.Context, req gen.ListMembersRequestObject) (gen.ListMembersResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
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

	items, next, err := s.cfg.Store.ListMembers(ctx, p.OrgID, page)
	if err != nil {
		return nil, err
	}

	out := gen.MemberList{Items: make([]gen.Member, 0, len(items)), NextPageToken: nextToken(next)}
	for _, m := range items {
		out.Items = append(out.Items, toMember(m))
	}

	return gen.ListMembers200JSONResponse(out), nil
}

func (s *Server) RemoveMember(ctx context.Context, req gen.RemoveMemberRequestObject) (gen.RemoveMemberResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		target, err := tx.GetMembership(ctx, p.OrgID, req.UserId)
		if errors.Is(err, store.ErrNotFound) {
			return errNotFound("member")
		}

		if err != nil {
			return err
		}

		if target.Role == store.RoleOwner {
			if p.Role != store.RoleOwner {
				return errForbidden("only an owner can remove an owner")
			}

			if n, err := tx.CountOwners(ctx, p.OrgID); err != nil {
				return err
			} else if n <= 1 {
				return errConflict("an organization needs at least one owner")
			}
		}

		if err := tx.DeleteMembership(ctx, p.OrgID, req.UserId); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditMemberRemove, p.OrgID.Resource()+"/members/"+req.UserId, "")
	})
	if err != nil {
		return nil, err
	}

	return gen.RemoveMember204Response{}, nil
}
