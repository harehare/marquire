package handler

import (
	"context"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
)

// cowBranchOf returns an active database that is a branch sharing its source's pages, with that
// instance, or the error to answer with. A branch made from a copy has none of its source's
// pages to merge by, and an ordinary database is no branch.
func cowBranchOf(ctx context.Context, tx store.Store, p *principal, id ids.DatabaseID) (store.Database, store.Instance, error) {
	d, err := tx.GetDatabase(ctx, p.OrgID, id)
	if err == store.ErrNotFound {
		return d, store.Instance{}, errNotFound("database")
	}

	if err != nil {
		return d, store.Instance{}, err
	}

	if d.State != store.DatabaseActive {
		return d, store.Instance{}, errConflict("the database is " + string(d.State) + ", not active")
	}

	in, err := tx.GetInstance(ctx, d.ID)
	if err == store.ErrNotFound {
		return d, in, errConflict("the database has not started yet")
	}

	if err != nil {
		return d, in, err
	}

	if in.CowOf == "" {
		return d, in, errConflict("only a branch made by sharing its source's pages can be merged or reset; others are copies, or are no branch")
	}

	return d, in, nil
}

// idle refuses a database that is being moved, compacted or changed by another operation.
func idle(ctx context.Context, tx store.Store, d store.Database, in store.Instance) error {
	if in.MoveTo != "" || in.Hold != "" {
		return errConflict("database " + d.Name + " is being moved, compacted or merged")
	}

	if busy, err := tx.HasActiveOperation(ctx, d.ID.Resource()); err != nil {
		return err
	} else if busy {
		return errConflict("another operation is changing database " + d.Name)
	}

	return nil
}

// MergeBranch publishes a branch's changes on the database it was cut from.
func (s *Server) MergeBranch(ctx context.Context, req gen.MergeBranchRequestObject) (gen.MergeBranchResponseObject, error) {
	op, err := s.onBase(ctx, req.Id, req.Params.IdempotencyKey, "mergeBranch/", store.OpMergeBranch, store.AuditDatabaseMerge, "onto ")
	if err != nil {
		return nil, err
	}

	return gen.MergeBranch202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}

// RevertMerge undoes the newest of those.
func (s *Server) RevertMerge(ctx context.Context, req gen.RevertMergeRequestObject) (gen.RevertMergeResponseObject, error) {
	op, err := s.onBase(ctx, req.Id, req.Params.IdempotencyKey, "revertMerge/", store.OpRevertMerge, store.AuditDatabaseMergeRevert, "on ")
	if err != nil {
		return nil, err
	}

	return gen.RevertMerge202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}

// onBase accepts an operation that writes a branch's source. Both are stopped while it runs, so it
// asks to be the only thing changing either.
func (s *Server) onBase(ctx context.Context, branch, key, name string, typ store.OperationType, action store.AuditAction, detail string) (gen.Operation, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return gen.Operation{}, err
	}

	return s.idempotent(ctx, p.OrgID, key, name+branch, struct{}{}, func(tx store.Store) (operationResult, error) {
		id := ids.DatabaseID(branch)
		if !p.mayUse(id) {
			return operationResult{}, errNotFound("database")
		}

		d, in, err := cowBranchOf(ctx, tx, p, id)
		if err != nil {
			return operationResult{}, err
		}

		// The change is made to the source: a token limited to some databases must reach it too.
		if !p.mayUse(in.CowOf) {
			return operationResult{}, errForbidden("the token may not change the database this branch was made from")
		}

		base, err := tx.GetDatabase(ctx, p.OrgID, in.CowOf)
		if err == store.ErrNotFound {
			return operationResult{}, errConflict("the database this branch was made from is gone")
		}

		if err != nil {
			return operationResult{}, err
		}

		if base.State != store.DatabaseActive {
			return operationResult{}, errConflict("the database this branch was made from is " + string(base.State) + ", not active")
		}

		baseIn, err := tx.GetInstance(ctx, base.ID)
		if err != nil {
			return operationResult{}, errConflict("the database this branch was made from has not started yet")
		}

		if err := idle(ctx, tx, d, in); err != nil {
			return operationResult{}, err
		}

		if err := idle(ctx, tx, base, baseIn); err != nil {
			return operationResult{}, err
		}

		// The source's other branches read its pages as they were cut, and a merge only adds a commit
		// (mq-db keeps what they read), so they do not stop it.
		now := s.cfg.Now()

		op := newOperation(ctx, p.OrgID, typ, d.ID.Resource(), d.ID.Resource(), now)
		if err := s.audit(ctx, tx, p.OrgID, p.UserID, action, d.ID.Resource(), detail+"databases/"+string(base.ID)); err != nil {
			return operationResult{}, err
		}

		return op, tx.CreateOperation(ctx, op)
	})
}

// ResetBranch throws away a branch's changes.
func (s *Server) ResetBranch(ctx context.Context, req gen.ResetBranchRequestObject) (gen.ResetBranchResponseObject, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return nil, err
	}
	toFork := req.Body != nil && req.Body.ToFork != nil && *req.Body.ToFork

	op, err := s.idempotent(ctx, p.OrgID, req.Params.IdempotencyKey, "resetBranch/"+req.Id, toFork, func(tx store.Store) (operationResult, error) {
		id := ids.DatabaseID(req.Id)
		if !p.mayUse(id) {
			return operationResult{}, errNotFound("database")
		}

		d, in, err := cowBranchOf(ctx, tx, p, id)
		if err != nil {
			return operationResult{}, err
		}

		if err := idle(ctx, tx, d, in); err != nil {
			return operationResult{}, err
		}

		// mq-db refuses to reset what other branches read from.
		if n, err := tx.CountCowBranches(ctx, d.ID); err != nil {
			return operationResult{}, err
		} else if n > 0 {
			return operationResult{}, errConflict("the branch has branches of its own that read its pages; delete them first")
		}
		now := s.cfg.Now()

		typ, to := store.OpResetBranch, "its source's newest commit"
		if toFork {
			typ, to = store.OpResetBranchToFork, "the commit it was cut from"
		}

		op := newOperation(ctx, p.OrgID, typ, d.ID.Resource(), d.ID.Resource(), now)
		if err := s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditDatabaseReset, d.ID.Resource(), "to "+to); err != nil {
			return operationResult{}, err
		}

		return op, tx.CreateOperation(ctx, op)
	})
	if err != nil {
		return nil, err
	}

	return gen.ResetBranch202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}
