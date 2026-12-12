-- Platform operators: people who run the service, not customers. Set from the command line
-- (marquire operator grant); never through the API.
ALTER TABLE users ADD COLUMN platform_admin BOOLEAN NOT NULL DEFAULT FALSE;
