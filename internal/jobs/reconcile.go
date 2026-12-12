package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/harehare/marquire/internal/ids"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/telemetry"
)

// Reconciler turns drift into operations: a database that is deleting, or whose desired
// generation is ahead of the applied one, and that nothing is working on, gets an operation.
// It is the safety net behind failed operations and lost requests, and it is level-triggered:
// it looks at state, not at events, so a missed event costs only time.
type Reconciler struct {
	Store store.Store
	Log   *slog.Logger
	Now   func() time.Time
	// Cooldown stops a database that just failed from being retried in a tight loop.
	Cooldown time.Duration
	Batch    int
	Tel      *telemetry.Telemetry
}

func NewReconciler(st store.Store, log *slog.Logger) *Reconciler {
	return &Reconciler{Store: st, Log: log, Now: time.Now, Cooldown: 30 * time.Second, Batch: 50, Tel: telemetry.Noop()}
}

// RunOnce schedules operations for drifted databases and returns how many it created.
func (r *Reconciler) RunOnce(ctx context.Context) (int, error) {
	drifted, err := r.Store.ListDriftedDatabases(ctx, r.Now(), r.Cooldown, r.Batch)
	if err != nil {
		return 0, err
	}
	n := 0

	for _, d := range drifted {
		typ := store.OpUpdateDatabase
		if d.State == store.DatabaseDeleting {
			typ = store.OpDeleteDatabase
		}
		target := "databases/" + d.ID
		// The list is a snapshot; skip anything that got an operation since.
		if busy, err := r.Store.HasActiveOperation(ctx, target); err != nil {
			return n, err
		} else if busy {
			continue
		}
		now := r.Now()

		op := store.Operation{ID: ids.New(), OrgID: d.OrgID, Type: typ, Target: target, Resource: target,
			State: store.OperationPending, Step: "queued", CreatedAt: now, UpdatedAt: now, NextRunAt: now}
		if err := r.Store.CreateOperation(ctx, op); err != nil {
			return n, err
		}
		r.Tel.M.ReconcileScheduled.Add(ctx, 1, telemetry.Attr("type", string(typ)))
		r.Log.InfoContext(ctx, "reconcile: scheduled", "database", d.ID, "type", typ, "operation", op.ID)
		n++
	}

	return n, nil
}

// Run reconciles every interval until ctx ends.
func (r *Reconciler) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()

	for {
		if _, err := r.RunOnce(ctx); err != nil && ctx.Err() == nil {
			r.Log.Error("reconcile", "error", err)
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
