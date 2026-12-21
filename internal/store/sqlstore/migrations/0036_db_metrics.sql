-- What each running database used, one reading a minute: the size of its store, and (where the
-- agent can read them) the memory it held and the CPU time it had used since it started. Kept for
-- seven days.
CREATE TABLE db_metrics (
    database_id  TEXT   NOT NULL,
    sampled_at   BIGINT NOT NULL,
    store_bytes  BIGINT NOT NULL,
    documents    BIGINT NOT NULL,
    memory_bytes BIGINT,
    cpu_micros   BIGINT,
    PRIMARY KEY (database_id, sampled_at)
);
CREATE INDEX db_metrics_sampled ON db_metrics (sampled_at);
