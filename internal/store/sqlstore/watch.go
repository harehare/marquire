package sqlstore

import (
	"context"
	"database/sql"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// notifyChannel is the PostgreSQL channel that carries changes between processes.
const notifyChannel = "marquire_changes"

// watch wakes those waiting for a change. With SQLite only this process's writes are seen. With
// PostgreSQL a connection that LISTENs adds everyone else's.
type watch struct {
	url string // PostgreSQL only; empty means there is nothing to listen to

	mu   sync.Mutex
	next chan struct{} // closed, and replaced, at each change

	start  sync.Once
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newWatch(url string) *watch {
	ctx, cancel := context.WithCancel(context.Background())
	return &watch{url: url, next: make(chan struct{}), ctx: ctx, cancel: cancel}
}

func (w *watch) broadcast() {
	w.mu.Lock()
	defer w.mu.Unlock()
	close(w.next)
	w.next = make(chan struct{})
}

// listen starts with the first waiter, so that command-line tools open no extra connection.
func (w *watch) listen() {
	if w.url == "" {
		return
	}
	w.wg.Add(1)

	go func() {
		defer w.wg.Done()

		for w.ctx.Err() == nil {
			if err := w.receive(); err != nil && w.ctx.Err() == nil {
				slog.Warn("store: cannot listen for changes; polling until it works again", "error", err)

				select {
				case <-w.ctx.Done():
				case <-time.After(5 * time.Second):
				}
			}
		}
	}()
}

// receive listens on one connection until it fails.
func (w *watch) receive() error {
	conn, err := pgx.Connect(w.ctx, w.url)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())

	if _, err := conn.Exec(w.ctx, "LISTEN "+notifyChannel); err != nil {
		return err
	}
	// Whatever changed while nothing was listening is read now.
	w.broadcast()

	for {
		if _, err := conn.WaitForNotification(w.ctx); err != nil {
			return err
		}
		w.broadcast()
	}
}

func (w *watch) stop() {
	w.start.Do(func() {}) // no listener starts after this
	w.cancel()
	w.wg.Wait()
}

// Changed implements store.Watcher. A Store inside Tx has no signals.
func (s *Store) Changed() <-chan struct{} {
	if s.w == nil {
		return nil
	}
	s.w.start.Do(s.w.listen)

	s.w.mu.Lock()
	defer s.w.mu.Unlock()

	return s.w.next
}

// changed records that an instance or op was written. Inside Tx the signal waits for the commit:
// PostgreSQL holds a notification back by itself, and Tx does the same for this process.
func (s *Store) changed(ctx context.Context) {
	if s.d == postgres {
		// The write is done, so a cancelled request must not swallow the signal. A lost one only
		// costs the waiters their fallback interval.
		_, _ = s.q.ExecContext(context.WithoutCancel(ctx), `SELECT pg_notify($1, '')`, notifyChannel)
	}

	if s.dirty != nil {
		*s.dirty = true
		return
	}
	s.w.broadcast()
}

// execChange is exec for a write to instances or ops: it signals if a row was written.
func (s *Store) execChange(ctx context.Context, q string, args ...any) (sql.Result, error) {
	res, err := s.exec(ctx, q, args...)
	if err != nil {
		return res, err
	}

	if n, _ := res.RowsAffected(); n > 0 {
		s.changed(ctx)
	}

	return res, nil
}
