-- How long the instance may go without a request before it is scaled to zero, in seconds, taken
-- from the database's config (idle_after_s): 0 is the service's default, -1 is never (always on).
ALTER TABLE instances ADD COLUMN idle_after_s BIGINT NOT NULL DEFAULT 0;
