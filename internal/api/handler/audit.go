package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/harehare/marquire/internal/ids"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/telemetry"
)

// audit appends to the tamper-evident log, in the caller's transaction when there is one, so a
// change and its record succeed or fail together. detail must never hold a secret.
func (s *Server) audit(ctx context.Context, st store.Store, orgID ids.OrgID, actor string, action store.AuditAction, target, detail string) error {
	_, err := st.AppendAudit(ctx, store.AuditEvent{At: s.cfg.Now(), OrgID: orgID, Actor: actor, Action: action, Target: target, Detail: detail})
	if err == nil {
		s.cfg.Telemetry.M.AuditEvents.Add(ctx, 1, telemetry.Attr("action", string(action)))
	}

	return err
}

// emailRef identifies an address in the log without storing it.
func emailRef(email string) string {
	h := sha256.Sum256([]byte(email))
	return "email:" + hex.EncodeToString(h[:6])
}

// actor is the authenticated user of the request, or "system".
func actor(ctx context.Context) string {
	if p := principalFrom(ctx); p != nil {
		return p.UserID
	}

	return "system"
}

// ListAuditLog shows an organization's administrators what happened in it, newest first.
// Events that belong to no organization (failed logins, password resets) are not shown here.
func (s *Server) ListAuditLog(ctx context.Context, req gen.ListAuditLogRequestObject) (gen.ListAuditLogResponseObject, error) {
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

	items, next, err := s.cfg.Store.ListOrgAudit(ctx, p.OrgID, deref(req.Params.Action), page)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errInvalid("page_token", "invalid page_token")
	}

	if err != nil {
		return nil, err
	}

	out := gen.AuditEventList{Items: make([]gen.AuditEvent, 0, len(items)), NextPageToken: nextToken(next)}
	for _, e := range items {
		out.Items = append(out.Items, gen.AuditEvent{Seq: e.Seq, Time: e.At, Actor: e.Actor, Action: string(e.Action), Target: e.Target, Detail: e.Detail})
	}

	return gen.ListAuditLog200JSONResponse(out), nil
}
