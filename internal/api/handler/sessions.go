package handler

import (
	"context"
	"errors"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/browserauth"
	"github.com/harehare/marquire/internal/store"
)

func toSession(t store.Token, current string) gen.Session {
	return gen.Session{Id: t.ID, OrgId: string(t.OrgID), UserAgent: t.UserAgent, Ip: t.IP, LastUsedIp: t.LastUsedIP,
		CreateTime: t.CreatedAt, LastUsedTime: t.LastUsedAt, ExpireTime: t.ExpiresAt, Current: t.ID == current}
}

func (s *Server) ListSessions(ctx context.Context, _ gen.ListSessionsRequestObject) (gen.ListSessionsResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	items, err := s.cfg.Store.ListSessions(ctx, p.UserID, s.cfg.Now())
	if err != nil {
		return nil, err
	}

	out := gen.SessionList{Items: make([]gen.Session, 0, len(items))}
	for _, t := range items {
		out.Items = append(out.Items, toSession(t, p.TokenID))
	}

	return gen.ListSessions200JSONResponse(out), nil
}

func (s *Server) RevokeSession(ctx context.Context, req gen.RevokeSessionRequestObject) (gen.RevokeSessionResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.RevokeSession(ctx, p.UserID, req.Id, s.cfg.Now()); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditSessionRevoke, "tokens/"+req.Id, "")
	})
	if err == nil || errors.Is(err, store.ErrNotFound) {
		browserauth.Drop(ctx, req.Id)
	}

	if errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("session")
	} else if err != nil {
		return nil, err
	}

	return gen.RevokeSession204Response{}, nil
}

func (s *Server) RevokeOtherSessions(ctx context.Context, _ gen.RevokeOtherSessionsRequestObject) (gen.RevokeOtherSessionsResponseObject, error) {
	p, err := needUser(ctx, false)
	if err != nil {
		return nil, err
	}
	var n int

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		var err error
		if n, err = tx.RevokeUserSessions(ctx, p.UserID, p.TokenID, s.cfg.Now()); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditSessionRevokeOthers, "users/"+p.UserID, "")
	})
	if err != nil {
		return nil, err
	}

	return gen.RevokeOtherSessions200JSONResponse(gen.SessionsRevoked{Revoked: n}), nil
}
