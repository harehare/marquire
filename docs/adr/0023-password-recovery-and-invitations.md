# ADR-0023: Password reset, password change and invitations

## Password reset
- `POST /v1/password-reset` takes an email and answers 202 whether or not the address has an account. Requests are limited to 10 per hour per IP and 3 per hour per address, and both cases count, so the limit shows nothing either.
- The mail holds a random token, stored hashed (like verification tokens), valid for 1 hour and single-use.
- `POST /v1/password-reset/confirm` takes the token and a new password. It sets the password, marks the address verified (the mailbox answered), **revokes every token of the user** and sends a "your password was changed" notice.
- **A reset does not bypass MFA.** When MFA is on, `mfa_code` is required (401 `mfa-required`). Everything runs in one transaction, so a wrong code rolls back and does not use up the token. MFA attempts share the per-user limit of login.
- Wrong tokens count against a per-IP limit (10 failures per 15 minutes).

## Password change
- `POST /v1/me/password` needs the current password. Wrong guesses are limited to 5 per 15 minutes per user (403 `invalid-credentials`).
- The user's other tokens are revoked. The token making the call stays valid, so a CLI or console session is not cut off. This is why the token's id is part of the request's principal.

## Invitations
- `POST /v1/orgs/{id}/invitations` (needs `org:admin`) mails a token to an address and stores only its hash. It works for any address and does not say whether an account exists. It replaces `POST /orgs/{id}/members`, which added a user without consent and told an administrator whether an address had an account. That endpoint is removed.
- An invitation lasts 7 days. At most one is pending per organization and address: inviting again revokes the old one. Only an owner can invite an owner. The member quota is checked when inviting and again when accepting. Invitations are limited to 20 per hour per organization, because each one sends mail to a stranger.
- `POST /v1/invitations/accept` needs a caller with a **verified address equal to the invited one**, so a leaked token is useless to anyone else. A failed accept (wrong address, quota) rolls back and leaves the invitation pending. The caller gets the organization and role.
- If the mail cannot be sent, the invitation is revoked and the call returns 502 `mail-failed`.
- A token acts in one organization (ADR-0010). After accepting, a user creates a token there (`org_id` on `POST /tokens`). The console does this for the user and offers a switch between organizations.
- Audit events: `user.password_reset`, `user.password_change`, `invitation.create`, `invitation.revoke`, `invitation.accept`.

## Clients
The Go client, the CLI (`marquire password`, `member`, `invite`), the TypeScript SDK and the console cover all of it.
