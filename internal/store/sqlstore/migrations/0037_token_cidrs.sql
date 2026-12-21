-- Where an API token may be used from: addresses or CIDR ranges, comma separated. Empty means
-- anywhere the organization allows.
ALTER TABLE tokens ADD COLUMN allowed_cidrs TEXT NOT NULL DEFAULT '';
