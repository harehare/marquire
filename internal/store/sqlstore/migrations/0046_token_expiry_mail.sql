-- When the owner of an API token was told that it is about to expire; 0 until then.
ALTER TABLE tokens ADD COLUMN expiry_warned_at BIGINT NOT NULL DEFAULT 0;
