// Package sqlstore implements store.Store on PostgreSQL and SQLite with one set of queries.
package sqlstore

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/harehare/marquire/internal/store"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

func init() {
	open := func(ctx context.Context, u string) (store.Store, error) { return Open(ctx, u) }
	for _, scheme := range []string{"sqlite", "postgres", "postgresql"} {
		store.Register(scheme, open)
	}
}

type dialect int

const (
	sqlite dialect = iota
	postgres
)

// Connections to PostgreSQL. database/sql would open any number of them and keep two, so under load
// it would connect again for most queries, and could take all that the server has.
const (
	defaultPoolConns = 20
	poolIdleTime     = 5 * time.Minute
	poolLifetime     = 30 * time.Minute // so that a failover or a new password is noticed
	poolParam        = "pool_max_conns" // as pgxpool names it
)

// poolConns takes the size of the pool out of a PostgreSQL URL: the server does not know the
// parameter, and would refuse the connection.
func poolConns(u *url.URL) (conns int, rest string, err error) {
	q := u.Query()
	if !q.Has(poolParam) {
		return defaultPoolConns, u.String(), nil
	}

	conns, err = strconv.Atoi(q.Get(poolParam))
	if err != nil || conns < 2 {
		return 0, "", fmt.Errorf("%s must be a number from 2 up", poolParam)
	}
	q.Del(poolParam)

	clean := *u
	clean.RawQuery = q.Encode()

	return conns, clean.String(), nil
}

type queryer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// Store implements store.Store. A Store inside Tx has db == nil.
type Store struct {
	db *sql.DB
	q  queryer
	d  dialect

	w     *watch // nil inside Tx
	dirty *bool  // inside Tx: whether to signal after the commit
}

// Open connects to "postgres://..." or "sqlite:///path/to/file.db" and applies migrations.
func Open(ctx context.Context, rawURL string) (*Store, error) {
	u, err := url.Parse(rawURL)

	if err != nil {
		return nil, fmt.Errorf("invalid database url: %w", err)
	}

	var (
		db *sql.DB
		d  dialect
	)

	switch u.Scheme {
	case "postgres", "postgresql":
		d = postgres

		conns, rest, perr := poolConns(u)
		if perr != nil {
			return nil, perr
		}
		rawURL = rest

		db, err = sql.Open("pgx", rawURL)
		if err == nil {
			db.SetMaxOpenConns(conns)
			db.SetMaxIdleConns(conns)
			db.SetConnMaxIdleTime(poolIdleTime)
			db.SetConnMaxLifetime(poolLifetime)
		}
	case "sqlite":
		d = sqlite

		path := u.Path
		if path == "" {
			path = u.Opaque
		}
		dsn := "file:" + path + "?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"

		db, err = sql.Open("sqlite", dsn)
		if err == nil {
			db.SetMaxOpenConns(4)
		}
	default:
		return nil, fmt.Errorf("unsupported database url scheme %q (use postgres:// or sqlite://)", u.Scheme)
	}

	if err != nil {
		return nil, err
	}

	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connect database: %w", err)
	}

	listenURL := ""
	if d == postgres {
		listenURL = rawURL
	}

	s := &Store{db: db, q: db, d: d, w: newWatch(listenURL)}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}

	return s, nil
}

func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	s.w.stop()

	return s.db.Close()
}

func (s *Store) Tx(ctx context.Context, fn func(store.Store) error) error {
	if s.db == nil {
		return fn(s)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}

	dirty := false
	if err := fn(&Store{q: tx, d: s.d, dirty: &dirty}); err != nil {
		_ = tx.Rollback()
		return err
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	if dirty {
		s.w.broadcast()
	}

	return nil
}

func (s *Store) migrate(ctx context.Context) error {
	return s.Tx(ctx, func(tx store.Store) error {
		t := tx.(*Store)
		if s.d == postgres {
			// Serialize concurrent migrators across processes.
			if _, err := t.q.ExecContext(ctx, `SELECT pg_advisory_xact_lock(7266771)`); err != nil {
				return err
			}
		}

		if _, err := t.q.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY)`); err != nil {
			return err
		}

		entries, err := fs.ReadDir(migrationFS, "migrations")
		if err != nil {
			return err
		}

		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)

		for _, name := range names {
			var n int
			if err := t.q.QueryRowContext(ctx, s.rebind(`SELECT count(*) FROM schema_migrations WHERE version = ?`), name).Scan(&n); err != nil {
				return err
			}

			if n > 0 {
				continue
			}

			body, err := migrationFS.ReadFile("migrations/" + name)
			if err != nil {
				return err
			}

			if _, err := t.q.ExecContext(ctx, string(body)); err != nil {
				return fmt.Errorf("migration %s: %w", name, err)
			}

			if _, err := t.q.ExecContext(ctx, s.rebind(`INSERT INTO schema_migrations (version) VALUES (?)`), name); err != nil {
				return err
			}
		}

		return nil
	})
}

// rebind turns "?" placeholders into $1, $2, ... for PostgreSQL.
func (s *Store) rebind(q string) string {
	if s.d != postgres {
		return q
	}
	var b strings.Builder
	n := 0

	for _, r := range q {
		if r == '?' {
			n++
			b.WriteString("$")
			b.WriteString(strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}

	return b.String()
}

func (s *Store) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	res, err := s.q.ExecContext(ctx, s.rebind(q), args...)
	return res, mapErr(err)
}

func (s *Store) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return s.q.QueryContext(ctx, s.rebind(q), args...)
}

func (s *Store) queryRow(ctx context.Context, q string, args ...any) *sql.Row {
	return s.q.QueryRowContext(ctx, s.rebind(q), args...)
}

func mapErr(err error) error {
	if err == nil {
		return nil
	}

	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return store.ErrAlreadyExists
	}

	if strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return store.ErrAlreadyExists
	}

	return err
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}

	return err
}

func micros(t time.Time) int64 { return t.UTC().UnixMicro() }

func fromMicros(v int64) time.Time { return time.UnixMicro(v).UTC() }

func nullMicros(t *time.Time) any {
	if t == nil {
		return nil
	}

	return micros(*t)
}

func ptrTime(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMicros(v.Int64)

	return &t
}

// keyset appends a "(createdCol, idCol) > cursor" clause and ordering to a list query.
func keyset(q string, args []any, p store.Page, createdCol, idCol string) (string, []any) {
	if p.After != nil {
		q += ` AND (` + createdCol + ` > ? OR (` + createdCol + ` = ? AND ` + idCol + ` > ?))`
		args = append(args, micros(p.After.CreatedAt), micros(p.After.CreatedAt), p.After.ID)
	}
	q += ` ORDER BY ` + createdCol + `, ` + idCol + ` LIMIT ?`
	args = append(args, p.Size+1)

	return q, args
}

// trim drops the lookahead row and returns the cursor for the next page.
func trim[T any](items []T, size int, cur func(T) store.Cursor) ([]T, *store.Cursor) {
	if len(items) <= size {
		return items, nil
	}
	items = items[:size]
	c := cur(items[size-1])

	return items, &c
}

// Exec runs a raw statement. It exists for test setup (schemas); application code must not use it.
func (s *Store) Exec(ctx context.Context, q string) error {
	_, err := s.q.ExecContext(ctx, q)
	return err
}
