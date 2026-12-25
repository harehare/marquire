-- Queries people keep by name. A shared one outlives its author's account: user_id is then empty.
CREATE TABLE saved_queries (
    id          TEXT   PRIMARY KEY,
    org_id      TEXT   NOT NULL REFERENCES orgs (id),
    database_id TEXT   NOT NULL,
    user_id     TEXT   NOT NULL,
    name        TEXT   NOT NULL,
    query       TEXT   NOT NULL,
    shared      BIGINT NOT NULL DEFAULT 0,
    created_at  BIGINT NOT NULL,
    updated_at  BIGINT NOT NULL
);
CREATE INDEX saved_queries_database ON saved_queries (database_id, user_id);
CREATE INDEX saved_queries_user ON saved_queries (user_id);
