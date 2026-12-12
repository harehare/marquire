# ADR-0030: Signing in with GitHub or Google

- Status: accepted
- Date: 2026-12-09

## Context

An email and a password were the only way in. People expect "Continue with GitHub" for a developer tool, and a provider also saves them a password to keep safe. The choice has security traps that the rest of the design must not fall into: tying an account to an email address that nobody proved, skipping multi-factor authentication, and carrying a session in a URL.

## Decisions

**1. The authorization code flow with PKCE, for GitHub (OAuth 2.0) and Google (OpenID Connect).** `internal/oauth` talks to the provider and knows nothing of accounts. Each provider is on only when its client id *and* secret are set, and `MARQUIRE_PUBLIC_URL` is set: the provider sends the browser back to `<public url>/v1/oauth/<provider>/callback`, and the service must not guess that address from a `Host` header a client controls. A half configuration stops the service at startup. Google's profile comes from the userinfo endpoint with the access token, which Google's token endpoint just handed us over TLS, so the ID token's signature is not checked.

**2. The service keeps no state for a flow in progress.** `/start` makes a random `state` and a PKCE verifier and seals them, with the provider and the intent (sign in or link), in a short-lived cookie (`HttpOnly`, `SameSite=Lax`, `Secure` on https, path `/v1/oauth`, ten minutes) sealed with the same AES-GCM key as other secrets. `/callback` needs a cookie that opens, belongs to that provider, has not expired, and holds the `state` the provider returned. So a callback only counts in the browser that began it, and a forged or replayed link ends in an error page.

**3. The flow always ends in the console, never in JSON.** The browser is on a provider's page, so `/callback` answers with a redirect: to `/login?sso=<code>`, or to `/login?sso_error=<reason>` (`state`, `denied`, `email_unverified`, `busy`, `failed`). A provider's own error text is logged, never shown.

**4. The session does not travel in a URL.** The redirect carries a one-time code (an `email_tokens` row of purpose `sso`, hashed, five minutes). The console trades it with `POST /oauth/exchange` and removes it from the address at once. It works once; wrong codes are rate-limited by address.

**5. Who a provider account is.** In order:
   1. The provider account (provider and its stable subject id, never the email) is already linked: that user.
   2. Otherwise the provider must give an address it has **verified**. GitHub's primary address only; a verified secondary one does not stand in for it. Unverified, missing or malformed: refused, nothing created.
   3. A user with that address exists: the account is linked to them. A new person gets a user and an organization, like sign-up, counted against the same sign-up limit.

**6. An unconfirmed registration is not an owner.** If the existing user never confirmed the address, whoever registered it chose its password. The person who now proves the address takes the account over: the password is replaced by a hash of random bytes, and every token and session of that user ends. Nothing the first registrant knows still works. (Otherwise anyone could register a victim's address first and wait.)

**7. Multi-factor authentication still applies.** The provider is the first factor. For an account with MFA, `POST /oauth/exchange` answers `401 mfa-required` without using the code up, and succeeds when repeated with `mfa_code`, the same shape as password reset ([ADR-0023](0023-password-recovery-and-invitations.md)). Linking a provider therefore cannot be used to get around MFA.

**8. Linking and unlinking.** A signed-in user links with `POST /oauth/{provider}/link` (the flow's cookie carries who is linking), which returns the address to send the browser to. A provider account links to one user, and a user holds one account per provider. `DELETE /oauth/{provider}/link` unlinks, and is refused (`409`) if it is the last way to sign in: a user who signed up through a provider has `no_password` until they set one, which they do with "forgot password". `GET /oauth/identities` lists what is linked.

**9. Secrets stay out of argv.** Client secrets come from the environment only. `GET /oauth/providers` needs no credentials and tells the console which buttons to show.

## Not done

- GitHub Enterprise and other OpenID providers: the endpoints are fields of the provider, so a generic OIDC provider is a small addition, but nothing asks for it yet.
- A provider cannot be the only requirement: there is no "SSO only" organization setting, and no SAML.
- A user who links a provider whose address differs from their account's keeps the account's address. Addresses are not synchronized.
