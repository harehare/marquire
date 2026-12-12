CREATE TABLE users (
  id TEXT PRIMARY KEY,
  email TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  email_verified_at BIGINT,
  mfa_secret TEXT,
  mfa_enabled_at BIGINT,
  mfa_last_step BIGINT NOT NULL DEFAULT 0,
  created_at BIGINT NOT NULL
);
CREATE UNIQUE INDEX users_email ON users (email);

CREATE TABLE recovery_codes (
  user_id TEXT NOT NULL REFERENCES users (id),
  hash TEXT NOT NULL,
  used_at BIGINT,
  PRIMARY KEY (user_id, hash)
);

CREATE TABLE email_tokens (
  hash TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users (id),
  purpose TEXT NOT NULL,
  expires_at BIGINT NOT NULL,
  used_at BIGINT,
  created_at BIGINT NOT NULL
);

CREATE TABLE orgs (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  plan TEXT NOT NULL,
  created_at BIGINT NOT NULL
);
CREATE UNIQUE INDEX orgs_name ON orgs (name);

CREATE TABLE memberships (
  org_id TEXT NOT NULL REFERENCES orgs (id),
  user_id TEXT NOT NULL REFERENCES users (id),
  role TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  PRIMARY KEY (org_id, user_id)
);
CREATE INDEX memberships_user ON memberships (user_id, created_at);

CREATE TABLE tokens (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users (id),
  org_id TEXT NOT NULL REFERENCES orgs (id),
  name TEXT NOT NULL,
  prefix TEXT NOT NULL,
  hash TEXT NOT NULL,
  scopes TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  expires_at BIGINT,
  revoked_at BIGINT,
  last_used_at BIGINT
);
CREATE UNIQUE INDEX tokens_prefix ON tokens (prefix);
CREATE INDEX tokens_list ON tokens (org_id, user_id, created_at, id);

CREATE TABLE databases (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL REFERENCES orgs (id),
  name TEXT NOT NULL,
  mqdb_version TEXT NOT NULL,
  state TEXT NOT NULL,
  config TEXT NOT NULL,
  version BIGINT NOT NULL,
  generation BIGINT NOT NULL,
  observed_generation BIGINT NOT NULL DEFAULT 0,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  deleted_at BIGINT
);
CREATE UNIQUE INDEX databases_name ON databases (org_id, name) WHERE deleted_at IS NULL;
CREATE INDEX databases_list ON databases (org_id, created_at, id);

CREATE TABLE operations (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL REFERENCES orgs (id),
  type TEXT NOT NULL,
  target TEXT NOT NULL,
  resource TEXT NOT NULL,
  state TEXT NOT NULL,
  step TEXT NOT NULL,
  progress DOUBLE PRECISION NOT NULL,
  attempt BIGINT NOT NULL,
  error TEXT,
  phase TEXT NOT NULL DEFAULT 'forward',
  step_index BIGINT NOT NULL DEFAULT 0,
  next_run_at BIGINT NOT NULL DEFAULT 0,
  lease_owner TEXT,
  lease_expires_at BIGINT,
  lease_epoch BIGINT NOT NULL DEFAULT 0,
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  finished_at BIGINT
);
CREATE INDEX operations_list ON operations (org_id, created_at, id);
CREATE INDEX operations_target ON operations (target, state, created_at, id);
-- At most one running operation per target: the store-level backstop for "one change at a time".
CREATE UNIQUE INDEX operations_one_running ON operations (target) WHERE state = 'running';

CREATE TABLE backups (
  id TEXT PRIMARY KEY,
  org_id TEXT NOT NULL REFERENCES orgs (id),
  database_id TEXT NOT NULL REFERENCES databases (id),
  kind TEXT NOT NULL,
  state TEXT NOT NULL,
  bytes BIGINT NOT NULL,
  created_at BIGINT NOT NULL
);
CREATE INDEX backups_list ON backups (org_id, database_id, created_at, id);

CREATE TABLE idempotency_keys (
  org_id TEXT NOT NULL REFERENCES orgs (id),
  idem_key TEXT NOT NULL,
  request_hash TEXT NOT NULL,
  response TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  PRIMARY KEY (org_id, idem_key)
);
