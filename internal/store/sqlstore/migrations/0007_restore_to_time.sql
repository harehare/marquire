-- A restore may name a point in time; '' means as late as the backup's log reaches (RFC 3339, UTC).
ALTER TABLE databases ADD COLUMN restored_to_time TEXT NOT NULL DEFAULT '';
ALTER TABLE instance_ops ADD COLUMN to_time TEXT NOT NULL DEFAULT '';
