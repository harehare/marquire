# ADR-0031: Deleting an account

A public service has to let people leave. `POST /v1/me/delete` removes the caller's account.

## Decisions

- **A session, the typed address, the password, and an MFA code if MFA is on.** An API token cannot do it, so a leaked token cannot destroy an account. An account without a password (provider sign-in only) has the session and the typed address.
- **Databases are never deleted as a side effect.** If an organization only this account belongs to still has databases, the answer is `409`. Deleting data stays an explicit act per database, with its own checks.
- **Shared organizations carry on.** The account is removed from them. If it is their only owner the answer is `409`: invite another owner or remove the other members first.
- **Backups of already deleted databases are removed** (deleting a database removes them itself now; this catches those of databases deleted before that), by the same job as `DELETE /v1/backups/{id}`.
- **The organization row stays, renamed `deleted-<id>`.** Operations, deleted databases and usage rows point at it, and the jobs removing its backups need it. Its webhooks, backup policies, maintenance window, invitations and tokens are removed. The name is free again.
- **The user row is deleted**, with tokens (which hold addresses and user agents), recovery codes, e-mail tokens, linked identities, memberships, and invitations sent by or to the account.

## What is kept

- **The audit log.** It is hash-chained and cannot be edited. It holds the user's id, no address; failed sign-ins hold a truncated hash of the address. Some entries hold names the user chose (organization, database, token).
- **Usage counts** of retired organizations.
- **Backups of the control plane's own store** made before the deletion still contain the account until they expire. Say so in the privacy policy.

## Limits

- A platform administrator cannot delete someone else's account.
- The administration page still counts retired organizations.
- There is no grace period and no undo.
