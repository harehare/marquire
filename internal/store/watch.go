package store

import (
	"context"
	"time"
)

// Watcher is implemented by a Store that can say when instances or instance ops change, so that
// whoever waits for them need not keep reading. It is a hint, not a record: a signal may be
// lost or arrive with nothing new, so a waiter reads the store after each one and also from time
// to time without one.
type Watcher interface {
	// Changed returns a channel that is closed at the next change. Take it before reading, or a
	// change between the read and the wait goes unnoticed. Nil means there are no signals.
	Changed() <-chan struct{}
}

// Changed is s's next-change channel, or nil if s cannot signal.
func Changed(s Store) <-chan struct{} {
	if w, ok := s.(Watcher); ok {
		return w.Changed()
	}

	return nil
}

// WaitChange returns when the store is worth reading again: at least poll after the call, at once
// after that if changed is closed, and after fallback in any case. With a nil channel it simply
// waits poll. It returns ctx's error if ctx ends first.
func WaitChange(ctx context.Context, changed <-chan struct{}, poll, fallback time.Duration) error {
	if changed == nil || fallback < poll {
		fallback = poll
	}
	start := time.Now()

	t := time.NewTimer(fallback)
	defer t.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	case <-changed:
	}

	// Many changes in a row must not cost more reads than polling did.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(poll - time.Since(start)):
		return nil
	}
}
