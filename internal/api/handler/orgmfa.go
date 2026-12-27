package handler

// An organization that requires multi-factor authentication of its members.

import (
	"context"
	"github.com/harehare/marquire/internal/ids"
	"net/http"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/problem"
	"github.com/harehare/marquire/internal/store"
)

func errOrgMFA() *Error {
	return newError(http.StatusForbidden, problem.OrgMFARequired, "Forbidden", "this organization requires multi-factor authentication; turn it on for your account (console, or POST /v1/mfa/totp/setup)")
}

func (s *Server) GetMfaRequirement(ctx context.Context, req gen.GetMfaRequirementRequestObject) (gen.GetMfaRequirementResponseObject, error) {
	p, err := need(ctx, gen.OrgAdmin)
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

	return gen.GetMfaRequirement200JSONResponse{Required: o.RequireMFA}, nil
}

func (s *Server) SetMfaRequirement(ctx context.Context, req gen.SetMfaRequirementRequestObject) (gen.SetMfaRequirementResponseObject, error) {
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

	u, err := s.cfg.Store.GetUser(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	// Whoever turns it on must pass it, or they would shut themselves out.
	if req.Body.Required && u.MFAEnabledAt == nil {
		return nil, errInvalid("required", "turn on multi-factor authentication for your own account first")
	}

	what := "not required"
	if req.Body.Required {
		what = "required"
	}

	was := req.Body.Required
	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return err
		}
		was = org.RequireMFA

		if err := tx.SetOrgRequireMFA(ctx, p.OrgID, req.Body.Required); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditOrgRequireMFA, p.OrgID.Resource(), what)
	})
	if err != nil {
		return nil, err
	}

	if was != req.Body.Required {
		s.notifyOrgSecurity(ctx, p, "", "Multi-factor authentication is now "+what+" of the members.")
	}

	return gen.SetMfaRequirement200JSONResponse{Required: req.Body.Required}, nil
}

func errOrgSSO(org ids.OrgID) *Error {
	return newError(http.StatusForbidden, problem.OrgSSORequired, "Forbidden", "this organization requires single sign-on: sign in with its identity provider at /login?sso_org="+string(org)+" (the console's sign-in page, \"Single sign-on\")")
}
