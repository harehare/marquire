-- Who has changed a branch, so that nobody approves changes of their own. It is kept for branches
-- with no review open too: one is asked for after the changes are made.
CREATE TABLE branch_writers (
    branch_id TEXT NOT NULL REFERENCES databases (id) ON DELETE CASCADE,
    user_id   TEXT NOT NULL REFERENCES users (id),
    PRIMARY KEY (branch_id, user_id)
);
CREATE INDEX branch_writers_user ON branch_writers (user_id);

-- When a write in progress was last heard of: one whose gateway died is not waited for forever.
ALTER TABLE reviews ADD COLUMN written_at BIGINT NOT NULL DEFAULT 0;
