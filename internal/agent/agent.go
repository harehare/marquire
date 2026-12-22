// Package agent runs on a host and keeps mq-db processes in the state the control plane wants.
// It pulls its work list by long poll, converges each instance in its own goroutine, and
// reports what it observes. It never needs to be reachable from the control plane.
package agent

import (
	"context"
	"errors"
	"log/slog"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/harehare/marquire/internal/cgroup"

	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/backupstore"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/supervise"
	"github.com/harehare/marquire/internal/telemetry"
)

// Control is the agent's view of the control plane (satisfied by *agentapi.Client).
type Control interface {
	Work(ctx context.Context, agent, etag string, wait time.Duration) (agentapi.List, string, bool, error)
	Claim(ctx context.Context, agent, id string) error
	Report(ctx context.Context, id string, r agentapi.Report) error
	ReportOp(ctx context.Context, id string, r agentapi.OpReport) error
}

type Config struct {
	ID      string
	Dir     string // one subdirectory per instance: store, pid file, log
	Control Control
	Log     *slog.Logger
	// Binaries maps an mq-db version to its executable. A version not listed here cannot run on
	// this agent; instances that ask for it are reported failed.
	Binaries map[string]string
	// Tel records spans and metrics; nil means none.
	Tel *telemetry.Telemetry

	// MaxDatabases is how many databases this agent takes. Unclaimed databases are offered to
	// every agent and the first to claim one owns it, so this is what spreads databases over
	// hosts: a full agent leaves new ones for the others. Zero means no limit. Databases it
	// already owns are never given up, so lowering the limit does not move anything.
	MaxDatabases int

	Wait         time.Duration // long-poll length; default 20s
	StartTimeout time.Duration // default 15s
	StopTimeout  time.Duration // default 10s
	// KeyReloadTimeout is how long a reload of keys may take before the process is restarted instead.
	KeyReloadTimeout time.Duration // default 5s
	OpTimeout        time.Duration // longest a backup or restore may take; default 30m
	// ArchiveEvery is how often the write-ahead log of each database is copied into its backups,
	// so a restore can reach a time after the backup. Default 1m; negative turns it off.
	ArchiveEvery time.Duration
	// Sandbox confines every mq-db that touches a database to that database's files (see package
	// sandbox). The host must support it.
	Sandbox bool
	// Cgroup limits the memory and CPU of each mq-db. Nil means no limit.
	Cgroup *cgroup.Manager
	// Remote, if set, is where finished backups are also copied, off this host.
	Remote backupstore.Store
	// MeasureEvery is how often a running database's size is read and reported. Default 1m; negative turns it off.
	MeasureEvery   time.Duration
	RestartBackoff time.Duration // first restart delay after a crash; default 1s, doubles to 30s
	// ControlBackoff is the first wait after the control plane cannot be reached (default 1s);
	// it doubles to ControlBackoffMax (default 30s) with jitter, and resets on the first success.
	ControlBackoff, ControlBackoffMax time.Duration
	// Rand returns a number in [0,1) for jitter; tests fix it.
	Rand func() float64
	// Data is where the gateway reaches the databases; the zero value serves this host only.
	Data DataPath
	// Super restarts what panics; the zero value is ready to use.
	Super supervise.Supervisor
}

type Agent struct {
	Config
	mu      sync.Mutex
	workers map[string]*worker
	wg      sync.WaitGroup

	// claimMu guards owned: the databases this agent owns or is claiming. It is filled from
	// the data directory the first time it is needed, since a restarted agent owns what is there.
	claimMu sync.Mutex
	owned   map[string]bool

	versions map[string]string // mq-db version of each instance this agent was given
	// The replicated databases, when each was last copied off this host, and why it was not.
	replicated   map[string]bool
	copied       map[string]time.Time
	replicaError map[string]string
	epochs       map[string]int64 // raised by each takeover
	moving       map[string]bool  // being handed to another agent, which needs the copy
	compacting   map[string]bool  // being compacted: its log is not archived meanwhile
	replicaMu    sync.Mutex       // one copy at a time
	checked      map[string]bool  // unlisted directories already asked about
	// archiveMu keeps a backup directory from being archived into while it is removed or read.
	archiveMu sync.Mutex
	// remoteMu keeps copying, fetching and deleting a backup apart. It is taken before archiveMu.
	remoteMu sync.Mutex
	unsent   map[string]string // last copy failure per directory, so a steady one is logged once
	syncNow  chan struct{}
	warned   map[string]string // last archive problem per directory, so a steady one is logged once

	opMu   sync.Mutex
	opBusy map[string]bool // ops being run now, by id
	opSem  chan struct{}   // limits how many run at once

	dataTransport http.RoundTripper
}

func New(c Config) *Agent {
	// mq-db runs in other directories, so every path handed to it must not depend on ours.
	if abs, err := filepath.Abs(c.Dir); err == nil {
		c.Dir = abs
	}

	bins := make(map[string]string, len(c.Binaries))
	for v, b := range c.Binaries {
		if strings.ContainsRune(b, filepath.Separator) {
			if abs, err := filepath.Abs(b); err == nil {
				b = abs
			}
		}
		bins[v] = b
	}

	c.Binaries = bins
	if c.Wait == 0 {
		c.Wait = 20 * time.Second
	}

	if c.StartTimeout == 0 {
		c.StartTimeout = 15 * time.Second
	}

	if c.KeyReloadTimeout == 0 {
		c.KeyReloadTimeout = 5 * time.Second
	}

	if c.StopTimeout == 0 {
		c.StopTimeout = 10 * time.Second
	}

	if c.RestartBackoff == 0 {
		c.RestartBackoff = time.Second
	}

	if c.ControlBackoff == 0 {
		c.ControlBackoff = time.Second
	}

	if c.ControlBackoffMax == 0 {
		c.ControlBackoffMax = 30 * time.Second
	}

	if c.Rand == nil {
		c.Rand = rand.Float64
	}

	if c.Tel == nil {
		c.Tel = telemetry.Noop()
	}

	if c.Log == nil {
		c.Log = slog.Default()
	}

	if c.Super.Log == nil {
		c.Super.Log = c.Log
	}

	c.Data = absData(c.Data)

	a := &Agent{Config: c, dataTransport: newDataTransport(c.Data), workers: map[string]*worker{}, versions: map[string]string{}, replicated: map[string]bool{}, moving: map[string]bool{}, compacting: map[string]bool{}, copied: map[string]time.Time{}, replicaError: map[string]string{}, epochs: map[string]int64{}, checked: map[string]bool{}, warned: map[string]string{}, unsent: map[string]string{}, syncNow: make(chan struct{}, 1), opBusy: map[string]bool{}, opSem: make(chan struct{}, 2)}
	if cp, ok := a.Control.(*agentapi.Client); ok {
		cp.Capacity = a.capacity
	}

	return a
}

// Run blocks until ctx ends, then stops every process it started.
func (a *Agent) Run(ctx context.Context) error {
	if err := a.Data.check(); err != nil {
		return err
	}

	if err := os.MkdirAll(a.Dir, 0o700); err != nil {
		return err
	}
	a.adopt()
	// However Run ends, it leaves no goroutine or mq-db behind: a supervisor may call it again.
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		a.wg.Wait() // workers stop their processes when ctx ends
	}()

	if a.ArchiveEvery >= 0 {
		a.wg.Add(1)
		go func() { defer a.wg.Done(); a.Super.Loop(ctx, "agent archive", a.archiveLoop) }()
		a.wg.Add(1)
		go func() { defer a.wg.Done(); a.Super.Loop(ctx, "agent replicate", a.replicaLoop) }()
	}

	if a.Remote != nil {
		a.wg.Add(1)
		go func() { defer a.wg.Done(); a.Super.Loop(ctx, "agent backup copy", a.syncLoop) }()
	}
	etag := ""
	failures := 0

	for ctx.Err() == nil {
		work, tag, changed, err := a.Control.Work(ctx, a.ID, etag, a.Wait)
		if err != nil {
			if ctx.Err() == nil {
				// Instances keep running on their last instructions; only changes wait.
				if failures == 0 {
					a.Log.Warn("agent: cannot reach the control plane; instances keep running", "error", err)
				}
				failures++
				sleep(ctx, a.ControlWait(failures))
			}
			continue
		}

		if failures > 0 {
			a.Log.Info("agent: the control plane is reachable again", "failed_polls", failures)
			failures = 0
		}

		if changed {
			err := a.Super.Call(ctx, "agent", func() {
				a.sync(ctx, work.Instances)
				a.runOps(ctx, work.Ops)
			})
			if err != nil {
				failures++
				sleep(ctx, a.ControlWait(failures)) // the old etag: the same list is tried again

				continue
			}
			etag = tag
		}
	}

	return nil
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (a *Agent) sync(ctx context.Context, items []agentapi.Instance) {
	a.mu.Lock()
	defer a.mu.Unlock()

	seen := map[string]bool{}
	for _, it := range items {
		seen[it.ID] = true
		a.versions[it.ID] = it.MqdbVersion
		on := replicated(it)
		// A move makes its own copy, which the replica loop must leave alone. The drop also
		// catches what was turned off while this agent was not running; not before the store is
		// rebuilt, though, which may need the copy.
		if !on && it.MoveTo == "" && a.storeEpoch(it.ID) == it.Epoch {
			a.dropReplica(it.ID)
			delete(a.copied, it.ID)
		}
		a.replicated[it.ID], a.moving[it.ID] = on, it.MoveTo != ""
		if a.epochs[it.ID] != it.Epoch {
			delete(a.copied, it.ID)
		}
		a.epochs[it.ID] = it.Epoch

		w := a.workers[it.ID]
		if w == nil {
			w = newWorker(a, it.ID)
			a.workers[it.ID] = w

			a.wg.Add(1)
			go func() {
				defer a.wg.Done()
				// An actor per instance: restarted, it converges again on the last state it was given.
				a.Super.Loop(ctx, "agent instance", w.loop)
				a.mu.Lock()
				if a.workers[w.id] == w {
					delete(a.workers, w.id)
				}
				a.mu.Unlock()
			}()
		}
		// Only what differs: converging again would report again, for every database at each
		// change to any one of them, and would cut short the wait before a retry.
		if !reflect.DeepEqual(w.sent, it) {
			w.set(it)
			w.sent = it
		}
	}
	// An instance the control plane no longer lists is not ours to run; keep its data.
	for id, w := range a.workers {
		if !seen[id] {
			delete(a.versions, id)
			delete(a.replicated, id)
			delete(a.moving, id)
			delete(a.copied, id)
			w.sent = agentapi.Instance{ID: id, Run: "forgotten"}
			w.set(w.sent)
		}
	}
	// Nor is one left on disk from before this agent started.
	entries, _ := os.ReadDir(a.Dir)
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || id == "backups" || id == setAsideDir || seen[id] || a.workers[id] != nil || a.checked[id] {
			continue
		}
		a.checked[id] = true

		a.wg.Add(1)
		go func() { defer a.wg.Done(); a.forget(ctx, id) }()
	}
}

func replicated(in agentapi.Instance) bool {
	return in.Config.Replicated != nil && *in.Config.Replicated && in.Run != store.RunAbsent
}

func (a *Agent) instDir(id string) string { return filepath.Join(a.Dir, id) }

var errForeign = errors.New("instance belongs to another agent")

// ControlWait is how long to wait after the nth failed poll in a row: exponential from
// ControlBackoff, capped at ControlBackoffMax, with the upper half jittered so agents that lost
// the control plane together do not return together.
func (a *Agent) ControlWait(n int) time.Duration {
	d := a.ControlBackoff
	for i := 1; i < n && d < a.ControlBackoffMax; i++ {
		d *= 2
	}

	if d > a.ControlBackoffMax {
		d = a.ControlBackoffMax
	}

	return d/2 + time.Duration(a.Rand()*float64(d/2))
}

func (a *Agent) measureEvery() time.Duration {
	switch {
	case a.MeasureEvery < 0:
		return 1000 * time.Hour
	case a.MeasureEvery == 0:
		return measureEvery
	}

	return a.MeasureEvery
}

// reserve says whether the agent may take database id: it already owns it, or it has room. A
// true answer counts id as owned until release.
func (a *Agent) reserve(id string) bool {
	a.claimMu.Lock()
	defer a.claimMu.Unlock()

	if a.owned == nil {
		a.owned = map[string]bool{}
		if es, err := os.ReadDir(a.Dir); err == nil {
			for _, e := range es {
				if e.IsDir() && e.Name() != "backups" && e.Name() != setAsideDir {
					a.owned[e.Name()] = true
				}
			}
		}
	}

	if a.owned[id] {
		return true
	}

	if a.MaxDatabases > 0 && len(a.owned) >= a.MaxDatabases {
		return false
	}
	a.owned[id] = true

	return true
}

// release forgets a database the agent does not own: it was refused, or it was deleted.
func (a *Agent) release(id string) {
	a.claimMu.Lock()
	defer a.claimMu.Unlock()
	delete(a.owned, id)
}
