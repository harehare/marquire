-- A request to have a branch's changes looked at before they are merged, one for each branch.
-- revision counts the writes to the branch since it was asked for: an approval is of one revision,
-- so any later write leaves it behind. writing counts the writes in progress. merge_op is the
-- merge the request was last used for.
CREATE TABLE reviews (
    branch_id         TEXT    PRIMARY KEY REFERENCES databases (id) ON DELETE CASCADE,
    org_id            TEXT    NOT NULL REFERENCES orgs (id),
    title             TEXT    NOT NULL DEFAULT '',
    requested_by      TEXT    NOT NULL REFERENCES users (id),
    revision          BIGINT  NOT NULL DEFAULT 1,
    writing           INTEGER NOT NULL DEFAULT 0,
    approved_by       TEXT    NOT NULL DEFAULT '',
    approved_revision BIGINT  NOT NULL DEFAULT 0,
    merge_op          TEXT    NOT NULL DEFAULT '',
    created_at        BIGINT  NOT NULL
);
CREATE INDEX reviews_org ON reviews (org_id, created_at);
