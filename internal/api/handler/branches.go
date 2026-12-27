package handler

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// DefaultBranchTTL is how long a branch lives when the request does not say.
const DefaultBranchTTL = 7 * 24 * time.Hour

// BranchDatabase makes a database that expires and starts as another is now. It shares the
// source's pages (mq-db's branch), so it is made at once whatever the size, on the source's host.
func (s *Server) BranchDatabase(ctx context.Context, req gen.BranchDatabaseRequestObject) (gen.BranchDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return nil, err
	}
	b := req.Body

	op, err := s.idempotent(ctx, p.OrgID, req.Params.IdempotencyKey, "branchDatabase/"+req.Id, b, func(tx store.Store) (operationResult, error) {
		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return operationResult{}, err
		}
		// Locked before the source is read: a delete or a compaction of it takes the same lock.
		if err := tx.LockOrg(ctx, org.ID); err != nil {
			return operationResult{}, err
		}

		src, err := tx.GetDatabase(ctx, p.OrgID, ids.DatabaseID(req.Id))
		if err == store.ErrNotFound {
			return operationResult{}, errNotFound("database")
		}

		if err != nil {
			return operationResult{}, err
		}

		if src.State != store.DatabaseActive {
			return operationResult{}, errConflict("the database is " + string(src.State) + ", not active")
		}

		limits := plan.For(org.Plan, org.LimitOverrides)

		n, err := tx.CountBranches(ctx, org.ID)
		if err != nil {
			return operationResult{}, err
		}

		if n >= limits.MaxBranches {
			return operationResult{}, errQuota("branches", limits.MaxBranches)
		}
		now := s.cfg.Now()

		if err := s.branchable(ctx, tx, src); err != nil {
			return operationResult{}, err
		}

		ttl := DefaultBranchTTL
		if b.TtlSeconds != nil {
			ttl = time.Duration(*b.TtlSeconds) * time.Second
		}
		expires := now.Add(ttl)

		// A branch is a scratch copy: it is neither replicated nor kept running.
		cfg := src.Config
		cfg.Replicated, cfg.IdleAfterS = nil, nil
		cfg.Protected, cfg.RequireReview, cfg.ReviewByAdmins = nil, nil, nil // a scratch copy is for writing to
		cfg.SearchLog, cfg.SemanticSearch, cfg.DocumentHistory = nil, nil, nil

		d := store.Database{ID: ids.NewDatabaseID(), OrgID: p.OrgID, Name: b.Name, MqdbVersion: src.MqdbVersion, State: store.DatabaseCreating, Config: cfg,
			Version: 1, Generation: 1, RestoredFromDatabase: src.ID,
			BranchedFrom: src.ID, ExpiresAt: &expires, CreatedAt: now, UpdatedAt: now}
		if err := tx.CreateDatabase(ctx, d); err == store.ErrAlreadyExists {
			return operationResult{}, errConflict(fmt.Sprintf("database %q already exists", b.Name))
		} else if err != nil {
			return operationResult{}, err
		}

		op := newOperation(ctx, p.OrgID, store.OpBranchDatabase, d.ID.Resource(), d.ID.Resource(), now)
		if err := s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditDatabaseBranch, d.ID.Resource(), "of databases/"+string(src.ID)+", until "+expires.UTC().Format(time.RFC3339)); err != nil {
			return operationResult{}, err
		}

		return op, tx.CreateOperation(ctx, op)
	})
	if err != nil {
		return nil, err
	}

	return gen.BranchDatabase202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}

// branchable refuses a source whose pages cannot be shared now: one that is itself a branch
// sharing pages, or one whose store is being moved, rewritten or otherwise worked on. A source
// with no instance yet is left to the job.
func (s *Server) branchable(ctx context.Context, tx store.Store, src store.Database) error {
	in, err := tx.GetInstance(ctx, src.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}

	if in.CowOf != "" {
		return errConflict("this database is a branch, which cannot be branched; detach it first")
	}

	busy, err := tx.HasActiveOperation(ctx, src.ID.Resource())
	if err != nil {
		return err
	}

	if busy || in.MoveTo != "" || in.Hold != "" {
		return errConflict("the database is busy with another operation; try again")
	}

	return nil
}
