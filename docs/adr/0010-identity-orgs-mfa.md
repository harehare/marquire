# ADR-0010: Users and organizations, email verification, MFA, rate limits, quotas

## Model
- **User**: a person who logs in. Email, password (argon2id), time of email verification, MFA.
- **Org** (the tenant): owns resources. Its name is globally unique. It has a plan. A **membership** (role `owner|admin|member`) links a user to it.
- Resources (databases, operations, backups, idempotency keys) all belong to an organization. Every store method filters by `org_id`.
- **A token is bound to a (user, organization) pair** and works in that organization only. To act in another organization, create a token there (`org_id` on `POST /tokens` or `POST /login`).
- Effective scopes are the token's scopes intersected with the role's ceiling. **Membership is checked on every request**, so removing a member or lowering a role takes effect at once for tokens already issued.
  - member: `db:read db:write`. admin and owner: also `db:admin org:admin`.
- A token cannot be created with wider scopes than its creator has (no privilege escalation).

## Email verification
- Sign-up sends a verification mail. Until verified, a user may only read, revoke tokens, resend the mail and set up MFA. Changes return 403 `email-not-verified`.
- The verification token is random, stored hashed, valid for 24 hours and single-use. Resending is limited to 3 per hour.
- Mail goes through the `Mailer` interface (`file:`, `smtp://`, `discard:`). A send failure does not fail the sign-up; it is logged and the user can resend.

## MFA (TOTP)
- RFC 6238 (SHA-1, 6 digits, 30 seconds, one step either side). The secret is sealed with AES-256-GCM (the key is derived from the pepper).
- Enabling takes two steps: `setup` creates a secret, then `confirm` with a 6-digit code from the authenticator enables it. 10 recovery codes are returned once (stored hashed, single-use).
- **Replay protection**: the accepted TOTP step is recorded, and a code from the same or an older step is rejected. The code used to confirm cannot be used to log in right away.
- When the password is right and MFA is on, login requires `mfa_code` (401 `mfa-required`). Disabling MFA and regenerating recovery codes need the password and a code.
- Later: WebAuthn. An organization can require MFA ([ADR-0036](0036-org-mfa-and-notices.md)).

## Rate limits
- Failed logins: 5 per 15 minutes per email *and IP*, 30 per 15 minutes per IP, and 100 per hour per email. Beyond that: 429 with `Retry-After`. A success clears the first count. The first limit is per pair so that someone guessing cannot lock the owner out; the last bounds guessing spread over many addresses. An IPv6 /64 counts as one IP (updated 2026-12-12).
- MFA codes: 5 per 15 minutes per user. Sign-up: 10 per hour per IP. Verification tokens: 10 failures per 15 minutes per IP.
- The IP is the socket peer's address. Forwarding headers are not believed unless the peer is a configured trusted proxy (`--trusted-proxies` or `MARQUIRE_TRUSTED_PROXIES`, a list of CIDRs). Without that setting, a service behind a reverse proxy sees every client as the proxy and shares one limit between them. From a trusted proxy, the right-most `X-Forwarded-For` entry that is not itself a trusted proxy is the client.
- The limiter lives in process memory (the `RateLimiter` interface). With several control planes, replace it with a shared one (PostgreSQL or Redis).

## Quotas
- Per-plan limits (`internal/plan`): free is 3 databases, 5 backups per database, 20 active tokens, 3 members. Pro is 50 / 100 / 200 / 50.
- A person can own 3 free organizations, or the limits above could be multiplied (added 2026-12-12).
- The check runs in a transaction that locks the organization row, so concurrent creates cannot exceed the limit (`LockOrg`). Exceeding returns 403 `quota-exceeded`. Usage and limits show in `GET /orgs/{id}` and `GET /me`.
- A database being deleted counts until its delete job finishes. Plan changes are not built yet.
