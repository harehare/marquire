package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/maint"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// What decides whether a database is measured and compacted. A database is compacted when a
// trial vacuum of a copy reclaims at least compactMinPercent of its store and at least
// compactMinBytes: below that, stopping it is not worth the space.
const (
	measureEvery      = 7 * 24 * time.Hour // how often one database is measured
	measureMaxStore   = 256 << 20          // larger stores are not measured: the copy needs as much disk
	measurePerPass    = 5
	compactPerPass    = 2
	compactMinBytes   = 50 << 20
	compactMinPercent = 30
)

// AutoCompact measures the databases of organizations that allow it, and compacts those where a
// vacuum would reclaim a lot. It looks only at databases that are stopped (scaled to zero), inside
// their organization's maintenance window, so it never interrupts a database that is in use.
// Measuring asks the agent to vacuum a copy (an InstanceMeasure op); the answer is read on a
// later pass. It returns how many compactions it started.
func (s *Scheduler) AutoCompact(ctx context.Context) (int, error) {
	now := s.Now()

	cands, err := s.Store.ListMeasurable(ctx, now.Add(-measureEvery), measureMaxStore, 50)
	if err != nil {
		return 0, err
	}
	asked, started := 0, 0

	var first error

	for _, in := range cands {
		if asked >= measurePerPass && started >= compactPerPass {
			break
		}

		ok, err := s.allowed(ctx, in, now)
		if err != nil {
			s.Log.ErrorContext(ctx, "scheduler: auto compact", "database_id", in.DatabaseID, "error", err)

			if first == nil {
				first = err
			}

			continue
		}

		if !ok {
			continue
		}
		// One measurement a day at most: the key is the day.
		key := "measure-" + now.UTC().Format("20060102")

		op, err := s.Store.GetOp(ctx, store.InstanceMeasure, in.DatabaseID, key)
		switch {
		case errors.Is(err, store.ErrNotFound):
			if asked >= measurePerPass {
				continue
			}

			if _, err := s.Store.PutOp(ctx, store.InstanceOp{ID: ids.New(), Kind: store.InstanceMeasure, AgentID: in.AgentID, DatabaseID: in.DatabaseID, BackupID: key, MqdbVersion: in.MqdbVersion, CreatedAt: now}); err != nil {
				return started, err
			}
			asked++
		case err != nil:
			return started, err
		case op.State != store.InstanceOpSucceeded:
			// Pending, or failed: it is asked again tomorrow.
		default:
			if err := s.Store.SetInstanceDead(ctx, in.DatabaseID, op.Bytes, now); err != nil {
				return started, err
			}

			if started >= compactPerPass || !worthCompacting(op.Bytes, size(in)) {
				continue
			}

			did, err := s.compactOne(ctx, in, op.Bytes, now)
			if err != nil {
				s.Log.ErrorContext(ctx, "scheduler: auto compact", "database_id", in.DatabaseID, "tenant", in.OrgID, "error", err)

				if first == nil {
					first = err
				}

				continue
			}

			if did {
				started++
			}
		}
	}

	return started, first
}

// size is the store's size as last measured; zero if never.
func size(in store.Instance) int64 {
	if in.StoreBytes == nil {
		return 0
	}

	return *in.StoreBytes
}

func worthCompacting(dead, size int64) bool {
	return dead >= compactMinBytes && dead*100 >= size*compactMinPercent
}

// allowed says whether the organization lets its databases be compacted now.
func (s *Scheduler) allowed(ctx context.Context, in store.Instance, now time.Time) (bool, error) {
	w, err := s.Store.GetMaintenanceWindow(ctx, in.OrgID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	return w.AutoCompact && (maint.Window{Days: w.Days, StartMinute: w.StartMinute, DurationMinutes: w.DurationMinutes}).Open(now), nil
}

// compactOne does what POST /databases/{id}/compact does, for the system: the pending backup the
// compaction fills in, and the operation. It refuses what the request would (a database that is
// busy, a plan with no room for another backup).
func (s *Scheduler) compactOne(ctx context.Context, in store.Instance, dead int64, now time.Time) (bool, error) {
	done := false
	err := s.Store.Tx(ctx, func(tx store.Store) error {
		d, err := tx.GetDatabase(ctx, in.OrgID, in.DatabaseID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}

		if err != nil {
			return err
		}

		if d.State != store.DatabaseActive || d.BranchedFrom != "" {
			return nil
		}

		if err := tx.LockOrg(ctx, d.OrgID); err != nil {
			return err
		}

		if busy, err := tx.HasActiveOperation(ctx, d.ID.Resource()); err != nil || busy {
			return err
		}

		cur, err := tx.GetInstance(ctx, d.ID)
		if err != nil || cur.Run != store.RunStopped || cur.Hold != "" || cur.MoveTo != "" || cur.CowOf != "" {
			return nil // woken, held or moving since it was measured, or a branch that shares pages
		}

		if n, err := tx.CountCowBranches(ctx, d.ID); err != nil || n > 0 {
			return err // branches read its pages: a compaction would break them
		}

		org, err := tx.GetOrg(ctx, d.OrgID)
		if err != nil {
			return err
		}

		if err := tx.LockOrg(ctx, org.ID); err != nil {
			return err
		}
		limits := plan.For(org.Plan, org.LimitOverrides)

		n, err := tx.CountBackups(ctx, org.ID, d.ID)
		if err != nil {
			return err
		}

		used, err := tx.StorageUsed(ctx, org.ID)
		if err != nil {
			return err
		}

		if n >= limits.MaxBackupsPerDatabase || used+size(cur) > limits.MaxStorageBytes {
			return nil // no room for the backup it takes; the person can make some
		}

		b := store.Backup{ID: ids.New(), OrgID: d.OrgID, DatabaseID: d.ID, Kind: store.BackupCompact, State: store.BackupPending, CreatedAt: now}
		if err := tx.CreateBackup(ctx, b); err != nil {
			return err
		}

		if err := tx.CreateOperation(ctx, s.operation(ctx, d.OrgID, store.OpCompactDatabase, d.ID.Resource(), "backups/"+b.ID, now)); err != nil {
			return err
		}
		done = true

		return s.audit(ctx, tx, d.OrgID, store.AuditDatabaseCompact, d.ID.Resource(), fmt.Sprintf("a trial vacuum would reclaim %d of %d bytes; new backup backups/%s", dead, size(cur), b.ID), now)
	})
	if errors.Is(err, store.ErrConflict) {
		return false, nil
	}

	return done && err == nil, err
}
