-- When the person behind a session last showed that it is them: at the sign-in, or by entering
-- their password or code again. The console needs a recent one to make an API token.
ALTER TABLE tokens ADD COLUMN confirmed_at BIGINT;
