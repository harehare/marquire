-- Stage 6: scheduled backups, maintenance windows, restore provenance.
CREATE TABLE backup_policies (
  database_id TEXT PRIMARY KEY REFERENCES databases (id),
  org_id TEXT NOT NULL REFERENCES orgs (id),
  enabled BOOLEAN NOT NULL,
  interval_seconds BIGINT NOT NULL,
  retain INTEGER NOT NULL,
  updated_at BIGINT NOT NULL
);

CREATE TABLE maintenance_windows (
  org_id TEXT PRIMARY KEY REFERENCES orgs (id),
  days INTEGER NOT NULL,
  start_minute INTEGER NOT NULL,
  duration_minutes INTEGER NOT NULL,
  updated_at BIGINT NOT NULL
);

-- A database made by a restore remembers where it came from.
ALTER TABLE databases ADD COLUMN restored_from_database TEXT NOT NULL DEFAULT '';
ALTER TABLE databases ADD COLUMN restored_from_backup TEXT NOT NULL DEFAULT '';
