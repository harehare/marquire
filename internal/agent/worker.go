package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/cgroup"
	"github.com/harehare/marquire/internal/sandbox"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// worker converges one instance. It handles one desired state at a time, newest wins.
type worker struct {
	a  *Agent
	id string
	in chan agentapi.Instance
	// sent is what was last put into in; guarded by Agent.mu.
	sent agentapi.Instance

	claimed bool
	cur     agentapi.Instance // the desired state last taken from in; it outlives a restart
	proc    *proc
	// epoch is the last key epoch applied: what the instance accepts now, or will at next start.
	epoch   int64
	backoff time.Duration
	copied  chan struct{} // the database was copied off the host again
	moveErr string        // why a move asked for has not happened, told with each report
	// unsent is the latest report if it did not arrive; resend is when to try it again.
	unsent         *agentapi.Report
	resend         <-chan time.Time
	reportFailures int
}

func newWorker(a *Agent, id string) *worker {
	return &worker{copied: make(chan struct{}, 1), a: a, id: id, in: make(chan agentapi.Instance, 1), backoff: a.RestartBackoff}
}

// set replaces any desired state not yet picked up.
func (w *worker) set(it agentapi.Instance) {
	for {
		select {
		case w.in <- it:
			return
		default:
			select {
			case <-w.in:
			default:
			}
		}
	}
}

func (w *worker) log() interface {
	Info(string, ...any)
	Warn(string, ...any)
	Error(string, ...any)
} {
	return w.a.Log.With("instance", w.id)
}

func (w *worker) loop(ctx context.Context) {
	defer w.stop()
	var retry <-chan time.Time

	tick := time.NewTicker(w.a.measureEvery())
	defer tick.Stop()

	if w.cur.ID != "" { // restarted after a panic
		var done bool
		if retry, done = w.converge(ctx, w.cur); done {
			return
		}
	}

	for {
		var exited <-chan struct{}
		if w.proc != nil {
			exited = w.proc.done
		}

		select {
		case <-ctx.Done():
			return
		case it := <-w.in:
			w.cur, retry = it, nil
			if w.cur.Run == "forgotten" {
				w.stop()
				w.a.forget(ctx, w.id)

				return
			}

			var done bool
			if retry, done = w.converge(ctx, w.cur); done {
				return
			}
		case <-exited:
			// The process died while we wanted it running (or stopped it ourselves: then proc is nil).
			p := w.proc
			w.proc = nil
			w.a.Tel.M.AgentProcessRestarts.Add(ctx, 1)
			msg := fmt.Sprintf("mq-db exited: %v; %s", p.exitErr(), p.tail.String())
			w.log().Warn("process exited", "message", msg)
			w.report(ctx, w.cur, store.PhaseFailed, "", msg)

			if time.Since(p.started) > 30*time.Second {
				w.backoff = w.a.RestartBackoff
			}
			retry = time.After(w.backoff)
			w.backoff = min(w.backoff*2, 30*time.Second)
		case <-w.copied:
			// Say how fresh the copy is, unless the instance is between states.
			at := w.a.dbs.get(w.id).copiedAt
			said := func(r *agentapi.Report) { r.ReplicatedAt = &at }

			switch {
			case at.IsZero() || retry != nil:
			case w.proc != nil && w.cur.Run == store.RunRunning:
				w.report(ctx, w.cur, store.PhaseRunning, w.proc.addr, "", said)
			case w.proc == nil && w.cur.Run == store.RunStopped:
				w.report(ctx, w.cur, store.PhaseStopped, "", "", said)
			}
		case <-tick.C:
			// Only while a process runs for the spec we last converged to.
			if w.proc != nil && w.cur.Run == store.RunRunning {
				if size := w.size(); size != nil {
					w.report(ctx, w.cur, store.PhaseRunning, w.proc.addr, "", size)
				}
			}
		case <-w.resend:
			if w.unsent != nil {
				w.send(ctx, *w.unsent)
			}
		case <-retry:
			var done bool
			if retry, done = w.converge(ctx, w.cur); done {
				return
			}
		}
	}
}

func (w *worker) report(ctx context.Context, in agentapi.Instance, phase store.InstancePhase, addr, msg string, extra ...func(*agentapi.Report)) bool {
	if msg == "" {
		msg = w.moveErr
	}
	rep := agentapi.Report{Agent: w.a.ID, Epoch: in.Epoch, ObservedGeneration: in.Generation, ObservedKeyEpoch: w.epoch, Phase: phase, Addr: addr, Message: msg}
	for _, f := range extra {
		f(&rep)
	}

	return w.send(ctx, rep)
}

// send delivers rep. One that does not arrive is sent again until a newer one replaces it: an
// unchanged work list brings no other report.
func (w *worker) send(ctx context.Context, rep agentapi.Report) bool {
	w.unsent, w.resend = nil, nil

	err := w.a.Control.Report(ctx, w.id, rep)
	if err == nil {
		w.reportFailures = 0
		return true
	}

	// A refusal is an answer: the instance is gone, or no longer this agent's.
	if ctx.Err() != nil || errors.Is(err, agentapi.ErrConflict) || errors.Is(err, agentapi.ErrGone) {
		return false
	}
	w.log().Warn("report failed", "phase", rep.Phase, "error", err)
	w.reportFailures++
	w.unsent, w.resend = &rep, time.After(w.a.ControlWait(w.reportFailures))

	return false
}

// converge makes reality match in. It returns a retry channel when it should be tried again
// later, and done when the worker has nothing left to do.
func (w *worker) converge(ctx context.Context, in agentapi.Instance) (retry <-chan time.Time, done bool) {
	// Continue the trace of the job that wrote this spec.
	ctx, span := w.a.Tel.Tracer.Start(telemetry.WithTraceparent(ctx, in.Traceparent), "agent converge",
		trace.WithAttributes(attribute.String("instance.run", string(in.Run))))
	defer span.End()
	later := func(d time.Duration) <-chan time.Time { return time.After(d) }
	w.unsent, w.resend = nil, nil // what is true now replaces what could not be told

	if in.Run == store.RunAbsent {
		w.stop()
		w.a.dropReplica(w.id)

		if err := os.RemoveAll(w.a.instDir(w.id)); err != nil {
			w.log().Error("cannot remove data", "error", err)
			return later(5 * time.Second), false
		}
		w.a.claims.release(w.id)

		if !w.report(ctx, in, store.PhaseAbsent, "", "") {
			w.unsent, w.resend = nil, nil // the retry here also ends the worker
			return later(5 * time.Second), false
		}

		return nil, true
	}

	if !w.claimed {
		if !w.a.claims.reserve(w.id, w.a.Dir, w.a.MaxDatabases) {
			w.log().Info("at capacity, leaving it for another agent", "max_databases", w.a.MaxDatabases)
			return later(10 * time.Second), false
		}

		switch err := w.a.Control.Claim(ctx, w.a.ID, w.id); {
		case err == nil:
			w.claimed = true
		case errors.Is(err, agentapi.ErrConflict), errors.Is(err, agentapi.ErrGone):
			w.a.claims.release(w.id)
			w.log().Info("not ours", "reason", err)

			return nil, true
		default:
			w.a.claims.release(w.id)
			return later(2 * time.Second), false
		}
	}

	// Keys are sent only to the owner: the list that follows the claim has them.
	if in.DataKey == "" {
		return nil, false
	}

	bin, ok := w.a.Binaries[in.MqdbVersion]
	if !ok {
		w.report(ctx, in, store.PhaseFailed, "", fmt.Sprintf("mq-db %s is not installed on agent %s", in.MqdbVersion, w.a.ID))
		return later(30 * time.Second), false
	}

	if w.a.storeEpoch(w.id) != in.Epoch {
		w.stop() // whatever runs is on an older store
	}
	prepare := func() error { return w.a.initStore(ctx, bin, w.a.instDir(w.id)) }
	if in.Epoch > 0 || in.Copied { // it has data somewhere: an empty store would hide its loss
		prepare = func() error { return w.a.rebuild(ctx, bin, in) }
	}

	if err := prepare(); err != nil {
		w.report(ctx, in, store.PhaseFailed, "", "cannot create the store: "+err.Error())
		return later(30 * time.Second), false
	}

	w.moveErr = ""
	if in.MoveTo != "" {
		err := w.handOff(ctx, in)
		if err == nil {
			return nil, false
		}
		w.log().Warn("cannot move; still serving it", "to", in.MoveTo, "error", err)
		w.moveErr = "cannot move to agent " + in.MoveTo + ": " + err.Error()

		defer func() {
			if retry == nil && !done {
				retry = time.After(10 * time.Second)
			}
		}()
	}

	if in.Run == store.RunStopped {
		w.epoch = in.KeyEpoch // no process: the keys file is written at the next start
		// The last chance to see what was written since the previous reading.
		var last []func(*agentapi.Report)
		if size := w.size(); size != nil && w.a.MeasureEvery >= 0 {
			last = append(last, size)
		}
		w.stop()
		w.report(ctx, in, store.PhaseStopped, "", "", last...)

		return nil, false
	}

	spec := specKey(in)
	if w.proc != nil && w.proc.spec == spec {
		if keysFingerprint(in) != w.proc.fp {
			// Only the keys changed: reload them in place, so rotating a key interrupts no query.
			if err := w.proc.reloadKeys(w.a.instDir(w.id), in, w.a.KeyReloadTimeout); err != nil {
				w.log().Warn("cannot reload keys in place; restarting", "error", err)
				w.stop()
			} else {
				w.epoch = in.KeyEpoch
			}
		} else {
			w.epoch = in.KeyEpoch
		}

		if w.proc != nil {
			// Not a reason to restart: the process is given its new limits where it runs.
			if err := w.proc.group.Update(limitsOf(in)); err != nil {
				w.log().Warn("cannot change the limits of a database", "error", err)
				retry = later(time.Minute)
			}
			w.report(ctx, in, store.PhaseRunning, w.proc.addr, "") // same spec: only the generation moved
			return retry, false
		}
	}
	w.stop()
	w.report(ctx, in, store.PhaseStarting, "", "")
	var last error

	for attempt := 1; attempt <= 3 && ctx.Err() == nil; attempt++ {
		p, err := start(ctx, w.a, bin, in)
		if err == nil {
			w.proc = p
			w.epoch = in.KeyEpoch
			w.backoff = w.a.RestartBackoff
			w.report(ctx, in, store.PhaseRunning, p.addr, "")

			return nil, false
		}
		last = err
		w.log().Warn("start failed", "attempt", attempt, "error", err)
	}
	w.report(ctx, in, store.PhaseFailed, "", "cannot start mq-db: "+fmt.Sprint(last))
	d := w.backoff
	w.backoff = min(w.backoff*2, 30*time.Second)

	return later(d), false
}

// specKey identifies what the running process was started with; a change means a restart.
func specKey(in agentapi.Instance) string {
	b, _ := json.Marshal(struct {
		V string
		C any
	}{in.MqdbVersion, processConfig(in.Config)})

	return string(b)
}

// processConfig is what of c the process is started with. The rest is the control plane's or the
// gateway's business (when to stop it, who may write, what to note), so changing that does not
// restart mq-db. A setting that becomes one of its arguments belongs here.
func processConfig(c store.DatabaseConfig) store.DatabaseConfig {
	return store.DatabaseConfig{TimeoutS: c.TimeoutS, RateLimitRPS: c.RateLimitRPS}
}

// size reads how big the running database is, as something to add to a report; nil if no
// process runs or it cannot say.
func (w *worker) size() func(*agentapi.Report) {
	if w.proc == nil {
		return nil
	}

	b, d, err := w.proc.measure()
	if err != nil {
		w.log().Info("cannot measure", "error", err)
		return nil
	}

	st, ok := w.proc.group.Stats()

	return func(r *agentapi.Report) {
		r.StoreBytes, r.Documents = &b, &d

		if ok {
			r.MemoryBytes, r.CPUMicros = &st.MemoryBytes, &st.CPUMicros
		}
	}
}

func (w *worker) stop() {
	if w.proc == nil {
		return
	}
	p := w.proc
	w.proc = nil
	p.terminate(w.a.StopTimeout)
	_ = os.Remove(filepath.Join(w.a.instDir(w.id), "pid"))
}

// initStore creates the instance's store if it does not exist yet: an empty one, from an empty
// directory, with its write-ahead log on so backups can be restored to a point in time.
func (a *Agent) initStore(ctx context.Context, bin, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	storePath := filepath.Join(dir, "store.mq-db")
	if _, err := os.Stat(storePath); err == nil {
		return nil
	}

	empty := filepath.Join(dir, "empty")
	if err := os.MkdirAll(empty, 0o700); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd, group, err := a.command(ctx, sandbox.Paths{Write: []string{dir}}, cgroup.Limits{}, bin, "index", "-o", storePath, "empty")
	if err != nil {
		return err
	}
	defer group.Release()
	cmd.Dir = dir

	cmd.Env = minimalEnv(dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.Remove(storePath)
		return fmt.Errorf("%w: %s", err, out)
	}

	if err := a.enableWAL(ctx, bin, dir); err != nil {
		a.Log.Warn("new store has no write-ahead log", "dir", dir, "error", err)
	}

	return nil
}
