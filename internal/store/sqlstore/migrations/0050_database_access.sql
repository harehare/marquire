-- What members (not owners or admins, who reach everything) may do with the databases of their
-- organization: none, read or write. The organization has a default; a row here is one member's
-- own on one database. A branch has no rows: it follows the database it was made from.
ALTER TABLE orgs ADD COLUMN member_access TEXT NOT NULL DEFAULT 'write';
CREATE TABLE database_access (
    org_id      TEXT   NOT NULL REFERENCES orgs (id),
    database_id TEXT   NOT NULL,
    user_id     TEXT   NOT NULL,
    access      TEXT   NOT NULL,
    updated_at  BIGINT NOT NULL,
    PRIMARY KEY (database_id, user_id)
);
CREATE INDEX database_access_member ON database_access (org_id, user_id);
