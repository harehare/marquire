-- Sign-in with an identity provider (GitHub, Google). An identity is the provider's stable id for
-- a person, linked to one user. A user may link several providers, a provider account only one user.
CREATE TABLE identities (
  provider TEXT NOT NULL,
  subject TEXT NOT NULL,
  user_id TEXT NOT NULL REFERENCES users (id),
  email TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  PRIMARY KEY (provider, subject)
);
-- One identity per provider for each user, so "unlink GitHub" names exactly one row.
CREATE UNIQUE INDEX identities_user_provider ON identities (user_id, provider);

-- A user who signed up through a provider has no password until they set one (by resetting it).
-- Their password_hash holds a hash of random bytes nobody knows, so password login cannot match.
ALTER TABLE users ADD COLUMN no_password BOOLEAN NOT NULL DEFAULT FALSE;
