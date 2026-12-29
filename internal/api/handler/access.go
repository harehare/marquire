package handler

// What members may do with each database of their organization. The check itself is made where a
// request comes in (principal.onDatabase), and by the gateway.

import (
	"context"
	"errors"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// memberAccess is what someone other than the caller may do with a database.
func memberAccess(ctx context.Context, st store.Store, orgID ids.OrgID, userID string, role store.Role, id ids.DatabaseID) (store.Access, error) {
	if role != store.RoleMember {
		return store.AccessWrite, nil
	}

	given, err := st.ListAccessTo(ctx, orgID, id)
	if err != nil {
		return "", err
	}

	if a, ok := given[userID]; ok {
		return a, nil
	}

	o, err := st.GetOrg(ctx, orgID)

	return o.MemberAccess, err
}

// setAccess tells the caller what they may do with a database they were found to reach.
func setAccess(g *gen.Database, p *principal) {
	a := gen.Access(p.access(ids.DatabaseID(g.Id)))
	g.Access = &a
}

func (s *Server) SetMemberAccess(ctx context.Context, req gen.SetMemberAccessRequestObject) (gen.SetMemberAccessResponseObject, error) {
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
	to := store.Access(req.Body.Access)
	was := to

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		o, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return err
		}

		if was = o.MemberAccess; was == to {
			return nil
		}

		if err := tx.SetOrgMemberAccess(ctx, p.OrgID, to); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditOrgMemberAccess, p.OrgID.Resource(), string(was)+" to "+string(to))
	})
	if err != nil {
		return nil, err
	}

	if was != to {
		s.notifyOrgSecurity(ctx, p, "", "What members may do with databases, unless they were given an access of their own, was changed from "+string(was)+" to "+string(to)+".")
	}

	return gen.SetMemberAccess200JSONResponse{Access: req.Body.Access}, nil
}

func (s *Server) ListDatabaseAccess(ctx context.Context, req gen.ListDatabaseAccessRequestObject) (gen.ListDatabaseAccessResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return nil, err
	}

	d, err := s.cfg.Store.GetDatabase(ctx, p.OrgID, ids.DatabaseID(req.Id))
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("database")
	} else if err != nil {
		return nil, err
	}

	given, err := s.cfg.Store.ListAccessTo(ctx, p.OrgID, d.ID)
	if err != nil {
		return nil, err
	}
	out := gen.DatabaseAccessList{Items: []gen.MemberDatabaseAccess{}}

	for page := (store.Page{Size: 100}); ; {
		members, next, err := s.cfg.Store.ListMembers(ctx, p.OrgID, page)
		if err != nil {
			return nil, err
		}

		for _, m := range members {
			a, own := given[m.UserID]

			switch {
			case m.Role != store.RoleMember:
				a, own = store.AccessWrite, false
			case !own:
				a = p.memberAccess
			}
			out.Items = append(out.Items, gen.MemberDatabaseAccess{UserId: m.UserID, Email: m.Email, Role: gen.Role(m.Role), Access: gen.Access(a), Own: own})
		}

		if next == nil {
			return gen.ListDatabaseAccess200JSONResponse(out), nil
		}
		page.After = next
	}
}

// changeAccess runs change on a member whose access to the database may be set, and records it.
func (s *Server) changeAccess(ctx context.Context, id ids.DatabaseID, userID, what string, change func(store.Store, *principal) error) error {
	p, err := need(ctx, gen.OrgAdmin)
	if err != nil {
		return err
	}

	if err := s.needConfirmed(ctx, p); err != nil {
		return err
	}

	return s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		d, err := tx.GetDatabase(ctx, p.OrgID, id)
		if errors.Is(err, store.ErrNotFound) {
			return errNotFound("database")
		} else if err != nil {
			return err
		}

		if d.BranchedFrom != "" {
			return errConflict("a branch follows the database it was made from; change the access to that one")
		}

		if err := change(tx, p); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditDatabaseAccess, id.Resource(), "members/"+userID+" "+what)
	})
}

func (s *Server) SetDatabaseAccess(ctx context.Context, req gen.SetDatabaseAccessRequestObject) (gen.SetDatabaseAccessResponseObject, error) {
	id, a := ids.DatabaseID(req.Id), store.Access(req.Body.Access)
	out := gen.MemberDatabaseAccess{UserId: req.UserId, Access: req.Body.Access, Own: true}

	err := s.changeAccess(ctx, id, req.UserId, "to "+string(a), func(tx store.Store, p *principal) error {
		m, err := tx.GetMembership(ctx, p.OrgID, req.UserId)
		if errors.Is(err, store.ErrNotFound) {
			return errNotFound("member")
		} else if err != nil {
			return err
		}

		if m.Role != store.RoleMember {
			return errConflict("owners and admins reach every database; make them a member first")
		}

		u, err := tx.GetUser(ctx, req.UserId)
		if err != nil {
			return err
		}
		out.Email, out.Role = u.Email, gen.Role(m.Role)

		return tx.PutDatabaseAccess(ctx, p.OrgID, id, req.UserId, a, s.cfg.Now())
	})
	if err != nil {
		return nil, err
	}

	return gen.SetDatabaseAccess200JSONResponse(out), nil
}

func (s *Server) ResetDatabaseAccess(ctx context.Context, req gen.ResetDatabaseAccessRequestObject) (gen.ResetDatabaseAccessResponseObject, error) {
	id := ids.DatabaseID(req.Id)

	err := s.changeAccess(ctx, id, req.UserId, "to the organization's", func(tx store.Store, p *principal) error {
		if err := tx.DeleteDatabaseAccess(ctx, p.OrgID, id, req.UserId); errors.Is(err, store.ErrNotFound) {
			return errNotFound("access of their own")
		} else {
			return err
		}
	})
	if err != nil {
		return nil, err
	}

	return gen.ResetDatabaseAccess204Response{}, nil
}
