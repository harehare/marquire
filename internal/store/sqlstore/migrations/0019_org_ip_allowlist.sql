-- Addresses an organization's tokens may be used from, comma-separated CIDRs; empty means anywhere
-- (ADR-0035).
ALTER TABLE orgs ADD COLUMN allowed_cidrs TEXT NOT NULL DEFAULT '';
