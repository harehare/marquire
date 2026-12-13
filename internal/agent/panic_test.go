//go:build unix

package agent_test

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/harehare/marquire/internal/agent"
	"github.com/harehare/marquire/internal/agentapi"
	"github.com/harehare/marquire/internal/store"
	"github.com/harehare/marquire/internal/supervise"
)

// panicOnce panics at the first claim, inside the instance's own goroutine.
type panicOnce struct {
	agent.Control
	done *atomic.Bool
}

func (p panicOnce) Claim(ctx context.Context, id, db string) error {
	if p.done.CompareAndSwap(false, true) {
		panic("broken claim")
	}

	return p.Control.Claim(ctx, id, db)
}

// The list does not change after the panic, so the restarted worker has to remember what it was
// asked to do.
func TestAPanickingInstanceWorkerIsRestarted(t *testing.T) {
	r := newRig(t, "a1", map[string]string{"0.4.2": stub(t)})
	r.shutdown()

	var panicked atomic.Bool
	ctx, stop := context.WithCancel(context.Background())
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := agent.New(agent.Config{ID: "a1", Dir: r.dir, Log: quiet, Binaries: map[string]string{"0.4.2": stub(t)},
		Control: panicOnce{&agentapi.Client{Base: r.srv.URL, Token: token}, &panicked},
		Wait:    200 * time.Millisecond, StartTimeout: 5 * time.Second, StopTimeout: 3 * time.Second,
		Super: supervise.Supervisor{Log: quiet, Min: 10 * time.Millisecond}})
	done := make(chan struct{})

	go func() { _ = a.Run(ctx); close(done) }()
	defer func() { stop(); <-done }()

	in := r.put("running", 1, store.DatabaseConfig{})
	r.until(string(in.DatabaseID), "running after a panic", phase(store.PhaseRunning))

	if !panicked.Load() {
		t.Fatal("never panicked")
	}
}
