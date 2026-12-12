-- A token may be limited to some databases of its organization (comma-separated ids). Empty means all of them.
ALTER TABLE tokens ADD COLUMN database_ids TEXT NOT NULL DEFAULT '';
