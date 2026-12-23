package handler

import (
	"context"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// CompactDatabase starts a compaction: the database is stopped, its store is vacuumed and a new
// base backup is taken on the new log (see jobs and agent.compact). The backup is made here, as
// a pending row, so the quota is checked and the person can see it; the job fills it in.
func (s *Server) CompactDatabase(ctx context.Context, req gen.CompactDatabaseRequestObject) (gen.CompactDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}

	op, err := s.idempotent(ctx, p.OrgID, req.Params.IdempotencyKey, "compactDatabase/"+req.Id, struct{}{}, func(tx store.Store) (operationResult, error) {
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
		if err == store.ErrNotFound || (err == nil && in.AgentID == "") {
			return operationResult{}, errConflict("the database has not started yet; there is nothing to compact")
		}

		if err != nil {
			return operationResult{}, err
		}

		if in.MoveTo != "" || in.Hold != "" {
			return operationResult{}, errConflict("the database is being moved or compacted")
		}

		if in.CowOf != "" {
			return operationResult{}, errConflict("this database is a copy-on-write branch and shares pages with its source; it cannot be compacted")
		}

		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return operationResult{}, err
		}

		if n, err := tx.CountCowBranches(ctx, d.ID); err != nil {
			return operationResult{}, err
		} else if n > 0 {
			return operationResult{}, errConflict("the database has branches that read its pages; compacting would break them. Delete them or let them expire first")
		}

		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return operationResult{}, err
		}

		if err := tx.LockOrg(ctx, org.ID); err != nil {
			return operationResult{}, err
		}
		limits := plan.For(org.Plan, org.LimitOverrides)

		n, err := tx.CountBackups(ctx, p.OrgID, d.ID)
		if err != nil {
			return operationResult{}, err
		}

		if n >= limits.MaxBackupsPerDatabase {
			return operationResult{}, errQuota("backups per database (delete one: compacting takes a new one)", limits.MaxBackupsPerDatabase)
		}
		// The new backup is about the size the store will have, at most the size it has.
		var size int64
		if in.StoreBytes != nil {
			size = *in.StoreBytes
		}

		used, err := tx.StorageUsed(ctx, org.ID)
		if err != nil {
			return operationResult{}, err
		}

		// A store that is over the limit all by itself is let through: compacting is the only way it
		// can get smaller, and at its file size limit nothing else can change it.
		if used+size > limits.MaxStorageBytes && size <= limits.MaxStorageBytes {
			return operationResult{}, errStorageFull(limits.MaxStorageBytes)
		}
		now := s.cfg.Now()

		b := store.Backup{ID: ids.New(), OrgID: p.OrgID, DatabaseID: d.ID, Kind: store.BackupCompact, State: store.BackupPending, CreatedAt: now}
		if err := tx.CreateBackup(ctx, b); err != nil {
			return operationResult{}, err
		}

		op := newOperation(ctx, p.OrgID, store.OpCompactDatabase, d.ID.Resource(), "backups/"+b.ID, now)
		if err := s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditDatabaseCompact, d.ID.Resource(), "new backup backups/"+b.ID); err != nil {
			return operationResult{}, err
		}

		return op, tx.CreateOperation(ctx, op)
	})
	if err != nil {
		return nil, err
	}

	return gen.CompactDatabase202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}
