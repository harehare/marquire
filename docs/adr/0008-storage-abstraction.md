# ADR-0008: The control plane's storage sits behind an interface (PostgreSQL and SQLite)

- Decision: define a `Store` interface per domain (accounts, databases, operations, audit, and so on) with two implementations, PostgreSQL and SQLite, and shared contract tests that run the same suite against both.
- Reason: lighter local development and tests (SQLite is in-process; PostgreSQL is production-like).
- Dialect differences are absorbed inside the interface:

  | Feature | PostgreSQL | SQLite |
  | --- | --- | --- |
  | Claiming jobs | `FOR UPDATE SKIP LOCKED` | `BEGIN IMMEDIATE` plus a conditional `UPDATE ... RETURNING` |
  | Notification of instance changes | In-process signal, plus `LISTEN/NOTIFY` between processes | In-process signal |
  | Concurrent writes | Many | A single writer (WAL mode, `busy_timeout`). **One control plane only** |
  | Partial unique indexes | Yes | Yes (partial indexes) |
  | Time and JSON | `timestamptz`, `jsonb` | Text (UTC), `json` functions |
- Constraint: SQLite does not support several control planes at once.
- Dependencies: pgx and `modernc.org/sqlite` (no cgo).

## Update (stage 2)

- We did not use `sqlc` or `goose`. Queries are one set of hand-written SQL, with `?` rewritten to `$n` for PostgreSQL (`sqlstore.rebind`). The schema uses only types and partial indexes that both engines share, and migrations are one set (`migrations/*.sql`, embedded). Split per dialect only when they diverge.
- Times are stored as UTC microseconds (`BIGINT`) to avoid type differences.
- The contract tests (`storetest`) run the same suite on both. **The PostgreSQL run needs `MARQUIRE_TEST_PG_URL`** (`make pg-up && make test-pg`).
- SQLite uses `_txlock=immediate`, WAL and `busy_timeout`. There is exactly one control plane.

## Update (change signals)

- Waiting for an instance or op (the agent long poll, a cold start, a job waiting for an agent) no longer reads the store on a short timer. `sqlstore` signals after each committed write to `instances` and `instance_ops` (`store.Watcher`), and the waiter reads then.
- A signal is only a hint. Waiters still read on a slow fallback timer (5 seconds for the agent long poll, 1 second otherwise), and never more often than the old polling interval.
- PostgreSQL uses one extra connection per process for `LISTEN`, opened by the first waiter. A pooler in transaction mode does not deliver notifications; changes made by other processes are then seen on the fallback timer.
- Job claiming and webhook delivery still poll.
