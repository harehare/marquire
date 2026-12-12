-- Which quota warnings were already mailed, so each (organization, month, threshold) is sent once.
CREATE TABLE usage_alerts (
  org_id TEXT NOT NULL REFERENCES orgs (id),
  month TEXT NOT NULL,
  threshold INTEGER NOT NULL,
  sent_at TIMESTAMP NOT NULL,
  PRIMARY KEY (org_id, month, threshold)
);
