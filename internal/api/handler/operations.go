package handler

import (
	"context"
	"strings"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// operationDatabase is the database an operation is on: each is on one.
func operationDatabase(o store.Operation) ids.DatabaseID {
	db, _ := strings.CutPrefix(o.Target, "databases/")
	return ids.DatabaseID(db)
}

func (s *Server) ListOperations(ctx context.Context, req gen.ListOperationsRequestObject) (gen.ListOperationsResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	page, err := pageFrom(req.Params.PageSize, req.Params.PageToken)
	if err != nil {
		return nil, err
	}

	items, next, err := s.cfg.Store.ListOperations(ctx, p.OrgID, deref(req.Params.Target), page)
	if err != nil {
		return nil, err
	}

	out := gen.OperationList{Items: make([]gen.Operation, 0, len(items)), NextPageToken: nextToken(next)}
	for _, o := range items {
		if !p.mayUse(operationDatabase(o)) {
			continue
		}
		out.Items = append(out.Items, toOperation(o))
	}

	return gen.ListOperations200JSONResponse(out), nil
}

func (s *Server) GetOperation(ctx context.Context, req gen.GetOperationRequestObject) (gen.GetOperationResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	o, err := s.cfg.Store.GetOperation(ctx, p.OrgID, req.Id)
	if err == store.ErrNotFound {
		return nil, errNotFound("operation")
	}

	if err != nil {
		return nil, err
	}

	if !p.mayUse(operationDatabase(o)) {
		return nil, errNotFound("operation")
	}

	return gen.GetOperation200JSONResponse(toOperation(o)), nil
}

func (s *Server) CancelOperation(ctx context.Context, req gen.CancelOperationRequestObject) (gen.CancelOperationResponseObject, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return nil, err
	}

	o, err := s.cfg.Store.GetOperation(ctx, p.OrgID, req.Id)
	if err == store.ErrNotFound || err == nil && !p.mayUse(operationDatabase(o)) {
		return nil, errNotFound("operation")
	}

	if err != nil {
		return nil, err
	}

	if p.access(operationDatabase(o)) != store.AccessWrite {
		return nil, errReadOnly()
	}

	o, err = s.cfg.Store.CancelOperation(ctx, p.OrgID, req.Id, s.cfg.Now())
	if err == store.ErrNotFound {
		return nil, errNotFound("operation")
	}

	if err == store.ErrConflict {
		return nil, errConflict("only a pending operation can be cancelled (state: " + string(o.State) + ")")
	}

	if err != nil {
		return nil, err
	}

	return gen.CancelOperation200JSONResponse(toOperation(o)), nil
}
