# ADR-0007: Accounts and tokens

- Flow: `POST /v1/signup` (email and password) creates a user and a first organization (the tenant). The user then creates a token (`POST /v1/tokens`).
- Things kept apart:
  - **Session**: a person logging in to the console or CLI. Short-lived.
  - **Access token**: for automation and queries. Has scopes and an expiry and can be revoked. `mqr_<prefix>_<secret>`, stored only as a hash.
  - **Database keys are folded into tokens**: queries use the same token. The gateway verifies it and uses an internal key, known only to the gateway, to reach the backend `mq-db serve`. Users never see it.
- Passwords: argon2id, with login attempt limits. Email verification was skipped in stage 2; it was added later ([ADR-0010](0010-identity-orgs-mfa.md)).
- Permissions: the scopes are `db:read`, `db:write`, `db:admin` and `org:admin`. A token can be limited to chosen databases ([ADR-0021](0021-database-scoped-tokens.md)).
- Rejected: requiring an external identity provider (it would not work fully locally).
