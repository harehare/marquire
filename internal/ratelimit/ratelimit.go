// Package ratelimit counts failures per key in a fixed window and blocks a key that fails too often.
package ratelimit

import (
	"sync"
	"time"
)

type entry struct {
	count int
	start time.Time
}

// Limiter allows up to Max failures per Window per key. It is in-memory: with several
// control plane processes each keeps its own counts, so the effective limit is Max per process.
type Limiter struct {
	Max    int
	Window time.Duration
	Now    func() time.Time

	mu    sync.Mutex
	m     map[string]*entry
	swept time.Time
}

func New(max int, window time.Duration, now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}

	return &Limiter{Max: max, Window: window, Now: now, m: map[string]*entry{}}
}

// Allow reports whether key may try again; if not, retryAfter is how long to wait.
func (l *Limiter) Allow(key string) (ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	e := l.live(key)
	if e == nil || e.count < l.Max {
		return true, 0
	}

	return false, e.start.Add(l.Window).Sub(l.Now())
}

// Fail records one failure (or one attempt, for limits on attempts).
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	// At most a few times a window: a caller with many addresses to fail from must not make every
	// failure walk the whole map.
	if now := l.Now(); len(l.m) > 10_000 && now.Sub(l.swept) >= l.Window/4 {
		l.swept = now
		for k, e := range l.m {
			if now.Sub(e.start) >= l.Window {
				delete(l.m, k)
			}
		}
	}

	e := l.live(key)
	if e == nil {
		e = &entry{start: l.Now()}
		l.m[key] = e
	}
	e.count++
}

// Reset forgets key, after a success.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, key)
}

func (l *Limiter) live(key string) *entry {
	e := l.m[key]
	if e != nil && l.Now().Sub(e.start) >= l.Window {
		delete(l.m, key)
		return nil
	}

	return e
}
