# ADR-0029: Sessions and signed-in devices

- Status: accepted
- Date: 2026-12-09

## Context

ADR-0007 named two kinds of credential: a session (a person logging in) and an access token (code). The code had only one thing, a token, and a login simply made one called `login`. So a person could not see where they were signed in, could not end one session, and the console's "Log out" only forgot the token locally: a copy of it stayed valid for 30 days. Logins also counted toward the organization's token limit, so signing in often could use up the quota for real API tokens.

## Decisions

**1. A session is a token with `kind = session`.** The same table, the same `mqr_` format, the same scope and role checks. It also records the client's `User-Agent` (cut to 200 bytes, control characters removed) and the address it was created from, and the address it was last used from. Nothing else about authentication changes, so a session is as easy to revoke as any token and costs nothing extra on each request.

**2. Sessions are listed apart from API tokens.** `GET /tokens` shows API tokens only and the token limit counts them only. `GET /sessions` shows the caller's live sessions in every organization, newest first, with `current` set on the one that made the request (up to 100; ending the others also ends any that are not shown).

**3. Three operations.** `DELETE /sessions/{id}` ends one (ending the current one is a log out; a session of another user, an API token, or one already ended answers `404`). `POST /sessions/revoke-others` ends all but the current one and leaves API tokens alone. Changing the password still ends every other token, API tokens included, as before ([ADR-0023](0023-password-recovery-and-invitations.md)). Each is written to the audit log (`session.create`, `session.revoke`, `session.revoke_others`).

**4. Clients log out for real.** The console, `marquire logout` and the clients' `RevokeSession` end the session on the server before forgetting it. If the service cannot be reached the client still forgets the token locally.

**5. The console's organization switch makes a session.** `POST /tokens` takes `kind: session`, which needs `expires_in_days`. This lets the console keep using one endpoint for both, without a second way to mint a credential.

**6. The "last used from" address is only tracked for sessions.** An API token used from a pool of addresses would otherwise be written on every request. For a session, a change of address is written at once; otherwise the existing once-a-minute touch applies.

**7. Existing rows are classified by name.** The migration marks tokens named `login` or `console` that have an expiry as sessions. A person's own API token that happens to have one of those names and an expiry would move to the session list, where it can still be ended.

## Not done

- No "new sign-in" email, and no per-session location lookup. Both are possible later on top of the stored address.
- A session does not expire after a period of inactivity; it lasts its 30 days unless ended.
