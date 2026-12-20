-- What each database was asked, by the shape of the statement (literals removed), per UTC day:
-- how many times, how many failed, how long they took and how much they returned. Kept for a
-- limited time and a limited number of shapes per database and day (the gateway caps them).
CREATE TABLE query_insights (
    org_id      TEXT   NOT NULL,
    database_id TEXT   NOT NULL,
    day         TEXT   NOT NULL,
    shape_id    TEXT   NOT NULL,
    shape       TEXT   NOT NULL,
    queries     BIGINT NOT NULL DEFAULT 0,
    errors      BIGINT NOT NULL DEFAULT 0,
    total_ms    BIGINT NOT NULL DEFAULT 0,
    max_ms      BIGINT NOT NULL DEFAULT 0,
    bytes_out   BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (database_id, day, shape_id)
);
CREATE INDEX query_insights_org_day ON query_insights (org_id, day);
