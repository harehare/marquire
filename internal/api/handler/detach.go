package handler

import (
	"context"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// DetachDatabase makes a copy-on-write branch a database of its own: its store is rewritten with
// every page it uses (it read most of them from its source), it gets a write-ahead log and a base
// backup, and it stops expiring. The branch is stopped meanwhile, like a compaction. It is the way
// to keep a branch.
func (s *Server) DetachDatabase(ctx context.Context, req gen.DetachDatabaseRequestObject) (gen.DetachDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}

	op, err := s.idempotent(ctx, p.OrgID, req.Params.IdempotencyKey, "detachDatabase/"+req.Id, struct{}{}, func(tx store.Store) (operationResult, error) {
		d, err := tx.GetDatabase(ctx, p.OrgID, ids.DatabaseID(req.Id))
		if err == store.ErrNotFound {
			return operationResult{}, errNotFound("database")
		}

		if err != nil {
			return operationResult{}, err
		}

		if d.State != store.DatabaseActive {
			return operationResult{}, errConflict("the database is " + string(d.State) + ", not active")
		}

		in, err := tx.GetInstance(ctx, d.ID)
		if err == store.ErrNotFound {
			return operationResult{}, errConflict("the database has not started yet")
		}

		if err != nil {
			return operationResult{}, err
		}

		if in.CowOf == "" {
			return operationResult{}, errConflict("only a branch made by sharing its source's pages can be detached; others are already standalone")
		}

		if in.MoveTo != "" || in.Hold != "" {
			return operationResult{}, errConflict("the database is being moved or compacted")
		}

		if busy, err := tx.HasActiveOperation(ctx, d.ID.Resource()); err != nil {
			return operationResult{}, err
		} else if busy {
			return operationResult{}, errConflict("another operation is changing the database")
		}

		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return operationResult{}, err
		}

		if err := tx.LockOrg(ctx, org.ID); err != nil {
			return operationResult{}, err
		}
		limits := plan.For(org.Plan, org.LimitOverrides)

		// Detached, it counts as a database, not as a branch.
		nd, err := tx.CountDatabases(ctx, org.ID)
		if err != nil {
			return operationResult{}, err
		}

		if nd >= limits.MaxDatabases {
			return operationResult{}, errQuota("databases (a detached branch is a database)", limits.MaxDatabases)
		}

		nb, err := tx.CountBackups(ctx, p.OrgID, d.ID)
		if err != nil {
			return operationResult{}, err
		}

		if nb >= limits.MaxBackupsPerDatabase {
			return operationResult{}, errQuota("backups per database", limits.MaxBackupsPerDatabase)
		}
		// Detached, the branch holds every page it uses: about the size of its source, and then a
		// backup of that.
		var size int64
		if base, err := tx.GetInstance(ctx, in.CowOf); err == nil && base.StoreBytes != nil {
			size = *base.StoreBytes
		}

		used, err := tx.StorageUsed(ctx, org.ID)
		if err != nil {
			return operationResult{}, err
		}

		if used+2*size > limits.MaxStorageBytes {
			return operationResult{}, errStorageFull(limits.MaxStorageBytes)
		}
		now := s.cfg.Now()

		b := store.Backup{ID: ids.New(), OrgID: p.OrgID, DatabaseID: d.ID, Kind: store.BackupCompact, State: store.BackupPending, CreatedAt: now}
		if err := tx.CreateBackup(ctx, b); err != nil {
			return operationResult{}, err
		}

		op := newOperation(ctx, p.OrgID, store.OpDetachDatabase, d.ID.Resource(), "backups/"+b.ID, now)
		if err := s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditDatabaseDetach, d.ID.Resource(), "of databases/"+string(in.CowOf)+"; new backup backups/"+b.ID); err != nil {
			return operationResult{}, err
		}

		return op, tx.CreateOperation(ctx, op)
	})
	if err != nil {
		return nil, err
	}

	return gen.DetachDatabase202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}
