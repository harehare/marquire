-- When a deleted database is removed for good; until then it can be brought back.
ALTER TABLE databases ADD COLUMN purge_at BIGINT;
