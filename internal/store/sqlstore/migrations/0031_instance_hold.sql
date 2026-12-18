-- hold says why an instance must stay stopped: "compact" while its store is being compacted.
-- While it is set the gateway does not wake the instance and nothing sets it running; a held
-- database answers 503 with Retry-After. Empty means no hold.
ALTER TABLE instances ADD COLUMN hold TEXT NOT NULL DEFAULT '';
