-- One-off work the control plane asks an agent to do on its host (backups and restores), and
-- the result the agent reports. The row also records which agent holds a backup.
CREATE TABLE instance_ops (
  id TEXT PRIMARY KEY,
  kind TEXT NOT NULL,                 -- backup | restore | delete_backup
  agent_id TEXT NOT NULL,
  database_id TEXT NOT NULL,          -- the database the op acts on (the new one, for a restore)
  source_database_id TEXT NOT NULL DEFAULT '',
  backup_id TEXT NOT NULL,
  mqdb_version TEXT NOT NULL,
  state TEXT NOT NULL,                -- pending | succeeded | failed | rejected
  bytes BIGINT NOT NULL DEFAULT 0,
  message TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL
);
CREATE UNIQUE INDEX instance_ops_key ON instance_ops (kind, database_id, backup_id);
CREATE INDEX instance_ops_agent ON instance_ops (agent_id, state);
