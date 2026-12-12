-- Sessions: tokens that a person signed in with (login, the console's organization switch), as
-- opposed to API tokens they made for code. Both are rows of tokens. A session records where it
-- was created and last used, so its owner can recognize and end it.
ALTER TABLE tokens ADD COLUMN kind TEXT NOT NULL DEFAULT 'api';
ALTER TABLE tokens ADD COLUMN user_agent TEXT NOT NULL DEFAULT '';
ALTER TABLE tokens ADD COLUMN ip TEXT NOT NULL DEFAULT '';
ALTER TABLE tokens ADD COLUMN last_used_ip TEXT NOT NULL DEFAULT '';
-- Earlier logins and console tokens are sessions. Only expiring ones are taken, since the
-- sign-in tokens always expire.
UPDATE tokens SET kind = 'session' WHERE name IN ('login', 'console') AND expires_at IS NOT NULL;
CREATE INDEX tokens_sessions ON tokens (user_id, kind, created_at);
