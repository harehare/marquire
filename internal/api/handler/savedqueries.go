package handler

import (
	"context"
	"errors"
	"strings"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// maxSavedQueries is per author and database.
const maxSavedQueries = 100

func toSavedQuery(q store.SavedQuery, p *principal) gen.SavedQuery {
	out := gen.SavedQuery{Id: q.ID, Name: q.Name, Query: q.Query, Visibility: gen.SavedQueryVisibilityPrivate, Mine: q.UserID == p.UserID, CreateTime: q.CreatedAt, UpdateTime: q.UpdatedAt}
	if q.Shared {
		out.Visibility = gen.SavedQueryVisibilityOrganization
	}

	if q.Author != "" {
		out.Author = &q.Author
	}

	return out
}

// savedQueriesOf returns the caller, if they hold scope and the database is one they can reach.
func (s *Server) savedQueriesOf(ctx context.Context, scope gen.Scope, id ids.DatabaseID) (*principal, error) {
	p, err := need(ctx, scope)
	if err != nil {
		return nil, err
	}

	if !p.mayUse(id) {
		return nil, errNotFound("database")
	}

	if _, err := s.cfg.Store.GetDatabase(ctx, p.OrgID, id); errors.Is(err, store.ErrNotFound) {
		return nil, errNotFound("database")
	} else if err != nil {
		return nil, err
	}

	return p, nil
}

func (s *Server) ListSavedQueries(ctx context.Context, req gen.ListSavedQueriesRequestObject) (gen.ListSavedQueriesResponseObject, error) {
	p, err := s.savedQueriesOf(ctx, gen.DbRead, ids.DatabaseID(req.Id))
	if err != nil {
		return nil, err
	}

	all, err := s.cfg.Store.ListSavedQueries(ctx, ids.DatabaseID(req.Id), p.UserID)
	if err != nil {
		return nil, err
	}

	out := gen.SavedQueryList{Items: []gen.SavedQuery{}}
	for _, q := range all {
		out.Items = append(out.Items, toSavedQuery(q, p))
	}

	return gen.ListSavedQueries200JSONResponse(out), nil
}

// checkSaved tidies the name and refuses one the author has already used, or one query too many.
func checkSaved(ctx context.Context, tx store.Store, q *store.SavedQuery) error {
	q.Name = strings.TrimSpace(q.Name)

	if q.Name == "" {
		return errInvalid("name", "a saved query needs a name")
	}

	if strings.TrimSpace(q.Query) == "" {
		return errInvalid("query", "there is no query to save")
	}

	all, err := tx.ListSavedQueries(ctx, q.DatabaseID, q.UserID)
	if err != nil {
		return err
	}
	others := 0

	for _, x := range all {
		if x.UserID != q.UserID || x.ID == q.ID {
			continue
		}

		if x.Name == q.Name {
			return errConflict("you have already saved a query by this name")
		}
		others++
	}

	if others >= maxSavedQueries {
		return errQuota("saved queries of one member in a database", maxSavedQueries)
	}

	return nil
}

func savedQueryTarget(q store.SavedQuery) string { return q.DatabaseID.Resource() + "/queries/" + q.ID }

func (s *Server) CreateSavedQuery(ctx context.Context, req gen.CreateSavedQueryRequestObject) (gen.CreateSavedQueryResponseObject, error) {
	p, err := s.savedQueriesOf(ctx, gen.DbWrite, ids.DatabaseID(req.Id))
	if err != nil {
		return nil, err
	}

	b, now := req.Body, s.cfg.Now()
	q := store.SavedQuery{ID: ids.New(), OrgID: p.OrgID, DatabaseID: ids.DatabaseID(req.Id), UserID: p.UserID, Name: b.Name, Query: b.Query,
		Shared: b.Visibility != nil && *b.Visibility == gen.SavedQueryVisibilityOrganization, CreatedAt: now, UpdatedAt: now}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		if err := checkSaved(ctx, tx, &q); err != nil {
			return err
		}

		if err := tx.CreateSavedQuery(ctx, q); err != nil {
			return err
		}

		if q, err = tx.GetSavedQuery(ctx, q.DatabaseID, q.ID); err != nil || !q.Shared {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditSavedQueryShare, savedQueryTarget(q), "")
	})
	if err != nil {
		return nil, err
	}

	return gen.CreateSavedQuery201JSONResponse(toSavedQuery(q, p)), nil
}

// UpdateSavedQuery is for the author alone: what others run by its name must not change under them
// by anyone else's hand.
func (s *Server) UpdateSavedQuery(ctx context.Context, req gen.UpdateSavedQueryRequestObject) (gen.UpdateSavedQueryResponseObject, error) {
	p, err := s.savedQueriesOf(ctx, gen.DbWrite, ids.DatabaseID(req.Id))
	if err != nil {
		return nil, err
	}

	var q store.SavedQuery

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}

		q, err = tx.GetSavedQuery(ctx, ids.DatabaseID(req.Id), req.QueryId)
		if errors.Is(err, store.ErrNotFound) || err == nil && !q.VisibleTo(p.UserID) {
			return errNotFound("saved query")
		} else if err != nil {
			return err
		}

		if q.UserID != p.UserID {
			return errForbidden("only its author can change a saved query; save a copy of your own")
		}
		b, was := req.Body, q.Shared

		if b.Name != nil {
			q.Name = *b.Name
		}

		if b.Query != nil {
			q.Query = *b.Query
		}

		if b.Visibility != nil {
			q.Shared = *b.Visibility == gen.SavedQueryVisibilityOrganization
		}

		if err := checkSaved(ctx, tx, &q); err != nil {
			return err
		}
		q.UpdatedAt = s.cfg.Now()

		if err := tx.UpdateSavedQuery(ctx, q); err != nil {
			return err
		}

		switch {
		case q.Shared && !was:
			return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditSavedQueryShare, savedQueryTarget(q), "")
		case q.Shared:
			return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditSavedQueryUpdate, savedQueryTarget(q), "")
		case was:
			return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditSavedQueryUnshare, savedQueryTarget(q), "")
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return gen.UpdateSavedQuery200JSONResponse(toSavedQuery(q, p)), nil
}

func (s *Server) DeleteSavedQuery(ctx context.Context, req gen.DeleteSavedQueryRequestObject) (gen.DeleteSavedQueryResponseObject, error) {
	p, err := s.savedQueriesOf(ctx, gen.DbWrite, ids.DatabaseID(req.Id))
	if err != nil {
		return nil, err
	}

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		q, err := tx.GetSavedQuery(ctx, ids.DatabaseID(req.Id), req.QueryId)
		if errors.Is(err, store.ErrNotFound) || err == nil && !q.VisibleTo(p.UserID) {
			return errNotFound("saved query")
		} else if err != nil {
			return err
		}

		if q.UserID != p.UserID && !p.has(gen.OrgAdmin) {
			return errForbidden("only its author or an administrator can delete a shared query")
		}

		if err := tx.DeleteSavedQuery(ctx, q.ID); err != nil || !q.Shared {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditSavedQueryDelete, savedQueryTarget(q), "")
	})
	if err != nil {
		return nil, err
	}

	return gen.DeleteSavedQuery204Response{}, nil
}
