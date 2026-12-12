-- The size of a database as its agent last measured it (mq-db's /version): store file bytes and
-- document count. NULL until the first measurement.
ALTER TABLE instances ADD COLUMN store_bytes BIGINT;
ALTER TABLE instances ADD COLUMN documents BIGINT;
ALTER TABLE instances ADD COLUMN measured_at BIGINT;
