package handler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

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
	// A token handed to code for something narrower must not make organizations in its owner's name.
	// A member's sign-in may: what counts is what the token was made with, not the role here.
	if !p.signedIn() && !covers(p.held, gen.OrgAdmin) {
		return nil, errForbidden("an API token needs org:admin to create an organization; or sign in")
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

func (s *Server) UpdateOrg(ctx context.Context, req gen.UpdateOrgRequestObject) (gen.UpdateOrgResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	var o store.Org
	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		if o, err = tx.GetOrg(ctx, p.OrgID); err != nil || o.Name == req.Body.Name {
			return err
		}
		before := o.Name
		o.Name = req.Body.Name

		if err := tx.RenameOrg(ctx, o.ID, o.Name); err != nil {
			return err
		}

		return s.audit(ctx, tx, o.ID, p.UserID, store.AuditOrgRename, o.ID.Resource(), before+" to "+o.Name)
	})
	if errors.Is(err, store.ErrAlreadyExists) {
		return nil, errConflict("organization name " + req.Body.Name + " is taken")
	}

	if err != nil {
		return nil, err
	}

	return gen.UpdateOrg200JSONResponse(toOrg(o, p.Role)), nil
}

func (s *Server) DeleteOrg(ctx context.Context, req gen.DeleteOrgRequestObject) (gen.DeleteOrgResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	if p.Role != store.RoleOwner || !p.signedIn() {
		return nil, errForbidden("only an owner who signed in can delete the organization; an API token, or a session made with one, cannot")
	}

	if ok, wait := s.lim.deleteOrg.Allow(p.UserID); !ok {
		return nil, errTooMany(wait)
	}
	var o store.Org
	var members []store.Member

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		if o, err = tx.GetOrg(ctx, p.OrgID); err != nil {
			return err
		}

		if strings.TrimSpace(req.Body.ConfirmName) != o.Name {
			return errConflict("confirm_name does not match the organization")
		}

		if err := noDatabases(ctx, tx, o); err != nil {
			return err
		}

		for page := (store.Page{Size: 100}); ; {
			ms, next, err := tx.ListMembers(ctx, o.ID, page)
			if err != nil {
				return err
			}

			if members = append(members, ms...); next == nil {
				break
			}
			page.After = next
		}

		if err := s.dropBackups(ctx, tx, o.ID); err != nil {
			return err
		}

		if err := tx.RetireOrg(ctx, o.ID); err != nil {
			return err
		}

		return s.audit(ctx, tx, o.ID, p.UserID, store.AuditOrgDelete, o.ID.Resource(), "name "+o.Name)
	})
	if err != nil {
		return nil, err
	}
	s.lim.deleteOrg.Fail(p.UserID)
	by := "an owner"

	if i := slices.IndexFunc(members, func(m store.Member) bool { return m.UserID == p.UserID }); i >= 0 {
		by = members[i].Email
	}

	for _, m := range members {
		s.notify(ctx, m.Email, fmt.Sprintf("The organization %s was deleted", o.Name),
			fmt.Sprintf("%s deleted the organization %q on Marquire, with its backups. Your tokens for it no longer work. Your account stays.", by, o.Name))
	}

	return gen.DeleteOrg204Response{}, nil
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

// lockMember locks the organization and returns the member, if the caller may change or remove
// them. losesOwner is set when they stop being an owner by it.
func (s *Server) lockMember(ctx context.Context, tx store.Store, p *principal, userID string, losesOwner bool) (store.Membership, error) {
	if err := tx.LockOrg(ctx, p.OrgID); err != nil {
		return store.Membership{}, err
	}

	m, err := tx.GetMembership(ctx, p.OrgID, userID)
	if errors.Is(err, store.ErrNotFound) {
		return m, errNotFound("member")
	}

	if err != nil || m.Role != store.RoleOwner {
		return m, err
	}

	if p.Role != store.RoleOwner {
		return m, errForbidden("only an owner can change or remove an owner")
	}

	if n, err := tx.CountOwners(ctx, p.OrgID); err != nil {
		return m, err
	} else if n <= 1 && losesOwner {
		return m, errConflict("an organization needs at least one owner")
	}

	return m, nil
}

func (s *Server) UpdateMember(ctx context.Context, req gen.UpdateMemberRequestObject) (gen.UpdateMemberResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	if err := s.needConfirmed(ctx, p); err != nil {
		return nil, err
	}

	role := store.Role(req.Body.Role)
	if role == store.RoleOwner && p.Role != store.RoleOwner {
		return nil, errForbidden("only an owner can make an owner")
	}
	out := store.Member{UserID: req.UserId, Role: role}
	was := role

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		m, err := s.lockMember(ctx, tx, p, req.UserId, role != store.RoleOwner)
		if err != nil {
			return err
		}

		u, err := tx.GetUser(ctx, req.UserId)
		if err != nil {
			return err
		}
		out.Email, out.CreatedAt = u.Email, m.CreatedAt

		if was = m.Role; was == role {
			return nil
		}

		if err := tx.SetMemberRole(ctx, p.OrgID, req.UserId, role); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditMemberRole, p.OrgID.Resource()+"/members/"+req.UserId, string(m.Role)+" to "+string(role))
	})
	if err != nil {
		return nil, err
	}

	if was != role {
		s.notifyOrgSecurity(ctx, p, req.UserId, "The role of "+out.Email+" was changed from "+string(was)+" to "+string(role)+".")
	}

	return gen.UpdateMember200JSONResponse(toMember(out)), nil
}

func (s *Server) RemoveMember(ctx context.Context, req gen.RemoveMemberRequestObject) (gen.RemoveMemberResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	// Leaving is a person's to decide: a token made for code cannot take its owner out.
	if leaving := req.UserId == p.UserID && p.signedIn(); !leaving {
		if _, err := need(ctx, gen.OrgAdmin); err != nil {
			return nil, err
		}
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	var gone store.User
	var was store.Role

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		m, err := s.lockMember(ctx, tx, p, req.UserId, true)
		if err != nil {
			return err
		}
		was = m.Role

		if gone, err = tx.GetUser(ctx, req.UserId); err != nil {
			return err
		}

		if err := tx.DeleteMembership(ctx, p.OrgID, req.UserId); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditMemberRemove, p.OrgID.Resource()+"/members/"+req.UserId, "")
	})
	if err != nil {
		return nil, err
	}

	// Leaving is their own doing.
	if req.UserId != p.UserID {
		s.notifyOrgSecurity(ctx, p, req.UserId, gone.Email+" ("+string(was)+") was removed from the organization.")
	}

	return gen.RemoveMember204Response{}, nil
}
