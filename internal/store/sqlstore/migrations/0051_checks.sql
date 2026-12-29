-- Questions asked of a database again and again, whose answer should be empty. check_id names one that
-- comes with the service (broken-links, ...) or is the id of a saved query, which it then goes with.
-- next_run_at is 0 for one that only runs when asked. The rest is the newest result.
CREATE TABLE checks (
    database_id TEXT   NOT NULL,
    check_id    TEXT   NOT NULL,
    org_id      TEXT   NOT NULL REFERENCES orgs (id),
    every       TEXT   NOT NULL,
    next_run_at BIGINT NOT NULL,
    state       TEXT   NOT NULL DEFAULT '',
    found       BIGINT NOT NULL DEFAULT 0,
    found_rows  TEXT   NOT NULL DEFAULT '[]',
    detail      TEXT   NOT NULL DEFAULT '',
    run_at      BIGINT NOT NULL DEFAULT 0,
    created_at  BIGINT NOT NULL,
    PRIMARY KEY (database_id, check_id)
);
CREATE INDEX checks_due ON checks (next_run_at);
