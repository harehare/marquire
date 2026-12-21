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

// BranchDatabase copies a database into a new one that expires. The copy is made from a backup
// taken for the purpose (kind "branch"), which the job removes once the branch is ready, so the
// source keeps serving and is not changed.
func (s *Server) BranchDatabase(ctx context.Context, req gen.BranchDatabaseRequestObject) (gen.BranchDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return nil, err
	}
	b := req.Body

	op, err := s.idempotent(ctx, p.OrgID, req.Params.IdempotencyKey, "branchDatabase/"+req.Id, b, func(tx store.Store) (operationResult, error) {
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

		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return operationResult{}, err
		}

		if err := tx.LockOrg(ctx, org.ID); err != nil {
			return operationResult{}, err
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

		// From a point in time: the newest backup at or before it, with the log replayed to it.
		var at *time.Time
		var from store.Backup

		if b.FromTime != nil {
			t := b.FromTime.UTC()
			if t.After(now.Add(time.Minute)) {
				return operationResult{}, errInvalid("from_time", "must not be in the future")
			}

			bk, err := backupBefore(ctx, tx, p.OrgID, src.ID, t)
			if err != nil {
				return operationResult{}, err
			}

			if bk == nil {
				return operationResult{}, errInvalid("from_time", "the database has no backup from before then, so it cannot be rebuilt as it was; ask for a later time")
			}
			at, from = &t, *bk
		}

		cow := false

		if at == nil {
			if cow, err = s.cowAllowed(ctx, tx, src); err != nil {
				return operationResult{}, err
			}
		}

		var snap store.Backup

		if at != nil {
			// The copy is about the size of the backup, and the backup stays where it is.
			used, err := tx.StorageUsed(ctx, org.ID)
			if err != nil {
				return operationResult{}, err
			}

			if used+from.Bytes > limits.MaxStorageBytes {
				return operationResult{}, errStorageFull(limits.MaxStorageBytes)
			}
		} else if !cow {
			// While it is made there is the source, the copy taken from it and the branch: about
			// two more of the source's size. A source never measured counts as empty.
			var size int64

			if in, err := tx.GetInstance(ctx, src.ID); err == nil && in.StoreBytes != nil {
				size = *in.StoreBytes
			} else if err != nil && err != store.ErrNotFound {
				return operationResult{}, err
			}

			used, err := tx.StorageUsed(ctx, org.ID)
			if err != nil {
				return operationResult{}, err
			}

			if used+2*size > limits.MaxStorageBytes {
				return operationResult{}, errStorageFull(limits.MaxStorageBytes)
			}
		}

		ttl := DefaultBranchTTL
		if b.TtlSeconds != nil {
			ttl = time.Duration(*b.TtlSeconds) * time.Second
		}
		expires := now.Add(ttl)

		toTime := ""

		if at != nil {
			snap = from // not created here, and not removed when the branch is ready
			toTime = at.Format("2006-01-02T15:04:05.000Z")
		} else if !cow {
			snap = store.Backup{ID: ids.New(), OrgID: p.OrgID, DatabaseID: src.ID, Kind: store.BackupBranch, State: store.BackupPending, CreatedAt: now}
			if err := tx.CreateBackup(ctx, snap); err != nil {
				return operationResult{}, err
			}
		}
		// A branch is a scratch copy: it is neither replicated nor kept running.
		cfg := src.Config
		cfg.Replicated, cfg.IdleAfterS, cfg.Protected = nil, nil, nil // a scratch copy is for writing to

		d := store.Database{ID: ids.NewDatabaseID(), OrgID: p.OrgID, Name: b.Name, MqdbVersion: src.MqdbVersion, State: store.DatabaseCreating, Config: cfg,
			Version: 1, Generation: 1, RestoredFromDatabase: src.ID, RestoredFromBackup: snap.ID, RestoredToTime: toTime, // the backup is empty for a copy-on-write branch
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

// backupBefore is the newest backup of a database that is available and was taken at or before t,
// not counting the snapshots that branches are made from. It is nil if there is none.
func backupBefore(ctx context.Context, tx store.Store, orgID ids.OrgID, db ids.DatabaseID, t time.Time) (*store.Backup, error) {
	var after *store.Cursor

	var best *store.Backup

	for {
		page, next, err := tx.ListBackups(ctx, orgID, db, store.Page{Size: 200, After: after})
		if err != nil {
			return nil, err
		}

		for _, b := range page {
			if b.Kind == store.BackupBranch || b.State != store.BackupAvailable || b.CreatedAt.After(t) {
				continue
			}

			if best == nil || b.CreatedAt.After(best.CreatedAt) {
				c := b
				best = &c
			}
		}

		if next == nil {
			return best, nil
		}
		after = next
	}
}

// cowAllowed says whether a branch of src can share its pages (mq-db's branch) instead of being
// copied from a backup. It can when the service is set to, and src is a database that holds data
// on one host, that is not a branch itself, not replicated (a copy that may move to another host
// would leave the branch without its pages), and not being compacted or moved.
func (s *Server) cowAllowed(ctx context.Context, tx store.Store, src store.Database) (bool, error) {
	if !s.cfg.BranchCOW || (src.Config.Replicated != nil && *src.Config.Replicated) {
		return false, nil
	}

	in, err := tx.GetInstance(ctx, src.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	if in.AgentID == "" || in.CowOf != "" || in.MoveTo != "" || in.Hold != "" || in.Run == store.RunAbsent {
		return false, nil
	}

	busy, err := tx.HasActiveOperation(ctx, src.ID.Resource())

	return !busy, err
}
