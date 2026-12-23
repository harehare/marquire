-- Whether a person signing in made the token, itself or by way of a session they made from
-- another such: an API token can make a session too, and that is not a person.
ALTER TABLE tokens ADD COLUMN person BOOLEAN NOT NULL DEFAULT FALSE;
