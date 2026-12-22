package jobs

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/provision"
	"github.com/harehare/marquire/internal/store"
)

// stepEnv is what a step may touch.
type stepEnv struct {
	Store store.Store
	Prov  provision.Provisioner
	Op    store.Operation
	Now   func() time.Time
}

// opStep is one unit of work. Do and Undo must be idempotent: after a crash or a lost lease the
// next worker re-runs the step it finds in the checkpoint.
type opStep struct {
	Name string
	Do   func(ctx context.Context, e *stepEnv) error
	// Undo reverses Do when the operation fails for good. nil means nothing to reverse.
	Undo func(ctx context.Context, e *stepEnv) error
}

// opPlan is an ordered list of steps plus what to record when the operation ends in failure.
type opPlan struct {
	Steps []opStep
	// OnFail runs once after compensation, before the operation is marked failed.
	OnFail func(ctx context.Context, e *stepEnv) error
}

func spec(d store.Database) provision.Spec {
	return provision.Spec{ID: d.ID, OrgID: d.OrgID, MqdbVersion: d.MqdbVersion, Config: d.Config, Generation: d.Generation}
}

func dbID(op store.Operation) ids.DatabaseID {
	return ids.DatabaseID(strings.TrimPrefix(op.Target, "databases/"))
}

func backupID(op store.Operation) string { return strings.TrimPrefix(op.Resource, "backups/") }

// converge applies the database's current desired state and records what was applied. The
// generation is read once, so the recorded value is exactly what was applied; a change made
// meanwhile leaves the database drifted and the reconciler schedules another run.
func converge(ctx context.Context, e *stepEnv) error {
	d, err := e.Store.GetDatabaseAny(ctx, dbID(e.Op))
	if err != nil {
		return err
	}

	if d.DeletedAt != nil || d.State == store.DatabaseDeleting {
		return nil
	}

	if err := e.Prov.Ensure(ctx, spec(d)); err != nil {
		return err
	}
	// Record what the data plane reports as applied, not what we asked for: an agent applies
	// asynchronously, and a change made meanwhile must stay visible as drift.
	applied, err := e.Prov.Ready(ctx, d.ID, d.Generation)
	if err != nil {
		return err
	}

	return e.Store.SetDatabaseStatus(ctx, d.ID, store.DatabaseActive, &applied, nil, e.Now())
}

// Active means serving; the generation it reports is what counts as observed. If the
// user changed the spec meanwhile, the database is drifted and the reconciler follows up.
var activate = opStep{Name: "activate", Do: func(ctx context.Context, e *stepEnv) error {
	d, err := e.Store.GetDatabaseAny(ctx, dbID(e.Op))
	if err != nil {
		return err
	}

	applied, err := e.Prov.Ready(ctx, d.ID, d.Generation)
	if err != nil {
		return err
	}

	return e.Store.SetDatabaseStatus(ctx, dbID(e.Op), store.DatabaseActive, &applied, nil, e.Now())
}}

// deletedHold keeps the instance of a deleted database stopped while its data is kept.
const deletedHold = "deleted"

// keeps says whether this deletion keeps the data, to be brought back until it is purged.
func keeps(d store.Database) bool { return d.PurgeAt != nil && d.DeletedAt == nil }

// destroy removes the database from its host, or, where the data is kept, stops it there.
func destroy(ctx context.Context, e *stepEnv) error {
	d, err := e.Store.GetDatabaseAny(ctx, dbID(e.Op))
	if err != nil {
		return err
	}

	if !keeps(d) {
		return e.Prov.Destroy(ctx, d.ID)
	}

	// A provisioner that keeps no instance records has nothing to stop.
	if err := e.Store.HoldInstance(ctx, d.ID, deletedHold, e.Now()); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}

	return nil
}

// forget ends a database's deletion: its backups go with it, and setting deleted_at frees the
// name for reuse. Each backup's artifact is removed by an operation of its own, so an agent that
// cannot be reached does not hold up the deletion.
func forget(ctx context.Context, e *stepEnv) error {
	return e.Store.Tx(ctx, func(tx store.Store) error {
		at := e.Now()

		d, err := tx.GetDatabaseAny(ctx, dbID(e.Op))
		if err != nil {
			return err
		}

		// Kept: the backups stay, and only the name is freed.
		if keeps(d) {
			return tx.SetDatabaseStatus(ctx, d.ID, store.DatabaseDeleting, nil, &at, at)
		}

		if d.PurgeAt != nil {
			// Purged: it is no longer one that can be brought back.
			d.PurgeAt, d.UpdatedAt, d.Version = nil, at, d.Version+1
			if err := tx.UpdateDatabase(ctx, d); err != nil {
				return err
			}
		}

		// Every pass removes what it listed, so the first page is always the rest.
		for {
			backups, _, err := tx.ListBackups(ctx, e.Op.OrgID, dbID(e.Op), store.Page{Size: 200})
			if err != nil {
				return err
			}

			if len(backups) == 0 {
				break
			}

			for _, b := range backups {
				if err := dropBackup(ctx, tx, b, at, "database "+string(b.DatabaseID)+" was deleted"); err != nil {
					return err
				}
			}
		}

		return tx.SetDatabaseStatus(ctx, dbID(e.Op), store.DatabaseDeleting, nil, &at, at)
	})
}

// dropBackup forgets a backup and queues the removal of what it stored.
func dropBackup(ctx context.Context, tx store.Store, b store.Backup, at time.Time, why string) error {
	if err := tx.DeleteBackup(ctx, b.OrgID, b.ID); err != nil {
		return err
	}

	if err := tx.CreateOperation(ctx, store.Operation{ID: ids.New(), OrgID: b.OrgID, Type: store.OpDeleteBackup,
		Target: b.DatabaseID.Resource(), Resource: "backups/" + b.ID,
		State: store.OperationPending, Step: "queued", CreatedAt: at, UpdatedAt: at, NextRunAt: at}); err != nil {
		return err
	}

	_, err := tx.AppendAudit(ctx, store.AuditEvent{At: at, OrgID: b.OrgID, Actor: "system",
		Action: store.AuditBackupDelete, Target: "backups/" + b.ID, Detail: why})

	return err
}

// dropSnapshot forgets the backup a branch was copied from, and queues the removal of what it
// stored. A snapshot that is already gone is not an error: the step may run twice.
func dropSnapshot(ctx context.Context, e *stepEnv) error {
	d, err := e.Store.GetDatabaseAny(ctx, dbID(e.Op))
	if err != nil {
		return err
	}

	if d.RestoredToTime != "" {
		return nil // made from a backup the person has; it stays
	}

	return e.Store.Tx(ctx, func(tx store.Store) error {
		b, err := tx.GetBackup(ctx, e.Op.OrgID, d.RestoredFromBackup)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}

		if err != nil {
			return err
		}

		return dropBackup(ctx, tx, b, e.Now(), "the copy of database "+string(b.DatabaseID)+" for a branch is no longer needed")
	})
}

// failedRewrite is what a compaction or a detach does when it gives up. The hold is lifted, so the
// database serves again, and the backup that was to hold its new base is accounted for:
//
//   - if the base backup was taken after all (only its record was lost), it is recorded;
//   - if the store was rewritten but no base backup exists, the new log is covered by nothing, so
//     a new backup is queued at once. Without it a restore would go back to before the rewrite;
//   - if nothing was rewritten, the backup is simply marked failed.
func failedRewrite(kind store.InstanceOpKind) func(ctx context.Context, e *stepEnv) error {
	return func(ctx context.Context, e *stepEnv) error {
		if err := e.Prov.Release(ctx, dbID(e.Op)); err != nil {
			return err
		}
		db, bid := dbID(e.Op), backupID(e.Op)

		if bk, err := e.Store.GetOp(ctx, store.InstanceBackup, db, bid); err == nil && bk.State == store.InstanceOpSucceeded {
			return e.Store.SetBackupStatus(ctx, e.Op.OrgID, bid, store.BackupAvailable, bk.Bytes)
		}

		if err := e.Store.SetBackupStatus(ctx, e.Op.OrgID, bid, store.BackupFailed, 0); err != nil {
			return err
		}

		done, err := e.Store.GetOp(ctx, kind, db, bid)
		if errors.Is(err, store.ErrNotFound) || (err == nil && done.State != store.InstanceOpSucceeded) {
			return nil // the store was not rewritten
		}

		if err != nil {
			return err
		}

		return e.Store.Tx(ctx, func(tx store.Store) error {
			d, err := tx.GetDatabaseAny(ctx, db)
			if errors.Is(err, store.ErrNotFound) || (err == nil && (d.State != store.DatabaseActive || d.DeletedAt != nil)) {
				return nil // it is going away: nothing to protect
			}

			if err != nil {
				return err
			}
			now := e.Now()
			b := store.Backup{ID: ids.New(), OrgID: e.Op.OrgID, DatabaseID: db, Kind: store.BackupCompact, State: store.BackupPending, CreatedAt: now}

			if err := tx.CreateBackup(ctx, b); err != nil {
				return err
			}

			if err := tx.CreateOperation(ctx, store.Operation{ID: ids.New(), OrgID: e.Op.OrgID, Type: store.OpCreateBackup, Target: db.Resource(), Resource: "backups/" + b.ID,
				State: store.OperationPending, Step: "queued", CreatedAt: now, UpdatedAt: now, NextRunAt: now}); err != nil {
				return err
			}

			_, err = tx.AppendAudit(ctx, store.AuditEvent{At: now, OrgID: e.Op.OrgID, Actor: "system", Action: store.AuditDatabaseCompact, Target: db.Resource(),
				Detail: "the store was rewritten but its new base backup failed; taking another backup (backups/" + b.ID + ") so the new log is covered"})

			return err
		})
	}
}

// releaseBranchAndBase lifts the holds a merge or a reset put on a branch and, if it has one, on
// the database it reads. It is for the step that ends them and for undoing and failing them, so
// it must succeed whatever state the instances are in: neither being held nor being gone is an error.
func releaseBranchAndBase(ctx context.Context, e *stepEnv) error {
	id := dbID(e.Op)

	if in, err := e.Store.GetInstance(ctx, id); err == nil && in.CowOf != "" {
		if err := e.Prov.Release(ctx, in.CowOf); err != nil {
			return err
		}
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}

	return e.Prov.Release(ctx, id)
}

// resetPlan discards a branch's changes, with the branch held stopped. Its source is only read.
func resetPlan(toFork bool) opPlan {
	release := func(ctx context.Context, e *stepEnv) error { return e.Prov.Release(ctx, dbID(e.Op)) }

	return opPlan{
		Steps: []opStep{
			{Name: "reset",
				Do: func(ctx context.Context, e *stepEnv) error {
					return e.Prov.ResetBranch(ctx, dbID(e.Op), e.Op.ID, toFork)
				},
				Undo: release},
			{Name: "release", Do: release},
		},
		OnFail: release,
	}
}

// workerOperationPlans holds the steps for each type of operation. Worker.run looks one up by op.Type;
// whoever creates an operation (the API, the reconciler, the scheduler) need not know them.
var workerOperationPlans = map[store.OperationType]opPlan{
	store.OpCreateDatabase: {
		Steps: []opStep{
			{Name: "provision",
				Do: func(ctx context.Context, e *stepEnv) error {
					d, err := e.Store.GetDatabaseAny(ctx, dbID(e.Op))
					if err != nil {
						return err
					}

					return e.Prov.Ensure(ctx, spec(d))
				},
				Undo: func(ctx context.Context, e *stepEnv) error { return e.Prov.Destroy(ctx, dbID(e.Op)) }},
			activate,
		},
		OnFail: func(ctx context.Context, e *stepEnv) error {
			return e.Store.SetDatabaseStatus(ctx, dbID(e.Op), store.DatabaseFailed, nil, nil, e.Now())
		},
	},
	// A restore creates a new database from a backup of another; the source is never touched.
	store.OpRestoreDatabase: {
		Steps: []opStep{
			{Name: "restore",
				Do: func(ctx context.Context, e *stepEnv) error {
					d, err := e.Store.GetDatabaseAny(ctx, dbID(e.Op))
					if err != nil {
						return err
					}

					return e.Prov.Restore(ctx, spec(d), d.RestoredFromDatabase, d.RestoredFromBackup, d.RestoredToTime)
				},
				Undo: func(ctx context.Context, e *stepEnv) error { return e.Prov.Destroy(ctx, dbID(e.Op)) }},
			activate,
		},
		OnFail: func(ctx context.Context, e *stepEnv) error {
			return e.Store.SetDatabaseStatus(ctx, dbID(e.Op), store.DatabaseFailed, nil, nil, e.Now())
		},
	},
	// A branch is a restore of a backup made just now: snapshot the source, build the copy from
	// the snapshot, then drop the snapshot. The source keeps serving throughout. A branch with no
	// snapshot (RestoredFromBackup is empty) shares the source's pages instead, and skips both.
	store.OpBranchDatabase: {
		Steps: []opStep{
			{Name: "snapshot",
				Do: func(ctx context.Context, e *stepEnv) error {
					d, err := e.Store.GetDatabaseAny(ctx, dbID(e.Op))
					if err != nil {
						return err
					}

					if d.RestoredFromBackup == "" || d.RestoredToTime != "" {
						return nil // a copy-on-write branch needs no snapshot, nor does one made from a backup at a point in time
					}

					n, err := e.Prov.Backup(ctx, d.RestoredFromDatabase, d.RestoredFromBackup)
					if err != nil {
						return err
					}

					return e.Store.SetBackupStatus(ctx, e.Op.OrgID, d.RestoredFromBackup, store.BackupAvailable, n)
				},
				Undo: func(ctx context.Context, e *stepEnv) error {
					d, err := e.Store.GetDatabaseAny(ctx, dbID(e.Op))
					if err != nil {
						return err
					}

					if d.RestoredFromBackup == "" || d.RestoredToTime != "" {
						return nil
					}

					return e.Prov.DeleteBackup(ctx, d.RestoredFromDatabase, d.RestoredFromBackup)
				}},
			{Name: "copy",
				Do: func(ctx context.Context, e *stepEnv) error {
					d, err := e.Store.GetDatabaseAny(ctx, dbID(e.Op))
					if err != nil {
						return err
					}

					if d.RestoredFromBackup == "" {
						// Made at once, sharing the source's pages; no copy of the data.
						return e.Prov.Branch(ctx, spec(d), d.RestoredFromDatabase)
					}

					return e.Prov.Restore(ctx, spec(d), d.RestoredFromDatabase, d.RestoredFromBackup, d.RestoredToTime)
				},
				Undo: func(ctx context.Context, e *stepEnv) error { return e.Prov.Destroy(ctx, dbID(e.Op)) }},
			activate,
			{Name: "cleanup", Do: dropSnapshot},
		},
		OnFail: func(ctx context.Context, e *stepEnv) error {
			if err := dropSnapshot(ctx, e); err != nil {
				return err
			}

			return e.Store.SetDatabaseStatus(ctx, dbID(e.Op), store.DatabaseFailed, nil, nil, e.Now())
		},
	},
	// Removing a backup's artifact; its record is already gone, so this cannot be retried by hand.
	store.OpDeleteBackup: {
		Steps: []opStep{{Name: "remove", Do: func(ctx context.Context, e *stepEnv) error {
			return e.Prov.DeleteBackup(ctx, dbID(e.Op), backupID(e.Op))
		}}},
	},
	store.OpUpdateDatabase: {
		Steps: []opStep{{Name: "apply", Do: converge}},
	},
	store.OpDeleteDatabase: {
		Steps: []opStep{
			{Name: "destroy", Do: destroy},
			{Name: "forget", Do: forget},
		},
	},
	// A compaction stops the database, vacuums it and takes a base backup on the new log (see
	// agent.compact), then lets it be woken again. The hold must never outlive the operation:
	// both the undo and OnFail lift it.
	store.OpCompactDatabase: {
		Steps: []opStep{
			{Name: "compact",
				Do: func(ctx context.Context, e *stepEnv) error {
					n, _, err := e.Prov.Compact(ctx, dbID(e.Op), backupID(e.Op))
					if err != nil {
						return err
					}

					return e.Store.SetBackupStatus(ctx, e.Op.OrgID, backupID(e.Op), store.BackupAvailable, n)
				},
				Undo: func(ctx context.Context, e *stepEnv) error { return e.Prov.Release(ctx, dbID(e.Op)) }},
			{Name: "release", Do: func(ctx context.Context, e *stepEnv) error { return e.Prov.Release(ctx, dbID(e.Op)) }},
		},
		OnFail: failedRewrite(store.InstanceCompact),
	},
	// Detaching makes a copy-on-write branch standalone and permanent: the store is rewritten as
	// compaction does it, then the branch stops expiring and counts as a database of its own.
	store.OpDetachDatabase: {
		Steps: []opStep{
			{Name: "detach",
				Do: func(ctx context.Context, e *stepEnv) error {
					n, _, err := e.Prov.Detach(ctx, dbID(e.Op), backupID(e.Op))
					if err != nil {
						return err
					}

					return e.Store.SetBackupStatus(ctx, e.Op.OrgID, backupID(e.Op), store.BackupAvailable, n)
				},
				Undo: func(ctx context.Context, e *stepEnv) error { return e.Prov.Release(ctx, dbID(e.Op)) }},
			{Name: "promote",
				Do: func(ctx context.Context, e *stepEnv) error {
					err := e.Store.PromoteBranch(ctx, e.Op.OrgID, dbID(e.Op), e.Now())
					if errors.Is(err, store.ErrNotFound) {
						return nil // done before, or it is gone
					}

					return err
				}},
			{Name: "release", Do: func(ctx context.Context, e *stepEnv) error { return e.Prov.Release(ctx, dbID(e.Op)) }},
		},
		OnFail: failedRewrite(store.InstanceDetach),
	},
	// Merging publishes a copy-on-write branch's changes on its source, with both held stopped
	// meanwhile (mq-db locks the source, and cannot merge a branch that is being served). A conflict
	// merges nothing and fails the operation with the paths. The branch stays, as it was.
	store.OpMergeBranch: {
		Steps: []opStep{
			{Name: "merge",
				Do: func(ctx context.Context, e *stepEnv) error {
					_, err := e.Prov.MergeBranch(ctx, dbID(e.Op), e.Op.ID)
					return err
				},
				Undo: releaseBranchAndBase},
			{Name: "release", Do: releaseBranchAndBase},
		},
		OnFail: releaseBranchAndBase,
	},
	store.OpResetBranch:       resetPlan(false),
	store.OpResetBranchToFork: resetPlan(true),
	store.OpCreateBackup: {
		Steps: []opStep{
			{Name: "snapshot",
				Do: func(ctx context.Context, e *stepEnv) error {
					n, err := e.Prov.Backup(ctx, dbID(e.Op), backupID(e.Op))
					if err != nil {
						return err
					}

					return e.Store.SetBackupStatus(ctx, e.Op.OrgID, backupID(e.Op), store.BackupAvailable, n)
				},
				Undo: func(ctx context.Context, e *stepEnv) error {
					return e.Prov.DeleteBackup(ctx, dbID(e.Op), backupID(e.Op))
				}},
		},
		OnFail: func(ctx context.Context, e *stepEnv) error {
			return e.Store.SetBackupStatus(ctx, e.Op.OrgID, backupID(e.Op), store.BackupFailed, 0)
		},
	},
}
