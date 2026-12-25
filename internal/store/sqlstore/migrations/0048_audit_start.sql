-- The last entry removed from the audit log, which the first one left follows (see PruneAudit).
CREATE TABLE audit_start (
    id   BIGINT PRIMARY KEY,
    seq  BIGINT NOT NULL,
    hash TEXT   NOT NULL
);
INSERT INTO audit_start (id, seq, hash) VALUES (1, 0, '');
