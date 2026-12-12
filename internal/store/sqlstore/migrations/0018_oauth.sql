-- OAuth for the remote MCP server (ADR-0034).
CREATE TABLE oauth_clients (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  redirect_uris TEXT NOT NULL,
  created_at BIGINT NOT NULL
);

CREATE TABLE oauth_grants (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users (id),
  org_id TEXT NOT NULL REFERENCES orgs (id),
  client_id TEXT NOT NULL,
  client_name TEXT NOT NULL,
  scopes TEXT NOT NULL,
  database_ids TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL,
  last_used_at BIGINT,
  revoked_at BIGINT
);
CREATE INDEX oauth_grants_user ON oauth_grants (user_id);

-- Authorization codes and refresh tokens: single use, kept until they expire.
CREATE TABLE oauth_secrets (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  grant_id TEXT NOT NULL REFERENCES oauth_grants (id),
  hash TEXT NOT NULL,
  redirect_uri TEXT NOT NULL DEFAULT '',
  challenge TEXT NOT NULL DEFAULT '',
  expires_at BIGINT NOT NULL,
  used_at BIGINT
);
CREATE INDEX oauth_secrets_grant ON oauth_secrets (grant_id);

-- The grant an OAuth access token belongs to.
ALTER TABLE tokens ADD COLUMN grant_id TEXT NOT NULL DEFAULT '';
CREATE INDEX tokens_grant ON tokens (grant_id) WHERE grant_id <> '';
