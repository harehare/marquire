package handler

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

// needAdmin admits a platform administrator: a user marked from the command line, signed in with
// MFA, using an unrestricted token. Everyone else is told the endpoint does not exist, so it does
// not advertise itself; an administrator without MFA is told why.
func (s *Server) needAdmin(ctx context.Context) (*principal, error) {
	p, err := need(ctx, gen.OrgAdmin)

	var apiErr *Error
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden {
		return nil, errNotFound("endpoint")
	}

	if err != nil {
		return nil, err
	}

	on, err := s.cfg.Store.IsPlatformAdmin(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	if !on || p.dbs != nil {
		return nil, errNotFound("endpoint")
	}

	u, err := s.cfg.Store.GetUser(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	if u.MFAEnabledAt == nil {
		return nil, errForbidden("platform administrators must turn on multi-factor authentication first")
	}

	return p, nil
}

func (s *Server) ListAdminAgents(ctx context.Context, _ gen.ListAdminAgentsRequestObject) (gen.ListAdminAgentsResponseObject, error) {
	if _, err := s.needAdmin(ctx); err != nil {
		return nil, err
	}

	agents, err := s.cfg.Store.ListAgents(ctx)
	if err != nil {
		return nil, err
	}

	out := gen.ListAdminAgents200JSONResponse{Items: []gen.AdminAgent{}}
	for _, a := range agents {
		item := gen.AdminAgent{Id: a.ID, FirstSeenTime: a.FirstSeen, LastSeenTime: a.LastSeen,
			Responding: s.cfg.Now().Sub(a.LastSeen) < store.AgentLostAfter, Databases: a.Databases, MaxDatabases: a.MaxDatabases}
		if a.FreeBytes >= 0 {
			item.FreeBytes = &a.FreeBytes
		}
		out.Items = append(out.Items, item)
	}

	return out, nil
}

func (s *Server) GetAdminOverview(ctx context.Context, _ gen.GetAdminOverviewRequestObject) (gen.GetAdminOverviewResponseObject, error) {
	if _, err := s.needAdmin(ctx); err != nil {
		return nil, err
	}

	o, err := s.cfg.Store.Overview(ctx)
	if err != nil {
		return nil, err
	}

	return gen.GetAdminOverview200JSONResponse{Users: o.Users, Orgs: o.Orgs, Databases: o.Databases, Operations: o.Operations,
		RunningInstances: o.RunningInstances, DeliveriesWaiting: o.DeliveriesDue, DeliveriesFailed: o.DeliveriesFailed}, nil
}

func (s *Server) adminOrg(ctx context.Context, o store.Org, queries map[ids.OrgID]int64) (gen.AdminOrg, error) {
	dbs, err := s.cfg.Store.CountOrgDatabases(ctx, o.ID)
	if err != nil {
		return gen.AdminOrg{}, err
	}

	members, err := s.cfg.Store.CountMembers(ctx, o.ID)
	if err != nil {
		return gen.AdminOrg{}, err
	}

	stored, err := s.cfg.Store.StorageUsed(ctx, o.ID)
	if err != nil {
		return gen.AdminOrg{}, err
	}

	l := plan.For(o.Plan, o.LimitOverrides)

	return gen.AdminOrg{Id: string(o.ID), Name: o.Name, Plan: o.Plan, Suspended: o.Suspended, Databases: dbs, Members: members, QueriesThisMonth: queries[o.ID],
		StorageBytes: stored, MaxStorageBytes: l.MaxStorageBytes, Limits: toLimits(l), LimitOverrides: toOverrides(o.LimitOverrides), CreateTime: o.CreatedAt}, nil
}

func (s *Server) monthQueries(ctx context.Context) (map[ids.OrgID]int64, error) {
	now := s.cfg.Now().UTC()
	rows, err := s.cfg.Store.QueriesByOrg(ctx, now.Format("2006-01")+"-01", now.Format("2006-01-02"))

	out := map[ids.OrgID]int64{}
	for _, r := range rows {
		out[r.OrgID] = r.Queries
	}

	return out, err
}

func (s *Server) ListAdminOrgs(ctx context.Context, req gen.ListAdminOrgsRequestObject) (gen.ListAdminOrgsResponseObject, error) {
	if _, err := s.needAdmin(ctx); err != nil {
		return nil, err
	}

	page, err := pageFrom(req.Params.PageSize, req.Params.PageToken)
	if err != nil {
		return nil, err
	}

	orgs, next, err := s.cfg.Store.ListOrgs(ctx, page)
	if err != nil {
		return nil, err
	}

	q, err := s.monthQueries(ctx)
	if err != nil {
		return nil, err
	}

	out := gen.AdminOrgList{Items: make([]gen.AdminOrg, 0, len(orgs)), NextPageToken: nextToken(next)}
	for _, o := range orgs {
		a, err := s.adminOrg(ctx, o, q)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, a)
	}

	return gen.ListAdminOrgs200JSONResponse(out), nil
}

func (s *Server) UpdateAdminOrg(ctx context.Context, req gen.UpdateAdminOrgRequestObject) (gen.UpdateAdminOrgResponseObject, error) {
	p, err := s.needAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var org store.Org

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		o, err := tx.GetOrg(ctx, ids.OrgID(req.Id))
		if errors.Is(err, store.ErrNotFound) {
			return errNotFound("organization")
		}

		if err != nil {
			return err
		}

		org = o
		// Each change is visible to the organization, with who made it.
		if req.Body.Plan != nil && *req.Body.Plan != o.Plan {
			newPlan := *req.Body.Plan
			if !plan.Exists(newPlan) {
				return errInvalid("plan", "there is no plan named "+newPlan)
			}
			if err := tx.SetOrgPlan(ctx, o.ID, newPlan); err != nil {
				return err
			}

			if err := s.audit(ctx, tx, o.ID, p.UserID, store.AuditOrgPlanChange, o.ID.Resource(), o.Plan+" -> "+newPlan+" (platform administrator)"); err != nil {
				return err
			}
			org.Plan = newPlan
		}

		if req.Body.LimitOverrides != nil {
			ov := fromOverrides(*req.Body.LimitOverrides)
			if err := ov.Validate(); err != nil {
				return errInvalid("limit_overrides", err.Error())
			}

			if ov != o.LimitOverrides {
				if err := tx.SetOrgLimits(ctx, o.ID, ov); err != nil {
					return err
				}

				detail := describeOverrides(o.LimitOverrides) + " -> " + describeOverrides(ov) + " (platform administrator)"
				if err := s.audit(ctx, tx, o.ID, p.UserID, store.AuditOrgLimitsChange, o.ID.Resource(), detail); err != nil {
					return err
				}
				org.LimitOverrides = ov
			}
		}

		if req.Body.Suspended != nil && *req.Body.Suspended != o.Suspended {
			action := store.AuditOrgResume
			if *req.Body.Suspended {
				action = store.AuditOrgSuspend
			}

			if err := tx.SetOrgSuspended(ctx, o.ID, *req.Body.Suspended); err != nil {
				return err
			}

			if err := s.audit(ctx, tx, o.ID, p.UserID, action, o.ID.Resource(), "platform administrator"); err != nil {
				return err
			}
			org.Suspended = *req.Body.Suspended
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	q, err := s.monthQueries(ctx)
	if err != nil {
		return nil, err
	}

	a, err := s.adminOrg(ctx, org, q)
	if err != nil {
		return nil, err
	}

	return gen.UpdateAdminOrg200JSONResponse(a), nil
}

func (s *Server) ListAdminOperations(ctx context.Context, req gen.ListAdminOperationsRequestObject) (gen.ListAdminOperationsResponseObject, error) {
	if _, err := s.needAdmin(ctx); err != nil {
		return nil, err
	}

	page, err := pageFrom(req.Params.PageSize, req.Params.PageToken)
	if err != nil {
		return nil, err
	}

	ops, next, err := s.cfg.Store.ListOperationsByState(ctx, store.OperationState(req.Params.State), page)
	if err != nil {
		return nil, err
	}

	out := gen.AdminOperationList{Items: make([]gen.AdminOperation, 0, len(ops)), NextPageToken: nextToken(next)}
	for _, o := range ops {
		out.Items = append(out.Items, gen.AdminOperation{OrgId: string(o.OrgID), Operation: toOperation(o)})
	}

	return gen.ListAdminOperations200JSONResponse(out), nil
}

// ---- status

type statusCache struct {
	mu   sync.Mutex
	at   time.Time
	data gen.ServiceStatus
}

const statusTTL = 10 * time.Second

func level(s gen.ServiceStatusStatus) int {
	switch s {
	case gen.ServiceStatusStatusOutage:
		return 2
	case gen.ServiceStatusStatusDegraded:
		return 1
	}

	return 0
}

// GetStatus reports whether the service is working, from signals it already has. It says nothing
// about who uses it. The result is cached for a few seconds, so polling it costs the store little.
func (s *Server) GetStatus(ctx context.Context, _ gen.GetStatusRequestObject) (gen.GetStatusResponseObject, error) {
	c := &s.status
	c.mu.Lock()
	defer c.mu.Unlock()

	now := s.cfg.Now()
	if !c.at.IsZero() && now.Sub(c.at) < statusTTL && now.After(c.at) {
		return gen.GetStatus200JSONResponse(c.data), nil
	}
	c.data, c.at = s.computeStatus(ctx, now), now

	return gen.GetStatus200JSONResponse(c.data), nil
}

func (s *Server) computeStatus(ctx context.Context, now time.Time) gen.ServiceStatus {
	type comp = struct {
		Detail *string                           `json:"detail,omitempty"`
		Name   string                            `json:"name"`
		Status gen.ServiceStatusComponentsStatus `json:"status"`
	}
	mk := func(name string, st gen.ServiceStatusStatus, detail string) comp {
		c := comp{Name: name, Status: gen.ServiceStatusComponentsStatus(st)}
		if detail != "" {
			c.Detail = &detail
		}

		return c
	}
	ok, degraded, outage := gen.ServiceStatusStatusOperational, gen.ServiceStatusStatusDegraded, gen.ServiceStatusStatusOutage

	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out := gen.ServiceStatus{UpdateTime: now.UTC(), Components: []comp{mk("API", ok, "")}}

	h, err := s.cfg.Store.Health(cctx, now, now.Add(-5*time.Minute))
	if err != nil {
		out.Components = append(out.Components, mk("Control plane database", outage, "The control plane's database did not answer."))
		out.Status = outage

		return out
	}
	out.Components = append(out.Components, mk("Control plane database", ok, ""))

	opSt, opDetail := ok, ""

	if h.OldestDueOperation != nil {
		switch wait := now.Sub(*h.OldestDueOperation); {
		case wait > 30*time.Minute:
			opSt, opDetail = outage, "Changes such as creating a database are not being processed."
		case wait > 5*time.Minute:
			opSt, opDetail = degraded, "Changes such as creating a database are delayed."
		}
	}
	out.Components = append(out.Components, mk("Database operations", opSt, opDetail))

	dbSt, dbDetail := ok, ""

	switch {
	case h.StaleInstances > 0 && h.StaleInstances >= h.RunningInstances:
		dbSt, dbDetail = outage, "No database host has reported recently."
	case h.StaleInstances > 0:
		dbSt, dbDetail = degraded, "Some database hosts have not reported recently."
	}
	out.Components = append(out.Components, mk("Database hosts", dbSt, dbDetail))

	whSt, whDetail := ok, ""
	if h.OldestDueDelivery != nil && now.Sub(*h.OldestDueDelivery) > 10*time.Minute {
		whSt, whDetail = degraded, "Webhook deliveries are delayed."
	}
	out.Components = append(out.Components, mk("Webhooks", whSt, whDetail))

	out.Status = ok
	for _, c := range out.Components {
		if level(gen.ServiceStatusStatus(c.Status)) > level(out.Status) {
			out.Status = gen.ServiceStatusStatus(c.Status)
		}
	}

	return out
}

func toAdminUser(u store.User) gen.AdminUser {
	return gen.AdminUser{Id: u.ID, Email: u.Email, EmailVerified: u.EmailVerifiedAt != nil, Suspended: u.Suspended, CreateTime: u.CreatedAt}
}

func (s *Server) FindAdminUser(ctx context.Context, req gen.FindAdminUserRequestObject) (gen.FindAdminUserResponseObject, error) {
	p, err := s.needAdmin(ctx)
	if err != nil {
		return nil, err
	}

	if ok, wait := s.lim.adminLookup.Allow(p.UserID); !ok {
		return nil, errTooMany(wait)
	}
	s.lim.adminLookup.Fail(p.UserID) // every lookup counts, found or not

	email, err := normalizeEmail(req.Params.Email)
	if err != nil {
		return nil, err
	}

	u, err := s.cfg.Store.GetUserByEmail(ctx, email)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("user")
	}

	if err != nil {
		return nil, err
	}

	// Looking someone up is itself recorded, in the administrator's own organization.
	if err := s.audit(ctx, s.cfg.Store, p.OrgID, p.UserID, store.AuditAdminUserLookup, "users/"+u.ID, ""); err != nil {
		return nil, err
	}

	return gen.FindAdminUser200JSONResponse(toAdminUser(u)), nil
}

func (s *Server) UpdateAdminUser(ctx context.Context, req gen.UpdateAdminUserRequestObject) (gen.UpdateAdminUserResponseObject, error) {
	p, err := s.needAdmin(ctx)
	if err != nil {
		return nil, err
	}

	if req.Id == p.UserID {
		return nil, newError(http.StatusConflict, problem.Conflict, "Conflict", "you cannot suspend yourself")
	}

	var user store.User

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		u, err := tx.GetUser(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) {
			return errNotFound("user")
		}

		if err != nil {
			return err
		}
		user = u

		if req.Body.Suspended == u.Suspended {
			return nil
		}

		action := store.AuditUserResume
		if req.Body.Suspended {
			action = store.AuditUserSuspend
		}

		if err := tx.SetUserSuspended(ctx, u.ID, req.Body.Suspended); err != nil {
			return err
		}
		user.Suspended = req.Body.Suspended

		return s.audit(ctx, tx, p.OrgID, p.UserID, action, "users/"+u.ID, u.Email)
	})
	if err != nil {
		return nil, err
	}

	return gen.UpdateAdminUser200JSONResponse(toAdminUser(user)), nil
}
