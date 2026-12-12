-- Stage 8: usage metering. One row per organization, database and UTC day.
CREATE TABLE usage_daily (
  org_id TEXT NOT NULL REFERENCES orgs (id),
  database_id TEXT NOT NULL REFERENCES databases (id),
  day TEXT NOT NULL,
  queries BIGINT NOT NULL,
  errors BIGINT NOT NULL,
  bytes_out BIGINT NOT NULL,
  running_seconds BIGINT NOT NULL,
  PRIMARY KEY (org_id, database_id, day)
);
CREATE INDEX usage_by_org_day ON usage_daily (org_id, day);
