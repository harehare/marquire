package handler

import (
	"context"
	"fmt"
	"time"

	"github.com/harehare/marquire/internal/api/gen"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/maint"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
)

// ---- backup policy --------------------------------------------------------------------------

// defaultPolicy is what a database without a policy reports: off, daily, keep a week.
var defaultPolicy = gen.BackupPolicy{Enabled: false, IntervalSeconds: 24 * 3600, Retain: 7}

func (s *Server) GetBackupPolicy(ctx context.Context, req gen.GetBackupPolicyRequestObject) (gen.GetBackupPolicyResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	d, err := s.cfg.Store.GetDatabase(ctx, p.OrgID, ids.DatabaseID(req.Id))
	if err == store.ErrNotFound {
		return nil, errNotFound("database")
	}

	if err != nil {
		return nil, err
	}

	bp, err := s.cfg.Store.GetBackupPolicy(ctx, p.OrgID, d.ID)
	if err == store.ErrNotFound {
		return gen.GetBackupPolicy200JSONResponse(defaultPolicy), nil
	}

	if err != nil {
		return nil, err
	}

	return gen.GetBackupPolicy200JSONResponse(toPolicy(bp)), nil
}

func toPolicy(b store.BackupPolicy) gen.BackupPolicy {
	return gen.BackupPolicy{Enabled: b.Enabled, IntervalSeconds: b.IntervalSeconds, Retain: b.Retain, UpdateTime: &b.UpdatedAt}
}

func (s *Server) PutBackupPolicy(ctx context.Context, req gen.PutBackupPolicyRequestObject) (gen.PutBackupPolicyResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}
	b := req.Body
	var out store.BackupPolicy

	err = s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		d, err := tx.GetDatabase(ctx, p.OrgID, ids.DatabaseID(req.Id))
		if err == store.ErrNotFound {
			return errNotFound("database")
		}

		if err != nil {
			return err
		}

		if d.State == store.DatabaseDeleting {
			return errConflict("database is being deleted")
		}

		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return err
		}
		// Leave room for at least one manual backup: the plan limit counts every kind.
		if max := plan.For(org.Plan, org.LimitOverrides).MaxBackupsPerDatabase - 1; b.Retain > max {
			return errInvalid("retain", fmt.Sprintf("the plan allows at most %d scheduled backups kept (the limit of %d includes manual ones)", max, max+1))
		}

		out = store.BackupPolicy{DatabaseID: d.ID, OrgID: p.OrgID, Enabled: b.Enabled, IntervalSeconds: b.IntervalSeconds, Retain: b.Retain, UpdatedAt: s.cfg.Now()}
		if err := tx.SetBackupPolicy(ctx, out); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditBackupPolicySet, d.ID.Resource(),
			fmt.Sprintf("enabled %t every %ds retain %d", b.Enabled, b.IntervalSeconds, b.Retain))
	})
	if err != nil {
		return nil, err
	}

	return gen.PutBackupPolicy200JSONResponse(toPolicy(out)), nil
}

// ---- maintenance window ---------------------------------------------------------------------

var dayNames = [7]gen.MaintenanceWindowDays{gen.Sun, gen.Mon, gen.Tue, gen.Wed, gen.Thu, gen.Fri, gen.Sat}

func toWindow(w store.MaintenanceWindow) gen.MaintenanceWindow {
	out := gen.MaintenanceWindow{Days: []gen.MaintenanceWindowDays{}, Start: fmt.Sprintf("%02d:%02d", w.StartMinute/60, w.StartMinute%60), DurationMinutes: w.DurationMinutes, AutoCompact: &w.AutoCompact}
	for i, n := range dayNames {
		if w.Days&(1<<uint(i)) != 0 {
			out.Days = append(out.Days, n)
		}
	}

	return out
}

func (s *Server) GetMaintenanceWindow(ctx context.Context, req gen.GetMaintenanceWindowRequestObject) (gen.GetMaintenanceWindowResponseObject, error) {
	p, err := need(ctx, gen.DbRead)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	w, err := s.cfg.Store.GetMaintenanceWindow(ctx, p.OrgID)
	if err == store.ErrNotFound {
		return nil, errNotFound("maintenance window")
	}

	if err != nil {
		return nil, err
	}

	return gen.GetMaintenanceWindow200JSONResponse(toWindow(w)), nil
}

func (s *Server) PutMaintenanceWindow(ctx context.Context, req gen.PutMaintenanceWindowRequestObject) (gen.PutMaintenanceWindowResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}
	b := req.Body

	w := store.MaintenanceWindow{OrgID: p.OrgID, DurationMinutes: b.DurationMinutes, AutoCompact: b.AutoCompact != nil && *b.AutoCompact, UpdatedAt: s.cfg.Now()}
	for _, d := range b.Days {
		for i, n := range dayNames {
			if d == n {
				w.Days |= 1 << uint(i)
			}
		}
	}

	var h, m int
	if _, err := fmt.Sscanf(b.Start, "%d:%d", &h, &m); err != nil {
		return nil, errInvalid("start", "start must be HH:MM")
	}

	w.StartMinute = h*60 + m
	if err := (maint.Window{Days: w.Days, StartMinute: w.StartMinute, DurationMinutes: w.DurationMinutes}).Validate(); err != nil {
		return nil, errInvalid("/", err.Error())
	}

	if err := s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.SetMaintenanceWindow(ctx, w); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditMaintenanceWindowSet, p.OrgID.Resource(), fmt.Sprintf("%s for %d min, auto compact %t", b.Start, w.DurationMinutes, w.AutoCompact))
	}); err != nil {
		return nil, err
	}

	return gen.PutMaintenanceWindow200JSONResponse(toWindow(w)), nil
}

func (s *Server) DeleteMaintenanceWindow(ctx context.Context, req gen.DeleteMaintenanceWindowRequestObject) (gen.DeleteMaintenanceWindowResponseObject, error) {
	p, err := need(ctx, gen.DbAdmin)
	if err != nil {
		return nil, err
	}

	if err := ownOrg(p, ids.OrgID(req.Id)); err != nil {
		return nil, err
	}

	if err := s.cfg.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.DeleteMaintenanceWindow(ctx, p.OrgID); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditMaintenanceWindowDelete, p.OrgID.Resource(), "")
	}); err == store.ErrNotFound {
		return nil, errNotFound("maintenance window")
	} else if err != nil {
		return nil, err
	}

	return gen.DeleteMaintenanceWindow204Response{}, nil
}

// ---- restore --------------------------------------------------------------------------------

func (s *Server) RestoreDatabase(ctx context.Context, req gen.RestoreDatabaseRequestObject) (gen.RestoreDatabaseResponseObject, error) {
	p, err := need(ctx, gen.DbWrite)
	if err != nil {
		return nil, err
	}
	b := req.Body

	op, err := s.idempotent(ctx, p.OrgID, req.Params.IdempotencyKey, "restoreDatabase/"+req.Id, b, func(tx store.Store) (operationResult, error) {
		src, err := tx.GetDatabase(ctx, p.OrgID, ids.DatabaseID(req.Id))
		if err == store.ErrNotFound {
			return operationResult{}, errNotFound("database")
		}

		if err != nil {
			return operationResult{}, err
		}

		bk, err := tx.GetBackup(ctx, p.OrgID, b.BackupId)
		if err == store.ErrNotFound || (err == nil && bk.DatabaseID != src.ID) {
			return operationResult{}, errNotFound("backup")
		}

		if err != nil {
			return operationResult{}, err
		}

		if bk.State != store.BackupAvailable {
			return operationResult{}, errConflict("the backup is " + string(bk.State) + ", not available")
		}
		toTime := ""

		if b.ToTime != nil {
			at := b.ToTime.UTC()
			switch {
			case at.After(s.cfg.Now().Add(time.Minute)):
				return operationResult{}, errInvalid("to_time", "must not be in the future")
			case at.Before(bk.CreatedAt):
				return operationResult{}, errInvalid("to_time", "is before the backup was taken; restore from an older backup")
			}
			toTime = at.Format("2006-01-02T15:04:05.000Z")
		}

		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return operationResult{}, err
		}

		if err := tx.LockOrg(ctx, org.ID); err != nil {
			return operationResult{}, err
		}

		n, err := tx.CountDatabases(ctx, org.ID)
		if err != nil {
			return operationResult{}, err
		}

		if limit := plan.For(org.Plan, org.LimitOverrides).MaxDatabases; n >= limit {
			return operationResult{}, errQuota("databases", limit)
		}

		used, err := tx.StorageUsed(ctx, org.ID)
		if err != nil {
			return operationResult{}, err
		}
		// The restored copy is about the size of the backup.
		if limit := plan.For(org.Plan, org.LimitOverrides).MaxStorageBytes; used+bk.Bytes > limit {
			return operationResult{}, errStorageFull(limit)
		}
		now := s.cfg.Now()

		cfg := src.Config
		cfg.Protected, cfg.RequireReview, cfg.ReviewByAdmins = nil, nil, nil // the copy is a database of its own
		cfg.SearchLog, cfg.SemanticSearch = nil, nil

		d := store.Database{ID: ids.NewDatabaseID(), OrgID: p.OrgID, Name: b.Name, MqdbVersion: src.MqdbVersion, State: store.DatabaseCreating, Config: cfg,
			Version: 1, Generation: 1, RestoredFromDatabase: src.ID, RestoredFromBackup: bk.ID, RestoredToTime: toTime, CreatedAt: now, UpdatedAt: now}
		if err := tx.CreateDatabase(ctx, d); err == store.ErrAlreadyExists {
			return operationResult{}, errConflict(fmt.Sprintf("database %q already exists", b.Name))
		} else if err != nil {
			return operationResult{}, err
		}
		// Whom the source is closed to must not read it here.
		if err := tx.CopyDatabaseAccess(ctx, p.OrgID, src.ID, d.ID, now); err != nil {
			return operationResult{}, err
		}

		op := newOperation(ctx, p.OrgID, store.OpRestoreDatabase, d.ID.Resource(), d.ID.Resource(), now)
		if err := s.audit(ctx, tx, p.OrgID, p.UserID, store.AuditDatabaseRestore, d.ID.Resource(), "from backups/"+bk.ID+" of databases/"+string(src.ID)); err != nil {
			return operationResult{}, err
		}

		return op, tx.CreateOperation(ctx, op)
	})
	if err != nil {
		return nil, err
	}

	return gen.RestoreDatabase202JSONResponse{OperationAcceptedJSONResponse: accepted(op)}, nil
}
