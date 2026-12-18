-- An organization may let scheduled maintenance compact its databases (inside its maintenance
-- window only). dead_bytes is how much a trial vacuum of a copy of the store reclaimed, and
-- dead_measured_at when that was measured; both are NULL until measured and after a compaction.
ALTER TABLE maintenance_windows ADD COLUMN auto_compact BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE instances ADD COLUMN dead_bytes BIGINT;
ALTER TABLE instances ADD COLUMN dead_measured_at BIGINT;
