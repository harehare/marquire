package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/harehare/marquire/internal/alert"
	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/maint"
	"github.com/harehare/marquire/internal/plan"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/telemetry"
)

// Scheduler turns backup policies into work: it takes a scheduled backup when one is due and
// removes the scheduled backups beyond the policy's retention. It only creates operations; the
// workers do them. It runs only while the organization's maintenance window is open (no window
// means always), and never touches manual backups.
//
// Several control-plane processes may run it at once: each decision is made inside a
// transaction that holds the organization's lock, so a due backup is created once.
type Scheduler struct {
	Store store.Store
	Log   *slog.Logger
	Now   func() time.Time
	Tel   *telemetry.Telemetry
	// UpgradeTo, if set, is the mq-db version databases are moved to (see Upgrade).
	UpgradeTo string
	// AuditDays is how many days audit log entries are kept; 0 keeps them all.
	AuditDays int
}

func NewScheduler(st store.Store, log *slog.Logger) *Scheduler {
	return &Scheduler{Store: st, Log: log, Now: time.Now, Tel: telemetry.Noop()}
}

// Run calls RunOnce every interval until ctx ends.
func (s *Scheduler) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()

	for {
		if err := s.RunOnce(ctx); err != nil && ctx.Err() == nil {
			s.Log.ErrorContext(ctx, "scheduler", "error", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RunOnce looks at every enabled policy once. One database's failure does not stop the others.
func (s *Scheduler) RunOnce(ctx context.Context) error {
	var first error
	if _, err := s.ExpireBranches(ctx); err != nil {
		first = err
	}

	if _, err := s.PurgeDeleted(ctx); err != nil && first == nil {
		first = err
	}

	if _, err := s.Store.DeleteMetricsBefore(ctx, s.Now().Add(-store.MetricsRetention)); err != nil && first == nil {
		first = err
	}

	if err := s.Store.DeleteStale(ctx, s.Now().AddDate(0, 0, -2)); err != nil && first == nil {
		first = err
	}

	if s.AuditDays > 0 {
		// By whole days, so that there is one record of it a day at most.
		before := s.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -s.AuditDays)

		if n, err := s.Store.PruneAudit(ctx, before, s.Now()); err != nil && first == nil {
			first = err
		} else if n > 0 {
			s.Log.InfoContext(ctx, "scheduler: removed old audit log entries", "entries", n, "before", before)
		}
	}

	if _, err := s.Upgrade(ctx); err != nil && first == nil {
		first = err
	}

	if _, err := s.AutoCompact(ctx); err != nil && first == nil {
		first = err
	}

	policies, err := s.Store.ListBackupPolicies(ctx)
	if err != nil {
		return err
	}

	for _, p := range policies {
		if err := s.apply(ctx, p); err != nil {
			s.Log.ErrorContext(ctx, "scheduler: policy", "database_id", p.DatabaseID, "tenant", p.OrgID, "error", err)

			if first == nil {
				first = err
			}
		}
	}

	return first
}

func (s *Scheduler) apply(ctx context.Context, p store.BackupPolicy) error {
	return s.Store.Tx(ctx, func(tx store.Store) error {
		d, err := tx.GetDatabase(ctx, p.OrgID, p.DatabaseID)
		if err == store.ErrNotFound || (err == nil && d.State != store.DatabaseActive) {
			return nil // being created, deleted or failed: nothing to protect yet
		}

		if err != nil {
			return err
		}

		now := s.Now()
		if w, err := tx.GetMaintenanceWindow(ctx, p.OrgID); err == nil {
			if !(maint.Window{Days: w.Days, StartMinute: w.StartMinute, DurationMinutes: w.DurationMinutes}).Open(now) {
				return nil
			}
		} else if err != store.ErrNotFound {
			return err
		}

		if err := tx.LockOrg(ctx, p.OrgID); err != nil {
			return err
		}
		// Re-read under the lock: another scheduler may have just acted.
		cur, err := tx.GetBackupPolicy(ctx, p.OrgID, p.DatabaseID)
		if err == store.ErrNotFound || (err == nil && !cur.Enabled) {
			return nil
		}

		if err != nil {
			return err
		}

		all, err := allBackups(ctx, tx, p.OrgID, p.DatabaseID)
		if err != nil {
			return err
		}
		var scheduled []store.Backup // newest first

		for _, b := range all {
			if b.Kind == store.BackupScheduled {
				scheduled = append(scheduled, b)
			}
		}
		sort.Slice(scheduled, func(i, j int) bool { return scheduled[i].CreatedAt.After(scheduled[j].CreatedAt) })

		due := len(scheduled) == 0 || now.Sub(scheduled[0].CreatedAt) >= time.Duration(cur.IntervalSeconds)*time.Second

		keep := cur.Retain
		if due {
			keep-- // make room for the one about to be taken
		}

		if keep < 0 {
			keep = 0
		}
		// Retention counts backups however they ended: a failed one still shows that the
		// schedule ran, and removing it would make the next tick retry at once.
		kept, removed := 0, 0

		for _, b := range scheduled {
			if b.State == store.BackupPending {
				continue // in flight
			}

			if kept < keep {
				kept++
				continue
			}

			if err := s.expire(ctx, tx, b, now); err != nil {
				return err
			}
			removed++
		}

		if !due {
			return nil
		}

		org, err := tx.GetOrg(ctx, p.OrgID)
		if err != nil {
			return err
		}

		if limit := plan.For(org.Plan, org.LimitOverrides).MaxBackupsPerDatabase; len(all)-removed >= limit {
			s.Log.WarnContext(ctx, "scheduler: no room for a scheduled backup; remove manual backups or lower the retention",
				"database_id", p.DatabaseID, "tenant", p.OrgID, "limit", limit)

			last, err := lastGoodBackup(ctx, tx, p.OrgID, p.DatabaseID)
			if err != nil {
				return err
			}

			return alert.Raise(ctx, tx, store.Alert{OrgID: p.OrgID, Kind: store.AlertBackupSkipped, DatabaseID: p.DatabaseID, Detail: last}, now)
		}

		if err := alert.Clear(ctx, tx, p.OrgID, store.AlertBackupSkipped, p.DatabaseID, now); err != nil {
			return err
		}

		b := store.Backup{ID: ids.New(), OrgID: p.OrgID, DatabaseID: p.DatabaseID, Kind: store.BackupScheduled, State: store.BackupPending, CreatedAt: now}
		if err := tx.CreateBackup(ctx, b); err != nil {
			return err
		}

		op := s.operation(ctx, p.OrgID, store.OpCreateBackup, p.DatabaseID.Resource(), "backups/"+b.ID, now)
		if err := tx.CreateOperation(ctx, op); err != nil {
			return err
		}

		return s.audit(ctx, tx, p.OrgID, store.AuditBackupSchedule, "backups/"+b.ID, "database "+string(p.DatabaseID), now)
	})
}

// expire removes a backup's record and queues the removal of what it stored.
func (s *Scheduler) expire(ctx context.Context, tx store.Store, b store.Backup, now time.Time) error {
	if err := tx.DeleteBackup(ctx, b.OrgID, b.ID); err != nil {
		return err
	}

	op := s.operation(ctx, b.OrgID, store.OpDeleteBackup, b.DatabaseID.Resource(), "backups/"+b.ID, now)
	if err := tx.CreateOperation(ctx, op); err != nil {
		return err
	}

	return s.audit(ctx, tx, b.OrgID, store.AuditBackupExpire, "backups/"+b.ID, "database "+string(b.DatabaseID), now)
}

func (s *Scheduler) operation(ctx context.Context, org ids.OrgID, typ store.OperationType, target, resource string, now time.Time) store.Operation {
	return store.Operation{ID: ids.New(), OrgID: org, Type: typ, Target: target, Resource: resource,
		State: store.OperationPending, Step: "queued", Traceparent: telemetry.Traceparent(ctx), CreatedAt: now, UpdatedAt: now, NextRunAt: now}
}

func (s *Scheduler) audit(ctx context.Context, tx store.Store, org ids.OrgID, action store.AuditAction, target, detail string, now time.Time) error {
	if _, err := tx.AppendAudit(ctx, store.AuditEvent{At: now, OrgID: org, Actor: "system", Action: action, Target: target, Detail: detail}); err != nil {
		return fmt.Errorf("audit: %w", err)
	}
	s.Tel.M.AuditEvents.Add(ctx, 1, telemetry.Attr("action", string(action)))

	return nil
}

func allBackups(ctx context.Context, st store.Store, org ids.OrgID, db ids.DatabaseID) ([]store.Backup, error) {
	var out []store.Backup

	var after *store.Cursor
	for {
		page, next, err := st.ListBackups(ctx, org, db, store.Page{Size: 200, After: after})
		if err != nil {
			return nil, err
		}

		out = append(out, page...)
		if next == nil {
			return out, nil
		}
		after = next
	}
}
