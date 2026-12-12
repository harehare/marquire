-- keys_rotated_at holds microseconds, which do not fit PostgreSQL's 32-bit INTEGER, so no key
-- rotation could finish there. SQLite cannot change a column's type, so the column is replaced.
ALTER TABLE instances RENAME COLUMN keys_rotated_at TO keys_rotated_at_int;
ALTER TABLE instances ADD COLUMN keys_rotated_at BIGINT;
UPDATE instances SET keys_rotated_at = keys_rotated_at_int;
ALTER TABLE instances DROP COLUMN keys_rotated_at_int;
