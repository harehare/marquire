-- How many queries had to wait for the database to start, per database and day.
ALTER TABLE usage_daily ADD COLUMN cold_starts BIGINT NOT NULL DEFAULT 0;
