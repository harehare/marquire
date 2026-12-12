-- Trace context travels with the work: the API request that created an operation, and the job
-- that wrote an instance, are the parents of the spans that run later.
ALTER TABLE operations ADD COLUMN traceparent TEXT NOT NULL DEFAULT '';
ALTER TABLE instances ADD COLUMN traceparent TEXT NOT NULL DEFAULT '';

-- An agent's long poll doubles as its heartbeat.
CREATE TABLE agents (
  id TEXT PRIMARY KEY,
  first_seen_at BIGINT NOT NULL,
  last_seen_at BIGINT NOT NULL
);

-- Append-only, hash-chained record of security-relevant actions. The application only ever
-- INSERTs (see audit_head); a deployment should also revoke UPDATE and DELETE on this table.
CREATE TABLE audit_log (
  seq BIGINT PRIMARY KEY,
  at BIGINT NOT NULL,
  org_id TEXT NOT NULL,
  actor TEXT NOT NULL,
  action TEXT NOT NULL,
  target TEXT NOT NULL,
  detail TEXT NOT NULL,
  prev_hash TEXT NOT NULL,
  hash TEXT NOT NULL
);
-- One row that serializes appenders (FOR UPDATE on PostgreSQL, the write lock on SQLite).
CREATE TABLE audit_head (
  id BIGINT PRIMARY KEY,
  seq BIGINT NOT NULL,
  hash TEXT NOT NULL
);
INSERT INTO audit_head (id, seq, hash) VALUES (1, 0, '');
