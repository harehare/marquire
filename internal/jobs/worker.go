// Package jobs executes Operations: a worker claims one, runs its steps with a checkpoint after
// each, retries transient failures with backoff, and compensates when it must give up. The
// reconciler schedules Operations for databases whose actual state drifted from the desired one.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/harehare/marquire/internal/mail"
	"github.com/harehare/marquire/internal/provision"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/supervise"
	"github.com/harehare/marquire/internal/telemetry"
	"github.com/harehare/marquire/internal/webhook"
)

// Worker runs operations. Zero fields take defaults in NewWorker.
type Worker struct {
	Store store.Store
	Prov  provision.Provisioner
	Owner string
	Log   *slog.Logger
	Now   func() time.Time
	// Rand returns a value in [0,1); tests pin it to make backoff exact.
	Rand func() float64
	// Tel records metrics and spans; NewWorker sets a no-op one.
	Tel *telemetry.Telemetry

	Lease       time.Duration // how long a claim is valid without a heartbeat
	MaxAttempts int           // forward attempts before compensating; in total, undo gets twice this and OnFail three times
	BackoffBase time.Duration
	BackoffMax  time.Duration
	// Super recovers from panics; the zero value is ready to use.
	Super supervise.Supervisor
	// Mailer, if set, tells an organization's owners and admins how a compaction or detach ended.
	Mailer mail.Mailer
}

func NewWorker(st store.Store, p provision.Provisioner, owner string, log *slog.Logger) *Worker {
	return &Worker{Store: st, Prov: p, Owner: owner, Log: log, Now: time.Now, Rand: rand.Float64, Tel: telemetry.Noop(),
		Lease: 30 * time.Second, MaxAttempts: 5, BackoffBase: time.Second, BackoffMax: time.Minute}
}

// Backoff is exponential with jitter: half to all of base*2^(attempt-1), capped at BackoffMax.
func (w *Worker) Backoff(attempt int) time.Duration {
	d := w.BackoffBase
	for i := 1; i < attempt && d < w.BackoffMax; i++ {
		d *= 2
	}

	if d > w.BackoffMax {
		d = w.BackoffMax
	}

	return d/2 + time.Duration(w.Rand()*float64(d/2))
}

// Run claims and runs operations until ctx ends, sleeping poll when idle.
func (w *Worker) Run(ctx context.Context, poll time.Duration) {
	for ctx.Err() == nil {
		did, err := w.RunOnce(ctx)
		if err != nil && ctx.Err() == nil {
			w.Log.Error("worker", "error", err)
		}

		if !did || err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(poll):
			}
		}
	}
}

func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	op, err := w.Store.ClaimOperation(ctx, w.Owner, w.Now(), w.Lease)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	if perr := w.Super.Call(ctx, "job", func() { err = w.run(ctx, op) }); perr != nil {
		err = w.panicked(ctx, op, perr)
	}

	if errors.Is(err, store.ErrLeaseLost) {
		w.Log.Warn("lease lost; another worker owns the operation", "operation", op.ID)
		return true, nil
	}

	return true, err
}

// panicked counts a panic against its operation. Steps recover by themselves; this catches the
// rest, OnFail included, so one operation that always panics is given up in the end.
func (w *Worker) panicked(ctx context.Context, op store.Operation, perr error) error {
	cause := errJSON(op.Step, op.Attempt, perr)
	if op.Attempt < 3*w.MaxAttempts {
		return w.retry(ctx, op, cause)
	}

	return w.finish(ctx, op, store.OperationFailed, cause)
}

// hostPaths finds file paths and URLs, which say how the service is laid out.
var hostPaths = regexp.MustCompile(`(^|[\s'"(=\[])(?:[a-z][a-z0-9+.-]*:)?(?:/+[^/\s'":,;()\]]+){2,}/?`)

// errJSON is what the organization reads of a failure, in the operation and its webhooks. The log
// has it whole.
func errJSON(step string, attempt int, err error) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"step": step, "attempt": attempt, "detail": hostPaths.ReplaceAllString(err.Error(), "${1}<path>")})
	return b
}

func (w *Worker) run(parent context.Context, op store.Operation) error {
	plan, ok := workerOperationPlans[op.Type]
	if !ok {
		return w.finish(parent, op, store.OperationFailed,
			errJSON("", op.Attempt, fmt.Errorf("unknown operation type %q", op.Type)))
	}

	// Join the trace of the request that created the operation.
	tctx := telemetry.WithTraceparent(parent, op.Traceparent)

	tctx, span := w.Tel.Tracer.Start(tctx, "operation "+string(op.Type), trace.WithAttributes(
		attribute.String("operation.type", string(op.Type)), attribute.Int("operation.attempt", op.Attempt)))
	defer span.End()
	log := w.Log.With("operation_id", op.ID, "instance_id", dbID(op), "tenant", op.OrgID, "operation_type", op.Type)

	// Heartbeat: keep the lease alive while a step runs, and stop the step if it is lost.
	ctx, cancel := context.WithCancel(tctx)
	defer cancel()
	lost := make(chan struct{})

	go func() {
		t := time.NewTicker(w.Lease / 3)
		defer t.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				var err error
				_ = w.Super.Call(ctx, "job heartbeat", func() { err = w.Store.ExtendLease(ctx, op.ID, op.LeaseEpoch, w.Now(), w.Lease) })

				if errors.Is(err, store.ErrLeaseLost) {
					close(lost)
					cancel()

					return
				}
			}
		}
	}()

	env := &stepEnv{Store: w.Store, Prov: w.Prov, Op: op, Now: w.Now}
	n := len(plan.Steps)
	cause := op.Error

	checkpoint := func(phase store.SagaPhase, i int, name string, errJ json.RawMessage) error {
		p := float64(i) / float64(n)
		if phase == store.SagaCompensate {
			p = float64(i+1) / float64(n)
		}

		return w.Store.CheckpointOperation(ctx, op.ID, op.LeaseEpoch, store.Checkpoint{
			Phase: phase, StepIndex: i, Step: name, Progress: p, At: w.Now(), Error: errJ})
	}
	// stopped is true when the lease was lost: write nothing more, the new owner decides.
	stopped := func() bool {
		select {
		case <-lost:
			return true
		default:
			return parent.Err() != nil // shutting down: leave the operation for the next start
		}
	}
	halt := func() error {
		if parent.Err() != nil {
			return parent.Err()
		}

		return store.ErrLeaseLost
	}
	runStep := func(name string, f func(context.Context, *stepEnv) error) (err error) {
		sctx, sp := w.Tel.Tracer.Start(ctx, "step "+name)

		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("panic: %v", r)
			}

			if err != nil {
				sp.RecordError(err)
				sp.SetStatus(codes.Error, "step failed")
			}
			sp.End()
		}()

		return f(sctx, env)
	}
	fail := func(err error) error {
		if stopped() {
			return halt()
		}

		return err
	}

	// Forward phase.
	if op.Phase != store.SagaCompensate {
		for i := op.StepIndex; i < n; i++ {
			s := plan.Steps[i]
			if err := checkpoint(store.SagaForward, i, s.Name, nil); err != nil {
				return fail(err)
			}

			err := runStep(s.Name, s.Do)
			if err == nil {
				continue
			}

			if stopped() {
				return halt()
			}

			cause = errJSON(s.Name, op.Attempt, err)
			if !errors.Is(err, provision.ErrPermanent) && op.Attempt < w.MaxAttempts {
				log.WarnContext(ctx, "step failed; will retry", "operation", op.ID, "step", s.Name, "attempt", op.Attempt, "error", err)
				return fail(w.retry(ctx, op, cause))
			}
			log.ErrorContext(ctx, "step failed; compensating", "operation", op.ID, "step", s.Name, "attempt", op.Attempt, "error", err)

			op.Phase, op.StepIndex = store.SagaCompensate, i
			if err := checkpoint(store.SagaCompensate, i, "undo:"+s.Name, cause); err != nil {
				return fail(err)
			}
			break
		}

		if op.Phase != store.SagaCompensate {
			return fail(w.finish(ctx, op, store.OperationSucceeded, nil))
		}
	}

	// Compensation: undo from the failing step back to the first, then record the failure.
	for j := op.StepIndex; j >= 0; j-- {
		s := plan.Steps[j]
		if err := checkpoint(store.SagaCompensate, j, "undo:"+s.Name, nil); err != nil {
			return fail(err)
		}

		if s.Undo == nil {
			continue
		}

		if err := runStep("undo:"+s.Name, s.Undo); err != nil {
			if stopped() {
				return halt()
			}

			if op.Attempt >= 2*w.MaxAttempts {
				// Give up: the leftover resource needs an operator. Say so in the error.
				log.ErrorContext(ctx, "compensation failed; manual cleanup needed", "operation", op.ID, "step", s.Name, "error", err)
				return fail(w.finishFailed(ctx, op, env, plan, j, cause, err))
			}
			log.WarnContext(ctx, "undo failed; will retry", "operation", op.ID, "step", s.Name, "error", err)

			return fail(w.retry(ctx, op, cause))
		}
	}

	return fail(w.finishFailed(ctx, op, env, plan, -1, cause, nil))
}

func (w *Worker) finishFailed(ctx context.Context, op store.Operation, env *stepEnv, plan opPlan, at int, cause json.RawMessage, undoErr error) error {
	if at >= 0 {
		cause = withDetail(cause, "cleanup_failed", undoErr)
	}

	if plan.OnFail != nil {
		if err := plan.OnFail(ctx, env); err != nil {
			// The limit is above the one for undo, so OnFail is still retried after undo gave up.
			if op.Attempt < 3*w.MaxAttempts {
				w.Log.WarnContext(ctx, "recording the failure failed; will retry", "operation", op.ID, "attempt", op.Attempt, "error", err)
				return w.retry(ctx, op, cause)
			}
			// Ending the operation lets later ones on the same target run.
			w.Log.ErrorContext(ctx, "recording the failure failed; manual cleanup needed", "operation", op.ID, "error", err)
			cause = withDetail(cause, "on_fail_failed", err)
		}
	}

	return w.finish(ctx, op, store.OperationFailed, cause)
}

// withDetail adds err to the operation's error under key.
func withDetail(cause json.RawMessage, key string, err error) json.RawMessage {
	var m map[string]any

	_ = json.Unmarshal(cause, &m)
	if m == nil {
		m = map[string]any{}
	}
	m[key] = err.Error()
	b, _ := json.Marshal(m)

	return b
}

// finish ends the operation and records how long it took from the request.
func (w *Worker) finish(ctx context.Context, op store.Operation, state store.OperationState, cause json.RawMessage) error {
	// The event is queued in the same transaction as the end of the operation, so a subscriber is
	// told once if and only if the operation finished.
	err := w.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.FinishOperation(ctx, op.ID, op.LeaseEpoch, state, cause, w.Now()); err != nil {
			return err
		}

		ev := map[string]any{"id": op.ID, "type": op.Type, "target": op.Target, "resource": op.Resource, "state": state}
		if state == store.OperationFailed && len(cause) > 0 {
			ev["error"] = cause
		}

		if err := backupAlert(ctx, tx, op, state, w.Now()); err != nil {
			return err
		}

		return webhook.Emit(ctx, tx, op.OrgID, "operation."+string(state), map[string]any{"operation": ev}, w.Now())
	})
	if err == nil {
		a := telemetry.Attrs("type", string(op.Type), "result", string(state))
		w.Tel.M.OperationsFinished.Add(ctx, 1, a)
		w.Tel.M.OperationDuration.Record(ctx, w.Now().Sub(op.CreatedAt).Seconds(), a)
		w.notifyRewrite(ctx, op, state)
	}

	return err
}

// retry puts the operation back with a backoff delay.
func (w *Worker) retry(ctx context.Context, op store.Operation, cause json.RawMessage) error {
	err := w.Store.RetryOperation(ctx, op.ID, op.LeaseEpoch, w.Now().Add(w.Backoff(op.Attempt)), cause, w.Now())
	if err == nil {
		step := ""

		var m struct{ Step string }
		if json.Unmarshal(cause, &m) == nil {
			step = m.Step
		}
		w.Tel.M.StepRetries.Add(ctx, 1, telemetry.Attrs("type", string(op.Type), "step", step))
	}

	return err
}
