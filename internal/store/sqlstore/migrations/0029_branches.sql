-- A branch is a database made as a copy of another, to be thrown away. branched_from is the
-- database it was copied from ('' for one that is not a branch); expires_at is when it is deleted.
ALTER TABLE databases ADD COLUMN branched_from TEXT NOT NULL DEFAULT '';
ALTER TABLE databases ADD COLUMN expires_at BIGINT;
