-- Single sign-on for one organization: an OpenID Connect identity provider the organization's
-- administrators registered, and whether its members must use it. A session made by signing in
-- with it is marked, so that an organization that requires it can tell such sessions from others.
CREATE TABLE org_sso (
    org_id             TEXT   PRIMARY KEY REFERENCES orgs (id),
    issuer             TEXT   NOT NULL,
    client_id          TEXT   NOT NULL,
    client_secret      TEXT   NOT NULL,
    auth_endpoint      TEXT   NOT NULL,
    token_endpoint     TEXT   NOT NULL,
    userinfo_endpoint  TEXT   NOT NULL,
    created_at         BIGINT NOT NULL,
    updated_at         BIGINT NOT NULL
);

ALTER TABLE orgs ADD COLUMN require_sso BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE tokens ADD COLUMN sso BOOLEAN NOT NULL DEFAULT FALSE;
