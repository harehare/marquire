-- An organization reads its own entries, newest first; without this each page scans everyone's.
CREATE INDEX audit_log_org ON audit_log (org_id, seq);
