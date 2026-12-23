-- A CI workflow trusted to get a short-lived token of the member who made the entry, without
-- storing a secret: GitHub vouches for which repository's workflow is asking. repository_id is
-- learned at first use, so that another repository that later takes the name is not trusted.
CREATE TABLE ci_trusts (
    id            TEXT   PRIMARY KEY,
    org_id        TEXT   NOT NULL REFERENCES orgs (id),
    user_id       TEXT   NOT NULL REFERENCES users (id),
    repository    TEXT   NOT NULL,
    repository_id TEXT   NOT NULL DEFAULT '',
    ref           TEXT   NOT NULL DEFAULT '',
    environment   TEXT   NOT NULL DEFAULT '',
    scopes        TEXT   NOT NULL,
    database_ids  TEXT   NOT NULL,
    created_at    BIGINT NOT NULL,
    last_used_at  BIGINT
);
CREATE INDEX ci_trusts_org ON ci_trusts (org_id, created_at);
