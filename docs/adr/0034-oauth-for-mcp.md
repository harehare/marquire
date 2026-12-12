# ADR-0034: OAuth for the remote MCP server

- Status: accepted
- Date: 2026-12-12

## Context

`/mcp` ([ADR-0026](0026-mcp-server.md)) accepts only an API token in a header. A person has to create a token and paste it into the client, where it usually lives for a long time, and clients that only sign in with OAuth (such as the connectors of claude.ai) cannot connect at all.

The MCP authorization specification (revision 2026-07-28) makes the MCP server an OAuth 2.1 resource server and lets it name its authorization server.

## Decisions

**1. Marquire is its own authorization server.** The people, passwords, MFA, GitHub and Google sign-in ([ADR-0030](0030-sign-in-with-a-provider.md)), organizations and roles are already here. OAuth is on only when `MARQUIRE_PUBLIC_URL` is set, which is the issuer; it is never guessed from `Host`. Plain http is accepted for a loopback address only.

**2. Endpoints.**

| Path | For |
| --- | --- |
| `/.well-known/oauth-protected-resource[/mcp]` | RFC 9728: the resource `<public url>/mcp`, its authorization server and scopes |
| `/.well-known/oauth-authorization-server` | RFC 8414: endpoints, `S256`, `iss` support, client metadata documents |
| `GET /oauth/authorize` | Checks the request, then sends the browser to the console's consent page |
| `POST /oauth/token` | Code and refresh token exchange (form encoded) |
| `POST /oauth/register` | Dynamic registration |

A `401` from `/mcp` carries `WWW-Authenticate: Bearer resource_metadata="..."` and the scopes to ask for: `db:read`, plus `db:write` when the URL has `?write=true`.

**3. Clients register with a metadata document (CIMD), or dynamically (DCR).** The specification prefers the first and deprecates the second, which clients still use. Both make public clients only: no client secrets, PKCE (`S256`) always. Redirect URIs are matched exactly, except the port of a loopback one; they must be https or loopback. Metadata documents are fetched with the client that refuses private addresses (as for webhooks, [ADR-0025](0025-webhooks.md)), with a size limit and a cache. Registration is rate limited, and registrations nobody used are removed.

**4. The person decides on a consent page.** It shows the client's name, the domain that publishes its description (or that it is unverified, having registered itself) and the host it redirects to, and warns when that is only this computer. It asks which organization, which databases (`?db=` preselects only that one; if there is none of that name, nothing is preselected) and, when the request asked to write, whether to allow it. That is never ticked for them. The console must bring a person back here after signing in, including through a provider. The request travels to the page sealed, as the provider flow's state does, so the page cannot change its client or redirect.

**5. An access token is a token with `kind = oauth`.** Same table, format, scope and role checks, database limit ([ADR-0021](0021-database-scoped-tokens.md)) and revocation as any other, like sessions ([ADR-0029](0029-sessions.md)). It lasts one hour. It has only `db:read` and `db:write`, and does not count against the organization's API token limit.

**6. It works at `/mcp` and nowhere else.** The API refuses `kind = oauth`, except for the requests the MCP handler makes in this process, which are marked in their context. The token's audience is therefore the MCP resource, and a token taken from an MCP client cannot be used against the API.

**7. Refresh tokens rotate.** Each use gives a new one. Using an old one again, or an authorization code twice, ends the whole grant. A grant ends after 30 days unused or 90 days in all. Codes last five minutes, and codes and refresh tokens are stored hashed. Changing the password, deleting the account and leaving the organization end grants as they end tokens.

**8. People can see and end grants.** Settings lists connected applications with their databases, access and last use. Granting and revoking are written to the audit log.

**9. API tokens stay.** Scripts, CI and headless clients need them, and `/mcp` accepts both.

## Found with Claude Code (2.1.346)

Signing in works on loopback, with a client metadata document, with and without `?db=` and `?write=true`.

- It sends `<public url>/mcp` as the resource, without the server URL's query. So the consent page cannot know about `?db=` or `?write=true` from it: the person chooses. The preselection of 4 works only for a client that sends the query.
- It asks for every scope in `scopes_supported`, whether or not the URL asks to write. Hence writing is never ticked in advance.

Not yet verified: claude.ai, which needs a public https address.

## Not done

- Updating the MCP transport to revision 2026-07-28. `/mcp` accepts 2025-06-18 and 2025-03-26; this is separate work.
- Asking for more scopes during a session (step-up). A write tool without `db:write` answers with a tool error: the person chose not to grant it.
- OAuth for the API, the CLI or the SDKs.
