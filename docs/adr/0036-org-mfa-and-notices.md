# ADR-0036: Requiring MFA in an organization, and notices to account owners

- Status: accepted
- Date: 2026-12-12

## Decisions

**1. An organization can require MFA.** An owner or admin who has it on can turn this on. A member without it is refused (`403`, `org-mfa-required`) with any token of that organization: sessions, API tokens, connected applications, queries and MCP. API tokens count too, because a token acts as its owner; a CI token's owner needs MFA as anyone else does.

**2. They can still fix it.** A session refused this way may set up MFA, read `GET /me` and `GET /orgs`, move to another organization and sign out. The console shows only that until it is done.

**3. Turning MFA off stays possible.** It closes the organizations that require it to that account until it is on again.

**4. Sign-ins from a new address are mailed**, by password or provider: an address (an IPv6 /64) that no session of the account was started or used from. An account's first sign-in is not mailed. Every sign-in would be too many to read; the price is that someone behind the same address is not noticed.

**5. Connecting an application is always mailed**, with its name, whether that is verified, what it may do and how to disconnect it.

A notice that cannot be sent is logged and does not fail the request.
