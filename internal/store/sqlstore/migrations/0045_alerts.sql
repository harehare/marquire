-- Problems that are open now, one row each; database_id is empty for one of the whole organization.
-- mailed is 1 once people were told of it. A resolved row goes when they were told of that too.
CREATE TABLE alerts (
    org_id      TEXT   NOT NULL REFERENCES orgs (id),
    kind        TEXT   NOT NULL,
    database_id TEXT   NOT NULL,
    detail      TEXT   NOT NULL,
    mailed      BIGINT NOT NULL DEFAULT 0,
    opened_at   BIGINT NOT NULL,
    resolved_at BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (org_id, kind, database_id)
);
-- What someone does not want mail about. No row means they get it.
CREATE TABLE notification_mutes (
    user_id TEXT NOT NULL REFERENCES users (id),
    topic   TEXT NOT NULL,
    PRIMARY KEY (user_id, topic)
);
