package gateway_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A process that is only a gateway stops nothing, and says of a long request that the database is
// in use: the control plane, which stops what is idle, cannot see it.
func TestGatewayWithoutHousekeeping(t *testing.T) {
	r := newRig(t, "active", "running", "running")
	var ahead atomic.Int64
	start := time.Now()
	now := func() time.Time { return start.Add(time.Duration(ahead.Load())) }
	r.gw.Now, r.gw.NoHousekeeping = now, true
	block := make(chan struct{})
	r.mu.Lock()
	r.block = block
	r.mu.Unlock()

	answered := make(chan struct{})
	go func() { defer close(answered); r.post(r.path("sql"), r.tok("db:read"), `{"query":"SELECT 1"}`) }()

	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if seen, _ := r.seenCopy(); len(seen) > 0 {
			break
		}

		if time.Now().After(end) {
			t.Fatal("the request did not arrive")
		}
	}

	reapCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); r.gw.Reap(reapCtx, 5*time.Millisecond) }()
	time.Sleep(20 * time.Millisecond)
	ahead.Store(int64(10 * time.Minute)) // far past the idle time

	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		in, err := r.st.GetInstance(ctx, r.db.ID)
		if err != nil {
			t.Fatal(err)
		}

		if in.LastRequestAt != nil && in.LastRequestAt.After(start.Add(9*time.Minute)) {
			break
		}

		if time.Now().After(end) {
			t.Fatalf("not marked as in use: %v", in.LastRequestAt)
		}
	}
	close(block)
	<-answered

	ahead.Store(int64(time.Hour))
	time.Sleep(50 * time.Millisecond) // several rounds
	stop()
	<-done

	if in, _ := r.st.GetInstance(ctx, r.db.ID); in.Run != "running" {
		t.Fatalf("a gateway stopped the database: %s", in.Run)
	}
}
