// Package supervise keeps long-running goroutines going, much as a supervisor does for actors: a
// panic ends only the run it happened in, which starts again with a clean stack after a pause.
//
// It is deliberately small, since nothing watches it from inside the process. What it cannot
// recover (running out of memory, a fatal runtime error) still ends the process, and whatever runs
// the process (Docker, systemd) starts that again.
package supervise

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"
)

// Supervisor's zero value is ready to use.
type Supervisor struct {
	Log *slog.Logger
	// OnFailure is told about every panic and failed run, for metrics.
	OnFailure func(ctx context.Context, name string)
	// Min is the pause before the first restart (default 1s); it doubles up to Max (default
	// 30s), and starts over after a run that lasted longer than Max.
	Min, Max time.Duration
}

func (s Supervisor) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}

	return s.Log
}

func (s Supervisor) failed(ctx context.Context, name string) {
	if s.OnFailure != nil {
		s.OnFailure(ctx, name)
	}
}

// Call runs fn once and turns a panic into an error, logged with its stack. Use it around one
// piece of work (a job, a delivery), so that the caller can count the failure against that work.
func (s Supervisor) Call(ctx context.Context, name string, fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
			s.log().ErrorContext(ctx, "recovered from a panic", "component", name, "error", err, "stack", string(debug.Stack()))
			s.failed(ctx, name)
		}
	}()
	fn()

	return nil
}

// Run runs fn until it returns nil or ctx ends, running it again whenever it panics or returns an
// error. fn must leave nothing running behind it when it ends, also by panic.
func (s Supervisor) Run(ctx context.Context, name string, fn func(context.Context) error) {
	lo, hi := s.Min, s.Max
	if lo <= 0 {
		lo = time.Second
	}

	if hi <= 0 {
		hi = 30 * time.Second
	}
	pause := lo

	for {
		start := time.Now()
		var err error

		if perr := s.Call(ctx, name, func() { err = fn(ctx) }); perr != nil {
			err = perr
		} else if err != nil && ctx.Err() == nil {
			s.log().ErrorContext(ctx, "stopped with an error", "component", name, "error", err)
			s.failed(ctx, name)
		}

		if err == nil || ctx.Err() != nil {
			return
		}

		if time.Since(start) > hi {
			pause = lo
		}
		s.log().WarnContext(ctx, "restarting", "component", name, "after", pause)

		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		pause = min(pause*2, hi)
	}
}

// Loop is Run for a function that returns only when ctx ends.
func (s Supervisor) Loop(ctx context.Context, name string, fn func(context.Context)) {
	s.Run(ctx, name, func(ctx context.Context) error {
		fn(ctx)
		return nil
	})
}
