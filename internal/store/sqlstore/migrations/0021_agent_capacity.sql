-- What an agent says of its host with each poll. -1 is not reported; 0 databases is no limit.
ALTER TABLE agents ADD COLUMN free_bytes BIGINT NOT NULL DEFAULT -1;
ALTER TABLE agents ADD COLUMN max_databases BIGINT NOT NULL DEFAULT 0;
