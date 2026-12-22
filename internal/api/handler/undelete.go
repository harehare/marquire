package handler

import (
	"context"
	"errors"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// deletedDatabase loads a deleted database that nothing is working on.
func deletedDatabase(ctx context.Context, tx store.Store, p *principal, id string) (store.Database, error) {
	if !p.mayUse(ids.DatabaseID(id)) {
		return store.Database{}, errNotFound("deleted database")
	}

	d, err := tx.GetDeletedDatabase(ctx, p.OrgID, ids.DatabaseID(id))
	if errors.Is(err, store.ErrNotFound) {
		return d, errNotFound("deleted database")
	}

	if err != nil {
		return d, err
	}

	if busy, err := tx.HasActiveOperation(ctx, d.ID.Resource()); err != nil {
		return d, err
	} else if busy {
		return d, errConflict("the database is being deleted or removed; try again when that finishes")
	}

	return d, nil
}

// UndeleteDatabase brings a deleted database back, with its documents and backups.
func (s *Server) UndeleteDatabase(ctx context.Context, req gen.UndeleteDatabaseRequestObject) (gen.UndeleteDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}
	var out gen.Database

	var tag string

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return err
		}

		if err := tx.LockOrg(ctx, org.ID); err != nil {
			return err
		}

		d, err := deletedDatabase(ctx, tx, p, req.Id)
		if err != nil {
			return err
		}
		n, err := tx.CountDatabases(ctx, org.ID)
		if err != nil {
			return err
		}

		if limit := plan.For(org.Plan, org.LimitOverrides).MaxDatabases; n >= limit {
			return errQuota("databases", limit)
		}

		if d.Config.AlwaysOn() {
			if err := s.checkIdle(ctx, tx, org, d.Config, d.ID); err != nil {
				return err
			}
		}

		if req.Body != nil && req.Body.Name != nil {
			d.Name = *req.Body.Name
		}
		now := s.cfg.Now()
		d.State, d.DeletedAt, d.PurgeAt, d.UpdatedAt, d.Version = store.DatabaseActive, nil, nil, now, d.Version+1

		if err := tx.UpdateDatabase(ctx, d); err != nil {
			if errors.Is(err, store.ErrAlreadyExists) {
				return errConflict("a database has taken this name; send another name")
			}

			return err
		}

		if err := tx.ReleaseInstance(ctx, d.ID, now); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		out, tag = toDatabase(d), etag(d.Version)

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditDatabaseUndelete, d.ID.Resource(), d.Name)
	})
	if err != nil {
		return nil, err
	}

	return gen.UndeleteDatabase200JSONResponse{Body: out, Headers: gen.UndeleteDatabase200ResponseHeaders{ETag: &tag}}, nil
}

// PurgeDatabase removes a deleted database for good without waiting for its time.
func (s *Server) PurgeDatabase(ctx context.Context, req gen.PurgeDatabaseRequestObject) (gen.PurgeDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}

	op, err := s.idempotent(ctx, p.OrgID, req.Params.IdempotencyKey, "purgeDatabase/"+req.Id, struct{}{}, func(tx store.Store) (operationResult, error) {
		d, err := deletedDatabase(ctx, tx, p, req.Id)
		if err != nil {
			return operationResult{}, err
		}
		now := s.cfg.Now()
		// Due now, so that the scheduler takes it up again if this removal fails.
		d.PurgeAt, d.UpdatedAt, d.Version = &now, now, d.Version+1

		if err := tx.UpdateDatabase(ctx, d); err != nil {
			return operationResult{}, err
		}
		op := newOperation(ctx, p.OrgID, store.OpDeleteDatabase, d.ID.Resource(), d.ID.Resource(), now)
		if err := tx.CreateOperation(ctx, op); err != nil {
			return operationResult{}, err
		}

		return op, s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditDatabasePurge, d.ID.Resource(), d.Name)
	})
	if err != nil {
		return nil, err
	}

	return gen.PurgeDatabase202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}
