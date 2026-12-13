-- Addresses an organization's tokens may be used from, comma-separated CIDRs; empty means anywhere.
ALTER TABLE orgs ADD COLUMN allowed_cidrs TEXT NOT NULL DEFAULT '';
